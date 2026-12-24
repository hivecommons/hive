package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/pkg/agentaudit"
	"github.com/hivecommons/hive/pkg/celtrigger"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/hooks"
	"github.com/hivecommons/hive/pkg/timeline"
)

// contribute_lease_test.go covers the kubestellar/hive#2568 completion: the hub-owned
// task LEASE (auto-expiry backstop), the operator revoke/requeue REASON plumbing, and
// the assignment-GENERATION guard (the Gate — a stale worker whose task was reassigned
// must not overwrite the new owner's state). These build on the #2492/#2557 cooldown
// path and the manual-requeue slice already covered by contribute_requeue_test.go.

// --- generationAccepted (the Gate primitive) ---------------------------------

func TestGenerationAccepted_FencesStaleWorker(t *testing.T) {
	// Current owner's generation is 5.
	if !generationAccepted(5, 5, true) {
		t.Fatalf("the current generation must be accepted")
	}
	// A stale worker still echoing 3 (its task was revoked and reassigned, bumping
	// the connection past it) must be rejected — this is the fence.
	if generationAccepted(3, 5, true) {
		t.Fatalf("a stale generation must be rejected (the Gate)")
	}
	// An unversioned relay that never learned a generation echoes 0 and is accepted,
	// falling back to the pre-existing TaskID identity match (backward compatibility).
	if !generationAccepted(0, 5, false) {
		t.Fatalf("an unversioned relay (gen 0) must be accepted for backward compatibility")
	}
}

// --- lease TTL backstop: reclaimExpiredLeases --------------------------------

// TestLeaseExpiry_WedgedTaskAutoReleasedAndCooledDown proves the backstop: a task
// whose lease has not been renewed within wsTaskTimeout is auto-released through the
// SAME short cooldown the disconnect/requeue paths book, its currentTask is cleared,
// and its generation is bumped (fencing the wedged worker).
func TestLeaseExpiry_WedgedTaskAutoReleasedAndCooledDown(t *testing.T) {
	hub, _ := covK2Hub(t)

	now := time.Now()
	wedged := &ContributorConnection{
		profile:        &ContributorProfile{GitHubUsername: "wedged", ContributorID: "c-wedged", TrustTier: "contributor"},
		currentTask:    &WSTaskAssign{TaskID: "t-wedged", Repo: "myorg/repo1", Number: 42},
		currentTaskGen: 7,
		// Lease last renewed well past the TTL → wedged, connected but not progressing.
		lastLeaseRenew: now.Add(-(wsTaskTimeout + time.Minute)),
		lastPong:       now, // heartbeat still ALIVE — the connection is not stale.
	}
	hub.mu.Lock()
	hub.connections["conn-wedged"] = wedged
	hub.mu.Unlock()

	if hub.isTaskInFailureCooldown("myorg/repo1", 42) {
		t.Fatalf("issue unexpectedly in cooldown before lease expiry")
	}

	released := hub.reclaimExpiredLeases(now)
	if released != 1 {
		t.Fatalf("expected 1 expired lease reclaimed, got %d", released)
	}

	wedged.mu.Lock()
	still := wedged.currentTask
	gen := wedged.currentTaskGen
	wedged.mu.Unlock()
	if still != nil {
		t.Fatalf("currentTask not cleared on lease expiry: %+v", still)
	}
	if gen == 7 {
		t.Fatalf("generation not bumped on lease expiry — a wedged worker would not be fenced")
	}
	if !hub.isTaskInFailureCooldown("myorg/repo1", 42) {
		t.Fatalf("lease expiry did not book the short failure cooldown via the existing path")
	}
}

// TestLeaseExpiry_ClearsPendingCredential proves that lease expiry clears the
// pendingToken and credentialDelivered state, matching the cleanup in
// RequeueContributorTask. Without this, a stale credential could leak to a
// now-idle connection. (kubestellar/hive#2675)
func TestLeaseExpiry_ClearsPendingCredential(t *testing.T) {
	hub, _ := covK2Hub(t)

	now := time.Now()
	wedged := &ContributorConnection{
		profile:             &ContributorProfile{GitHubUsername: "cred-leak", ContributorID: "c-cred", TrustTier: "contributor"},
		currentTask:         &WSTaskAssign{TaskID: "t-cred", Repo: "myorg/repo1", Number: 55},
		currentTaskGen:      9,
		lastLeaseRenew:      now.Add(-(wsTaskTimeout + time.Minute)),
		lastPong:            now,
		pendingToken:        "ghp_LEAKED_TOKEN_12345",
		credentialDelivered: false,
	}
	hub.mu.Lock()
	hub.connections["conn-cred"] = wedged
	hub.mu.Unlock()

	released := hub.reclaimExpiredLeases(now)
	if released != 1 {
		t.Fatalf("expected 1 expired lease reclaimed, got %d", released)
	}

	wedged.mu.Lock()
	tok := wedged.pendingToken
	delivered := wedged.credentialDelivered
	wedged.mu.Unlock()

	if tok != "" {
		t.Fatalf("pendingToken not cleared on lease expiry: %q (credential leak)", tok)
	}
	if delivered {
		t.Fatalf("credentialDelivered not cleared on lease expiry")
	}
}

// TestLeaseExpiry_ClearsDeliveredCredentialFlag ensures credentialDelivered=true is
// also reset on expiry, so a subsequent task assignment starts clean.
func TestLeaseExpiry_ClearsDeliveredCredentialFlag(t *testing.T) {
	hub, _ := covK2Hub(t)

	now := time.Now()
	wedged := &ContributorConnection{
		profile:             &ContributorProfile{GitHubUsername: "delivered", ContributorID: "c-del", TrustTier: "contributor"},
		currentTask:         &WSTaskAssign{TaskID: "t-del", Repo: "myorg/repo1", Number: 56},
		currentTaskGen:      4,
		lastLeaseRenew:      now.Add(-(wsTaskTimeout + 2*time.Minute)),
		lastPong:            now,
		pendingToken:        "",
		credentialDelivered: true,
	}
	hub.mu.Lock()
	hub.connections["conn-del"] = wedged
	hub.mu.Unlock()

	hub.reclaimExpiredLeases(now)

	wedged.mu.Lock()
	delivered := wedged.credentialDelivered
	wedged.mu.Unlock()
	if delivered {
		t.Fatalf("credentialDelivered not cleared — next task would skip credential delivery")
	}
}

