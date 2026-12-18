package adminmcp

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// review.settings accepts trusted_approval_satisfies
// (hivecommons/hive#24888, control hivecommons/hive#25031): the preview
// shows the absent (off) setting as false → true, sends only that field,
// and discloses that turning it on loosens the review gate.
func TestReviewSettingsTrustedApprovalSatisfiesPreview(t *testing.T) {
	p := reviewSettingsTestProvider()
	if _, ok := p.review["trusted_approval_satisfies"]; ok {
		t.Fatal("the fixture must not set trusted_approval_satisfies, so the preview reads it as off")
	}
	preview, _ := reviewSettingsPreview(t, reviewSettingsHandler(p), map[string]any{"trusted_approval_satisfies": true})
	if preview.Request.Method != http.MethodPut || preview.Request.Path != "/api/config/review" {
		t.Fatalf("request = %s %s", preview.Request.Method, preview.Request.Path)
	}
	if got, want := compactJSON(preview.Request.Body), `{"trusted_approval_satisfies":true}`; got != want {
		t.Fatalf("body = %s\nwant   %s", got, want)
	}
	changes := reviewSettingsChanges(t, preview)
	if len(changes) != 1 || changes["trusted_approval_satisfies"] != [2]string{"false", "true"} {
		t.Fatalf("changes = %v, want exactly trusted_approval_satisfies false → true", changes)
	}
	if !strings.HasPrefix(preview.WideningDisclosure, "Widening:") || !strings.Contains(preview.WideningDisclosure, "trusted_approval_satisfies turns on") {
		t.Fatalf("turning it on must be disclosed: %s", preview.WideningDisclosure)
	}
	if len(p.requests) != 0 {
		t.Fatalf("a preview wrote: %+v", p.requests)
	}
}

// Turning it back off after the write is not a widening change, and the
// confirm reports the field as the hive holds it.
func TestReviewSettingsTrustedApprovalSatisfiesConfirmOff(t *testing.T) {
	p := reviewSettingsTestProvider()
	p.onWrite = func(body any) {
		p.review["trusted_approval_satisfies"] = body.(map[string]any)["trusted_approval_satisfies"]
	}
	h := reviewSettingsHandler(p)
	_, id := reviewSettingsPreview(t, h, map[string]any{"trusted_approval_satisfies": true})
	out, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id})
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	res := out.(map[string]any)
	if res["type"] != "write_result" || res["after_error"] != nil {
		t.Fatalf("result = %#v", res)
	}
	if got, want := compactJSON(res["after"]), `{"trusted_approval_satisfies":true}`; got != want {
		t.Fatalf("after = %s, want %s", got, want)
	}

	preview, _ := reviewSettingsPreview(t, h, map[string]any{"trusted_approval_satisfies": false})
	if !strings.HasPrefix(preview.WideningDisclosure, "No widening:") {
		t.Fatalf("turning it off must not be a widening change: %s", preview.WideningDisclosure)
	}
	changes := reviewSettingsChanges(t, preview)
	if len(changes) != 1 || changes["trusted_approval_satisfies"] != [2]string{"true", "false"} {
		t.Fatalf("changes = %v, want exactly trusted_approval_satisfies true → false", changes)
	}
}
