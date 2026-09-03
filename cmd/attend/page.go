package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/ketan0/attend/internal/client"
	"github.com/ketan0/attend/internal/jobs"
	"github.com/ketan0/attend/internal/server"
)

// tabSelector mirrors what the extension expects in job payloads.
type tabSelector struct {
	Active     bool   `json:"active,omitempty"`
	TabID      int    `json:"tab_id,omitempty"`
	URLPattern string `json:"url_pattern,omitempty"`
}

// selectorFlags binds --active / --tab-id / --url-pattern and produces a
// tabSelector. Default (no flags) is --active.
type selectorFlags struct {
	active     bool
	tabID      int
	urlPattern string
}

func (sf *selectorFlags) attach(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&sf.active, "active", false, "target the active tab in the focused window (default)")
	cmd.Flags().IntVar(&sf.tabID, "tab-id", 0, "target a specific tab id (see attend page tabs)")
	cmd.Flags().StringVar(&sf.urlPattern, "url-pattern", "", "target the first tab whose URL matches this Chrome match pattern")
}

func (sf *selectorFlags) build() (tabSelector, error) {
	count := 0
	if sf.active {
		count++
	}
	if sf.tabID != 0 {
		count++
	}
	if sf.urlPattern != "" {
		count++
	}
	if count > 1 {
		return tabSelector{}, errors.New("specify at most one of --active/--tab-id/--url-pattern")
	}
	if count == 0 {
		return tabSelector{Active: true}, nil
	}
	if sf.urlPattern != "" {
		return tabSelector{URLPattern: sf.urlPattern}, nil
	}
	if sf.tabID != 0 {
		return tabSelector{TabID: sf.tabID}, nil
	}
	return tabSelector{Active: true}, nil
}

func newPageCmd(c func() *client.Client) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "page",
		Short: "Inspect and act on live browser tabs (ephemeral RPC into the extension).",
		Long: `Ephemeral page RPC: list tabs, dump the HTML of a tab to a temp file,
run a one-shot JavaScript expression in a tab, open or navigate tabs, scroll, focus, and close tabs.

These commands block on the daemon → extension round-trip and time out
(default 30s) if the extension isn't reachable. Selector flags
(--active|--tab-id|--url-pattern) pick which tab to target for dump/exec;
default is --active (the focused tab in the focused window).`,
	}
	cmd.AddCommand(
		newPageTabsCmd(c),
		newPageDumpCmd(c),
		newPageExecCmd(c),
		newPageOpenCmd(c),
		newPageCloseCmd(c),
		newPageScrollCmd(c),
		newPageFocusCmd(c),
		newPageUnfocusCmd(c),
		newPageCaptureCmd(c),
		newPageCapturesCmd(c),
	)
	return cmd
}

func submitPageJobResult(c *client.Client, kind string, payload any, timeout string) (jobs.Result, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return jobs.Result{}, fmt.Errorf("marshal payload: %w", err)
	}
	// Add a small slack on top of the daemon timeout so the HTTP client
	// doesn't trip first.
	ctxTimeout := 35 * time.Second
	if timeout != "" {
		if d, err := time.ParseDuration(timeout); err == nil {
			ctxTimeout = d + 5*time.Second
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), ctxTimeout)
	defer cancel()

	return c.SubmitPageJob(ctx, server.SubmitPageJobRequest{
		Kind:    kind,
		Payload: raw,
		Timeout: timeout,
	})
}

func submitPageJob(c *client.Client, kind string, payload any, timeout string) (json.RawMessage, error) {
	result, err := submitPageJobResult(c, kind, payload, timeout)
	if err != nil {
		return nil, err
	}
	if !result.Ok {
		msg := result.Error
		if msg == "" {
			msg = "extension returned an unspecified error"
		}
		return nil, fmt.Errorf("%s", msg)
	}
	return result.Value, nil
}

// --- page tabs --------------------------------------------------------------

func newPageTabsCmd(c func() *client.Client) *cobra.Command {
	var timeout string
	cmd := &cobra.Command{
		Use:   "tabs",
		Short: "List open browser tabs.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			value, err := submitPageJob(c(), "tabs.list", map[string]any{}, timeout)
			if err != nil {
				return err
			}
			// Pretty-pass through.
			var raw any
			if err := json.Unmarshal(value, &raw); err != nil {
				return fmt.Errorf("decode tabs: %w", err)
			}
			return emit(cmd, raw)
		},
	}
	cmd.Flags().StringVar(&timeout, "timeout", "10s", "fail if the extension doesn't respond within this duration")
	return cmd
}

