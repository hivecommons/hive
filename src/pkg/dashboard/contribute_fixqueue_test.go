package dashboard

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/agentaudit"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/github/automerge"
)

// Stage-072 contributor nudge → relay fix-pr task (hivecommons/hive#12436).

func fixConn(hub *ContributeWSHub, user string, caps *ContributorCapabilities, pong time.Time) *ContributorConnection {
	c := &ContributorConnection{
		connID:       "conn-" + user + "-" + pong.Format("150405.000"),
		profile:      &ContributorProfile{GitHubUsername: user, TrustTier: "contributor"},
		capabilities: caps,
		lastPong:     pong,
	}
	hub.mu.Lock()
	hub.connections[c.connID] = c
	hub.mu.Unlock()
	return c
}

func fixCaps(tokens ...string) *ContributorCapabilities {
	return &ContributorCapabilities{RelayCapabilities: tokens}
}

func fixNudge(repo string, n int, check string) automerge.ContributorNudge {
	return automerge.ContributorNudge{
		Owner: "org", Repo: repo, Display: "org/" + repo, Number: n, HeadSHA: "abc123",
		Author: "alice", Title: "fix thing", URL: "https://x/" + repo + "/" + repo,
		OpenedAt: time.Now().Add(-time.Duration(n) * time.Hour), Reason: "check-failing:" + check,
		FailingChecks: []string{check},
	}
}

func captureFixDispatch(hub *ContributeWSHub) *[]WSMessage {
	var got []WSMessage
	hub.fixDispatched = func(_ *ContributorConnection, m WSMessage) { got = append(got, m) }
	return &got
}

func TestFixQueueNudgeExternalAuthorIsCommentOnly(t *testing.T) {
	hub, _ := covK2Hub(t)
	out := hub.Nudge(context.Background(), fixNudge("r", 1, "build"))
	if out.Mode != string(fixqueue.ModeComment) || out.Online || out.QueueDepth != 0 {
		t.Fatalf("external author: %+v", out)
	}
	if st := hub.FixQueueStatus("alice"); st.Queued != 0 {
		t.Fatalf("nothing should be queued for an external author: %+v", st)
	}
}

func TestFixQueueNudgeOnlinePreemptAndSpawn(t *testing.T) {
	hub, srv := covK2Hub(t)
	got := captureFixDispatch(hub)

	// Relay understands fix-pr but has no parallel sessions, and is running
	// a primary task → preempt.
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	c.currentTask = &WSTaskAssign{TaskID: "alice-primary", Kind: "issue", Repo: "org/r", Number: 100}
	out := hub.Nudge(context.Background(), fixNudge("r", 1, "build"))
	if !out.Online || out.Mode != string(fixqueue.ModePreempt) {
		t.Fatalf("preempt expected: %+v", out)
	}
	if len(*got) != 1 {
		t.Fatalf("one dispatch expected, got %d", len(*got))
	}
	m := (*got)[0]
	if m.Type != "task_assign" || m.Kind != taskKindFixPR || m.Priority != taskPriorityInterrupt || m.Mode != "preempt" {
		t.Fatalf("task_assign shape: %+v", m)
	}
	if m.Forge != repoScopeDefaultForge || m.Host == "" {
		t.Fatalf("task_assign must carry forge/host: %+v", m)
	}
	if len(m.FixPRs) != 1 || m.FixPRs[0].Number != 1 || m.FixPRs[0].HeadSHA != "abc123" || m.FixPRs[0].FailingChecks[0] != "build" {
		t.Fatalf("payload: %+v", m.FixPRs)
	}
	if !strings.Contains(m.Prompt, "EXISTING PR branch") || !strings.Contains(m.Prompt, "preempts your current work") {
		t.Fatalf("prompt: %q", m.Prompt)
	}
	c.mu.Lock()
	_, tracked := c.fixTasks[m.TaskID]
	c.mu.Unlock()
	if !tracked {
		t.Fatal("fix task should be tracked on the connection")
	}
	if c.currentTask == nil || c.currentTask.TaskID != "alice-primary" {
		t.Fatal("fix task must not replace currentTask")
	}

	// A second red PR while the preemption is in flight → queued, no interrupt.
	out = hub.Nudge(context.Background(), fixNudge("r", 2, "build"))
	if out.Mode != "queued" || out.QueueDepth != 1 || len(*got) != 1 {
		t.Fatalf("second nudge should queue: %+v dispatches=%d", out, len(*got))
	}

	// Spawn mode on a parallel-capable relay for another contributor: the
	// relay advertises 2 fix sub-sessions beside its primary (capacity 3).
	srv.deps.Config.Contribute.MaxParallelFixes = 4
	bob := fixConn(hub, "bob", &ContributorCapabilities{RelayCapabilities: []string{capFixPRInterrupt, capParallelSessions}, MaxParallelFixes: 2}, time.Now())
	bob.currentTask = &WSTaskAssign{TaskID: "bob-primary", Kind: "issue", Repo: "org/r", Number: 101}
	for i := 10; i < 15; i++ {
		n := fixNudge("r", i, "lint")
		n.Author = "bob"
		n.Reason = "check-failing:lint-" + n.HeadSHA + string(rune('a'+i))
		hub.Nudge(context.Background(), n)
	}
	st := hub.FixQueueStatus("bob")
	// Global queue, per-contributor slots (#24841): alice's preempt (#1) does
	// not fill bob's two spawn slots (#10, #11); #2 and #12-14 stay queued.
	if st.InFlight != 3 || st.Queued != 4 || st.Mode != string(fixqueue.ModeSpawn) {
		t.Fatalf("capacity 3 with 5 red PRs for bob: want 2 in flight / 5 queued (global), got %+v", st)
	}
	spawned := 0
	for _, m := range *got {
		if m.Mode == "spawn" {
			spawned++
		}
	}
	// Slots are per contributor: alice's preempt does not use bob's two spawn slots.
	if spawned != 2 {
		t.Fatalf("spawned=%d", spawned)
	}
}

