package intent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func fakeJev(t *testing.T, status int, noul float64, gotBody *map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("Authorization = %q", got)
		}
		if gotBody != nil {
			_ = json.NewDecoder(r.Body).Decode(gotBody)
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": map[string]any{"coherent": map[string]any{"type": "noul", "noul": noul}},
		})
	}))
}

func newChecker(url string, key string) *Checker {
	c := New()
	c.Endpoint = url
	c.ResolveKey = func() string { return key }
	return c
}

func TestCheckSendsStructuredStateAndPasses(t *testing.T) {
	var body map[string]any
	srv := fakeJev(t, 200, 0.95, &body)
	defer srv.Close()

	v := newChecker(srv.URL, "test-key").Check(context.Background(), "mail.google.com", "flight refund receipt")
	if !v.Available || !v.Coherent || v.Probability != 0.95 {
		t.Fatalf("verdict = %+v", v)
	}
	state, _ := body["state"].(map[string]any)
	if state["app_name"] != "mail.google.com" || state["reason"] != "flight refund receipt" {
		t.Fatalf("state = %#v", body["state"])
	}
}

func TestCheckBelowThresholdFails(t *testing.T) {
	srv := fakeJev(t, 200, 0.3, nil)
	defer srv.Close()

	v := newChecker(srv.URL, "test-key").Check(context.Background(), "Slack", "bored")
	if !v.Available || v.Coherent {
		t.Fatalf("verdict = %+v", v)
	}
}

func TestCheckUnavailableFailsOpenSignal(t *testing.T) {
	if v := newChecker("http://unused", "").Check(context.Background(), "Slack", "x"); v.Available {
		t.Fatalf("no key: verdict = %+v", v)
	}

	srv := fakeJev(t, 500, 0, nil)
	defer srv.Close()
	if v := newChecker(srv.URL, "test-key").Check(context.Background(), "Slack", "x"); v.Available {
		t.Fatalf("HTTP 500: verdict = %+v", v)
	}
}
