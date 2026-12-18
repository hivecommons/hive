package escalation

import (
	"path/filepath"
	"strings"
	"testing"
)

// hivecommons/hive#20677: a red PR no agent can push a fix to is escalated
// on its first settled red pass, without spending the re-dispatch budget.
func TestSweep_NoPushCapableFixerEscalatesAtOnce(t *testing.T) {
	s := Load(filepath.Join(t.TempDir(), "streaks.json"))
	key := Key("org/repo", 7)

	// CI still running on the head: not settled, not escalated yet.
	o := obs("org/repo", 7, "sha1", true)
	o.NoPushCapableFixer = true
	o.CIRunning = true
	if got := s.Sweep([]Observation{o}, DefaultThreshold)[key]; got.NewlyEscala || got.NoPusher {
		t.Fatalf("running CI escalated: %+v", got)
	}

	o.CIRunning = false
	got := s.Sweep([]Observation{o}, DefaultThreshold)[key]
	if !got.NewlyEscala || !got.NoPusher || got.Attempts != 1 || got.ReEngagements != 0 {
		t.Fatalf("settled red with no pusher: got %+v, want newly escalated after 1 attempt and 0 re-dispatches", got)
	}
	s.MarkEscalated("org/repo", 7)
	if again := s.Sweep([]Observation{o}, DefaultThreshold)[key]; again.NewlyEscala || !again.Escalated {
		t.Fatalf("escalation must fire once: %+v", again)
	}

	// A PR with a push-capable fixer keeps the normal threshold.
	other := obs("org/repo", 8, "sha1", true)
	if got := s.Sweep([]Observation{other}, DefaultThreshold)[Key("org/repo", 8)]; got.NewlyEscala || got.NoPusher {
		t.Fatalf("PR with a pusher escalated early: %+v", got)
	}
}

func TestCommentBody_NoPusherWording(t *testing.T) {
	body := CommentBody(Evidence{Attempts: 1, NoPusher: true, FailingChecks: []string{"test"}})
	for _, want := range []string{"no agent of this hive can push", "escalated it right away", "review.fixer_agent", NeedsHumanLabel} {
		if !strings.Contains(body, want) {
			t.Fatalf("comment missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "distinct fix attempts**") {
		t.Fatalf("no-pusher comment must not claim fix attempts were spent:\n%s", body)
	}
}

// hivecommons/hive#24923: the escalation names the owner and its mode, the
// exact keys to set, and offers another agent's draft branch ready to apply.
func TestCommentBody_NoPusherActionable(t *testing.T) {
	body := CommentBody(Evidence{
		NoPusher: true,
		NoPusherDetail: &NoPusherDetail{
			Owner:      "reviewer",
			OwnerMode:  "ADVISORY",
			Candidates: []FixerCandidate{{Name: "scanner", Mode: "ISSUES_ONLY", Reason: "its credential cannot push contents in this mode"}, {Name: "quality", Reason: "not configured in this hive"}},
			Suggested:  "scanner", SuggestedMode: "ISSUES_AND_PRS",
		},
		DraftFixes: []DraftFix{{Branch: "ci/2111-xfail"}},
	})
	for _, want := range []string{"`reviewer`", "`ADVISORY`", "fixer_agent: scanner", "mode: ISSUES_AND_PRS", "not configured in this hive", "git fetch origin ci/2111-xfail"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q:\n%s", want, body)
		}
	}
}