// hivecommons/hive#22732: a fix pushed to a relay that runs nothing (no
// `ready` involved: the nudge path) interrupts nothing. It goes out as a
// boundary dispatch, its prompt says neither "park ... resume" nor
// "parallel fix session", and no preemption is booked, so the next fix is
// not held behind a focus window.
func TestFixQueueNudgeIdleRelayDispatchesAtBoundary(t *testing.T) {
	hub, srv := covK2Hub(t)
	srv.deps.Config.Contribute.MaxParallelFixes = 4
	got := captureFixDispatch(hub)
	alice := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	fixConn(hub, "bob", &ContributorCapabilities{RelayCapabilities: []string{capFixPRInterrupt, capParallelSessions}, MaxParallelFixes: 2}, time.Now())

	var first string
	// Use different PR numbers for each contributor since the queue is global.
	for i, user := range []string{"alice", "bob"} {
		prNum := i + 1 // alice=1, bob=2
		n := fixNudge("r", prNum, "build")
		n.Author = user
		out := hub.Nudge(context.Background(), n)
		if !out.Online || out.Mode != string(fixqueue.ModeBoundary) {
			t.Fatalf("%s: idle relay nudge = %+v, want boundary", user, out)
		}
		m := (*got)[len(*got)-1]
		if user == "alice" {
			first = m.TaskID
		}
		if m.Mode != string(fixqueue.ModeBoundary) || m.Priority != taskPriorityQueued {
			t.Fatalf("%s: task_assign mode=%q priority=%q, want boundary/queued", user, m.Mode, m.Priority)
		}
		for _, banned := range []string{"preempts your current work", "then resume", "parallel fix session"} {
			if strings.Contains(m.Prompt, banned) {
				t.Errorf("%s: idle relay prompt says %q:\n%s", user, banned, m.Prompt)
			}
		}
		inFlight := hub.fixQueue().InFlight("")
		// Each nudge should add one in-flight dispatch.
		if len(inFlight) != i+1 || inFlight[i].Mode != fixqueue.ModeBoundary {
			t.Fatalf("%s: scheduler dispatch = %+v, want %d boundary dispatches", user, inFlight, i+1)
		}
	}

	// alice's fix completes with no primary task running: the next queued
	// fix goes out at once, again at the boundary (no focus window).
	n := fixNudge("r", 2, "lint")
	n.Reason = "check-failing:lint"
	if out := hub.Nudge(context.Background(), n); out.Mode != "queued" {
		t.Fatalf("second nudge while the first fix runs = %+v, want queued", out)
	}
	if !hub.completeFixTask(alice, first, "") {
		t.Fatal("completeFixTask should settle alice's fix")
	}
	if m := (*got)[len(*got)-1]; m.FixPRs[0].Number != 2 || m.Mode != string(fixqueue.ModeBoundary) {
		t.Fatalf("refill = %+v, want #2 as a boundary dispatch", m)
	}
}

