package automerge

import (
	"context"
	"strconv"
	"strings"
	"testing"
)

// withPendingTide puts Prow's tide status on every head, pending, as it stays
// on a train pull request: a train never gets the labels Tide waits for.
func withPendingTide(t *testing.T) {
	t.Helper()
	trainPRStatuses = []map[string]string{{"context": "tide", "state": "pending"}}
	t.Cleanup(func() { trainPRStatuses = nil })
}

// withTrainRequiredChecks gives the base branch a concrete required-check
// policy, so a pending gate on the policy reads as a required check that has
// not finished rather than being skipped as metadata.
func withTrainRequiredChecks(t *testing.T, contexts ...string) {
	t.Helper()
	trainPRRequiredContexts = contexts
	t.Cleanup(func() { trainPRRequiredContexts = nil })
}

// trainPRStatusesTide serves the tide status green on the members' heads and
// pending on the train's own (numbered from 300 up), where a train never gets
// the labels Tide waits for.
func trainPRStatusesTide(sha string) []map[string]string {
	n, _ := strconv.Atoi(strings.TrimLeft(sha, "0"))
	if n >= 300 {
		return []map[string]string{{"context": "tide", "state": "pending"}}
	}
	return []map[string]string{{"context": "tide", "state": "success"}}
}

// A train whose check failed is split although tide is still pending, and the
// check it names is the one that failed (hivecommons/hive#28351).
func TestTrainPRRedSplitsWhileTideIsPending(t *testing.T) {
	withPendingTide(t)
	// "unit" sorts after "tide": the name must not come from tide.
	red := func() []map[string]any {
		return []map[string]any{{"name": "unit", "status": "completed", "conclusion": "failure", "started_at": "2026-12-01T00:00:00Z"}}
	}
	c, fake, plan, front, number := trainPRReconcileFixture(t, red, 10, 11, 12, 13)
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	s := c.trainPRSessionFor(trainPRSessionKey("acme", "widget", "main"))
	if s == nil || len(s.Members) != 2 || len(fake.closed) != 1 || fake.closed[0] != number {
		t.Fatalf("closed = %v session = %+v, want #%d split into its front half", fake.closed, s, number)
	}
	if s.FailedCheck != "unit" {
		t.Fatalf("failed check = %q, want unit", s.FailedCheck)
	}
}

// Tide on the base's own required list does not hold the split either
// (review of hivecommons/hive#28352). A pending required check makes
// EvaluateCommitCI record "required-check-pending:tide" as the state's
// reason, but CommitCIReasonIsPending does not count that reason — the check
// name follows the colon, so it is not one of ReasonIsPending's shapes — and
// OnlyMetaChecksInFlight already leaves the merge gate out, so the train
// still splits at once and names the check that failed.
func TestTrainPRRedSplitsWhenPendingTideIsRequired(t *testing.T) {
	withTrainRequiredChecks(t, "tide", "unit")
	trainPRStatusesFor = trainPRStatusesTide
	t.Cleanup(func() { trainPRStatusesFor = nil })
	// The members carry the policy's checks green (unit included, or the
	// build would seat nobody); the train's own head fails unit beside the
	// pending tide. "unit" sorts after "tide": the name must not come from
	// tide.
	checks := func(sha string) []map[string]any {
		n, _ := strconv.Atoi(strings.TrimLeft(sha, "0"))
		if n >= 300 {
			return []map[string]any{{"name": "unit", "status": "completed", "conclusion": "failure", "started_at": "2026-12-01T00:00:00Z"}}
		}
		return []map[string]any{
			{"name": "ci", "status": "completed", "conclusion": "success", "started_at": "2026-12-01T00:00:00Z"},
			{"name": "unit", "status": "completed", "conclusion": "success", "started_at": "2026-12-01T00:00:00Z"},
		}
	}
	c, fake, plan, front, number := trainPRReconcileFixtureChecks(t, checks, 10, 11, 12, 13)
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	s := c.trainPRSessionFor(trainPRSessionKey("acme", "widget", "main"))
	if s == nil || len(s.Members) != 2 || len(fake.closed) != 1 || fake.closed[0] != number {
		t.Fatalf("closed = %v session = %+v, want #%d split into its front half", fake.closed, s, number)
	}
	if s.FailedCheck != "unit" {
		t.Fatalf("failed check = %q, want unit", s.FailedCheck)
	}
}

// Tide pending beside a check that still runs is a wait, not a failure.
func TestTrainPRWaitsForARunningCheckBesideTide(t *testing.T) {
	withPendingTide(t)
	running := func() []map[string]any {
		return append(trainPRPending(), map[string]any{"name": "lint", "status": "completed", "conclusion": "failure", "started_at": "2026-12-01T00:00:00Z"})
	}
	c, fake, plan, front, number := trainPRReconcileFixture(t, running, 10, 11)
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	s := c.trainPRSessionFor(trainPRSessionKey("acme", "widget", "main"))
	if s == nil || s.Number != number || len(fake.closed) != 0 {
		t.Fatalf("closed = %v session = %+v, want #%d left open until its checks end", fake.closed, s, number)
	}
}

func TestTrainPRFirstFailingNeverNamesAMergeGate(t *testing.T) {
	for _, tc := range []struct {
		notGreen map[string]bool
		want     string
	}{
		{nil, trainPRNoFailingCheck},
		{map[string]bool{"tide": true}, trainPRNoFailingCheck},
		{map[string]bool{"tide": true, "unit": true}, "unit"},
	} {
		if got := trainPRFirstFailing(tc.notGreen); got != tc.want {
			t.Errorf("trainPRFirstFailing(%v) = %q, want %q", tc.notGreen, got, tc.want)
		}
	}
}

// The member a split found is red to every lane at that commit, with the check
// named, although its own checks are green; a new commit is judged afresh.
func TestTrainPRSentBackMemberReadsAsRedInEveryLane(t *testing.T) {
	c, _, plan, _, _ := trainPRReconcileFixture(t, trainPRGreen, 10, 11)
	c.trainPRSendBack(context.Background(), plan, trainPRMemberRef{PR: 11, Head: trainPRSHA(11)}, "ci", 300, "test")
	gate := func(number int, head, lane string) (string, bool) {
		t.Helper()
		_, reason, stop, err := c.currentBaseGate(context.Background(), "acme/widget", "acme", "widget", number, "main", head, false, "behind", nil, lane)
		if err != nil {
			t.Fatalf("gate: %v", err)
		}
		return reason, stop
	}
	for _, lane := range []string{stageLaneSelf, stageLaneTrusted, stageLaneContributor} {
		if reason, stop := gate(11, trainPRSHA(11), lane); !stop || reason != "required-check-failing:ci" {
			t.Errorf("lane %s: reason = %q stop = %v, want required-check-failing:ci", lane, reason, stop)
		}
		if reason, _ := gate(11, trainPRSHA(811), lane); reason == "required-check-failing:ci" {
			t.Errorf("lane %s: a new commit still reads as sent back", lane)
		}
	}
	if reason, _ := gate(10, trainPRSHA(10), stageLaneSelf); reason == "required-check-failing:ci" {
		t.Error("the member that did not fail reads as sent back")
	}
	if reason, handled, err := c.mergeTrainStackQueuedGate(context.Background(), "acme", "widget", "main", 11, trainPRSHA(11), nil); err != nil || !handled || reason != "required-check-failing:ci" {
		t.Errorf("queued lane: reason = %q handled = %v err = %v, want required-check-failing:ci", reason, handled, err)
	}
}