// --- page dump --------------------------------------------------------------

type pageDumpResult struct {
	TabID int    `json:"tab_id"`
	URL   string `json:"url"`
	Title string `json:"title"`
	HTML  string `json:"html"`
}

func newPageDumpCmd(c func() *client.Client) *cobra.Command {
	var sel selectorFlags
	var outFile, timeout string
	cmd := &cobra.Command{
		Use:   "dump",
		Short: "Dump the outerHTML of a tab to a temp file.",
		Long: `Writes the page's full outerHTML to a temp file (default:
/tmp/attend-page-<tab_id>-<unix_ts>.html) and prints
{tab_id, url, title, file, bytes} on stdout. HTML can be megabytes; agents
should grep/sed/jq the file rather than slurping it into context.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ts, err := sel.build()
			if err != nil {
				return err
			}
			value, err := submitPageJob(c(), "page.dump", map[string]any{"tab": ts}, timeout)
			if err != nil {
				return err
			}
			var dump pageDumpResult
			if err := json.Unmarshal(value, &dump); err != nil {
				return fmt.Errorf("decode dump: %w", err)
			}
			path := outFile
			if path == "" {
				path = filepath.Join(os.TempDir(),
					fmt.Sprintf("attend-page-%d-%d.html", dump.TabID, time.Now().Unix()))
			}
			if err := os.WriteFile(path, []byte(dump.HTML), 0o600); err != nil {
				return fmt.Errorf("write %s: %w", path, err)
			}
			return emit(cmd, map[string]any{
				"tab_id": dump.TabID,
				"url":    dump.URL,
				"title":  dump.Title,
				"file":   path,
				"bytes":  len(dump.HTML),
			})
		},
	}
	sel.attach(cmd)
	cmd.Flags().StringVar(&outFile, "out", "", "explicit output path (default: /tmp/attend-page-<id>-<ts>.html)")
	cmd.Flags().StringVar(&timeout, "timeout", "30s", "fail if the extension doesn't respond within this duration")
	return cmd
}

// --- page exec --------------------------------------------------------------

type pageExecResult struct {
	TabID int             `json:"tab_id"`
	URL   string          `json:"url"`
	Value json.RawMessage `json:"value"`
}

func newPageExecCmd(c func() *client.Client) *cobra.Command {
	var sel selectorFlags
	var js, jsFile, world, timeout string
	cmd := &cobra.Command{
		Use:   "exec",
		Short: "Run JS in a tab and print its return value.",
		Long: `Executes a one-shot JavaScript expression or function body in a live
tab via chrome.scripting.executeScript. The expression's return value (or
the function's return) is JSON-serialized and printed.

Examples:
  attend page exec --js 'document.title'
  attend page exec --js 'document.querySelectorAll("a").length'
  attend page exec --js-file ./snippet.js --url-pattern 'https://github.com/*'

Note: the value must be JSON-serializable. DOM nodes and functions are not;
project them to plain objects/strings before returning.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			body, err := readPayload(cmd, js, jsFile, "--js")
			if err != nil {
				return err
			}
			if strings.TrimSpace(body) == "" {
				return errors.New("provide --js or --js-file")
			}
			ts, err := sel.build()
			if err != nil {
				return err
			}
			payload := map[string]any{"tab": ts, "code": body, "world": world}
			value, err := submitPageJob(c(), "page.exec", payload, timeout)
			if err != nil {
				return err
			}
			var out pageExecResult
			if err := json.Unmarshal(value, &out); err != nil {
				return fmt.Errorf("decode exec result: %w", err)
			}
			// Print the actual value, not the envelope — agents care about
			// what the JS returned, not the tab metadata.
			var v any
			if len(out.Value) == 0 {
				v = nil
			} else if err := json.Unmarshal(out.Value, &v); err != nil {
				v = string(out.Value)
			}
			return emit(cmd, map[string]any{
				"tab_id": out.TabID,
				"url":    out.URL,
				"value":  v,
			})
		},
	}
	sel.attach(cmd)
	cmd.Flags().StringVar(&js, "js", "", "inline JavaScript expression or function body")
	cmd.Flags().StringVar(&jsFile, "js-file", "", "path to JS file (use - for stdin)")
	cmd.Flags().StringVar(&world, "world", "MAIN", "MAIN|ISOLATED execution world")
	cmd.Flags().StringVar(&timeout, "timeout", "30s", "fail if the extension doesn't respond within this duration")
	return cmd
}

