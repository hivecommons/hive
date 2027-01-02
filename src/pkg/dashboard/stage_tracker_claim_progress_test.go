package dashboard

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

const claimProgressTestWindow = 30 * time.Minute

func TestClaimProgressOf(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	for _, tc := range []struct {
		name  string
		facts claimProgressFacts
		state string
		text  string
		// release is how long after now the claim is taken back; zero for none.
		release time.Duration
	}{
		{name: "just claimed, nothing seen yet",
			facts: claimProgressFacts{claimedAt: ago(12 * time.Minute), window: claimProgressTestWindow},
			state: claimProgressStarting, text: "no comment, commit or pull request from the holder yet; the hive takes the claim back after 30m without one.",
			release: 18 * time.Minute},
		{name: "an hour in, with a comment four minutes ago",
			facts: claimProgressFacts{claimedAt: ago(65 * time.Minute), sign: ago(4 * time.Minute), report: ago(time.Minute), window: claimProgressTestWindow},
			state: claimProgressWorking, text: "the holder is working: its last comment or commit the hive saw was 4m ago. Its relay last reported 1m ago.",
			release: 26 * time.Minute},
		{name: "past the window with nothing seen",
			facts: claimProgressFacts{claimedAt: ago(45 * time.Minute), window: claimProgressTestWindow},
			state: claimProgressQuiet, text: "no comment, commit or pull request from the holder for 45m; the hive is asking the worker or taking the claim back.",
			release: -15 * time.Minute},
		{name: "a sign older than the window",
			facts: claimProgressFacts{claimedAt: ago(2 * time.Hour), sign: ago(40 * time.Minute), window: claimProgressTestWindow},
			state: claimProgressQuiet, text: "no comment, commit or pull request from the holder for 40m; the hive is asking the worker or taking the claim back.",
			release: -10 * time.Minute},
		{name: "an actively writing relay session",
			facts: claimProgressFacts{claimedAt: ago(45 * time.Minute), report: ago(time.Minute), sessionActivity: ago(3 * time.Minute), window: claimProgressTestWindow},
			state: claimProgressWorking, text: "the holder's live session is actively working: its transcript last changed 3m ago. Its relay last reported 1m ago.",
			release: 27 * time.Minute},
		{name: "a relay that renewed the claim and then went silent",
			facts: claimProgressFacts{claimedAt: ago(45 * time.Minute), renewed: ago(20 * time.Minute), relay: true, window: claimProgressTestWindow},
			state: claimProgressStalled, text: "the holder's relay has not reported since 20m; the claim's own expiry takes it back.",
			release: -15 * time.Minute},
		{name: "a live report keeps a renewed claim out of stalled",
			facts: claimProgressFacts{claimedAt: ago(25 * time.Minute), renewed: ago(time.Minute), report: ago(time.Minute), working: true, relay: true, window: claimProgressTestWindow},
			state: claimProgressStarting, text: "no comment, commit or pull request from the holder yet; the hive takes the claim back after 30m without one. Its relay last reported 1m ago.",
			release: 5 * time.Minute},
		{name: "a paused or parked hold past the window reads quiet, not stalled",
			facts: claimProgressFacts{claimedAt: ago(45 * time.Minute), renewed: ago(20 * time.Minute), relay: true, parked: true, window: claimProgressTestWindow},
			state: claimProgressQuiet, text: "no comment, commit or pull request from the holder for 45m; the hive is asking the worker or taking the claim back.",
			release: -15 * time.Minute},
		{name: "a paused or parked hold inside the window reads starting",
			facts: claimProgressFacts{claimedAt: ago(25 * time.Minute), renewed: ago(5 * time.Minute), relay: true, parked: true, window: claimProgressTestWindow},
			state: claimProgressStarting, text: "no comment, commit or pull request from the holder yet; the hive takes the claim back after 30m without one.",
			release: 5 * time.Minute},
		{name: "a claim no relay renews is never stalled",
			facts: claimProgressFacts{claimedAt: ago(45 * time.Minute), renewed: ago(20 * time.Minute), window: claimProgressTestWindow},
			state: claimProgressQuiet, text: "no comment, commit or pull request from the holder for 45m; the hive is asking the worker or taking the claim back.",
			release: -15 * time.Minute},
		{name: "a branch or pull request is recorded",
			facts: claimProgressFacts{claimedAt: ago(3 * time.Hour), hasPR: true, window: claimProgressTestWindow},
			state: claimProgressWorking, text: "the holder has a branch or pull request under way."},
		{name: "the rule is off",
			facts: claimProgressFacts{claimedAt: ago(3 * time.Hour)},
			state: claimProgressStarting, text: "no comment, commit or pull request from the holder yet."},
		{name: "a sign dated in the future is not shown",
			facts: claimProgressFacts{claimedAt: ago(5 * time.Minute), sign: now.Add(time.Hour), window: claimProgressTestWindow},
			state: claimProgressStarting, text: "no comment, commit or pull request from the holder yet; the hive takes the claim back after 30m without one.",
			release: 25 * time.Minute},
	} {
		got := claimProgressOf(tc.facts, now)
		if got.State != tc.state || got.Text != tc.text {
			t.Errorf("%s: state=%q text=%q, want %q %q", tc.name, got.State, got.Text, tc.state, tc.text)
		}
		switch {
		case tc.release == 0 && got.ReleaseAt != nil:
			t.Errorf("%s: release_at = %v, want none", tc.name, got.ReleaseAt)
		case tc.release != 0 && (got.ReleaseAt == nil || !got.ReleaseAt.Equal(now.Add(tc.release))):
			t.Errorf("%s: release_at = %v, want %v", tc.name, got.ReleaseAt, now.Add(tc.release))
		}
	}
}

