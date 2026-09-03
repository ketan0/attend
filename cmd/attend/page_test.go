package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ketan0/attend/internal/client"
	"github.com/ketan0/attend/internal/jobs"
	"github.com/ketan0/attend/internal/server"
	"github.com/ketan0/attend/internal/store"
)

// runCLIWithExtension spins up a daemon, starts a fake "extension" goroutine
// that consumes jobs from the queue and responds via the handler provided,
// and runs `attend <args>` against the daemon.
func runCLIWithExtension(
	t *testing.T,
	handler func(j jobs.Job) jobs.Result,
	args ...string,
) (string, string, error) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "rules.json"))
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	srv := server.New(st)
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)

	// Fake extension: pull jobs, run handler, post result.
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		for {
			job, ok := srv.PageJobs.Next(ctx)
			if !ok {
				return
			}
			srv.PageJobs.PostResult(job.ID, handler(job))
		}
	}()

	root := newRoot()
	root.SetArgs(append([]string{"--url", hs.URL}, args...))
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	root.SetOut(stdout)
	root.SetErr(stderr)
	err = root.Execute()
	return stdout.String(), stderr.String(), err
}

func TestCLIPageTabs(t *testing.T) {
	handler := func(j jobs.Job) jobs.Result {
		if j.Kind != "tabs.list" {
			return jobs.Result{Ok: false, Error: "wrong kind: " + j.Kind}
		}
		return jobs.Result{Ok: true, Value: json.RawMessage(
			`[{"tab_id":42,"url":"https://example.com/","title":"Example","active":true,"window_id":1}]`,
		)}
	}
	stdout, stderr, err := runCLIWithExtension(t, handler, "page", "tabs")
	if err != nil {
		t.Fatalf("err: %v stderr=%s", err, stderr)
	}
	var got []map[string]any
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("decode: %v stdout=%q", err, stdout)
	}
	if len(got) != 1 || got[0]["tab_id"].(float64) != 42 {
		t.Errorf("got %+v", got)
	}
}

func TestCLIPageDumpWritesTempFile(t *testing.T) {
	html := "<html><body>hi</body></html>"
	handler := func(j jobs.Job) jobs.Result {
		if j.Kind != "page.dump" {
			return jobs.Result{Ok: false, Error: "wrong kind: " + j.Kind}
		}
		v, _ := json.Marshal(map[string]any{
			"tab_id": 7,
			"url":    "https://example.com/",
			"title":  "Example",
			"html":   html,
		})
		return jobs.Result{Ok: true, Value: v}
	}
	stdout, _, err := runCLIWithExtension(t, handler, "page", "dump")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	var out struct {
		TabID int    `json:"tab_id"`
		URL   string `json:"url"`
		File  string `json:"file"`
		Bytes int    `json:"bytes"`
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("decode: %v stdout=%q", err, stdout)
	}
	if out.TabID != 7 || out.Bytes != len(html) {
		t.Errorf("got %+v", out)
	}
	if !strings.HasPrefix(out.File, "/") || !strings.Contains(out.File, "attend-page-7-") {
		t.Errorf("file path looks wrong: %q", out.File)
	}
}

