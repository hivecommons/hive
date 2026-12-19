package main

import (
	"fmt"
	"testing"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// A cadence reviewer has a queue kick due every cycle and takes one kick per
// cycle, so the review kick planned for it was deferred every time and the
// perspective never got a verdict (hivecommons/hive#25462, docs-currency at
// fc34cf6: planned and deferred at 16:53Z, 18:02Z and 18:45Z on 2026-12-19).
func TestStarvedReviewKickGoesFirstAfterDisplacementLimit(t *testing.T) {
	queue := scheduler.KickMessage{Agent: "reviewer", Message: "queue"}
	f := newReviewKickFairness()
	var got []string
	for cycle := 1; cycle <= 6; cycle++ {
		kick := scheduler.KickMessage{Agent: "reviewer", Message: fmt.Sprintf("[review-perspective:docs-currency] cycle %d", cycle)}
		byMessage := map[string]review.DispatchKick{
			reviewKickKey(kick): {Kind: "review", Agent: "reviewer", PRRef: "hivecommons/hive#25462"},
		}
		ordered := orderReviewFixKicksFirst([]scheduler.KickMessage{queue, kick}, byMessage, nil)
		ordered = orderStarvedReviewKicksFirst(ordered, byMessage, f.ReviewFirst)
		if len(ordered) != 2 {
			t.Fatalf("cycle %d: %d messages, want 2: %+v", cycle, len(ordered), ordered)
		}
		// The agent's lane delivers its first message and defers the rest.
		f.ObserveCycle(ordered, ordered[:1], byMessage)
		if ordered[0].Message == queue.Message {
			got = append(got, "queue")
		} else {
			got = append(got, "review")
		}
	}
	want := []string{"queue", "queue", "review", "queue", "queue", "review"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("delivered = %v, want %v", got, want)
	}
}

func TestOrderStarvedReviewKicksFirstMovesOnlyThatAgentsReviewKicks(t *testing.T) {
	govScanner := scheduler.KickMessage{Agent: "scanner", Message: "issues"}
	fix := scheduler.KickMessage{Agent: "reviewer", Message: "[review-fix:acme/x#9]"}
	queue := scheduler.KickMessage{Agent: "reviewer", Message: "queue"}
	queue2 := scheduler.KickMessage{Agent: "reviewer-2", Message: "queue"}
	review1 := scheduler.KickMessage{Agent: "reviewer", Message: "[review-perspective:style]"}
	review2 := scheduler.KickMessage{Agent: "reviewer-2", Message: "[review-perspective:security]"}
	byMessage := map[string]review.DispatchKick{
		reviewKickKey(fix):     {Kind: "fix", Agent: "reviewer"},
		reviewKickKey(review1): {Kind: "review", Agent: "reviewer"},
		reviewKickKey(review2): {Kind: "review", Agent: "reviewer-2"},
	}
	in := []scheduler.KickMessage{govScanner, fix, queue, queue2, review1, review2}
	got := orderStarvedReviewKicksFirst(in, byMessage, func(agent string) bool { return agent == "reviewer" })
	want := []scheduler.KickMessage{govScanner, fix, review1, queue, queue2, review2}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i].Agent != want[i].Agent || got[i].Message != want[i].Message {
			t.Fatalf("position %d = %s %q, want %s %q", i, got[i].Agent, got[i].Message, want[i].Agent, want[i].Message)
		}
	}
}

func TestReviewKickFairnessCountsOnlyDeferralBehindAnotherKick(t *testing.T) {
	queue := scheduler.KickMessage{Agent: "reviewer", Message: "queue"}
	fix := scheduler.KickMessage{Agent: "reviewer", Message: "[review-fix:acme/x#9]"}
	kick := scheduler.KickMessage{Agent: "reviewer", Message: "[review-perspective:style]"}
	byMessage := map[string]review.DispatchKick{
		reviewKickKey(fix):  {Kind: "fix", Agent: "reviewer"},
		reviewKickKey(kick): {Kind: "review", Agent: "reviewer"},
	}
	f := newReviewKickFairness()
	for i := 0; i < reviewKickDisplacementLimit+1; i++ {
		f.ObserveCycle([]scheduler.KickMessage{queue}, []scheduler.KickMessage{queue}, byMessage)          // no review kick planned
		f.ObserveCycle([]scheduler.KickMessage{queue, kick}, nil, byMessage)                               // nothing delivered
		f.ObserveCycle([]scheduler.KickMessage{fix, queue, kick}, []scheduler.KickMessage{fix}, byMessage) // a fix kick went first
	}
	if f.ReviewFirst("reviewer") {
		t.Fatal("counted a cycle in which no queue kick displaced the review kick")
	}
	for i := 0; i < reviewKickDisplacementLimit; i++ {
		f.ObserveCycle([]scheduler.KickMessage{queue, kick}, []scheduler.KickMessage{queue}, byMessage)
	}
	if !f.ReviewFirst("reviewer") || f.ReviewFirst("reviewer-2") {
		t.Fatal("want only the displaced agent's review kick first")
	}
	f.ObserveCycle([]scheduler.KickMessage{kick, queue}, []scheduler.KickMessage{kick}, byMessage)
	if f.ReviewFirst("reviewer") {
		t.Fatal("a delivered review kick did not reset the count")
	}
	var none *reviewKickFairness
	none.ObserveCycle([]scheduler.KickMessage{queue, kick}, []scheduler.KickMessage{queue}, byMessage)
	if none.ReviewFirst("reviewer") {
		t.Fatal("nil fairness must never put the review kick first")
	}
}