func TestFixQueueCompleteRefillsAndResolveRemoves(t *testing.T) {
	hub, _ := covK2Hub(t)
	got := captureFixDispatch(hub)
	c := fixConn(hub, "alice", &ContributorCapabilities{RelayCapabilities: []string{capFixPRInterrupt, capParallelSessions}, MaxParallelFixes: 1}, time.Now())
	for i := 1; i <= 3; i++ {
		n := fixNudge("r", i, "build")
		n.Reason = "cause-" + string(rune('0'+i))
		hub.Nudge(context.Background(), n)
	}
	if st := hub.FixQueueStatus("alice"); st.InFlight != 1 || st.Queued != 2 {
		t.Fatalf("status: %+v", st)
	}
	first := (*got)[0]
	// task_complete for the fix task settles it and refills the slot.
	s := &wsSession{h: hub, contributor: c}
	s.handleTaskComplete(WSMessage{Type: "task_complete", TaskID: first.TaskID})
	if st := hub.FixQueueStatus("alice"); st.InFlight != 1 || st.Queued != 1 {
		t.Fatalf("after complete: %+v", st)
	}
	if len(*got) != 2 {
		t.Fatalf("refill dispatch expected, got %d", len(*got))
	}
	// An unknown task id is not a fix task.
	if hub.completeFixTask(c, "nope", "") {
		t.Fatal("unknown task must not be treated as a fix task")
	}
	// Resolve (PR left 072) removes the queued one without a dispatch.
	queued := hub.FixQueueItems("alice")
	if len(queued) != 1 {
		t.Fatalf("queued: %+v", queued)
	}
	hub.Resolve(context.Background(), "org", "r", queued[0].Number)
	if st := hub.FixQueueStatus("alice"); st.Queued != 0 || st.InFlight != 1 || len(*got) != 2 {
		t.Fatalf("after resolve: %+v dispatches=%d", st, len(*got))
	}
	// task_failed on the in-flight fix also settles it.
	second := (*got)[1]
	s.handleTaskFailed(WSMessage{Type: "task_failed", TaskID: second.TaskID})
	if st := hub.FixQueueStatus("alice"); st.InFlight != 0 {
		t.Fatalf("after failed: %+v", st)
	}
}

// Resolve must clear every fixOwners entry for the PR, not just the global
// queue's "" key: Nudge records ownership under the author, and the stale
// entry kept the PR looking owned after it left stage 072.
func TestFixQueueResolveForgetsEveryOwner(t *testing.T) {
	hub, _ := covK2Hub(t)
	fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	key := fixqueue.Key("org/r", 5)
	hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 5, Title: "red"})
	hub.rememberFixOwner("alice", key)

	hub.Resolve(context.Background(), "org", "r", 5)

	hub.fixQueueMu.Lock()
	for user, owned := range hub.fixOwners {
		if owned[key] {
			t.Errorf("fixOwners[%q] still holds the resolved PR", user)
		}
	}
	hub.fixQueueMu.Unlock()
	if st := hub.FixQueueStatus("alice"); st.Queued != 0 {
		t.Fatalf("status = %+v, want the resolved PR out of the queue", st)
	}
}

func TestFixQueueBoundaryServesFixesBeforeIssues(t *testing.T) {
	hub, _ := covK2Hub(t)
	// Offline relay contributor (profile on disk, no live connection): the
	// nudge queues without interrupting.
	if err := saveContributorProfile(&ContributorProfile{GitHubUsername: "carol", TrustTier: "contributor"}); err != nil {
		t.Fatal(err)
	}
	n := fixNudge("r", 7, "test")
	n.Author = "carol"
	out := hub.Nudge(context.Background(), n)
	if out.Online || out.Mode != "queued" || out.QueueDepth != 1 {
		t.Fatalf("offline relay contributor should queue: %+v", out)
	}
	// Relay comes back and asks for work: the fix is served first.
	c := fixConn(hub, "carol", fixCaps(capFixPRInterrupt), time.Now())
	msg := hub.selectFixTask(c)
	if msg == nil || msg.Kind != taskKindFixPR || msg.Priority != taskPriorityQueued || msg.Mode != "boundary" {
		t.Fatalf("boundary fix expected: %+v", msg)
	}
	// Nothing else queued → the hook yields to issue selection.
	if hub.selectFixTask(c) != nil {
		t.Fatal("in flight only, nothing queued → nil")
	}
	// Another red PR lands while the slot is busy (capacity 1): new work waits.
	n2 := fixNudge("r", 8, "test")
	n2.Author = "carol"
	n2.Reason = "other-cause"
	hub.Nudge(context.Background(), n2)
	msg = hub.selectFixTask(c)
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableFixInFlight {
		t.Fatalf("new work must wait: %+v", msg)
	}
	// Nothing queued for a relay without the capability → nil (issue path).
	d := fixConn(hub, "dave", nil, time.Now())
	if hub.selectFixTask(d) != nil {
		t.Fatal("no fix work → nil")
	}
	// Completing the boundary fix refills the slot with the queued one.
	c.mu.Lock()
	var id string
	for k := range c.fixTasks {
		id = k
	}
	c.mu.Unlock()
	if !hub.completeFixTask(c, id, "") {
		t.Fatal("boundary fix should settle")
	}
	if st := hub.FixQueueStatus("carol"); st.InFlight != 1 || st.Queued != 0 {
		t.Fatalf("refill after boundary completion: %+v", st)
	}
}

