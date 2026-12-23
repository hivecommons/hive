package dashboard

import (
	"fmt"
	"slices"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// hivecommons/hive#26453 (split from hivecommons/hive#26234): the
// websocket relay's issue selection did not read the priority mark the lanes
// order by (hivecommons/hive#26224), so a starred issue listed behind older
// ordinary issues was handed out after them.
//
// These tests pin the relay's issue order: priority issues first, right after
// the operator's pin; one ordinary issue after every ordinary_after priority
// issues in a row; and the order without the mark when hub.priority_items is
// off.

// relayIssueHandOuts asks for an issue n times, each time as a new relay of
// another login, and returns the issue numbers in the order they were handed
// out. Every relay keeps its issue, so each ask sees only what is left. A
// relay is registered just before it asks: no other contributor is waiting
// then, so the round-robin holds nothing back.
func relayIssueHandOuts(t *testing.T, hub *ContributeWSHub, n int) []int {
	t.Helper()
	got := make([]int, 0, n)
	for i := 1; i <= n; i++ {
		relay := oneWorkerRelay(hub, fmt.Sprintf("worker%d", i), fmt.Sprintf("conn-%d", i))
		msg := hub.selectTask(relay)
		if msg == nil || msg.Type != "task_assign" {
			t.Fatalf("ask %d of %d was not answered with an issue (handed out so far: %v): %+v", i, n, got, msg)
		}
		got = append(got, msg.Number)
	}
	return got
}

// An issue an owner starred is handed out before the ordinary issues listed
// ahead of it.
func TestRelaySelectionStarredIssueIsOfferedFirst(t *testing.T) {
	s, hub := oneWorkerServer(t, 1, 2, 3)
	starAs(t, s, "olive", config.RoleOwner, "myorg/repo1#3")
	if got, want := relayIssueHandOuts(t, hub, 3), []int{3, 1, 2}; !slices.Equal(got, want) {
		t.Fatalf("with #3 starred by an owner the hand-out order = %v, want %v", got, want)
	}
}

// The starvation guard: after ordinary_after priority issues in a row the
// next ask is offered an ordinary issue first.
func TestRelaySelectionOrdinaryIssueIsNotStarved(t *testing.T) {
	s, hub := oneWorkerServer(t, 1, 2, 3, 4)
	one := 1
	s.deps.Config.Hub.PriorityItems = &config.PriorityItemsConfig{OrdinaryAfter: &one}
	starAs(t, s, "olive", config.RoleOwner, "myorg/repo1#3", "myorg/repo1#4")
	if got, want := relayIssueHandOuts(t, hub, 4), []int{3, 1, 4, 2}; !slices.Equal(got, want) {
		t.Fatalf("with ordinary_after 1 the hand-out order = %v, want %v: one ordinary issue after each priority issue", got, want)
	}
}

// ordinary_after 0 turns the guard off: every priority issue goes first.
func TestRelaySelectionOrdinaryAfterZeroOffersEveryPriorityIssueFirst(t *testing.T) {
	s, hub := oneWorkerServer(t, 1, 2, 3, 4)
	zero := 0
	s.deps.Config.Hub.PriorityItems = &config.PriorityItemsConfig{OrdinaryAfter: &zero}
	starAs(t, s, "olive", config.RoleOwner, "myorg/repo1#3", "myorg/repo1#4")
	if got, want := relayIssueHandOuts(t, hub, 4), []int{3, 4, 1, 2}; !slices.Equal(got, want) {
		t.Fatalf("with ordinary_after 0 the hand-out order = %v, want %v: every priority issue first", got, want)
	}
}

// The default guard is 3: with four priority issues queued, the fourth ask is
// handed the ordinary issue, and the fifth the last priority issue.
func TestRelaySelectionDefaultGuardHandsOutAnOrdinaryIssueAfterThreePriorityOnes(t *testing.T) {
	s, hub := oneWorkerServer(t, 1, 2, 3, 4, 5)
	starAs(t, s, "olive", config.RoleOwner, "myorg/repo1#2", "myorg/repo1#3", "myorg/repo1#4", "myorg/repo1#5")
	if got, want := relayIssueHandOuts(t, hub, 5), []int{2, 3, 4, 1, 5}; !slices.Equal(got, want) {
		t.Fatalf("with the default ordinary_after the hand-out order = %v, want %v: one ordinary issue after three priority issues", got, want)
	}
}

// With hub.priority_items off a star changes nothing: the order is the order
// without the mark. This test passes before the change too; it is the guard
// against the change leaking into a hive that turned the rule off.
func TestRelaySelectionPriorityItemsOffKeepsTheOrder(t *testing.T) {
	s, hub := oneWorkerServer(t, 1, 2, 3, 4)
	off := false
	s.deps.Config.Hub.PriorityItems = &config.PriorityItemsConfig{Enabled: &off}
	starAs(t, s, "olive", config.RoleOwner, "myorg/repo1#3", "myorg/repo1#4")
	if got, want := relayIssueHandOuts(t, hub, 4), []int{1, 2, 3, 4}; !slices.Equal(got, want) {
		t.Fatalf("with hub.priority_items off the hand-out order = %v, want %v: the order without the mark", got, want)
	}
}

// The operator's queue pin stays the first key: a pinned ordinary issue is
// handed out before a starred one. This test passes before the change too; it
// is the guard against putting the new key above the pin.
func TestRelaySelectionOperatorPinStaysAheadOfPriorityIssues(t *testing.T) {
	s, hub := oneWorkerServer(t, 1, 2)
	starAs(t, s, "olive", config.RoleOwner, "myorg/repo1#2")
	s.deps.Config.Hub.ContributeQueueOrder = []string{"myorg/repo1#1"}
	if got, want := relayIssueHandOuts(t, hub, 2), []int{1, 2}; !slices.Equal(got, want) {
		t.Fatalf("with #1 pinned by the operator and #2 starred the hand-out order = %v, want %v: the pin stays the first key", got, want)
	}
}
