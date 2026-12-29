package dashboard

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#27710: overdue is never a resting state, the lane's half.
// A rework row on offer past its limit (hub.pr_wait_offer_limit, the deadline
// pr_wait names) does not rest as a bare offer: the lane hands it out first,
// so the next worker that frees up takes it, and where no relay can be handed
// lane rework the row reads stuck with that reason instead.

// The deadline is the one pr_wait names: the offer limit counted from when the
// row last moved, or from the hive's own draft going on offer.
func TestOfferPastItsLimitIsReadFromTheRowAndTheSetting27710(t *testing.T) {
	s, _ := hiveReworkTestServer(t, nil)
	s.deps.Config.Hub.PRWaitOfferLimit = "" // the default limit, not the helper's
	now := time.Now()
	moved := now.Add(-2 * time.Hour)
	it := StageTrackerItem{Kind: "pr", Repo: oneFixerRepo, Number: hiveReworkRedCheck, Head: "h26002",
		Author: hiveReworkBot, AuthorKind: authorKindHive, UpdatedAt: &moved,
		Work: &StageTrackerWork{Idle: workIdleNobody}}
	if !s.stageTrackerOfferPastLimit(it, now) {
		t.Fatal("a row offered for 2h with a 30m limit must be past its limit")
	}
	fresh := now.Add(-5 * time.Minute)
	it.UpdatedAt = &fresh
	if s.stageTrackerOfferPastLimit(it, now) {
		t.Fatal("a row that moved 5m ago is inside its offer limit")
	}
	// The limit is the operator's setting, not a constant.
	s.deps.Config.Hub.PRWaitOfferLimit = "48h"
	if s.stageTrackerOfferPastLimit(it, now) {
		t.Fatal("a row that moved 5m ago is inside a 48h offer limit")
	}
	s.deps.Config.Hub.PRWaitOfferLimit = ""
	// A row that does not say when it last moved gets no deadline from pr_wait
	// either.
	it.UpdatedAt = nil
	if s.stageTrackerOfferPastLimit(it, now) {
		t.Fatal("a row that does not say when it last moved must not be marked past its limit")
	}
	// The hive's own draft counts its limit from when it went on offer (the
	// last worker turn books that time), not from when it last moved.
	draft := it
	draft.Modifiers = []string{modDraft}
	draft.UpdatedAt = &moved
	s.ownDraftTurns().book(s.canonicalLaneRepo(oneFixerRepo), hiveReworkRedCheck, "h26002", now.Add(-20*time.Minute))
	if s.stageTrackerOfferPastLimit(draft, now) {
		t.Fatal("an own draft that went on offer 20m ago is inside its 30m offer limit, whatever it did before")
	}
}

// The lane marks such a row with the offer_past_limit priority reason, and
// the shared arrangement hands it out first whatever the priority-items rule
// says, without starving the ordinary items behind it.
func TestLaneHandsOutAnOfferPastItsLimitFirst27710(t *testing.T) {
	s, _ := hiveReworkTestServer(t, nil)
	s.deps.Config.Hub.PRWaitOfferLimit = "" // the default limit, not the helper's
	s.laneSnapshots().invalidate()
	byNumber, _, _ := hiveReworkLane(t, s)
	for _, n := range []int{hiveReworkConflict, hiveReworkRedCheck, hiveReworkChanges} {
		row, ok := byNumber[n]
		if !ok {
			t.Fatalf("#%d is not offered: %v", n, byNumber)
		}
		if !row.Priority || !slices.Contains(row.PriorityReasons, ghpkg.PriorityReasonOfferPastLimit) {
			t.Fatalf("#%d is on offer past its limit and must be handed out first: %+v", n, row)
		}
	}
	// #25724 is offered too, but it says nothing about when it last moved, so
	// pr_wait gives it no deadline and the lane gives it no mark: it stays in
	// the ordinary order (the rule the count `pr-waiting-without-owner-or-
	// deadline` carries on the reading side).
	if row, ok := byNumber[oneFixerPR]; !ok {
		t.Fatalf("#%d is not offered: %v", oneFixerPR, byNumber)
	} else if row.Priority || slices.Contains(row.PriorityReasons, ghpkg.PriorityReasonOfferPastLimit) {
		t.Fatalf("#%d says nothing about when it last moved and must not be marked: %+v", oneFixerPR, row)
	}
	// The arrangement itself, with the priority-items rule off: the overdue
	// row leads and the ordinary items keep their order.
	off := false
	s.deps.Config.Hub.PriorityItems = &config.PriorityItemsConfig{Enabled: &off}
	items := []clankerRoleWorkItem{
		{Repo: oneFixerRepo, Number: 1},
		{Repo: oneFixerRepo, Number: 2},
		{Repo: oneFixerRepo, Number: 3, offerOverdue: true},
		{Repo: oneFixerRepo, Number: 4},
	}
	got := s.arrangeLanePriority(items)
	if order := laneNumbers(got); !slices.Equal(order, []int{3, 1, 2, 4}) {
		t.Fatalf("order = %v, want the offer past its limit first, the rest as they came", order)
	}
	if row := got[0]; !row.Priority || !slices.Equal(row.PriorityReasons, []string{ghpkg.PriorityReasonOfferPastLimit}) {
		t.Fatalf("the overdue row must say why it leads: %+v", row)
	}
	for _, row := range got[1:] {
		if row.Priority || row.PriorityReasons != nil {
			t.Fatalf("an ordinary row is marked: %+v", row)
		}
	}
	// The starvation guard still interleaves ordinary items.
	many := []clankerRoleWorkItem{
		{Repo: oneFixerRepo, Number: 11, offerOverdue: true},
		{Repo: oneFixerRepo, Number: 12, offerOverdue: true},
		{Repo: oneFixerRepo, Number: 13, offerOverdue: true},
		{Repo: oneFixerRepo, Number: 14, offerOverdue: true},
		{Repo: oneFixerRepo, Number: 15},
	}
	if order := laneNumbers(s.arrangeLanePriority(many)); !slices.Equal(order, []int{11, 12, 13, 15, 14}) {
		t.Fatalf("order = %v, want the ordinary_after guard to keep an ordinary item reachable", order)
	}
}

