package adminmcp

import (
	"context"
	"strings"
	"testing"
)

func TestContributeAdmissionSetsTheModelPreference(t *testing.T) {
	p := newAdmissionProvider()
	h := admissionHandler(p)
	preview, id := admissionPreview(t, h, map[string]any{"model_preference": []any{" claude-*  gpt-5 ", ""}})
	effects := strings.Join(preview.Effects, "\n")
	for _, want := range []string{
		"contribute_model_preference: [none] → [claude-* gpt-5]",
		"group 1 [claude-opus-4-6, gpt-5]; no group (last) [qwen3-coder]",
		"applies at the next hand-out",
	} {
		if !strings.Contains(effects, want) {
			t.Errorf("effects lack %q:\n%s", want, effects)
		}
	}
	if !strings.HasPrefix(preview.WideningDisclosure, "No widening") {
		t.Errorf("disclosure = %s", preview.WideningDisclosure)
	}
	out, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id})
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"contribute_model_preference":["claude-* gpt-5"]}`
	if len(p.requests) != 1 || compactJSON(p.requests[0].Body) != want {
		t.Fatalf("writes = %+v, want one with %s", p.requests, want)
	}
	if got := compactJSON(out.(map[string]any)["after"]); got != want {
		t.Errorf("read-back = %s, want %s", got, want)
	}
	bad := map[string]any{"operation": WriteOpContributeAdmission, "args": map[string]any{"model_preference": []any{"/gpt-(/"}}}
	if _, err := h.PreviewWrite(context.Background(), bad); err == nil || !strings.Contains(err.Error(), "not a valid regular expression") {
		t.Errorf("an invalid pattern = %v, want it refused", err)
	}
}