func TestFixQueueProfileAPIAndCapacity(t *testing.T) {
	hub, srv := covK2Hub(t)
	srv.contributeHub = hub
	if err := saveContributorProfile(&ContributorProfile{GitHubUsername: "erin", TrustTier: "contributor"}); err != nil {
		t.Fatal(err)
	}
	if fq := srv.contributorFixQueue("erin"); fq != nil {
		t.Fatalf("empty queue should be nil, got %+v", fq)
	}
	n := fixNudge("r", 4, "build")
	n.Author = "erin"
	hub.Nudge(context.Background(), n)
	resp := srv.BuildContributorProfile("erin")
	if resp.FixQueue == nil || resp.FixQueue.Queued != 1 || len(resp.FixQueue.PRs) != 1 || resp.FixQueue.PRs[0].Cause != "build" {
		t.Fatalf("profile fix_queue: %+v", resp.FixQueue)
	}

	// Capacity derivation: unadvertised → 1/preempt; parallel clamps to config.
	if cap := hub.fixCapacity(nil); cap.Max != 1 || cap.Parallel {
		t.Fatalf("nil conn: %+v", cap)
	}
	c := &ContributorConnection{capabilities: &ContributorCapabilities{RelayCapabilities: []string{capParallelSessions}, MaxParallelFixes: 99}}
	if cap := hub.fixCapacity(c); !cap.Parallel || cap.Max != hub.maxParallelFixes()+1 || cap.Slots() != hub.maxParallelFixes() {
		t.Fatalf("clamped: %+v (ceiling %d)", cap, hub.maxParallelFixes())
	}
	c.capabilities.MaxParallelFixes = 0
	if cap := hub.fixCapacity(c); !cap.Parallel || cap.Max != 2 || cap.Slots() != 1 {
		t.Fatalf("parallel w/o count: %+v", cap)
	}
	// Sanitized clamps the self-report and IsZero sees it.
	s := ContributorCapabilities{MaxParallelFixes: 1000}.Sanitized()
	if s.MaxParallelFixes != maxParallelFixesCeiling || s.IsZero() {
		t.Fatalf("sanitized: %+v", s)
	}
	if (ContributorCapabilities{MaxParallelFixes: -1}).Sanitized().MaxParallelFixes != 0 {
		t.Fatal("negative must clamp to 0")
	}
	found := false
	for _, tok := range serverCapabilities() {
		if tok == capFixPRInterrupt {
			found = true
		}
	}
	if !found {
		t.Fatal("hub must advertise fix_pr_interrupt_v1")
	}
}

func TestFixPRInstructionCoalesced(t *testing.T) {
	prs := []WSFixPR{{Repo: "o/r", Number: 1, HeadSHA: "0123456789abcdef"}, {Repo: "o/r", Number: 2, HeadSHA: "x", ReviewAsks: []string{"address review"}}}
	s := fixPRInstruction(prs, fixqueue.ModeSpawn)
	for _, want := range []string{"2 of your PRs", "o/r#1 (head 0123456789ab)", "review ask: address review", "parallel fix session"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in %q", want, s)
		}
	}
}

