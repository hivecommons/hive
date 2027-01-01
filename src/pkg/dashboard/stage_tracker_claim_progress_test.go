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
