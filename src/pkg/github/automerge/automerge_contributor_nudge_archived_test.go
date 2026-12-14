package automerge

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A contributor nudge on an archived repository is refused with GitHub's 403
// "Repository was archived so is read-only". That is not a sweep failure to
// retry every pass (hivecommons/hive#21203): the refusal is memoised, the
// sweep reports no error, and later passes neither write nor dispatch.
func TestContributorNudgeArchivedRepositoryIsSkipped(t *testing.T) {
	for _, tc := range []struct {
		name string
		// seed posts the nudge comment before the repository is archived,
		// so the refused write is the in-place edit.
		seed   bool
		method string
		path   string
	}{
		{name: "edit", seed: true, method: http.MethodPatch, path: "/repos/acme/widget/issues/comments/"},
		{name: "create", method: http.MethodPost, path: "/repos/acme/widget/issues/7/comments"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, closeAPI := seededStageAPI(t)
			defer closeAPI()
			api.statefulComments = true
			clock := &contributorLaneClock{at: time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)}
			sink := &fakeNudgeSink{outcome: ContributorNudgeOutcome{Mode: "spawn", Online: true}}
			e := newNudgeEngine(t, apiURLOf(t, api), clock, sink, StageLabelPolicy{Enabled: true, ContributorNudge: true, RenudgeInterval: 72 * time.Hour})
			ctx := context.Background()
			observe := func(pr *gh.PullRequest, reason string) error {
				e.recordStage(stageLaneContributor, "acme/widget", "acme", "widget", pr, reason, false, nil)
				e.noteStageRole("acme", "widget", 7, stagelabels.RoleContributor)
				_, err := e.ApplyStageLabels(ctx)
				return err
			}
			in072 := []string{"stage/072-returned-to-contributor", "role/contributor", "author/clanker"}
			labels := []string(nil)
			if tc.seed {
				if err := observe(nudgePR(7, "aaa"), "check-failing:unit"); err != nil {
					t.Fatal(err)
				}
				if len(nudgeComments(api)) != 1 {
					t.Fatalf("seed nudge not posted: %v", api.comments)
				}
				labels = in072
			}

			refused := 0
			api.mu.Lock()
			api.extra = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method != tc.method || !strings.HasPrefix(r.URL.Path, tc.path) {
					return false
				}
				refused++
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"Repository was archived so is read-only."}`))
				return true
			}
			api.mu.Unlock()
			nudgesBefore := len(sink.nudges)

			clock.advance(time.Hour)
			if err := observe(nudgePR(7, "bbb", labels...), "check-failing:lint"); err != nil {
				t.Fatalf("archived refusal surfaced as a sweep error: %v", err)
			}
			if refused != 1 {
				t.Fatalf("refused writes = %d, want 1", refused)
			}

			clock.advance(time.Hour)
			if err := observe(nudgePR(7, "ccc", labels...), "changes-requested"); err != nil {
				t.Fatalf("second pass: %v", err)
			}
			if refused != 1 {
				t.Fatalf("archived repository written again: refused writes = %d", refused)
			}
			if got := len(sink.nudges) - nudgesBefore; got != 1 {
				t.Fatalf("relay dispatches after archive = %d, want only the refused pass's", got)
			}
		})
	}
}