// hivecommons/hive#14668: a relay that fails the fix-pr task right after
// dispatch must not be reported as reached. The nudge reads "queued" with the
// relay's reason, the PR waits in the queue (no immediate re-interrupt), the
// next task boundary retries it, and after fixTaskMaxAttempts failures it
// leaves the queue for the stage engine's re-nudge / adoption path.
func TestFixQueueInstantRelayFailureIsNotDelivered(t *testing.T) {
	hub, _ := covK2Hub(t)
	hub.fixAckGrace = time.Minute
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	s := &wsSession{h: hub, contributor: c}
	var got []WSMessage
	hub.fixDispatched = func(_ *ContributorConnection, m WSMessage) {
		got = append(got, m)
		if len(got) == 1 {
			go s.handleTaskFailed(WSMessage{Type: "task_failed", TaskID: m.TaskID, Message: "codex: session busy"})
		}
	}

	out := hub.Nudge(context.Background(), fixNudge("r", 1, "build"))
	if !out.Online || out.Mode != "queued" || !out.RelayFailed || out.RelayError != "codex: session busy" || out.QueueDepth != 1 {
		t.Fatalf("instantly failed dispatch reported as %+v, want queued + relay failure", out)
	}
	if len(got) != 1 {
		t.Fatalf("dispatches = %d, want the failed fix not interrupted straight back", len(got))
	}
	if st := hub.FixQueueStatus("alice"); st.Queued != 1 || st.InFlight != 0 {
		t.Fatalf("status after failure = %+v, want requeued", st)
	}
	if q := hub.FixQueueItems("alice"); len(q) != 1 || q[0].Attempts != 1 {
		t.Fatalf("queued = %+v, want one item with 1 failed attempt", q)
	}
	c.mu.Lock()
	tracked := len(c.fixTasks)
	c.mu.Unlock()
	if tracked != 0 {
		t.Fatalf("failed fix task still tracked on the connection (%d)", tracked)
	}

	// The relay's next task boundary retries it; two more failures exhaust it.
	for attempt := 2; attempt <= fixTaskMaxAttempts; attempt++ {
		msg := hub.selectFixTask(c)
		if msg == nil || msg.Kind != taskKindFixPR || msg.Priority != taskPriorityQueued {
			t.Fatalf("attempt %d: boundary should serve the queued fix, got %+v", attempt, msg)
		}
		s.handleTaskFailed(WSMessage{Type: "task_failed", TaskID: msg.TaskID})
	}
	if st := hub.FixQueueStatus("alice"); st.Queued != 0 || st.InFlight != 0 {
		t.Fatalf("status after %d failures = %+v, want the PR out of the queue", fixTaskMaxAttempts, st)
	}
	if msg := hub.selectFixTask(c); msg != nil {
		t.Fatalf("exhausted fix served again: %+v", msg)
	}
	hub.fixQueueMu.Lock()
	owned := len(hub.fixOwners["alice"])
	waiters, failures := hub.fixWaiters, len(hub.fixFailures)
	hub.fixQueueMu.Unlock()
	if owned != 0 || waiters != 0 || failures != 0 {
		t.Fatalf("leftover state: owners=%d waiters=%d failures=%d", owned, waiters, failures)
	}
}

// projectbluefin/utah-packages#972 (2026-11-09 14:45:39Z): a relay polling
// another hive refused the fix-pr with "Hub is not the active polling slot"
// and the hub booked attempts=1 toward fixTaskMaxAttempts. The relay never
// started the fix, so the refusal is requeued without counting: any number
// of such refusals never hands the PR to adoption, and a real failure after
// them still counts from zero.
func TestFixQueuePollingSlotRefusalIsNotAnAttempt(t *testing.T) {
	hub, _ := covK2Hub(t)
	hub.fixAckGrace = time.Millisecond
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	s := &wsSession{h: hub, contributor: c}
	got := captureFixDispatch(hub)
	hub.Nudge(context.Background(), fixNudge("r", 1, "build"))
	if len(*got) != 1 {
		t.Fatalf("dispatches = %d, want the nudge's interrupt", len(*got))
	}

	// The interrupt is refused, then every task-boundary retry is too.
	taskID := (*got)[0].TaskID
	for i := 0; i <= fixTaskMaxAttempts; i++ {
		if i > 0 {
			msg := hub.selectFixTask(c)
			if msg == nil || msg.Kind != taskKindFixPR {
				t.Fatalf("refusal %d: the queued fix must still be served, got %+v", i, msg)
			}
			taskID = msg.TaskID
		}
		s.handleTaskFailed(WSMessage{Type: "task_failed", TaskID: taskID, Reason: "Hub is not the active polling slot"})
		if q := hub.FixQueueItems("alice"); len(q) != 1 || q[0].Attempts != 0 {
			t.Fatalf("after refusal %d: queued = %+v, want the PR back with 0 attempts", i, q)
		}
	}

	msg := hub.selectFixTask(c)
	if msg == nil || msg.Kind != taskKindFixPR {
		t.Fatalf("the fix left the queue after refusals only: %+v", msg)
	}
	s.handleTaskFailed(WSMessage{Type: "task_failed", TaskID: msg.TaskID, Message: "codex: session busy"})
	if q := hub.FixQueueItems("alice"); len(q) != 1 || q[0].Attempts != 1 {
		t.Fatalf("a real failure after refusals: queued = %+v, want 1 attempt", q)
	}
}

// fixGiveUpLevels records the level of every fix-pr give-up log line.
type fixGiveUpLevels struct {
	mu     sync.Mutex
	levels []slog.Level
}

func (r *fixGiveUpLevels) Enabled(context.Context, slog.Level) bool { return true }
func (r *fixGiveUpLevels) WithAttrs([]slog.Attr) slog.Handler       { return r }
func (r *fixGiveUpLevels) WithGroup(string) slog.Handler            { return r }
func (r *fixGiveUpLevels) Handle(_ context.Context, rec slog.Record) error {
	if strings.Contains(rec.Message, "giving up on relay delivery") {
		r.mu.Lock()
		r.levels = append(r.levels, rec.Level)
		r.mu.Unlock()
	}
	return nil
}

