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

	cand, err := hub.pickStandbyCandidate(cfg, "quality", "myorg/repo", false, standbypkg.ItemMatch{})
	if err != nil {
		t.Fatalf("pickStandbyCandidate: %v", err)
	}
	if got := cand.conn.profile.GitHubUsername; got != "other" {
		t.Fatalf("standby candidate = %q, want other: the archived-fork relay must be skipped before the lease", got)
	}
}

// hivecommons/hive#28935, the mid-run half: a worker that was already handed
// the issue finishes the fix and has its push refused because its fork is
// archived. The refusal books the hold on the FIRST report (the issue's
// "a push refused for this reason is not counted as a failed attempt"), the
// account is withheld from the repository under fork_archived, and the issue
// carries ONE comment naming the cause and the one step that fixes it. A
// second report from the same account repeats none of it, and another
// contributor is still offered the issue.
func TestForkArchived_RefusalReleasesAndNotesOnce(t *testing.T) {
	hub, s := covK2Hub(t)
	pushHoldRepos(s, []int{321}, []int{322})
	rec := &noteRecorder{}
	hub.claimCommenter = rec
	walled := streakConn("walled")
	task := pushHoldTask("myorg/repo", 320)

	report := hub.recordRepoPushHoldReport(walled, task, forkArchivedReason567)
	if !report.booked() {
		t.Fatal("an archived-fork refusal must book the hold on the first report, not on a second")
	}
	if !report.archived {
		t.Fatal("the report must carry the archived flag")
	}
	hub.announceRepoPushHold(walled, task, forkArchivedReason567, report)
	hub.forkArchived.posts.Wait()

	// Not a failed attempt: nothing is booked against the issue.
	if hub.isTaskInFailureCooldown("myorg/repo", 320) || hub.recentFailureCount("myorg/repo", 320) != 0 {
		t.Fatal("an archived-fork refusal must not book a failure or a cooldown on the issue")
	}
	// No second worker from this account is offered the same wall: the cache
	// entry withholds the repository under fork_archived (the push hold does
	// too), and the contributor is offered the other repository's work.
	if fork, archived := hub.forkArchivedSkip("myorg/repo", "walled", time.Now()); !archived || fork != "walled/repo" {
		t.Fatalf("the refusal must remember the fork as archived, got fork=%q archived=%v", fork, archived)
	}
	msg := hub.selectTask(walled)
	if msg == nil || msg.Type != "task_assign" || msg.Repo != "myorg/fresh" || msg.Number != 322 {
		t.Fatalf("the refused contributor must be offered the other repository's work, got %+v", msg)
	}
	// The issue says what happened, once, in plain words.
	if rec.count() != 1 {
		t.Fatalf("the issue must carry exactly one archived-fork note, got %d", rec.count())
	}
	for _, want := range []string{"myorg/repo#320", "walled/repo", "archived", "Unarchive", forkArchivedRefusalMarker} {
		if !strings.Contains(rec.last(), want) {
			t.Errorf("the note must name %q, got %q", want, rec.last())
		}
	}

	// A second refusal from the same account, inside the standing hold, books
	// nothing new and repeats no comment.
	again := hub.recordRepoPushHoldReport(walled, pushHoldTask("myorg/repo", 320), forkArchivedReason581)
	if again.booked() || again.outcome != repoPushInsideHold {
		t.Fatalf("a report inside the standing hold must change nothing, got %+v", again)
	}
	hub.announceRepoPushHold(walled, task, forkArchivedReason581, again)
	hub.forkArchived.posts.Wait()
	if rec.count() != 1 {
		t.Fatalf("the note must not be repeated, got %d", rec.count())
	}

	// Another contributor is still offered the issue.
	if msg := hub.selectTask(streakConn("other")); msg == nil || msg.Type != "task_assign" || msg.Repo != "myorg/repo" || msg.Number != 321 {
		t.Fatalf("another contributor must still be offered the issue, got %+v", msg)
	}
}