// TestLeaseExpiry_ProgressingTaskNotReclaimed is the NO-FALSE-RECLAIM guarantee: a
// task that is "working slowly" but still renewing its lease (recent lastLeaseRenew)
// is NEVER auto-released. This is what keeps the conservative backstop from stealing a
// legitimately long-running task.
func TestLeaseExpiry_ProgressingTaskNotReclaimed(t *testing.T) {
	hub, _ := covK2Hub(t)

	now := time.Now()
	working := &ContributorConnection{
		profile:        &ContributorProfile{GitHubUsername: "slow", ContributorID: "c-slow", TrustTier: "contributor"},
		currentTask:    &WSTaskAssign{TaskID: "t-slow", Repo: "myorg/repo1", Number: 7},
		currentTaskGen: 3,
		// Lease renewed one second ago — the worker is alive and reporting progress.
		lastLeaseRenew: now.Add(-time.Second),
		lastPong:       now,
	}
	hub.mu.Lock()
	hub.connections["conn-slow"] = working
	hub.mu.Unlock()

	if got := hub.reclaimExpiredLeases(now); got != 0 {
		t.Fatalf("a progressing task must NOT be reclaimed, but %d were", got)
	}
	working.mu.Lock()
	still := working.currentTask
	working.mu.Unlock()
	if still == nil {
		t.Fatalf("a progressing task was wrongly released (false reclaim)")
	}
	if hub.isTaskInFailureCooldown("myorg/repo1", 7) {
		t.Fatalf("a progressing task must not be put into cooldown")
	}
}

// TestLeaseExpiry_IdleConnectionIgnored confirms a connection with no active lease
// (zero lastLeaseRenew / no currentTask) is never a reclaim target, so an idle clanker
// is untouched by the backstop.
func TestLeaseExpiry_IdleConnectionIgnored(t *testing.T) {
	hub, _ := covK2Hub(t)
	idle := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "idle", ContributorID: "c-idle", TrustTier: "contributor"},
		lastPong: time.Now(),
	}

	hub.mu.Lock()
	hub.connections["conn-idle"] = idle
	hub.mu.Unlock()
	if got := hub.reclaimExpiredLeases(time.Now()); got != 0 {
		t.Fatalf("an idle connection must not be reclaimed, got %d", got)
	}
}

func TestLeaseStageAdvance_RetryAndOrdering(t *testing.T) {
	hub, _ := covK2Hub(t)
	now := time.Now()
	if err := hub.recordLeaseForKeyStage("c-stage", "task-stage", "myorg/repo1", 8297,
		"myorg/repo1#8297", "contributor", StageSpec, 11, now); err != nil {
		t.Fatalf("record staged lease: %v", err)
	}

	advanced, err := hub.advanceLeaseStage("c-stage", "task-stage", StagePlan, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("advance spec -> plan: %v", err)
	}
	if advanced.stage != StagePlan || advanced.gen != 12 {
		t.Fatalf("advance returned stage/gen = %q/%d, want plan and gen 12", advanced.stage, advanced.gen)
	}
	if stale := hub.lookupLease("c-stage", "task-stage", "myorg/repo1", 8297, 11, now); stale != nil {
		t.Fatalf("old generation still re-adopts after stage advance: %+v", stale)
	}
	if cur := hub.lookupLease("c-stage", "task-stage", "myorg/repo1", 8297, advanced.gen, now); cur == nil || cur.stage != StagePlan {
		t.Fatalf("new generation did not re-adopt staged lease: %+v", cur)
	}
	entries := srvAuditEntries(t, hub)
	if len(entries) == 0 || entries[0].Action != agentaudit.AuditLeaseStageAdvanced ||
		!strings.Contains(entries[0].Detail, "run=myorg/repo1#8297") ||
		!strings.Contains(entries[0].Detail, "lease_key=myorg/repo1#8297") ||
		!strings.Contains(entries[0].Detail, "stage_from=spec") ||
		!strings.Contains(entries[0].Detail, "stage_to=plan") ||
		!strings.Contains(entries[0].Detail, "gen=") {
		t.Fatalf("stage advance audit entry missing or malformed: %+v", entries)
	}

	if _, err := hub.advanceLeaseStage("c-stage", "task-stage", StageSpec, now.Add(2*time.Minute)); err == nil {
		t.Fatal("plan -> spec rollback accepted; only the owner reset path may roll back")
	}
	implemented, err := hub.advanceLeaseStage("c-stage", "task-stage", StageImplement, now.Add(3*time.Minute))
	if err != nil {
		t.Fatalf("plan -> implement should be the next advance: %v", err)
	}
	if implemented.gen != 13 {
		t.Fatalf("plan -> implement gen = %d, want 13", implemented.gen)
	}

	hub2, _ := covK2Hub(t)
	if err := hub2.recordLeaseForKeyStage("c-skip", "task-skip", "myorg/repo1", 8297,
		"myorg/repo1#8297", "contributor", StageSpec, 20, now); err != nil {
		t.Fatalf("record skip lease: %v", err)
	}
	if _, err := hub2.advanceLeaseStage("c-skip", "task-skip", StageImplement, now.Add(time.Minute)); err == nil {
		t.Fatal("spec -> implement skip accepted")
	}

	if _, err := hub.retryLeaseStage("c-stage", "task-stage", implemented.gen-1, now.Add(4*time.Minute)); !errors.Is(err, errLeaseStageInvalid) {
		t.Fatalf("retry of a generation the lease has moved past = %v, want errLeaseStageInvalid", err)
	}
	retry, err := hub.retryLeaseStage("c-stage", "task-stage", implemented.gen, now.Add(4*time.Minute))
	if err != nil {
		t.Fatalf("retry current stage: %v", err)
	}
	if retry.stage != StageImplement {
		t.Fatalf("retry changed stage to %q, want %q", retry.stage, StageImplement)
	}
	if retry.gen != 14 {
		t.Fatalf("retry gen = %d, want 14", retry.gen)
	}
	if _, err := hub.retryLeaseStage("c-stage", "task-stage", implemented.gen, now.Add(5*time.Minute)); !errors.Is(err, errLeaseStageInvalid) {
		t.Fatalf("second retry of the same generation = %v, want errLeaseStageInvalid", err)
	}
}