// --- page open --------------------------------------------------------------

type pageOpenResult struct {
	TabID    int    `json:"tab_id"`
	WindowID int    `json:"window_id"`
	URL      string `json:"url"`
	Title    string `json:"title"`
}

func newPageOpenCmd(c func() *client.Client) *cobra.Command {
	var (
		rawURL     string
		tabID      int
		background bool
		asWindow   bool
		focus      bool
		timeout    string
	)
	cmd := &cobra.Command{
		Use:   "open",
		Short: "Open a URL in a new or existing browser tab.",
		Long: `Opens URL in a new tab (chrome.tabs.create, active:false when --background)
or in a new unfocused window (when --window), or navigates an existing tab
(chrome.tabs.update) when --tab-id is given.
When --focus is set, brings the window and tab to the front after loading.
Waits until the tab load status is "complete" (chrome.tabs.onUpdated), then
prints JSON {"tab_id":N,"window_id":W,"url":"...","title":"..."} on stdout.
Exit non-zero with a message on stderr on failure.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(rawURL) == "" {
				return errors.New("--url is required")
			}
			if tabID < 0 {
				return errors.New("--tab-id must be a positive integer")
			}
			payload := map[string]any{
				"url": rawURL,
			}
			if tabID > 0 {
				payload["tab_id"] = tabID
			}
			if asWindow {
				payload["window"] = true
				payload["background"] = true
			} else if background {
				payload["background"] = true
			}
			if focus {
				payload["focus"] = true
			}
			value, err := submitPageJob(c(), "tabs.open", payload, timeout)
			if err != nil {
				return err
			}
			var out pageOpenResult
			if err := json.Unmarshal(value, &out); err != nil {
				return fmt.Errorf("decode open result: %w", err)
			}
			return emit(cmd, out)
		},
	}
	cmd.Flags().StringVar(&rawURL, "url", "", "URL to open or navigate to")
	cmd.Flags().IntVar(&tabID, "tab-id", 0, "target an existing tab id instead of opening a new tab")
	cmd.Flags().BoolVar(&background, "background", false, "open tab in background (active: false)")
	cmd.Flags().BoolVar(&asWindow, "window", false, "open page in a new unfocused window")
	cmd.Flags().BoolVar(&focus, "focus", false, "bring window and tab to front after load completes")
	cmd.Flags().StringVar(&timeout, "timeout", "30s", "fail if the extension doesn't respond within this duration")
	_ = cmd.MarkFlagRequired("url")
	return cmd
}

// --- page close -------------------------------------------------------------

type pageCloseResult struct {
	TabID  int  `json:"tab_id"`
	Closed bool `json:"closed"`
}

func newPageCloseCmd(c func() *client.Client) *cobra.Command {
	var (
		tabID   int
		timeout string
	)
	cmd := &cobra.Command{
		Use:   "close",
		Short: "Close a browser tab by ID.",
		Long: `Closes a browser tab via chrome.tabs.remove and prints
{"tab_id":N,"closed":true} on stdout. Exit non-zero with a message on
stderr on failure.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if tabID <= 0 {
				return errors.New("--tab-id is required")
			}
			payload := map[string]any{
				"tab_id": tabID,
			}
			value, err := submitPageJob(c(), "tabs.close", payload, timeout)
			if err != nil {
				return err
			}
			var out pageCloseResult
			if err := json.Unmarshal(value, &out); err != nil {
				return fmt.Errorf("decode close result: %w", err)
			}
			return emit(cmd, out)
		},
	}
	cmd.Flags().IntVar(&tabID, "tab-id", 0, "tab id to close (see attend page tabs)")
	cmd.Flags().StringVar(&timeout, "timeout", "30s", "fail if the extension doesn't respond within this duration")
	_ = cmd.MarkFlagRequired("tab-id")
	return cmd
}

// --- page scroll ------------------------------------------------------------

type pageScrollResult struct {
	TabID        int `json:"tab_id"`
	ScrollY      int `json:"scroll_y"`
	ScrollHeight int `json:"scroll_height"`
}

