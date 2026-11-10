// Package intent judges whether a typed reason is a coherent reason to open
// a target app or site, using TypeSafe's Jev model. It backs both the native
// friction window and the browser extension, so the prompt and the API key
// live in one place.
package intent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Threshold is the minimum Jev yes-probability for a reason to pass.
const Threshold = 0.5

const endpoint = "https://api.typesafe.ai/v1/systemone"

// Verdict is the outcome of one check. When Available is false the check
// could not run (no key, network or API error) and callers should let the
// user through rather than lock them out.
type Verdict struct {
	Available   bool    `json:"available"`
	Coherent    bool    `json:"coherent"`
	Probability float64 `json:"probability,omitempty"`
	Reason      string  `json:"unavailable_reason,omitempty"`
}

// Checker calls Jev. The zero value is not usable; use New.
type Checker struct {
	HTTP     *http.Client
	Endpoint string
	// ResolveKey returns the TypeSafe API key, or "" if none is available.
	ResolveKey func() string

	mu  sync.Mutex
	key string
}

// New returns a Checker that resolves the key with DefaultKey.
func New() *Checker {
	return &Checker{
		HTTP:       &http.Client{Timeout: 6 * time.Second},
		Endpoint:   endpoint,
		ResolveKey: DefaultKey,
	}
}

func (c *Checker) apiKey() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.key == "" {
		c.key = c.ResolveKey()
	}
	return c.key
}

// Check asks Jev whether reason is a coherent reason to open target.
func (c *Checker) Check(ctx context.Context, target, reason string) Verdict {
	key := c.apiKey()
	if key == "" {
		return Verdict{Reason: "no TYPESAFE_API_KEY"}
	}
	body, _ := json.Marshal(map[string]any{
		"model": "jev-latest",
		// Structured state lets Jev recognize a bare domain (mail.google.com)
		// as the site it names; inlining the domain in the question scored
		// genuine reasons far lower.
		"state": map[string]string{"app_name": target, "reason": reason},
		"questions": map[string]any{
			"coherent": map[string]any{
				"type":         "noul",
				"instructions": "Is `reason` a coherent reason to open the `app_name` app/website?",
			},
		},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Endpoint, bytes.NewReader(body))
	if err != nil {
		return Verdict{Reason: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return Verdict{Reason: err.Error()}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		// Key may have been rotated; re-resolve next time.
		c.mu.Lock()
		c.key = ""
		c.mu.Unlock()
	}
	if resp.StatusCode != http.StatusOK {
		return Verdict{Reason: fmt.Sprintf("HTTP %d", resp.StatusCode)}
	}
	var out struct {
		Answers struct {
			Coherent struct {
				Noul *float64 `json:"noul"`
			} `json:"coherent"`
		} `json:"answers"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.Answers.Coherent.Noul == nil {
		return Verdict{Reason: "unexpected response"}
	}
	p := *out.Answers.Coherent.Noul
	return Verdict{Available: true, Coherent: p >= Threshold, Probability: p}
}

// DefaultKey returns TYPESAFE_API_KEY from the environment, or else from
// sourcing the console user's secrets file in zsh as that user. The file is
// $ATTEND_SECRETS_FILE, or ~/monorepo/dotfiles/.secrets by default. attendd
// runs as a root LaunchDaemon without the user's shell environment, hence
// the fallback.
func DefaultKey() string {
	if k := os.Getenv("TYPESAFE_API_KEY"); k != "" {
		return k
	}
	u, err := consoleUser()
	if err != nil {
		return ""
	}
	secrets := os.Getenv("ATTEND_SECRETS_FILE")
	if secrets == "" {
		secrets = filepath.Join(u.HomeDir, "monorepo/dotfiles/.secrets")
	}
	if _, err := os.Stat(secrets); err != nil {
		return ""
	}
	script := `source "$1" >/dev/null 2>&1; printf %s "$TYPESAFE_API_KEY"`
	var cmd *exec.Cmd
	if fmt.Sprint(os.Geteuid()) == u.Uid {
		cmd = exec.Command("/bin/zsh", "-c", script, "zsh", secrets)
	} else {
		cmd = exec.Command("/usr/bin/sudo", "-n", "-u", u.Username, "-H", "/bin/zsh", "-c", script, "zsh", secrets)
	}
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func consoleUser() (*user.User, error) {
	out, err := exec.Command("stat", "-f%Su", "/dev/console").Output()
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(string(out))
	if name == "" || name == "root" {
		return nil, errors.New("no logged-in user")
	}
	return user.Lookup(name)
}