// The no-taker reason follows the connected relays and the hand-out switch:
// with the switch off a lane worker polling the lane can still take the row,
// so that is no reason to read the offer stuck.
func TestOfferNoTakerFollowsTheConnectedRelays27710(t *testing.T) {
	s, hub := laneReworkTestServer(t, nil)
	if !s.stageTrackerOfferNoTaker() {
		t.Fatal("no relay connected: want no taker")
	}
	laneReworkScanner(hub, laneReworkAuthor)
	if s.stageTrackerOfferNoTaker() {
		t.Fatal("a scanner relay is connected: want a taker")
	}
	off := false
	s.deps.Config.Contribute.RelayLaneRework = &off
	if s.stageTrackerOfferNoTaker() {
		t.Fatal("the hand-out is off: want no reason (a lane worker can still take the row)")
	}
}

// A waiting row the lane offers reads stuck with that reason once its limit
// passes and no relay can be handed it, and offered again the moment one can.
func TestOfferWithNoRelayToHandItToReadsStuck27710(t *testing.T) {
	s, hub := laneReworkTestServer(t, nil)
	simpleMode(s, true)
	now := time.Now()
	moved := now.Add(-2 * time.Hour)
	it := StageTrackerItem{Kind: "pr", Repo: oneFixerRepo, Number: hiveReworkRedCheck, Head: "h26002",
		Author: hiveReworkBot, AuthorKind: authorKindHive, UpdatedAt: &moved,
		CIActivity: &StageTrackerActivity{State: "failing", Head: "h26002"},
		Work:       &StageTrackerWork{Idle: workIdleNobody}}
	f := s.stageTrackerPRWaitFacts(it, now)
	if !f.offered {
		t.Fatalf("facts = %+v, want the lane to offer the red rework row", f)
	}
	if !f.noTaker {
		t.Fatal("no relay is connected: want the no-taker reason")
	}
	w := stageTrackerPRWaitOf(it, StageTrackerSimple{Stage: simpleStagePR}, f)
	if w == nil || w.State != prWaitStuck || w.For != prWaitForNoTaker || w.Deadline != nil || w.unowned() {
		t.Fatalf("pr_wait = %+v, want stuck with the no-taker reason, no deadline, not counted", w)
	}
	it.PRWait = w
	hover := stageTrackerWaitingFor(it, 0, now)
	if !strings.Contains(hover, "a relay that can be handed lane rework to connect") || !strings.Contains(hover, "none is connected now") {
		t.Fatalf("hover = %q, want it to wait for a relay to connect", hover)
	}
	// A relay connects: the offer is the honest reading again, past its limit
	// and counted, saying the step that runs.
	laneReworkScanner(hub, laneReworkAuthor)
	f = s.stageTrackerPRWaitFacts(it, now)
	w = stageTrackerPRWaitOf(it, StageTrackerSimple{Stage: simpleStagePR}, f)
	if w == nil || w.State != prWaitOffered || !w.unowned() {
		t.Fatalf("pr_wait = %+v, want the offered state back, counted", w)
	}
}
