package dashboard

import (
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/spekmarker"
)

func revisionFeatureBody(title string, plan ...map[string]any) map[string]any {
	return map[string]any{
		"kind": "feature",
		"rfc": map[string]string{
			"title": title,
			"body":  "The spec.\n\n<!-- spek:publish name=widget artifact_id=hive/spec/widget target=github -->",
		},
		"plan": plan,
	}
}

// Re-publishing a feature finds its parent by artifact, not title: an
// unchanged retry reuses the family, and a changed plan after children were
// filed is refused with 409 naming the parent, with no write and the
// original plan intact (hivecommons/hive#23703).
func TestSessionPublishFeatureRevisionIsDetectedByArtifact(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	taskA := map[string]any{"id": "a", "title": "Task A", "body": "Do A."}
	taskB := map[string]any{"id": "b", "title": "Task B", "body": "Do B.", "depends_on": []string{"a"}}
	taskC := map[string]any{"id": "c", "title": "Task C", "body": "Do C.", "depends_on": []string{"a"}}

	if rec := e.publishReq(t, callerRW, id, revisionFeatureBody("Widget", taskA, taskB), nil); rec.Code != http.StatusCreated {
		t.Fatalf("first publish = %d %s, want 201", rec.Code, rec.Body.String())
	}
	gh.mu.Lock()
	gh.existing = map[string]int{}
	for n, is := range gh.stored {
		gh.existing[is.title] = n
	}
	stored := len(gh.stored)
	gh.mu.Unlock()

	rec := e.publishReq(t, callerRW, id, revisionFeatureBody("Widget", taskA, taskB), nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("unchanged retry = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"number":101`) {
		t.Errorf("unchanged retry did not reuse parent #101: %s", rec.Body.String())
	}
	gh.mu.Lock()
	if len(gh.stored) != stored {
		t.Errorf("unchanged retry filed new issues: %d stored, want %d", len(gh.stored), stored)
	}
	gh.mu.Unlock()

	before := gh.writes()
	rec = e.publishReq(t, callerRW, id, revisionFeatureBody("Widget, renamed", taskA, taskC), nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("changed plan after children = %d %s, want 409", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "#101") {
		t.Errorf("the conflict does not name the existing parent #101: %s", rec.Body.String())
	}
	if gh.writes() != before {
		t.Fatalf("refused revision wrote to GitHub: before=%d after=%d", before, gh.writes())
	}
	gh.mu.Lock()
	defer gh.mu.Unlock()
	got, found, err := spekmarker.ParsePlan(gh.stored[101].body)
	if !found || err != nil || len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Errorf("parent plan after the refused revision = %+v found:%v err:%v, want A+B", got, found, err)
	}
}

// An open RFC for the same spec is not turned into a feature issue.
func TestSessionPublishFeatureRefusesAnOpenRFCForTheSameSpec(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	gh.seedOpenIssue(60, "[spektacular] RFC: Widget", "The spec.\n\n<!-- spek:publish name=widget artifact_id=hive/spec/widget target=github -->")
	id := e.create(t, callerRW, "spec")
	rec := e.publishReq(t, callerRW, id, revisionFeatureBody("Widget",
		map[string]any{"id": "a", "title": "Task A", "body": "Do A."},
		map[string]any{"id": "b", "title": "Task B", "body": "Do B."},
	), nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("feature over an open RFC = %d %s, want 409", rec.Code, rec.Body.String())
	}
	if gh.writes() != 0 {
		t.Fatalf("refused publish wrote to GitHub: %d", gh.writes())
	}
}
