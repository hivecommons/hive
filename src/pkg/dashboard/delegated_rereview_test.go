package dashboard

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A pull request whose change requests were all answered waits for its
// reviewer. "Let hive decide" answered "address the changes @maint
// requested" three times on one head, and each answer sent workers to a
// pull request with nothing left to fix.
func TestDelegatedReReviewPendingIsNotSentBack(t *testing.T) {
	const (
		repo = "testorg/testrepo"
		head = "0733c3d"
		old  = "d1223ea"
	)
	at := time.Now().Add(-72 * time.Hour)
	ask := func(login, commit string) map[string]any {
		return map[string]any{"user": map[string]string{"login": login}, "state": "CHANGES_REQUESTED", "author_association": "MEMBER", "commit_id": commit, "submitted_at": at}
	}
	for _, tc := range []struct {
		name       string
		author     string
		reviews    []map[string]any
		requested  []string
		park       string
		mergeState string
		verdict    string
		rule       string
		text       string
	}{
		{name: "hive PR, review requested again", author: "hive[bot]", reviews: []map[string]any{ask("maint", old)}, requested: []string{"maint"},
			verdict: "recommend-only", rule: "re-review-pending", text: "@maint"},
		{name: "contributor PR, review requested again", author: "contrib", reviews: []map[string]any{ask("maint", old)}, requested: []string{"maint"},
			verdict: "recommend-only", rule: "re-review-pending", text: "@maint"},
		{name: "parked for the re-review, not requested on GitHub yet", author: "hive[bot]", reviews: []map[string]any{ask("maint", old)}, park: "re-review-requested:maint",
			verdict: "recommend-only", rule: "re-review-pending", text: "@maint"},
		{name: "a new change request on the head beats an old park reason", author: "hive[bot]", reviews: []map[string]any{ask("maint", head)}, park: "re-review-requested:maint",
			verdict: "direction", rule: "fix-then-merge", text: "address the changes @maint requested"},
		{name: "nobody asked for a re-review", author: "hive[bot]", reviews: []map[string]any{ask("maint", old)},
			verdict: "direction", rule: "fix-then-merge", text: "address the changes @maint requested"},
		{name: "one of two reviewers still waits for the author", author: "hive[bot]", reviews: []map[string]any{ask("maint", old), ask("second", head)}, requested: []string{"maint"},
			verdict: "direction", rule: "fix-then-merge", text: "address the changes @maint, @second requested"},
		{name: "a conflict is still sent back, without the answered request", author: "hive[bot]", reviews: []map[string]any{ask("maint", old)}, requested: []string{"maint"}, mergeState: "dirty",
			verdict: "direction", rule: "fix-then-merge", text: "rebase onto the base branch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := tc.mergeState
			if state == "" {
				state = "clean"
			}
			requested := []map[string]string{}
			for _, login := range tc.requested {
				requested = append(requested, map[string]string{"login": login})
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/issues/8"):
					_ = json.NewEncoder(w).Encode(map[string]any{"number": 8, "state": "open", "pull_request": map[string]any{}, "user": map[string]string{"login": tc.author}})
				case strings.HasSuffix(r.URL.Path, "/pulls/8"):
					_ = json.NewEncoder(w).Encode(map[string]any{"number": 8, "state": "open", "user": map[string]string{"login": tc.author}, "head": map[string]string{"sha": head},
						"created_at": at, "mergeable": state == "clean", "mergeable_state": state, "requested_reviewers": requested})
				case strings.HasSuffix(r.URL.Path, "/pulls/8/reviews"):
					_ = json.NewEncoder(w).Encode(tc.reviews)
				case strings.HasSuffix(r.URL.Path, "/commits/"+head+"/status"):
					_, _ = w.Write([]byte(`{"state":"success","total_count":1,"statuses":[{"context":"ci/test","state":"success"}]}`))
				case strings.HasSuffix(r.URL.Path, "/check-runs"):
					_, _ = w.Write([]byte(`{"total_count":0,"check_runs":[]}`))
				case strings.Contains(r.URL.Path, "/permission"):
					_, _ = w.Write([]byte(`{"permission":"read"}`))
				default:
					_, _ = w.Write([]byte(`[]`))
				}
			}))
			defer server.Close()
			s := newFullServer(t)
			s.deps.GHClient = github.NewClient("token", "testorg", nil, slog.Default(), server.URL)
			s.deps.GHClient.SetAppBotLogin("hive[bot]")
			s.status = &StatusPayload{}
			s.stageStore = stagelabels.NewStore("", time.Now)
			if tc.park != "" {
				s.stageStore.ObserveHead(stagelabels.Key(repo, 8), head, stagelabels.NeedsDecision, tc.park)
				s.stageStore.NoteActivity(stagelabels.Key(repo, 8), stagelabels.Activity{Head: head, Comments: -1, Reviews: -1})
			}
			in, err := s.gatherDelegatedInput(context.Background(), repo, 8, "pr", delegatedDecisionRequest{})
			if err != nil {
				t.Fatal(err)
			}
			d := delegatedecision.Run(in)
			if string(d.Verdict) != tc.verdict || d.Rule != tc.rule {
				t.Fatalf("verdict/rule = %s/%s, want %s/%s", d.Verdict, d.Rule, tc.verdict, tc.rule)
			}
			if !strings.Contains(d.Text, tc.text) {
				t.Fatalf("text = %q, want it to name %q", d.Text, tc.text)
			}
			if d.KeepsPark != (tc.verdict == "recommend-only") {
				t.Fatalf("keeps park = %v on %s", d.KeepsPark, d.Verdict)
			}
			if tc.mergeState == "dirty" && strings.Contains(d.Text, "address the changes") {
				t.Fatalf("the answered change request is still sent back: %q", d.Text)
			}
			for _, a := range d.Actions {
				if a.Kind == delegatedecision.ActionApproveReview {
					t.Fatalf("approved over a standing change request: %+v", d)
				}
			}
		})
	}
}
