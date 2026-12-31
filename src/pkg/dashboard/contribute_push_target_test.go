package dashboard

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/forge"
	standbypkg "github.com/hivecommons/hive/pkg/standby"
)

// stubForkReader answers forge.RepoReader from a map of repo -> Repo; a repo
// not in the map reads as an error (a fork that does not exist yet).
type stubForkReader struct {
	mu    sync.Mutex
	repos map[string]forge.Repo
	reads int
}

func (s *stubForkReader) GetRepo(_ context.Context, repo string) (*forge.Repo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	r, ok := s.repos[strings.ToLower(repo)]
	if !ok {
		return nil, errors.New("404 Not Found")
	}
	return &r, nil
}

// hivecommons/hive#28935: a contributor whose fork of the repository is
// archived is not handed its issue. The worker is offered the next repository
// instead, the archived one is withheld for that account only, and another
// contributor with a writable fork is still offered the issue.
func TestForkArchived_NotOfferedToThatContributor(t *testing.T) {
	hub, s := covK2Hub(t)
	pushHoldRepos(s, []int{301}, []int{302})
	reader := &stubForkReader{repos: map[string]forge.Repo{
		"walled/repo": {FullName: "walled/repo", Archived: true, Parent: "myorg/repo"},
	}}
	hub.forkRepoReaderHook = reader
	walled := streakConn("walled")

	msg := hub.selectTask(walled)
	if msg == nil || msg.Type != "task_assign" || msg.Repo != "myorg/fresh" || msg.Number != 302 {
		t.Fatalf("a contributor with an archived fork must be offered the other repository's work, got %+v", msg)
	}
	if fork, archived := hub.forkArchivedSkip("myorg/repo", "walled", time.Now()); !archived || fork != "walled/repo" {
		t.Fatalf("the archived fork must be remembered for the scan, got fork=%q archived=%v", fork, archived)
	}
	if hub.isTaskInFailureCooldown("myorg/repo", 301) || hub.recentFailureCount("myorg/repo", 301) != 0 {
		t.Fatal("an archived fork must not book a failure or a cooldown on the issue")
	}

	// A second worker with a writable target is offered the same issue.
	other := streakConn("other")
	if msg := hub.selectTask(other); msg == nil || msg.Type != "task_assign" || msg.Repo != "myorg/repo" || msg.Number != 301 {
		t.Fatalf("another contributor must still be offered the issue, got %+v", msg)
	}
}

// When the archived fork's repository is the only work, the answer is
// no_matching_work and its message names the cause and the one step that
// fixes it.
func TestForkArchived_OnlyWorkSaysCauseAndFix(t *testing.T) {
	hub, s := covK2Hub(t)
	pushHoldRepos(s, []int{311}, nil)
	hub.forkRepoReaderHook = &stubForkReader{repos: map[string]forge.Repo{
		"walled/repo": {FullName: "walled/repo", Archived: true, Parent: "myorg/repo"},
	}}

	msg := hub.selectTask(streakConn("walled"))
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableNoMatchingWork {
		t.Fatalf("want task_unavailable/%s, got %+v", taskUnavailableNoMatchingWork, msg)
	}
	for _, want := range []string{"walled/repo", "myorg/repo", "archived", "Unarchive"} {
		if !strings.Contains(msg.Message, want) {
			t.Errorf("the message must name %q, got %q", want, msg.Message)
		}
	}
	if msg.Filtered[filterForkArchived] != 1 {
		t.Errorf("filtered[%s] = %d, want 1", filterForkArchived, msg.Filtered[filterForkArchived])
	}
}

// Only an archived fork OF THE TASK'S REPOSITORY withholds: no fork yet, a
// writable fork, or an archived repo that forks something else keep the fork
// workflow, and a failed read is not cached.
func TestContributorForkArchived_OnlyAffirmativeAnswerWithholds(t *testing.T) {
	hub, _ := covK2Hub(t)
	reader := &stubForkReader{repos: map[string]forge.Repo{
		"live/repo":  {FullName: "live/repo", Parent: "myorg/repo"},
		"other/repo": {FullName: "other/repo", Archived: true, Parent: "someone/repo"},
	}}
	hub.forkRepoReaderHook = reader
	ctx := context.Background()
	for _, login := range []string{"live", "other", "nofork"} {
		if _, archived := hub.contributorForkArchived(ctx, "myorg/repo", login); archived {
			t.Errorf("%s: want not archived", login)
		}
	}
	if _, archived := hub.contributorForkArchived(ctx, "myorg/repo", "myorg"); archived {
		t.Error("the repository's owner has no fork to check")
	}
	before := reader.reads
	hub.contributorForkArchived(ctx, "myorg/repo", "live")
	hub.contributorForkArchived(ctx, "myorg/repo", "nofork")
	if got := reader.reads - before; got != 1 {
		t.Errorf("a cached answer is reused and a failed read is not: want 1 new read, got %d", got)
	}
}

// hivecommons/hive#28935, the standby half: pickStandbyCandidate's pre-filter
// must skip a contributor whose fork of the repository is archived (the cache
// the dispatch-time read fills) and fall through to the next candidate, the
// way the selection scan rolls back and rescans. Before the skip, the
// archived-fork relay was picked, leased and minted a token, and the refusal
// aborted the whole dispatch — on a governor-paused lane with auto-dispatch
// that lost the head item's dispatch every status tick.
func TestForkArchived_StandbyFallsThroughToNextCandidate(t *testing.T) {
	hub, _ := covK2Hub(t)
	cfg := standbyTestConfig()
	cfg.Hub.StandbyContributors = []string{"walled", "other"}
	addStandbyConnection(hub, "walled", true)
	addStandbyConnection(hub, "other", true)
	// walled's fork of myorg/repo is archived; the read populates the cache
	// the pre-filter consults.
	hub.forkRepoReaderHook = &stubForkReader{repos: map[string]forge.Repo{
		"walled/repo": {FullName: "walled/repo", Archived: true, Parent: "myorg/repo"},
	}}
	if _, archived := hub.contributorForkArchived(context.Background(), "myorg/repo", "walled"); !archived {
		t.Fatal("the fixture must cache walled's fork as archived")
	}

	if reason := hub.contributorHoldReason(hub.connections["walled"], "myorg/repo", time.Now()); reason != notOfferedForkArchived {
		t.Fatalf("hold reason for the archived-fork relay = %q, want %q", reason, notOfferedForkArchived)
	}
	if reason := hub.contributorHoldReason(hub.connections["other"], "myorg/repo", time.Now()); reason != "" {
		t.Fatalf("hold reason for the writable relay = %q, want none", reason)
	}

	cand, err := hub.pickStandbyCandidate(cfg, "quality", "myorg/repo", standbypkg.ItemMatch{})
	if err != nil {
		t.Fatalf("pickStandbyCandidate: %v", err)
	}
	if got := cand.conn.profile.GitHubUsername; got != "other" {
		t.Fatalf("standby candidate = %q, want other: the archived-fork relay must be skipped before the lease", got)
	}
}
