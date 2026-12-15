package github

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFindSpekRFCByArtifactID(t *testing.T) {
	const umbrella = `<!-- spek:publish name=w artifact_id=spk_1 target=github -->`
	const child = `<!-- spek:publish name=w artifact_id=spk_1 target=github task=t1 -->`
	var issues []map[string]any
	var subs []map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues":
			_ = json.NewEncoder(w).Encode(issues)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/10/sub_issues":
			_ = json.NewEncoder(w).Encode(subs)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClientForTest(srv.URL, "o", []string{"r"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx := context.Background()

	// Empty artifact id returns not found without API calls.
	if _, found, err := c.FindSpekRFCByArtifactID(ctx, "o/r", ""); err != nil || found {
		t.Fatalf("empty artifact id = found:%v err:%v", found, err)
	}

	// No matching RFC.
	issues = []map[string]any{
		{"number": 9, "id": 90, "title": "Other", "body": "plain"},
	}
	if _, found, err := c.FindSpekRFCByArtifactID(ctx, "o/r", "spk_1"); err != nil || found {
		t.Fatalf("absent artifact = found:%v err:%v", found, err)
	}

	// Umbrella without children.
	issues = []map[string]any{
		{"number": 10, "id": 100, "title": "[dashboard] RFC: W", "body": "Spec\n" + umbrella, "html_url": "https://github.com/o/r/issues/10"},
	}
	got, found, err := c.FindSpekRFCByArtifactID(ctx, "o/r", "spk_1")
	if err != nil || !found || got.Number != 10 || got.HasFiledChildren {
		t.Fatalf("umbrella without children = %+v found:%v err:%v", got, found, err)
	}

	// Umbrella with native sub-issue.
	subs = []map[string]any{{"number": 11, "state": "open"}}
	got, found, err = c.FindSpekRFCByArtifactID(ctx, "o/r", "spk_1")
	if err != nil || !found || !got.HasFiledChildren {
		t.Fatalf("umbrella with sub-issue = %+v found:%v err:%v", got, found, err)
	}

	// Umbrella with child marker only (no native sub-issue).
	subs = nil
	issues = append(issues, map[string]any{"number": 12, "id": 120, "title": "Child", "body": "Do\n" + child})
	got, found, err = c.FindSpekRFCByArtifactID(ctx, "o/r", "spk_1")
	if err != nil || !found || !got.HasFiledChildren {
		t.Fatalf("umbrella with child marker = %+v found:%v err:%v", got, found, err)
	}
}

func TestEditSessionPublishRFC(t *testing.T) {
	var patchBody map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch && r.URL.Path == "/repos/o/r/issues/10" {
			_ = json.NewDecoder(r.Body).Decode(&patchBody)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"number":10}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	c := NewClientForTest(srv.URL, "o", []string{"r"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := c.EditSessionPublishRFC(context.Background(), "o/r", 10, "RFC: W", "Updated spec"); err != nil {
		t.Fatalf("EditSessionPublishRFC = %v", err)
	}
	if !strings.HasPrefix(patchBody["title"], "[dashboard] ") || patchBody["body"] != "Updated spec" {
		t.Fatalf("patch = %+v", patchBody)
	}
}
