package proxy

import (
	"strings"
	"testing"
)

// hivecommons/hive#25523: the auth-failure log line carries the gateway's
// reason, one line, bounded, and never the presented key.
func TestInferenceAuthLogCause(t *testing.T) {
	const key = "hive-internal-key-material-z3U="
	t.Run("reason kept", func(t *testing.T) {
		body := []byte("{\"error\":{\"message\":\"LiteLLM Virtual Key expected.\n expected to start with 'sk-'.\",\"code\":\"401\"}}")
		got := inferenceAuthLogCause(key, body)
		if !strings.Contains(got, "expected to start with 'sk-'") {
			t.Fatalf("reason dropped: %q", got)
		}
		if strings.Contains(got, "\n") {
			t.Fatalf("cause not one line: %q", got)
		}
	})
	t.Run("echoed key redacted", func(t *testing.T) {
		body := []byte(`{"error":{"message":"Received=` + key + `, invalid"}}`)
		got := inferenceAuthLogCause(key, body)
		if strings.Contains(got, key) || !strings.Contains(got, "[redacted]") {
			t.Fatalf("key not redacted: %q", got)
		}
	})
	t.Run("bounded", func(t *testing.T) {
		got := inferenceAuthLogCause("", []byte(strings.Repeat("a ", 1000)))
		if len(got) > inferenceAuthCauseMax+len("...") {
			t.Fatalf("cause length %d exceeds bound", len(got))
		}
	})
	t.Run("empty body", func(t *testing.T) {
		if got := inferenceAuthLogCause(key, nil); got != "" {
			t.Fatalf("want empty cause, got %q", got)
		}
	})
}
