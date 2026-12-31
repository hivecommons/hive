package dashboard

import (
	"net/http"
	"strings"
	"testing"
)

// hivecommons/hive#27304: a decision sent with `"dry_run": true` was carried
// out for real, because the endpoint dropped the field it did not know.
func TestRepoItemDecisionRefusesUnknownFields27304(t *testing.T) {
	mock := &repoItemDecisionMock{issueLabels: []string{"stage/045-needs-decision"}}
	srv := newRepoItemDecisionServer(t, mock)

	w := postRepoItemDecision(t, srv, 7, "writer", `{"decision":"close-superseded","type":"issue","superseded_by":"#9","dry_run":true}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("dry_run: code=%d want 400 body=%s", w.Code, w.Body.String())
	}
	if body := w.Body.String(); !strings.Contains(body, `unknown field \"dry_run\"`) || !strings.Contains(body, "nothing was done") {
		t.Fatalf("the 400 does not name the field: %s", body)
	}
	if len(mock.added)+len(mock.comments)+len(mock.edits)+len(mock.removed) != 0 {
		t.Fatalf("a refused request wrote to GitHub: added=%v comments=%v edits=%v removed=%v", mock.added, mock.comments, mock.edits, mock.removed)
	}

	// Every field a shipped client sends is still read: the dashboard's
	// preview button (chosen), the override pair, the head, the reroute
	// target. The unknown verb is what this request is refused for. (bulk is
	// refused on its own, so TestDecodeRepoItemDecision27304 reads it.)
	known := `{"decision":"merge","comment":"c","type":"pr","superseded_by":"#9","force":true,"to":"any","reply":"go","issue":3,"override_reason":"r","override_review_ids":[1],"head":"abc","chosen":"Let hive do that"}`
	w = postRepoItemDecision(t, srv, 7, "writer", known)
	if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "unknown field") || !strings.Contains(w.Body.String(), "unknown decision") {
		t.Fatalf("known fields: code=%d body=%s, want the unknown-decision 400", w.Code, w.Body.String())
	}
}

func TestDecodeRepoItemDecision27304(t *testing.T) {
	var body repoItemDecisionRequest
	if msg, ok := decodeRepoItemDecision(strings.NewReader(`{"decision":"approve","chosen":"x"}`), &body); !ok || body.Decision != "approve" {
		t.Fatalf("a known body was refused: %q", msg)
	}
	if msg, ok := decodeRepoItemDecision(strings.NewReader(`{"decision":"approve","head":"abc","bulk":"flow-1"}`), &body); !ok || body.Bulk != "flow-1" || body.Head != "abc" {
		t.Fatalf("the Flow panel's bulk press was refused: %q %+v", msg, body)
	}
	msg, ok := decodeRepoItemDecision(strings.NewReader(`{"decision":"approve","dryRun":true}`), &body)
	if ok || !strings.HasPrefix(msg, `unknown field "dryRun"`) {
		t.Fatalf("msg=%q ok=%v, want the field named", msg, ok)
	}
	if msg, ok := decodeRepoItemDecision(strings.NewReader(`{`), &body); ok || !strings.HasPrefix(msg, "invalid request body: ") {
		t.Fatalf("msg=%q ok=%v, want an invalid-body message", msg, ok)
	}
}
