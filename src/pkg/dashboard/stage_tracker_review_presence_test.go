package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// The Review track used to read queued whenever the hub's dispatch ledger had
// no pending entry, even while a reviewer farm pod was actively holding the
// PR. These tests pin the worker-presence fallback that answers the HAM
// complaint "I can't tell if reviews are progressing": a live heartbeat on the
// PR reads in-progress with its elapsed time and perspective counts, an
// expired heartbeat never does, a ledger entry keeps its own words, and a
// genuinely queued review names its queue age.

func presenceTestPR() github.PullRequest {
	return github.PullRequest{Repo: "hivecommons/buzzsaw", Number: 183, HeadSHA: "abc1234def"}
}

// presenceTestStatus is the joined status the tracker builds from: a live
// external reviewer worker holding this PR as its working review.
func presenceTestStatus(now time.Time) *StatusPayload {
	return &StatusPayload{ClankerAgents: []FrontendClankerAgent{{
		Login:     "reviewer-one",
		Role:      trackerReviewPresenceRole,
		Instance:  "worker-clanker-rv-buzzsaw-183-1",
		Transport: ClankerTransportExternal,
		Since:     now.Add(-6 * time.Minute).UTC().Format(time.RFC3339),
		ExpiresAt: now.Add(90 * time.Second).UTC().Format(time.RFC3339),
		Items: []FrontendClankerAgentItem{{
			Repo: "hivecommons/buzzsaw", Number: 183, Kind: "review", State: "working",
		}},
	}}}
}

// presenceTestAggregate is a half-answered review on the head: two of the five
// expected perspectives have posted a verdict.
func presenceTestAggregate(pr github.PullRequest) *review.Aggregate {
	return &review.Aggregate{
		Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA,
		Perspectives: map[review.Perspective]review.Verdict{
			review.PerspectiveCorrectness: review.VerdictApprove,
			review.PerspectiveSecurity:    review.VerdictApprove,
		},
	}
}

func TestReviewTrackReadsLiveWorkerPresence(t *testing.T) {
	now := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	pr := presenceTestPR()
	status := presenceTestStatus(now)
	expected := stageTrackerExpectedPerspectives(nil)
	// The ledger's own view of the head: queued with no reviewer (the
	// farm's per-PR assignment never reaches it), which is exactly the state
	// that read "Review queued · unassigned" while a pod was reviewing.
	dispatch := review.DispatchState{Waits: []review.ReviewWaitRecord{{
		Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA,
		Reason:  review.ReviewWaitNoFreeReviewer,
		FirstAt: now.Add(-6 * time.Minute), LastAt: now,
	}}}

	act := stageTrackerReviewActivity(pr, nil, presenceTestAggregate(pr), dispatch, status, now)
	if act.State != "unassigned" {
		t.Fatalf("precondition: ledger state = %q, want unassigned", act.State)
	}
	stageTrackerCountPerspectives(act, pr, nil, presenceTestAggregate(pr), dispatch, stageTrackerRepoQualifier(status), expected)

	if !stageTrackerReviewPresenceState(act, status, pr.Repo, pr.Number, now) {
		t.Fatal("a live presence heartbeat on the PR must claim the track")
	}
	if act.State != "reviewing" || !act.Active {
		t.Fatalf("state = %q active = %v, want reviewing and active", act.State, act.Active)
	}
	if want := "Review in progress · 6m · 2/5 perspectives"; act.Caption != want {
		t.Fatalf("caption = %q, want %q", act.Caption, want)
	}
	if act.Elapsed != "6m" {
		t.Fatalf("elapsed = %q, want 6m (the chip prints this beside the state word)", act.Elapsed)
	}
	if act.Actor != "reviewer-one" {
		t.Fatalf("actor = %q, want the worker identity", act.Actor)
	}
	if act.Source != trackerReviewPresenceSource {
		t.Fatalf("source = %q, want %q", act.Source, trackerReviewPresenceSource)
	}
	if act.Blocker != "" {
		t.Fatalf("blocker = %q, want cleared: a worker holding the PR contradicts a queue blocker", act.Blocker)
	}
	if act.Since == nil || !act.Since.Equal(now.Add(-6*time.Minute)) {
		t.Fatalf("since = %v, want the worker's presence since", act.Since)
	}
}