func TestClaimProgressSeesLiveSessionActivity(t *testing.T) {
	t0 := time.Now()
	now := t0.Add(config.DefaultClaimNoEvidenceRelease + time.Minute)
	_, s, _, conn := evidenceHub(t, 29473, t0, now)
	conn.mu.Lock()
	conn.lastLeaseRenew = now
	conn.tmuxOutputTask = conn.currentTask.TaskID
	conn.tmuxOutput = []string{"working"}
	conn.tmuxOutputAt = now.Add(-2 * time.Minute)
	conn.mu.Unlock()

	it := StageTrackerItem{Kind: "issue", Repo: "myorg/repo1", Number: 29473, Stage: stagelabels.Claimed.Number(),
		Caption: stageTrackerClaimedCaption, Work: &StageTrackerWork{Active: true}}
	s.stageTrackerApplyClaimProgress(&it, now)
	p := it.Work.Claim
	if p == nil || p.State != claimProgressWorking || !p.Started ||
		p.LastSessionActivityAt == nil || !p.LastSessionActivityAt.Equal(now.Add(-2*time.Minute)) {
		t.Fatalf("work.claim = %+v", p)
	}
	if !strings.Contains(it.Caption, "live session is actively working") {
		t.Fatalf("caption = %q", it.Caption)
	}
}

// Past taskSessionActivityLimit the row stops counting the relay's own
// output report as work, in step with the release rule that stops keeping
// the claim for it: the same pane growth reads quiet, not working.
func TestClaimProgressSessionActivityIsBounded(t *testing.T) {
	t0 := time.Now()
	now := t0.Add(taskSessionActivityLimit + time.Minute)
	_, s, _, conn := evidenceHub(t, 29473, t0, now)
	conn.mu.Lock()
	conn.lastLeaseRenew = now
	conn.tmuxOutputTask = conn.currentTask.TaskID
	conn.tmuxOutput = []string{"working"}
	conn.tmuxOutputAt = now.Add(-2 * time.Minute)
	conn.mu.Unlock()

	it := StageTrackerItem{Kind: "issue", Repo: "myorg/repo1", Number: 29473, Stage: stagelabels.Claimed.Number(),
		Caption: stageTrackerClaimedCaption, Work: &StageTrackerWork{Active: true}}
	s.stageTrackerApplyClaimProgress(&it, now)
	p := it.Work.Claim
	if p == nil || p.State != claimProgressQuiet || p.LastSessionActivityAt != nil {
		t.Fatalf("work.claim = %+v", p)
	}
}

