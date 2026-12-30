package adminmcp

import (
	"context"
	"strings"
	"testing"
)

func TestFeedbackReportArgsFromAppliesFormDefaults(t *testing.T) {
	got, err := FeedbackReportArgsFrom(map[string]any{"title": "Broken button", "description": "It does nothing."})
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "Broken button" || got.Description != "It does nothing." {
		t.Fatalf("args = %+v", got)
	}
	if got.RequestType != feedbackTypeBug || got.TargetRepo != feedbackTargetHive {
		t.Fatalf("defaults = %+v", got)
	}
	if !got.IncludeDiagnostics || got.IncludeProjectRepos {
		t.Fatalf("diagnostics defaults = %+v", got)
	}
}

func TestFeedbackReportArgsFromAcceptsExplicitValues(t *testing.T) {
	got, err := FeedbackReportArgsFrom(map[string]any{
		"title": "Dark mode", "description": "Please.",
		"request_type": "feature", "target_repo": "docs",
		"include_diagnostics": false, "include_project_repos": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.RequestType != feedbackTypeFeature || got.TargetRepo != feedbackTargetDocs || got.IncludeDiagnostics || !got.IncludeProjectRepos {
		t.Fatalf("args = %+v", got)
	}
}

func TestFeedbackReportArgsFromRejectsInvalidInput(t *testing.T) {
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"missing title", map[string]any{"description": "d"}, "title is required"},
		{"missing description", map[string]any{"title": "t"}, "description is required"},
		{"long title", map[string]any{"title": strings.Repeat("x", 201), "description": "d"}, "200 characters or fewer"},
		{"bad type", map[string]any{"title": "t", "description": "d", "request_type": "complaint"}, "request_type must be bug or feature"},
		{"bad target", map[string]any{"title": "t", "description": "d", "target_repo": "web"}, "target_repo must be hive or docs"},
		{"unknown key", map[string]any{"title": "t", "description": "d", "screenshots": []any{}}, "unsupported field"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := FeedbackReportArgsFrom(tc.args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestFeedbackBundleStoreOpPreviewPostsTheFormEndpoint(t *testing.T) {
	op := feedbackBundleStoreOp{}
	preview, err := op.Preview(context.Background(), map[string]any{
		"title": "Broken button", "description": "It does nothing.", "request_type": "bug",
	})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Operation != WriteOpFeedbackBundleStore {
		t.Fatalf("operation = %s", preview.Operation)
	}
	if preview.Request.Method != "POST" || preview.Request.Path != "/api/feedback/report" {
		t.Fatalf("request = %s %s", preview.Request.Method, preview.Request.Path)
	}
	body, _ := preview.Request.Body.(map[string]any)
	if body["title"] != "Broken button" || body["request_type"] != "bug" || body["target_repo"] != "hive" {
		t.Fatalf("body = %#v", body)
	}
	if body["include_diagnostics"] != true || body["include_project_repos"] != false {
		t.Fatalf("body flags = %#v", body)
	}
	if _, ok := body["diagnostics"]; ok {
		t.Fatalf("the op must not send diagnostics it typed itself: %#v", body)
	}
	for _, want := range []string{"hive-feedback", "No issue is created", "feedback_submit"} {
		if !strings.Contains(strings.Join(preview.Effects, "\n")+preview.WideningDisclosure, want) {
			t.Fatalf("preview missing %q:\n%+v", want, preview)
		}
	}
	// The caller is told how to see what the bundle will contain first.
	if preview.Details["preview_tool"] != ToolFeedbackReportPrepare {
		t.Fatalf("details = %#v", preview.Details)
	}
}

func TestFeedbackBundleStoreOpPreviewNamesDocsTarget(t *testing.T) {
	preview, err := feedbackBundleStoreOp{}.Preview(context.Background(), map[string]any{
		"title": "Typo", "description": "In the guide.", "target_repo": "docs", "include_diagnostics": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Target != "hivecommons/docs" {
		t.Fatalf("target = %s", preview.Target)
	}
	if !strings.Contains(preview.WideningDisclosure, "hivecommons/docs") {
		t.Fatalf("disclosure = %s", preview.WideningDisclosure)
	}
}

func TestFeedbackBundleStoreOpRegistered(t *testing.T) {
	if _, ok := DefaultWriteRegistry().Get(WriteOpFeedbackBundleStore); !ok {
		t.Fatalf("%s is not registered", WriteOpFeedbackBundleStore)
	}
}

func TestFeedbackReportPrepareToolIsARead(t *testing.T) {
	if !AllowedTool(ToolFeedbackReportPrepare) {
		t.Fatalf("%s is not an allowed tool", ToolFeedbackReportPrepare)
	}
	found := false
	for _, tool := range ToolsWithWritesEnabled(false) {
		if tool["name"] != ToolFeedbackReportPrepare {
			continue
		}
		found = true
		annotations, _ := tool["annotations"].(map[string]any)
		if annotations["readOnlyHint"] != true {
			t.Fatalf("annotations = %#v", annotations)
		}
		schema := tool["inputSchema"].(map[string]any)
		if schema["additionalProperties"] != false {
			t.Fatalf("schema = %#v", schema)
		}
		props := schema["properties"].(map[string]any)
		if _, ok := props["title"]; !ok {
			t.Fatalf("schema has no title: %#v", props)
		}
		required := strings.Join(schema["required"].([]string), ",")
		if required != "title,description" {
			t.Fatalf("required = %s", required)
		}
	}
	if !found {
		t.Fatalf("%s missing from tools/list", ToolFeedbackReportPrepare)
	}
}

func TestFeedbackPrepareRequestBodyValidatesAndShapes(t *testing.T) {
	body, err := FeedbackPrepareRequestBody(map[string]any{"title": "T", "description": "D", "request_type": "feature"})
	if err != nil {
		t.Fatal(err)
	}
	if body["request_type"] != "feature" || body["include_diagnostics"] != true {
		t.Fatalf("body = %#v", body)
	}
	if _, err := FeedbackPrepareRequestBody(map[string]any{"description": "no title"}); err == nil {
		t.Fatal("expected validation error")
	}
}
