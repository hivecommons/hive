package adminmcp

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestFeedbackReportOpPreviewBuildsFormRequest(t *testing.T) {
	preview, err := (feedbackReportOp{}).Preview(context.Background(), map[string]any{
		"title":       "Dashboard widget crashes",
		"description": "The widget crashes when clicked.",
		"type":        "bug",
		"diagnostics": map[string]any{"version": "1.2.3", "include_project_repos": false},
	})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Operation != WriteOpFeedbackReport || preview.Target != "hivecommons/hive" {
		t.Fatalf("preview = %+v", preview)
	}
	if preview.Request.Method != http.MethodPost || preview.Request.Path != "/api/feedback/report" {
		t.Fatalf("request = %+v", preview.Request)
	}
	body, _ := preview.Request.Body.(map[string]any)
	if body["title"] != "Dashboard widget crashes" || body["request_type"] != "bug" || body["target_repo"] != "hive" {
		t.Fatalf("body = %+v", body)
	}
	if _, has := body["collect_diagnostics"]; has || body["include_diagnostics"] != true {
		t.Fatalf("body = %+v", body)
	}
	// The preview shows the same values the request sends.
	for name, holder := range map[string]map[string]any{"body": body, "details": preview.Details} {
		if diag, _ := holder["diagnostics"].(map[string]any); diag["version"] != "1.2.3" {
			t.Fatalf("%s diagnostics = %+v", name, holder["diagnostics"])
		}
	}
	// The preview must tell the caller the hive never creates the issue and
	// adds no diagnostics of its own.
	joined := strings.Join(preview.Effects, "\n")
	if !strings.Contains(joined, "the hive never creates the issue") || !strings.Contains(joined, "The hive adds no others.") {
		t.Fatalf("effects = %+v", preview.Effects)
	}
	if _, ok := preview.Details["diagnostics_fields"]; !ok {
		t.Fatalf("details carry no diagnostics disclosure: %+v", preview.Details)
	}
	if isWidening(preview) {
		t.Fatalf("feedback report preview must not be widening: %q", preview.WideningDisclosure)
	}
}

func TestFeedbackReportOpPreviewVariants(t *testing.T) {
	preview, err := (feedbackReportOp{}).Preview(context.Background(), map[string]any{
		"title":               "Docs search box",
		"description":         "Add a search box.",
		"type":                "feature",
		"target":              "docs",
		"include_diagnostics": false,
		"diagnostics":         map[string]any{"version": "1.2.3"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Target != "hivecommons/docs" {
		t.Fatalf("target = %q", preview.Target)
	}
	body, _ := preview.Request.Body.(map[string]any)
	if body["target_repo"] != "docs" || body["include_diagnostics"] != false {
		t.Fatalf("body = %+v", body)
	}
	if _, has := body["diagnostics"]; has {
		t.Fatalf("diagnostics must be omitted when include_diagnostics is false: %+v", body)
	}
	if _, ok := preview.Details["diagnostics_fields"]; ok {
		t.Fatalf("details must carry no diagnostics disclosure when they are left out")
	}
}

func TestFeedbackReportOpRefusesBadArgs(t *testing.T) {
	long := strings.Repeat("x", 201)
	longDescription := strings.Repeat("x", 5001)
	for _, args := range []map[string]any{
		{},
		{"description": "d", "type": "bug"},
		{"title": long, "description": "d", "type": "bug"},
		{"title": "t"},
		{"title": "t", "description": longDescription, "type": "bug"},
		{"title": "t", "description": "d"},
		{"title": "t", "description": "d", "type": "complaint"},
		{"title": "t", "description": "d", "type": "bug", "target": "hub"},
		{"title": "t", "description": "d", "type": "bug", "screenshots": []any{}},
		{"title": "t", "description": "d", "type": "bug", "include_diagnostics": true},
		{"title": "t", "description": "d", "type": "bug", "include_diagnostics": "false", "diagnostics": map[string]any{"version": "1"}},
		{"title": "t", "description": "d", "type": "bug", "diagnostics": map[string]any{}},
		{"title": "t", "description": "d", "type": "bug", "diagnostics": map[string]any{"include_project_repos": true}},
		{"title": "t", "description": "d", "type": "bug", "diagnostics": "yes"},
		{"title": "t", "description": "d", "type": "bug", "diagnostics": map[string]any{"browser_user_agent": "invented"}},
	} {
		if _, err := (feedbackReportOp{}).Preview(context.Background(), args); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}

func TestFeedbackReportOpPreviewAndConfirmThroughHandler(t *testing.T) {
	if _, ok := DefaultWriteRegistry().Get(WriteOpFeedbackReport); !ok {
		t.Fatalf("%s is not registered", WriteOpFeedbackReport)
	}
	p := &writeProvider{}
	h := NewHandler(p, WithWritesEnabled(true))
	_, id := capPreview(t, h, WriteOpFeedbackReport, map[string]any{
		"title":       "Dashboard widget crashes",
		"description": "The widget crashes when clicked.",
		"type":        "feature",
	})
	if len(p.requests) != 0 {
		t.Fatalf("preview wrote %v", p.requests)
	}
	if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if len(p.requests) != 1 || p.requests[0].Method != http.MethodPost || p.requests[0].Path != "/api/feedback/report" {
		t.Fatalf("requests = %+v", p.requests)
	}
	if got := compactJSON(p.requests[0].Body); !strings.Contains(got, `"include_diagnostics":false`) || !strings.Contains(got, `"request_type":"feature"`) {
		t.Fatalf("confirmed body = %s", got)
	}
}

func TestFeedbackPrepareBody(t *testing.T) {
	body, err := FeedbackPrepareBody(map[string]any{"title": "t", "description": "d", "type": "bug"})
	if err != nil {
		t.Fatal(err)
	}
	if body["request_type"] != "bug" || body["target_repo"] != "hive" || body["include_diagnostics"] != true || body["include_project_repos"] != false {
		t.Fatalf("body = %+v", body)
	}
	for _, args := range []map[string]any{
		{"description": "d", "type": "bug"},
		{"title": "t", "description": "d", "type": "bug", "include_diagnostics": "no"},
		{"title": "t", "description": "d", "type": "bug", "include_project_repos": 1},
		{"title": "t", "description": "d", "type": "bug", "diagnostics": map[string]any{}},
	} {
		if _, err := FeedbackPrepareBody(args); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}