// TestForkArchived_RefusalWireShape drives the real task_complete handler
// with the #567 incident reason: the notice the relay gets names the archived
// fork and its repair (not the workflow-scope diagnosis), the hold books at
// once, the issue is released rather than failed, and the issue carries the
// one comment.
func TestForkArchived_RefusalWireShape(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	conn, reg := pushHoldWire(t, s, ts, "archived-fork-user")
	pushHoldRepos(s, []int{351}, []int{352})
	rec := &noteRecorder{}
	s.contributeHub.claimCommenter = rec

	conn.WriteJSON(WSMessage{Type: "ready", Seq: 2})
	assign := readMsg(t, conn)
	if assign.Type != "task_assign" || assign.Repo != "myorg/repo" {
		t.Fatalf("expected a task in myorg/repo, got %+v", assign)
	}
	conn.WriteJSON(WSMessage{
		Type: "task_complete", TaskID: assign.TaskID, Result: "completed",
		CompletionSignal: completionSignalVerdict, VerdictReason: forkArchivedReason567,
	})
	notice := readMsg(t, conn)
	if notice.Type != "notice" {
		t.Fatalf("the completion must be answered with the push hold notice, got %+v", notice)
	}
	for _, want := range []string{"myorg/repo", "archived", "Unarchive"} {
		if !strings.Contains(notice.Message, want) {
			t.Errorf("the notice must name %q, got %q", want, notice.Message)
		}
	}
	if strings.Contains(notice.Message, "workflow scope") {
		t.Errorf("the notice must not diagnose a missing workflow scope for an archived fork, got %q", notice.Message)
	}

	s.contributeHub.forkArchived.posts.Wait()
	if rec.count() != 1 {
		t.Fatalf("the issue must carry exactly one archived-fork note, got %d", rec.count())
	}
	for _, want := range []string{"myorg/repo#351", "archived-fork-user/repo", "archived", "Unarchive"} {
		if !strings.Contains(rec.last(), want) {
			t.Errorf("the note must name %q, got %q", want, rec.last())
		}
	}

	// The hold keeps this account off the repository: the next ready is
	// answered with the other repository's work.
	conn.WriteJSON(WSMessage{Type: "ready", Seq: 3})
	next := readMsg(t, conn)
	if next.Type != "task_assign" || next.Repo != "myorg/fresh" || next.Number != 352 {
		t.Fatalf("the refused contributor must be offered the other repository, got %+v", next)
	}
	hold, active := s.contributeHub.contributorRepoPushHoldActive(reg["contributor_id"], "myorg/repo", time.Now())
	if !active || hold.Count != 1 {
		t.Fatalf("want a first hold for the contributor, got active=%v %+v", active, hold)
	}
	// Released, not failed: the ten-minute release cooldown and nothing
	// else. bookReleaseCooldownKey stamps the failure ledger's timestamp
	// without a count, so isTaskInFailureCooldown is the release's own
	// signal here (TestRepoPushHold_IdleCompletionReleasesTheIssue reads it
	// the same way); what must stay empty is the completion cooldown and
	// the consecutive-failure count.
	if s.contributeHub.isTaskInCooldown("myorg/repo", 351) {
		t.Fatal("an archived-fork refusal must not book the completion cooldown on the issue")
	}
	if !s.contributeHub.isTaskInFailureCooldown("myorg/repo", 351) {
		t.Fatal("a released issue must get the ten-minute release cooldown")
	}
	if n := s.contributeHub.recentFailureCount("myorg/repo", 351); n != 0 {
		t.Fatalf("an archived-fork refusal must not count toward the issue's quarantine, got %d", n)
	}
}

