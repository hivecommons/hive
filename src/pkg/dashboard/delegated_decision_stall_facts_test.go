package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/delegatedecision"
)

// hivecommons/hive#24094 / #24152: the stalled follow-up for "ask the author to
// fix CI" said "required checks are failing", which restates the symptom. It
// must name the lane that was told, its last status, and whether a new commit
// appeared, and say plainly when no lane was ever told.
func TestDirectionStallBodyNamesTheLaneAndTheNewCommit(t *testing.T) {
	at := time.Date(2026, 12, 16, 0, 29, 47, 0, time.UTC)
	d := delegatedecision.Decision{Verdict: delegatedecision.VerdictDirection, Rule: "fix-then-merge", Text: "make CI green without widening scope"}
	prior := delegatedPriorState{Found: true, At: at, Head: "0123456789abcdef0123456789abcdef01234567"}

	t.Run("a new commit since the ask", func(t *testing.T) {
		in := delegatedecision.Input{Repo: "hivecommons/hive", Number: 24094, Kind: delegatedecision.KindPR,
			Author: "Karibhou", Labels: []string{"author/clanker"}, HeadSHA: "89abcdef0123456789abcdef0123456789abcdef"}
		facts := delegatedDirectionStallFacts(in, delegatedDecisionRequest{Reason: "contributor-lane:changes-requested"}, prior)
		body := delegatedecision.StalledCommentBodyWith(d, delegatedecision.KindPR, at, delegatedecision.GlossaryAuthorLaneNewCommit, nil, "hive-a", facts)
		for _, want := range []string{
			"dispatched to @Karibhou's clanker",
			"last observed status: `contributor-lane:changes-requested`",
			"A new commit has landed on the branch since the ask",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("body lacks %q:\n%s", want, body)
			}
		}
		if strings.Contains(body, "Required checks are failing") {
			t.Errorf("body restates the CI symptom:\n%s", body)
		}
	})

	t.Run("no lane carries the direction", func(t *testing.T) {
		in := delegatedecision.Input{Repo: "hivecommons/hive", Number: 24152, Kind: delegatedecision.KindPR,
			Author: "pat", HumanAuthor: true, HeadSHA: "89abcdef0123456789abcdef0123456789abcdef"}
		facts := delegatedDirectionStallFacts(in, delegatedDecisionRequest{}, prior)
		if facts.LaneReached {
			t.Fatalf("a person's PR must have no lane: %+v", facts)
		}
		body := delegatedecision.StalledCommentBodyWith(d, delegatedecision.KindPR, at, delegatedecision.GlossaryAuthorLaneMissing, nil, "hive-a", facts)
		if !strings.Contains(body, "never reached a lane") {
			t.Errorf("body must say no lane was told:\n%s", body)
		}
	})
}