// A relay that renewed the claim and then vanished — no live connection
// works the item any more — reads stalled, not quiet: the heartbeat the
// quiet state assumes is gone, and the claim's own TTL is what takes it back
// (hivecommons/hive#29473).
func TestClaimProgressSeesAVanishedRelayAsStalled(t *testing.T) {
	t0 := time.Now()
	now := t0.Add(config.DefaultClaimNoEvidenceRelease + time.Minute)
	hub, s, _, _ := evidenceHub(t, 29473, t0, now)
	hub.mu.Lock()
	delete(hub.connections, "conn-a")
	hub.mu.Unlock()

	it := StageTrackerItem{Kind: "issue", Repo: "myorg/repo1", Number: 29473, Stage: stagelabels.Claimed.Number(),
		Caption: stageTrackerClaimedCaption, Work: &StageTrackerWork{Active: true}}
	s.stageTrackerApplyClaimProgress(&it, now)
	p := it.Work.Claim
	if p == nil || p.State != claimProgressStalled {
		t.Fatalf("work.claim = %+v", p)
	}
	if !strings.Contains(it.Caption, "has not reported") {
		t.Fatalf("caption = %q", it.Caption)
	}
}

// A paused or parked task's claim is renewed on purpose — the pause sweep
// (sweepPausedTasks) stands in for the task_progress renewals a frozen relay
// no longer sends — so its row must not read the stalled copy a vanished
// relay reads: the connection is there, merely held. It words the claim as
// before the stalled state existed, starting or quiet
// (hivecommons/hive#29473).
func TestClaimProgressPausedHoldIsNotStalled(t *testing.T) {
	t0 := time.Now()
	now := t0.Add(config.DefaultClaimNoEvidenceRelease + time.Minute)
	_, s, _, conn := evidenceHub(t, 29473, t0, now)
	conn.mu.Lock()
	conn.pausedTaskID = conn.currentTask.TaskID
	conn.pausedAt = now.Add(-20 * time.Minute)
	conn.mu.Unlock()

	it := StageTrackerItem{Kind: "issue", Repo: "myorg/repo1", Number: 29473, Stage: stagelabels.Claimed.Number(),
		Caption: stageTrackerClaimedCaption, Work: &StageTrackerWork{Active: true}}
	s.stageTrackerApplyClaimProgress(&it, now)
	p := it.Work.Claim
	if p == nil || p.State != claimProgressQuiet {
		t.Fatalf("work.claim = %+v", p)
	}
	if strings.Contains(it.Caption, "has not reported") {
		t.Fatalf("caption = %q", it.Caption)
	}
}

// A headless session that reports working while its transcript keeps
// advancing renders the working state through the same read the release rule
// makes — the #29473 session-status piggyback beside #29480's pane snapshot.
func TestClaimProgressSeesHeadlessStatusPiggyback(t *testing.T) {
	t0 := time.Now()
	now := t0.Add(config.DefaultClaimNoEvidenceRelease + time.Minute)
	_, s, _, conn := evidenceHub(t, 29473, t0, now)
	conn.mu.Lock()
	conn.lastLeaseRenew = now
	conn.rememberSessionStatusLocked(conn.currentTask.TaskID, sessionStateWorking, 1000, now.Add(-4*time.Minute))
	conn.rememberSessionStatusLocked(conn.currentTask.TaskID, sessionStateWorking, 2000, now.Add(-2*time.Minute))
	conn.mu.Unlock()

	it := StageTrackerItem{Kind: "issue", Repo: "myorg/repo1", Number: 29473, Stage: stagelabels.Claimed.Number(),
		Caption: stageTrackerClaimedCaption, Work: &StageTrackerWork{Active: true}}
	s.stageTrackerApplyClaimProgress(&it, now)
	p := it.Work.Claim
	if p == nil || p.State != claimProgressWorking || !p.Started ||
		p.LastSessionActivityAt == nil || !p.LastSessionActivityAt.Equal(now.Add(-2*time.Minute)) {
		t.Fatalf("work.claim = %+v", p)
	}
}