// A relay whose agent CLI cannot authenticate fails every fix-pr it is
// handed until its contributor logs in again. The give-up after
// fixTaskMaxAttempts is then the contributor's to fix, so it must stay below
// WARN, where the fleet self-report feed would file it against the hive
// (hivecommons/hive#19816). Any other relay failure still warns.
func TestFixQueueGiveUpLevelFollowsFailureCause(t *testing.T) {
	cases := []struct {
		name string
		fail WSMessage
		want slog.Level
	}{
		{"expired CLI OAuth session", WSMessage{Reason: "headless CLI exited with error: code 1: Failed to authenticate: OAuth session expired and could not be refreshed"}, slog.LevelInfo},
		{"declared environment failure", WSMessage{Reason: "headless CLI exited with error: code 1", FailureKind: TaskFailureKindEnvironment}, slog.LevelInfo},
		{"CLI organization spend limit", WSMessage{Reason: "headless CLI exited with error: code 1: You've hit your org's monthly spend limit · ask your admin to raise it at https://claude.ai/admin-settings/usage · your weekly limit resets Dec 8, 3pm (UTC)"}, slog.LevelInfo},
		{"task mentioning spend limit", WSMessage{Reason: "tests failed: monthly spend limit calculation incorrect"}, slog.LevelWarn},
		{"CLI model unavailable", WSMessage{Reason: "headless CLI exited with error: code 1: agent loop failed: model failed: model `muse-ember` does not exist or you lack access [request_id=9b92dbb3-7cab-48b2-a87a-6f77308971c4]"}, slog.LevelInfo},
		{"task mentioning missing model", WSMessage{Reason: "tests failed: model `x` does not exist or you lack access"}, slog.LevelWarn},
		{"work failure", WSMessage{Reason: "headless CLI exited with error: code 1: tests still failing"}, slog.LevelWarn},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hub, _ := covK2Hub(t)
			rec := &fixGiveUpLevels{}
			hub.logger = slog.New(rec)
			hub.fixAckGrace = time.Millisecond
			c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
			s := &wsSession{h: hub, contributor: c}
			got := captureFixDispatch(hub)
			hub.Nudge(context.Background(), fixNudge("r", 1, "build"))
			if len(*got) != 1 {
				t.Fatalf("dispatches = %d, want 1", len(*got))
			}
			fail := func(taskID string) {
				m := tc.fail
				m.Type, m.TaskID = "task_failed", taskID
				s.handleTaskFailed(m)
			}
			fail((*got)[0].TaskID)
			for attempt := 2; attempt <= fixTaskMaxAttempts; attempt++ {
				msg := hub.selectFixTask(c)
				if msg == nil {
					t.Fatalf("attempt %d: queued fix not served", attempt)
				}
				fail(msg.TaskID)
			}
			rec.mu.Lock()
			levels := append([]slog.Level(nil), rec.levels...)
			rec.mu.Unlock()
			if len(levels) != 1 || levels[0] != tc.want {
				t.Fatalf("give-up log levels = %v, want [%v]", levels, tc.want)
			}
		})
	}
}

// hivecommons/hive#22622: the fix-pr prompt must never invite an empty
// "retrigger CI" commit for a runner shutdown or cancelled run - the hub
// re-runs the failed jobs itself through the Actions API, and a push would
// re-arm review fences, discard the run's cache and start every workflow
// from scratch.
func TestFixPRInstructionForbidsEmptyRetriggerCommits(t *testing.T) {
	s := fixPRInstruction([]WSFixPR{{Repo: "o/r", Number: 1, HeadSHA: "0123456789abcdef", FailingChecks: []string{"ci (cancelled)"}}}, fixqueue.ModeSpawn)
	for _, want := range []string{
		"do NOT push an empty or \"retrigger CI\" commit",
		"the hive re-runs the failed jobs itself",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in %q", want, s)
		}
	}
}

