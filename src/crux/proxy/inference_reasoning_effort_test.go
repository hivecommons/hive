package proxy

import (
	"encoding/json"
	"testing"
)

// TestTranslateInferenceRequest_ReasoningEffort pins hivecommons/hive#21416:
// a litellm agent's chosen effort rides on every translated request as the
// OpenAI reasoning_effort field, and an unset effort omits the field so the
// gateway keeps its own default.
func TestTranslateInferenceRequest_ReasoningEffort(t *testing.T) {
	body := []byte(`{"model":"claude-opus-4-6","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`)

	decode := func(t *testing.T, out []byte) map[string]json.RawMessage {
		t.Helper()
		var m map[string]json.RawMessage
		if err := json.Unmarshal(out, &m); err != nil {
			t.Fatalf("unmarshal translated body: %v", err)
		}
		return m
	}

	route := &InferenceRoute{Backend: "litellm", Model: "gpt-6.2-sol", ReasoningEffort: "high"}
	out, _, err := translateInferenceRequest(body, route, "scanner")
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	m := decode(t, out)
	if got := string(m["reasoning_effort"]); got != `"high"` {
		t.Fatalf("reasoning_effort = %s, want \"high\" (body %s)", got, out)
	}
	if got := string(m["model"]); got != `"gpt-6.2-sol"` {
		t.Fatalf("model = %s, want the route model", got)
	}

	route.ReasoningEffort = ""
	out, _, err = translateInferenceRequest(body, route, "scanner")
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	if v, ok := decode(t, out)["reasoning_effort"]; ok {
		t.Fatalf("reasoning_effort = %s with no effort chosen, want the field omitted", v)
	}
}