// The first transcript write a task's heartbeats report only seeds the
// baseline: its mtime can predate the claim — a transcript untouched since
// before the relay picked the item up — so it must not read as session
// activity; only a later value that advances does
// (hivecommons/hive#29473).
func TestClaimProgressFirstTranscriptWriteSeedsTheBaseline(t *testing.T) {
	t0 := time.Now()
	now := t0.Add(config.DefaultClaimNoEvidenceRelease + time.Minute)
	_, s, _, conn := evidenceHub(t, 29473, t0, now)
	conn.mu.Lock()
	conn.lastLeaseRenew = now
	// One heartbeat, the first to report a write for this task: without a
	// seeded baseline its value stamped the hub's clock and read as activity
	// whatever mtime it carried.
	conn.rememberSessionStatusLocked(conn.currentTask.TaskID, sessionStateWorking, 1000, now.Add(-2*time.Minute))
	conn.mu.Unlock()

	it := StageTrackerItem{Kind: "issue", Repo: "myorg/repo1", Number: 29473, Stage: stagelabels.Claimed.Number(),
		Caption: stageTrackerClaimedCaption, Work: &StageTrackerWork{Active: true}}
	s.stageTrackerApplyClaimProgress(&it, now)
	if p := it.Work.Claim; p == nil || p.LastSessionActivityAt != nil || p.Started {
		t.Fatalf("work.claim = %+v", p)
	}
}

// The caption and the stage actor stop saying "work is about to start" once
// the tracker knows what the holder has shown.
func TestClaimProgressRewordsTheRow(t *testing.T) {
	it := StageTrackerItem{Kind: "issue", Work: &StageTrackerWork{Active: true},
		Caption:    stageTrackerClaimedCaption + " — live claim",
		StageActor: &StageTrackerActor{Kind: StageActorHive, Why: "holds the live claim; " + stageTrackerClaimedActorWhy}}
	actor := it.StageActor
	stageTrackerSetClaimProgress(&it, &StageTrackerClaimProgress{State: claimProgressWorking, Text: "the holder is working: its last comment or commit the hive saw was 4m ago."})
	if it.Caption != "Claimed; the holder is working: its last comment or commit the hive saw was 4m ago — live claim" {
		t.Errorf("caption = %q", it.Caption)
	}
	if it.StageActor.Why != "holds the live claim; the holder is working: its last comment or commit the hive saw was 4m ago" {
		t.Errorf("stage actor = %q", it.StageActor.Why)
	}
	if actor.Why != "holds the live claim; "+stageTrackerClaimedActorWhy {
		t.Errorf("the shared stage actor was edited in place: %q", actor.Why)
	}
	if it.Work.Claim == nil || it.Work.Claim.State != claimProgressWorking {
		t.Errorf("work.claim = %+v", it.Work.Claim)
	}
}