// hivecommons/hive#23086: a fix-pr task_complete freed the fix slot but left
// nothing in the activity feed or the audit log, so finished rework looked
// stuck. A fix pushed proactively and one handed out on `ready` each book
// exactly one fix-attempt row in both, with the task and PR, and never a
// "completed" row, a relay_task_completed or a cleared primary task.
func TestFixTaskCompleteRecordsActivityAndAuditOnce(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ready bool
	}{{"proactive", false}, {"ready", true}} {
		t.Run(tc.name, func(t *testing.T) {
			hub, _ := covK2Hub(t)
			if err := saveContributorProfile(&ContributorProfile{GitHubUsername: "alice", TrustTier: "contributor"}); err != nil {
				t.Fatal(err)
			}
			got := captureFixDispatch(hub)
			fixPRStates(hub, nil)
			var c *ContributorConnection
			var taskID string
			if tc.ready {
				hub.Nudge(context.Background(), bareNudge(20))
				c = fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
				msg := hub.selectFixTask(c)
				if msg == nil || msg.Kind != taskKindFixPR {
					t.Fatalf("selectFixTask = %+v, want a fix-pr task", msg)
				}
				taskID = msg.TaskID
			} else {
				c = fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
				hub.Nudge(context.Background(), bareNudge(20))
				if len(*got) != 1 {
					t.Fatalf("proactive dispatches = %d, want 1", len(*got))
				}
				taskID = (*got)[0].TaskID
			}
			primary := &WSTaskAssign{TaskID: "alice-primary", Kind: "issue", Repo: "hivecommons/hive", Number: 7}
			c.mu.Lock()
			c.cliBackend, c.model = "codex", "gpt-5-codex"
			c.currentTask = primary
			c.mu.Unlock()

			s := &wsSession{h: hub, contributor: c}
			s.handleTaskComplete(WSMessage{Type: "task_complete", TaskID: taskID})
			if hub.completeFixTask(c, taskID, "") {
				t.Fatal("a settled fix task must not settle again")
			}

			if st := hub.FixQueueStatus("alice"); st.InFlight != 0 {
				t.Fatalf("fix slot not released: %+v", st)
			}
			c.mu.Lock()
			_, held := c.fixTasks[taskID]
			cur := c.currentTask
			c.mu.Unlock()
			if held || cur != primary {
				t.Fatalf("held=%v currentTask=%+v, want fix dropped and primary kept", held, cur)
			}

			var rows []ActivityEntry
			hub.activityMu.RLock()
			for _, e := range hub.activity {
				if e.Action == "completed" {
					t.Errorf("fix attempt booked as completed: %+v", e)
				}
				if e.Action == activityFixAttemptFinished {
					rows = append(rows, e)
				}
			}
			hub.activityMu.RUnlock()
			if len(rows) != 1 {
				t.Fatalf("fix-attempt activity rows = %d, want 1", len(rows))
			}
			if e := rows[0]; e.Username != "alice" || !strings.Contains(e.Task, taskID) ||
				!strings.Contains(e.Task, "hivecommons/hive#20") || e.CLI != "codex" || e.Model != "gpt-5-codex" {
				t.Errorf("activity row = %+v", e)
			}

			if n := len(relayAuditEntries(t, hub, agentaudit.AuditRelayTaskCompleted)); n != 0 {
				t.Errorf("relay_task_completed rows = %d, want 0", n)
			}
			audit := relayAuditEntries(t, hub, agentaudit.AuditRelayFixTaskFinished)
			if len(audit) != 1 {
				t.Fatalf("%s rows = %d, want 1", agentaudit.AuditRelayFixTaskFinished, len(audit))
			}
			if a := audit[0]; a.User != "alice" || a.Repo != "hivecommons/hive" || a.Target != 20 {
				t.Errorf("audit row = %+v", a)
			}
			for _, want := range []string{"task=" + taskID, "kind=fix-pr", "prs=hivecommons/hive#20", "backend=codex", "model=gpt-5-codex"} {
				if !strings.Contains(audit[0].Detail, want) {
					t.Errorf("audit detail %q missing %q", audit[0].Detail, want)
				}
			}
		})
	}
}