func TestLeaseStageAdvanceKeepsTaskGenerationCounterAhead(t *testing.T) {
	hub, _ := covK2Hub(t)
	now := time.Now()
	if err := hub.recordLeaseForKeyStage("c-stage", "task-stage", "myorg/repo1", 8297,
		"myorg/repo1#8297", "contributor", StageSpec, 11, now); err != nil {
		t.Fatalf("record staged lease: %v", err)
	}
	advanced, err := hub.advanceLeaseStage("c-stage", "task-stage", StagePlan, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("advance stage: %v", err)
	}
	if advanced.gen != 12 {
		t.Fatalf("stage gen = %d, want 12", advanced.gen)
	}
	if next := hub.nextTaskGen(); next <= advanced.gen {
		t.Fatalf("next task gen = %d, want greater than stage gen %d", next, advanced.gen)
	}
}

func TestLeaseStageAuditUsesCanonicalRunKeyForRunStageLease(t *testing.T) {
	hub, _ := covK2Hub(t)
	now := time.Now()
	const leaseKey = "repo1!repo1#8539:spec"
	if err := hub.recordLeaseForKeyStage("hive-triage", "task-8539", "repo1", 8539,
		leaseKey, "triage", StageSpec, 1, now); err != nil {
		t.Fatalf("record staged lease: %v", err)
	}

	if _, err := hub.advanceLeaseStage("hive-triage", "task-8539", StagePlan, now.Add(time.Minute)); err != nil {
		t.Fatalf("advance spec -> plan: %v", err)
	}

	entries := srvAuditEntries(t, hub)
	if len(entries) == 0 || entries[0].Action != agentaudit.AuditLeaseStageAdvanced ||
		!strings.Contains(entries[0].Detail, "run=myorg/repo1#8539") ||
		!strings.Contains(entries[0].Detail, "lease_key="+leaseKey) {
		t.Fatalf("stage advance audit entry missing canonical run key: %+v", entries)
	}
}

func TestLeaseStageAdvanceEmitsHookCELAndTimeline(t *testing.T) {
	hub, srv := covK2Hub(t)
	now := time.Now()
	capture := &hookCapture{}
	var celEvents []celtrigger.NormalizedEvent
	var celReasons []string
	srv.deps.HookFire = capture.fire
	srv.deps.CELTrigger = func(_ context.Context, ev celtrigger.NormalizedEvent, reason string) {
		celEvents = append(celEvents, ev)
		celReasons = append(celReasons, reason)
	}
	if err := hub.recordLeaseForKeyStage("c-stage", "task-stage", "myorg/repo1", 8298,
		"myorg/repo1#8298", "contributor", StageSpec, 11, now); err != nil {
		t.Fatalf("record staged lease: %v", err)
	}
	advanced, err := hub.advanceLeaseStage("c-stage", "task-stage", StagePlan, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("advance spec -> plan: %v", err)
	}
	payloads := capture.all()
	if len(payloads) != 1 {
		t.Fatalf("hook payloads = %d, want 1", len(payloads))
	}
	p := payloads[0]
	if p.Transition != hooks.TransitionStageCompleted || p.Run != "task-stage" ||
		p.StageFrom != StageSpec || p.StageTo != StagePlan || p.Gen != advanced.gen || p.Repo != "myorg/repo1" {
		t.Fatalf("unexpected hook payload: %+v", p)
	}
	if len(celEvents) != 1 || len(celReasons) != 1 {
		t.Fatalf("cel events/reasons = %d/%d, want 1/1", len(celEvents), len(celReasons))
	}
	if celEvents[0].Kind != celtrigger.KindStageCompleted || celEvents[0].StageTo != StagePlan ||
		celEvents[0].Run != "task-stage" || celEvents[0].Gen != int64(advanced.gen) {
		t.Fatalf("unexpected CEL event: %+v", celEvents[0])
	}
	j, ok := srv.LifecycleTimeline().Journey("myorg/repo1#8298")
	if !ok {
		t.Fatal("stage transition not recorded on lifecycle timeline")
	}
	stage := j.Stages[timeline.KindStageCompleted]
	if stage == nil || stage.Attrs["stage_from"] != StageSpec || stage.Attrs["stage_to"] != StagePlan {
		t.Fatalf("timeline stage missing attrs: %+v", stage)
	}
}

func srvAuditEntries(t *testing.T, hub *ContributeWSHub) []AuditEntry {
	t.Helper()
	if hub.server == nil || hub.server.audit == nil {
		t.Fatal("test hub has no audit log")
	}
	return hub.server.audit.Recent(0)
}

// --- operator requeue: reason + generation bump ------------------------------

