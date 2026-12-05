package dashboard

import (
	"net/http"
	"testing"
)

// TestSandboxTimeoutFieldEditable covers the per-agent run deadline write
// path: a bounded value persists, and a value below the minimum is refused
// without changing the block (#21436).
func TestSandboxTimeoutFieldEditable(t *testing.T) {
	s, deps := apiServer(t)
	writableConfig(t, deps.Config)

	rec := doPut(s, "/api/config/agent/scanner/general", map[string]any{"sandboxTimeoutS": 5400})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d: %s", rec.Code, rec.Body.String())
	}
	if got := deps.Config.Agents["scanner"].Sandbox; got == nil || got.TimeoutS != 5400 {
		t.Fatalf("timeout not stored: %#v", got)
	}

	rec = doPut(s, "/api/config/agent/scanner/general", map[string]any{"sandboxTimeoutS": 30})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("below-minimum PUT = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if got := deps.Config.Agents["scanner"].Sandbox; got == nil || got.TimeoutS != 5400 {
		t.Fatalf("refused edit changed the timeout: %#v", got)
	}
}
