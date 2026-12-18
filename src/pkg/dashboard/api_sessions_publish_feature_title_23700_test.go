package dashboard

import (
	"net/http"
	"testing"

	"github.com/hivecommons/hive/pkg/spekmarker"
)

// A one-task feature is worked on the feature issue itself, so its only task
// may carry the feature's own title; two tasks are two issues, so a repeated
// title is still refused (hivecommons/hive#23700).
func TestSessionPublishOneTaskFeatureMayShareTheFeatureTitle(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	body := map[string]any{
		"kind": "feature",
		"rfc": map[string]string{
			"title": "Add export",
			"body":  "The spec.\n\n<!-- spek:publish name=export artifact_id=spk_export target=github -->",
		},
		"plan": []map[string]any{{"id": "export", "title": " add  EXPORT ", "body": "Do it."}},
	}
	rec := e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("one-task feature titled like the feature = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(gh.creates) != 1 || len(gh.links) != 0 || len(gh.blockedBy) != 0 {
		t.Fatalf("creates=%d links=%d blockedBy=%d, want one issue and no sub-issue or blocked-by call", len(gh.creates), len(gh.links), len(gh.blockedBy))
	}
	if got := gh.creates[0].Title; got != "[spektacular] Add export" {
		t.Errorf("feature title = %q, want [spektacular] Add export", got)
	}
	plan, found, err := spekmarker.ParsePlan(gh.creates[0].Body)
	if !found || err != nil || len(plan) != 1 || plan[0].ID != "export" {
		t.Errorf("feature issue plan = %+v found:%v err:%v, want the one task", plan, found, err)
	}
	if m, ok := spekmarker.Parse(gh.creates[0].Body); !ok || !m.IsChild() {
		t.Errorf("one-task feature issue must carry a child spek marker, body:\n%s", gh.creates[0].Body)
	}

	body["plan"] = []map[string]any{
		{"id": "a", "title": "Add export", "body": "A."},
		{"id": "b", "title": "Wire export", "body": "B.", "depends_on": []string{"a"}},
	}
	before := gh.writes()
	if rec := e.publishReq(t, callerRW, id, body, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("two-task feature reusing the feature title = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if gh.writes() != before {
		t.Fatalf("refused publish wrote to GitHub: before=%d after=%d", before, gh.writes())
	}
}