// TestRequeue_RecordsReasonAndBumpsGeneration proves the operator requeue records the
// supplied reason in the activity log (auditable, visible to operators) and bumps the
// held connection's generation (fencing the revoked worker).
func TestRequeue_RecordsReasonAndBumpsGeneration(t *testing.T) {
	hub, _ := covK2Hub(t)

	held := &ContributorConnection{
		profile:        &ContributorProfile{GitHubUsername: "wedged", ContributorID: "c-w", TrustTier: "contributor"},
		currentTask:    &WSTaskAssign{TaskID: "t-1", Repo: "myorg/repo1", Number: 5},
		currentTaskGen: 11,
		lastLeaseRenew: time.Now(),
		lastPong:       time.Now(),
	}
	hub.mu.Lock()
	hub.connections["conn-w"] = held
	hub.mu.Unlock()

	if released, _ := hub.RequeueContributorTask("c-w", "wedged: no progress for an hour"); released != 1 {
		t.Fatalf("expected 1 released")
	}

	held.mu.Lock()
	gen := held.currentTaskGen
	held.mu.Unlock()
	if gen == 11 {
		t.Fatalf("generation not bumped on requeue — revoked worker would not be fenced")
	}

	// The reason is recorded in the activity log (auditable).
	hub.activityMu.RLock()
	found := false
	for _, e := range hub.activity {
		if strings.Contains(e.Action, "wedged: no progress for an hour") {
			found = true
			break
		}
	}
	hub.activityMu.RUnlock()
	if !found {
		t.Fatalf("operator reason not recorded in the activity log")
	}
}

// TestRequeue_BlankReasonFallsBack confirms an empty reason falls back to the default
// recovery label rather than recording an empty string, so the release stays auditable.
func TestRequeue_BlankReasonFallsBack(t *testing.T) {
	hub, _ := covK2Hub(t)
	held := &ContributorConnection{
		profile:        &ContributorProfile{GitHubUsername: "w2", ContributorID: "c-w2", TrustTier: "contributor"},
		currentTask:    &WSTaskAssign{TaskID: "t-2", Repo: "myorg/repo1", Number: 9},
		lastLeaseRenew: time.Now(),
		lastPong:       time.Now(),
	}
	hub.mu.Lock()
	hub.connections["conn-w2"] = held
	hub.mu.Unlock()

	hub.RequeueContributorTask("c-w2", "   ")
	hub.activityMu.RLock()
	found := false
	for _, e := range hub.activity {
		// The yank release records "yanked by operator: <defaultYankReason>" when the
		// operator passes a blank reason, so the release stays auditable.
		if strings.Contains(e.Action, defaultYankReason) {
			found = true
			break
		}
	}
	hub.activityMu.RUnlock()
	if !found {
		t.Fatalf("blank reason did not fall back to the default recovery label")
	}
}

// --- endpoint: reason plumbing + auth ----------------------------------------