// TestForkArchived_RefusalUsesFixRepoPushTarget: for a task that routes its
// fix to another managed repository (#28829), the push target — and so the
// cached archived answer, the booked hold and the classifier's named-fork
// guard — is the FIX repository, while the comment goes on the issue itself.
func TestForkArchived_RefusalUsesFixRepoPushTarget(t *testing.T) {
	hub, _ := covK2Hub(t)
	rec := &noteRecorder{}
	hub.claimCommenter = rec
	task := &WSTaskAssign{TaskID: "ct-fixrepo-5", Kind: "issue", Repo: "myorg/issues", FixRepo: "myorg/repo", Number: 5}
	walled := streakConn("walled")

	report := hub.recordRepoPushHoldReport(walled, task, forkArchivedReason567)
	hub.announceRepoPushHold(walled, task, forkArchivedReason567, report)
	hub.forkArchived.posts.Wait()

	if fork, archived := hub.forkArchivedSkip("myorg/repo", "walled", time.Now()); !archived || fork != "walled/repo" {
		t.Fatalf("the cached answer must land on the fix repository (the push target), got fork=%q archived=%v", fork, archived)
	}
	if _, archived := hub.forkArchivedSkip("myorg/issues", "walled", time.Now()); archived {
		t.Fatal("the issue's own repository is not the push target and must not be withheld")
	}
	// The hold follows the push target too, where the selection scan looks
	// for it (contribute_select.go checks the fix repository for a
	// fix-repository task): booked on the fix repository, not on the issue's,
	// so past the cache's 30 minutes the push target stays withheld and the
	// notice names the repository the contributor could not push to.
	if hold, active := hub.contributorRepoPushHoldActive(contributorFlapIdentity(walled), "myorg/repo", time.Now()); !active || hold.Count != 1 {
		t.Fatalf("the hold must be booked on the fix repository (the push target), got active=%v %+v", active, hold)
	}
	if _, active := hub.contributorRepoPushHoldActive(contributorFlapIdentity(walled), "myorg/issues", time.Now()); active {
		t.Fatal("the hold must not be booked on the issue's own repository, which is not the push target")
	}
	if rec.count() != 1 || !strings.Contains(rec.last(), "myorg/issues#5") || !strings.Contains(rec.last(), "myorg/repo") {
		t.Fatalf("the note must sit on the issue and name the fix repository, got %d notes, last %q", rec.count(), rec.last())
	}

	// A reason that names the fork names a fork of the FIX repository (the
	// push target), so the classifier's named-fork guard must read it
	// against that — against the issue's repository it would be a fork of
	// some other repository and book nothing.
	named := hub.recordRepoPushHoldReport(streakConn("named"), task,
		"agent reported complete without a pull request: push to fork named/repo rejected because the fork is archived (403)")
	if !named.booked() || !named.archived {
		t.Fatalf("a reason naming the fork of the fix repository must book the hold on the first report, got %+v", named)
	}
	if _, active := hub.contributorRepoPushHoldActive("named", "myorg/repo", time.Now()); !active {
		t.Fatal("a named-fork refusal must hold the fix repository (the push target)")
	}
}

// TestForkArchived_HoldNoticeAndCommentWords: the notice and the comment use
// the same words as the idle message — the cause ("archived") and the one
// step that fixes it — and never the workflow-scope repair.
func TestForkArchived_HoldNoticeAndCommentWords(t *testing.T) {
	hold := contributorRepoPushHold{Repo: "myorg/repo", Until: time.Now().Add(6 * time.Hour)}
	notice := contributorForkArchivedHoldNotice(hold)
	for _, want := range []string{"myorg/repo", "archived", "Unarchive this repository", "Tasks from other repositories keep arriving"} {
		if !strings.Contains(notice, want) {
			t.Errorf("the notice must name %q, got %q", want, notice)
		}
	}
	if strings.Contains(notice, "workflow scope") {
		t.Errorf("the notice must not send the contributor repairing a scope their token has, got %q", notice)
	}
	comment := forkArchivedRefusalComment("walled/repo", "myorg/repo")
	for _, want := range []string{forkArchivedRefusalMarker, "walled/repo", "myorg/repo", "archived", "Unarchive this repository", "stays open"} {
		if !strings.Contains(comment, want) {
			t.Errorf("the comment must name %q, got %q", want, comment)
		}
	}
}