func TestReviewTrackIgnoresExpiredPresence(t *testing.T) {
	now := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	pr := presenceTestPR()
	status := presenceTestStatus(now)
	status.ClankerAgents[0].ExpiresAt = now.Add(-time.Second).UTC().Format(time.RFC3339)

	act := stageTrackerReviewActivity(pr, nil, nil, review.DispatchState{}, status, now)
	before := act.Caption
	if stageTrackerReviewPresenceState(act, status, pr.Repo, pr.Number, now) {
		t.Fatal("an expired heartbeat is not evidence of a working review")
	}
	if act.State == "reviewing" || act.Active || act.Elapsed != "" {
		t.Fatalf("expired presence leaked: state=%q active=%v elapsed=%q", act.State, act.Active, act.Elapsed)
	}
	if act.Caption != before {
		t.Fatalf("caption changed from %q to %q on an expired heartbeat", before, act.Caption)
	}

	// A row with no expiry at all (a relay row) is not presence evidence
	// either: this fallback reads the heartbeat lease only.
	status = presenceTestStatus(now)
	status.ClankerAgents[0].Transport = ClankerTransportRelay
	status.ClankerAgents[0].ExpiresAt = ""
	act = stageTrackerReviewActivity(pr, nil, nil, review.DispatchState{}, status, now)
	if stageTrackerReviewPresenceState(act, status, pr.Repo, pr.Number, now) {
		t.Fatal("a relay row is not a presence lease")
	}
}

func TestReviewTrackKeepsDispatchLedgerEntry(t *testing.T) {
	now := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	pr := presenceTestPR()
	status := presenceTestStatus(now)
	dispatch := review.DispatchState{Pending: []review.PendingReview{{
		Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA,
		Perspective: review.PerspectiveCorrectness, Agent: "hive-reviewer",
		Dispatched: now.Add(-2 * time.Minute),
	}}}

	act := stageTrackerReviewActivity(pr, nil, nil, dispatch, status, now)
	if act.State != "assigned" || act.Actor != "hive-reviewer" || act.Source != "review-dispatch" {
		t.Fatalf("precondition: state=%q actor=%q source=%q, want the ledger's assigned entry", act.State, act.Actor, act.Source)
	}
	caption := act.Caption
	if stageTrackerReviewPresenceState(act, status, pr.Repo, pr.Number, now) {
		t.Fatal("presence must not overwrite a dispatch-ledger entry")
	}
	if act.State != "assigned" || act.Caption != caption || act.Source != "review-dispatch" || act.Active {
		t.Fatalf("ledger entry changed: state=%q caption=%q source=%q active=%v", act.State, act.Caption, act.Source, act.Active)
	}
	if act.Elapsed != "" {
		t.Fatalf("elapsed = %q, want empty: the ledger entry carries its own words", act.Elapsed)
	}
}

func TestReviewTrackNamesQueueAge(t *testing.T) {
	now := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	pr := presenceTestPR()
	dispatch := review.DispatchState{Waits: []review.ReviewWaitRecord{{
		Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA,
		Reason:  review.ReviewWaitNoFreeReviewer,
		FirstAt: now.Add(-42 * time.Minute), LastAt: now,
	}}}

	act := stageTrackerReviewActivity(pr, nil, nil, dispatch, nil, now)
	if act.State != "unassigned" {
		t.Fatalf("state = %q, want unassigned", act.State)
	}
	if want := "Review queued · unassigned · 42m"; act.Caption != want {
		t.Fatalf("caption = %q, want %q", act.Caption, want)
	}
	if act.Elapsed != "42m" {
		t.Fatalf("elapsed = %q, want the queue age", act.Elapsed)
	}

	// Under the threshold the queue age is ordinary scheduling churn and the
	// caption stays plain.
	dispatch.Waits[0].FirstAt = now.Add(-2 * time.Minute)
	act = stageTrackerReviewActivity(pr, nil, nil, dispatch, nil, now)
	if want := "Review queued · unassigned"; act.Caption != want {
		t.Fatalf("fresh queue caption = %q, want %q", act.Caption, want)
	}
	if act.Elapsed != "" {
		t.Fatalf("fresh queue elapsed = %q, want empty", act.Elapsed)
	}
}
