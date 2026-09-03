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

// silence unused-import warnings in case future tests drop a dep.
var _ = client.New
var _ = time.Second
