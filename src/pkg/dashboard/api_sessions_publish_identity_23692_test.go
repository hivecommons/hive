package dashboard

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// seedOpenIssue stores an open issue the fake's dedupe returns for title.
func (f *fakePublishGH) seedOpenIssue(number int, title, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stored == nil {
		f.stored = map[int]fakeStoredIssue{}
	}
	if f.existing == nil {
		f.existing = map[string]int{}
	}
	f.stored[number] = fakeStoredIssue{number: number, id: int64(9000 + number), url: fmt.Sprintf("https://github.com/%s/issues/%d", publishTestRepo, number), title: title, body: body}
	f.existing[title] = number
}

func identityFeatureBody(artifact string, plan ...map[string]any) map[string]any {
	return map[string]any{
		"kind": "feature",
		"rfc": map[string]string{
			"title": "Add the " + artifact,
			"body":  "The spec.\n\n<!-- spek:publish name=" + artifact + " artifact_id=hive/spec/" + artifact + " target=github -->",
		},
		"plan": plan,
	}
}

// Another spec's open child that renders the same title, here only after
// the `[docs]` task-id tag is dropped, is never reused: the publish stops
// with 409 before noting, linking or blocking against it
// (hivecommons/hive#23692).
func TestSessionPublishFeatureNeverReusesAnotherSpecsChild(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	gh.seedOpenIssue(50, "[spektacular] Update docs", "Alpha docs.\n\n<!-- spek:publish name=alpha artifact_id=hive/spec/alpha target=github task=docs -->")
	id := e.create(t, callerRW, "spec")
	body := identityFeatureBody("beta",
		map[string]any{"id": "docs", "title": "[docs] Update docs", "body": "Beta docs."},
		map[string]any{"id": "ship", "title": "Ship beta", "body": "Ship.", "depends_on": []string{"docs"}},
	)
	rec := e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("publish over another spec's same-titled child = %d %s, want 409", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"number":50`) {
		t.Errorf("the response reports #50 as published: %s", rec.Body.String())
	}
	gh.mu.Lock()
	defer gh.mu.Unlock()
	for _, l := range gh.links {
		if l[1] == 9050 {
			t.Errorf("#50 was linked as a sub-issue: %v", gh.links)
		}
	}
	for _, b := range gh.blockedBy {
		if b[0] == 50 || b[1] == 9050 {
			t.Errorf("#50 was used in a blocked-by edge: %v", gh.blockedBy)
		}
	}
	if len(gh.notes) != 0 {
		t.Errorf("a publish note was posted on another spec's issue: %v", gh.notes)
	}
}

// Another spec's open parent with the same title is not reused either, and
// nothing is filed beneath it.
func TestSessionPublishFeatureNeverReusesAnotherSpecsParent(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	gh.seedOpenIssue(40, "[spektacular] Add the beta", "Alpha.\n\n<!-- spek:publish name=alpha artifact_id=hive/spec/alpha target=github -->")
	id := e.create(t, callerRW, "spec")
	body := identityFeatureBody("beta",
		map[string]any{"id": "a", "title": "One", "body": "One."},
		map[string]any{"id": "b", "title": "Two", "body": "Two.", "depends_on": []string{"a"}},
	)
	rec := e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("publish over another spec's same-titled parent = %d %s, want 409", rec.Code, rec.Body.String())
	}
	if len(gh.creates) != 1 || len(gh.links) != 0 || len(gh.blockedBy) != 0 || len(gh.notes) != 0 {
		t.Fatalf("creates=%d links=%d blockedBy=%d notes=%d, want only the refused parent create", len(gh.creates), len(gh.links), len(gh.blockedBy), len(gh.notes))
	}
}

// A genuine retry of the same spec reuses its own parent and children.
func TestSessionPublishFeatureRetryReusesItsOwnIssues(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	body := identityFeatureBody("gamma",
		map[string]any{"id": "a", "title": "One", "body": "One."},
		map[string]any{"id": "b", "title": "Two", "body": "Two.", "depends_on": []string{"a"}},
	)
	if rec := e.publishReq(t, callerRW, id, body, nil); rec.Code != http.StatusCreated {
		t.Fatalf("first publish = %d %s, want 201", rec.Code, rec.Body.String())
	}
	gh.mu.Lock()
	gh.existing = map[string]int{}
	for n, is := range gh.stored {
		gh.existing[is.title] = n
	}
	created := len(gh.stored)
	gh.mu.Unlock()

	rec := e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("retry = %d %s, want 201", rec.Code, rec.Body.String())
	}
	gh.mu.Lock()
	defer gh.mu.Unlock()
	if len(gh.stored) != created {
		t.Errorf("retry filed new issues: %d stored, want %d", len(gh.stored), created)
	}
	if !strings.Contains(rec.Body.String(), `"existed":true`) {
		t.Errorf("retry did not report reused issues: %s", rec.Body.String())
	}
}
