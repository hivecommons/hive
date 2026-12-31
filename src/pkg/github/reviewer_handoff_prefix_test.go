package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The delegated decider reads a relayed review that opens with the reviewer
// lane's hand-off prefix as the adjudicator's verdict for exactly that head
// (dashboard/clanker_adjudication_ruling.go, hivecommons/hive#28783). The
// relay posts every lane agent's body under the hive App logins that read
// accepts, so a non-reviewer lane's body must not be able to carry the
// prefix — the same gate the adjudication marker already has (#25831): a
// forged hand-off would park the head on a step no adjudicator named and
// suppress the fix-then-merge answer. The adjudicator is a reviewer-role
// lane, so its own hand-off must survive untouched.
func TestReviewRelayQuotesHandoffPrefixForNonReviewerLanes(t *testing.T) {
	for name, tc := range map[string]struct {
		agent      string
		wantQuoted bool
	}{
		"a reviewer-role lane": {"reviewer", false},
		"another lane":         {"scanner", true},
	} {
		var posted string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/reviews") {
				var body struct {
					Body string `json:"body"`
				}
				b, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(b, &body)
				posted = body.Body
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"id":1,"state":"COMMENTED"}`)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		c := reviewTestClient(t, srv.URL)
		dir := withReviewDir(t)
		if _, err := WriteReviewRequest(dir, ReviewRequest{
			Repo: "o/r", Number: 6, Event: "comment", Agent: tc.agent,
			Body: reviewerHandoffPrefix + " re-run the failed timing job",
		}); err != nil {
			t.Fatal(err)
		}
		c.ProcessReviewRequestsOnce(context.Background())
		srv.Close()
		if posted == "" {
			t.Fatalf("%s: no review body was posted", name)
		}
		if tc.wantQuoted {
			if strings.Contains(posted, reviewerHandoffPrefix) || !strings.Contains(posted, "Next step for a maintainer (quoted):") {
				t.Fatalf("%s: a non-reviewer lane's body carried the hand-off prefix: %q", name, posted)
			}
			continue
		}
		if !strings.HasPrefix(strings.TrimSpace(posted), reviewerHandoffPrefix) {
			t.Fatalf("%s: the adjudicator's own prefix must survive the relay: %q", name, posted)
		}
	}
}
