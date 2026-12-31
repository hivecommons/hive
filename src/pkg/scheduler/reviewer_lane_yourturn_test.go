package scheduler

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#28818: the in-pod adjudicator's kick lists the items that
// ask a person, from the same board the external lane serves, capped per kick;
// a delivered kick holds them from farm workers and counts the hand-out, so an
// item is given to one adjudicator at a time, wherever it runs.

func yourTurnTestItems(n int) []ReviewerLaneYourTurnItem {
	items := make([]ReviewerLaneYourTurnItem, 0, n)
	for i := 1; i <= n; i++ {
		items = append(items, ReviewerLaneYourTurnItem{
			Repo: "test-org/console", Number: 700 + i, ID: itoa(700 + i), Type: "issue",
			Revision: "digest-" + itoa(i), Title: "Ask: which release channel?",
			Ask: "a person must decide the release channel", State: "no check failing",
		})
	}
	return items
}

// With nothing asking and nothing escalated the lane stays idle; with items
// that ask, the kick wakes, lists them capped, and tells the adjudicator how to
// record its answer.
func TestReviewerLaneYourTurnKick(t *testing.T) {
	s := reviewerTestScheduler(t, reviewerLaneMinACMMLevel, "")
	if _, _, reason := s.reviewerLaneGate(); reason != reviewerLaneIdleNothingToAdjudicate {
		t.Fatalf("an empty lane's reason = %q, want %q", reason, reviewerLaneIdleNothingToAdjudicate)
	}
	SetReviewerLaneYourTurn(func() []ReviewerLaneYourTurnItem { return yourTurnTestItems(reviewerMaxPRsPerKick + 2) })
	t.Cleanup(func() {
		SetReviewerLaneYourTurn(nil)
		SetReviewerLaneYourTurnHandOut(nil)
		resetReviewerLaneInPodOffers()
	})
	if _, _, reason := s.reviewerLaneGate(); reason != "" {
		t.Fatalf("a lane with items that ask is idle: %q", reason)
	}
	if got := s.ReviewerLaneQueuedWork("adjudicator"); got == nil || *got != reviewerMaxPRsPerKick+2 {
		t.Fatalf("ReviewerLaneQueuedWork = %v, want %d", got, reviewerMaxPRsPerKick+2)
	}

	msgs := s.BuildKickMessages(&github.ActionableResult{}, []string{"adjudicator"})
	if len(msgs) != 1 || msgs[0].Agent != "adjudicator" {
		t.Fatalf("kicks = %v, want one adjudicator kick", msgs)
	}
	msg := msgs[0].Message
	for _, want := range []string{
		"ITEMS THAT ASK A PERSON (max 3 per kick, longest asking first)",
		"RECOMMENDATION CONTRACT",
		"test-org/console#701 - Ask: which release channel?",
		"the hive's facts: no check failing",
		"recommendation-file",
		"(none this kick: every escalated pull request is ruled on",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("the kick lost %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "#704") || strings.Contains(msg, "#705") {
		t.Errorf("the kick listed past its cap:\n%s", msg)
	}
	if strings.Count(msg, "revision to judge:") != reviewerMaxPRsPerKick {
		t.Errorf("the kick listed %d items, want %d", strings.Count(msg, "revision to judge:"), reviewerMaxPRsPerKick)
	}
}

// A delivered kick holds its items from farm workers and counts the hand-out;
// nothing asking means no kick at all.
func TestReviewerLaneYourTurnHandOutAndHold(t *testing.T) {
	s := reviewerTestScheduler(t, reviewerLaneMinACMMLevel, "")
	SetReviewerLaneYourTurn(func() []ReviewerLaneYourTurnItem { return yourTurnTestItems(2) })
	handed := make([]ReviewerLaneYourTurnItem, 0, 2)
	SetReviewerLaneYourTurnHandOut(func(items []ReviewerLaneYourTurnItem, at time.Time) { handed = append(handed, items...) })
	t.Cleanup(func() {
		SetReviewerLaneYourTurn(nil)
		SetReviewerLaneYourTurnHandOut(nil)
		resetReviewerLaneInPodOffers()
	})
	msgs := s.BuildKickMessages(&github.ActionableResult{}, []string{"adjudicator"})
	if len(msgs) != 1 {
		t.Fatalf("kicks = %d, want one", len(msgs))
	}
	RecordReviewerLaneKick(msgs[0], time.Now())
	if len(handed) != 2 || handed[0].Number != 701 || handed[1].Number != 702 {
		t.Fatalf("handed = %+v, want both items", handed)
	}
	if !ReviewerLaneInPodOffered("test-org/console", 701, time.Now()) || !ReviewerLaneInPodOffered("test-org/console", 702, time.Now()) {
		t.Fatal("a delivered kick must hold its items from farm workers")
	}
	if ReviewerLaneInPodOffered("test-org/console", 703, time.Now()) {
		t.Fatal("an item the kick did not list is held from farm workers")
	}

	// Nothing asking: no kick, and the hold from the earlier kick still says
	// who has the item it handed.
	SetReviewerLaneYourTurn(nil)
	if _, _, reason := s.reviewerLaneGate(); reason != reviewerLaneIdleNothingToAdjudicate {
		t.Fatalf("an empty lane's reason = %q, want %q", reason, reviewerLaneIdleNothingToAdjudicate)
	}
	msgs = s.BuildKickMessages(&github.ActionableResult{}, []string{"adjudicator"})
	if len(msgs) != 0 {
		t.Fatalf("with nothing asking the adjudicator is kicked %d times, want none", len(msgs))
	}
}

// One kick build reads the dashboard's your-turn offer once: the message's
// list, the hold RecordReviewerLaneKick starts and the hand-out it counts all
// come from that read, so a board change between two reads cannot list an
// item the hold never covers (the review of #28889 asked for the single
// read). A seam that answers differently on its second call would break the
// message-to-hold pairing under the old three-read build.
func TestReviewerLaneYourTurnOneReadPerKick(t *testing.T) {
	s := reviewerTestScheduler(t, reviewerLaneMinACMMLevel, "")
	first := yourTurnTestItems(2)
	second := []ReviewerLaneYourTurnItem{{
		Repo: "test-org/console", Number: 850, ID: "850", Type: "issue",
		Revision: "digest-second", Title: "Ask: which release channel?",
		Ask: "a person must decide the release channel", State: "no check failing",
	}}
	reads := 0
	SetReviewerLaneYourTurn(func() []ReviewerLaneYourTurnItem {
		reads++
		if reads == 1 {
			return first
		}
		return second
	})
	t.Cleanup(func() {
		SetReviewerLaneYourTurn(nil)
		SetReviewerLaneYourTurnHandOut(nil)
		resetReviewerLaneInPodOffers()
	})
	msgs := s.BuildKickMessages(&github.ActionableResult{}, []string{"adjudicator"})
	if len(msgs) != 1 {
		t.Fatalf("kicks = %d, want one adjudicator kick", len(msgs))
	}
	if reads != 1 {
		t.Fatalf("the kick build read the your-turn seam %d times, want one", reads)
	}
	msg := msgs[0].Message
	for _, it := range msgs[0].reviewerLaneYourTurnItems {
		if !strings.Contains(msg, "#"+itoa(it.Number)) {
			t.Errorf("the kick holds #%d, but its message does not list it:\n%s", it.Number, msg)
		}
	}
	if strings.Contains(msg, "#850") {
		t.Errorf("the kick listed an item only a second read would have returned:\n%s", msg)
	}
	if got := strings.Count(msg, "revision to judge:"); got != len(msgs[0].reviewerLaneYourTurnItems) {
		t.Errorf("the kick listed %d items, but holds %d", got, len(msgs[0].reviewerLaneYourTurnItems))
	}
}

// An empty first read is an empty offer, not "read again": with escalated
// work keeping the kick alive, a seam that gains an item on its second call
// must not leak into the message, because the hold and hand-out (built from
// the first, empty read) would never cover it.
func TestReviewerLaneYourTurnEmptyFirstReadIsHonoured(t *testing.T) {
	s := reviewerTestScheduler(t, reviewerLaneMinACMMLevel, reviewerFixture)
	late := []ReviewerLaneYourTurnItem{{
		Repo: "test-org/console", Number: 851, ID: "851", Type: "issue",
		Revision: "digest-late", Title: "Ask: late arrival",
		Ask: "a person must decide", State: "no check failing",
	}}
	reads := 0
	SetReviewerLaneYourTurn(func() []ReviewerLaneYourTurnItem {
		reads++
		if reads == 1 {
			return nil
		}
		return late
	})
	t.Cleanup(func() {
		SetReviewerLaneYourTurn(nil)
		SetReviewerLaneYourTurnHandOut(nil)
		resetReviewerLaneInPodOffers()
	})
	msgs := s.BuildKickMessages(&github.ActionableResult{}, []string{"adjudicator"})
	if len(msgs) != 1 {
		t.Fatalf("kicks = %d, want one adjudicator kick (escalated work)", len(msgs))
	}
	if reads != 1 {
		t.Fatalf("the kick build read the your-turn seam %d times, want one", reads)
	}
	if strings.Contains(msgs[0].Message, "#851") {
		t.Errorf("the message listed an item the empty first read never offered:\n%s", msgs[0].Message)
	}
	if n := len(msgs[0].reviewerLaneYourTurnItems); n != 0 {
		t.Errorf("the kick holds %d items, want none", n)
	}
}
