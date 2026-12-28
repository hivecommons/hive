package dashboard

import (
	"context"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
)

// The hold on the issue of a fork's draft is bounded by facts the draft's
// author does not control (review of hivecommons/hive#27623).

// Every push, edit or comment moves updated_at, so the author of a fork's
// draft could renew the hold for good. The time since it was opened ends it.
func TestForkDraftKeptMovingReleasesItsIssue(t *testing.T) {
	for name, tc := range map[string]struct {
		opened time.Duration
		want   string
	}{
		"opened 23 hours ago": {23 * time.Hour, "task_unavailable"},
		"opened 25 hours ago": {25 * time.Hour, "task_assign"},
	} {
		t.Run(name, func(t *testing.T) {
			facts := forkDraftTestFacts(time.Now().Add(-time.Minute))
			facts.CreatedAt = time.Now().Add(-tc.opened)
			hub, s := unfinishedDraftTestHubWithServer(t, facts)
			simpleMode(s, true)
			msg := hub.selectTask(unfinishedDraftTestRelay("outsider", "c-fork-outsider"))
			if got := unfinishedDraftTestType(msg); got != tc.want {
				t.Fatalf("the fork's draft #202 was %s and moved a minute ago: issue #101 got %s, want %s", name, got, tc.want)
			}
		})
	}

	opened := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
	if got := unfinishedDraftFactsFromPR(&gh.PullRequest{CreatedAt: &gh.Timestamp{Time: opened}}).CreatedAt; !got.Equal(opened) {
		t.Fatalf("the draft's opening time was not read from GitHub, so nothing bounds the hold: got %v, want %v", got, opened)
	}
}

// The hold lasts as long as the takeover can still come under the operator's
// own waits: the offline grace, and twice the offline wait, because a
// heartbeat extends that one by one window.
func TestForkDraftHoldCoversEveryTakeoverWait(t *testing.T) {
	for name, set := range map[string]func(*config.StageLabelsConfig){
		"contributor_grace_offline 6h": func(c *config.StageLabelsConfig) { c.ContributorGraceOffline = "6h" },
		"adoption.after_offline 3h":    func(c *config.StageLabelsConfig) { c.Adoption.AfterOffline = "3h" },
	} {
		t.Run(name, func(t *testing.T) {
			facts := forkDraftTestFacts(time.Now().Add(-5 * time.Hour))
			facts.CreatedAt = time.Now().Add(-6 * time.Hour)
			hub, s := unfinishedDraftTestHubWithServer(t, facts)
			simpleMode(s, true)
			set(&s.deps.Config.Governor.Labels.Stage)
			msg := hub.selectTask(unfinishedDraftTestRelay("outsider", "c-fork-outsider"))
			if got := unfinishedDraftTestType(msg); got != "task_unavailable" {
				t.Fatalf("with %s the hive can still take over draft #202, which moved 5 hours ago, but issue #101 was handed out: got %s, want task_unavailable", name, got)
			}
		})
	}
}

// The sweep never takes over a draft that is parked for a person, so its
// issue does not wait for a takeover.
func TestForkDraftParkedForAPersonDoesNotWaitForTakeover(t *testing.T) {
	facts := forkDraftTestFacts(time.Now().Add(-50 * time.Minute))
	facts.Labels = append(facts.Labels, config.DefaultNeedsHumanLabel)
	hub, s := unfinishedDraftTestHubWithServer(t, facts)
	simpleMode(s, true)
	msg := hub.selectTask(unfinishedDraftTestRelay("outsider", "c-fork-outsider"))
	if got := unfinishedDraftTestType(msg); got != "task_assign" {
		t.Fatalf("draft #202 is parked for a person and is not taken over, but issue #101 waits for the takeover: got %s, want task_assign", got)
	}
}

// A fork's draft that goes out as rework between the live check and the
// commit of the assignment still withholds its issue.
func TestForkDraftBookedDuringTheLiveCheckWithholdsItsIssue(t *testing.T) {
	facts := forkDraftTestFacts(time.Now().Add(-24 * time.Hour))
	facts.Body = "Fixes #101. My own work in progress."
	hub, _ := unfinishedDraftTestHub(t, facts)
	hub.fixPushAccessHook = fixAccessByLogin(nil, fixAccessAllowed)
	hub.fixPRStateHook = func(context.Context, string, int) (fixPRState, string, error) {
		return fixPRStateOpen, "", nil
	}
	read := hub.unfinishedDraftHook
	booked := false
	hub.unfinishedDraftHook = func(ctx context.Context, repo string, number int) (unfinishedDraftFacts, error) {
		if !booked {
			booked = true
			fixer := fixConn(hub, "fixer", fixCaps(capFixPRInterrupt), time.Now())
			if !hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "myorg/repo1", Number: 202, HeadSHA: "abc", Author: "carol", OpenedAt: time.Now().Add(-time.Hour)}) {
				t.Fatal("setup: draft #202 was not queued")
			}
			wantHandedIssue(t, "the fixer", hub.selectFixOnlyTask(fixer), 202)
		}
		return read(ctx, repo, number)
	}

	msg := hub.selectTask(unfinishedDraftTestRelay("outsider", "c-fork-outsider"))
	if !booked {
		t.Fatal("setup: the draft was never read")
	}
	if got := unfinishedDraftTestType(msg); got != "task_unavailable" {
		t.Fatalf("draft #202 went to the fixer during the live check, but its issue #101 was handed to a second worker: got %s, want task_unavailable", got)
	}
}
