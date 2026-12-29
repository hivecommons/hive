package adminmcp

import (
	"net/http"
	"strings"
	"testing"
)

// review.settings accepts operator_approval_labels.label_write
// (hivecommons/hive#27979): the preview shows the absent (off) setting as
// false → true, sends only that field, and discloses that turning it on is
// merge authority under the hive's account.
func TestReviewSettingsOperatorApprovalLabelsPreview(t *testing.T) {
	p := reviewSettingsTestProvider()
	if _, ok := p.review["operator_approval_labels"]; ok {
		t.Fatal("the fixture must not set operator_approval_labels, so the preview reads it as off")
	}
	preview, _ := reviewSettingsPreview(t, reviewSettingsHandler(p), map[string]any{"operator_approval_labels": map[string]any{"label_write": true}})
	if preview.Request.Method != http.MethodPut || preview.Request.Path != "/api/config/review" {
		t.Fatalf("request = %s %s", preview.Request.Method, preview.Request.Path)
	}
	if got, want := compactJSON(preview.Request.Body), `{"operator_approval_labels":{"label_write":true}}`; got != want {
		t.Fatalf("body = %s\nwant   %s", got, want)
	}
	changes := reviewSettingsChanges(t, preview)
	if len(changes) != 1 || changes["operator_approval_labels.label_write"] != [2]string{"false", "true"} {
		t.Fatalf("changes = %v, want exactly operator_approval_labels.label_write false → true", changes)
	}
	if !strings.HasPrefix(preview.WideningDisclosure, "Widening:") || !strings.Contains(preview.WideningDisclosure, "operator_approval_labels.label_write turns on") {
		t.Fatalf("turning it on must be disclosed: %s", preview.WideningDisclosure)
	}
	if len(p.requests) != 0 {
		t.Fatalf("a preview wrote: %+v", p.requests)
	}
}

// Turning it back off is not a widening change.
func TestReviewSettingsOperatorApprovalLabelsOffNotWidening(t *testing.T) {
	p := reviewSettingsTestProvider()
	p.review["operator_approval_labels"] = map[string]any{"label_write": true}
	preview, _ := reviewSettingsPreview(t, reviewSettingsHandler(p), map[string]any{"operator_approval_labels": map[string]any{"label_write": false}})
	if !strings.HasPrefix(preview.WideningDisclosure, "No widening:") {
		t.Fatalf("turning it off is not widening: %s", preview.WideningDisclosure)
	}
	if len(p.requests) != 0 {
		t.Fatalf("a preview wrote: %+v", p.requests)
	}
}
