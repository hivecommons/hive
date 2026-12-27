package stallfallback

import (
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26348: the reason's budget was spent while needs-human was
// already on the pull request, so no fallback was recorded for it, and the
// de-escalation was undone on the next sweep.
func TestPersonReasonsKeepADeEscalatedHeadFromEscalatingAgain(t *testing.T) {
	const head, reason = "03c80f82", "check-failing:native-queue-policy"
	hops := func(reason, head string) []stagelabels.Hop {
		var out []stagelabels.Hop
		for range 4 {
			out = append(out, stagelabels.Hop{Stage: stagelabels.Fixing, Reason: reason, Head: head})
		}
		return out
	}
	store := stagelabels.NewStore("", nil)
	const key = "hivecommons/hive#26348"
	store.ObserveHead(key, head, stagelabels.Fixing, reason)
	rec, _ := store.Get(key)
	rec.History = hops(reason, head)
	if action, _, ok := Next(rec, reason, head); !ok || action != NeedsHuman {
		t.Fatalf("before the verdict Next = %q %v, want needs-human", action, ok)
	}

	reasons := PersonReasons(rec, head)
	if !slices.Equal(reasons, []string{reason}) {
		t.Fatalf("PersonReasons = %v, want [%s]", reasons, reason)
	}
	for _, r := range reasons {
		store.NoteStallFallback(key, r, head, stagelabels.StallActionNeedsHumanLifted, "", 2, time.Now())
	}
	rec, _ = store.Get(key)

	for _, tc := range []struct {
		name, reason, head string
		want               bool
	}{
		{"same reason, same head", reason, head, false},
		{"same reason, new head", reason, "new", true},
		{"another reason, same head", "check-failing:build", head, true},
	} {
		rec.History = hops(tc.reason, tc.head)
		if _, _, ok := Next(rec, tc.reason, tc.head); ok != tc.want {
			t.Errorf("%s: escalates = %v, want %v", tc.name, ok, tc.want)
		}
	}
}

// Reasons the hive still acts on itself, reasons only a person may settle and
// reasons of another head are not covered by a de-escalation.
func TestPersonReasonsLeavesOutWhatAVerdictDoesNotAnswer(t *testing.T) {
	const head = "aaa"
	rec := stagelabels.Record{Reason: "check-pending", History: []stagelabels.Hop{
		{Reason: ReasonAuthorPermissionMissing, Head: head},
		{Reason: ReasonSentinelBlocked, Head: head},
		{Reason: ReasonSentinelDecision, Head: head},
		{Reason: "old-head-reason", Head: "bbb"},
		{Reason: ReasonReviewGateNoBundle, Head: head},
	}}
	if got, want := PersonReasons(rec, head), []string{ReasonReviewGateNoBundle, "check-pending"}; !slices.Equal(got, want) {
		t.Fatalf("PersonReasons = %v, want %v", got, want)
	}
	// Once the adoption was tried and the item came back, a person is next.
	rec.StallHead, rec.StallActionsByReason = head, map[string]string{ReasonAuthorPermissionMissing: string(Adopt)}
	if got := PersonReasons(rec, head); !slices.Contains(got, ReasonAuthorPermissionMissing) {
		t.Fatalf("PersonReasons = %v, want the exhausted adoption reason included", got)
	}
}
