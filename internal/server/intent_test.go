package server

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/ketan0/attend/internal/intent"
)

type fakeIntent struct{ target, reason string }

func (f *fakeIntent) Check(_ context.Context, target, reason string) intent.Verdict {
	f.target, f.reason = target, reason
	return intent.Verdict{Available: true, Coherent: true, Probability: 0.9}
}

func TestIntentCheckEndpoint(t *testing.T) {
	srv, hs := newTestServer(t)
	fake := &fakeIntent{}
	srv.Intent = fake

	resp, raw := doJSON(t, "POST", hs.URL+"/v1/intent/check",
		IntentCheckRequest{Target: "mail.google.com", Reason: "refund receipt"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %s", resp.StatusCode, raw)
	}
	var v intent.Verdict
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !v.Available || !v.Coherent || fake.target != "mail.google.com" || fake.reason != "refund receipt" {
		t.Fatalf("verdict = %+v, fake = %+v", v, fake)
	}
}

func TestIntentCheckRequiresTargetAndReason(t *testing.T) {
	srv, hs := newTestServer(t)
	srv.Intent = &fakeIntent{}
	resp, _ := doJSON(t, "POST", hs.URL+"/v1/intent/check", IntentCheckRequest{Target: "Slack"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
}

func TestIntentCheckWithoutCheckerIsUnavailable(t *testing.T) {
	srv, hs := newTestServer(t)
	srv.Intent = nil
	_, raw := doJSON(t, "POST", hs.URL+"/v1/intent/check", IntentCheckRequest{Target: "Slack", Reason: "x"})
	var v intent.Verdict
	_ = json.Unmarshal(raw, &v)
	if v.Available {
		t.Fatalf("verdict = %+v, want unavailable", v)
	}
}