// Follow-up to hivecommons/hive#23837 discussion r4911100988: a fix handed
// out on an earlier socket (the 1006 flap) is scheduler-only on the new
// connection — not in its fixTasks — yet fixTaskHeldForComplete must peek
// it and completeFixTask must settle it with the PRs (in dispatch order)
// and dispatch time rebuilt from the scheduler entry, exactly once.
func TestFixTaskSchedulerOnlySettlesWithDispatchPRs(t *testing.T) {
	hub, _ := covK2Hub(t)
	if err := saveContributorProfile(&ContributorProfile{GitHubUsername: "alice", TrustTier: "contributor"}); err != nil {
		t.Fatal(err)
	}
	fixPRStates(hub, nil)
	got := captureFixDispatch(hub)
	c1 := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	cause := fixqueue.Cause{Check: "build", Signature: "boom"}
	opened := time.Now().Add(-time.Hour)
	hub.fixQueue().Enqueue("alice", fixqueue.Item{Repo: "org/r", Number: 20, OpenedAt: opened, Cause: cause})
	hub.fixQueue().Enqueue("alice", fixqueue.Item{Repo: "org/r", Number: 21, OpenedAt: opened, Cause: cause})
	hub.dispatchFixes([]*ContributorConnection{c1}, false)
	if len(*got) != 1 {
		t.Fatalf("dispatches = %d, want one coalesced fix", len(*got))
	}
	taskID := (*got)[0].TaskID
	if len((*got)[0].FixPRs) != 2 || (*got)[0].FixPRs[0].Number != 20 || (*got)[0].FixPRs[1].Number != 21 {
		t.Fatalf("dispatch FixPRs = %+v, want org/r#20 then org/r#21", (*got)[0].FixPRs)
	}

	// The relay reconnects on a new socket that never saw the assignment.
	hub.mu.Lock()
	delete(hub.connections, c1.connID)
	hub.mu.Unlock()
	c2 := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	if hub.fixTaskOnConnection(c2, taskID) {
		t.Fatal("scheduler-only fix must not read as held on the new connection")
	}
	if !hub.fixTaskHeldForComplete(c2, taskID) {
		t.Fatal("fixTaskHeldForComplete must peek the scheduler-only fix")
	}
	if hub.fixTaskHeldForComplete(c2, "fix-alice-999") {
		t.Fatal("unknown task must not read as held for complete")
	}

	if !hub.completeFixTask(c2, taskID, "") {
		t.Fatal("completeFixTask must settle the scheduler-only fix")
	}
	if hub.completeFixTask(c2, taskID, "") {
		t.Fatal("a settled scheduler-only fix must not settle again")
	}
	if st := hub.FixQueueStatus("alice"); st.InFlight != 0 || st.Queued != 0 {
		t.Fatalf("dispatch should be settled: %+v", st)
	}

	var rows []ActivityEntry
	hub.activityMu.RLock()
	for _, e := range hub.activity {
		if e.Action == activityFixAttemptFinished {
			rows = append(rows, e)
		}
	}
	hub.activityMu.RUnlock()
	if len(rows) != 1 {
		t.Fatalf("fix-attempt activity rows = %d, want 1", len(rows))
	}
	if want := "org/r#20, org/r#21"; !strings.Contains(rows[0].Task, want) {
		t.Errorf("activity task %q missing prs in dispatch order %q", rows[0].Task, want)
	}
	audit := relayAuditEntries(t, hub, agentaudit.AuditRelayFixTaskFinished)
	if len(audit) != 1 {
		t.Fatalf("%s rows = %d, want 1", agentaudit.AuditRelayFixTaskFinished, len(audit))
	}
	if a := audit[0]; a.User != "alice" || a.Repo != "org/r" || a.Target != 20 {
		t.Errorf("audit row = %+v, want alice org/r#20 (first dispatch item)", a)
	}
	for _, want := range []string{"task=" + taskID, "kind=fix-pr", "prs=org/r#20 org/r#21"} {
		if !strings.Contains(audit[0].Detail, want) {
			t.Errorf("audit detail %q missing %q", audit[0].Detail, want)
		}
	}
}

// hivecommons/hive#24841: the queue is global but the slots are per relay. A
// fix held by one relay must not fill another single-slot relay's slot.
func TestFixQueueOtherContributorsFixDoesNotFillMySlot(t *testing.T) {
	hub, _ := covK2Hub(t)
	now := time.Now()
	a := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), now)
	b := fixConn(hub, "bob", fixCaps(capFixPRInterrupt), now)
	hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 1, Title: "one", Cause: fixqueue.Cause{Signature: "check-failing:a"}})
	if msg := hub.selectFixTask(a); msg == nil || msg.Kind != taskKindFixPR {
		t.Fatalf("alice should take the first fix: %+v", msg)
	}

	// Empty queue: bob takes ordinary work, not fix_pr_in_flight.
	if msg := hub.selectFixTask(b); msg != nil {
		t.Fatalf("bob with nothing queued should fall through to issues: %+v", msg)
	}

	hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 2, Title: "two", Cause: fixqueue.Cause{Signature: "check-failing:b"}})
	msg := hub.selectFixTask(b)
	if msg == nil || msg.Kind != taskKindFixPR || msg.Number != 2 {
		t.Fatalf("bob should be assigned the queued fix: %+v", msg)
	}

	// A relay that holds a fix in its only slot still waits (#22181).
	hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 3, Title: "three", Cause: fixqueue.Cause{Signature: "check-failing:c"}})
	if msg := hub.selectFixTask(a); msg == nil || msg.Reason != taskUnavailableFixInFlight {
		t.Fatalf("alice holds her slot, new work must wait: %+v", msg)
	}
}