func TestCLIPageExecReturnsValue(t *testing.T) {
	handler := func(j jobs.Job) jobs.Result {
		if j.Kind != "page.exec" {
			return jobs.Result{Ok: false, Error: "wrong kind: " + j.Kind}
		}
		v, _ := json.Marshal(map[string]any{
			"tab_id": 9,
			"url":    "https://example.com/",
			"value":  json.RawMessage(`"hello"`),
		})
		return jobs.Result{Ok: true, Value: v}
	}
	stdout, _, err := runCLIWithExtension(t, handler, "page", "exec", "--js", "document.title")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	var out struct {
		TabID int    `json:"tab_id"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("decode: %v stdout=%q", err, stdout)
	}
	if out.TabID != 9 || out.Value != "hello" {
		t.Errorf("got %+v", out)
	}
}

func TestCLIPageExecRequiresPayload(t *testing.T) {
	called := false
	handler := func(j jobs.Job) jobs.Result {
		called = true
		return jobs.Result{Ok: true, Value: json.RawMessage(`{}`)}
	}
	_, _, err := runCLIWithExtension(t, handler, "page", "exec")
	if err == nil {
		t.Fatal("expected error")
	}
	if called {
		t.Error("handler should not have been called")
	}
}

func TestCLIPageRespectsExplicitOutFile(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "page.html")
	handler := func(j jobs.Job) jobs.Result {
		v, _ := json.Marshal(map[string]any{
			"tab_id": 1,
			"url":    "https://example.com/",
			"title":  "",
			"html":   "<x/>",
		})
		return jobs.Result{Ok: true, Value: v}
	}
	stdout, _, err := runCLIWithExtension(t, handler, "page", "dump", "--out", dest)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	var out struct {
		File string `json:"file"`
	}
	_ = json.Unmarshal([]byte(stdout), &out)
	if out.File != dest {
		t.Errorf("file = %q, want %q", out.File, dest)
	}
}

func TestCLIPageOpenNewTab(t *testing.T) {
	handler := func(j jobs.Job) jobs.Result {
		if j.Kind != "tabs.open" {
			return jobs.Result{Ok: false, Error: "wrong kind: " + j.Kind}
		}
		var p struct {
			URL        string `json:"url"`
			TabID      int    `json:"tab_id"`
			Background bool   `json:"background"`
		}
		if err := json.Unmarshal(j.Payload, &p); err != nil {
			return jobs.Result{Ok: false, Error: "unmarshal: " + err.Error()}
		}
		if p.URL != "https://example.com/" {
			return jobs.Result{Ok: false, Error: "wrong url: " + p.URL}
		}
		if !p.Background {
			return jobs.Result{Ok: false, Error: "expected background=true"}
		}
		if p.TabID != 0 {
			return jobs.Result{Ok: false, Error: "expected tab_id=0"}
		}
		v, _ := json.Marshal(map[string]any{
			"tab_id": 42,
			"url":    "https://example.com/",
			"title":  "Example Domain",
		})
		return jobs.Result{Ok: true, Value: v}
	}
	stdout, stderr, err := runCLIWithExtension(t, handler, "page", "open", "--url", "https://example.com/", "--background")
	if err != nil {
		t.Fatalf("err: %v stderr=%s", err, stderr)
	}
	var out pageOpenResult
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("decode: %v stdout=%q", err, stdout)
	}
	if out.TabID != 42 || out.URL != "https://example.com/" || out.Title != "Example Domain" {
		t.Errorf("got %+v", out)
	}
}

func TestCLIPageOpenExistingTab(t *testing.T) {
	handler := func(j jobs.Job) jobs.Result {
		if j.Kind != "tabs.open" {
			return jobs.Result{Ok: false, Error: "wrong kind: " + j.Kind}
		}
		var p struct {
			URL   string `json:"url"`
			TabID int    `json:"tab_id"`
		}
		if err := json.Unmarshal(j.Payload, &p); err != nil {
			return jobs.Result{Ok: false, Error: "unmarshal: " + err.Error()}
		}
		if p.TabID != 42 || p.URL != "https://example.com/sub" {
			return jobs.Result{Ok: false, Error: "unexpected payload"}
		}
		v, _ := json.Marshal(map[string]any{
			"tab_id": 42,
			"url":    "https://example.com/sub",
			"title":  "Sub",
		})
		return jobs.Result{Ok: true, Value: v}
	}
	stdout, stderr, err := runCLIWithExtension(t, handler, "page", "open", "--url", "https://example.com/sub", "--tab-id", "42")
	if err != nil {
		t.Fatalf("err: %v stderr=%s", err, stderr)
	}
	var out pageOpenResult
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("decode: %v stdout=%q", err, stdout)
	}
	if out.TabID != 42 || out.URL != "https://example.com/sub" || out.Title != "Sub" {
		t.Errorf("got %+v", out)
	}
}

func TestCLIPageOpenRequiresURL(t *testing.T) {
	called := false
	handler := func(j jobs.Job) jobs.Result {
		called = true
		return jobs.Result{Ok: true, Value: json.RawMessage(`{}`)}
	}
	_, _, err := runCLIWithExtension(t, handler, "page", "open")
	if err == nil {
		t.Fatal("expected error")
	}
	if called {
		t.Error("handler should not have been called")
	}
}

func TestCLIPageClose(t *testing.T) {
	handler := func(j jobs.Job) jobs.Result {
		if j.Kind != "tabs.close" {
			return jobs.Result{Ok: false, Error: "wrong kind: " + j.Kind}
		}
		var p struct {
			TabID int `json:"tab_id"`
		}
		if err := json.Unmarshal(j.Payload, &p); err != nil {
			return jobs.Result{Ok: false, Error: "unmarshal: " + err.Error()}
		}
		if p.TabID != 42 {
			return jobs.Result{Ok: false, Error: "unexpected tab_id"}
		}
		v, _ := json.Marshal(map[string]any{
			"tab_id": 42,
			"closed": true,
		})
		return jobs.Result{Ok: true, Value: v}
	}
	stdout, stderr, err := runCLIWithExtension(t, handler, "page", "close", "--tab-id", "42")
	if err != nil {
		t.Fatalf("err: %v stderr=%s", err, stderr)
	}
	var out pageCloseResult
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("decode: %v stdout=%q", err, stdout)
	}
	if out.TabID != 42 || !out.Closed {
		t.Errorf("got %+v", out)
	}
}

func TestCLIPageCloseRequiresTabID(t *testing.T) {
	called := false
	handler := func(j jobs.Job) jobs.Result {
		called = true
		return jobs.Result{Ok: true, Value: json.RawMessage(`{}`)}
	}
	_, _, err := runCLIWithExtension(t, handler, "page", "close")
	if err == nil {
		t.Fatal("expected error")
	}
	if called {
		t.Error("handler should not have been called")
	}
}

func TestCLIPageOpenFailureReportsError(t *testing.T) {
	handler := func(j jobs.Job) jobs.Result {
		return jobs.Result{Ok: false, Error: "cannot navigate feed tab (x.com/home)"}
	}
	_, stderr, err := runCLIWithExtension(t, handler, "page", "open", "--url", "https://example.com", "--tab-id", "1")
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "cannot navigate feed tab (x.com/home)") &&
		!strings.Contains(stderr, "cannot navigate feed tab (x.com/home)") {
		t.Errorf("expected feed tab error, got err=%v stderr=%s", err, stderr)
	}
}

func TestCLIPageOpenWindow(t *testing.T) {
	handler := func(j jobs.Job) jobs.Result {
		if j.Kind != "tabs.open" {
			return jobs.Result{Ok: false, Error: "wrong kind: " + j.Kind}
		}
		var p struct {
			URL        string `json:"url"`
			Window     bool   `json:"window"`
			Background bool   `json:"background"`
		}
		if err := json.Unmarshal(j.Payload, &p); err != nil {
			return jobs.Result{Ok: false, Error: "unmarshal: " + err.Error()}
		}
		if p.URL != "https://example.com/win" || !p.Window || !p.Background {
			return jobs.Result{Ok: false, Error: "unexpected payload"}
		}
		v, _ := json.Marshal(map[string]any{
			"tab_id":    88,
			"window_id": 99,
			"url":       "https://example.com/win",
			"title":     "Window Example",
		})
		return jobs.Result{Ok: true, Value: v}
	}
	stdout, stderr, err := runCLIWithExtension(t, handler, "page", "open", "--url", "https://example.com/win", "--window")
	if err != nil {
		t.Fatalf("err: %v stderr=%s", err, stderr)
	}
	var out pageOpenResult
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("decode: %v stdout=%q", err, stdout)
	}
	if out.TabID != 88 || out.WindowID != 99 || out.URL != "https://example.com/win" || out.Title != "Window Example" {
		t.Errorf("got %+v", out)
	}
}

func TestCLIPageScrollBy(t *testing.T) {
	handler := func(j jobs.Job) jobs.Result {
		if j.Kind != "page.scroll" {
			return jobs.Result{Ok: false, Error: "wrong kind: " + j.Kind}
		}
		var p struct {
			Tab struct {
				TabID int `json:"tab_id"`
			} `json:"tab"`
			By int `json:"by"`
		}
		if err := json.Unmarshal(j.Payload, &p); err != nil {
			return jobs.Result{Ok: false, Error: "unmarshal: " + err.Error()}
		}
		if p.Tab.TabID != 42 || p.By != 600 {
			return jobs.Result{Ok: false, Error: fmt.Sprintf("unexpected payload: %+v", p)}
		}
		v, _ := json.Marshal(map[string]any{
			"tab_id":        42,
			"scroll_y":      600,
			"scroll_height": 2400,
		})
		return jobs.Result{Ok: true, Value: v}
	}
	stdout, stderr, err := runCLIWithExtension(t, handler, "page", "scroll", "--tab-id", "42", "--by", "600")
	if err != nil {
		t.Fatalf("err: %v stderr=%s", err, stderr)
	}
	var out pageScrollResult
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("decode: %v stdout=%q", err, stdout)
	}
	if out.TabID != 42 || out.ScrollY != 600 || out.ScrollHeight != 2400 {
		t.Errorf("got %+v", out)
	}
}

func TestCLIPageScrollToBottom(t *testing.T) {
	handler := func(j jobs.Job) jobs.Result {
		if j.Kind != "page.scroll" {
			return jobs.Result{Ok: false, Error: "wrong kind: " + j.Kind}
		}
		var p struct {
			Tab struct {
				TabID int `json:"tab_id"`
			} `json:"tab"`
			ToBottom bool `json:"to_bottom"`
		}
		if err := json.Unmarshal(j.Payload, &p); err != nil {
			return jobs.Result{Ok: false, Error: "unmarshal: " + err.Error()}
		}
		if p.Tab.TabID != 42 || !p.ToBottom {
			return jobs.Result{Ok: false, Error: fmt.Sprintf("unexpected payload: %+v", p)}
		}
		v, _ := json.Marshal(map[string]any{
			"tab_id":        42,
			"scroll_y":      2400,
			"scroll_height": 2400,
		})
		return jobs.Result{Ok: true, Value: v}
	}
	stdout, stderr, err := runCLIWithExtension(t, handler, "page", "scroll", "--tab-id", "42", "--to-bottom")
	if err != nil {
		t.Fatalf("err: %v stderr=%s", err, stderr)
	}
	var out pageScrollResult
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("decode: %v stdout=%q", err, stdout)
	}
	if out.TabID != 42 || out.ScrollY != 2400 || out.ScrollHeight != 2400 {
		t.Errorf("got %+v", out)
	}
}

func TestCLIPageScrollRequiresTabID(t *testing.T) {
	called := false
	handler := func(j jobs.Job) jobs.Result {
		called = true
		return jobs.Result{Ok: true, Value: json.RawMessage(`{}`)}
	}
	_, _, err := runCLIWithExtension(t, handler, "page", "scroll")
	if err == nil {
		t.Fatal("expected error")
	}
	if called {
		t.Error("handler should not have been called")
	}
}

func TestCLIPageOpenWithFocus(t *testing.T) {
	handler := func(j jobs.Job) jobs.Result {
		if j.Kind != "tabs.open" {
			return jobs.Result{Ok: false, Error: "wrong kind: " + j.Kind}
		}
		var p struct {
			URL   string `json:"url"`
			Focus bool   `json:"focus"`
		}
		if err := json.Unmarshal(j.Payload, &p); err != nil {
			return jobs.Result{Ok: false, Error: "unmarshal: " + err.Error()}
		}
		if p.URL != "https://example.com/focus" || !p.Focus {
			return jobs.Result{Ok: false, Error: "unexpected payload"}
		}
		v, _ := json.Marshal(map[string]any{
			"tab_id":    12,
			"window_id": 34,
			"url":       "https://example.com/focus",
			"title":     "Focused",
		})
		return jobs.Result{Ok: true, Value: v}
	}
	stdout, stderr, err := runCLIWithExtension(t, handler, "page", "open", "--url", "https://example.com/focus", "--focus")
	if err != nil {
		t.Fatalf("err: %v stderr=%s", err, stderr)
	}
	var out pageOpenResult
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("decode: %v stdout=%q", err, stdout)
	}
	if out.TabID != 12 || out.WindowID != 34 || out.URL != "https://example.com/focus" {
		t.Errorf("got %+v", out)
	}
}

func TestCLIPageFocus(t *testing.T) {
	handler := func(j jobs.Job) jobs.Result {
		if j.Kind != "window.focus" {
			return jobs.Result{Ok: false, Error: "wrong kind: " + j.Kind}
		}
		var p struct {
			TabID int `json:"tab_id"`
		}
		if err := json.Unmarshal(j.Payload, &p); err != nil {
			return jobs.Result{Ok: false, Error: "unmarshal: " + err.Error()}
		}
		if p.TabID != 42 {
			return jobs.Result{Ok: false, Error: "unexpected tab_id"}
		}
		v, _ := json.Marshal(map[string]any{
			"tab_id":    42,
			"window_id": 100,
			"focused":   true,
		})
		return jobs.Result{Ok: true, Value: v}
	}
	stdout, stderr, err := runCLIWithExtension(t, handler, "page", "focus", "--tab-id", "42")
	if err != nil {
		t.Fatalf("err: %v stderr=%s", err, stderr)
	}
	var out pageFocusResult
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("decode: %v stdout=%q", err, stdout)
	}
	if out.TabID != 42 || out.WindowID != 100 || !out.Focused {
		t.Errorf("got %+v", out)
	}
}

func TestCLIPageFocusRequiresTabID(t *testing.T) {
	called := false
	handler := func(j jobs.Job) jobs.Result {
		called = true
		return jobs.Result{Ok: true, Value: json.RawMessage(`{}`)}
	}
	_, _, err := runCLIWithExtension(t, handler, "page", "focus")
	if err == nil {
		t.Fatal("expected error")
	}
	if called {
		t.Error("handler should not have been called")
	}
}

func TestCLIPageUnfocus(t *testing.T) {
	handler := func(j jobs.Job) jobs.Result {
		if j.Kind != "window.unfocus" {
			return jobs.Result{Ok: false, Error: "wrong kind: " + j.Kind}
		}
		var p struct {
			TabID int `json:"tab_id"`
		}
		if err := json.Unmarshal(j.Payload, &p); err != nil {
			return jobs.Result{Ok: false, Error: "unmarshal: " + err.Error()}
		}
		if p.TabID != 42 {
			return jobs.Result{Ok: false, Error: "unexpected tab_id"}
		}
		v, _ := json.Marshal(map[string]any{
			"tab_id":    42,
			"window_id": 100,
			"focused":   false,
		})
		return jobs.Result{Ok: true, Value: v}
	}
	stdout, stderr, err := runCLIWithExtension(t, handler, "page", "unfocus", "--tab-id", "42")
	if err != nil {
		t.Fatalf("err: %v stderr=%s", err, stderr)
	}
	var out pageFocusResult
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("decode: %v stdout=%q", err, stdout)
	}
	if out.TabID != 42 || out.WindowID != 100 || out.Focused {
		t.Errorf("got %+v", out)
	}
}

func TestCLIPageUnfocusRequiresTabID(t *testing.T) {
	called := false
	handler := func(j jobs.Job) jobs.Result {
		called = true
		return jobs.Result{Ok: true, Value: json.RawMessage(`{}`)}
	}
	_, _, err := runCLIWithExtension(t, handler, "page", "unfocus")
	if err == nil {
		t.Fatal("expected error")
	}
	if called {
		t.Error("handler should not have been called")
	}
}

func TestCLIPageCapture(t *testing.T) {
	tests := []struct {
		name         string
		args         []string
		handler      func(j jobs.Job) jobs.Result
		wantOk       bool
		wantErr      bool
		wantBody     string
		wantTabID    int
		wantCaptured int
	}{
		{
			name: "success default flags",
			args: []string{"page", "capture", "--url", "https://x.com/user/status/123", "--match", "TweetDetail"},
			handler: func(j jobs.Job) jobs.Result {
				if j.Kind != "page.capture" {
					return jobs.Result{Ok: false, Error: "wrong kind: " + j.Kind}
				}
				var p struct {
					URL     string `json:"url"`
					Match   string `json:"match"`
					KeepTab bool   `json:"keep_tab"`
					TabID   int    `json:"tab_id"`
				}
				if err := json.Unmarshal(j.Payload, &p); err != nil {
					return jobs.Result{Ok: false, Error: "unmarshal: " + err.Error()}
				}
				if p.URL != "https://x.com/user/status/123" || p.Match != "TweetDetail" || p.KeepTab || p.TabID != 0 {
					return jobs.Result{Ok: false, Error: fmt.Sprintf("unexpected payload: %+v", p)}
				}
				v, _ := json.Marshal(map[string]any{
					"ok":     true,
					"tab_id": 10,
					"url":    "https://x.com/i/api/graphql/abc/TweetDetail",
					"status": 200,
					"body":   `{"data":{"threaded_conversation_with_injections_v2":{}}}`,
				})
				return jobs.Result{Ok: true, Value: v}
			},
			wantOk:    true,
			wantErr:   false,
			wantBody:  `{"data":{"threaded_conversation_with_injections_v2":{}}}`,
			wantTabID: 10,
		},
		{
			name: "success with keep-tab and tab-id",
			args: []string{"page", "capture", "--url", "https://x.com/user/status/456", "--match", "TweetDetail", "--keep-tab", "--tab-id", "55"},
			handler: func(j jobs.Job) jobs.Result {
				var p struct {
					URL     string `json:"url"`
					KeepTab bool   `json:"keep_tab"`
					TabID   int    `json:"tab_id"`
				}
				_ = json.Unmarshal(j.Payload, &p)
				if !p.KeepTab || p.TabID != 55 {
					return jobs.Result{Ok: false, Error: fmt.Sprintf("unexpected payload: %+v", p)}
				}
				v, _ := json.Marshal(map[string]any{
					"ok":     true,
					"tab_id": 55,
					"url":    "https://x.com/i/api/graphql/def/TweetDetail",
					"status": 200,
					"body":   `{"data":{}}`,
				})
				return jobs.Result{Ok: true, Value: v}
			},
			wantOk:    true,
			wantErr:   false,
			wantBody:  `{"data":{}}`,
			wantTabID: 55,
		},
		{
			name: "timeout failure returns non-zero and prints captured urls",
			args: []string{"page", "capture", "--url", "https://x.com/user/status/789", "--match", "TweetDetail"},
			handler: func(j jobs.Job) jobs.Result {
				v, _ := json.Marshal(map[string]any{
					"ok":       false,
					"error":    "capture timeout",
					"tab_id":   10,
					"captured": []string{"https://x.com/i/api/graphql/xyz/Other"},
				})
				return jobs.Result{Ok: false, Error: "capture timeout", Value: v}
			},
			wantOk:       false,
			wantErr:      true,
			wantTabID:    10,
			wantCaptured: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, err := runCLIWithExtension(t, tc.handler, tc.args...)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error, got nil (stderr=%s)", stderr)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v stderr=%s", err, stderr)
			}
			var out map[string]any
			if err := json.Unmarshal([]byte(stdout), &out); err != nil {
				t.Fatalf("decode stdout: %v stdout=%q", err, stdout)
			}
			if out["ok"] != tc.wantOk {
				t.Errorf("ok = %v, want %v", out["ok"], tc.wantOk)
			}
			if tc.wantTabID != 0 && int(out["tab_id"].(float64)) != tc.wantTabID {
				t.Errorf("tab_id = %v, want %d", out["tab_id"], tc.wantTabID)
			}
			if tc.wantBody != "" && out["body"] != tc.wantBody {
				t.Errorf("body = %q, want %q", out["body"], tc.wantBody)
			}
			if tc.wantCaptured > 0 {
				captured, ok := out["captured"].([]any)
				if !ok || len(captured) != tc.wantCaptured {
					t.Errorf("captured = %+v, want len %d", out["captured"], tc.wantCaptured)
				}
			}
		})
	}
}

func TestCLIPageCaptureValidation(t *testing.T) {
	called := false
	handler := func(j jobs.Job) jobs.Result {
		called = true
		return jobs.Result{Ok: true, Value: json.RawMessage(`{}`)}
	}

	// Missing --url
	_, _, err := runCLIWithExtension(t, handler, "page", "capture", "--match", "TweetDetail")
	if err == nil {
		t.Error("expected error for missing --url")
	}

	// Empty --match
	_, _, err = runCLIWithExtension(t, handler, "page", "capture", "--url", "https://x.com", "--match", "")
	if err == nil {
		t.Error("expected error for empty --match")
	}

	// Negative --tab-id
	_, _, err = runCLIWithExtension(t, handler, "page", "capture", "--url", "https://x.com", "--tab-id", "-1")
	if err == nil {
		t.Error("expected error for negative --tab-id")
	}

	if called {
		t.Error("handler should not have been called during validation failure")
	}
}

func TestCLIPageCaptures(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		handler   func(j jobs.Job) jobs.Result
		wantCount int
		wantErr   bool
	}{
		{
			name: "list all captures for tab",
			args: []string{"page", "captures", "--tab-id", "42"},
			handler: func(j jobs.Job) jobs.Result {
				if j.Kind != "page.captures" {
					return jobs.Result{Ok: false, Error: "wrong kind: " + j.Kind}
				}
				var p struct {
					TabID int    `json:"tab_id"`
					Match string `json:"match"`
				}
				if err := json.Unmarshal(j.Payload, &p); err != nil {
					return jobs.Result{Ok: false, Error: "unmarshal: " + err.Error()}
				}
				if p.TabID != 42 || p.Match != "" {
					return jobs.Result{Ok: false, Error: fmt.Sprintf("unexpected payload: %+v", p)}
				}
				v, _ := json.Marshal([]map[string]any{
					{"url": "https://x.com/i/api/graphql/1/TweetDetail", "status": 200, "ts": 1000},
					{"url": "https://x.com/i/api/graphql/2/HomeTimeline", "status": 200, "ts": 1050},
				})
				return jobs.Result{Ok: true, Value: v}
			},
			wantCount: 2,
		},
		{
			name: "filter captures by match",
			args: []string{"page", "captures", "--tab-id", "42", "--match", "TweetDetail"},
			handler: func(j jobs.Job) jobs.Result {
				var p struct {
					TabID int    `json:"tab_id"`
					Match string `json:"match"`
				}
				_ = json.Unmarshal(j.Payload, &p)
				if p.TabID != 42 || p.Match != "TweetDetail" {
					return jobs.Result{Ok: false, Error: fmt.Sprintf("unexpected payload: %+v", p)}
				}
				v, _ := json.Marshal([]map[string]any{
					{"url": "https://x.com/i/api/graphql/1/TweetDetail", "status": 200, "ts": 1000},
				})
				return jobs.Result{Ok: true, Value: v}
			},
			wantCount: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, err := runCLIWithExtension(t, tc.handler, tc.args...)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error, got nil (stderr=%s)", stderr)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v stderr=%s", err, stderr)
			}
			var out []map[string]any
			if err := json.Unmarshal([]byte(stdout), &out); err != nil {
				t.Fatalf("decode stdout: %v stdout=%q", err, stdout)
			}
			if len(out) != tc.wantCount {
				t.Errorf("got %d captures, want %d", len(out), tc.wantCount)
			}
		})
	}
}

func TestCLIPageCapturesRequiresTabID(t *testing.T) {
	called := false
	handler := func(j jobs.Job) jobs.Result {
		called = true
		return jobs.Result{Ok: true, Value: json.RawMessage(`{}`)}
	}
	_, _, err := runCLIWithExtension(t, handler, "page", "captures")
	if err == nil {
		t.Fatal("expected error")
	}
	if called {
		t.Error("handler should not have been called")
	}
}

// silence unused-import warnings in case future tests drop a dep.
var _ = client.New
var _ = time.Second