// A holder that has only commented is at work: the row says so inside the
// no-evidence window, the claim is kept, and the issue is read for it at most
// once per claimSignLookEvery.
func TestClaimProgressSeesAHoldersComment(t *testing.T) {
	t0 := time.Now()
	now := t0.Add(12 * time.Minute)
	hub, s, _, conn := evidenceHub(t, 742, t0, now)
	conn.mu.Lock()
	conn.lastLeaseRenew = now.Add(-time.Minute)
	conn.mu.Unlock()
	reads := 0
	hub.itemActivity = func(context.Context, string, int, time.Time) ([]ghpkg.IssueEvent, error) {
		reads++
		return []ghpkg.IssueEvent{
			{Event: "commented", Actor: "worker", At: now.Add(-4 * time.Minute)},
			{Event: "commented", Actor: "bystander", At: now.Add(-time.Minute)},
		}, nil
	}
	row := func(at time.Time) StageTrackerItem {
		it := StageTrackerItem{Kind: "issue", Repo: "myorg/repo1", Number: 742, Stage: stagelabels.Claimed.Number(),
			Caption: stageTrackerClaimedCaption, Work: &StageTrackerWork{Active: true}}
		s.stageTrackerApplyClaimProgress(&it, at)
		return it
	}

	if it := row(now); it.Work.Claim == nil || it.Work.Claim.State != claimProgressStarting || it.Work.Claim.Started || it.Work.Claim.LastSignAt != nil {
		t.Fatalf("before the hive looked: work.claim = %+v", it.Work.Claim)
	}
	if n := hub.releaseEvidencelessClaims(now); n != 0 {
		t.Fatalf("released %d claims inside the window", n)
	}
	hub.releaseEvidencelessClaims(now.Add(time.Minute))
	if reads != 1 {
		t.Fatalf("the issue was read %d times inside %v, want 1", reads, claimSignLookEvery)
	}
	it := row(now)
	c := it.Work.Claim
	if c == nil || c.State != claimProgressWorking || !c.Started || c.LastSign != claimSignComment || c.LastSignAt == nil || !c.LastSignAt.Equal(now.Add(-4*time.Minute)) {
		t.Fatalf("after the hive looked: work.claim = %+v", c)
	}
	if c.LastReportAt == nil || !c.LastReportAt.Equal(now.Add(-time.Minute)) {
		t.Errorf("last_report_at = %v", c.LastReportAt)
	}
	if strings.Contains(it.Caption, "about to start") || !strings.HasPrefix(it.Caption, "Claimed; the holder is working") {
		t.Errorf("caption = %q", it.Caption)
	}
	conn.mu.Lock()
	conn.lastPong = now.Add(claimSignLookEvery)
	conn.mu.Unlock()
	hub.releaseEvidencelessClaims(now.Add(claimSignLookEvery))
	if reads != 2 {
		t.Errorf("the issue was read %d times after %v, want 2", reads, claimSignLookEvery)
	}
}

// The row reads the item's own window off the assigned task, the same labels
// the release rule reads, so the caption a worker sees and the release the
// hive makes cannot disagree: a task marked size/xl with
// no_evidence_release_large_s set is promised the large window
// (hivecommons/hive#29473).
func TestClaimProgressCaptionReadsTheLargeWindow(t *testing.T) {
	t0 := time.Now()
	now := t0.Add(12 * time.Minute)
	large := time.Hour
	_, s, _, conn := evidenceHub(t, 28663, t0, now)
	s.deps.Config.Governor.Claims.NoEvidenceReleaseLargeS = int(large / time.Second)
	conn.mu.Lock()
	conn.currentTask.Labels = []string{"size/xl"}
	conn.mu.Unlock()
	it := StageTrackerItem{Kind: "issue", Repo: "myorg/repo1", Number: 28663, Stage: stagelabels.Claimed.Number(),
		Caption: stageTrackerClaimedCaption, Work: &StageTrackerWork{Active: true}}
	s.stageTrackerApplyClaimProgress(&it, now)
	c := it.Work.Claim
	if c == nil {
		t.Fatalf("work.claim is nil; caption = %q", it.Caption)
	}
	if !strings.Contains(it.Caption, "the hive takes the claim back after 1h without one") {
		t.Errorf("caption = %q, want the large window in it", it.Caption)
	}
	if c.ReleaseAt == nil || !c.ReleaseAt.Equal(t0.Add(large)) {
		t.Errorf("release_at = %v, want %v", c.ReleaseAt, t0.Add(large))
	}

	// An item that is not large keeps the plain window on the row.
	conn.mu.Lock()
	conn.currentTask.Labels = []string{"size/m"}
	conn.mu.Unlock()
	s.stageTrackerApplyClaimProgress(&it, now)
	if c := it.Work.Claim; c == nil || c.ReleaseAt == nil || !c.ReleaseAt.Equal(t0.Add(config.DefaultClaimNoEvidenceRelease)) {
		t.Errorf("a size/m row promises the large release: work.claim = %+v", c)
	}
}