func newPageScrollCmd(c func() *client.Client) *cobra.Command {
	var (
		tabID    int
		by       int
		toBottom bool
		timeout  string
	)
	cmd := &cobra.Command{
		Use:   "scroll",
		Short: "Scroll a browser tab by pixels or to bottom.",
		Long: `Scrolls a browser tab via window.scrollBy(0, by) or scrollTo(0, document.body.scrollHeight)
in the page's MAIN world, and prints JSON {"tab_id":N,"scroll_y":Y,"scroll_height":H} on stdout.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if tabID <= 0 {
				return errors.New("--tab-id is required")
			}
			payload := map[string]any{
				"tab": map[string]any{
					"tab_id": tabID,
				},
			}
			if toBottom {
				payload["to_bottom"] = true
			} else {
				payload["by"] = by
			}
			value, err := submitPageJob(c(), "page.scroll", payload, timeout)
			if err != nil {
				return err
			}
			var out pageScrollResult
			if err := json.Unmarshal(value, &out); err != nil {
				return fmt.Errorf("decode scroll result: %w", err)
			}
			return emit(cmd, out)
		},
	}
	cmd.Flags().IntVar(&tabID, "tab-id", 0, "tab id to scroll (see attend page tabs)")
	cmd.Flags().IntVar(&by, "by", 1200, "number of pixels to scroll by (default 1200)")
	cmd.Flags().BoolVar(&toBottom, "to-bottom", false, "scroll directly to document bottom")
	cmd.Flags().StringVar(&timeout, "timeout", "30s", "fail if the extension doesn't respond within this duration")
	_ = cmd.MarkFlagRequired("tab-id")
	return cmd
}

// --- page focus -------------------------------------------------------------

type pageFocusResult struct {
	TabID    int  `json:"tab_id"`
	WindowID int  `json:"window_id"`
	Focused  bool `json:"focused"`
}

func newPageFocusCmd(c func() *client.Client) *cobra.Command {
	var (
		tabID   int
		timeout string
	)
	cmd := &cobra.Command{
		Use:   "focus",
		Short: "Bring a tab and its enclosing window to the front.",
		Long: `Brings the window enclosing tab --tab-id to the front via chrome.windows.update
with {focused: true, drawAttention: false} and activates the tab via chrome.tabs.update.
Prints JSON {"tab_id":N,"window_id":W,"focused":true} on stdout.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if tabID <= 0 {
				return errors.New("--tab-id is required")
			}
			payload := map[string]any{
				"tab_id": tabID,
			}
			value, err := submitPageJob(c(), "window.focus", payload, timeout)
			if err != nil {
				return err
			}
			var out pageFocusResult
			if err := json.Unmarshal(value, &out); err != nil {
				return fmt.Errorf("decode focus result: %w", err)
			}
			return emit(cmd, out)
		},
	}
	cmd.Flags().IntVar(&tabID, "tab-id", 0, "tab id to focus (see attend page tabs)")
	cmd.Flags().StringVar(&timeout, "timeout", "30s", "fail if the extension doesn't respond within this duration")
	_ = cmd.MarkFlagRequired("tab-id")
	return cmd
}

// --- page unfocus -----------------------------------------------------------