// TestRequeueEndpoint_ReasonAndAuth exercises the HTTP endpoint: an owner may pass a
// reason in the JSON body (200 + released), and a read viewer is forbidden (403 — the
// #2562 owner/read-write boundary, so this is not an unauthenticated control like the
// class of bug #2610 fixed).
func TestRequeueEndpoint_ReasonAndAuth(t *testing.T) {
	setupContributeEnv(t)
	if err := saveContributorProfile(&ContributorProfile{
		GitHubUsername: "dave", ContributorID: "c-dave", TrustTier: "contributor",
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	s := NewServer(0, slog.Default())
	s.registerContributeRoutes()

	inject := func() {
		held := &ContributorConnection{
			profile:        &ContributorProfile{GitHubUsername: "dave", ContributorID: "c-dave", TrustTier: "contributor"},
			currentTask:    &WSTaskAssign{TaskID: "t-d", Repo: "myorg/repo1", Number: 5},
			lastLeaseRenew: time.Now(),
			lastPong:       time.Now(),
		}
		s.contributeHub.mu.Lock()
		s.contributeHub.connections["conn-dave"] = held
		s.contributeHub.mu.Unlock()
	}

	// A read viewer is forbidden — the control requires owner/read-write.
	inject()
	reqRV := httptest.NewRequest(http.MethodPost, "/api/contributors/dave/requeue",
		strings.NewReader(`{"reason":"nope"}`))
	reqRV.Header.Set("X-Hive-Role", "read")
	wRV := httptest.NewRecorder()
	s.mux.ServeHTTP(wRV, reqRV)
	if wRV.Code != http.StatusForbidden {
		t.Fatalf("read viewer requeue got %d, want 403 (unauthed control would be the #2610 bug)", wRV.Code)
	}

	// An owner with a reason body releases the task (200, released == 1).
	req := httptest.NewRequest(http.MethodPost, "/api/contributors/dave/requeue",
		strings.NewReader(`{"reason":"wedged: connected but idle"}`))
	req.Header.Set("X-Hive-Role", "owner")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("owner requeue with reason got %d, want 200 (body: %s)", w.Code, w.Body.String())
	}
	var resp struct {
		OK       bool `json:"ok"`
		Released int  `json:"released"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if !resp.OK || resp.Released != 1 {
		t.Fatalf("unexpected requeue response: %+v", resp)
	}
}

// --- THE GATE: stale-generation guard end to end -----------------------------

// TestStaleGeneration_RevokedWorkerCannotOverwriteNewOwner is the most important test
// (the Gate). It drives the real WebSocket handlers:
//
//  1. A worker is assigned a task and learns its generation (task_gen) from task_assign.
//  2. The operator revokes that task (RequeueContributorTask bumps the connection's
//     generation and books the cooldown).
//  3. The SAME worker, now stale, sends task_complete carrying the OLD task_gen.
//  4. The guard REJECTS it: the completion is not recorded (TasksCompleted stays 0),
//     so a revoked worker cannot overwrite the reassigned owner's state.
//
// A control leg confirms that a completion carrying the CURRENT generation IS recorded,
// so the guard fences only stale workers.
func TestStaleGeneration_RevokedWorkerCannotOverwriteNewOwner(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()

	// Register + connect a worker.
	body := `{"github_username":"gateuser"}`
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/register", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	var reg map[string]string
	json.Unmarshal(w.Body.Bytes(), &reg)

	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	readMsg(t, conn) // challenge
	conn.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: reg["registration_token"], CLIBackend: "claude"})
	readMsg(t, conn) // auth_ok

	// Give the worker a task; capture its generation from the assign message.
	setStatusIssues(s, intgIssue(300, "Gate issue", "someone", nil))
	conn.WriteJSON(WSMessage{Type: "ready", Seq: 2})
	assign := readMsg(t, conn)
	if assign.Type != "task_assign" {
		t.Fatalf("expected task_assign, got %+v", assign)
	}
	if assign.TaskGen == 0 {
		t.Fatalf("task_assign did not carry a generation token (the Gate needs it)")
	}
	staleGen := assign.TaskGen
	staleTaskID := assign.TaskID

	// Operator revokes the task: this bumps the connection's generation past staleGen.
	if released, _ := s.contributeHub.RequeueContributorTask(reg["contributor_id"], "wedged: no progress"); released != 1 {
		t.Fatalf("expected the operator revoke to release the held task")
	}
	// The relay would receive a task_revoke here; drain it so it doesn't confuse reads.
	_ = readMsg(t, conn) // task_revoke

	// The now-STALE worker wakes and reports completion with the OLD generation.
	conn.WriteJSON(WSMessage{
		Type:    "task_complete",
		TaskID:  staleTaskID,
		TaskGen: staleGen,
		Result:  "pr_created",
		PRURL:   "https://github.com/myorg/repo1/pull/999",
	})
	time.Sleep(60 * time.Millisecond)

	p := findContributor(reg["contributor_id"])
	if p == nil {
		t.Fatalf("contributor vanished")
	}
	if p.TasksCompleted != 0 {
		t.Fatalf("THE GATE FAILED: a stale-generation task_complete was recorded (TasksCompleted=%d) — a revoked worker overwrote state", p.TasksCompleted)
	}

	// Control: a fresh assignment + a completion carrying the CURRENT generation IS
	// recorded, proving the guard fences only stale workers, not all completions.
	setStatusIssues(s, intgIssue(301, "Gate control issue", "someone", nil))
	conn.WriteJSON(WSMessage{Type: "ready", Seq: 3})
	assign2 := readMsg(t, conn)
	if assign2.Type != "task_assign" {
		t.Fatalf("expected a fresh task_assign for the control leg, got %+v", assign2)
	}
	if assign2.TaskGen == staleGen {
		t.Fatalf("the reassignment reused the stale generation — generations must be monotonic")
	}
	conn.WriteJSON(WSMessage{
		Type:    "task_complete",
		TaskID:  assign2.TaskID,
		TaskGen: assign2.TaskGen,
		Result:  "no_pr",
		PRURL:   "",
	})
	// The completion is booked by the hub's read loop, which can still be
	// finishing the ready handler that delivered assign2 — the task_assign
	// frame is on the wire before that handler's post-send tail (audit,
	// activity, the "task assigned" log) — so a fixed sleep races the handler
	// under -race load on a busy runner and once cost CI a false "the guard is
	// over-fencing". Poll the profile the handler persists instead of guessing
	// when the write landed.
	waitForContributorTasksCompleted(t, reg["contributor_id"], 1)
}

// TestAtMostOneAuthoritativeLease is the concurrency half of the Gate: after a task is
// assigned to one connection, the in-flight guard (activeIssueKeys) excludes that issue
// so a second connection asking for work cannot be handed the SAME issue — at most one
// authoritative lease exists at a time.
func TestAtMostOneAuthoritativeLease(t *testing.T) {
	hub, s := covK2Hub(t)
	setStatusIssues(s, intgIssue(400, "Only issue", "someone", nil))

	first := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "first", ContributorID: "c-first", TrustTier: "contributor"},
		lastPong: time.Now(),
	}
	hub.mu.Lock()
	hub.connections["conn-first"] = first
	hub.mu.Unlock()

	assign := hub.selectTask(first)
	if assign == nil || assign.Type != "task_assign" {
		t.Fatalf("first connection should get the only issue, got %+v", assign)
	}
	// First now holds an authoritative lease (currentTask + generation set by selectTask).
	first.mu.Lock()
	gen := first.currentTaskGen
	first.mu.Unlock()
	if gen == 0 {
		t.Fatalf("selectTask did not stamp an assignment generation")
	}

	// A second connection asks for work: the only issue is in-flight, so it must NOT
	// be handed out again — no second authoritative lease on the same issue.
	second := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "second", ContributorID: "c-second", TrustTier: "contributor"},
		lastPong: time.Now(),
	}
	msg := hub.selectTask(second)
	if msg != nil && msg.Type == "task_assign" {
		t.Fatalf("two authoritative leases on the same issue: %s#%d handed out twice", msg.Repo, msg.Number)
	}
}

// --- #8287: revocation is never blocked by disk state ------------------------

// TestLeaseRevoke_SucceedsWhenRegistryUnwritable pins the asymmetry #8287
// draws: a GRANT that cannot be persisted is refused, but a REVOKE that cannot
// be persisted still stands, because leaving a stale grant live is the worse
// outcome. With the lease directory read-only, revokeLease removes the
// in-memory lease and the lease-TTL backstop still releases a wedged task —
// the in-memory delete is what fences the released task right now, and the
// next successful save carries it to disk.
func TestLeaseRevoke_SucceedsWhenRegistryUnwritable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory modes do not stop root; cannot inject a write failure")
	}
	hub, _ := covK2Hub(t)
	dir := filepath.Join(t.TempDir(), "ws-state")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("building leases directory: %v", err)
	}
	hub.persistTaskLedgers = true
	hub.taskLeasesFile = filepath.Join(dir, "task-leases.json")

	now := time.Now()
	if err := hub.recordLease("c-direct", "t-direct", "myorg/repo1", 41, "contributor", 6, now); err != nil {
		t.Fatalf("recording lease on a writable registry: %v", err)
	}
	if err := hub.recordLease("c-wedged", "t-wedged", "myorg/repo1", 42, "contributor", 7, now); err != nil {
		t.Fatalf("recording lease on a writable registry: %v", err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("making leases directory read-only: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	// Direct revoke: the lease is gone in memory even though the save failed.
	hub.revokeLease("c-direct", "t-direct")
	if hub.lookupLease("c-direct", "t-direct", "myorg/repo1", 41, 6, now) != nil {
		t.Fatal("#8287: revokeLease left the lease live because the registry could not be written")
	}

	// Lease-TTL backstop: the wedged task is still auto-released and its lease
	// revoked; the unwritable registry blocks neither.
	wedged := &ContributorConnection{
		profile:        &ContributorProfile{GitHubUsername: "wedged", ContributorID: "c-wedged", TrustTier: "contributor"},
		currentTask:    &WSTaskAssign{TaskID: "t-wedged", Repo: "myorg/repo1", Number: 42},
		currentTaskGen: 7,
		lastLeaseRenew: now.Add(-(wsTaskTimeout + time.Minute)),
		lastPong:       now,
	}
	hub.mu.Lock()
	hub.connections["conn-wedged"] = wedged
	hub.mu.Unlock()

	if released := hub.reclaimExpiredLeases(now); released != 1 {
		t.Fatalf("#8287: expected the wedged task to be reclaimed despite the unwritable registry, got %d", released)
	}
	wedged.mu.Lock()
	still := wedged.currentTask
	wedged.mu.Unlock()
	if still != nil {
		t.Fatalf("#8287: currentTask not cleared on lease expiry: %+v", still)
	}
	if hub.lookupLease("c-wedged", "t-wedged", "myorg/repo1", 42, 7, now) != nil {
		t.Fatal("#8287: the reclaimed task's lease is still re-adoptable")
	}
}

// --- owner reset (#8350) ------------------------------------------------------

// resetTestStartGen is the generation the reset tests record their lease under;
// every successful reset must mint something strictly greater.
const resetTestStartGen = uint64(11)

// TestLeaseStageReset_Direction proves resetLeaseStage is the one backwards
// move: any earlier stage is accepted and fences the old generation, while the
// same stage (that is a retry), a later stage (that is an advance), and an
// unknown stage are refused with errLeaseStageInvalid and leave the lease as
// it was.
func TestLeaseStageReset_Direction(t *testing.T) {
	tests := []struct {
		name    string
		from    string
		to      string
		wantErr bool
	}{
		{"implement back to plan", StageImplement, StagePlan, false},
		{"implement back to spec", StageImplement, StageSpec, false},
		{"plan back to spec", StagePlan, StageSpec, false},
		{"same stage refused", StagePlan, StagePlan, true},
		{"forward plan to implement refused", StagePlan, StageImplement, true},
		{"forward spec to plan refused", StageSpec, StagePlan, true},
		{"unknown stage refused", StageImplement, "deploy", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hub, _ := covK2Hub(t)
			now := time.Now()
			if err := hub.recordLeaseForKeyStage("c-reset", "task-reset", "myorg/repo1", 8350,
				"myorg/repo1#8350", "contributor", tc.from, resetTestStartGen, now); err != nil {
				t.Fatalf("record staged lease: %v", err)
			}

			got, err := hub.resetLeaseStage("c-reset", "task-reset", tc.to, "plan rejected", now.Add(time.Minute))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("reset %s -> %s accepted, want refusal", tc.from, tc.to)
				}
				if !errors.Is(err, errLeaseStageInvalid) {
					t.Fatalf("reset %s -> %s error = %v, want errLeaseStageInvalid", tc.from, tc.to, err)
				}
				cur := hub.lookupLease("c-reset", "task-reset", "myorg/repo1", 8350, resetTestStartGen, now)
				if cur == nil || cur.stage != tc.from {
					t.Fatalf("refused reset changed the lease: %+v", cur)
				}
				if entries := srvAuditEntries(t, hub); len(entries) != 0 {
					t.Fatalf("refused reset wrote audit entries: %+v", entries)
				}
				return
			}
			if err != nil {
				t.Fatalf("reset %s -> %s: %v", tc.from, tc.to, err)
			}
			if got.stage != tc.to || got.gen <= resetTestStartGen {
				t.Fatalf("reset returned stage/gen = %q/%d, want %q and > %d", got.stage, got.gen, tc.to, resetTestStartGen)
			}
			if stale := hub.lookupLease("c-reset", "task-reset", "myorg/repo1", 8350, resetTestStartGen, now); stale != nil {
				t.Fatalf("old generation still re-adopts after reset: %+v", stale)
			}
			cur := hub.lookupLease("c-reset", "task-reset", "myorg/repo1", 8350, got.gen, now)
			if cur == nil || cur.stage != tc.to {
				t.Fatalf("new generation did not re-adopt the reset lease: %+v", cur)
			}
			entries := srvAuditEntries(t, hub)
			if len(entries) == 0 || entries[0].Action != agentaudit.AuditLeaseStageReset ||
				!strings.Contains(entries[0].Detail, "stage_from="+tc.from) ||
				!strings.Contains(entries[0].Detail, "stage_to="+tc.to) ||
				!strings.Contains(entries[0].Detail, "reason=plan rejected") ||
				!strings.Contains(entries[0].Detail, "gen=") {
				t.Fatalf("stage reset audit entry missing or malformed: %+v", entries)
			}
		})
	}
}

// TestLeaseStageReset_RequiresReasonAndLiveLease covers the refusals that are
// not about direction: a blank reason, a lease that does not exist, and a lease
// whose window has already lapsed.
func TestLeaseStageReset_RequiresReasonAndLiveLease(t *testing.T) {
	hub, _ := covK2Hub(t)
	now := time.Now()
	if err := hub.recordLeaseForKeyStage("c-reset", "task-reset", "myorg/repo1", 8350,
		"myorg/repo1#8350", "contributor", StageImplement, resetTestStartGen, now); err != nil {
		t.Fatalf("record staged lease: %v", err)
	}

	if _, err := hub.resetLeaseStage("c-reset", "task-reset", StagePlan, "   ", now); !errors.Is(err, errLeaseResetReason) {
		t.Fatalf("blank reason error = %v, want errLeaseResetReason", err)
	}
	if _, err := hub.resetLeaseStage("c-none", "task-none", StagePlan, "plan rejected", now); !errors.Is(err, errLeaseNotFound) {
		t.Fatalf("missing lease error = %v, want errLeaseNotFound", err)
	}
	expiredAt := now.Add(leaseTTL + time.Minute)
	if _, err := hub.resetLeaseStage("c-reset", "task-reset", StagePlan, "plan rejected", expiredAt); !errors.Is(err, errLeaseExpired) {
		t.Fatalf("expired lease error = %v, want errLeaseExpired", err)
	}
	if cur := hub.lookupLease("c-reset", "task-reset", "myorg/repo1", 8350, resetTestStartGen, now); cur == nil || cur.stage != StageImplement {
		t.Fatalf("refused resets changed the lease: %+v", cur)
	}
}

// TestLeaseStageResetEmitsReasonOnHookCELAndTimeline proves a reset rides the
// existing stage_completed transition and carries the owner's reason plus the
// reset marker on the hook payload, the CEL description, and the timeline
// event the runs API reads history from.
func TestLeaseStageResetEmitsReasonOnHookCELAndTimeline(t *testing.T) {
	hub, srv := covK2Hub(t)
	now := time.Now()
	capture := &hookCapture{}
	var celEvents []celtrigger.NormalizedEvent
	var celReasons []string
	srv.deps.HookFire = capture.fire
	srv.deps.CELTrigger = func(_ context.Context, ev celtrigger.NormalizedEvent, reason string) {
		celEvents = append(celEvents, ev)
		celReasons = append(celReasons, reason)
	}
	if err := hub.recordLeaseForKeyStage("c-reset", "task-reset", "myorg/repo1", 8350,
		"myorg/repo1#8350", "contributor", StageImplement, resetTestStartGen, now); err != nil {
		t.Fatalf("record staged lease: %v", err)
	}
	reset, err := hub.resetLeaseStage("c-reset", "task-reset", StagePlan, "plan rejected", now.Add(time.Minute))
	if err != nil {
		t.Fatalf("reset implement -> plan: %v", err)
	}
	payloads := capture.all()
	if len(payloads) != 1 {
		t.Fatalf("hook payloads = %d, want 1", len(payloads))
	}
	p := payloads[0]
	if p.Transition != hooks.TransitionStageCompleted || p.Run != "task-reset" ||
		p.StageFrom != StageImplement || p.StageTo != StagePlan || p.Gen != reset.gen ||
		p.Repo != "myorg/repo1" || p.Reason != "plan rejected" || p.Attrs["reset"] != "true" {
		t.Fatalf("unexpected hook payload: %+v", p)
	}
	if len(celEvents) != 1 || len(celReasons) != 1 {
		t.Fatalf("cel events/reasons = %d/%d, want 1/1", len(celEvents), len(celReasons))
	}
	if celEvents[0].Kind != celtrigger.KindStageCompleted || celEvents[0].StageFrom != StageImplement ||
		celEvents[0].StageTo != StagePlan || celEvents[0].Gen != int64(reset.gen) {
		t.Fatalf("unexpected CEL event: %+v", celEvents[0])
	}
	if !strings.Contains(celReasons[0], "stage_reset") || !strings.Contains(celReasons[0], "plan rejected") {
		t.Fatalf("CEL description %q does not name the reset and its reason", celReasons[0])
	}
	j, ok := srv.LifecycleTimeline().Journey("myorg/repo1#8350")
	if !ok {
		t.Fatal("stage reset not recorded on lifecycle timeline")
	}
	stage := j.Stages[timeline.KindStageCompleted]
	if stage == nil || stage.Attrs["stage_from"] != StageImplement || stage.Attrs["stage_to"] != StagePlan ||
		stage.Attrs["reason"] != "plan rejected" || stage.Attrs["reset"] != "true" {
		t.Fatalf("timeline stage missing reset attrs: %+v", stage)
	}
}

// TestLeaseStageReset_PersistFailureSurfacesAndRollsBack proves a reset the
// registry could not write is reported as an error and leaves the run exactly
// where it was: the old generation still resumes at the old stage and nothing
// is audited, so memory and disk never disagree about a run's stage.
func TestLeaseStageReset_PersistFailureSurfacesAndRollsBack(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory modes do not stop root; cannot inject a write failure")
	}
	hub, _ := covK2Hub(t)
	dir := filepath.Join(t.TempDir(), "ws-state")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("building leases directory: %v", err)
	}
	hub.persistTaskLedgers = true
	hub.taskLeasesFile = filepath.Join(dir, "task-leases.json")

	now := time.Now()
	if err := hub.recordLeaseForKeyStage("c-reset", "task-reset", "myorg/repo1", 8350,
		"myorg/repo1#8350", "contributor", StageImplement, resetTestStartGen, now); err != nil {
		t.Fatalf("recording lease on a writable registry: %v", err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("making leases directory read-only: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	if _, err := hub.resetLeaseStage("c-reset", "task-reset", StagePlan, "plan rejected", now.Add(time.Minute)); err == nil {
		t.Fatal("reset reported success although the registry could not be written")
	}
	cur := hub.lookupLease("c-reset", "task-reset", "myorg/repo1", 8350, resetTestStartGen, now)
	if cur == nil || cur.stage != StageImplement {
		t.Fatalf("failed reset did not roll the lease back: %+v", cur)
	}
	for _, e := range srvAuditEntries(t, hub) {
		if e.Action == agentaudit.AuditLeaseStageReset {
			t.Fatalf("failed reset was audited as if it happened: %+v", e)
		}
	}
}

// A taker adopting a stage placeholder inherits the budget the stage already
// spent (#9143): claiming an admission lease that was retried once must not
// refund that generation.
func TestRecordLeaseForKeyStage_AdoptingPlaceholderKeepsStageBudget(t *testing.T) {
	hub, _ := covK2Hub(t)
	now := time.Now()
	const key = "myorg/repo1!myorg/repo1#9143:spec"
	if err := hub.recordLeaseForKeyStage(runAdmissionIdentity, "admit", "myorg/repo1", 9143, key, "triage", StageSpec, 1, now); err != nil {
		t.Fatal(err)
	}
	retried, err := hub.retryLeaseStage(runAdmissionIdentity, "admit", 1, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.recordLeaseForKeyStage(config.DefaultSpektacularHubExecutorIdentity, "run-hub-9143", "myorg/repo1", 9143, key, "trusted", StageSpec, retried.gen, now); err != nil {
		t.Fatal(err)
	}
	outcome, _, attempts, err := hub.settleStageGeneration(config.DefaultSpektacularHubExecutorIdentity, "run-hub-9143", retried.gen, config.DefaultMaxStageRetries, now)
	if err != nil || outcome != stageSettleEscalated || attempts != 2 {
		t.Fatalf("settle after adopting a retried placeholder = %v attempts %d err %v, want escalation on attempt 2", outcome, attempts, err)
	}
}

// An escalation settled after a stall long enough to lapse the lease must
// leave the parked run leased: an expired lease is skipped by the keepalive
// and dropped by the prune, taking the run with it.
func TestSettleStageGeneration_EscalationSurvivesStalledLease(t *testing.T) {
	hub, _ := covK2Hub(t)
	start := time.Now()
	if err := hub.recordLeaseForKeyStage(config.DefaultSpektacularHubExecutorIdentity, "run-hub-1", "myorg/repo1", 1, "myorg/repo1!myorg/repo1#1:plan", "trusted", StagePlan, 7, start); err != nil {
		t.Fatal(err)
	}
	stalled := start.Add(leaseTTL + time.Minute)
	if outcome, _, _, err := hub.settleStageGeneration(config.DefaultSpektacularHubExecutorIdentity, "run-hub-1", 7, 1, stalled); err != nil || outcome != stageSettleEscalated {
		t.Fatalf("settle = %v, %v", outcome, err)
	}
	hub.tickLeaseLifecycle(stalled)
	if !hub.stageLeaseEscalated(config.DefaultSpektacularHubExecutorIdentity, "run-hub-1") {
		t.Fatal("escalated lease was pruned by the cleanup tick after a stall")
	}
}

func TestLeaseStageAdvanceClearsStaleResetAttrsOnTimeline(t *testing.T) {
	hub, srv := covK2Hub(t)
	now := time.Now()
	if err := hub.recordLeaseForKeyStage("c-reset", "task-reset", "myorg/repo1", 8350,
		"myorg/repo1#8350", "contributor", StageImplement, resetTestStartGen, now); err != nil {
		t.Fatalf("record staged lease: %v", err)
	}
	reset, err := hub.resetLeaseStage("c-reset", "task-reset", StagePlan, "plan rejected", now.Add(time.Minute))
	if err != nil {
		t.Fatalf("reset implement -> plan: %v", err)
	}
	hub.emitLeaseStageTransitionAt(StagePlan, StageImplement, "", false, reset, now.Add(2*time.Minute))
	j, ok := srv.LifecycleTimeline().Journey("myorg/repo1#8350")
	if !ok {
		t.Fatal("journey not recorded")
	}
	stage := j.Stages[timeline.KindStageCompleted]
	if stage == nil || stage.Attrs["stage_to"] != StageImplement || stage.Attrs["reason"] != "" || stage.Attrs["reset"] != "" {
		t.Fatalf("advance inherited reset attrs: %+v", stage)
	}
}

func TestLeaseStageRetryMarksTimelineEvent(t *testing.T) {
	hub, srv := covK2Hub(t)
	now := time.Now()
	if err := hub.recordLeaseForKeyStage("c-retry", "task-retry", "myorg/repo1", 10106,
		"myorg/repo1#10106", "contributor", StageSpec, resetTestStartGen, now); err != nil {
		t.Fatalf("record staged lease: %v", err)
	}
	l, err := hub.retryLeaseStage("c-retry", "task-retry", resetTestStartGen, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	j, ok := srv.LifecycleTimeline().Journey("myorg/repo1#10106")
	if !ok {
		t.Fatal("journey not recorded")
	}
	if got := j.Stages[timeline.KindStageCompleted].Attrs["retry"]; got != "true" {
		t.Fatalf("retry attr = %q, want true", got)
	}
	hub.emitLeaseStageTransitionAt(StageSpec, StagePlan, "", false, l, now.Add(2*time.Minute))
	j, _ = srv.LifecycleTimeline().Journey("myorg/repo1#10106")
	if got := j.Stages[timeline.KindStageCompleted].Attrs["retry"]; got != "" {
		t.Fatalf("advance inherited retry attr %q", got)
	}
}