// The plain rule off turns the whole rule off, the large window included: a
// size/xl item with no_evidence_release_large_s set is promised nothing on
// the row while no_evidence_release_s is off, because the release never
// comes — the caption and the release cannot disagree
// (hivecommons/hive#29473).
func TestClaimProgressCaptionPromisesNothingWhenTheRuleIsOff(t *testing.T) {
	t0 := time.Now()
	now := t0.Add(2 * time.Hour)
	hub, s, l, conn := evidenceHub(t, 28664, t0, now)
	s.deps.Config.Governor.Claims.NoEvidenceReleaseS = -1
	s.deps.Config.Governor.Claims.NoEvidenceReleaseLargeS = 3600
	conn.mu.Lock()
	conn.currentTask.Labels = []string{"size/xl"}
	conn.mu.Unlock()

	it := StageTrackerItem{Kind: "issue", Repo: "myorg/repo1", Number: 28664, Stage: stagelabels.Claimed.Number(),
		Caption: stageTrackerClaimedCaption, Work: &StageTrackerWork{Active: true}}
	s.stageTrackerApplyClaimProgress(&it, now)
	c := it.Work.Claim
	if c == nil {
		t.Fatalf("work.claim is nil; caption = %q", it.Caption)
	}
	if c.ReleaseAt != nil {
		t.Errorf("release_at = %v with the rule off, want none promised", c.ReleaseAt)
	}
	if strings.Contains(it.Caption, "takes the claim back") {
		t.Errorf("caption = %q with the rule off, want no take-back promised", it.Caption)
	}
	// The release agrees: past the plain window and past the large one, the
	// claim stands.
	if n := hub.releaseEvidencelessClaims(now); n != 0 {
		t.Fatalf("no-evidence release released %d claims with the rule off, want 0", n)
	}
	if _, ok := l.Lookup("myorg/repo1", 28664); !ok {
		t.Fatal("the claim was released with the rule off")
	}
}

// A read that fails is not a sign of work: the row keeps "nothing yet".
func TestClaimProgressFailedReadShowsNoSign(t *testing.T) {
	t0 := time.Now()
	now := t0.Add(config.DefaultClaimNoEvidenceRelease + time.Minute)
	hub, s, _, _ := evidenceHub(t, 743, t0, now)
	hub.itemActivity = func(context.Context, string, int, time.Time) ([]ghpkg.IssueEvent, error) {
		return nil, errors.New("boom")
	}
	if n := hub.releaseEvidencelessClaims(now); n != 0 {
		t.Fatalf("released %d claims on a failed read", n)
	}
	it := StageTrackerItem{Kind: "issue", Repo: "myorg/repo1", Number: 743, Stage: stagelabels.Claimed.Number(),
		Caption: stageTrackerClaimedCaption, Work: &StageTrackerWork{Active: true}}
	s.stageTrackerApplyClaimProgress(&it, now)
	if c := it.Work.Claim; c == nil || c.LastSignAt != nil || c.State != claimProgressQuiet {
		t.Fatalf("work.claim = %+v", c)
	}
}

// A row with no contributor claim behind it keeps its caption.
func TestClaimProgressLeavesOtherRowsAlone(t *testing.T) {
	_, s, _ := claimsHub(t)
	it := StageTrackerItem{Kind: "issue", Repo: "myorg/repo1", Number: 9, Stage: stagelabels.Claimed.Number(),
		Caption: stageTrackerClaimedCaption, Work: &StageTrackerWork{Active: true}}
	s.stageTrackerApplyClaimProgress(&it, time.Now())
	if it.Work.Claim != nil || it.Caption != stageTrackerClaimedCaption {
		t.Fatalf("row = %+v caption = %q", it.Work.Claim, it.Caption)
	}
}