func newPageUnfocusCmd(c func() *client.Client) *cobra.Command {
	var (
		tabID   int
		timeout string
	)
	cmd := &cobra.Command{
		Use:   "unfocus",
		Short: "Unfocus the window enclosing a tab.",
		Long: `Calls chrome.windows.update with {focused: false} on the window enclosing
tab --tab-id without minimizing. Note: on macOS, this may be a no-op if no other
window claims focus. Prints JSON {"tab_id":N,"window_id":W,"focused":false} on stdout.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if tabID <= 0 {
				return errors.New("--tab-id is required")
			}
			payload := map[string]any{
				"tab_id": tabID,
			}
			value, err := submitPageJob(c(), "window.unfocus", payload, timeout)
			if err != nil {
				return err
			}
			var out pageFocusResult
			if err := json.Unmarshal(value, &out); err != nil {
				return fmt.Errorf("decode unfocus result: %w", err)
			}
			return emit(cmd, out)
		},
	}
	cmd.Flags().IntVar(&tabID, "tab-id", 0, "tab id whose window to unfocus (see attend page tabs)")
	cmd.Flags().StringVar(&timeout, "timeout", "30s", "fail if the extension doesn't respond within this duration")
	_ = cmd.MarkFlagRequired("tab-id")
	return cmd
}

// --- page capture -----------------------------------------------------------

func newPageCaptureCmd(c func() *client.Client) *cobra.Command {
	var (
		rawURL  string
		match   string
		timeout string
		keepTab bool
		tabID   int
	)
	cmd := &cobra.Command{
		Use:   "capture",
		Short: "Open a URL in a background tab and capture matching network response bodies.",
		Long: `Opens URL in a new background tab (or navigates --tab-id if specified) and
waits for a network response whose URL matches --match regex. Prints the job
result JSON verbatim on stdout: {"ok":true,"tab_id":N,"url":"...","status":200,"body":"..."}
where body is the raw response text. Unless --keep-tab is specified, closes the
tab when capture completes or times out. Exits non-zero when ok is false.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(rawURL) == "" {
				return errors.New("--url is required")
			}
			if strings.TrimSpace(match) == "" {
				return errors.New("--match is required")
			}
			if tabID < 0 {
				return errors.New("--tab-id must be a positive integer")
			}

			payload := map[string]any{
				"url":      rawURL,
				"match":    match,
				"keep_tab": keepTab,
			}
			if tabID > 0 {
				payload["tab_id"] = tabID
			}

			// Provide timeout_ms for extension to time out slightly before the RPC timeout.
			if timeout != "" {
				if d, err := time.ParseDuration(timeout); err == nil {
					timeoutMs := int(d.Milliseconds())
					extTimeoutMs := timeoutMs - 2000
					if extTimeoutMs < 1000 {
						extTimeoutMs = timeoutMs
					}
					payload["timeout_ms"] = extTimeoutMs
				}
			}

			res, err := submitPageJobResult(c(), "page.capture", payload, timeout)
			if err != nil {
				return err
			}

			var out map[string]any
			if len(res.Value) > 0 {
				if err := json.Unmarshal(res.Value, &out); err != nil {
					return fmt.Errorf("decode capture result: %w", err)
				}
			} else {
				out = map[string]any{
					"ok":    res.Ok,
					"error": res.Error,
				}
			}

			if err := emit(cmd, out); err != nil {
				return err
			}

			if okVal, _ := out["ok"].(bool); !okVal {
				errMsg := "capture failed"
				if e, ok := out["error"].(string); ok && e != "" {
					errMsg = e
				}
				return errors.New(errMsg)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&rawURL, "url", "", "URL to open or navigate to")
	cmd.Flags().StringVar(&match, "match", "TweetDetail", "regex to match captured network request URLs")
	cmd.Flags().StringVar(&timeout, "timeout", "30s", "fail if the extension doesn't respond within this duration")
	cmd.Flags().BoolVar(&keepTab, "keep-tab", false, "keep the tab open after capture completes or times out")
	cmd.Flags().IntVar(&tabID, "tab-id", 0, "target an existing tab id instead of opening a new tab")
	_ = cmd.MarkFlagRequired("url")
	return cmd
}

// --- page captures ----------------------------------------------------------

type pageCaptureSummary struct {
	URL    string `json:"url"`
	Status int    `json:"status"`
	TS     int64  `json:"ts"`
}

func newPageCapturesCmd(c func() *client.Client) *cobra.Command {
	var (
		tabID   int
		match   string
		timeout string
	)
	cmd := &cobra.Command{
		Use:   "captures",
		Short: "List buffered network captures for a tab.",
		Long: `Returns buffered network captures (URL, status, timestamp; no bodies) for
tab --tab-id, optionally filtered by --match regex. Prints JSON array on stdout.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if tabID <= 0 {
				return errors.New("--tab-id is required")
			}
			payload := map[string]any{
				"tab_id": tabID,
			}
			if strings.TrimSpace(match) != "" {
				payload["match"] = match
			}
			value, err := submitPageJob(c(), "page.captures", payload, timeout)
			if err != nil {
				return err
			}
			var out []pageCaptureSummary
			if err := json.Unmarshal(value, &out); err != nil {
				return fmt.Errorf("decode captures: %w", err)
			}
			return emit(cmd, out)
		},
	}
	cmd.Flags().IntVar(&tabID, "tab-id", 0, "tab id to inspect (see attend page tabs)")
	cmd.Flags().StringVar(&match, "match", "", "optional regex filter for request URLs")
	cmd.Flags().StringVar(&timeout, "timeout", "10s", "fail if the extension doesn't respond within this duration")
	_ = cmd.MarkFlagRequired("tab-id")
	return cmd
}
