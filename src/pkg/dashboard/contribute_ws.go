package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/pkg/advisory"
	"github.com/hivecommons/hive/pkg/agentaudit"
	"github.com/hivecommons/hive/pkg/classify"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/consolediag"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/forge"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
	standbypkg "github.com/hivecommons/hive/pkg/standby"
	"github.com/hivecommons/hive/pkg/worksource"
)

const (
	wsHeartbeatInterval            = 30 * time.Second
	wsHeartbeatTimeout             = 90 * time.Second
	contributorProfileSaveAttempts = 3
	// wsTaskTimeout is the hub-owned LEASE TTL on task ownership (hivecommons/hive
	// #2568). A task's lease is renewed on assignment and on every task_progress
	// report; if a connection holds a task but the lease has not been renewed within
	// this window the cleanupLoop auto-releases it through the SAME cooldown path the
	// disconnect/ready-abandon/manual-requeue releases use, so a wedged-but-connected
	// worker cannot hold an issue forever. It is deliberately CONSERVATIVE (option 4
	// in the issue: manual operator recovery is the primary path, auto-expiry is only
	// the backstop) so a task that is legitimately "working slowly" — but still
	// reporting progress — is never falsely reclaimed. A relay reports every two
	// minutes, so fifteen minutes of silence means nobody is on the task
	// (hivecommons/hive#26654). The relay mirrors it as HUB_LEASE_TTL_MS.
	wsTaskTimeout = 15 * time.Minute
	// wsTokenTTL is how long a minted scoped GitHub token stays valid. It must
	// match the token_expires_at we advertise to the relay so both sides agree
	// on when the token dies.
	wsTokenTTL = 55 * time.Minute
	// wsTokenRefreshPeriod is how long after minting we proactively re-mint and
	// push a fresh token to an active task, before wsTokenTTL expires. The gap
	// (5 min) absorbs clock skew and in-flight gh commands so a long,
	// human-steered session never silently loses push access. See #2393 item 2.
	wsTokenRefreshPeriod = 50 * time.Minute
	wsAuthTimeout        = 30 * time.Second
	// wsMaxMessageSize is the largest frame the hub will read from a relay,
	// installed with conn.SetReadLimit below. It is a HARD bound: gorilla does
	// not truncate an oversized message, it closes the connection with 1009
	// "message too big" and the frame is lost — which, for a task_complete, is a
	// completed task the hub never hears about and hands out again
	// (hivecommons/hive#7932). Advertised to relays on auth_ok as
	// max_message_bytes so the sending side can trim to it rather than discover
	// it by being disconnected; raise the two together, never one alone.
	wsMaxMessageSize = 64 * 1024
	// repoPermissionTimeout bounds the user-specific permission lookup performed
	// before rendering an assignment prompt. A slow GitHub API must not hold the
	// contributor's ready request indefinitely; lookup failure safely falls back
	// to the fork workflow.
	repoPermissionTimeout = 5 * time.Second
)

var wsUpgrader = websocket.Upgrader{CheckOrigin: wsSameOrigin}

// wsSameOrigin is the shared CheckOrigin policy for every dashboard WebSocket
// upgrader. Browsers attach the session cookie to cross-site WebSocket
// handshakes (SOP/CORS do not apply), so accepting a foreign Origin lets any
// web page hijack a logged-in dashboard session (CSWSH). Non-browser clients
// send no Origin header and remain accepted.
func wsSameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	// Extract host from origin URL (e.g. "https://example.com" → "example.com")
	host := origin
	if idx := strings.Index(host, "://"); idx >= 0 {
		host = host[idx+3:]
	}
	host = strings.TrimRight(host, "/")
	return host == r.Host
}

type ContributorConnection struct {
	ws     *websocket.Conn
	connID string
	// rotationPass is the contributor round-robin's record of the `ready`
	// being answered (contributor_rotation_wire.go); nil between readies.
	// Guarded by mu.
	rotationPass *relayRotationPass
	// consoleBusy is set while one console_diag batch from this connection
	// is being stored (contribute_console_diag.go).
	consoleBusy atomic.Bool
	profile     *ContributorProfile
	// Immutable handshake credential: profile refreshes must not adopt a rotated token.
	registrationTokenHash string
	cliBackend            string
	// session is the OPTIONAL client-declared session label from auth_response
	// (multi-session-per-account). Empty for a single-session contributor, which
	// keeps identityOf() at the bare ContributorID. When set, identityOf()
	// returns ContributorID#session so concurrent relays under one account get
	// independent lease/assignment/failure slots. Sanitized at auth time.
	session         string
	model           string
	reasoningEffort string
	// fusionTier is the Copilot Fusion tier the relay reported (#23915),
	// sanitized at auth and refreshed on task_progress. It signs the
	// attribution trailer; empty when unreported. Display metadata only.
	fusionTier string
	// reasoningEffortSource is the provenance of reasoningEffort (#22390,
	// #22397): explicit_override, observed, inferred_default or unknown,
	// sanitized at auth and refreshed on task_progress so a mid-session
	// change reaches the hub. Display metadata, never routing authority.
	reasoningEffortSource string
	// Model provenance and the upstream evidence for a router alias.
	// Sanitized on auth and refreshed by subsequent model reports.
	// resolvedModelStatus is why the LiteLLM lookup did or did not resolve
	// the alias (hivecommons/hive#25034); display only.
	modelSource         string
	resolvedModel       string
	resolvedModelSource string
	resolvedModelStatus string
	// modelsUsed is the current task's model breakdown (hivecommons/hive
	// #25038), refreshed on every frame that carries it so the run booked at
	// task end — including an abandoned one, which has no terminal frame —
	// reads the last report. Nil until a relay that reports breakdowns has a
	// task in flight. modelsUsedTask is the task that report belongs to; the
	// first frame for a different task drops it.
	modelsUsed     []RunModelUsage
	modelsUsedTask string
	// modelPendingSince is when this relay was admitted without a model under
	// contribute_reject_unknown_models (#24113); zero once it reported an
	// accepted one, or when it was never pending. No work is assigned while
	// it is set (contribute_model_pending.go).
	modelPendingSince time.Time
	// modelHold is set when a relay admitted on an accepted model later names
	// one on a ready or standby_declare that the hive refuses (#24191). Like
	// modelPendingSince it withholds all work; a later report the hive
	// accepts clears it (contribute_model_recheck.go).
	modelHold       *modelHold
	knowledgeLoaded *bool
	knowledgeError  string
	// advisorModel / advisorEffort name the SECOND model that reviewed this
	// contributor's work and the effort it ran at (hivecommons/hive#7760) —
	// omp's --advisor today; any backend that grows a reviewer role can fill
	// them. Advisory display metadata exactly like model/reasoningEffort:
	// shown in fleet, run rows, the activity rail and the PR trailer, never
	// routed or gated on. Empty for every single-model backend.
	advisorModel  string
	advisorEffort string
	// advisorState is the advisor's explicit state (#21934): roleStateEnabled,
	// roleStateDisabled, roleStateUsedEarlier when a relay that reports role
	// states sent a model with no state (#21979), or "" when the relay never said.
	advisorState string
	// reportsRoleStates is set once any frame on this connection carried an
	// explicit prewalk_state or advisor_state (#21934). Only such a relay
	// leaves advisor_state out to mean "used earlier, off now" (#21979); a
	// relay that predates #21934 never sends one, and its stateless advisor
	// model still means enabled.
	reportsRoleStates bool
	standby           map[string]StandbyConnectionState
	// standbyDeclared is set by ANY standby_declare on this connection,
	// accepted or rejected, and cleared when standby_release leaves no lane
	// recorded. A relay in standby mode never asks for ordinary work, even
	// when every lane it declared was rejected (a suspended standby key), so
	// RoleCoverage must not count it as covering its role either way.
	standbyDeclared bool
	// busyElsewhere is the relay's own report (busy_elsewhere, capability
	// busy_elsewhere_v1) that it is working a task from ANOTHER hive it is
	// subscribed to. Such a relay heartbeats and keeps its role here but asks
	// this hub for nothing until that task ends, so RoleCoverage skips it
	// unless this hub has handed it work too. Set and cleared by the relay;
	// also cleared by the relay's next `ready` here (a relay asks only when it
	// holds no task), and it dies with the connection. A relay that never sends
	// busy_elsewhere leaves it false, which is today's reading.
	busyElsewhere bool
	// reviewRound is the relay's own report (review_round, capability
	// review_round_v1) that it is running its PR review round, which this hub
	// never assigned; reviewRoundAt is when the round began. Display only
	// (FleetClanker.ReviewRound). Set and cleared by the relay, cleared by its
	// next `ready` like busyElsewhere, and gone with the connection.
	reviewRound   bool
	reviewRoundAt time.Time
	// quotaHeld is the relay's own report (quota_hold, capability
	// quota_hold_v1) that its contributor quota guard or provider quota hold
	// is withholding `ready`: the socket stays up and heartbeats, but the
	// relay asks for no work. RoleCoverage skips such a connection. A relay
	// that never sends quota_hold leaves it false, which is today's reading.
	quotaHeld bool
	// quotaHeldAt is when quotaHeld last turned true, for the fleet card's
	// "paused by its quota guard since" line (hivecommons/hive#24840).
	quotaHeldAt time.Time
	// loginHeld and loginHeldLogin are the relay's own report (login_hold,
	// capability login_hold_v1, hivecommons/hive#24538) that an expired login
	// ("ai_tool" or "github") is withholding `ready`. Like quotaHeld it only
	// feeds RoleCoverage and dies with the connection; a relay that never
	// sends login_hold leaves it false.
	loginHeld      bool
	loginHeldLogin string
	loginHeldAt    time.Time
	// pausedTaskID and pausedAt are the relay's report (task_paused,
	// capability task_pause_v1, hivecommons/hive#24537) that it has frozen
	// currentTask. They count only while pausedTaskID names currentTask, so
	// every path that clears or replaces the task ends the pause with it.
	// pauseClaimRenewedAt throttles the claim renewal the pause sweep does in
	// place of task_progress.
	pausedTaskID        string
	pausedAt            time.Time
	pauseClaimRenewedAt time.Time
	// parked are the tasks the relay parked (task_park, capability
	// task_park_v1, hivecommons/hive#24846 H14): frozen on the relay and held
	// on the pause clock while currentTask is free for new work.
	parked map[string]*parkedSlot

	prewalk      prewalkInfo // omp prewalk's planner and executor (#21253); display only
	role         string      // empty = task-driven mode, "scanner"/"reviewer"/etc. = role mode
	clientRole   string      // relay-requested HIVE_AGENT_ROLE; owner assignment may override it
	assignedRole string      // owner-selected role; "none" forces general work
	// clankerAgent is true only when THIS connection was admitted through the
	// Clanker-run agent path (roleClaimAllowedForRunner with clankerAgent=true):
	// the role was on hub.clanker_agent_roles and the authenticated profile
	// held an explicit per-identity grant for it. It is the server's record of
	// how the agent runs, never the relay's claim; the status payload's runner
	// field is derived from it, and a relay that did not clear the grant gate
	// never sets it (see ClankerAgentRoles). Since hivecommons/hive#26319 a
	// relay that asks for any role with HIVE_AGENT_ROLE is put on this path by
	// the hub itself, with or without the clanker_agent request field.
	clankerAgent bool
	// selectionCancelled is set when this connection's read loop has exited
	// (ws_inbox.go): a selection that has not committed anything yet gives up
	// instead of scanning for, or assigning to, a socket nobody reads.
	selectionCancelled atomic.Bool
	// clankerAgentAdmitted records the same admission permanently. clankerAgent
	// is cleared by RevalidateClankerAgents when a grant is revoked, so a
	// reader that must re-check the live grant (RoleCoverage) needs a marker
	// that survives the demotion and distinguishes this connection from an
	// ordinary relay, for which the Clanker admission does not apply.
	clankerAgentAdmitted bool
	// clankerAgentByOwner is true when clankerAgent was set because an owner
	// assigned an ownerAssignableClankerRoles role, not because the relay asked.
	// Clearing that assignment clears clankerAgent again.
	clankerAgentByOwner bool
	// roleSince is when this connection took its current role: connectedAt
	// for the role it was admitted with, reset by a live role change. The
	// max_runners cap ranks a login's runners of one role by it, so lowering
	// the cap keeps the longest-serving runners and refuses only the newest.
	roleSince   time.Time
	connectedAt time.Time
	currentTask *WSTaskAssign
	// fixTasks are the fix-pr tasks in flight on this connection, keyed by
	// task id (hivecommons/hive#12436). They never replace currentTask: a
	// spawned fix runs beside the primary task and a preempting one parks it.
	fixTasks map[string]*WSTaskAssign
	// fixTasksAt is when each fixTasks entry was dispatched, for the fleet
	// view's started_at (hivecommons/hive#12502).
	fixTasksAt map[string]time.Time
	// fixTaskGens is the generation each fixTasks entry was dispatched under
	// (hivecommons/hive#22181). A fix the relay runs as its primary task
	// echoes this generation on task_progress, never currentTaskGen, so its
	// progress is checked against its own assignment rather than fenced by a
	// primary issue's generation. Zero for a fix adopted on a new socket.
	fixTaskGens map[string]uint64
	// unseenPrimaryFix is the fix-pr task a slot refill dispatched while this
	// connection held no primary task (hivecommons/hive#22181). The relay runs
	// such a fix as its primary task, but the `ready` it sent after its last
	// task_complete was already in flight and could not know: the next `ready`
	// is answered fix_pr_in_flight instead of handing the busy relay an issue
	// it must refuse. Cleared by that `ready` or once the fix reports.
	unseenPrimaryFix string
	// currentTaskGen is the assignment GENERATION stamped on currentTask (kubestellar/
	// hive#2568, the Gate). It is a monotonically increasing token minted per
	// assignment (task_assign, and the task_progress RESUME path that adopts a task).
	// It is shipped to the relay in task_assign and echoed back on task_progress /
	// task_complete / task_failed. When a task is released (disconnect, ready-abandon,
	// operator requeue, or lease-TTL expiry) this is bumped, so a STALE worker that
	// later wakes and reports completion/progress carrying the OLD generation is
	// FENCED OUT: its message is rejected and cannot overwrite the new owner's state.
	// Zero when no task is active (and a client that never learned a generation — an
	// unversioned relay — reports 0, which is treated as "unstamped" and falls back to
	// the pre-existing TaskID match, preserving backward compatibility).
	currentTaskGen uint64
	// sawTaskGen records that this connection has echoed a NON-ZERO task_gen at
	// least once, i.e. proven it speaks the fenced protocol (kubestellar/hive#6909).
	// Once set, the clientGen==0 legacy escape in generationAccepted is withdrawn
	// for this connection so a fenced client cannot downgrade itself to unstamped
	// mid-session and slip past the #2568 Gate.
	sawTaskGen bool
	// lastLeaseRenew is when currentTask's hub-owned lease was last renewed
	// (kubestellar/hive#2568): set on assignment and refreshed on every task_progress.
	// cleanupLoop auto-releases a task whose lease has not been renewed within
	// wsTaskTimeout. Zero when no task is active.
	lastLeaseRenew time.Time
	// taskAssignedAt is when currentTask was assigned, kept SEPARATE from
	// lastLeaseRenew (which task_progress refreshes) so a terminal report can
	// record the task's real wall-clock duration in the run log
	// (task_run_log.go). Zero when no task is active or the task was adopted
	// via the resume path without a fresh assignment.
	taskAssignedAt time.Time
	// adoptedOnResume and resumedAssignedAt carry the run log's duration
	// anchor for a task this connection adopted on the task_progress resume
	// path (a socket flap, or a hub restart that restored the lease from
	// disk). Such a connection never saw the assignment, so taskAssignedAt
	// stays zero — and stays zero on purpose, because its other readers
	// (the fast-failure streak, standby dispatch stamps, settle evidence)
	// were written against that. resumedAssignedAt is the lease's ORIGINAL
	// assignment time instead, zero when the lease predates that field;
	// runStartLocked picks between the two. A fresh assignment clears both.
	adoptedOnResume   bool
	resumedAssignedAt time.Time
	// taskIssuedAt is when the hub first issued currentTask, from a fresh
	// assignment or, on a resume, from the task's lease. Unlike
	// taskAssignedAt it survives a reconnect; the completion PR relevance
	// check reads it (#19985). Zero when unknown.
	taskIssuedAt time.Time
	lastPong     time.Time
	// tmuxOutput is the last pane snapshot the relay reported, and
	// tmuxOutputTask is the task_id that report named (#7605). Every
	// task_progress and task_complete frame overwrites both, so the pane on
	// disk is never older than the newest report — but it can belong to a
	// DIFFERENT task than the one this connection holds now: the previous
	// task's task_complete leaves its final screen here, and a socket that
	// drops seconds into the next assignment would otherwise attach that
	// finished run's terminal to the new task's abandoned row. Readers go
	// through paneTailFor, which hands out the pane only for the task it was
	// reported for.
	tmuxOutput     []string
	tmuxOutputTask string
	// tokenMintedAt is when the scoped GitHub token for currentTask was last
	// minted. The heartbeat loop uses it to re-mint and push a token_refresh
	// once wsTokenRefreshPeriod has elapsed, before the token expires. Zero when
	// no task is active. See #2393 item 2.
	tokenMintedAt time.Time
	// currentPrompt is the exact assignment prompt that was built for currentTask
	// and shipped in its task_assign (#2539). It is stored so the read-only ops
	// tab can PREVIEW the instruction the agent is running WITHOUT ever exposing
	// the minted github_token that travelled in the same message. It never carries
	// a credential — buildTaskPrompt is a pure function of task metadata. Zero when
	// no task is active.
	currentPrompt string
	// currentLabels are the chosen issue's labels for currentTask (#2539), stored
	// so the ops Task-panel preview can list them alongside the prompt. Metadata
	// only — never a credential. Zero when no task is active.
	currentLabels []string
	// lastIdleReason is the most recent reason selectTask had no work to hand this
	// connection (#2546): one of the taskUnavailable* reasons. It lets the ops tab
	// show WHY a connected clanker is idle (suspended vs hub-not-ready vs
	// no-matching-work vs an enforced refusal) instead of an indistinguishable
	// silence. Cleared with lastIdleReasonSince below. It never routes or gates
	// a work item; its one gating reader is RoleCoverage, which uses the pair to
	// tell the governor a relay is not working its lane.
	lastIdleReason string
	// lastIdleReasonSince is when the current run of lastIdleReason began: the
	// first of the consecutive task_unavailable answers that carried it, with
	// no_matching_work and repo_unmintable counted as one run (idleRunKey).
	// Set by noteIdleReasonLocked; zeroed with lastIdleReason by
	// clearIdleReasonLocked when a task is assigned or adopted on resume, or a
	// fix-pr task is dispatched. RoleCoverage stops counting a relay that has
	// had nothing but "no work for you" for coverageNoWorkWindow.
	lastIdleReasonSince time.Time
	// capabilities is the client-declared runtime posture from auth_response
	// (#2547 declare half): container runtime, OS/arch, agent/relay versions,
	// credential type. Nil when the client declared nothing (an unversioned
	// client). Stored read-only and surfaced on FleetClanker; NEVER used to route
	// or gate work.
	capabilities *ContributorCapabilities
	// relayVersion is the hive release version this connection's relay reported
	// in its auth_response and ready messages (e.g. "v6.242.0"). Optional; empty
	// for older relays. Used for the version floor warning and display.
	relayVersion string
	// relayVersionLastSeen is when this connection last reported its relay
	// version (in a ready message). Updated on each ready; used to show when
	// a relay instance was last active.
	relayVersionLastSeen time.Time
	// lastFailure is the most recent task_failed this connection reported
	// (#2547): the reason it sent, the self-declared failure kind, and which
	// task. Nil until the connection has failed a task.
	//
	// Until now task_failed's reason was written to the hub log and dropped, so
	// "this client cannot run the work" and "the agent got the work wrong"
	// reached an operator as the same event distinguished only by terminal
	// scrollback. Stored read-only and surfaced on FleetClanker exactly like
	// lastIdleReason (#2546); NEVER used to route, gate, or adjust a work item's
	// failure cooldown.
	lastFailure *ContributorFailure
	// repoScope is the contributor repository scope this hub last ACKNOWLEDGED
	// on the connection (hivecommons/hive#12805). Nil when the relay never sent
	// repo_scope: selection is then exactly as before. repoScopeInvalid is set
	// when the latest repo_scope was malformed; the connection is served
	// nothing until a valid one arrives (fail closed). readyScopeVersion is the
	// scope_version the latest ready carried (0 = not stated); a non-zero value
	// must equal repoScope.version or selection waits. Guarded by mu.
	repoScope         *contributorRepoScope
	repoScopeInvalid  bool
	readyScopeVersion int
	// pendingToken is the scoped, expiring GitHub credential minted for currentTask
	// but NOT yet delivered to the relay (kubestellar/hive#2537). The credential no
	// longer travels inside task_assign; it is held here until the task's acceptance
	// decision is made, then shipped via deliverTaskCredential (which reuses the
	// token_refresh wire shape). In auto-accept mode (the default) it is delivered
	// immediately after task_assign is sent; in explicit-accept mode it is held
	// until a task_accepted arrives. Cleared to "" once delivered (or when the task
	// ends without acceptance). It is a credential — NEVER logged or previewed.
	pendingToken string
	// credentialDelivered records that the scoped credential for currentTask has
	// already been handed to the relay, so a duplicate task_accepted (the relay
	// re-asserts one on reconnect) does not re-deliver, and the auto-accept and
	// explicit-accept paths cannot both fire. Reset when a task ends. This is the
	// single flag that makes "the credential arrived AFTER acceptance" observable
	// and idempotent.
	credentialDelivered      bool
	pendingExternalTask      *ExternalExecutionTask
	externalMu               sync.Mutex
	externalRecv             chan ExternalExecutionMessage
	externalCancel           context.CancelFunc
	externalIncarnation      string
	externalWorkbenchVersion string
	mu                       sync.Mutex
	// auditTasks, auditAcceptedTask and auditCloseReason feed the relay_*
	// audit rows (hivecommons/hive#13441): tasks assigned over this socket,
	// the last task whose acceptance was audited (a reconnecting relay
	// re-asserts task_accepted), and why the hub closed the socket (empty
	// means the client went away). Guarded by mu.
	auditTasks        int
	auditAcceptedTask string
	auditCloseReason  string

	// writeMu serializes ALL writes to this connection's ws. gorilla/websocket
	// forbids concurrent writes to one connection ("Applications are responsible
	// for ensuring that no more than one goroutine calls the write methods
	// concurrently"), yet a live connection is written from many goroutines: the
	// per-connection heartbeat ping ticker, the read loop's own pong reply and
	// the per-connection worker that runs every other handler (ws_inbox.go,
	// #26207), and the operator revoke/yank/reassign + lease-reclaim paths.
	// Without this the
	// races surface as a "concurrent write to websocket connection" panic (seen in
	// TestStaleGeneration_RevokedWorkerCannotOverwriteNewOwner). It is a SEPARATE
	// lock from mu (which guards the state fields above): no write path holds mu
	// while calling send. The one nesting is the other way round:
	// sendTokenRefresh holds writeMu and takes mu briefly to check its task
	// fence, never across a write. mu is never held while taking writeMu, so
	// the two cannot deadlock. See hivecommons/hive contribute-ws
	// concurrent-write fix.
	writeMu sync.Mutex
}

type StandbyConnectionState struct {
	Lane            string    `json:"lane"`
	CLIBackend      string    `json:"cli_backend,omitempty"`
	Model           string    `json:"model,omitempty"`
	ReasoningEffort string    `json:"reasoning_effort,omitempty"`
	AdvisorModel    string    `json:"advisor_model,omitempty"`
	AdvisorEffort   string    `json:"advisor_reasoning_effort,omitempty"`
	MaxConcurrent   int       `json:"max_concurrent,omitempty"`
	DailyCap        int       `json:"daily_cap,omitempty"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type WSStandby struct {
	Lanes         []string        `json:"lanes,omitempty"`
	MaxConcurrent int             `json:"max_concurrent,omitempty"`
	DailyCap      int             `json:"daily_cap,omitempty"`
	Accepted      []WSStandbyLane `json:"accepted,omitempty"`
	Rejected      []WSStandbyLane `json:"rejected,omitempty"`
}

type WSStandbyLane struct {
	Lane              string `json:"lane,omitempty"`
	Reason            string `json:"reason,omitempty"`
	Floor             string `json:"floor,omitempty"`
	Tier              string `json:"tier,omitempty"`
	DailyCapRemaining int    `json:"daily_cap_remaining,omitempty"`
	Paused            bool   `json:"paused,omitempty"`
	QueueDepth        int    `json:"queue_depth,omitempty"`
	Qualified         bool   `json:"qualified,omitempty"`
}

// setAuditCloseReason records why the hub is closing this socket, for the
// relay_disconnected row. The first reason wins; unset means the client left.
func (c *ContributorConnection) setAuditCloseReason(reason string) {
	c.mu.Lock()
	if c.auditCloseReason == "" {
		c.auditCloseReason = reason
	}
	c.mu.Unlock()
}

// send serializes writes to this connection's websocket with writeMu, satisfying
// gorilla/websocket's one-concurrent-writer contract. Every goroutine that writes
// a frame to a LIVE ContributorConnection (heartbeat ping/token_refresh, the read
// loop's replies, operator revoke/yank/reassign, lease-reclaim) MUST go through
// this method rather than the free sendJSON, which stays only for the pre-handshake
// path where no ContributorConnection (and thus no shared connection) exists yet.
func (c *ContributorConnection) send(msg WSMessage) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.sendLocked(msg)
}

// sendLocked writes msg; the caller holds writeMu.
func (c *ContributorConnection) sendLocked(msg WSMessage) error {
	// Bound the write (kubestellar/hive#5090). WriteJSON on a gorilla connection
	// with no write deadline blocks INDEFINITELY once the peer's receive window
	// closes — a half-open socket (an L7 proxy that dropped the tunnel without
	// telling either endpoint) accepts no bytes and sends no RST, so the write
	// neither completes nor fails. Every caller of send holds writeMu for the
	// duration, so one wedged peer would park the heartbeat ticker, the read
	// loop's replies, and the operator revoke/yank/reassign paths for that
	// connection behind a lock nothing can break.
	//
	// wsWriteDeadline turns that unbounded park into a bounded failure the
	// existing error paths already handle: the heartbeat's write-failure branch
	// closes the socket with a reason, and a reply failure surfaces to its
	// caller. The deadline is per-write and generous enough that an ordinary
	// slow-but-live client is never cut — it exists to bound the pathological
	// case, not to police latency.
	if err := c.ws.SetWriteDeadline(time.Now().Add(wsWriteDeadline)); err != nil {
		return err
	}
	return c.ws.WriteJSON(msg)
}

func (c *ContributorConnection) Identity() string {
	return identityOf(c)
}

func (c *ContributorConnection) Incarnation() string {
	if c == nil {
		return ""
	}
	c.externalMu.Lock()
	defer c.externalMu.Unlock()
	return c.externalIncarnation
}

func (c *ContributorConnection) WorkbenchVersion() string {
	if c == nil {
		return ""
	}
	c.externalMu.Lock()
	defer c.externalMu.Unlock()
	return c.externalWorkbenchVersion
}

func (c *ContributorConnection) ExternalCapabilities() []string {
	if c == nil || c.capabilities == nil {
		return nil
	}
	return append([]string(nil), c.capabilities.RelayCapabilities...)
}

func (c *ContributorConnection) SendExternal(ctx context.Context, msg ExternalExecutionMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.send(wsMessageFromExternal(msg))
}

func (c *ContributorConnection) RecvExternal(ctx context.Context) (ExternalExecutionMessage, error) {
	c.externalMu.Lock()
	ch := c.externalRecv
	c.externalMu.Unlock()
	if ch == nil {
		return ExternalExecutionMessage{}, fmt.Errorf("external peer not attached")
	}
	select {
	case <-ctx.Done():
		return ExternalExecutionMessage{}, ctx.Err()
	case msg, ok := <-ch:
		if !ok {
			return ExternalExecutionMessage{}, fmt.Errorf("external peer detached")
		}
		return msg, nil
	}
}

func (c *ContributorConnection) CloseExternal() error {
	c.stopExternalPeer()
	return nil
}

func (c *ContributorConnection) startExternalPeer(ctx context.Context, h *ContributeWSHub, incarnation, version string) {
	if c == nil {
		return
	}
	c.externalMu.Lock()
	if c.externalCancel != nil {
		c.externalCancel()
	}
	peerCtx, cancel := context.WithCancel(ctx)
	c.externalRecv = make(chan ExternalExecutionMessage, 64)
	c.externalCancel = cancel
	c.externalIncarnation = incarnation
	c.externalWorkbenchVersion = version
	c.externalMu.Unlock()
	if err := h.attachExternalExecPeer(peerCtx, c); err != nil {
		h.logger.Warn("[contribute-ws] external peer attach refused", "username", contributorUsername(c), "error", err)
		c.stopExternalPeer()
	}
}

func (c *ContributorConnection) stopExternalPeer() {
	if c == nil {
		return
	}
	c.externalMu.Lock()
	cancel := c.externalCancel
	c.externalCancel = nil
	c.externalRecv = nil
	c.externalIncarnation = ""
	c.externalWorkbenchVersion = ""
	c.externalMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (c *ContributorConnection) deliverExternal(msg WSMessage) error {
	c.externalMu.Lock()
	ch := c.externalRecv
	c.externalMu.Unlock()
	if ch == nil {
		return fmt.Errorf("external peer not attached")
	}
	select {
	case ch <- externalMessageFromWS(msg):
		return nil
	default:
		return fmt.Errorf("external peer receive buffer full")
	}
}

func externalMessageFromWS(msg WSMessage) ExternalExecutionMessage {
	out := ExternalExecutionMessage{
		Type:             msg.Type,
		Seq:              msg.Seq,
		ContributorID:    msg.ContributorID,
		WorkbenchVersion: msg.WorkbenchVersion,
		Incarnation:      msg.Incarnation,
		ExecutionKey:     msg.ExecutionKey,
		TaskID:           msg.TaskID,
		TaskGen:          msg.TaskGen,
		WorkKey:          msg.WorkKey,
		Stage:            msg.Stage,
		Summary:          msg.Summary,
		Reason:           msg.Reason,
		State:            msg.State,
		Detail:           msg.Detail,
		RemoteRunID:      msg.RemoteRunID,
		Deduplicated:     msg.Deduplicated,
		Acknowledged:     msg.Acknowledged,
		Stopped:          msg.Stopped,
		Payload:          msg.Payload,
	}
	if msg.Capabilities != nil {
		out.RelayCapabilities = append([]string(nil), msg.Capabilities.RelayCapabilities...)
	}
	if msg.Artifact != nil {
		out.Artifact = &ExternalExecutionArtifact{
			Path:   msg.Artifact.Path,
			Digest: msg.Artifact.Digest,
			Size:   msg.Artifact.Size,
			Body:   append([]byte(nil), msg.Artifact.Body...),
		}
	}
	return out
}

func wsMessageFromExternal(msg ExternalExecutionMessage) WSMessage {
	out := WSMessage{
		Type:             msg.Type,
		Seq:              msg.Seq,
		ContributorID:    msg.ContributorID,
		WorkbenchVersion: msg.WorkbenchVersion,
		Incarnation:      msg.Incarnation,
		ExecutionKey:     msg.ExecutionKey,
		TaskID:           msg.TaskID,
		TaskGen:          msg.TaskGen,
		WorkKey:          msg.WorkKey,
		Stage:            msg.Stage,
		Summary:          msg.Summary,
		Reason:           msg.Reason,
		State:            msg.State,
		Detail:           msg.Detail,
		RemoteRunID:      msg.RemoteRunID,
		Deduplicated:     msg.Deduplicated,
		Acknowledged:     msg.Acknowledged,
		Stopped:          msg.Stopped,
		Payload:          msg.Payload,
	}
	if len(msg.RelayCapabilities) > 0 {
		out.Capabilities = &ContributorCapabilities{RelayCapabilities: append([]string(nil), msg.RelayCapabilities...)}
	}
	if msg.Artifact != nil {
		out.Artifact = &struct {
			Path   string `json:"path"`
			Digest string `json:"digest"`
			Size   int64  `json:"size"`
			Body   []byte `json:"body"`
		}{
			Path:   msg.Artifact.Path,
			Digest: msg.Artifact.Digest,
			Size:   msg.Artifact.Size,
			Body:   append([]byte(nil), msg.Artifact.Body...),
		}
	}
	return out
}

type WSMessage struct {
	Type string `json:"type"`
	Seq  int    `json:"seq,omitempty"`
	// RelayStart, ConsoleEntries, Through and Retry carry the console
	// diagnostics frames (console_diag / console_diag_ack, capability
	// console_diagnostics_v1, hivecommons/hive#22607). Additive: no other
	// frame sets them.
	RelayStart     string              `json:"relay_start,omitempty"`
	ConsoleEntries []consolediag.Entry `json:"entries,omitempty"`
	Through        uint64              `json:"through,omitempty"`
	Retry          bool                `json:"retry,omitempty"`
	// Priority, Mode and FixPRs mirror WSTaskAssign for Kind "fix-pr"
	// task_assign messages (hivecommons/hive#12436).
	Priority string    `json:"priority,omitempty"`
	Mode     string    `json:"mode,omitempty"`
	FixPRs   []WSFixPR `json:"fix_prs,omitempty"`
	// FixOnly on a `ready` asks for queued fix-pr rework only, never a new
	// issue (capability fix_only_ready_v1, hivecommons/hive#22785).
	FixOnly                      bool           `json:"fix_only,omitempty"`
	Nonce                        string         `json:"nonce,omitempty"`
	ContributorID                string         `json:"contributor_id,omitempty"`
	TrustTier                    string         `json:"trust_tier,omitempty"`
	Permissions                  []string       `json:"permissions,omitempty"`
	Reason                       string         `json:"reason,omitempty"`
	Filtered                     map[string]int `json:"filtered,omitempty"`
	State                        string         `json:"state,omitempty"`
	Login                        string         `json:"login,omitempty"`
	Since                        string         `json:"since,omitempty"`
	ContributeNeedsDecisionLabel *string        `json:"contribute_needs_decision_label,omitempty"`
	// RetryAfterS, on a task_unavailable, asks the relay to send its next
	// `ready` after this many seconds instead of backing off: another
	// contributor is waiting on the same lane, and a turn kept for this
	// relay lapses at contribute.round_robin_turn_pass_after
	// (hivecommons/hive#26265). Additive; a relay that does not read it
	// keeps its own cadence.
	RetryAfterS int `json:"retry_after_s,omitempty"`
	// ManagedRepos lists the owner/repo names this hive manages, sent on
	// auth_ok so a relay can file a follow-up in a sibling repository instead
	// of blocking on an owner action (#22573). Additive; older relays ignore it.
	ManagedRepos    []string                    `json:"managed_repos,omitempty"`
	OperatorMessage *ContributorOperatorMessage `json:"operator_message,omitempty"`
	// FailureKind is the OPTIONAL, client-declared cause of a task_failed
	// (#2547): "environment" (the client's runtime could not run the work) or
	// "task" (the work was attempted and failed on its merits). Absent — which
	// is what every relay written before this sends — normalizes to
	// "unspecified" and is treated exactly as today.
	//
	// Self-reported and advisory, like Capabilities below. It is recorded and
	// shown to operators; it does NOT affect selection, admission, or the
	// failure cooldown. See NormalizeTaskFailureKind.
	FailureKind string `json:"failure_kind,omitempty"`
	// FailureReason is the OPTIONAL closed reason code that refines
	// FailureKind "environment" (#22321, part of #22313): which environment
	// failed (auth wall, quota, provider 5xx, toolchain, ...). Allowlisted by
	// NormalizeTaskFailureReason; anything unknown or absent normalizes to ""
	// and is dropped, never echoed verbatim. Advisory exactly like the kind.
	FailureReason     string `json:"failure_reason,omitempty"`
	Message           string `json:"message,omitempty"`
	RegistrationToken string `json:"registration_token,omitempty"`
	CLIBackend        string `json:"cli_backend,omitempty"`
	// Provider is optional, bounded receipt evidence derived by Pi relays from
	// their canonical provider/model preference. It is never assignment or
	// routing authority; Model remains the canonical selection transport.
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	// ModelState "unknown" (modelStateUnknown) says the relay has no model to
	// report and knows it, where an omitted Model means only "no report" and
	// keeps the last one (hivecommons/hive#23090). Agy's relay sends it once
	// the footer naming the selection is gone, so the fleet and run records
	// stop naming a model the pane no longer shows. Optional and additive on
	// task_progress, task_complete and task_failed; honored only with an
	// empty Model, and never stored.
	ModelState string `json:"model_state,omitempty"`
	// ModelVersion is the provider-reported model version a relay's CLI
	// transcript detection exposes (hivecommons/hive#22346): optional and
	// additive on task_complete / task_failed; an older relay omits it and
	// an older hub ignores it. Stored verbatim on the run record;
	// informational only.
	ModelVersion string `json:"model_version,omitempty"`
	// DifficultyLevel / DifficultyModel are the difficulty a relay rated a
	// task and the model it mapped that level to (hivecommons/hive#27901):
	// optional and additive on task_complete / task_failed; an older relay
	// omits them and an older hub ignores them. Stored verbatim on the run
	// record so a reviewer sees why a run used its model; informational
	// only — never routing authority.
	DifficultyLevel string `json:"difficulty_level,omitempty"`
	DifficultyModel string `json:"difficulty_model,omitempty"`
	// TokenUsage is the per-role token usage a relay reports on
	// task_complete / task_failed (hivecommons/hive#22331, storage side):
	// total tokens for the executor, prewalk planner and advisor. Optional
	// and additive; nil means no report, which is unknown, never zero.
	TokenUsage *RunTokenUsage `json:"token_usage,omitempty"`
	// ModelsUsed is the per-run model breakdown a relay reads from its task
	// session's own records (hivecommons/hive#25038): every model the main
	// thread and the subagents used, each with its turn count. Optional and
	// additive on task_progress and the terminal frames; an older relay
	// omits it and an older hub ignores it. Model stays the main model;
	// display only, never routing authority.
	ModelsUsed []RunModelUsage `json:"models_used,omitempty"`
	// KnowledgeLoaded is optional on auth_response/knowledge_state: nil means an
	// old relay did not report whether ~/agent.md loaded, not false.
	KnowledgeLoaded *bool  `json:"knowledge_loaded,omitempty"`
	KnowledgeError  string `json:"knowledge_error,omitempty"`
	// Session is an OPTIONAL client-declared session label (hivecommons/hive:
	// multi-session-per-account). One GitHub account has ONE contributor profile
	// (one ContributorID, one auth token, one trust tier), but a contributor may
	// want to run several relays at once under that account — e.g. one per CLI
	// backend (claude, agy, pi, kiro). All identity-keyed hub state (task leases,
	// assignment cooldowns, failure streaks, ownership fences) keys on
	// identityOf(); without a distinguisher those sessions would collide on a
	// single active-task slot. A distinct Session yields a distinct
	// session-scoped identity (ContributorID#session) for that state, while auth,
	// tier, model admission and rate-limit accounting stay per-account. Additive
	// and backward-compatible: omitted → identity is the bare ContributorID,
	// exactly the previous single-session behavior. Sanitized/bounded before use.
	Session         string `json:"session,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	// FusionTier is the effective Copilot Fusion tier (high, max, ...) a
	// relay running model=auto reports (#23915). Optional and additive on
	// auth_response and task_progress; an older relay omits it and an older
	// hub ignores it. Never a reasoning effort.
	FusionTier string `json:"fusion_tier,omitempty"`
	// ReasoningEffortSource is the PROVENANCE of ReasoningEffort
	// (hivecommons/hive#22390, hub child #22397): explicit_override,
	// observed, inferred_default, or unknown. Optional and additive on
	// auth_response and task_progress; an older relay omits it, which the
	// hub stores as unknown, and an older hub ignores it. The hub never
	// infers provenance: an unrecognized value is unknown too. Display
	// metadata only, exactly like ReasoningEffort.
	ReasoningEffortSource string `json:"reasoning_effort_source,omitempty"`
	// ModelSource is the provenance of Model (hivecommons/hive#23359):
	// observed, configured, router_alias or unknown. ResolvedModel is the
	// upstream model a router alias resolved to, kept only for router_alias.
	// Optional and additive; absent or unrecognized is unknown and the hub
	// never derives an upstream from the alias string.
	ModelSource         string `json:"model_source,omitempty"`
	ResolvedModel       string `json:"resolved_model,omitempty"`
	ResolvedModelSource string `json:"resolved_model_source,omitempty"`
	// ResolvedModelStatus is why the relay's LiteLLM /model/info lookup did
	// or did not resolve the alias (hivecommons/hive#25034): no_key,
	// http_401, timeout, alias_ambiguous, ok, … — the relay's own
	// vocabulary, kept only for router_alias. Optional and additive; an
	// older relay omits it and an older hub ignores it. Display only.
	ResolvedModelStatus string `json:"resolved_model_status,omitempty"`
	// AdvisorModel / AdvisorReasoningEffort are the relay's report of a second,
	// reviewing model (hivecommons/hive#7760): omp's --advisor. Additive and
	// optional on auth_response and task_progress; a relay without an advisor
	// omits both and an older hub ignores them. Display metadata only.
	AdvisorModel           string `json:"advisor_model,omitempty"`
	AdvisorReasoningEffort string `json:"advisor_reasoning_effort,omitempty"`
	// PrewalkPlannerModel / PrewalkExecutorModel and their efforts are the
	// relay's report of omp prewalk (hivecommons/hive#21253): the model that
	// plans and the one omp switches to at the first edit. Additive and
	// optional on auth_response and task_progress. Display metadata only.
	PrewalkPlannerModel            string `json:"prewalk_planner_model,omitempty"`
	PrewalkPlannerReasoningEffort  string `json:"prewalk_planner_reasoning_effort,omitempty"`
	PrewalkExecutorModel           string `json:"prewalk_executor_model,omitempty"`
	PrewalkExecutorReasoningEffort string `json:"prewalk_executor_reasoning_effort,omitempty"`
	// PrewalkState / AdvisorState are the relay's explicit report of whether
	// each assisting role is on (hivecommons/hive#21934): "enabled" or
	// "disabled". Omitted (an older relay, or a backend that cannot tell)
	// means unknown, and the role's fields keep their previous meaning: a
	// nonempty model is read as enabled, an empty one changes nothing. Only an
	// explicit "disabled" clears a role's earlier state, including the
	// advisor remembered on the contributor profile across reconnects.
	PrewalkState string `json:"prewalk_state,omitempty"`
	AdvisorState string `json:"advisor_state,omitempty"`
	// Team is optional contributor-supplied team metadata. It is only accepted
	// from opt-in relays and is stored as display/leaderboard data, never as
	// admission or routing authority.
	Team   *ContributorTeamMetadata `json:"team,omitempty"`
	TaskID string                   `json:"task_id,omitempty"`
	// Allowed is the pr_open_ask_result's verdict (hivecommons/hive#26375):
	// whether the hive grants this worker permission to open its pull
	// request for the issue it asked about. Additive; absent (an older hub)
	// reads as false and the relay falls back to its own unreachable rule.
	Allowed bool `json:"allowed,omitempty"`
	// WorkAnswer is a relay's work_answer body (work_question.go).
	WorkAnswer *workAnswer `json:"work_answer,omitempty"`
	// TaskGen is the assignment GENERATION / lease token for this task (kubestellar/
	// hive#2568, the Gate). The hub stamps it on task_assign; the relay echoes it back
	// on task_progress / task_complete / task_failed. The hub rejects any completion or
	// progress carrying a generation older than the currently-held one, so a worker
	// whose task was revoked and reassigned cannot later overwrite the new owner's
	// state. Additive: an unversioned relay omits it (0), and the hub falls back to the
	// pre-existing TaskID match for those clients. Never a credential.
	TaskGen uint64 `json:"task_gen,omitempty"`
	Stage   string `json:"stage,omitempty"`
	Kind    string `json:"kind,omitempty"`
	Repo    string `json:"repo,omitempty"`
	Number  int    `json:"number,omitempty"`
	Title   string `json:"title,omitempty"`
	URL     string `json:"url,omitempty"`
	// EvalID and BaseSHA carry an eval_assign (hivecommons/hive#22339): the
	// queue entry the relay runs in eval mode and the commit it must check
	// out. Additive and omitempty; never set on a production task_assign.
	EvalID  string `json:"eval_id,omitempty"`
	BaseSHA string `json:"base_sha,omitempty"`
	// Forge and Host identify the forge an assignment's Repo belongs to, in the
	// same terms as the repository-scope ids this hub advertises
	// (forge/host/owner/name). Additive and omitempty.
	Forge    string `json:"forge,omitempty"`
	Host     string `json:"host,omitempty"`
	ForgeURL string `json:"forge_url,omitempty"`
	// FixRepo and FixForge mirror WSTaskAssign on task_assign frames whose
	// fix belongs in a different managed repository than the issue
	// (hivecommons/hive#28829). Additive and omitted on ordinary tasks.
	FixRepo  string `json:"fix_repo,omitempty"`
	FixForge string `json:"fix_forge,omitempty"`
	// ForgeLogin is the forge user the task credential acts as, when it is
	// not the contributor's GitHub login: the integration contributor_login
	// on a Forgejo task. The relay attributes a PR to the task only when that
	// user opened it.
	ForgeLogin string   `json:"forge_login,omitempty"`
	Labels     []string `json:"labels,omitempty"`
	// StandbyLane and StandbyTier mark donated standby assignments.
	StandbyLane string `json:"standby_lane,omitempty"`
	StandbyTier string `json:"standby_tier,omitempty"`
	Prompt      string `json:"prompt,omitempty"`
	// ReleasedDrafts are the idle drafts the issue was taken back from: the task
	// starts from them, and the relay's pre-create cover check does not refuse
	// its pull request for them (hivecommons/hive#28005).
	ReleasedDrafts []int `json:"released_drafts,omitempty"`
	// PlainTextAgentFooter is the assigning hub's setting for this task.
	PlainTextAgentFooter bool `json:"plain_text_agent_footer,omitempty"`
	// BaseBranch and PushToFork tell the relay which branch the task's work
	// belongs on and that the contributor cannot push upstream, so the PR comes
	// from their fork. The relay then syncs the fork's copy of BaseBranch with
	// upstream before the agent starts (#23930); an empty BaseBranch means the
	// upstream default branch. Additive: older relays ignore both.
	BaseBranch string `json:"base_branch,omitempty"`
	PushToFork bool   `json:"push_to_fork,omitempty"`
	// Requirements carries the hub-derived task-side capability requirements
	// used by #2547 routing. Additive and advisory: older relays ignore it, and
	// enforcement already happened server-side before assignment.
	Requirements *ContributorTaskRequirements `json:"requirements,omitempty"`
	// RelayVersion is the hive release version the relay reports in ready
	// messages (e.g. "v6.242.0"). Optional; an older relay omits it. The hub
	// records the last-seen time per relay instance for version tracking.
	RelayVersion string `json:"relay_version,omitempty"`
	// RelayVersionFloorWarning is a plain-language warning sent on auth_ok when
	// the hub has a minimum relay version floor (HubConfig key
	// contribute_min_relay_version) and the connecting relay's version is
	// below it. It names the floor and the relay's version. Empty when no
	// floor is set or the relay meets it.
	// Additive and advisory: an older relay ignores it, and the connection is
	// still admitted (not hard-rejected).
	RelayVersionFloorWarning string `json:"relay_version_floor_warning,omitempty"`
	// Complexity carries the v5 task complexity tier used by contributor-local
	// quota preflight. Additive: older relays ignore it, and unknown is the safe
	// conservative default for clients that cannot classify the work.
	Complexity string     `json:"complexity,omitempty"`
	MCP        *WSTaskMCP `json:"mcp,omitempty"`
	// TaskKey, SourceType and ExternalID carry the assigned item's canonical,
	// source-aware identity (kubestellar/hive#4245). All additive and omitempty:
	// a GitHub task_assign is byte-for-byte unchanged, and Repo/Number keep
	// their existing meaning for every relay written before these existed.
	//
	// A relay that understands them can report completion against TaskKey; one
	// that does not keeps echoing repo/number, which the hub still resolves
	// through the connection's own assignment record rather than trusting the
	// client to name the work.
	TaskKey    string `json:"task_key,omitempty"`
	SourceType string `json:"source_type,omitempty"`
	ExternalID string `json:"external_id,omitempty"`
	// BundleIssues lists the bundled children a task_assign's work package
	// covers when the assigned issue is a decomposed root claimed as a bundle
	// (hivecommons/hive#22408). Absent on every single-issue assignment.
	BundleIssues []int `json:"bundle_issues,omitempty"`
	// GitHubToken carries the scoped, expiring credential. As of #2537 it is
	// NEVER populated on task_assign — the credential is split OUT of the
	// assignment message and delivered only AFTER the task's acceptance decision,
	// via a token_refresh (see deliverTaskCredential). It still travels on
	// token_refresh (post-acceptance delivery + the #2393 mid-task re-mint). The
	// token itself is unchanged: same per-tier mint, same wsTokenTTL expiry — only
	// its timing relative to acceptance moved.
	GitHubToken    string `json:"github_token,omitempty"`
	TokenExpiresAt string `json:"token_expires_at,omitempty"`
	// Restrictions is RESERVED and intentionally not populated by the server yet:
	// the contributor command restrictions are enforced server-side (gh-wrapper /
	// contributor-default.json), so shipping the policy to the client would be
	// advisory-only and risk drift. Left as omitempty so it never appears on the
	// wire until a concrete client contract exists. (kubestellar/hive#2393 item 8.)
	Restrictions json.RawMessage `json:"restrictions,omitempty"`
	// Capabilities is the OPTIONAL client-declared runtime posture a contributor
	// relay may report in its auth_response (kubestellar/hive#2547).
	// It is additive and purely advisory: a client that omits it authenticates
	// and runs exactly as before. Routing may only use it to avoid explicit
	// task-requirement mismatches; it is not a trust signal. Distinct from the RESERVED,
	// server-side-only Restrictions field above: Capabilities flows client→server
	// as an honest self-report, Restrictions is a reservation that stays empty.
	Capabilities *ContributorCapabilities `json:"capabilities,omitempty"`
	// ProtocolVersion is the contributor-protocol version. On auth_ok it carries
	// the version this HUB speaks (kubestellar/hive#2567) so a client can learn
	// the deployed protocol level without probing; additive, old clients ignore
	// it. It is also accepted on auth_response as the client's own reported
	// version (stored via Capabilities.RelayProtocolVersion).
	ProtocolVersion string `json:"protocol_version,omitempty"`
	// ServerCapabilities is the set of message types / features this hub supports
	// (kubestellar/hive#2567), advertised on auth_ok so a client can adapt without
	// probing (e.g. token_refresh, task_unavailable_reasons). Additive; old
	// clients ignore the unknown field.
	ServerCapabilities []string `json:"server_capabilities,omitempty"`
	// TaskPauseMaxHoldS is, on auth_ok, the longest a paused task keeps its
	// lease on this hub (capability task_pause_v1, hivecommons/hive#24537).
	// Omitted when the hive refuses pauses.
	TaskPauseMaxHoldS int `json:"task_pause_max_hold_s,omitempty"`
	// ConnectionID is the hub's per-socket id, advertised on auth_ok so relay
	// close logs can be correlated with hub disconnect/cleanup logs for #5090.
	ConnectionID string `json:"connection_id,omitempty"`
	// Optional auth_response hints for Live Activity only (#29197).
	ReconnectReason      string `json:"reconnect_reason,omitempty"`
	PreviousConnectionID string `json:"previous_connection_id,omitempty"`
	// MaxMessageBytes is the hub's WebSocket read limit (wsMaxMessageSize),
	// advertised on auth_ok (hivecommons/hive#7932). It is the one server bound a
	// relay cannot discover by behaving well: exceeding it is answered with a
	// 1009 close, not a reply, and the frame that tripped it is gone. Stating it
	// lets a relay trim an oversized audit tail to fit instead of losing a whole
	// task_complete — and lets a hub that raises the ceiling carry its relays up
	// with it. Additive; a relay that ignores it keeps whatever default it ships.
	MaxMessageBytes int                            `json:"max_message_bytes,omitempty"`
	Announcement    *config.ContributeAnnouncement `json:"announcement,omitempty"`
	// HiveName is the hive's display name, stated on auth_ok so a relay can
	// name the hive to its contributor without parsing the hostname, which is
	// minted once at claim time and never follows a rename. Additive and
	// omitted when the hive has no name; a relay that ignores it keeps its
	// hostname-derived short name.
	HiveName  string                      `json:"hive_name,omitempty"`
	HelpLinks []config.ContributeHelpLink `json:"help_links,omitempty"`
	Role      string                      `json:"role,omitempty"`
	// ClankerAgent is the relay's REQUEST, on auth_response, to run the role
	// named by Role as a hive agent inside its Clanker rather than as an
	// ordinary contributor task. It is a request, never an assertion: the hub
	// admits it only when the role is on hub.clanker_agent_roles AND the
	// authenticated profile holds an explicit hub.clanker_agent_grants entry
	// for that role, and the resulting runner identity is recorded on the
	// server side. A relay that sets it without a grant is refused. Since
	// hivecommons/hive#26319 the hub routes a role-requesting relay onto this
	// same gate itself, so a relay that does not set it but names a Role is
	// admitted through (or refused by) the identical grant check.
	ClankerAgent bool       `json:"clanker_agent,omitempty"`
	Standby      *WSStandby `json:"standby,omitempty"`
	// WorkbenchVersion and Incarnation are optional on auth_response for an
	// external-execution workbench peer; ext_* frames below are routed to the
	// attached peer after auth_ok.
	WorkbenchVersion string `json:"workbench_version,omitempty"`
	Incarnation      string `json:"incarnation,omitempty"`
	ExecutionKey     string `json:"execution_key,omitempty"`
	WorkKey          string `json:"work_key,omitempty"`
	ExternalEngine   string `json:"external_engine,omitempty"`
	Detail           string `json:"detail,omitempty"`
	RemoteRunID      string `json:"remote_run_id,omitempty"`
	Deduplicated     bool   `json:"deduplicated,omitempty"`
	Acknowledged     bool   `json:"acknowledged,omitempty"`
	Stopped          bool   `json:"stopped,omitempty"`
	Payload          []byte `json:"payload,omitempty"`
	Artifact         *struct {
		Path   string `json:"path"`
		Digest string `json:"digest"`
		Size   int64  `json:"size"`
		Body   []byte `json:"body"`
	} `json:"artifact,omitempty"`
	ContribLabels  []string `json:"contributor_labels,omitempty"`
	Status         string   `json:"status,omitempty"`
	Result         string   `json:"result,omitempty"`
	Summary        string   `json:"summary,omitempty"`
	TmuxOutput     []string `json:"tmux_output,omitempty"`
	AcceptedModels []string `json:"accepted_models,omitempty"`
	// Model rejection guidance: simple patterns versus readable model names,
	// an explanation when regexes are hidden, and where to ask for a model.
	AcceptedModelsArePatterns bool   `json:"accepted_models_are_patterns,omitempty"`
	ModelGuidance             string `json:"model_guidance,omitempty"`
	ModelRequestURL           string `json:"model_request_url,omitempty"`
	// MinReasoningEffort is the hive's contributor reasoning-effort floor,
	// echoed on an auth_failed rejection so the relay knows what to raise its
	// effort to.
	MinReasoningEffort string `json:"min_reasoning_effort,omitempty"`
	// PRURL is the pull request the agent opened for this task, reported on
	// task_complete. It is best-effort: the relay fills it when it can spot a
	// PR link in the agent's output, and it is empty when the agent went idle
	// without shipping anything. The hub uses its presence to decide how long
	// to keep the underlying issue in cooldown — see markTaskCompleted and
	// kubestellar/hive#2393 item 7 (an idle-but-no-PR completion must NOT lock
	// the issue for a full week). A known PR URL per issue also feeds the
	// #2356 duplicate-detection work. Field naming follows the PRURL
	// convention in src/pkg/github/prclaims.go.
	PRURL string `json:"pr_url,omitempty"`
	// Verdict is the OPTIONAL, client-declared outcome of a task_complete
	// (kubestellar/hive#3987): "shipped" (a PR was opened), "idle" (returned to
	// idle without an affirmative conclusion — today's semantics and what an
	// absent field normalizes to, so relays written before this keep working
	// unchanged), or "no_work_needed" (the agent affirmatively determined
	// nothing is shippable — e.g. the issue's remainder is gated on an
	// unanswered maintainer decision, or merged PRs already cover it: the
	// #2547 shape that #3980's escalation only BOUNDS).
	//
	// Self-reported and therefore weak evidence, like FailureKind above: the
	// hub honours it ONLY to lengthen how long the issue is withheld from the
	// contribute OFFER pool (see markTaskCompletedVerdict /
	// isSuppressedByNoWorkVerdict). It never grants trust credit or promotion,
	// never closes or labels anything on GitHub, and never touches the hive
	// agent pipeline's selection. A verified PR overrides any claimed value
	// (normalizeCompletionVerdict).
	//
	// "blocked" (hivecommons/hive#7924) is also accepted: no_work_needed's
	// sibling for an issue nothing in its repo can move until something
	// outside it lands. The relay spells it as no_work_needed plus
	// VerdictBlocked below, so an older hub keeps its existing behaviour.
	Verdict string `json:"verdict,omitempty"`
	// VerdictBlocked marks a no_work_needed verdict as blocked (#7924): the
	// reason names an external dependency the issue is waiting on, not a
	// settlement. The hub books it for the full with-PR cooldown instead of
	// the escalating no-PR ladder and records the marker on the ledger row.
	// Any GitHub label for it is the RELAY's doing, with the task credential;
	// the hub itself still labels nothing.
	VerdictBlocked bool `json:"verdict_blocked,omitempty"`
	// VerdictNeedsDecision marks a no_work_needed verdict as waiting on a
	// maintainer decision (#8470). A verified PR still wins; otherwise the hub
	// books the full cooldown and the relay labels the issue when configured.
	VerdictNeedsDecision bool `json:"verdict_needs_decision,omitempty"`
	// VerdictTargetBranch carries the branch named by a wrong_base verdict
	// (#13146). The hub validates it against GitHub before retaining it as the
	// next dispatch's base; malformed or missing branches park for a maintainer.
	VerdictTargetBranch string `json:"verdict_target_branch,omitempty"`
	// VerdictReasonKind is an optional structured classifier for VerdictReason.
	// "already_done" means the agent found the issue already resolved by landed
	// evidence and the Evidence field should name the PR or commit to verify.
	VerdictReasonKind string `json:"verdict_reason_kind,omitempty"`
	// Evidence carries structured already_done evidence. It is optional and
	// additive; older relays can still put "merged PR #123" in VerdictReason and
	// the hub will fall back to conservative parsing.
	Evidence *VerdictEvidence `json:"evidence,omitempty"`
	// VerdictReason optionally carries a machine-readable reason for a
	// no_work_needed verdict ("maintainer_gated", "already_covered", or free
	// text the relay scraped from the agent's output). Audit-only: it is
	// stored with the verdict and logged so an operator can see WHY an issue
	// keeps yielding no work — precisely the signal needed to go answer the
	// gating question. Truncated server-side to noWorkReasonMaxLen.
	VerdictReason string `json:"verdict_reason,omitempty"`
	// CompletionSignal records WHICH signal ended an interactive task
	// (kubestellar/hive#5376): "verdict" when the agent printed its own
	// HIVE_VERDICT: line, "chrome_idle" when it never did and the relay fell
	// back to a bounded grace period of idle-looking terminal chrome.
	//
	// Since #6723 an explicit "chrome_idle" marks the completion evidence-less
	// (no PR, no verdict): it books only the flat base cooldown instead of
	// escalating, and does not clear the issue's failure history. It still
	// grants no trust and no selection. It also remains the field by which
	// per-backend sentinel non-compliance is MEASURABLE rather than
	// guessed at: chrome inference is the mechanism behind thirteen separate
	// false-completion issues, and this field is how an operator sees which
	// backends are still relying on it. Absent from relays predating #5376 and
	// from the headless path, which takes the CLI's exit code instead.
	CompletionSignal string `json:"completion_signal,omitempty"`
	// HeadSHA is the head a relay reports pushing on task_complete
	// (completion_signal head_pushed). Optional and additive; an older relay
	// omits it.
	HeadSHA string `json:"head_sha,omitempty"`
	// ReviewReport and ReviewBody carry an owner-assigned ClankeR review's
	// verdict JSON and comment (clanker_review_result, hivecommons/hive#25133);
	// HeadSHA above carries the reviewed head on clanker_review_assign and
	// clanker_review_result. Additive.
	ReviewReport string `json:"review_report,omitempty"`
	ReviewBody   string `json:"review_body,omitempty"`
	// ReleaseReason is the relay's own account of how the task ended:
	// head_pushed (released for CI/review after a push) or no_head (finished
	// without pushing anything). Recorded on the run; never selection input.
	ReleaseReason string `json:"release_reason,omitempty"`
	// LentPushResult and LentPushDetail report what a fix-pr task's push
	// with a key the hub lent did (hivecommons/hive#25022), on task_complete
	// and task_failed: "pushed", "refused", or empty when no push was
	// tried. The detail is at most 300 characters.
	LentPushResult string `json:"lent_push_result,omitempty"`
	LentPushDetail string `json:"lent_push_detail,omitempty"`
	// TurnEnvelopeID identifies the durable pkg/turn envelope written for this
	// assignment when the re-entrant-turn rollout gate is enabled.
	TurnEnvelopeID string `json:"turn_envelope_id,omitempty"`
	// Permanent marks a task_failed the relay will not retry: it exhausted its
	// per-task CLI-restart budget and gave up (see MAX_TASK_CLI_RESTARTS in
	// bin/contributor-relay.js). Reassigning the same work item to the same
	// contributor will be rejected outright, so the hub should prefer a
	// different contributor. See kubestellar/hive#2203.
	Permanent bool `json:"permanent,omitempty"`
	// ScopeVersion, Repositories, Accepted and Unknown carry the contributor
	// repository scope (hivecommons/hive#12805, capability repo_scope_v1).
	// repo_scope sends scope_version + mode + repositories; repo_scope_ack
	// answers scope_version + accepted + unknown (+ reason when rejected);
	// ready may carry scope_version so the hub only selects under the version
	// it acknowledged. All additive: relays without the capability omit them.
	ScopeVersion int      `json:"scope_version,omitempty"`
	Repositories []string `json:"repositories,omitempty"`
	Accepted     *bool    `json:"accepted,omitempty"`
	Unknown      []string `json:"unknown,omitempty"`
	// AuditShareRequested is the relay audit level this hive asks contributors
	// to share (hub.contribute_audit_share_request, hivecommons/hive#13458),
	// advertised on auth_ok so a contributor sees it before opting in. Empty
	// requests nothing. A request only: admission never depends on it.
	AuditShareRequested string `json:"audit_share_requested,omitempty"`
	// AuditShare carries the contributor's OPT-IN audit attestation on
	// task_complete / task_failed (#13458): the local audit rows for the task,
	// up to the level the contributor consented to share. Additive: old hubs
	// ignore it and relays without consent never send it.
	AuditShare *RelayAuditShare `json:"audit_share,omitempty"`
	// ---- eval task fields (hivecommons/hive#22336, family #22316) ----------
	// ConfigurationHint mirrors WSTaskAssign for eval assignments. The eval
	// id and pinned base travel in this envelope's shared EvalID/BaseSHA
	// fields (declared in the assign region above) and are echoed back on
	// the eval_result frame. Additive and omitempty: a non-eval frame is
	// unchanged.
	ConfigurationHint string `json:"configuration_hint,omitempty"`
	// Diff is the bounded, token-redacted patch of the sandboxed eval run,
	// carried on eval_result only. Never on any other frame: an eval diff is
	// comparison data, not work product, and the hub bounds and redacts it
	// again before storage regardless of what the relay sends.
	Diff string `json:"diff,omitempty"`
	// EvalTests is the relay's report of the repo test command it ran on the
	// patched eval tree, on eval_result only. Nil when the relay could not run
	// tests (missing toolchain); the scoring rules treat a missing report as a
	// tie on this criterion, never a loss (#22357).
	EvalTests *EvalTestReport `json:"tests,omitempty"`
	// EvalDurationS is the eval run's wall-clock duration in seconds, on
	// eval_result only.
	EvalDurationS float64 `json:"duration_s,omitempty"`
	// EvalUsage is the per-role token usage (executor, prewalk planner,
	// advisor), optional on eval_result and on the terminal task_complete /
	// task_failed frames: a relay that cannot measure usage omits it. The
	// same shape #22315's relay usage child specifies, so a relay reporting
	// usage for production runs reports it for eval runs the same way.
	// Advisory like FailureKind: stored on the run record and shown to
	// operators, never an input to selection or admission. Values are
	// bounded at parse time (EvalRoleUsage.UnmarshalJSON drops negative,
	// non-numeric and absurd counts without failing the frame), and the
	// terminal-frame consumers keep only the three known roles
	// (runUsageFromEvalRoles).
	EvalUsage map[string]*EvalRoleUsage `json:"usage,omitempty"`
	// EvalViolation marks an eval_result whose run broke the eval sandbox
	// contract (the relay caught the agent attempting or achieving an outward
	// write). The result is stored with the flag for the operator; it is
	// excluded from ratings (a configuration that cannot hold the sandbox is
	// not a comparable data point).
	EvalViolation bool `json:"eval_violation,omitempty"`
}

// EvalTestReport is the test-command outcome an eval relay reports for the
// patched tree (#22336/#22357): what ran and how it ended, nothing more.
type EvalTestReport struct {
	Command  string `json:"command,omitempty"`
	Passed   int    `json:"passed,omitempty"`
	Failed   int    `json:"failed,omitempty"`
	ExitCode int    `json:"exit_code,omitempty"`
}

// EvalRoleUsage is one role's token usage (#22336, shaped after #22315's
// relay usage child): input and output tokens as the relay measured them,
// plus the cache splits the cost derivation needs (#22331), each omitted
// when the relay's measurement does not expose it.
type EvalRoleUsage struct {
	InputTokens      int64 `json:"input_tokens,omitempty"`
	OutputTokens     int64 `json:"output_tokens,omitempty"`
	CacheReadTokens  int64 `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int64 `json:"cache_write_tokens,omitempty"`
}

// UnmarshalJSON parses one role's token counts defensively (#22331): a
// count survives only as a non-negative integer within maxRunUsageTokens;
// negative, fractional, non-numeric or absurd values are dropped rather
// than rejected, so a junk usage object never fails the frame carrying it.
func (e *EvalRoleUsage) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil // an unparseable role object reads as "not reported"
	}
	*e = EvalRoleUsage{}
	for field, value := range raw {
		n, ok := parseBoundedRunTokenCount(value)
		if !ok {
			continue
		}
		switch field {
		case "input_tokens":
			e.InputTokens = n
		case "output_tokens":
			e.OutputTokens = n
		case "cache_read_tokens":
			e.CacheReadTokens = n
		case "cache_write_tokens":
			e.CacheWriteTokens = n
		}
	}
	return nil
}

type VerdictEvidence struct {
	PR     int    `json:"pr,omitempty"`
	Commit string `json:"commit,omitempty"`
}

type WSTaskAssign struct {
	TaskID string `json:"task_id"`
	Kind   string `json:"kind"`
	Stage  string `json:"stage,omitempty"`
	Role   string `json:"role,omitempty"`
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Title  string `json:"title"`
	// FromFork and HeadRepo describe PR assignments whose head branch is not in
	// the base repository. Hold fields mirror the operator hold state at
	// assignment time for task MCP consumers.
	FromFork   bool   `json:"from_fork,omitempty"`
	HeadRepo   string `json:"head_repo,omitempty"`
	Held       bool   `json:"held,omitempty"`
	HoldReason string `json:"hold_reason,omitempty"`
	// StandbyLane and StandbyTier mark a manually dispatched donated standby
	// task. Empty on ordinary contributor assignments, so older relays and all
	// non-standby work keep the existing envelope byte-for-byte.
	StandbyLane string `json:"standby_lane,omitempty"`
	StandbyTier string `json:"standby_tier,omitempty"`
	// Key, SourceType, ExternalID and URL carry the assigned item's canonical,
	// source-aware identity (kubestellar/hive#4245). Additive and omitempty: a
	// GitHub assignment is byte-for-byte what it was, and Number keeps its
	// meaning for every existing consumer.
	//
	// Key is what the hub keys in-flight work on. Without it two different
	// zero-numbered external items both resolved to "repo#0" and the
	// double-assignment guard treated them as the SAME task — one would block
	// the other, and a completion for one would settle the other.
	Key        string `json:"key,omitempty"`
	SourceType string `json:"source_type,omitempty"`
	ExternalID string `json:"external_id,omitempty"`
	URL        string `json:"url,omitempty"`
	Forge      string `json:"forge,omitempty"`
	Host       string `json:"host,omitempty"`
	ForgeURL   string `json:"forge_url,omitempty"`
	// FixRepo and FixForge name the MANAGED repository the task's fix
	// belongs to when it is not the repository the issue is in
	// (hivecommons/hive#28829): the credential is scoped to FixRepo, on
	// FixForge, while Repo/Number keep naming the issue itself. Additive and
	// omitted on every ordinary task.
	FixRepo  string `json:"fix_repo,omitempty"`
	FixForge string `json:"fix_forge,omitempty"`
	// Labels are the assigned issue's labels as of dispatch. The wrong-base
	// verdict resolver reads them to refuse re-routing a task onto a frozen
	// release line it is not exempt for (hivecommons/hive#26399); the
	// task_assign WSMessage's own Labels field is the wire copy.
	Labels []string `json:"labels,omitempty"`

	// ForgeLogin is the Forgejo user the task credential acts as, carried so a
	// resumed task keeps the per-contributor attribution of its task_assign.
	ForgeLogin string `json:"forge_login,omitempty"`
	// Requirements is the task-side capability requirement set used for
	// contributor routing. Nil means this task carried no explicit requirements.
	Requirements *ContributorTaskRequirements `json:"requirements,omitempty"`
	Complexity   string                       `json:"complexity,omitempty"`
	IssueQuality string                       `json:"issue_quality,omitempty"`
	MCP          *WSTaskMCP                   `json:"mcp,omitempty"`
	// Priority, Mode and FixPRs are set on Kind "fix-pr" tasks
	// (hivecommons/hive#12436; docs/contributor-relay.md): Priority is
	// "interrupt" (push now) or "queued" (handed out at a task boundary); Mode
	// is "spawn" (parallel sub-session), "preempt" (park the primary task) or
	// "boundary"; FixPRs lists the red PRs the task covers (coalesced by cause).
	Priority string    `json:"priority,omitempty"`
	Mode     string    `json:"mode,omitempty"`
	FixPRs   []WSFixPR `json:"fix_prs,omitempty"`
	// BundleKeys are the canonical keys of the bundled children a bundle
	// claim covers (hivecommons/hive#22408): the assignment is on the root,
	// and these children are held by it exactly as the root is, so no other
	// selection offers them while the package is in flight.
	BundleKeys []string `json:"bundle_keys,omitempty"`
	// FinishPR is the draft pull request in Repo this assignment told the
	// worker to finish (unfinishedDraftPromptSection), 0 for fresh work. The
	// completion is credited with it (acceptFinishedDraftPR).
	FinishPR int `json:"finish_pr,omitempty"`
	// EvalID, BaseSHA and ConfigurationHint are set on Kind "eval" tasks
	// (hivecommons/hive#22336, part of the #22316 family). EvalID identifies
	// the evaluation entry (one issue sample shared by every configuration
	// being compared); BaseSHA is the PINNED commit the sandboxed run must
	// start from, so every configuration solves the same tree; Configuration
	// Hint is reserved for a future hint of which configuration this run is
	// (none for now - the relay's own reported model/effort/config keys the
	// result). Additive and omitempty: a non-eval assignment is byte-for-byte
	// unchanged.
	EvalID            string `json:"eval_id,omitempty"`
	BaseSHA           string `json:"base_sha,omitempty"`
	ConfigurationHint string `json:"configuration_hint,omitempty"`
}

type WSTaskMCP struct {
	URL       string `json:"url"`
	Token     string `json:"token"`
	ExpiresAt string `json:"expires_at"`
}

// identityKey returns the canonical identity of the assigned item. It prefers
// the explicit Key and falls back to the GitHub "repo#number" spelling, so a
// task assigned before this field existed — or restored from a persisted
// pre-upgrade record — keys exactly as it always did.
func (t *WSTaskAssign) identityKey() string {
	if t == nil {
		return ""
	}
	if t.Key != "" {
		return t.Key
	}
	return worksource.Ref{Repo: t.Repo, Number: t.Number}.Key()
}

// heldKeys is every work item this assignment holds: the assigned item and,
// for a bundle claim, each bundled child.
func (t *WSTaskAssign) heldKeys() []string {
	key := t.identityKey()
	if key == "" {
		return nil
	}
	return append([]string{key}, t.BundleKeys...)
}

// assignDesc renders one assigned work item for the activity feed:
// "<kind> <canonical identity>: <title>", falling back to the given task id
// when the item has no canonical identity at all (a synthetic pr-review sweep).
//
// THE DEFECT THIS REPLACES (kubestellar/hive#5120): every feed entry derived
// its label from Number. External work items — Linear, Jira — deliberately
// carry Number == 0 and put their identity in Key/ExternalID (#4245), so a
// Linear ticket was announced as "issue acme/team#0: …" on pickup and as a
// bare internal task id on completion: the two entries for the SAME item did
// not match each other, and every zero-numbered item in a repo rendered
// identically. WSTaskAssign's own doc comment records where that exact
// mistake led on the assignment path — two external items colliding as
// "repo#0" in the double-assignment guard — and #4245 fixed it there; the
// display layer kept it.
//
// For GitHub work the output is byte-identical to the old %s#%d rendering,
// because Ref.Key() spells a numbered item "repo#number".
func assignDesc(kind, key, title, fallback string) string {
	if key == "" {
		return fallback
	}
	return fmt.Sprintf("%s %s: %s", kind, key, title)
}

const maxActivityEntries = 50

type ActivityEntry struct {
	Timestamp string `json:"timestamp"`
	Username  string `json:"username"`
	Action    string `json:"action"`
	Role      string `json:"role,omitempty"`
	CLI       string `json:"cli,omitempty"`
	Model     string `json:"model,omitempty"`
	Effort    string `json:"effort,omitempty"`
	// EffortSource is the provenance of Effort (hivecommons/hive#22397):
	// explicit_override, observed, inferred_default or unknown. Omitted
	// entries (older hubs' feeds) read as unknown.
	EffortSource string `json:"effort_source,omitempty"`
	// ModelSource / ResolvedModel: provenance of Model and a router alias's
	// upstream model (hivecommons/hive#23359). ResolvedModelStatus is why
	// the relay's LiteLLM lookup did not resolve the alias
	// (hivecommons/hive#25034).
	ModelSource         string `json:"model_source,omitempty"`
	ResolvedModel       string `json:"resolved_model,omitempty"`
	ResolvedModelSource string `json:"resolved_model_source,omitempty"`
	ResolvedModelStatus string `json:"resolved_model_status,omitempty"`
	// AdvisorModel / AdvisorEffort: the second model that reviewed the work
	// (hivecommons/hive#7760), when the connection reported one.
	AdvisorModel  string `json:"advisor_model,omitempty"`
	AdvisorEffort string `json:"advisor_effort,omitempty"`
	// AdvisorState is "disabled" when the relay explicitly reported the
	// advisor off (hivecommons/hive#21934), "enabled" when on, "used_earlier"
	// when a relay that reports role states sent the model with no state
	// (#21979), else omitted.
	AdvisorState string `json:"advisor_state,omitempty"`
	Task         string `json:"task,omitempty"`
	// Reason is the bounded, scrubbed failure reason carried by "failed"
	// entries, so the feed says why a run failed instead of just that it did,
	// and by "completed" entries whose verdict is not shipped
	// (hivecommons/hive#25715): the hub's reason the run produced no PR.
	// Presence rows use only the two fixed update causes (#29197).
	Reason string `json:"reason,omitempty"`
	// RelayKey identifies a presence row's socket. Replaces is the previous
	// socket's key on a quick return, so a live subscriber can retire the
	// same presence rows as the retained feed.
	RelayKey string `json:"relay_key,omitempty"`
	Replaces string `json:"replaces,omitempty"`
	// Prewalk*: omp prewalk's planner and executor (hivecommons/hive#21253),
	// when the connection reported them.
	PrewalkPlannerModel   string `json:"prewalk_planner_model,omitempty"`
	PrewalkPlannerEffort  string `json:"prewalk_planner_effort,omitempty"`
	PrewalkExecutorModel  string `json:"prewalk_executor_model,omitempty"`
	PrewalkExecutorEffort string `json:"prewalk_executor_effort,omitempty"`
	// PrewalkState mirrors AdvisorState for prewalk. PrewalkPhase is set only
	// on the one "switched model" line booked for a prewalk handoff
	// (hivecommons/hive#21934): "executing", the executor took over.
	PrewalkState string `json:"prewalk_state,omitempty"`
	PrewalkPhase string `json:"prewalk_phase,omitempty"`
	// PRURL / PRRef: the pull request a "completed" run opened
	// (hivecommons/hive#24397), as its canonical https URL and its
	// "owner/repo#N" reference. Set ONLY from the hub's own verified PR, never
	// from the relay's unverified pr_url; omitted on every other entry and on
	// entries retained from older hubs, which render exactly as before.
	PRURL string `json:"pr_url,omitempty"`
	PRRef string `json:"pr_ref,omitempty"`
	// Verdict is the hub's normalized completion verdict on a "completed"
	// entry (hivecommons/hive#25715): shipped, idle, no_work_needed,
	// blocked, needs_decision or wrong_base. Omitted on every other entry and
	// on entries retained from older hubs, which render exactly as before.
	Verdict string `json:"verdict,omitempty"`
	// DurationS is how long a "completed" or "failed" run took, in whole
	// seconds, from its original assignment to the completion or failure
	// frame: the same anchor as the run log's duration_s. An ended fix
	// attempt carries it too, copied from its rework run record
	// (hivecommons/hive#28095). Omitted when the hub does not know when the
	// run started, on every other entry, and on entries retained from older
	// hubs.
	DurationS int `json:"duration_s,omitempty"`
	// FixPush is what came of the push on an ended fix attempt
	// (hivecommons/hive#28095): pushed, not_pushed, refused or unknown. It is
	// the rework run record's fix_push, with that record's empty value
	// spelled out as unknown. It says nothing about CI or a merge. Omitted on
	// every other entry and on entries retained from older hubs.
	FixPush string `json:"fix_push,omitempty"`
}

// activityPRLink canonicalizes a verified PR URL for the activity feed: the
// https URL rebuilt from its parts and its "owner/repo#N" reference. Anything
// that is not an https pull-request URL yields "", "" so the feed never
// carries a link it cannot vouch for the shape of.
func activityPRLink(prURL string) (string, string) {
	u, err := url.Parse(strings.TrimSpace(prURL))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return "", ""
	}
	repo, n := parsePRURL(prURL)
	if repo == "" || n <= 0 {
		return "", ""
	}
	return "https://" + u.Host + "/" + repo + "/pull/" + strconv.Itoa(n), repo + "#" + strconv.Itoa(n)
}

// activityFailureReason scrubs a relay-reported reason for the public activity
// feed and bounds it at maxFailureReasonLen, like the run log. The page
// shortens a long one and shows the rest on request.
func activityFailureReason(reason string) string {
	return truncateFailureReason(scrubPublicText(redactTokens(reason)))
}

// advisorInfo is the optional trailing argument to addActivity: the advisor
// pair a connection reported (hivecommons/hive#7760). Passed as a value so the
// many existing call sites that have no connection at hand stay unchanged.
type advisorInfo struct {
	Model  string
	Effort string
	// State is roleStateEnabled, roleStateDisabled or "" (unknown); see
	// WSMessage.AdvisorState (hivecommons/hive#21934).
	State string
	// Prewalk rides along so every call site that passes c.advisor() also
	// names omp prewalk's two models (hivecommons/hive#21253).
	Prewalk prewalkInfo
	// ModelSource / ResolvedModel ride along so every call site that passes
	// c.advisor() also records the model's provenance (#23359).
	// ResolvedModelStatus rides with them (#25034).
	ModelSource         string
	ResolvedModel       string
	ResolvedModelSource string
	ResolvedModelStatus string
}

// prewalkInfo is omp prewalk's planner and executor, each with its effort
// (hivecommons/hive#21253). The zero value means "no prewalk".
type prewalkInfo struct {
	PlannerModel   string
	PlannerEffort  string
	ExecutorModel  string
	ExecutorEffort string
	// State is roleStateEnabled, roleStateDisabled or "" (unknown), see
	// WSMessage.PrewalkState. Phase is where the held task is in the prewalk
	// (prewalkPhasePlanning / prewalkPhaseExecuting), "" with no task or no
	// observation yet (hivecommons/hive#21934).
	State string
	Phase string
}

// Explicit role states a relay reports for prewalk and the advisor
// (hivecommons/hive#21934). "" is unknown: an older relay that never said.
const (
	roleStateEnabled  = "enabled"
	roleStateDisabled = "disabled"
	// roleStateUsedEarlier is hub-side only (hivecommons/hive#21979): a
	// relay that reports role states (#21934) sent an advisor model with no
	// advisor_state, which it does for an advisor that answered earlier in
	// this run but is off now. The model stays for the run's attribution; the
	// advisor is not shown as currently enabled. A relay that predates #21934
	// never sends a state, so its stateless model stays enabled.
	// normalizeRoleState never yields it.
	roleStateUsedEarlier = "used_earlier"
)

// Prewalk phases of the task a connection holds (hivecommons/hive#21934).
const (
	prewalkPhasePlanning  = "planning"
	prewalkPhaseExecuting = "executing"
)

// normalizeRoleState maps a relay's role state onto roleStateEnabled,
// roleStateDisabled or "" (unknown). Anything unrecognized is unknown, so a
// typo can never clear a role.
func normalizeRoleState(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case roleStateEnabled:
		return roleStateEnabled
	case roleStateDisabled:
		return roleStateDisabled
	}
	return ""
}

// prewalkFromMessage sanitizes the relay's prewalk report exactly like the
// advisor pair (client text that lands in fleet polls and the public feed).
// The pair is kept only when both models are present. An explicit
// "disabled" drops any pair sent with it; a pair with no state is enabled,
// which is what every relay before #21934 meant by sending it.
func prewalkFromMessage(msg WSMessage) prewalkInfo {
	state := normalizeRoleState(msg.PrewalkState)
	if state == roleStateDisabled {
		return prewalkInfo{State: roleStateDisabled}
	}
	p := prewalkInfo{
		PlannerModel:   sanitizeCapabilityField(sanitizeString(msg.PrewalkPlannerModel)),
		PlannerEffort:  sanitizeCapabilityField(sanitizeString(msg.PrewalkPlannerReasoningEffort)),
		ExecutorModel:  sanitizeCapabilityField(sanitizeString(msg.PrewalkExecutorModel)),
		ExecutorEffort: sanitizeCapabilityField(sanitizeString(msg.PrewalkExecutorReasoningEffort)),
		State:          roleStateEnabled,
	}
	if p.PlannerModel == "" || p.ExecutorModel == "" {
		return prewalkInfo{State: state}
	}
	return p
}

// reportsRoleStates reports whether msg carries an explicit prewalk_state or
// advisor_state (#21934), i.e. came from a relay that knows about them.
func reportsRoleStates(msg WSMessage) bool {
	return normalizeRoleState(msg.PrewalkState) != "" || normalizeRoleState(msg.AdvisorState) != ""
}

// modelStateUnknown is the model_state a relay sends when it knows it has no
// model to report (hivecommons/hive#23090).
const modelStateUnknown = "unknown"

// reportsModelUnknown reports whether msg explicitly says the running model is
// unknown: model_state "unknown" and no model. A frame that only omits the
// model keeps the last one, as it always has.
func reportsModelUnknown(msg WSMessage) bool {
	return msg.Model == "" && msg.ModelState == modelStateUnknown
}

// forgetModelLocked drops the running model from the connection and its
// profile mirror after a relay reported it unknown, so the fleet card and the
// run records say unknown rather than the last model received. The caller
// holds c.mu.
func (c *ContributorConnection) forgetModelLocked() {
	c.model = ""
	if c.profile != nil {
		c.profile.Model = ""
	}
}

// advisorFromMessage is advisorFromReport for a single frame: the frame
// itself says whether its relay reports role states.
func advisorFromMessage(msg WSMessage) advisorInfo {
	return advisorFromReport(msg, reportsRoleStates(msg))
}

// advisorFromReport is prewalkFromMessage for the advisor pair (#7760,
// #21934): sanitized, an explicit "disabled" carries no model. A model with
// no state from a relay that reports role states (roleStates) is used
// earlier in the run but off now (#21979): that relay leaves advisor_state
// out exactly when it cannot claim the advisor is still on. From a relay
// that predates #21934 the same report is enabled, as it always meant.
func advisorFromReport(msg WSMessage, roleStates bool) advisorInfo {
	state := normalizeRoleState(msg.AdvisorState)
	if state == roleStateDisabled {
		return advisorInfo{State: roleStateDisabled}
	}
	a := advisorInfo{
		Model:  sanitizeCapabilityField(sanitizeString(msg.AdvisorModel)),
		Effort: sanitizeCapabilityField(sanitizeString(msg.AdvisorReasoningEffort)),
		State:  state,
	}
	switch {
	case a.Model == "":
		a.Effort = ""
	case a.State == roleStateEnabled:
	case roleStates:
		a.State = roleStateUsedEarlier
	default:
		a.State = roleStateEnabled
	}
	return a
}

// paired reports whether both prewalk models are known.
func (p prewalkInfo) paired() bool {
	return p.State != roleStateDisabled && p.PlannerModel != "" && p.ExecutorModel != ""
}

// phaseFor names the prewalk role model plays: planning for the planner,
// executing for the executor, "" for any other model, or when the two roles
// share one model and the running model cannot tell them apart.
func (p prewalkInfo) phaseFor(model string) string {
	if !p.paired() || model == "" || p.PlannerModel == p.ExecutorModel {
		return ""
	}
	switch model {
	case p.PlannerModel:
		return prewalkPhasePlanning
	case p.ExecutorModel:
		return prewalkPhaseExecuting
	}
	return ""
}

// roleEffort is the effort of the prewalk role model plays, "" when model
// plays none (#21934): each role keeps its own effort, so the planner's
// effort never follows the handoff onto the executor.
func (p prewalkInfo) roleEffort(model string) string {
	switch p.phaseFor(model) {
	case prewalkPhasePlanning:
		return p.PlannerEffort
	case prewalkPhaseExecuting:
		return p.ExecutorEffort
	}
	return ""
}

// applyPrewalkReport folds one relay prewalk report into the connection
// (#21934). An explicit off clears the pair; a full pair replaces it and keeps
// the observed phase while the pair is unchanged; a bare "enabled" or an
// unknown report with no pair changes nothing but the state.
func (c *ContributorConnection) applyPrewalkReport(pw prewalkInfo) {
	switch {
	case pw.State == roleStateDisabled:
		c.prewalk = prewalkInfo{State: roleStateDisabled}
	case pw.paired():
		if pw.PlannerModel == c.prewalk.PlannerModel && pw.ExecutorModel == c.prewalk.ExecutorModel {
			pw.Phase = c.prewalk.Phase
		}
		c.prewalk = pw
	case pw.State == roleStateEnabled:
		c.prewalk.State = roleStateEnabled
	}
}

// applyAdvisorReport is applyPrewalkReport for the advisor (#7760, #21934).
// An explicit off clears the connection's advisor AND the one remembered on
// the profile, so a reconnect cannot bring back a stale advisor; a reported
// model replaces both, with the state advisorFromReport gave it (enabled, or
// used earlier but off now: #21979); an unknown report with no model changes
// nothing.
func (c *ContributorConnection) applyAdvisorReport(adv advisorInfo) {
	switch {
	case adv.State == roleStateDisabled:
		c.advisorModel, c.advisorEffort, c.advisorState = "", "", roleStateDisabled
	case adv.Model != "":
		c.advisorModel, c.advisorEffort, c.advisorState = adv.Model, adv.Effort, adv.State
	case adv.State == roleStateEnabled:
		c.advisorState = roleStateEnabled
		return
	default:
		return
	}
	if c.profile != nil {
		c.profile.AdvisorModel, c.profile.AdvisorEffort = c.advisorModel, c.advisorEffort
	}
}

// maxPrewalkHandoffs bounds ContributeWSHub.prewalkHandoffs. Only tasks in
// flight need an entry, so starting over past the bound costs at most one
// extra handoff line for a task still running across it.
const maxPrewalkHandoffs = 4096

// prewalkHandoffSeen reports whether taskID's prewalk handoff was observed.
func (h *ContributeWSHub) prewalkHandoffSeen(taskID string) bool {
	if h == nil || taskID == "" {
		return false
	}
	h.prewalkHandoffMu.Lock()
	defer h.prewalkHandoffMu.Unlock()
	_, ok := h.prewalkHandoffs[taskID]
	return ok
}

// markPrewalkHandoff records taskID's handoff and reports whether this call
// was the first to do so, so exactly one caller books the Live Activity line.
func (h *ContributeWSHub) markPrewalkHandoff(taskID string) bool {
	if h == nil || taskID == "" {
		return false
	}
	h.prewalkHandoffMu.Lock()
	defer h.prewalkHandoffMu.Unlock()
	if _, ok := h.prewalkHandoffs[taskID]; ok {
		return false
	}
	if h.prewalkHandoffs == nil || len(h.prewalkHandoffs) >= maxPrewalkHandoffs {
		h.prewalkHandoffs = map[string]struct{}{}
	}
	h.prewalkHandoffs[taskID] = struct{}{}
	return true
}

// advisor returns the connection's advisor pair for addActivity. Reads the two
// fields without contributor.mu, exactly as the call sites already read
// c.model and c.reasoningEffort next to it.
func (c *ContributorConnection) advisor() advisorInfo {
	if c == nil {
		return advisorInfo{}
	}
	// The phase belongs only on the handoff line; every other line would
	// otherwise carry the previous task's phase.
	pw := c.prewalk
	pw.Phase = ""
	return advisorInfo{Model: c.advisorModel, Effort: c.advisorEffort, State: c.advisorState, Prewalk: pw, ModelSource: c.modelSource, ResolvedModel: c.resolvedModel, ResolvedModelSource: c.resolvedModelSource, ResolvedModelStatus: c.resolvedModelStatus}
}

// modelSourceInfo carries only the model's provenance (hivecommons/hive#23794)
// for feed lines that name the model but not the assisting roles, so a router
// alias or an unknown-source model is never rendered as a concrete model.
func (c *ContributorConnection) modelSourceInfo() advisorInfo {
	if c == nil {
		return advisorInfo{}
	}
	return advisorInfo{ModelSource: c.modelSource, ResolvedModel: c.resolvedModel, ResolvedModelSource: c.resolvedModelSource, ResolvedModelStatus: c.resolvedModelStatus}
}

type ContributeWSHub struct {
	// workSigns is the no-evidence rule's memory of the last sign of work per
	// claim (claims_evidence.go; after a failed forge read it holds that
	// function's synthetic retry timestamp instead, which is not a sign and
	// can lie in the future); itemActivity overrides the forge read in
	// tests, nil means deps.GHClient.
	workSignsMu sync.Mutex
	workSigns   map[string]time.Time
	// workSeen is the newest sign of work the forge really showed per claim,
	// for the tracker row (stage_tracker_claim_progress.go): never the retry
	// timestamp workSigns may hold. workLooked is when the hive last read
	// the issue for one. Both guarded by workSignsMu.
	workSeen   map[string]claimWorkSeen
	workLooked map[string]time.Time
	// workPRBehind is until when a person's claim is kept for the claimant's
	// open pull request that no ledger records as covering the issue
	// (personOpenPullRequest). Guarded by workSignsMu.
	workPRBehind map[string]time.Time
	itemActivity func(ctx context.Context, repo string, number int, since time.Time) ([]ghpkg.IssueEvent, error)
	// personClaimWithdraw overrides the forge half of a person's released
	// claim (github.Client.WithdrawPersonClaim) in tests.
	personClaimWithdraw func(ctx context.Context, repo string, number int, login string, claimedAt time.Time, comment bool) error
	// idleDraftHook replaces readDraftActivity's GitHub reads of a claimant's
	// draft pull request; a test hook.
	idleDraftHook func(ctx context.Context, repo string, number int, login string, since time.Time) (draftActivity, error)
	// workQuestions is what the hive asked quiet workers (work_question.go).
	workQuestions workQuestionState

	// verdictDisproofs memoizes recordedVerdictDisproved's forge read, and
	// verdictDisproofRead replaces that read in tests (nil in production).
	// hivecommons/hive#26207.
	verdictDisproofs    verdictDisproofMemo
	verdictDisproofRead func(repoFull string, number int, claim ghpkg.IssueClaim) bool
	connections         map[string]*ContributorConnection
	mu                  sync.RWMutex
	// releasedClaims remembers contributor claims that were released on
	// purpose (a person's DELETE /api/claims, a takeover, a lease end), keyed
	// by releasedClaimKey, so a progress renewal does not re-record a claim
	// someone dropped as if it had only lapsed (hivecommons/hive#22701).
	releasedClaimsMu sync.Mutex
	releasedClaims   map[string]releasedClaim
	// consoleTasks remembers which tasks were assigned to which contributor
	// identity, so console diagnostics keep only a task association the
	// connection owns (hivecommons/hive#22607). consoleStoreHook replaces
	// the server's console diagnostics store; a test hook.
	consoleTasks     consoleTaskLedger
	consoleStoreHook func() *consolediag.Store
	// evalQueue is the operator eval queue (hivecommons/hive#22339;
	// contribute_eval.go), loaded from evalQueueFile on first use.
	// evalSelectProduction is a test hook standing in for selectTask in
	// selectTaskOrEval; nil means selectTask.
	evalQueue            *evalQueue
	evalQueueOnce        sync.Once
	evalQueueFile        string
	evalSelectProduction func(*ContributorConnection) *WSMessage
	// evalBaseResolver is a test hook for the base-commit lookup; nil means
	// the read-only GitHub resolver.
	evalBaseResolver evalBaseResolver
	// clankerReviewOffers are the live owner-assigned ClankeR review offers
	// (hivecommons/hive#25133; contribute_clanker_review.go), and
	// clankerReviewSkips the PR heads a login failed to review recently.
	clankerReviewMu     sync.Mutex
	clankerReviewOffers map[string]clankerReviewOffer // by TaskID
	clankerReviewSkips  map[string]time.Time          // login|repo#number@head -> until
	// clankerReviewRefusals are the logins whose relay reported its review
	// backend cannot sign in (hivecommons/hive#28572): keyed by lowercase
	// login, holding why and for how long the hub offers it no review. The
	// relay declines every further review for the same reason, so the hub
	// stops handing them out instead of booking and freeing a claim per ask.
	clankerReviewRefusals map[string]clankerReviewRefusal // lowercase login -> why and until
	// clankerReviewQueue, clankerReviewSubmit and clankerReviewRun are test
	// hooks: the review queue (nil means reviewQueueSnapshot), the verdict
	// submission (nil means GHClient.SubmitExternalVerdict) and how the
	// submission runs (nil means its own goroutine).
	clankerReviewQueue  func(time.Time) ([]ghpkg.ReviewQueueEntry, error)
	clankerReviewSubmit func(context.Context, ghpkg.ExternalVerdictRequest) (ghpkg.ExternalVerdictResult, error)
	clankerReviewRun    func(func())
	// prOpenGrants records the pull-request open permission (hivecommons/hive
	// #26375; contribute_pr_open_permission.go): per issue, the one session
	// the hive granted the open to. Keyed by the claims key "owner/repo#N",
	// bounded by the claim TTL. prOpenGrantMu is a leaf lock: never taken
	// while holding another hub lock, and no other hub lock is taken under it.
	prOpenGrantMu sync.Mutex
	prOpenGrants  map[string]prOpenGrant
	// issueAssignments is the session each issue was last given to within
	// pushedBranchLookback (contribute_failure_report.go), keyed like
	// prOpenGrants. issueAssignmentMu is a leaf lock too.
	issueAssignmentMu sync.Mutex
	issueAssignments  map[string]issueAssignment
	// fixSched is the red-PR fix scheduler behind stage 072 — per-contributor
	// FIFO, per-relay-connection slot budget (hivecommons/hive#12436,
	// hivecommons/hive#25905; contribute_fixqueue.go). fixOwners maps a
	// lower-cased username to the PR keys in their queue so Resolve can find
	// the owner without a GitHub call. fixDispatched is a test hook.
	fixQueueMu    sync.Mutex
	fixSched      *fixqueue.Scheduler
	fixOwners     map[string]map[string]bool
	fixDispatched func(*ContributorConnection, WSMessage)
	// fixSending holds the IDs of fix-pr dispatches popped from fixSched
	// whose sendFixTask has not returned: it may read the PR from GitHub
	// before the connection records the dispatch. releaseOrphanedFixes
	// never releases one (hivecommons/hive#24085). fixSendMu guards it and
	// is held across the pop that books a dispatch (bookFixDispatch), so no
	// reader sees a dispatch booked but not yet marked. Lock order:
	// fixSendMu, then the scheduler; nothing else is taken under it.
	fixSendMu  sync.Mutex
	fixSending map[string]bool
	// fixRecords holds the IDs of the fix tasks this hub booked and wrote to
	// disk (contribute_fix_restart.go). One that is here and not in flight
	// ended here, and is never restored. fixRecordsMu guards it; nothing
	// else is taken under it.
	fixRecordsMu sync.Mutex
	fixRecords   map[string]bool
	// fixRecordsRead is the last read of the task files, for the readers that
	// may reuse it (earlierHubFixTasks). fixHandoverOver is set once their
	// window after boot is past.
	fixRecordsRead   []fixTaskRecord
	fixRecordsReadAt time.Time
	fixHandoverOver  atomic.Bool
	// fixDispatchMu serializes a whole fix dispatch pass — reading the target
	// connection's held count, previewing, booking and sending — because that
	// count is derived, not authoritative: a dispatch occupies its
	// connection's slots only once sendFixTaskFor records it there, so two
	// concurrent passes aimed at one relay (a nudge, a refill, the relay's own
	// `ready`) could both read an empty slot set and book two fix tasks for
	// one connection's capacity (hivecommons/hive#25905). The send stays
	// inside the lock so the next pass sees the task the last one booked. It
	// is the outermost fix lock: c.mu, fixSendMu, fixQueueMu, h.mu.RLock
	// (heldFixTaskIDs walks h.connections) and the scheduler are taken under
	// it, never it under them.
	fixDispatchMu sync.Mutex
	// directionRequests is the recorded author-direction store
	// requeueDirectedWork reads. Nil means the process-wide
	// review.DefaultHumanChangeRequests(); a test hook.
	directionRequests func() review.HumanChangeRequestStore
	// prOpenFn overrides the forge-cache lookup the fleet snapshot uses to
	// drop merged/closed PRs from a contributor's rework; a test hook.
	prOpenFn func(repo string, number int) (open, known bool)
	// reworkPRCache caches bounded live PR open/closed checks when neither
	// openPRIndex nor the forge cache knows whether a stage-072 PR is still
	// open (hivecommons/hive#23893). Guarded by reworkPRCacheMu.
	reworkPRCacheMu sync.Mutex
	reworkPRCache   map[string]reworkPRCacheEntry
	// prLookupFn overrides the live GitHub PR open-state lookup; a test hook.
	prLookupFn func(ctx context.Context, repo string, number int) (open, known bool)
	// fixFailedSig is closed (and replaced) whenever a relay reports a
	// fix-pr task failed, waking a Nudge that is waiting to learn whether its
	// dispatch was refused (hivecommons/hive#14668). fixAckGrace overrides
	// that wait (zero = fixTaskAckGrace); a test hook.
	// fixWaiters counts those Nudges; fixFailures (task id → relay reason)
	// is kept only while one waits.
	fixFailedSig chan struct{}
	fixWaiters   int
	fixFailures  map[string]string
	fixAckGrace  time.Duration
	// fixRetryAfter replaces time.AfterFunc for the re-dispatch of a fix the
	// relay handed back unstarted (retryReturnedFixAfter); a test hook.
	fixRetryAfter func(time.Duration, func())
	// fixPRStateHook replaces fixPRStateOf's GitHub read of a queued PR's
	// state (open, merged, closed); a test hook.
	fixPRStateHook func(ctx context.Context, repo string, number int) (fixPRState, string, error)
	// fixPushAccessHook replaces fixPushAccessFor's GitHub reads (PR facts
	// and repository permission) with a direct answer; a test hook.
	fixPushAccessHook func(login, repo string, number int) fixAccess
	// unfinishedDraftHook replaces readUnfinishedDraftFacts's GitHub read of
	// the draft pull request that covers an issue; a test hook.
	unfinishedDraftHook func(ctx context.Context, repo string, number int) (unfinishedDraftFacts, error)
	// fixPushFacts caches the PR facts fixPushAccessFor reads (author, head
	// repository, maintainer_can_modify) by repo#number, and fixPushLevels
	// the write-permission answer by repository and login
	// (hivecommons/hive#25016), each for fixPushAccessCacheTTL. Errors are
	// never cached. Each map has its own mutex; fixNoPusher reads them
	// without touching GitHub.
	fixPushFactsMu  sync.Mutex
	fixPushFacts    map[string]fixPushFactsEntry
	fixPushLevelsMu sync.Mutex
	fixPushLevels   map[string]fixPushLevelEntry
	// forkArchived is the archived-fork state — the fork push-target cache,
	// the release-comment dedup set and its detached-post tracker
	// (hivecommons/hive#28935, contribute_push_target.go).
	forkArchived forkArchivedState
	// forkRepoReaderHook replaces the forge read of a contributor's fork; a
	// test hook.
	forkRepoReaderHook forge.RepoReader
	// fixPushKeys holds the push keys the hub lent to fix-pr tasks, by
	// task id (hivecommons/hive#25022). An entry lives exactly as long as
	// its dispatch is in flight; endFixPushKey revokes its keys. It is on
	// the hub, not the connection, because a fix task can outlive its
	// socket.
	fixPushKeysMu sync.Mutex
	fixPushKeys   map[string]*fixPushKey
	// fixPushMintHook and fixPushRevokeHook answer instead of GitHub when a
	// lent push key is minted or revoked; test hooks.
	fixPushMintHook   func(tier, repo string) (string, error)
	fixPushRevokeHook func(token string) error
	// fixPushRevokes tracks background key revokes, so tests can wait.
	fixPushRevokes sync.WaitGroup
	// fixPushCheckHook replaces fixPushFromGitHub's GitHub read of whether a
	// rework run pushed (fix_push_check.go, #25017); a test hook.
	fixPushCheckHook func(login string, prs []WSFixPR, dispatchedAt time.Time) (string, bool)
	// fixPushChecks counts rework records still waiting on their GitHub push
	// check (recordFixTaskRunAfterPushCheck).
	fixPushChecks sync.WaitGroup
	// fixPRReadHook replaces fixReasonStale's GitHub read of a queued PR;
	// a test hook.
	fixPRReadHook func(ctx context.Context, repo string, number int) (*gh.PullRequest, error)
	// fixCarriedHook replaces fixCarriedIn's stacked-PR lookup; a test hook.
	fixCarriedHook func(repo string, number int, head string) (int, bool)
	// archivedRepos holds repositories a PR read found archived;
	// archivedLogged the ones whose contributor-work skip was logged
	// (contribute_archived.go, hivecommons/hive#24291). Guarded by
	// archivedMu. repoArchivedHook replaces repoArchived; a test hook.
	archivedMu       sync.Mutex
	archivedRepos    map[string]bool
	archivedLogged   map[string]bool
	repoArchivedHook func(repo string) bool
	// stageStore is the stage-label memory the fleet view reads "PRs returned
	// to this contributor" from (hivecommons/hive#12502). Nil means the
	// process-wide stagelabels.Shared(); tests inject an in-memory store.
	stageStore *stagelabels.Store
	// reworkOffers is the open rework call per item key (claims_rework.go), and
	// reworkUnclaimed counts the claims this rule has released since start.
	// Guarded by reworkMu.
	reworkOffers    map[string]*reworkOfferState
	reworkUpkeep    map[string]int // claim key -> in-flight hub-initiated writes (see withoutReworkAcceptance)
	reworkUnclaimed int
	reworkMu        sync.Mutex
	// claimCommenter is the forge seam issue claims are posted through
	// (hivecommons/hive#8380). Nil means "use the wired GitHub client"; tests
	// inject a recorder. See contribute_claims.go.
	claimCommenter planIssueCommenter
	// unmintableRepos maps "owner/repo" to the instant its post-mint-failure
	// exclusion lapses (#7869); guarded by its own mutex because it is consulted
	// inside selectTask's candidate scan, which runs under selectMu, and written
	// after the unlock.
	unmintableRepos map[string]time.Time
	unmintableMu    sync.Mutex
	// assignGate is the live issue read selectTask runs on its chosen
	// candidate before anything is leased, claimed or minted (the
	// hold-on-assign incident). Nil means "use the wired GitHub client";
	// tests inject a fake. See contribute_assign_gate.go.
	assignGate func(ctx context.Context, repo string, number int) (ghpkg.IssueAssignGate, error)
	// assignBlocked maps an item key to its live-gate refusal and the instant
	// it lapses, so a held issue the cached snapshot still lists costs one
	// forge read per assignGateBlockedTTL, not one per selection — and so the
	// ready queue can withhold it with the gate's own reason instead of
	// advertising it as ready (hivecommons/hive#23488). Guarded by
	// assignBlockedMu.
	assignBlocked   map[string]assignBlockedEntry
	assignBlockedMu sync.Mutex
	// forgejoVerified maps a verified credential (repo, audience, login) to
	// when its check lapses; guarded by forgejoVerifiedMu.
	forgejoVerified   map[string]time.Time
	forgejoVerifiedMu sync.Mutex
	logger            *slog.Logger
	// authFails folds missing/invalid token failures into a rate-limited
	// summary log (hivecommons/hive#24132).
	authFails authFailTracker
	// relayRejects folds repeated model and effort refusals into one
	// relay_rejected audit row per window (hivecommons/hive#24183).
	relayRejects relayRejectTracker
	seq          int
	// admissionSkipLogged maps an item key to the last admission refusal
	// selectTask logged for it, so an unchanged refusal is logged once rather
	// than on every pass. Its own mutex for the same reason as unmintableMu.
	// See contribute_admission_log.go.
	admissionSkipLogged map[string]string
	admissionSkipMu     sync.Mutex
	// fixRepoNoted is the set of item keys a fix-repository withholding note
	// has been posted for, so the one-shot issue note (contribute_select.go's
	// fix-repository block, #28829) is delivered once per item rather than on
	// every selection pass — keyed on the item alone, never on the reason,
	// which embeds issue-body text (review on hivecommons/hive#28886). Its
	// own mutex for the same reason as admissionSkipMu.
	fixRepoNoted   map[string]struct{}
	fixRepoNotedMu sync.Mutex
	// taskGen is the monotonically increasing source of assignment GENERATION tokens
	// (kubestellar/hive#2568, the Gate). nextTaskGen() hands out a fresh value for
	// every assignment and every release, so a generation is never reused across the
	// life of the hub — a stale worker's old generation can never coincidentally match
	// a later assignment's. It is an atomic counter (NOT guarded by mu) precisely so
	// nextTaskGen() can be called from paths that ALREADY hold h.mu (e.g.
	// RequeueContributorTask and reclaimExpiredLeases iterate connections under
	// h.mu.RLock): a mu-guarded counter would deadlock (RLock-then-Lock on the same
	// RWMutex). Lock-free is also what the -race coverage job wants — see the standing
	// "never re-lock m.mu from a path that holds it" rule.
	taskGen atomic.Uint64
	// decisions is the bounded per-contributor record of the hub's OWN
	// decisions — the refusals, fences and ignored reports that until #7330
	// existed only as slog lines on the hub's stdout. Its own mutex, never
	// h.mu: it is written from the connection goroutines and read from an HTTP
	// handler, and a diagnostic must not share a lock graph with the routing it
	// observes. See hub_decisions.go; zero value is ready.
	decisions hubDecisionLog
	// pendingConns counts sockets that have been upgraded but have not yet
	// authenticated (audit F9). h.connections only gains an entry AFTER auth
	// succeeds, so capping on that map alone left the pre-auth window — a full
	// wsAuthTimeout per socket — completely unbounded. Atomic rather than
	// mu-guarded to match taskGen's reasoning above: it is touched from the
	// upgrade path and from deferred cleanup, and must never contend with or
	// re-enter h.mu.
	pendingConns atomic.Int64
	// draining is set when DrainForShutdown starts and never cleared: the
	// process is exiting (hivecommons/hive#24088). From then on HandleWS
	// refuses new upgrades and a handshake already in flight is refused at
	// registration, so a relay that reconnects into this pod while the Service
	// still routes to it retries instead of attaching to a hub that is about to
	// drop it again without a close frame. Atomic so the upgrade path reads it
	// without h.mu; registration reads it under h.mu (see handleAuthResponse).
	draining atomic.Bool
	// lastRelayConnectNanos is when a relay last completed authentication;
	// the relay_audit_coverage posture check reads it.
	lastRelayConnectNanos atomic.Int64
	// handlers tracks live HandleWS invocations so a caller (in practice:
	// tests) can wait for hijacked websocket handlers to fully unwind.
	// httptest's Server.Close does not wait for hijacked connections, so a
	// handler's deferred bookkeeping — the disconnect-abandonment task-run
	// append, decision-ring writes — can land AFTER a test returns, racing
	// t.TempDir() removal ("directory not empty") and any restored globals.
	handlers   sync.WaitGroup
	activityMu sync.RWMutex
	activity   []ActivityEntry
	// prewalkHandoffs holds the task ids whose prewalk handoff has been
	// observed and booked (hivecommons/hive#21934). It lives on the hub, not
	// the connection, so a reconnect that resumes the task neither books the
	// handoff a second time nor lets a launch-time model report make the
	// planner the running model again. Bounded by maxPrewalkHandoffs.
	prewalkHandoffMu sync.Mutex
	prewalkHandoffs  map[string]struct{}
	// activitySaveMu serializes saveActivity end to end (snapshot, temp write,
	// rename). addActivity persists on a fresh goroutine per entry, so a burst of
	// joins/leaves used to run several saves at once; without this lock they
	// shared one temp file, the first rename consumed it and the rest failed with
	// ENOENT (hivecommons/hive#21138), and a save holding an older snapshot could
	// commit after a newer one. Taking the snapshot under this lock means the
	// last save to commit always carries the newest feed.
	activitySaveMu sync.Mutex
	// absorbedReconnects counts flaps collapsed by absorbReconnectFlapLocked
	// (kubestellar/hive#5151), so a contributor bouncing stays countable after its
	// feed rows stop being written. Guarded by activityMu alongside activity itself.
	absorbedReconnects int
	server             *Server
	completedTasks     map[string]time.Time
	// completedTaskCooldown holds a per-task override for how long, from the
	// completion time in completedTasks, the issue stays in cooldown. It is
	// populated by markTaskCompleted based on whether a PR was reported. When a
	// key is absent (e.g. tasks restored from an older on-disk format, or set
	// directly by tests) isTaskInCooldown falls back to the full
	// completedTaskCooldownHours, preserving the original conservative default.
	completedTaskCooldown map[string]time.Duration
	// completedTaskPRURL records the PR URL reported for a completed task, kept
	// for stats/audit and to feed #2356 duplicate detection (a known PR URL per
	// issue). Empty means the completion reported no PR.
	completedTaskPRURL map[string]string
	// failedTasks records, per "repo#number", the time of the most recent
	// task_failed. It backs the SHORT failure cooldown (failedTaskCooldownMinutes)
	// that breaks the queue livelock in #2435: without it a just-failed issue is
	// immediately re-admissible and, sitting at the same position in the same
	// deterministic scan, is handed straight back out ahead of every other
	// admissible issue. Kept separate from completedTasks so a failure never masks
	// as a completion in stats/audit. Guarded by completedMu (shared with the
	// completed-task ledger — they are read/written from the same paths).
	failedTasks map[string]time.Time
	// consecutiveFailures counts back-to-back task_failed reports per
	// "repo#number", reset to zero on completion. Once it reaches
	// consecutiveFailureQuarantineThreshold the issue is QUARANTINED for the
	// longer quarantineCooldownHours window (#2435 remedy 2): this distinguishes
	// "flaky once" from "nobody can do this", which a flat short cooldown cannot.
	// A permanent failure (msg.Permanent) counts as permanentFailureWeight toward
	// the threshold. Guarded by completedMu.
	consecutiveFailures map[string]int
	// reclaimCooldowns records, per contributor identity (identityOf) and
	// item key, when that contributor last released the item without
	// shipping (hivecommons/hive#13093). selectTask refuses to hand the
	// same item back to the same contributor for
	// ClaimsConfig.EffectiveReclaimCooldown, whatever the global per-issue
	// failure cooldown says: the latter is deliberately short so OTHER
	// contributors can retry at once. In-memory only — a hub restart
	// forgives it, which is the right default for an environment fault.
	// Guarded by completedMu.
	reclaimCooldowns map[string]time.Time
	// noPRStreaks counts CONSECUTIVE no-PR completions per "repo#number"
	// (kubestellar/hive#3980). Each one doubles the next no-PR cooldown
	// (advanceNoPRStreakLocked), so an issue that keeps "completing" with
	// nothing to ship — e.g. the #2547 shape, where the shippable parts
	// merged and the rest is maintainer-gated but the issue stays open —
	// backs off geometrically instead of burning a full contributor task
	// cycle every completedNoPRCooldownHours forever. Deliberately a
	// SEPARATE map from completedTasks: the loop's signature is precisely
	// that the completion entry EXPIRES (and is swept) before the next
	// dispatch, so the streak must survive that sweep. Reset by a completion
	// that ships a verified PR, or by noPRStreakResetAfter of quiet. Guarded
	// by completedMu.
	noPRStreaks map[string]noPRStreakRecord
	// noWorkVerdicts records, per "repo#number", the most recent
	// contributor-reported no_work_needed completion verdict (#3987): the agent
	// affirmatively determined the issue has nothing shippable (the #2547
	// shape — shippable parts merged, remainder maintainer-gated, no open PR
	// left to claim it, so no claim of any kind survives the next rescan).
	// While a verdict is live the issue is withheld from the contribute OFFER
	// pool (selectTask + ReadyQueue) for the long with-PR-cooldown window
	// instead of cycling on the short no-PR ladder forever.
	//
	// Invalidation beats suppression: the verdict is VOID the moment the issue
	// shows activity newer than the verdict (issue updated_at > RecordedAt),
	// so a genuinely reopened issue — the maintainer answered, new commits or
	// comments landed — is offered again immediately. When the issue's
	// updated_at is unknown, the check fails OPEN (no suppression). The
	// verdict is contributor-reported (weak evidence): it only ever suppresses
	// offers — it never closes issues, never feeds trust/promotion, and never
	// gates the hive agent pipeline. SEPARATE map from completedTasks for the
	// same reason noPRStreaks is: the loop's signature is the completion entry
	// EXPIRING before the next dispatch, so this must survive that sweep.
	// Guarded by completedMu; persisted in the same PVC-backed ledger dir as
	// the cooldowns so a pod restart does not forget the verdict.
	noWorkVerdicts map[string]noWorkVerdictRecord
	// idleCompletions records, per work item, the reason of the latest
	// no-PR idle completion (contribute_idle_completions.go): why the last
	// relay dropped the issue. Explanation only — it never withholds an
	// issue. Guarded by completedMu and persisted beside the no-PR streaks.
	idleCompletions     map[string]idleCompletionRecord
	idleCompletionsFile string
	// authorReplyReleases records, per work item, the last question comment
	// whose answer by the issue's author ended a no-PR completion cooldown
	// early (contribute_author_reply.go), so one question earns at most one
	// release, across restarts too. authorReplyChecked is the in-memory
	// read memo that keeps the sweep to one comments read per issue per new
	// activity. Both guarded by completedMu; only the first is persisted,
	// beside the no-PR streaks. authorReplyComments is the comments-read
	// seam; nil means deps.GHClient.IssueCommentsSince.
	authorReplyReleases     map[string]authorReplyReleaseRecord
	authorReplyReleasesFile string
	authorReplyChecked      map[string]authorReplyCheck
	authorReplyComments     func(ctx context.Context, repo string, number int, since time.Time) ([]ghpkg.IssueCommentEntry, error)
	standbyReconcileCancel  context.CancelFunc
	standbyReconcileDone    chan struct{}
	standbyOutcomes         []standbyOutcomeRecord
	activityFilePath        string
	completedTasksFile      string
	failedTasksFile         string
	noPRStreaksFile         string
	// unverifiedAlreadyDoneCleanups records, per work item, the label removal
	// or comment an unverified already-done verdict could not finish because
	// GitHub failed, for the retry pass to finish later
	// (contribute_already_done_cleanup.go). Guarded by completedMu and
	// persisted beside the no-PR streaks.
	unverifiedAlreadyDoneCleanups     map[string]unverifiedAlreadyDoneCleanup
	unverifiedAlreadyDoneCleanupsFile string
	// taskLeasesFile is where the server-issued lease registry is persisted so it
	// survives a hub restart (#5681). Overridable per hub for tests, like the
	// sibling ledgers.
	taskLeasesFile  string
	turnEnvelopeDir string
	taskRunLogFile  string
	// startedAt is when this hub process came up. It used to bound the window in
	// which a lease restored from the previous process was honoured as a hold on
	// its work item (#5681); since #7773 every unexpired lease is a hold, so it is
	// informational. Written once at construction and only read afterwards, so it
	// needs no lock.
	startedAt           time.Time
	noWorkVerdictsFile  string
	standbyOutcomesFile string
	asyncActivitySave   bool
	persistActivity     bool
	persistTaskLedgers  bool
	// activitySaves counts the detached activity-feed saves addActivityEntry
	// spawns when asyncActivitySave is on. Close waits on it: a save in flight
	// MkdirAlls the contributors directory back into existence, so a caller
	// that tears that directory down right after Close (a test's t.TempDir
	// cleanup, hivecommons/hive#28096) would otherwise race the save's rename
	// and fail its own cleanup.
	activitySaves sync.WaitGroup
	// activitySaveSpawnMu + activitySavesDrained close the window #28096's
	// Wait could not: a feed entry appended while the read loops unwind AFTER
	// Close already returned (a relay's "left" row, written by the disconnect
	// release) used to Add(1) and spawn a save nobody waits for, which raced
	// the same teardown the Wait exists to protect. Under the spawn mutex an
	// Add either happens before Close's Wait (so the Wait covers it) or is
	// refused, and the late entry saves on its caller's goroutine instead.
	activitySaveSpawnMu  sync.Mutex
	activitySavesDrained bool
	completedMu          sync.Mutex
	// standbyReconcileMu serializes reconcileOpenStandbyOutcomes (#9184): two
	// reconciles that both snapshot a still-open PR before either appends would
	// each record its closure, and one closed PR would count twice toward the
	// suspend rule. Taken before completedMu, never while holding it.
	standbyReconcileMu sync.Mutex
	// standbyOutcomesSaveMu spans saveStandbyOutcomes' snapshot→rename (#9184),
	// so a later save always writes a snapshot at least as new as an earlier
	// one. Taken before completedMu, never while holding it.
	standbyOutcomesSaveMu sync.Mutex
	// Each task ledger's save lock spans snapshot through rename and is
	// acquired before completedMu.
	completedTasksSaveMu sync.Mutex
	failedTasksSaveMu    sync.Mutex
	noPRStreaksSaveMu    sync.Mutex
	noWorkVerdictsSaveMu sync.Mutex
	// standbyDispatches records manual donated dispatches inside the rolling
	// standby daily-cap window. The cap decrements at dispatch, not completion,
	// so abandoned donated work still consumes a slot.
	standbyDispatches map[string][]time.Time
	standbyMu         sync.Mutex
	selectMu          sync.Mutex
	// relayPriorityRun counts, per role, the priority items handed out in a
	// row on the relay path; it backs the ordinary-item guard of the
	// ordinary_after setting of hub.priority_items (hivecommons/hive#26453,
	// contribute_select_priority.go). In memory only: a restart starts the
	// count again. relayPriorityMu guards it and is a leaf lock.
	relayPriorityMu  sync.Mutex
	relayPriorityRun map[string]int
	// assignmentTimes records, per contributor account (accountOf), the wall-clock
	// times of the task_assign messages that account has been handed. It backs the
	// #2436/#2566 per-tier rate gate: tier_limits.max_per_hour / max_per_day were
	// admin-writable and displayed by the Management & Operations control-plane
	// (#2562) as if authoritative, but selectTask enforced only max_concurrent, so
	// the numbers an operator set were inert. We enforce them here by counting the
	// timestamps in this ledger that fall inside a ROLLING 1-hour and 24-hour window
	// ending "now" (a sliding window keyed off each assignment's timestamp, NOT a
	// calendar-hour/calendar-day bucket that would reset on the clock). A slot frees
	// exactly `rateLimitHourWindow` / `rateLimitDayWindow` after it was taken, so a
	// contributor who hit max_per_hour can resume as soon as their oldest assignment
	// in the trailing hour ages out. The counter is ASSIGNMENTS (each task handed
	// out), mirroring max_concurrent's "tasks handed to this account" semantics and
	// the max_tasks_per_hour/day field naming; it is not gated on completion. Old
	// entries beyond the day window are pruned on every recording pass so the map
	// stays bounded. Guarded by rateMu.
	assignmentTimes map[string][]time.Time
	rateMu          sync.Mutex
	mcpCallTimes    map[string][]time.Time
	mcpRateMu       sync.Mutex
	// roleRejectLogged dedupes the "agent role claim rejected" log per
	// (user, role) so a client retrying a forbidden role does not flood it.
	roleRejectLogged sync.Map // map[string]time.Time
	// contributorFailureStreaks tracks, per identity, CONSECUTIVE hub-measured
	// sub-minute task failures (kubestellar/hive#6450, contribute_failure_streak.go).
	// Once a streak reaches contributorFailureStreakThreshold, selectTask pauses
	// that identity's claims for contributorFailureStreakPause and says so with an
	// explicit contributor_failure_streak negative-ack, so a dying agent runtime
	// is surfaced to the contributor instead of silently burning issue cooldowns
	// and standing. Reset by a completion or a slow (genuinely attempted) failure.
	// Guarded by failureStreakMu.
	contributorFailureStreaks map[string]contributorFailureStreak
	failureStreakMu           sync.Mutex
	// sse is the read-only Server-Sent-Events broadcast registry (contribute_sse.go).
	// Every appended ActivityEntry is fanned out to subscribed dashboard browsers so
	// the Operations "command center" renders live. It is purely additive: the fan-out
	// is a NON-BLOCKING send, so it can never back-pressure this WS event path.
	sse *sseRegistry
	// yankExclusions records, per "contributorID\x00repo#number", when a just-yanked
	// issue stops being self-excluded from THE SAME clanker. Yank releases a held task
	// AND immediately reassigns the clanker; this brief per-(clanker, issue) exclusion
	// keeps that reassignment from re-handing the clanker the very issue it was yanked
	// off, so it moves to genuinely different work. It is SCOPED to the one yanked
	// clanker — the issue is offerable to every OTHER contributor immediately. Entries
	// expire yankSelfExcludeSeconds after the yank and are pruned lazily on read.
	// Guarded by h.mu, like the other per-issue live state.
	yankExclusions map[string]time.Time
	// settleVerifier is the #7871 API-check seam; nil means "use
	// deps.GHClient.VerifySettlingRef". Tests substitute a fixture.
	settleVerifier ghpkg.SettleVerifier
	// issueCheckRunVerifier is the #23245 seam for checking an issue body's
	// referenced GitHub Actions workflow run; nil means "use
	// deps.GHClient.VerifyIssueCheckRun". Tests substitute a fixture.
	issueCheckRunVerifier func(context.Context, string, int, time.Time) (ghpkg.IssueCheckRunOutcome, error)
	// alreadyDoneMarker is the #8477 mutation seam; nil means use GHClient's
	// comment + label and optional CloseIssue path. Tests substitute a fake path.
	alreadyDoneMarker func(context.Context, string, int, ghpkg.IssueClaim, string, bool) error
	// verifiedCloseForge is the seam for closing an issue on a worker's
	// verified "nothing is left" report (contribute_verdict_close_verified.go);
	// nil means use GHClient. Tests substitute a fixture.
	verifiedCloseForge verifiedCloseForge
	// issuePRClaimMarker is the #8876 pending-label seam for verified PR claims.
	issuePRClaimMarker func(context.Context, string, int, ghpkg.IssueClaim) error
	// toolingBlockedReleaser is the seam for lifting a `blocked` label a relay
	// applied on a contributor-tooling-failure verdict (see
	// contribute_blocked_tooling.go); nil means use GHClient. Tests substitute
	// a fake.
	toolingBlockedReleaser func(ctx context.Context, repo string, number int, reporter, reason string) error
	// credentialProblems is the latest tooling-blocked verdict each
	// contributor reported, shown on their Operations row
	// (contribute_credential_problem.go, hivecommons/hive#24385).
	credentialProblemsMu sync.Mutex
	credentialProblems   map[string]ContributorCredentialProblemView
	// gateParkReleaser is the seam for lifting the decision label a relay
	// applied on a needs-decision verdict that cites only the target repo's
	// own confirmation gate (contribute_gate_park.go); nil means use
	// GHClient. gateParkRekicks records the one re-kick each issue gets.
	gateParkReleaser func(ctx context.Context, repo string, number int, reporter, reason string) error
	gateParkRekicks  gateParkRekicks
	// needsDecisionParkPoster is the seam for posting the question a
	// needs-decision park was left without (contribute_needs_decision_park.go);
	// nil means use GHClient.
	needsDecisionParkPoster func(ctx context.Context, repo string, number int, since time.Time, body string) error
	// needsDecisionParkRetry holds the retry of a park question GitHub
	// refused for a rate limit: its test seams and the count of questions
	// waiting (contribute_needs_decision_park_retry.go).
	needsDecisionParkRetry needsDecisionParkRetryState
	// verdictBlockerRecorder is the seam for recording the blocker a blocked
	// verdict names (contribute_verdict_blocker.go); nil means use GHClient.
	// verdictBlockersRecorded dedupes re-delivered verdicts per task; each
	// entry is a *verdictBlockerRecording whose round trip settles it.
	verdictBlockerRecorder func(ctx context.Context, repo string, number int, blocker ghpkg.VerdictBlocker) (ghpkg.VerdictBlockerOutcome, error)
	// verdictBlockerDedupeHit is the seam for observing a re-delivered
	// verdict at the moment it finds its blocker's dedupe entry
	// (contribute_verdict_blocker.go); nil means nothing. Tests use it to
	// hold the re-delivery at the hit until the first recording is released,
	// so the in-flight wait is covered deterministically.
	verdictBlockerDedupeHit func()
	verdictBlockersRecorded sync.Map
	// wrongBaseBranchChecker validates a wrong_base target against the target
	// repository; nil means use GHClient.BranchExists. wrongBaseParker is the
	// mutation seam for the invalid/unverifiable fallback (repo, number, the
	// note's marker, the note).
	wrongBaseBranchChecker func(context.Context, string, string) (bool, error)
	// relayNativeStacks overrides the native-stack probe relay stacking asks
	// (contribute_stacking.go, #22903); nil asks the GitHub client.
	relayNativeStacks func() bool
	wrongBaseParker   func(context.Context, string, int, string, string) error

	// recentlyFinished records, by task id, when a completed/failed run row was
	// written (#7838). Consulted by the deferred disconnect booking so a task
	// that resumed on a new socket AND finished inside the grace window is
	// not booked abandoned after the fact. Pruned lazily on insert; entries
	// live for recentlyFinishedTTL. Guarded by finishedMu.
	finishedMu       sync.Mutex
	recentlyFinished map[string]time.Time
	// graceBookings counts deferred #7838 bookings still pending or running.
	graceBookings sync.WaitGroup
	// contributorFlapState counts disconnect releases per issue for the
	// contributor flap cool-off (hivecommons/hive#13579, contribute_flap.go).
	contributorFlapState
	// claimLivenessReaperState remembers when a contributor claim started
	// waiting out liveness_grace_s with no live connection
	// for its holder (claims_reaper.go).
	claimLivenessReaperState
	// contributorRepoPushHoldState holds, per contributor identity and
	// repository, the push hold booked when a task ended because the
	// contributor could not push to their fork (contribute_repo_push_hold.go).
	contributorRepoPushHoldState
	// contributorQuotaHoldState holds, per contributor identity, the hold
	// booked when a task failed because the contributor's provider account
	// is out of quota (contribute_quota_hold.go).
	contributorQuotaHoldState
	// leases is the hub-owned, server-authoritative registry of the task the hub
	// ISSUED to each contributor identity (hivecommons/hive C4). It is keyed by
	// identity (identityOf: ContributorID, falling back to GitHubUsername) and holds
	// exactly one lease per identity — the last task selectTask handed that identity.
	//
	// It is the ONLY thing a reconnecting relay's task_progress may re-adopt against.
	// Before this, a task_progress arriving while a (freshly reconnected) connection
	// had currentTask == nil caused the hub to REBUILD ownership from the client's own
	// task_id/repo/number fields and mint a fresh scoped credential for it — a client
	// could therefore assert ANY task_id it liked and be handed a credential for work
	// the server never assigned. Now a resume must match an active lease here EXACTLY
	// on {identity, task_id, repo, generation} and be within its expiry, or it is
	// rejected. A lease is recorded on assignment (recordLease) and revoked on every
	// release path (revokeLease: disconnect, ready-abandon, complete, fail, operator
	// requeue, lease-TTL expiry), so a released task can never be re-adopted. Guarded
	// by leaseMu.
	retiredRuns map[string]string // guarded by leaseMu; persisted with leases
	leases      map[string]*taskLease
	leaseMu     sync.Mutex
	// leaseSeen is the highest generation of each lease this hub loaded, wrote
	// or adopted, and leasesLoadedAt when it read the file at boot
	// (contribute_leases_xprocess.go). Both are guarded by leaseMu.
	leaseSeen      map[string]uint64
	leasesLoadedAt time.Time
	// evalRunLogFile is the eval result log (contribute_eval_store.go,
	// #22316 family): a store SEPARATE from taskRunLogFile so eval rows can
	// never enter a production score. The operator-enqueued eval queue itself
	// is v6's evalQueue (contribute_eval.go, #22369).
	evalRunLogFile string
	// evalJudgeLogFile is the blinded judge's pair log (eval_judge.go).
	evalJudgeLogFile string
	stopCh           chan struct{}
	doneCh           chan struct{}
	stopStageRunner  func()
	stopOnce         sync.Once
}

// leaseExpiredReason is the reason pushed to a relay whose task lease expired without
// progress (kubestellar/hive#2568). It is distinct from the operator-requeue reason so
// an operator reading the activity log can tell a manual release from the automatic
// backstop.
const leaseExpiredReason = "task lease expired (no progress within lease TTL)"

// defaultYankReason is the fallback reason recorded and pushed to the client when an
// operator YANKS a held task without supplying one. Yank is Requeue + an immediate
// reassignment of the SAME clanker to its next-priority item, so the default reason is
// distinct from the plain requeue label to keep the activity log legible.
const defaultYankReason = "yanked by operator (released + reassigned)"

// yankSelfExcludeSeconds is how long a just-yanked issue is excluded from being
// re-offered to THE SAME clanker that was yanked off it (per (contributor, issue-key)).
// Yank's whole point is to move a clanker to genuinely DIFFERENT work, so without this
// brief self-exclusion the immediate reassignment selectTask below could simply re-hand
// the clanker the very issue it was just yanked off (it is only in the short failure
// cooldown, which selectTask honours globally, but the reassignment runs right after the
// release and — for a small backlog — that cooldown might already have been aged past in
// tests, or a future cooldown tweak could shorten it). The exclusion is SCOPED to this
// one clanker: the item is offerable to any OTHER contributor immediately. Kept short so
// the clanker can return to the issue once the TTL elapses if nothing else is available.
const yankSelfExcludeSeconds = 60

// newContributeWSHub builds a hub with its persisted state loaded and no
// background loop running; start launches them. A caller that publishes the
// hub on its Server does so between the two (startContributeHub), because the
// loops read it back from there. NewContributeWSHub is both steps in one, for
// callers that do not publish it.
func newContributeWSHub(logger *slog.Logger, server *Server) *ContributeWSHub {
	if logger == nil {
		if server != nil && server.logger != nil {
			logger = server.logger
		} else {
			logger = slog.Default()
		}
	}
	contributorsDir := getContributorsDir()
	if server != nil {
		contributorsDir = server.contributorsDirOrDefault()
	}
	hub := &ContributeWSHub{
		reworkOffers:              make(map[string]*reworkOfferState),
		connections:               make(map[string]*ContributorConnection),
		prOpenGrants:              make(map[string]prOpenGrant),
		completedTasks:            make(map[string]time.Time),
		completedTaskCooldown:     make(map[string]time.Duration),
		completedTaskPRURL:        make(map[string]string),
		failedTasks:               make(map[string]time.Time),
		consecutiveFailures:       make(map[string]int),
		reclaimCooldowns:          make(map[string]time.Time),
		noPRStreaks:               make(map[string]noPRStreakRecord),
		noWorkVerdicts:            make(map[string]noWorkVerdictRecord),
		idleCompletions:           make(map[string]idleCompletionRecord),
		authorReplyReleases:       make(map[string]authorReplyReleaseRecord),
		authorReplyChecked:        make(map[string]authorReplyCheck),
		standbyOutcomes:           []standbyOutcomeRecord{},
		activityFilePath:          contributorStatePath(contributorsDir, activityFilePath, "activity.json"),
		completedTasksFile:        contributorStatePath(contributorsDir, completedTasksFile, "completed-tasks.json"),
		failedTasksFile:           contributorStatePath(contributorsDir, failedTasksFile, "failed-tasks.json"),
		noPRStreaksFile:           contributorStatePath(contributorsDir, noPRStreaksFile, "no-pr-streaks.json"),
		taskLeasesFile:            contributorStatePath(contributorsDir, taskLeasesFile, "task-leases.json"),
		turnEnvelopeDir:           contributorStatePath(contributorsDir, turnEnvelopeDirPath, "turn-envelopes"),
		taskRunLogFile:            contributorStatePath(contributorsDir, taskRunLogPath, taskRunLogFileName),
		evalRunLogFile:            contributorStatePath(contributorsDir, evalRunLogPath, evalRunLogFileName),
		evalJudgeLogFile:          contributorStatePath(contributorsDir, evalJudgeLogPath, evalJudgeLogFileName),
		startedAt:                 time.Now(),
		noWorkVerdictsFile:        filepath.Join(contributorsDir, noWorkVerdictsFileName),
		evalQueueFile:             filepath.Join(contributorsDir, evalQueueFileName),
		standbyOutcomesFile:       filepath.Join(contributorsDir, standbyOutcomesFileName),
		asyncActivitySave:         asyncActivitySave,
		persistActivity:           activityPersistenceEnabled,
		persistTaskLedgers:        taskLedgerPersistenceEnabled,
		standbyDispatches:         make(map[string][]time.Time),
		assignmentTimes:           make(map[string][]time.Time),
		mcpCallTimes:              make(map[string][]time.Time),
		contributorFailureStreaks: make(map[string]contributorFailureStreak),
		leases:                    make(map[string]*taskLease),
		yankExclusions:            make(map[string]time.Time),
		recentlyFinished:          make(map[string]time.Time),
		logger:                    logger,
		server:                    server,
		sse:                       newSSERegistry(),
		stopCh:                    make(chan struct{}),
		doneCh:                    make(chan struct{}),
	}
	hub.loadCompletedTasks()
	hub.loadFailedTasks()
	hub.loadNoPRStreaks()
	hub.loadNoWorkVerdicts()
	hub.loadIdleCompletions()
	hub.loadContributorRepoPushHolds()
	hub.loadContributorQuotaHolds()
	hub.loadAuthorReplyReleases()
	hub.loadUnverifiedAlreadyDoneCleanups()
	hub.loadStandbyOutcomes()
	hub.loadActivity()
	// #5681: restore the leases the PREVIOUS process issued before any relay can
	// reconnect, so an in-flight task survives the restart instead of being revoked
	// out from under a working agent.
	hub.loadLeases()
	return hub
}

var activityFilePath = "/data/contributors/activity.json"

var asyncActivitySave = true

var activityPersistenceEnabled = true

var taskLedgerPersistenceEnabled = true

// claimActivitySaveSlot registers one detached activity save with
// activitySaves and reports whether the caller should run it on a new
// goroutine. Once Close has drained the saves it reports false, so a feed
// entry appended after that point (the disconnect release writes a relay's
// "left" row while the read loops unwind, which can be after Close already
// waited) saves on the caller's goroutine instead of spawning a save nobody
// waits for. The mutex makes the Add and the drain flag mutually ordered:
// every Add either precedes Close's Wait (which then covers it) or is
// refused. Called with no hub locks held, so it stays a leaf lock.
func (h *ContributeWSHub) claimActivitySaveSlot() bool {
	h.activitySaveSpawnMu.Lock()
	defer h.activitySaveSpawnMu.Unlock()
	if h.activitySavesDrained {
		return false
	}
	h.activitySaves.Add(1)
	return true
}

func (h *ContributeWSHub) loadActivity() {
	if h != nil && !h.persistActivity {
		return
	}
	path := h.activityPath()
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	h.activityMu.Lock()
	defer h.activityMu.Unlock()
	var entries []ActivityEntry
	if json.Unmarshal(data, &entries) == nil {
		h.activity = entries
		h.logger.Info("[contribute-ws] activity restored", "entries", len(entries))
	}
}

func (h *ContributeWSHub) saveActivity() {
	if h != nil && !h.persistActivity {
		return
	}
	h.activitySaveMu.Lock()
	defer h.activitySaveMu.Unlock()
	h.activityMu.RLock()
	entries := make([]ActivityEntry, len(h.activity))
	copy(entries, h.activity)
	h.activityMu.RUnlock()
	data, err := json.Marshal(entries)
	if err != nil {
		return
	}
	path := h.activityPath()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		h.logger.Warn("[contribute-ws] activity directory creation failed", "error", err)
		return
	}
	// A UNIQUE temp name (the #5625 idiom): activitySaveMu only serializes
	// this hub, and a hub replaced by the admin reset can still have a save in
	// flight against the same path, so a fixed "<path>.tmp" could again be
	// renamed out from under a concurrent writer.
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		h.logger.Warn("[contribute-ws] activity write failed", "error", err)
		return
	}
	tmpPath := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpPath)
		}
	}()
	_, writeErr := tmp.Write(data)
	if writeErr == nil {
		// CreateTemp makes 0600; keep the feed's historical 0644.
		writeErr = tmp.Chmod(0o644)
	}
	if closeErr := tmp.Close(); writeErr == nil {
		writeErr = closeErr
	}
	if writeErr != nil {
		h.logger.Warn("[contribute-ws] activity write failed", "error", writeErr)
		return
	}
	if err := os.Rename(tmpPath, path); err != nil {
		h.logger.Warn("[contribute-ws] activity rename failed", "error", err)
		return
	}
	committed = true
}

func (h *ContributeWSHub) activityPath() string {
	if h != nil && h.activityFilePath != "" {
		return h.activityFilePath
	}
	return activityFilePath
}

const activityDebounceSecs = 60

// taskDescOf renders an assigned task for the activity feed.
//
// Identity comes from identityKey(), the same canonical, source-aware spelling
// the hub keys in-flight work on (#4245): the explicit Key when present,
// "repo#number" otherwise. Deriving it from Number alone would have been wrong
// for external work — a Linear or Jira item deliberately carries Number == 0 and
// puts its identity in Key/ExternalID, so treating "numberless" as "synthetic"
// discards exactly the identity that item has, and every such release would read
// as an opaque task id.
//
// A genuinely synthetic task — a pr-review sweep, which has no work item behind
// it and therefore no canonical key — falls back to its task id, which is all it
// has ever had.
func taskDescOf(task *WSTaskAssign) string {
	if task == nil {
		return ""
	}
	// Delegates to assignDesc (#5120), the one renderer every feed entry goes
	// through — this typed wrapper exists so the release sites (#5097) keep
	// their nil-tolerant one-argument call shape. Two copies of the format
	// string would drift; one already almost did.
	return assignDesc(task.Kind, task.identityKey(), task.Title, task.TaskID)
}

func (h *ContributeWSHub) addActivity(username, action, role, cli, model, effort, effortSource, task string, advisor ...advisorInfo) {
	h.addActivityWithReason("", username, action, role, cli, model, effort, effortSource, task, advisor...)
}

// addActivityWithReason is addActivity plus the failure reason shown on a
// "failed" feed entry.
func (h *ContributeWSHub) addActivityWithReason(reason, username, action, role, cli, model, effort, effortSource, task string, advisor ...advisorInfo) {
	h.addActivityEntry(reason, "", username, action, role, cli, model, effort, effortSource, task, advisor...)
}

// addCompletedActivity books a "completed" feed entry carrying the pull
// request the run opened (hivecommons/hive#24397) and the hub's verdict
// (hivecommons/hive#25715). verifiedPR must be the hub's own verified PR
// URL; "" books the entry with no PR. verdictReason is shown only when the
// verdict is not shipped: it says why the run produced no PR.
func (h *ContributeWSHub) addCompletedActivity(verifiedPR, verdict, verdictReason string, durationS int, username, role, cli, model, effort, effortSource, task string, advisor ...advisorInfo) {
	reason := ""
	if verdict != completionVerdictShipped {
		reason = verdictReason
	}
	h.addActivityEntryVerdict(reason, verifiedPR, verdict, "", durationS, username, "completed", role, cli, model, effort, effortSource, task, advisor...)
}

// addFailedActivity books a "failed" feed entry with the relay's reason and
// how long the run took (0 when its start is unknown).
func (h *ContributeWSHub) addFailedActivity(reason string, durationS int, username, role, cli, model, effort, effortSource, task string, advisor ...advisorInfo) {
	h.addActivityEntryVerdict(reason, "", "", "", durationS, username, "failed", role, cli, model, effort, effortSource, task, advisor...)
}

// addActivityEntry is addActivityEntryVerdict with no verdict, no push result
// and no duration.
func (h *ContributeWSHub) addActivityEntry(reason, verifiedPR, username, action, role, cli, model, effort, effortSource, task string, advisor ...advisorInfo) {
	h.addActivityEntryVerdict(reason, verifiedPR, "", "", 0, username, action, role, cli, model, effort, effortSource, task, advisor...)
}

// addActivityEntryVerdict prepares a work entry for the shared feed.
func (h *ContributeWSHub) addActivityEntryVerdict(reason, verifiedPR, verdict, fixPush string, durationS int, username, action, role, cli, model, effort, effortSource, task string, advisor ...advisorInfo) {
	h.recordActivity(ActivityEntry{
		Username: username, Action: action, Role: role, CLI: cli, Model: model, Effort: effort,
		EffortSource: effortSource, Task: task, Reason: activityFeedReason(reason, task), FixPush: fixPush,
	}, verifiedPR, verdict, durationS, advisor...)
}

const (
	activityRelayUpdate = "relay_update"
	activityHiveUpgrade = "hive_upgrade"
	// mirrors bin/contributor-relay.js RELAY_UPDATE_CLOSE
	relayUpdateClose = "relay restarting for update"
)

// addPresence accepts only display hints. A relay's free-form close text or
// auth fields never reach the public feed, audit, task release or admission.
func (h *ContributeWSHub) addPresence(c *ContributorConnection, action, reason, previous string) {
	c.mu.Lock()
	entry := ActivityEntry{
		Username: c.profile.GitHubUsername, Action: action, Role: c.role, CLI: c.cliBackend,
		Model: c.model, Effort: c.reasoningEffort, EffortSource: c.reasoningEffortSource,
		RelayKey: fleetRelayKey(c.connID),
	}
	adv := c.advisor()
	c.mu.Unlock()
	if reason == activityRelayUpdate || reason == activityHiveUpgrade {
		entry.Reason = reason
		if action == "joined" && len(previous) == 16 {
			entry.Replaces = fleetRelayKey(previous)
		}
	}
	h.recordActivity(entry, "", "", 0, adv)
}

func (h *ContributeWSHub) recordActivity(entry ActivityEntry, verifiedPR, verdict string, durationS int, advisor ...advisorInfo) {
	adv := advisorInfo{}
	if len(advisor) > 0 {
		adv = advisor[0]
	}
	username, action := entry.Username, entry.Action
	h.activityMu.Lock()
	if len(h.activity) > 0 && (action == "joined" || action == "left") {
		last := h.activity[len(h.activity)-1]
		samePresence := last.Reason == entry.Reason && (entry.Reason == "" || last.RelayKey == entry.RelayKey)
		if last.Username == username && last.Action == action && samePresence {
			if t, err := time.Parse(time.RFC3339, last.Timestamp); err == nil && time.Since(t) < activityDebounceSecs*time.Second {
				h.activityMu.Unlock()
				return
			}
		}
	}
	// #5151: absorb a fast reconnect instead of booking it as a departure plus an
	// arrival. A flap emits "released: connection lost" -> "left" -> "joined"; the
	// debounce above never fires on it because consecutive entries never repeat an
	// action. At three rows per flap against maxActivityEntries (50), one flapping
	// contributor evicts the entire retained feed in under 20 minutes, which is what
	// #5090 measured as 19 joined / 19 left filling 38 of 50 slots.
	//
	// Retracting the trailing flap rows on the "joined" that closes the round trip is
	// what makes this correct rather than merely quieter: the pair is only collapsed
	// once the reconnect has PROVEN the contributor came back, so a genuine departure
	// — where no "joined" ever arrives — keeps every row exactly as today. That is the
	// property #5151 asks for ("expiry must fall through to exactly today's
	// behavior"), and it needs no timer, no deferred work, and no grace period during
	// which the hub is holding a decision it has not made.
	//
	// It touches ONLY the feed. The #2356 duplicate-PR guarantee is untouched and is
	// not this function's to weaken: the release cooldown is still booked eagerly by
	// the disconnect defer, and is withdrawn only once the original owner has
	// re-entered activeIssues, the stronger guard the cooldown was standing in for:
	// by the lease-bound resume in task_progress via clearReleaseCooldown (#5322), or
	// by the defer itself when that resume landed while it was booking (#22208). No
	// window is ever open in which the issue is both out of activeIssues and out of
	// cooldown.
	if entry.Replaces != "" {
		h.absorbUpdateLocked(&entry)
	} else if action == "joined" {
		h.absorbReconnectFlapLocked(username)
	}
	entry.Timestamp = time.Now().UTC().Format(time.RFC3339)
	entry.EffortSource = sanitizeReasoningEffortSource(entry.EffortSource)
	entry.AdvisorModel, entry.AdvisorEffort = adv.Model, adv.Effort
	if action == "completed" {
		entry.PRURL, entry.PRRef = activityPRLink(verifiedPR)
		entry.Verdict = verdict
	}
	if durationS > 0 {
		entry.DurationS = durationS
	}
	if adv.ModelSource != "" {
		entry.ModelSource = sanitizeModelSource(adv.ModelSource)
		entry.ResolvedModel = sanitizeResolvedModel(entry.ModelSource, adv.ResolvedModel)
		entry.ResolvedModelSource = sanitizeResolvedModelSource(entry.ResolvedModel, adv.ResolvedModelSource)
		entry.ResolvedModelStatus = sanitizeResolvedModelStatus(entry.ModelSource, adv.ResolvedModelStatus)
	}
	entry.PrewalkPlannerModel, entry.PrewalkPlannerEffort = adv.Prewalk.PlannerModel, adv.Prewalk.PlannerEffort
	entry.PrewalkExecutorModel, entry.PrewalkExecutorEffort = adv.Prewalk.ExecutorModel, adv.Prewalk.ExecutorEffort
	entry.AdvisorState, entry.PrewalkState, entry.PrewalkPhase = adv.State, adv.Prewalk.State, adv.Prewalk.Phase
	h.activity = append(h.activity, entry)
	if len(h.activity) > maxActivityEntries {
		h.activity = h.activity[len(h.activity)-maxActivityEntries:]
	}
	h.activityMu.Unlock()
	if h.asyncActivitySave && h.claimActivitySaveSlot() {
		// Tracked (activitySaves) so Close can wait the save out before the
		// hub's data directory goes away; the synchronous leg below needs no
		// tracking.
		go func() {
			defer h.activitySaves.Done()
			h.saveActivity()
		}()
	} else {
		h.saveActivity()
	}
	// Fan the appended event out to any live SSE subscribers (Operations command
	// center). Done AFTER releasing activityMu, and the fan-out itself is a
	// non-blocking send, so a subscribed browser can never stall the WS path.
	h.broadcastActivity(entry)
}

// reconnectFlapWindow is how recently a "left" must have been written for the
// following "joined" to count as the same contributor bouncing rather than a
// genuine departure followed later by a fresh arrival.
//
// It is sized against the relay's reconnect backoff, not against human behaviour:
// BASE_RECONNECT_DELAY_MS is 1s and MAX_RECONNECT_DELAY_MS is 60s, so a relay that
// is coming back does so inside a minute. Matching activityDebounceSecs keeps one
// notion of "the same session, still" in this file rather than two that can drift.
const reconnectFlapWindow = activityDebounceSecs * time.Second

// An upgrade can interleave many relays' departures and returns. With the
// previous socket known we can match across the bounded ring, even for
// concurrent relays of one account. Only a recent departure authorizes a
// replacement. Keep work rows and other sockets' history intact.
func (h *ContributeWSHub) absorbUpdateLocked(join *ActivityEntry) {
	matches := func(e ActivityEntry) bool {
		if e.Username != join.Username || e.RelayKey != join.Replaces {
			return false
		}
		t, err := time.Parse(time.RFC3339, e.Timestamp)
		return err == nil && time.Since(t) < reconnectFlapWindow
	}
	if !slices.ContainsFunc(h.activity, func(e ActivityEntry) bool { return e.Action == "left" && matches(e) }) {
		join.Replaces = ""
		return
	}
	h.activity = slices.DeleteFunc(h.activity, func(e ActivityEntry) bool {
		return (e.Action == "left" || e.Action == "joined") && matches(e)
	})
	h.absorbedReconnects++
}

// absorbReconnectFlapLocked retracts the trailing "left" — and the
// "released: connection lost" that may immediately precede it — written for this
// user by a disconnect that a reconnect has now undone (kubestellar/hive#5151).
//
// Called from addActivity with activityMu already held, immediately before a
// "joined" is appended. It walks back over at most the two rows one flap can
// write, requires them to belong to THIS user and to be inside
// reconnectFlapWindow, and stops at anything else. It therefore cannot reach past
// a flap into unrelated history, cannot collapse two different users' rows
// together, and cannot touch a "picked up" or "completed" — the rows an operator
// actually wants and that this churn was evicting.
//
// A departure with no reconnect behind it is never reached at all: this runs only
// on "joined". A departure whose reconnect arrives later than the window keeps its
// rows, because at that distance it is no longer a flap.
//
// The flap stays COUNTABLE. #5151 is explicit that absorbing must not become
// silence — the hub-side "[contribute-ws] disconnected" log line and the relay's
// describeWsClose output are untouched and unconditional (they are the #5107
// instrumentation and the real diagnostic surface), and absorbedReconnects
// increments here so "this contributor flapped N times" stays answerable more
// cheaply than by counting feed rows, which is what the issue asked for.
func (h *ContributeWSHub) absorbReconnectFlapLocked(username string) {
	if username == "" {
		return
	}
	end := len(h.activity)
	i := end
	sawLeft := false
	// At most three rows, which is everything one flap cycle can leave behind:
	// the "left", the "released: connection lost" that may precede it, and the
	// "joined" written by the PREVIOUS absorbed flap.
	//
	// That third row is what makes repeated flapping actually collapse. Each
	// absorbed flap leaves its own "joined" as the new trailing row, so on the next
	// flap the walk would stop at it and the feed would still grow by one row per
	// flap — 20 flaps leaving 20 "joined" rows, which is the same eviction #5151
	// reports, only quieter. Consuming the superseded "joined" makes a contributor
	// that flaps N times in a row occupy ONE row rather than N: the arrival that is
	// still true is the one about to be appended, and the earlier ones describe a
	// presence that never lapsed.
	//
	// Bounded explicitly rather than by a general scan so this can never chew
	// through the feed.
	for i > 0 && end-i < 3 {
		e := h.activity[i-1]
		if e.Username != username {
			break
		}
		t, err := time.Parse(time.RFC3339, e.Timestamp)
		if err != nil || time.Since(t) >= reconnectFlapWindow {
			break
		}
		if e.Action == "left" && !sawLeft {
			// Another relay of this user may be coming online while the
			// updating one is still gone. Only its own return can retract it.
			if e.Reason != "" {
				break
			}
			sawLeft = true
			i--
			continue
		}
		if sawLeft && e.Action == "released: connection lost" {
			i--
			continue
		}
		// Only reachable once the left (and any released) above it have been
		// consumed, so this can only ever be the arrival that opened the session
		// this flap just closed — never an unrelated join.
		if sawLeft && e.Action == "joined" {
			i--
			continue
		}
		break
	}
	// Only collapse when a "left" was actually found. Without it there is no
	// departure to undo, and a bare "released: connection lost" must survive — it
	// describes work, not presence.
	if !sawLeft {
		return
	}
	h.activity = h.activity[:i]
	h.absorbedReconnects++
}

// AbsorbedReconnects returns how many contributor reconnects have been absorbed
// into the activity feed rather than booked as a departure plus an arrival
// (kubestellar/hive#5151). It is the cheap, non-evicting answer to "is a
// contributor flapping, and how much", which before this was answerable only by
// counting the feed rows the flapping was simultaneously evicting.
func (h *ContributeWSHub) AbsorbedReconnects() int {
	if h == nil {
		return 0
	}
	h.activityMu.RLock()
	defer h.activityMu.RUnlock()
	return h.absorbedReconnects
}

func (h *ContributeWSHub) RecentActivity() []ActivityEntry {
	h.activityMu.RLock()
	defer h.activityMu.RUnlock()
	out := make([]ActivityEntry, len(h.activity))
	copy(out, h.activity)
	return out
}

// verifyReportedPR checks a client-reported PR URL against GitHub server-side
// before the hub trusts it for the LONG cooldown or for trust credit
// (kubestellar/hive#2565). The contributor relay scrapes a PR URL from tmux
// output and reports it on task_complete, preferring the assigned repo but
// falling back to the FIRST PR URL mentioned anywhere in the output — so the
// field is entirely client-supplied and, on its own, must not drive the 168h
// cooldown or newcomer→contributor promotion. #2437 raised the bar (PR required)
// but left this hole open because PRURL stayed unverified.
//
// It returns true only when the reported PR (1) exists, (2) has a BASE repo
// matching the assignment's repo, and (3) is authored by the connected
// contributor. Any other outcome — no URL reported, unparseable URL, wrong repo,
// wrong author, or a GitHub API error — returns false, and the completion is
// treated as an unverified/no-PR completion (short cooldown, no trust credit).
//
// Degradation is deliberate and safe: on a GitHub error (rate limit, transient,
// 404, or no client configured) we fail CLOSED on TRUST (no promotion credit)
// but never crash the completion handler or strand the contributor — the issue
// still gets the short anti-duplicate cooldown and the contributor keeps its
// TasksCompleted credit; only the PR-gated rewards are withheld. The reason is
// always logged for audit. We do not retry here: a completion is a single
// user-driven event, the relay can re-report on a later completion, and a
// blocking retry would hold the hub read loop.
func (h *ContributeWSHub) verifyReportedPR(assignedRepo, prURL, contributorUsername string) bool {
	return h.verifyReportedPRDetail(assignedRepo, prURL, contributorUsername).Verified
}

// verifyReportedPRForTask verifies a completion's reported PR on the task's
// own forge. Only GitHub tasks are checked against GitHub: a Forgejo task's
// PR lives on Forgejo, and GitHub's PR-URL match ignores the host, so a PR on
// a same-named GitHub repository must never verify a Forgejo task. A
// non-GitHub task's PR stays unverified, which withholds the PR-gated
// rewards, the claim and the PR-issue link (hivecommons/hive#20413).
//
// #28829: the PR a fix-repository task opens lives in the repository the
// fix belongs to, so it is verified against THAT repository (and the fix
// target's forge), not the issue's — without this every delivered fix-repo
// PR would fail verification, book a short cooldown and hand the issue to a
// second worker that repeats the fix (review on hivecommons/hive#28886).
func (h *ContributeWSHub) verifyReportedPRForTask(task *WSTaskAssign, prURL, contributorUsername string) ghpkg.PRVerification {
	if task == nil {
		return ghpkg.PRVerification{Reason: "no task"}
	}
	targetRepo, targetForge := task.taskCredentialTarget()
	if forge := strings.TrimSpace(targetForge); forge != "" && forge != config.ForgeGitHub {
		if prURL != "" {
			h.logger.Info("[contribute-ws] reported PR not verified: task is not on GitHub",
				"repo", targetRepo, "forge", forge, "pr_url", prURL, "username", contributorUsername)
		}
		return ghpkg.PRVerification{Reason: "task forge " + forge + " has no PR verification; completion is treated as no-PR"}
	}
	return h.verifyReportedPRDetail(targetRepo, prURL, contributorUsername)
}

// verifyReportedPRDetail is verifyReportedPR's full result. Callers that need
// more than the trust verdict — notably "was this PR actually MERGED, and what
// was its title" — use this; everything about the verification itself is
// identical, so the contract documented on verifyReportedPR holds unchanged.
func (h *ContributeWSHub) verifyReportedPRDetail(assignedRepo, prURL, contributorUsername string) ghpkg.PRVerification {
	if prURL == "" {
		return ghpkg.PRVerification{Reason: "no PR URL reported"}
	}
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		// No GitHub client (hive booted without credentials, or a bare test hub):
		// we cannot verify, so we must not grant trust. Degrade to unverified.
		h.logger.Warn("[contribute-ws] PR verification skipped: no github client",
			"repo", assignedRepo, "pr_url", prURL, "username", contributorUsername)
		return ghpkg.PRVerification{Reason: "no github client configured"}
	}
	ctx := h.server.deps.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	res := h.server.deps.GHClient.VerifyReportedPR(ctx, assignedRepo, prURL, contributorUsername)
	if res.Verified {
		h.logger.Info("[contribute-ws] reported PR verified",
			"repo", assignedRepo, "pr_url", prURL, "username", contributorUsername,
			"author", res.Author, "base_repo", res.BaseRepo, "merged", res.Merged)
		return res
	}
	// Distinguish a clean negative from an API error only in the log; both
	// downgrade to unverified.
	logArgs := []any{"repo", assignedRepo, "pr_url", prURL, "username", contributorUsername, "reason", res.Reason}
	if res.Err != nil {
		logArgs = append(logArgs, "error", res.Err.Error())
	}
	// #25717/#26185: when the only failed check is the author and the author
	// is the hive's own App bot, the PR is one a contributor relay pushed with
	// the task token, so the author check can never pass for it. The
	// relay-token rescue (acceptRelayAppTokenPR) decides right after this
	// whether it still counts, so this is not yet a no-PR outcome and must not
	// be WARNed as one — on a surge hive, 49 of these in 10 minutes tripped the
	// unclassified_error_repeated self-report. The rescue logs only an
	// acceptance; a PR it declines keeps its reason on the run record
	// (PRVerifyReason) and the completion summary.
	if res.AuthorMismatch {
		if bot := strings.TrimSpace(h.server.deps.GHClient.AppBotLogin()); bot != "" && strings.EqualFold(res.Author, bot) {
			h.logger.Info("[contribute-ws] reported PR authored by the hive's App bot; the relay-token rescue decides whether it counts",
				logArgs...)
			return res
		}
	}
	h.logger.Warn("[contribute-ws] reported PR NOT verified — treating completion as no-PR", logArgs...)
	return res
}

// closeAdvisoryForMergedPR retires open advisory findings that a just-verified
// PR addresses, matching on title similarity (see ClosePRLinkedAdvisoryBeads).
//
// Gated by governor.advisory.pr_autoclose (default on) so an operator who does
// not want title-based closing can turn it off. Entirely best-effort: it never
// affects the completion outcome, and a finding closed in error comes straight
// back the next time an agent files it.
func (h *ContributeWSHub) closeAdvisoryForMergedPR(prTitle string, prMergedAt time.Time) {
	if prTitle == "" || h.server == nil || h.server.deps == nil {
		return
	}
	deps := h.server.deps
	if len(deps.BeadStores) == 0 {
		return
	}
	if deps.Config != nil && !deps.Config.Governor.Advisory.PRAutoCloseEnabled() {
		return
	}
	if closed := advisory.ClosePRLinkedAdvisoryBeadsAt(deps.BeadStores, prTitle, prMergedAt); len(closed) > 0 {
		h.logger.Info("[contribute-ws] closed advisory findings addressed by merged PR",
			"pr_title", prTitle, "pr_merged_at", prMergedAt, "count", len(closed), "titles", strings.Join(closed, "; "))
	}
}

// prAttributionReconcileTimeout bounds the detached reconcile. Two GitHub round
// trips (get + edit), each already capped by the App client's own 30s timeout.
const prAttributionReconcileTimeout = 90 * time.Second

// reconcilePRAttribution reconciles the attribution trailer on a verified PR
// reported by a contributor relay (kubestellar/hive#4083). meta is the hub's own
// record of the connection (relayRunMeta).
func (h *ContributeWSHub) reconcilePRAttribution(prURL string, meta ghpkg.InvocationMeta, username string) {
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return
	}
	ctx := h.server.deps.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	// Bound the work explicitly rather than inheriting the hub's process-lifetime
	// context: this runs detached (see the call site), so without a deadline a
	// stalled GitHub call would leak a goroutine holding a connection reference
	// for as long as the hub runs.
	ctx, cancel := context.WithTimeout(ctx, prAttributionReconcileTimeout)
	defer cancel()
	if err := h.server.deps.GHClient.ReconcilePRAttribution(ctx, prURL, meta); err != nil {
		h.logger.Warn("[contribute-ws] PR attribution reconciliation failed",
			"pr_url", prURL,
			"username", username,
			"error", err.Error(),
		)
	}
}

// linkReportedPRToIssue appends `Fixes #N` to a verified contributor PR that
// does not yet close the issue it was dispatched for, and ensures the GitHub
// sidebar link (hivecommons/hive#14763). The relay's task prompt only asks the
// model for the trailer; hivecommons/hive#14701 shipped #14633 with an empty
// body, the PR-claim ledger (PR text and branch names only) never saw the
// issue as covered, and it sat at stage/010-actionable for hours while the PR
// waited in review as "no linked issue".
//
// Only GitHub-issue tasks in the task's own repo qualify: a fix-pr task or an
// external work item has no issue to close. The PR was verified moments ago as
// open, in this repo and authored by username, and LinkContributorPRToIssue
// re-checks the author before editing; it never edits a stranger's PR or a
// body that says the issue stays open. Best-effort and detached like
// reconcilePRAttribution: it gates nothing.
func (h *ContributeWSHub) linkReportedPRToIssue(task *WSTaskAssign, prURL, username string) {
	if task == nil || task.Kind != "issue" || task.Number <= 0 || prURL == "" || username == "" {
		return
	}
	if task.SourceType != "" && task.SourceType != "github" {
		return
	}
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return
	}
	ref, err := ghpkg.ParsePRURL(prURL)
	if err != nil || !strings.EqualFold(ref.FullName(), task.Repo) {
		return
	}
	ctx := h.server.deps.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, prAttributionReconcileTimeout)
	defer cancel()
	res, err := h.server.deps.GHClient.LinkContributorPRToIssue(ctx, task.Repo, ref.Number, task.Number, username)
	if err != nil {
		h.logger.Warn("[contribute-ws] linking reported PR to dispatched issue failed",
			"repo", task.Repo, "issue", task.Number, "pr_url", prURL, "username", username, "error", err.Error())
		return
	}
	if res.EditedBody || res.SidebarLinked {
		h.logger.Info("[contribute-ws] linked reported PR to dispatched issue",
			"repo", task.Repo, "issue", task.Number, "pr_url", prURL, "username", username,
			"edited_body", res.EditedBody, "sidebar_linked", res.SidebarLinked, "base", res.Base)
		return
	}
	h.logger.Info("[contribute-ws] reported PR already linked to dispatched issue, or left alone",
		"repo", task.Repo, "issue", task.Number, "pr_url", prURL, "username", username, "skipped", res.Skipped)
}

// abandonReason is the synthetic reason text written to the run log for a task
// that ended with no terminal report. Free text like a client-reported reason,
// but hub-authored, and phrased to say what the hub OBSERVED rather than to
// guess why — the hub genuinely does not know whether the relay's CLI died,
// stalled, or simply decided to ask for different work.
func abandonReason(cause string) string {
	switch cause {
	case abandonCauseHandback:
		return "abandoned: relay asked for new work while still holding this task"
	case abandonCauseDisconnect:
		return "abandoned: connection lost with the task still held"
	case abandonCauseRelease:
		return "released: the contributor handed the task back"
	default:
		return "abandoned: task ended without a terminal report"
	}
}

// appendAbandonedRun writes the run record for a task that ended without a
// task_complete or task_failed (#7317).
//
// DECLARE, never ROUTE — the same boundary task_run_log.go draws. Both callers
// have already done their routing (lease revoke, cooldown, activity rail) by
// the time they reach this; nothing here feeds back into any of it. It is
// called AFTER those so a telemetry problem can never affect them, and it is
// best-effort for the same reason: appendTaskRun swallows its own errors.
//
// The connection's own fields (backend, model, effort, role) are read WITHOUT
// contributor.mu. Both call sites reach this from the connection's own
// goroutine after releasing that lock, and these fields are set once at
// registration and not mutated afterwards — the same access the addActivity
// call immediately above each site already makes.
func contributorHarnessVersion(c *ContributorConnection) string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.capabilities == nil {
		return ""
	}
	return strings.TrimSpace(c.capabilities.AgentCLIVersion)
}

func taskRunHiveVersion() string {
	ver, _ := fleetReportBuildInfo()
	ver = strings.TrimSpace(ver)
	if ver == "" || ver == "unknown" {
		return ""
	}
	return ver
}

func (h *ContributeWSHub) appendAbandonedRun(c *ContributorConnection, task *WSTaskAssign, cause string, assignedAt time.Time) {
	if c == nil || c.profile == nil || task == nil {
		return
	}
	provider := ""
	if c.cliBackend == "pi" {
		provider, _, _ = strings.Cut(c.model, "/")
	}
	rec := TaskRunRecord{
		TaskID:              task.TaskID,
		Repo:                task.Repo,
		Number:              task.Number,
		Username:            c.profile.GitHubUsername,
		Backend:             c.cliBackend,
		HarnessName:         c.cliBackend,
		HarnessVersion:      contributorHarnessVersion(c),
		HiveVersion:         taskRunHiveVersion(),
		IssueQuality:        task.IssueQuality,
		Provider:            provider,
		Model:               c.model,
		Effort:              c.reasoningEffort,
		EffortSource:        c.reasoningEffortSource,
		ModelSource:         c.modelSource,
		ResolvedModel:       c.resolvedModel,
		ResolvedModelSource: c.resolvedModelSource,
		ResolvedModelStatus: c.resolvedModelStatus,
		ModelsUsed:          c.modelsUsed,
		AdvisorModel:        c.advisorModel,
		AdvisorEffort:       c.advisorEffort,
		Role:                c.role,
		Outcome:             outcomeAbandoned,
		AbandonCause:        cause,
		Reason:              abandonReason(cause),
	}
	// Zero when the task's start is unknown: a task adopted on the resume
	// path from a lease written before leases recorded their assignment
	// time (see runStartLocked). Left unset rather than reported as a
	// 0-second run, which would read as an instant hand-back — the very
	// thing an operator is trying to tell apart from a 26-minute stall.
	if d, ok := runDurationSeconds(assignedAt, time.Now()); ok {
		rec.DurationS = d
	}
	// #7317 item 3: the last pane the relay reported before it gave the task
	// back or dropped off — for a stall this is the frozen screen itself, the
	// thing the operator most wants to see. Only a pane reported FOR this task
	// qualifies (#7605): a socket that drops two seconds into a fresh
	// assignment has usually seen no progress frame yet, and the pane on hand
	// is the previous task's task_complete screen — a clean finish that would
	// send the operator hunting for a dropped completion instead of a flapped
	// socket. With no pane of its own the row simply carries none. Unlike the
	// fields above, tmuxOutput IS written under contributor.mu (by the
	// task_progress handler), so the copy takes the lock; both callers have
	// released it by the time they get here.
	c.mu.Lock()
	rec.PaneTail = c.paneTailFor(task.TaskID)
	rec.RunConfig = h.runConfigLocked(c, task.TaskID, false)
	c.mu.Unlock()
	h.appendTaskRun(rec)
}

// paneTailFor returns a bounded, redacted copy of the relay's last pane
// snapshot if the relay reported it for taskID, and nil when the snapshot
// belongs to another task (or there is none) — see tmuxOutputTask. The
// caller holds c.mu.
func (c *ContributorConnection) paneTailFor(taskID string) []string {
	if taskID == "" || c.tmuxOutputTask != taskID {
		return nil
	}
	return boundPaneTail(c.tmuxOutput)
}

// The operator YANK (the repurposed manual requeue, kubestellar/hive#2568 + follow-up)
// is built from the SAME release+cooldown machinery below, split into composable pieces
// so the release can NOT reintroduce the duplicate-assignment race #2492/#2557 closed:
//
//  1. releaseHeldTasks — clear currentTask (dropping the issue from selectTask's
//     activeIssues guard), drop any pending credential, and bump the assignment
//     generation (#2568, the Gate) so a stale worker's later completion is fenced out.
//  2. bookAndRevokeReleased — book the SAME short non-permanent failure cooldown via
//     recordTaskFailure (so the released issue is not instantly re-admissible to a
//     stale worker) and push the EXISTING task_revoke message so the relay stops
//     cleanly and re-asks for work.
//  3. RequeueContributorTask — the public entry point. It runs (1)+(2) and then
//     IMMEDIATELY reassigns each released clanker its next-priority item via selectTask
//     (the yank behaviour), self-excluding the just-released issue from that clanker so
//     it moves to different work. When nothing else is admissible the clanker is simply
//     released + idle (the old requeue-only outcome, now the fallback).
//
// None of this mints or rotates a token or changes trust. Synthetic pr-review tasks
// carry Number == 0 and are released without booking an issue-key cooldown, exactly
// like the disconnect path. A blank operator reason falls back to a default label.

// releaseTarget pairs a connection with the task it was just released from. It is the
// shared unit releaseHeldTasks produces and bookAndRevokeReleased / the reassignment
// loop consume.
type releaseTarget struct {
	conn *ContributorConnection
	task WSTaskAssign
}

// releaseHeldTasks clears the in-flight task from every live connection registered to
// contributorID, applying the SAME fencing the operator-requeue/disconnect paths use:
// it nils currentTask (dropping the issue from selectTask's activeIssues guard), drops
// any pending credential, and BUMPS the assignment generation so a stale worker that
// later reports completion is rejected (#2568, the Gate). It only touches the
// connection state under the connection lock and returns the released targets; booking
// the cooldown and the network task_revoke are done by the CALLER, outside h.mu, so the
// hub lock is never held across a socket write. This is the exact machinery Requeue
// used inline before Yank needed to share it — behaviour is unchanged for Requeue.
func (h *ContributeWSHub) releaseHeldTasks(contributorID string) []releaseTarget {
	var targets []releaseTarget
	h.mu.RLock()
	for _, c := range h.connections {
		c.mu.Lock()
		match := c.profile != nil && c.profile.ContributorID == contributorID && c.currentTask != nil
		if match {
			released := *c.currentTask
			c.currentTask = nil
			c.currentPrompt = ""
			c.currentLabels = nil
			c.tokenMintedAt = time.Time{}
			// #2537: drop any credential that was pending/held for the released task
			// so it cannot leak to the (now task-less) connection.
			c.pendingToken = ""
			c.credentialDelivered = false
			// #2568 (the Gate): fence the revoked worker — bump the generation so its
			// later completion/progress echoing the old generation is rejected.
			c.currentTaskGen = h.nextTaskGen()
			c.lastLeaseRenew = time.Time{}
			targets = append(targets, releaseTarget{conn: c, task: released})
		}
		c.mu.Unlock()
	}
	h.mu.RUnlock()
	return targets
}

// bookAndRevokeReleased books the SAME short failure cooldown the disconnect/ready-
// abandon paths book for each released issue and pushes the task_revoke frame to each
// still-connected relay, recording the operator's reason in the activity + hub logs.
// activityVerb is the leading label for the activity entry ("requeued by operator" or
// "yanked by operator") so the log distinguishes a plain requeue from a yank. Run
// OUTSIDE h.mu (targets already have their connection state cleared). Returns the count
// acted on. Shared by Requeue and Yank so both release identically.
func (h *ContributeWSHub) bookAndRevokeReleased(targets []releaseTarget, reason, activityVerb string) int {
	for _, tgt := range targets {
		// C4: an operator requeue releases the task — revoke its server-issued lease
		// so the released worker cannot re-adopt it via a later task_progress.
		h.revokeLeaseWithReason(identityOf(tgt.conn), tgt.task.TaskID, leaseWithdrawnReason)
		// Book the SAME short cooldown the disconnect/ready-abandon paths book, so
		// the released issue is not instantly re-offered. Only real issue tasks are
		// booked; synthetic pr-review tasks (Number == 0) must not poison an issue key.
		if tgt.task.Number > 0 {
			h.recordTaskFailureForTask(&tgt.task, false)
		}
		username := ""
		if tgt.conn.profile != nil {
			username = tgt.conn.profile.GitHubUsername
		}
		h.logger.Info("[contribute-ws] task released by operator",
			"username", username,
			"task", tgt.task.TaskID,
			"repo", tgt.task.Repo,
			"number", tgt.task.Number,
			"action", activityVerb,
			"reason", reason,
		)
		// #2568: record the operator's reason in the activity log so the release is
		// auditable (the reason rides in the Task field alongside the task id).
		h.addActivity(username, activityVerb+": "+reason, tgt.conn.role, tgt.conn.cliBackend, tgt.conn.model, tgt.conn.reasoningEffort, tgt.conn.reasoningEffortSource, tgt.task.TaskID, tgt.conn.modelSourceInfo())
		h.auditRelay(tgt.conn, agentaudit.AuditRelayTaskRevoked, &tgt.task, "reason", auditRelayText(reason))
		// Push the EXISTING task_revoke message so the relay stops cleanly and
		// re-readies. Best-effort: if the socket is already gone the disconnect path
		// has (or will) release it anyway; the cooldown above is already booked. The
		// operator's reason travels on Reason so a still-connected worker learns WHY
		// its task was released (kubestellar/hive#2568).
		if tgt.conn.ws != nil {
			_ = tgt.conn.send(WSMessage{
				Type:   "task_revoke",
				Seq:    h.nextSeq(),
				TaskID: tgt.task.TaskID,
				Reason: reason,
			})
		}
	}
	return len(targets)
}

// DisconnectContributor closes every live WebSocket session held by the given
// contributor identity and revokes any server-issued task lease it holds (H2,
// CWE-613/639). It is called by the admin revoke/trust-downgrade path so a revoked
// contributor's in-flight sessions cannot keep working, keep the #2393 token-refresh
// cycle alive, or keep saving a stale non-revoked profile after the revoke lands. It
// returns the number of sessions closed. The socket close makes each session's read
// loop return, running its normal disconnect defer (task release + cooldown). We do
// the actual Close OUTSIDE h.mu, mirroring the other broadcast-ish paths, so a slow
// socket write never stalls the hub lock.
func (h *ContributeWSHub) DisconnectContributor(contributorID, reason string) int {
	if contributorID == "" {
		return 0
	}
	var closing []*ContributorConnection
	h.mu.RLock()
	for _, c := range h.connections {
		c.mu.Lock()
		match := c.profile != nil && c.profile.ContributorID == contributorID
		var taskID string
		if match && c.currentTask != nil {
			taskID = c.currentTask.TaskID
		}
		c.mu.Unlock()
		if match {
			// Revoke any server-issued lease so a reconnect cannot re-adopt the task.
			h.revokeLeaseWithReason(identityOf(c), taskID, leaseWithdrawnReason)
			c.setAuditCloseReason("revoked")
			closing = append(closing, c)
		}
	}
	h.mu.RUnlock()

	for _, c := range closing {
		username := ""
		if c.profile != nil {
			username = c.profile.GitHubUsername
		}
		h.logger.Info("[contribute-ws] disconnecting contributor session", "username", username, "reason", reason)
		if c.ws != nil {
			// Best-effort notify then close; the read loop's defer does the release.
			_ = c.send(WSMessage{Type: "auth_failed", Seq: h.nextSeq(), Reason: reason})
			closeWithReason(c.ws, websocket.ClosePolicyViolation, reason)
		}
	}
	return len(closing)
}

// yankExcludeKey is the composite key for the per-(clanker, issue) yank self-exclusion.
// The NUL separator cannot appear in a contributor id or a "repo#number" key, so the two
// fields can never collide across a boundary.
func yankExcludeKey(contributorID, repo string, number int) string {
	return yankExcludeKeyFor(contributorID, worksource.Ref{Repo: repo, Number: number}.Key())
}

// yankExcludeKeyFor scopes a yank self-exclusion to (contributor, work item)
// using the canonical identity, so two zero-numbered external items do not
// share one exclusion (kubestellar/hive#4245).
func yankExcludeKeyFor(contributorID, itemKey string) string {
	return contributorID + "\x00" + itemKey
}

// isYankSelfExcluded reports whether repo#number is still within its brief yank
// self-exclusion window for contributorID (set the item was just yanked off this
// clanker). Expired entries are pruned lazily here. Caller must hold h.mu.
func (h *ContributeWSHub) isYankSelfExcludedLocked(contributorID, repo string, number int) bool {
	if number <= 0 {
		return false
	}
	return h.isYankSelfExcludedKeyLocked(contributorID, worksource.Ref{Repo: repo, Number: number}.Key())
}

func (h *ContributeWSHub) isYankSelfExcludedKeyLocked(contributorID, itemKey string) bool {
	if itemKey == "" || len(h.yankExclusions) == 0 {
		return false
	}
	key := yankExcludeKeyFor(contributorID, itemKey)
	exp, ok := h.yankExclusions[key]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		delete(h.yankExclusions, key)
		return false
	}
	return true
}

// RequeueContributorTask is the operator YANK control (kubestellar/hive#2568 +
// follow-up). It RELEASES every in-flight task held by contributorID back to the ready
// queue — booking the SAME short failure cooldown and BUMPING the assignment generation
// the automatic disconnect/ready-abandon paths use, so a released issue is not instantly
// re-handed to a stale worker (#2492/#2557) and a stale worker's later completion is
// fenced out (#2568, the Gate) — AND then IMMEDIATELY hands each released clanker its
// next-priority item via selectTask, so it keeps working instead of idling. The just-
// released issue is briefly self-excluded from THAT SAME clanker (yankSelfExcludeSeconds)
// so the reassignment moves it to genuinely DIFFERENT work; the issue stays offerable to
// every OTHER contributor immediately.
//
// It returns the number of sessions released and, for the LAST released connection, the
// task_assign message it was reassigned (nil when nothing admissible remained — the
// legitimate "released, now idle" fallback, i.e. the old requeue-only outcome). The name
// and the POST /api/contributors/{id}/requeue route are kept for wire/back-compat; the
// behaviour is the yank. The caller (HTTP handler) sends nothing further: this method
// already ships task_assign + delivers the credential to the relay, mirroring the ready-
// handler flow.
func (h *ContributeWSHub) RequeueContributorTask(contributorID, reason string) (released int, assigned *WSMessage) {
	if contributorID == "" {
		return 0, nil
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = defaultYankReason
	}
	targets := h.releaseHeldTasks(contributorID)
	if len(targets) == 0 {
		return 0, nil
	}
	return h.yankAndReassign(targets, reason, "yanked by operator", "reassigned by yank")
}

// PreemptContributorIssue is the claim-takeover YANK (hivecommons/hive#8380): a
// higher-ranked claimant (a human session or a hub-kicked agent) took over an
// issue a relay contributor was working, so ONLY the connection holding THAT
// issue is released and immediately handed different work — the contributor's
// other sessions are untouched. holderID is the session-scoped identity the
// claim was recorded under (identityOf). Returns the same pair as
// RequeueContributorTask.
func (h *ContributeWSHub) PreemptContributorIssue(holderID, repo string, number int, reason string) (released int, assigned *WSMessage) {
	if holderID == "" || number <= 0 {
		return 0, nil
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "preempted: claim taken over"
	}
	var targets []releaseTarget
	h.mu.RLock()
	for _, c := range h.connections {
		c.mu.Lock()
		match := identityOf(c) == holderID && c.currentTask != nil &&
			c.currentTask.Number == number && sameRepoSpelling(c.currentTask.Repo, repo)
		if match {
			released := *c.currentTask
			c.currentTask = nil
			c.currentPrompt = ""
			c.currentLabels = nil
			c.tokenMintedAt = time.Time{}
			c.pendingToken = ""
			c.credentialDelivered = false
			c.currentTaskGen = h.nextTaskGen()
			c.lastLeaseRenew = time.Time{}
			targets = append(targets, releaseTarget{conn: c, task: released})
		}
		c.mu.Unlock()
	}
	h.mu.RUnlock()
	if len(targets) == 0 {
		return 0, nil
	}
	return h.yankAndReassign(targets, reason, "preempted by claim takeover", "reassigned after preemption")
}

// sameRepoSpelling compares owner/repo forms case-insensitively and tolerates a
// bare repo name on either side (the relay task carries repoFull, ledger
// callers may pass either spelling).
func sameRepoSpelling(a, b string) bool {
	a, b = strings.ToLower(strings.TrimSpace(a)), strings.ToLower(strings.TrimSpace(b))
	if a == b {
		return true
	}
	tail := func(s string) string {
		if i := strings.LastIndex(s, "/"); i >= 0 {
			return s[i+1:]
		}
		return s
	}
	return tail(a) == tail(b) && (!strings.Contains(a, "/") || !strings.Contains(b, "/"))
}

// yankAndReassign is the shared tail of RequeueContributorTask and
// PreemptContributorIssue: book the failure cooldown + push task_revoke for
// every released session, self-exclude the released issue from that same
// clanker, and hand it its next admissible item.
func (h *ContributeWSHub) yankAndReassign(targets []releaseTarget, reason, revokeDetail, activity string) (released int, assigned *WSMessage) {
	// Book the short cooldown + push task_revoke for every released session (the original
	// requeue behaviour). The self-exclusion + reassignment below is the yank addition:
	// the clanker is immediately handed different work rather than left idle.
	released = h.bookAndRevokeReleased(targets, reason, revokeDetail)

	for _, tgt := range targets {
		contributorID := ""
		if tgt.conn.profile != nil {
			contributorID = tgt.conn.profile.ContributorID
		}
		// Briefly self-exclude the just-yanked issue from THIS clanker so its immediate
		// reassignment picks genuinely different work. Scoped to (contributor, issue) —
		// other contributors are unaffected. Synthetic pr-review tasks (Number == 0) do
		// not key an issue and are not excluded.
		if tgt.task.Number > 0 {
			h.mu.Lock()
			h.yankExclusions[yankExcludeKey(contributorID, tgt.task.Repo, tgt.task.Number)] =
				time.Now().Add(yankSelfExcludeSeconds * time.Second)
			h.mu.Unlock()
		}

		// Immediately offer the clanker its next-priority item. selectTask honours the
		// full priority order (operator-pinned → own work → label-affinity → fewer
		// failures → rest) and skips the self-excluded issue for this clanker.
		msg := h.selectTask(tgt.conn)
		assigned = msg
		if msg == nil || msg.Type == "task_unavailable" {
			// Released, but nothing else is admissible right now — the clanker is idle
			// only because the queue has no other work for it (everything held/filtered/
			// in cooldown). Record the idle reason so the ops tab can show it, exactly as
			// the ready handler does.
			if msg != nil {
				tgt.conn.mu.Lock()
				tgt.conn.noteIdleReasonLocked(msg.Reason, time.Now())
				tgt.conn.mu.Unlock()
			}
			continue
		}
		// A real task was assigned: ship it and (in auto-accept mode) deliver the
		// credential, mirroring the ready handler so the reassigned clanker starts
		// working without waiting for its next selectTask cycle.
		if tgt.conn.ws != nil {
			if err := tgt.conn.send(*msg); err != nil {
				h.logger.Warn("[contribute-ws] failed to send yank reassignment task_assign", "error", err)
				continue
			}
		}
		username := ""
		if tgt.conn.profile != nil {
			username = tgt.conn.profile.GitHubUsername
		}
		// WSMessage carries the canonical TaskKey additively (#4245); an older
		// record without one keys exactly as it always did.
		yankKey := msg.TaskKey
		if yankKey == "" {
			yankKey = worksource.Ref{Repo: msg.Repo, Number: msg.Number}.Key()
		}
		taskDesc := assignDesc(msg.Kind, yankKey, msg.Title, msg.TaskID)
		h.addActivity(username, activity, tgt.conn.role, tgt.conn.cliBackend, tgt.conn.model, tgt.conn.reasoningEffort, tgt.conn.reasoningEffortSource, taskDesc, tgt.conn.modelSourceInfo())
		h.logger.Info("[contribute-ws] clanker "+activity,
			"username", username, "task", msg.TaskID, "repo", msg.Repo, "number", msg.Number)
		if !h.requireExplicitAccept() {
			h.deliverTaskCredential(tgt.conn, "yank_reassign")
		}
	}
	return released, assigned
}

func (h *ContributeWSHub) nextSeq() int {
	h.mu.Lock()
	h.seq++
	s := h.seq
	h.mu.Unlock()
	return s
}

// nextTaskGen hands out a fresh, never-reused assignment GENERATION token
// (kubestellar/hive#2568, the Gate). It is minted for every task_assign, every
// task-adopting task_progress RESUME, and every release (disconnect, ready-abandon,
// operator requeue, lease-TTL expiry) — bumping on release is what fences a
// stale worker: the connection's currentTaskGen advances past whatever the stale
// worker still believes it holds. Monotonic (atomic, lock-free — see the taskGen
// field), so generations are strictly increasing across the life of the hub.
func (h *ContributeWSHub) nextTaskGen() uint64 {
	// Lock-free: atomic increment so this is safe to call from paths that already hold
	// h.mu (RequeueContributorTask / reclaimExpiredLeases run under h.mu.RLock). See
	// the taskGen field comment for why a mu-guarded counter would deadlock here.
	return h.taskGen.Add(1)
}

// generationAccepted reports whether a client message carrying clientGen (the
// TaskGen it echoed) may act on a connection whose current task generation is
// currentGen (kubestellar/hive#2568, the Gate). The rule:
//
//   - clientGen == 0 → an UNVERSIONED relay that never learned a generation. Accept
//     it and let the caller's pre-existing TaskID match decide, preserving backward
//     compatibility with relays that predate the lease token.
//   - clientGen == currentGen → the current owner. Accept.
//   - clientGen != currentGen → a STALE worker whose task was released/reassigned
//     (the connection's generation was bumped past it). REJECT, so its completion or
//     progress cannot overwrite the new owner's state.
//
// The caller MUST hold c.mu (currentTaskGen is read under it).
// everFenced ratchets the legacy escape (kubestellar/hive#6909). The clientGen==0
// fallback exists for unversioned relays that never learned a generation, but it
// made the Gate opt-in: ANY client could bypass fencing on every call site just by
// omitting task_gen (an absent JSON field decodes to 0, the value that disables the
// check). Once a connection has echoed a real generation it has proven it speaks the
// fenced protocol, so it may not silently downgrade itself back to unstamped for the
// rest of the session — which is the actual bug/attack shape. A true legacy client
// never sets the flag and is unaffected.
func generationAccepted(clientGen, currentGen uint64, everFenced bool) bool {
	if clientGen == 0 {
		return !everFenced
	}
	return clientGen == currentGen
}

// relayLocalTaskIDPrefix is the task id prefix the contributor relay gives the
// PR-review task it builds for itself (bin/contributor-relay.js,
// LOCAL_TASK_ID_PREFIX; kubestellar/hive#5715). The hub never assigns it: hub
// task ids start "ct-", "fix-" or "run-". Keep the two spellings identical.
const relayLocalTaskIDPrefix = "pr-review-"

// isRelayLocalTaskID reports whether taskID names a relay-local PR-review task.
// It only picks a log level; it grants and refuses nothing.
func isRelayLocalTaskID(taskID string) bool {
	return strings.HasPrefix(taskID, relayLocalTaskIDPrefix)
}

// relaySessionByKey returns the session label of the contributor's connected
// relay whose fleet row has this relay_key.
func (h *ContributeWSHub) relaySessionByKey(contributorID, relayKey string) (string, bool) {
	if h == nil || contributorID == "" || relayKey == "" {
		return "", false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, c := range h.connections {
		c.mu.Lock()
		match := c.profile != nil && c.profile.ContributorID == contributorID && fleetRelayKey(c.connID) == relayKey
		session := c.session
		c.mu.Unlock()
		if match {
			return session, true
		}
	}
	return "", false
}

// SetAssignedAgentRole applies an assignment for all of a contributor's relays.
func (h *ContributeWSHub) SetAssignedAgentRole(contributorID, assignedRole string, grants []string) {
	h.setRelayAssignedAgentRole(contributorID, "", assignedRole, nil, grants)
}

// setRelayAssignedAgentRole applies an assignment to the live relays with this
// session label, or to all of the contributor's relays when session is "".
// Every live copy of the profile takes relayRoles, so a later save from
// another relay does not write the old map back.
func (h *ContributeWSHub) setRelayAssignedAgentRole(contributorID, session, assignedRole string, relayRoles map[string]string, grants []string) {
	if h == nil || contributorID == "" {
		return
	}
	assignedRole = normalizeAgentRole(assignedRole)
	effectiveRole := effectiveAssignedAgentRole(assignedRole)
	h.mu.RLock()
	var targets []*ContributorConnection
	for _, c := range h.connections {
		c.mu.Lock()
		matches := c.profile != nil && (c.profile.ContributorID == contributorID || strings.EqualFold(c.profile.GitHubUsername, contributorID))
		c.mu.Unlock()
		if matches {
			targets = append(targets, c)
		}
	}
	h.mu.RUnlock()
	for _, c := range targets {
		c.mu.Lock()
		if c.profile != nil {
			if session == "" {
				c.profile.AssignedAgentRole = assignedRole
			}
			c.profile.RelayAgentRoles = relayRoles
			c.profile.AgentRoleGrants = append([]string(nil), grants...)
		}
		if session != "" && c.session != session {
			c.mu.Unlock()
			continue
		}
		if assignedRole == "" {
			// hivecommons/hive#26279: the owner removed the assignment. This relay
			// keeps the role it has until it reconnects; its next connect has
			// no owner assignment, so its own HIVE_AGENT_ROLE applies.
			c.assignedRole = ""
			c.mu.Unlock()
			if c.ws != nil {
				if err := c.send(WSMessage{Type: "notice", Seq: h.nextSeq(), Message: "role assignment removed: restart this relay to use its own HIVE_AGENT_ROLE"}); err != nil {
					h.logger.Warn("[contribute-ws] failed to send role assignment notice", "error", err)
				}
			}
			continue
		}
		wasClanker := c.clankerAgent
		wasByOwner := c.clankerAgentByOwner
		oldRole := c.role
		oldRoleSince := c.roleSince
		c.assignedRole = assignedRole
		c.role = effectiveRole
		if effectiveRole != oldRole {
			// A re-pointed runner is the newest of its new role for the
			// max_runners ranking, so it never displaces a runner already
			// inside that role's cap.
			c.roleSince = time.Now()
		}
		c.mu.Unlock()
		switch {
		case ownerAssignableClankerRoles[effectiveRole]:
			// hivecommons/hive#25133: an owner assignment of a ClankeR role puts
			// this connection on the ClankeR path, behind the same grant gate a
			// relay that asked for it passes.
			if ok, reason := h.roleClaimAllowedForRunner(c, effectiveRole, true); !ok {
				c.mu.Lock()
				c.role = oldRole
				c.roleSince = oldRoleSince
				c.mu.Unlock()
				h.logger.Warn("[contribute-ws] refusing owner ClankeR role assignment",
					"id", c.connID, "username", identityOf(c), "role", effectiveRole, "reason", reason)
				continue
			}
			c.mu.Lock()
			c.clankerAgent = true
			c.clankerAgentAdmitted = true
			c.clankerAgentByOwner = true
			c.mu.Unlock()
		case wasByOwner, wasClanker && effectiveRole == "":
			// The owner moved this relay off its owner-assigned ClankeR role,
			// or assigned "none (general work)" to a relay admitted through its
			// own role's grant (hivecommons/hive#26319): either way it leaves
			// the ClankeR path now. There is no grant to check for general work.
			c.mu.Lock()
			c.clankerAgent = false
			c.clankerAgentByOwner = false
			c.mu.Unlock()
		case wasClanker:
			// A live Clanker cannot be re-pointed at a role its grant does not
			// name: the admission gate runs again for the NEW role, and a refusal
			// leaves the connection on the role it was admitted for.
			if ok, reason := h.roleClaimAllowedForRunner(c, effectiveRole, true); !ok {
				c.mu.Lock()
				c.role = oldRole
				c.roleSince = oldRoleSince
				c.mu.Unlock()
				h.logger.Warn("[contribute-ws] refusing live Clanker role change",
					"id", c.connID, "username", identityOf(c), "role", effectiveRole, "reason", reason)
				continue
			}
		}
		label := effectiveRole
		if label == "" {
			label = "general work"
		}
		msg := fmt.Sprintf("role assigned: %s — your next task will be %s", label, label)
		if effectiveRole != "" {
			msg = fmt.Sprintf("role assigned: %s — your next task will be %s work", effectiveRole, effectiveRole)
		}
		if c.ws != nil {
			if err := c.send(WSMessage{Type: "notice", Seq: h.nextSeq(), Message: msg}); err != nil {
				h.logger.Warn("[contribute-ws] failed to send role assignment notice", "error", err)
			}
		}
	}
}

func (h *ContributeWSHub) SetContributorAgentRoleGrants(contributorID string, grants []string) {
	if h == nil || contributorID == "" {
		return
	}
	h.mu.RLock()
	var targets []*ContributorConnection
	for _, c := range h.connections {
		c.mu.Lock()
		matches := c.profile != nil && (c.profile.ContributorID == contributorID || strings.EqualFold(c.profile.GitHubUsername, contributorID))
		c.mu.Unlock()
		if matches {
			targets = append(targets, c)
		}
	}
	h.mu.RUnlock()
	for _, c := range targets {
		c.mu.Lock()
		if c.profile != nil {
			c.profile.AgentRoleGrants = append([]string(nil), grants...)
		}
		c.mu.Unlock()
	}
}

func (h *ContributeWSHub) SetContributorTrustTier(contributorID, tier string) {
	if h == nil || contributorID == "" {
		return
	}
	version := 0
	var history []ContributorTierChange
	if p := findContributor(contributorID); p != nil {
		version = p.Version
		history = append([]ContributorTierChange(nil), p.TierHistory...)
	}
	h.mu.RLock()
	var targets []*ContributorConnection
	for _, c := range h.connections {
		c.mu.Lock()
		matches := c.profile != nil && (c.profile.ContributorID == contributorID || strings.EqualFold(c.profile.GitHubUsername, contributorID))
		c.mu.Unlock()
		if matches {
			targets = append(targets, c)
		}
	}
	h.mu.RUnlock()
	for _, c := range targets {
		c.mu.Lock()
		if c.profile != nil {
			c.profile.TrustTier = tier
			if history != nil {
				c.profile.TierHistory = history
			}
			if version != 0 {
				c.profile.Version = version
			}
		}
		c.mu.Unlock()
	}
}

// maxWSConnections is the hub's cap on relay WebSockets, live plus still
// authenticating: contribute.max_relay_connections (default 50, clamped to
// config.MaxMaxRelayConnections; hivecommons/hive#26297). It is read on every
// dial, so a saved change applies to the next connection without a restart.
func (h *ContributeWSHub) maxWSConnections() int64 {
	if h.server != nil && h.server.deps != nil && h.server.deps.Config != nil {
		return int64(h.server.deps.Config.Contribute.EffectiveMaxRelayConnections())
	}
	return config.DefaultMaxRelayConnections
}

// wsDrainRetryAfterSeconds is the Retry-After a draining hub sends with its 503
// refusal. The replacement pod is already Ready (maxSurge=1/maxUnavailable=0);
// what the relay waits out is the Service still routing to this terminating
// pod until its endpoint is withdrawn, which takes seconds.
const wsDrainRetryAfterSeconds = "5"

func (h *ContributeWSHub) HandleWS(w http.ResponseWriter, r *http.Request) {
	// Counted from the first instruction so a drain (h.handlers.Wait) covers
	// every deferred write this handler can make — see the field comment.
	h.handlers.Add(1)
	defer h.handlers.Done()
	// hivecommons/hive#24088: once the shutdown drain has started, this pod is
	// exiting. Upgrading a reconnect here would authenticate a relay only to
	// drop it again moments later with no close frame and no
	// relay_disconnected row, so refuse before the handshake and let the relay
	// retry into the replacement pod.
	if h.draining.Load() {
		h.logger.Info("[contribute-ws] refused connection: hub is shutting down")
		w.Header().Set("Retry-After", wsDrainRetryAfterSeconds)
		http.Error(w, "hub is shutting down; reconnect shortly", http.StatusServiceUnavailable)
		return
	}
	// SECURITY (audit F9, CWE-770): the cap must count sockets that are still
	// authenticating, not just authenticated ones.
	//
	// h.connections only gains an entry after auth succeeds, so capping on it
	// alone bounded exactly the connections that had already proven who they
	// were, while leaving the pre-auth window unbounded. An unauthenticated
	// client could hold arbitrarily many sockets — each costing a goroutine, a
	// file descriptor and a read buffer for a full wsAuthTimeout — and the only
	// parties actually limited were legitimate contributors.
	h.mu.RLock()
	count := len(h.connections)
	h.mu.RUnlock()
	// Reserve the pending slot atomically as part of the admission check,
	// BEFORE the upgrade handshake. The old order (check Load(), upgrade, then
	// Add(1)) had a TOCTOU window: the 101 response reaches the client before
	// the counter moves, so a burst of dials could each pass the check against
	// the stale count and briefly push the total past the cap — observed as a
	// flake in TestF9_UnauthenticatedConnectionsCountTowardCap (#3908).
	// Add-then-check leaves no such window: once a dial completes, its slot is
	// already counted, and concurrent handlers each see the other's
	// reservation.
	if limit := h.maxWSConnections(); int64(count)+h.pendingConns.Add(1) > limit {
		h.pendingConns.Add(-1)
		// Named in the body, not logged per dial: a flood of refused dials
		// must not become a flood of log lines.
		http.Error(w, fmt.Sprintf("too many WebSocket connections (cap %d, contribute.max_relay_connections)", limit),
			http.StatusServiceUnavailable)
		return
	}
	// Held for the whole handler: a socket occupies a slot from reservation
	// until this function returns, whether it upgrades, authenticates, times
	// out, or errors. Released exactly once so no early return can leak a slot
	// and permanently shrink the cap.
	s := &wsSession{h: h}
	defer func() {
		if !s.pendingReleased {
			h.pendingConns.Add(-1)
		}
	}()

	conn, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		h.logger.Warn("ws upgrade failed", "error", err)
		return
	}
	conn.SetReadLimit(wsMaxMessageSize)
	s.conn = conn

	connID := randomHex(8)
	s.connID = connID
	h.logger.Info("[contribute-ws] new connection", "id", connID)

	nonce := randomHex(16)
	s.nonce = nonce
	if err := sendJSON(conn, WSMessage{Type: "auth_challenge", Seq: 1, Nonce: nonce}); err != nil {
		h.logger.Warn("[contribute-ws] failed to send challenge", "id", connID, "error", err)
		return
	}

	authDone := make(chan *ContributorConnection, 1)
	s.authDone = authDone
	go func() {
		select {
		case <-time.After(wsAuthTimeout):
			_ = sendJSON(conn, WSMessage{Type: "auth_failed", Reason: "Authentication timeout"})
			closeWithReason(conn, websocket.ClosePolicyViolation, "authentication timeout")
		case <-authDone:
		}
	}()

	defer s.releaseOnDisconnect()
	// Runs before releaseOnDisconnect: the frames already read are finished
	// (a pending `ready` is dropped instead) so teardown still sees a quiet
	// connection, exactly as it did when the read loop ran every handler.
	defer s.stopInbound()

	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			var closed *websocket.CloseError
			if errors.As(err, &closed) && closed.Code == websocket.CloseNormalClosure && closed.Text == relayUpdateClose {
				s.relayUpdating = true
			}
			// #7932: an oversized client frame arrives here as ErrReadLimit, and
			// gorilla has already sent the peer a 1009 close. It is not a
			// *CloseError, so IsUnexpectedCloseError below does not match it and
			// the hub used to drop the connection with NOTHING in its log while
			// the relay logged "code=1009 message too big" and reconnected into
			// the same loop. Name the bound here so both halves of that story can
			// be read side by side.
			if errors.Is(err, websocket.ErrReadLimit) {
				h.logger.Warn("[contribute-ws] contributor frame exceeded the read limit; connection closed",
					"id", connID, "limit_bytes", wsMaxMessageSize)
				return
			}
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseNormalClosure) {
				code, reason, source := websocketCloseErrorDetails(err)
				// 1006 is synthesised by gorilla when the peer's TCP connection
				// ends without a close frame (relay killed, laptop slept, NAT
				// timeout). That is the contributor's network, not a hub
				// defect, and the relay reconnects on its own; logging it at
				// WARN fed the fleet selfreport as a repeated runtime error
				// (hivecommons/hive#14163). Keep WARN for close codes that name
				// a protocol or policy problem.
				if code == websocket.CloseAbnormalClosure {
					h.logger.Info("[contribute-ws] contributor connection dropped without close frame",
						"id", connID,
						"username", s.username(),
						"close_source", source,
						"close_code", code,
						"close_reason", reason,
						"error", err)
					return
				}
				h.logger.Warn("[contribute-ws] read error",
					"id", connID,
					"username", s.username(),
					"close_source", source,
					"close_code", code,
					"close_reason", reason,
					"error", err)
			}
			return
		}

		var msg WSMessage
		if json.Unmarshal(raw, &msg) != nil {
			continue
		}

		// hivecommons/hive#26207: once the relay is registered, only the
		// liveness frames are handled on this goroutine. Every other frame is
		// handed, in arrival order, to the connection's worker (ws_inbox.go),
		// so a `ready` whose task selection waits behind the rest of the fleet
		// can no longer leave this connection's pongs unread until the
		// heartbeat loop closes it.
		if s.contributor != nil && !wsHandledOnReadLoop(msg.Type) {
			if msg.Type == "auth_response" {
				// The socket is already authenticated; a second handshake
				// answer has nothing to answer.
				h.logger.Warn("[contribute-ws] ignoring auth_response on an authenticated connection", "id", connID)
				continue
			}
			if !s.enqueueInbound(msg) {
				return
			}
			continue
		}
		if s.dispatch(msg) {
			return
		}
	}
}

// username is the connection's login for the read loop's own log lines. It
// takes the connection lock: a handler on the worker may be replacing the
// profile (handleKnowledgeState) while the read loop reports a closed socket.
func (s *wsSession) username() string {
	c := s.contributor
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return contributorUsername(c)
}

// dispatch handles one inbound frame and reports whether the connection must
// stop. Before registration it runs on the read goroutine; afterwards the
// connection's worker runs it for everything except the liveness frames
// (wsHandledOnReadLoop), one frame at a time and in arrival order, which is
// the ordering the handlers were written for.
func (s *wsSession) dispatch(msg WSMessage) (stop bool) {
	h := s.h
	switch msg.Type {
	case "auth_response":
		if s.handleAuthResponse(msg) {
			return true
		}
	case "ready":
		if s.handleReady(msg) {
			return true
		}
	case "task_accepted":
		s.handleTaskAccepted(msg)
	case "task_declined":
		s.handleTaskDeclined(msg)
	case "repo_scope":
		s.handleRepoScope(msg)
	case "task_progress":
		s.handleTaskProgress(msg)
	case "task_complete":
		s.handleTaskComplete(msg)
	case "task_failed":
		s.handleTaskFailed(msg)
	case "eval_result":
		// #22316/#22336: an eval run's terminal report. Stored in the
		// separate eval log only - never the task-run log.
		s.handleEvalResult(msg)
	case clankerReviewResultType:
		// hivecommons/hive#25133: an owner-assigned ClankeR review's result.
		s.handleClankerReviewResult(msg)
	case "standby_declare":
		s.handleStandbyDeclare(msg)
	case "standby_release":
		s.handleStandbyRelease(msg)
	case "quota_hold":
		s.handleQuotaHold(msg)
	case "login_hold":
		s.handleLoginHold(msg)
	case "task_paused":
		s.handleTaskPaused(msg)
	case "task_resumed":
		s.handleTaskResumed(msg)
	case "task_release":
		s.handleTaskRelease(msg)
	case "rework_accept":
		s.handleReworkAccept(msg)
	case "task_park":
		s.handleTaskPark(msg)
	case "task_unpark":
		s.handleTaskUnpark(msg)
	case "busy_elsewhere":
		s.handleBusyElsewhere(msg)
	case "review_round":
		s.handleReviewRound(msg)
	case "knowledge_state":
		s.handleKnowledgeState(msg)
	case "console_sharing":
		s.handleConsoleSharing(msg)
	case "console_diag":
		// #22607: stored off the read loop; never delays the frames above.
		s.handleConsoleDiag(msg)
	case "pr_open_ask":
		// hivecommons/hive#26375: a relay worker's ask for permission to
		// open its pull request, answered from the hive claim.
		s.handlePROpenAsk(msg)
	case "work_answer":
		s.handleWorkAnswer(msg)
	case "pong":
		if s.contributor != nil {
			s.contributor.mu.Lock()
			s.contributor.lastPong = time.Now()
			s.contributor.mu.Unlock()
		}

	case "ping":
		// Once registered, this reply shares the connection with the heartbeat
		// loop and the operator paths, so it MUST take the write lock; a ping that
		// somehow arrives pre-registration has no ContributorConnection and is
		// still single-writer on the bare conn.
		if s.contributor != nil {
			_ = s.contributor.send(WSMessage{Type: "pong", Seq: msg.Seq})
		} else {
			_ = sendJSON(s.conn, WSMessage{Type: "pong", Seq: msg.Seq})
		}
	default:
		if strings.HasPrefix(msg.Type, "ext_") && s.contributor != nil {
			if err := s.contributor.deliverExternal(msg); err != nil {
				h.logger.Warn("[contribute-ws] external peer frame refused", "id", s.connID, "type", msg.Type, "error", err)
				return true
			}
		}
	}
	return false
}

// wsSession is the per-socket state HandleWS threads through its phases: the
// upgraded connection, its identifiers, the auth handshake channel, the
// contributor once authenticated, and whether the pending-connection slot has
// already been handed over to h.connections (#7546).
type wsSession struct {
	h               *ContributeWSHub
	conn            *websocket.Conn
	connID          string
	nonce           string
	authDone        chan *ContributorConnection
	contributor     *ContributorConnection
	pendingReleased bool
	relayUpdating   bool // only the exact update close on this socket
	// inbound is the ordered queue of frames the connection's worker handles
	// off the read goroutine (ws_inbox.go, hivecommons/hive#26207).
	inbound wsInbound
}

// disconnectBeforeReleaseHedge, when set, runs in releaseOnDisconnect after the
// #5322 re-adoption check has decided to release a task and before the #2356
// hedge is booked. A test seam: it places "the relay resumes" exactly in the
// window the check and the booking used to race over (#22208). Never set in
// production.
var disconnectBeforeReleaseHedge atomic.Pointer[func(*WSTaskAssign)]

// releaseOnDisconnect is the teardown phase of HandleWS: it runs exactly once
// when the read loop exits, releases any task this socket still holds (unless a
// live reconnect has already re-adopted it, #5322), records the abandonment, and
// closes the socket.
func (s *wsSession) releaseOnDisconnect() {
	h := s.h
	if s.contributor != nil && s.contributor.profile != nil {
		s.contributor.stopExternalPeer()
		s.contributor.mu.Lock()
		abandonedTask := s.contributor.currentTask
		// #7317: see the `ready` path — captured under the same lock so the
		// run record can carry how long the task was held before the socket
		// died.
		abandonedTaskAt := s.contributor.runStartLocked()
		s.contributor.currentTask = nil
		// #2568: bump the generation on release so any late message from this
		// now-defunct socket carrying the old generation is fenced.
		s.contributor.currentTaskGen = h.nextTaskGen()
		s.contributor.lastLeaseRenew = time.Time{}
		s.contributor.tokenMintedAt = time.Time{}
		// #2537: clear any pending/delivered credential state with the task.
		s.contributor.pendingToken = ""
		s.contributor.credentialDelivered = false
		s.contributor.pendingExternalTask = nil
		s.contributor.mu.Unlock()

		// #5322: deregister THIS socket before deciding whether its task is
		// really abandoned. The check below asks "is some OTHER live
		// connection for this identity already holding this task?", and the
		// answer must not be able to include the connection being torn down.
		// Moved up from the tail of this defer for exactly that reason; it is
		// the same single delete of the same key, just ordered ahead of the
		// release so the two cannot observe each other.
		h.mu.Lock()
		delete(h.connections, s.connID)
		h.mu.Unlock()
		// A closed socket is not an idle worker: it must not hold its
		// contributor's turn in the round-robin (hivecommons/hive#26265).
		h.rotationRelayForget(s.contributor)

		// #5322: a socket that dies WITHOUT a close frame (an L7 proxy cutting
		// the tunnel — the 1006 flap #5090/#5310 measured) leaves this read
		// loop parked in ReadMessage, so this defer does not run when the
		// socket dies; it runs whenever the next read finally errors. The
		// relay meanwhile redials in ~1s and re-asserts its task over a NEW
		// connection, which the lease-bound resume in task_progress legitimately
		// adopts. h.connections is keyed by a random per-socket connID and the
		// hub has no notion of "this contributor's current socket", so when this
		// defer eventually fires it releases BY ISSUE a task that a live
		// connection is demonstrably still working: it books a release cooldown
		// on an in-flight issue and writes "released: connection lost" for work
		// nobody released. That is the silent drop — the hub's own record of the
		// assignment contradicted by the ghost of a socket that no longer
		// represents the contributor.
		//
		// So: release only what is still ours to release. If another LIVE
		// connection for this same identity already holds this exact task, the
		// reconnect has already reconciled and this socket is a ghost — skip the
		// release entirely. This changes nothing about a genuine departure (no
		// other connection holds the task, so the release runs exactly as
		// before, booking the same cooldown and writing the same rows —
		// deliberately leaving kubestellar/hive#5151's accounting untouched).
		if abandonedTask != nil && h.taskReadoptedByLiveConnection(s.contributor, abandonedTask) {
			h.logger.Info("[contribute-ws] disconnect release skipped: task already re-adopted on a live connection",
				"id", s.connID,
				"username", s.contributor.profile.GitHubUsername,
				"task", abandonedTask.TaskID,
				"repo", abandonedTask.Repo,
				"number", abandonedTask.Number,
			)
			abandonedTask = nil
		}

		if abandonedTask != nil {
			// #19357: Info, not Warn. This fires on every socket drop, before
			// the #7838 grace window, and most drops resume within it. The
			// Warn for a release that really stands is emitted from
			// bookAbandonmentAfterGrace once the grace has passed.
			h.logger.Info("[contribute-ws] task pending release on disconnect (grace window)",
				"id", s.connID,
				"username", s.contributor.profile.GitHubUsername,
				"task", abandonedTask.TaskID,
			)
			// #2356: a disconnect drops the issue out of activeIssues (the only
			// double-assign guard) WITHOUT recording any cooldown, so selectTask
			// could hand the SAME issue to another session in the brief reconnect
			// window (BASE_RECONNECT_DELAY_MS..MAX_RECONNECT_DELAY_MS, i.e. 1s–60s)
			// while the original relay — which keeps currentTask locally and
			// re-asserts it via task_progress on reconnect — is still working it.
			// Both sessions then reach "open a PR" and file duplicates. Book the
			// SHORT cooldown so the issue is not instantly re-admissible. The short
			// window comfortably outlasts the reconnect backoff, so the returning
			// session re-asserts and resumes (repopulating activeIssues) before the
			// cooldown lapses — which is the contract #4260 restored by renewing
			// the lease on every progress report, so a task alive longer than
			// leaseTTL is still re-adoptable. Only real issue tasks are booked —
			// synthetic pr-review tasks carry Number == 0 and must not poison an
			// issue key.
			//
			// #4260: bookReleaseCooldown rather than recordTaskFailure. The window
			// is identical; what is dropped is the consecutive-failure increment,
			// which turned three dropped sockets on one issue into a
			// quarantineCooldownHours quarantine of an issue nobody had failed.
			// The #2356 duplicate-PR guarantee lives entirely in the timestamp and
			// is unaffected.
			//
			// #7770: booked against the task's canonical identity rather than
			// repo#number, so a Linear/Jira item — Number 0, identity in Key —
			// gets the same reconnect-window hedge a GitHub issue does instead
			// of none. For a GitHub issue the key IS "repo#number", byte for
			// byte, so nothing changes there; a synthetic pr-review task has
			// no identity and is skipped by the helper, which is what the old
			// Number > 0 guard was for.
			key := abandonedTask.identityKey()
			if hook := disconnectBeforeReleaseHedge.Load(); hook != nil {
				(*hook)(abandonedTask)
			}
			h.bookReleaseCooldownKey(key)
			// hivecommons/hive#22208: the #5322 check above and the booking are
			// not atomic against a resume, which adopts the task and THEN
			// withdraws the hedge. A resume landing between the two found no
			// hedge to withdraw, and the booking then stamped an issue a live
			// connection was working. So look again now the hedge is in place:
			// both the booking and the resume's withdrawal take completedMu,
			// and whichever runs second sees the other — the resume deletes
			// this booking, or this check sees the adoption that preceded the
			// withdrawal and withdraws the hedge itself. The task was
			// re-adopted, so nothing is released and the visible booking below
			// is skipped as the check above skips it.
			if h.taskReadoptedByLiveConnection(s.contributor, abandonedTask) {
				h.clearReleaseCooldownKey(key)
				h.logger.Info("[contribute-ws] disconnect release withdrawn: task re-adopted on a live connection while the release was being booked",
					"id", s.connID,
					"username", s.contributor.profile.GitHubUsername,
					"task", abandonedTask.TaskID,
					"repo", abandonedTask.Repo,
					"number", abandonedTask.Number,
				)
			} else {
				// #7838: the VISIBLE booking — the activity row and the run-log
				// row — waits out a grace window first. The #5322 check above is
				// zero-width for a 1006: the hub processes the dead socket the
				// instant its read fails, while the relay does not even start
				// redialing for BASE_RECONNECT_DELAY_MS, so on a real blip the
				// release always won the race and every blip wrote an
				// `abandoned_disconnect` row for a task that resumed one second
				// later. The cooldown above is booked NOW regardless — it is the
				// #2356 double-assign hedge and must cover the window — but the
				// ledger waits: if a live connection re-adopts the task, or the
				// task finishes, before the deadline, nothing is written.
				h.bookAbandonmentAfterGrace(s.contributor, abandonedTask, abandonedTaskAt)
			}
		}
		h.logger.Info("[contribute-ws] disconnected", "id", s.connID, "username", s.contributor.profile.GitHubUsername)
		s.contributor.mu.Lock()
		closeReason, closedTasks := s.contributor.auditCloseReason, s.contributor.auditTasks
		s.contributor.mu.Unlock()
		if closeReason == "" {
			closeReason = "client"
		}
		h.auditRelay(s.contributor, agentaudit.AuditRelayDisconnected, nil,
			"reason", closeReason, "uptime_s", int(time.Since(s.contributor.connectedAt).Seconds()), "tasks", closedTasks)
		var reason string
		switch {
		case closeReason == "server_shutdown":
			reason = activityHiveUpgrade
		case closeReason == "client" && s.relayUpdating:
			reason = activityRelayUpdate
		}
		h.addPresence(s.contributor, "left", reason, "")
	}
	_ = s.conn.Close()
}

// disconnectAbandonGrace is how long a disconnect release waits before booking
// the abandonment visibly (#7838). It must outlast the relay's first reconnect
// attempt — BASE_RECONNECT_DELAY_MS (1 s) plus dial, TLS, auth and the resume
// task_progress — with margin for a second blip in the same flap, as observed
// live. Overridable via HIVE_CONTRIBUTE_DISCONNECT_GRACE (a Go duration; "0"
// restores the immediate booking).
const (
	defaultDisconnectAbandonGrace = 5 * time.Second
	disconnectAbandonGraceEnv     = "HIVE_CONTRIBUTE_DISCONNECT_GRACE"
	// recentlyFinishedTTL bounds the #7838 finished-task memory. It only has to
	// cover one grace window; a minute is generous and keeps the map tiny.
	recentlyFinishedTTL = time.Minute
)

// disconnectAbandonGraceNanos holds the grace window; atomic so tests can
// shrink it while a disconnect from a previous connection is still being
// processed on another goroutine. Read via disconnectAbandonGrace().
var disconnectAbandonGraceNanos = func() *atomic.Int64 {
	var v atomic.Int64
	d := defaultDisconnectAbandonGrace
	if raw := os.Getenv(disconnectAbandonGraceEnv); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil && parsed >= 0 {
			d = parsed
		}
	}
	v.Store(int64(d))
	return &v
}()

func disconnectAbandonGrace() time.Duration {
	return time.Duration(disconnectAbandonGraceNanos.Load())
}

// bookAbandonmentAfterGrace writes the activity row and the run-log row for a
// task released on disconnect (#5097/#7317), after disconnectAbandonGrace has
// passed without the task being re-adopted on a live connection (#5322) or
// finished (#7838). With a zero grace it books synchronously, exactly as the
// pre-#7838 path did.
//
// Deliberately NOT the "failed" verb: #4260 established that a dropped socket
// is not a failure of the work, and booking it as one is what turned three
// dropped sockets into a quarantine of an issue nobody had failed. This is a
// release, and it says so.
func (h *ContributeWSHub) bookAbandonmentAfterGrace(c *ContributorConnection, task *WSTaskAssign, assignedAt time.Time) {
	if h == nil || c == nil || c.profile == nil || task == nil {
		return
	}
	book := func() {
		// A hub shutting down inside the window does not need the row.
		select {
		case <-h.stopCh:
			return
		default:
		}
		if h.taskReadoptedByLiveConnection(c, task) {
			h.logger.Info("[contribute-ws] disconnect release withdrawn: task re-adopted on a live connection within the grace window (#7838)",
				"username", c.profile.GitHubUsername, "task", task.TaskID, "repo", task.Repo, "number", task.Number)
			return
		}
		if h.taskFinishedRecently(task.TaskID) {
			h.logger.Info("[contribute-ws] disconnect release withdrawn: task finished within the grace window (#7838)",
				"username", c.profile.GitHubUsername, "task", task.TaskID, "repo", task.Repo, "number", task.Number)
			return
		}
		// Info, not Warn (#23496): a release that survives the grace window
		// is the relay failing to come back, not a hub fault — #4260 already
		// established a dropped socket is not a failure of the work — and
		// the booking is recorded in the activity feed, the audit log and
		// the run log below. At Warn the slog feed filed it fleet-wide as
		// unclassified_error_repeated whenever one contributor flapped
		// (10 releases in 10m on the school hive), even though #19357 had
		// already kept resumed flaps out of the warning. The
		// withdrawn-release lines above are Info for the same reason.
		h.logger.Info("[contribute-ws] task released on disconnect",
			"username", c.profile.GitHubUsername, "task", task.TaskID, "repo", task.Repo, "number", task.Number)
		h.addActivity(c.profile.GitHubUsername, "released: connection lost",
			c.role, c.cliBackend, c.model, c.reasoningEffort, c.reasoningEffortSource, taskDescOf(task), c.modelSourceInfo())
		h.auditRelay(c, agentaudit.AuditRelayTaskAbandoned, task)
		h.appendAbandonedRun(c, task, abandonCauseDisconnect, assignedAt)
		// The relay did not come back inside the grace window: the issue
		// claim it carried is released so hive agents can take the issue
		// on their next eval cycle (hivecommons/hive#13579). The lease is
		// left in place; a late resume re-asserts the claim.
		h.releaseContributorClaimOnDisconnect(c, task, time.Now())
	}
	grace := disconnectAbandonGrace()
	if grace <= 0 {
		book()
		return
	}
	// Tracked so shutdown (and tests that swap the run-log path) can wait for
	// an in-flight booking instead of racing it.
	h.graceBookings.Add(1)
	time.AfterFunc(grace, func() {
		defer h.graceBookings.Done()
		book()
	})
}

// noteTaskFinished records that a completed/failed run row was written for a
// task id (#7838). Called from appendTaskRun; prunes stale entries as it goes.
func (h *ContributeWSHub) noteTaskFinished(taskID string, at time.Time) {
	if h == nil || taskID == "" {
		return
	}
	h.finishedMu.Lock()
	defer h.finishedMu.Unlock()
	if h.recentlyFinished == nil {
		h.recentlyFinished = make(map[string]time.Time)
	}
	for id, t := range h.recentlyFinished {
		if at.Sub(t) > recentlyFinishedTTL {
			delete(h.recentlyFinished, id)
		}
	}
	h.recentlyFinished[taskID] = at
}

// taskFinishedRecently reports whether a completed/failed run row was written
// for the task id inside recentlyFinishedTTL.
func (h *ContributeWSHub) taskFinishedRecently(taskID string) bool {
	if h == nil || taskID == "" {
		return false
	}
	h.finishedMu.Lock()
	defer h.finishedMu.Unlock()
	t, ok := h.recentlyFinished[taskID]
	return ok && time.Since(t) <= recentlyFinishedTTL
}

// relayTierPermissions is the permission set advertised on auth_ok for a trust
// tier, and recorded as the scopes of a relay_token_minted audit row.
func relayTierPermissions(tier string) []string {
	switch tier {
	case "newcomer":
		return []string{"issues:write"}
	case "contributor":
		return []string{"issues:write", "contents:write", "pulls:write"}
	case "trusted", "merger":
		return []string{"issues:write", "contents:write", "pulls:write", "checks:read"}
	case "advisor":
		return []string{"metadata:read", "pulls:read"}
	default:
		return []string{"metadata:read"}
	}
}

// handleAuthResponse is the handshake phase: it verifies the registration token
// and challenge signature, admits or refuses the contributor, and registers the
// connection. It reports stop=true when the socket must close.
func (s *wsSession) handleAuthResponse(msg WSMessage) (stop bool) {
	h := s.h
	if msg.RegistrationToken == "" {
		h.recordAuthFailure(s.conn.RemoteAddr(), "", "missing registration token", msg)
		_ = sendJSON(s.conn, WSMessage{Type: "auth_failed", Reason: "Missing registration token"})
		closeWithReason(s.conn, websocket.ClosePolicyViolation, "missing registration token")
		return true
	}

	profile, tokenFailure := authenticateContributorToken(msg.RegistrationToken, h.server.contributorTokenPolicy())

	if profile == nil {
		h.recordAuthFailure(s.conn.RemoteAddr(), msg.RegistrationToken, tokenFailure, msg)
		_ = sendJSON(s.conn, WSMessage{Type: "auth_failed", Reason: tokenFailure})
		closeWithReason(s.conn, websocket.ClosePolicyViolation, "invalid registration token")
		return true
	}

	if profile.TrustTier == "revoked" {
		h.auditRelayAs(profile.GitHubUsername, "", agentaudit.AuditRelayRejected, nil, "reason", "revoked")
		_ = sendJSON(s.conn, WSMessage{Type: "auth_failed", Reason: "Access has been revoked"})
		closeWithReason(s.conn, websocket.ClosePolicyViolation, "access has been revoked")
		return true
	}

	// #24113: a relay that has not worked out its model yet is admitted
	// pending rather than refused; settleModelPending filters the name it
	// reports later, and no work is assigned until then.
	admission := h.checkAdmission(profile, msg.CLIBackend, msg.Model, msg.ReasoningEffort, msg.FusionTier)
	modelPending := admission.modelPending
	if admission.refusal != nil {
		_ = sendJSON(s.conn, *admission.refusal)
		if admission.modelRefused {
			h.logger.Info("[contribute-ws] model rejected", "username", profile.GitHubUsername, "model", msg.Model, "backend", msg.CLIBackend, "session", sanitizeSessionLabel(msg.Session))
			h.recordRelayRejected(relayRejection{user: profile.GitHubUsername, session: msg.Session, reason: "model_not_accepted", model: msg.Model, backend: msg.CLIBackend})
			closeWithReason(s.conn, websocket.ClosePolicyViolation, "model not accepted by this hive")
		} else {
			h.logger.Info("[contribute-ws] reasoning effort rejected", "username", profile.GitHubUsername, "backend", msg.CLIBackend, "effort", msg.ReasoningEffort, "floor", admission.refusal.MinReasoningEffort)
			h.recordRelayRejected(relayRejection{user: profile.GitHubUsername, session: msg.Session, reason: "effort_below_floor", model: msg.Model, backend: msg.CLIBackend, effort: msg.ReasoningEffort})
			closeWithReason(s.conn, websocket.ClosePolicyViolation, "reasoning effort below this hive's floor")
		}
		return true
	}

	clientRole := normalizeAgentRole(msg.Role)
	assignedRole := assignedAgentRoleFor(profile, sanitizeSessionLabel(msg.Session))
	requestedRole := clientRole
	if assignedRole != "" {
		requestedRole = effectiveAssignedAgentRole(assignedRole)
	}
	// clankerAgent is the relay's request to run this role as a hive agent in
	// its Clanker. It only selects the stricter gate; admission and the runner
	// identity that follows are decided here, on the server, from the
	// authenticated profile and the live config.
	clankerAgent := msg.ClankerAgent
	// hivecommons/hive#25133: an owner-assigned ClankeR role puts this
	// connection on the ClankeR path without the relay asking for it.
	clankerAgentByOwner := false
	if !clankerAgent && assignedRole != "" && ownerAssignableClankerRoles[requestedRole] {
		probe := &ContributorConnection{profile: profile}
		if ok, reason := h.roleClaimAllowedForRunner(probe, requestedRole, true); ok {
			clankerAgent = true
			clankerAgentByOwner = true
		} else {
			// The owner's assignment no longer holds (grant or role removed).
			// Fall back to general work instead of refusing the connection.
			h.logger.Info("[contribute-ws] owner-assigned ClankeR role not admitted; general work instead",
				"username", profile.GitHubUsername, "role", requestedRole, "reason", reason)
			requestedRole = ""
		}
	}
	// hivecommons/hive#26319 (generalising hivecommons/hive#26278, which did
	// this for reviewer only): with no owner assignment, a relay that asks for
	// ANY role with HIVE_AGENT_ROLE joins the ClankeR path when its login
	// passes the same grant gate a lane worker passes (hub.clanker_agent_roles
	// plus hub.clanker_agent_grants, max_runners and the tier floor). A login
	// without the grant is refused with the gate's reason instead of falling
	// back to contributor delegation, so the same role under the same login is
	// authorised the same way on every transport. Owner "Acting as"
	// assignments keep their own paths (#25133), and a hub with no config
	// keeps the historical display-label admission below, which no grant
	// exists to prove either way.
	if !clankerAgent && assignedRole == "" && requestedRole != "" && h.hasLiveRoleConfig() {
		probe := &ContributorConnection{profile: profile}
		if ok, reason := h.roleClaimAllowedForRunner(probe, requestedRole, true); ok {
			clankerAgent = true
		} else {
			h.rejectRoleClaim(s.conn, profile, requestedRole, reason)
			return true
		}
	}
	probeContributor := &ContributorConnection{profile: profile}
	if requestedRole != "" || clankerAgent {
		if ok, reason := h.roleClaimAllowedForRunner(probeContributor, requestedRole, clankerAgent); !ok {
			h.rejectRoleClaim(s.conn, profile, requestedRole, reason)
			return true
		}
	}

	profile.LastActive = time.Now().UTC().Format(time.RFC3339)
	if msg.CLIBackend != "" {
		profile.CLIBackend = msg.CLIBackend
	}
	// hivecommons/hive#21982: the profile mirrors what THIS session reports.
	// A relay that connects without a model or effort clears the saved pair
	// rather than leaving an earlier session's value on the profile.
	profile.Model = msg.Model
	profile.ReasoningEffort = msg.ReasoningEffort
	// #22397: the effort provenance mirrors the same rule. An absent or
	// unrecognized source is stored as unknown, never inferred; an older
	// relay that never sent the field therefore reads as unknown, which is
	// what its effort value is.
	profile.ReasoningEffortSource = sanitizeReasoningEffortSource(msg.ReasoningEffortSource)
	// #23359: the model's provenance follows the same rule; resolved_model is
	// kept only for a router_alias. #25034: so is the lookup status.
	profile.ModelSource = sanitizeModelSource(msg.ModelSource)
	profile.ResolvedModel = sanitizeResolvedModel(profile.ModelSource, msg.ResolvedModel)
	profile.ResolvedModelSource = sanitizeResolvedModelSource(profile.ResolvedModel, msg.ResolvedModelSource)
	profile.ResolvedModelStatus = sanitizeResolvedModelStatus(profile.ModelSource, msg.ResolvedModelStatus)
	knowledgeLoaded := msg.KnowledgeLoaded
	knowledgeError := ""
	if knowledgeLoaded != nil {
		profile.KnowledgeLoaded = boolPtr(*knowledgeLoaded)
		knowledgeError = sanitizeKnowledgeError(msg.KnowledgeError)
		if *knowledgeLoaded {
			knowledgeError = ""
		}
		profile.KnowledgeError = knowledgeError
	}
	// #7760: the advisor pair is client text. It is re-serialized into every
	// fleet poll and lands in PR trailers, so it is HTML-stripped like every
	// other stored contributor string AND bounded the way the declared
	// capabilities are (sanitizeCapabilityField: control characters and
	// newlines collapsed, 64 runes) — a newline here would otherwise start a
	// new line inside the `— hive:` trailer. Unlike the primary it is NOT
	// checked against the accepted-models list: it reviewed the work, it did
	// not do it.
	//
	// #21934: an explicit advisor_state "disabled" also clears the advisor
	// remembered on the profile, so a contributor who turned it off is not
	// shown with the advisor of an earlier session. An unknown state with no
	// model leaves the profile as it was, exactly as before.
	adv := advisorFromMessage(msg)
	advisorModel, advisorEffort := adv.Model, adv.Effort
	if adv.Model != "" || adv.State == roleStateDisabled {
		profile.AdvisorModel = advisorModel
		profile.AdvisorEffort = advisorEffort
	}
	prewalk := prewalkFromMessage(msg)
	if msg.Team != nil && teamMetadataDeclared(*msg.Team) {
		team := sanitizeContributorTeam(*msg.Team, profile.CLIBackend)
		profile.Team = &team
	} else {
		profile.Team = nil
	}
	if profile.AvatarURL == "" {
		profile.AvatarURL = githubAvatarURL(profile.GitHubUsername)
	}
	if clientRole != "" {
		profile.PreferredRole = clientRole
	}
	_ = saveContributorProfile(profile)

	// #2547 declare half: capture the client-declared capabilities, if any.
	// A relay may report its runtime posture either as a nested
	// "capabilities" object or (for a version-only client) just a top-level
	// protocol_version; fold the latter in so it is surfaced consistently.
	// Entirely optional — a client that sends neither leaves caps nil and is
	// treated exactly as an unversioned client. Never routed/gated on.
	var caps *ContributorCapabilities
	declared := ContributorCapabilities{}
	if msg.Capabilities != nil {
		declared = *msg.Capabilities
	}
	if declared.RelayProtocolVersion == "" && msg.ProtocolVersion != "" {
		declared.RelayProtocolVersion = msg.ProtocolVersion
	}
	// Bound and clean it before it is stored: a declaration is unverified
	// client text that lives for the connection, is re-serialized into
	// every fleet poll, and lands in an operator row. Sanitizing cannot
	// reject — an over-long or messy declaration still authenticates, it
	// just cannot spill past its field. Checked AFTER sanitizing so a
	// declaration made entirely of whitespace reads as "declared nothing"
	// rather than as an empty-stringed capability set.
	declared = declared.Sanitized()
	if !declared.IsZero() {
		c := declared
		caps = &c
	}

	// #2547 (peer-compatibility criterion): compare the declared version
	// with ours and say so ONCE, at the log level the verdict deserves, so
	// "an old relay against a new hub" is legible in the hub log instead of
	// only discoverable by watching it misbehave. This is a REPORT, not a
	// gate — admission continues unchanged for every verdict, including
	// protoPeerIncompatible, because compatibility here has to be carried by
	// the defaults (there is no negotiation to carry it) and rejecting on a
	// client-declared string would strand relays written before any change.
	switch verdict := classifyPeerProtocol(declared.RelayProtocolVersion); verdict {
	case protoPeerIncompatible, protoPeerMalformed:
		h.logger.Warn("[contribute-ws] contributor protocol mismatch (advisory; client still served)",
			"contributor", profile.ContributorID, "verdict", verdict,
			"client_version", declared.RelayProtocolVersion, "hub_version", contributorProtocolVersion)
	case protoPeerOlder, protoPeerNewer:
		h.logger.Info("[contribute-ws] contributor protocol drift (advisory; client still served)",
			"contributor", profile.ContributorID, "verdict", verdict,
			"client_version", declared.RelayProtocolVersion, "hub_version", contributorProtocolVersion)
	}

	now := time.Now()
	contributor := &ContributorConnection{
		ws:                    s.conn,
		connID:                s.connID,
		profile:               profile,
		registrationTokenHash: sha256Hex(msg.RegistrationToken),
		cliBackend:            msg.CLIBackend,
		session:               sanitizeSessionLabel(msg.Session),
		model:                 msg.Model,
		reasoningEffort:       msg.ReasoningEffort,
		fusionTier:            sanitizeCapabilityField(sanitizeString(msg.FusionTier)),
		reasoningEffortSource: sanitizeReasoningEffortSource(msg.ReasoningEffortSource),
		modelSource:           profile.ModelSource,
		resolvedModel:         profile.ResolvedModel,
		resolvedModelSource:   profile.ResolvedModelSource,
		resolvedModelStatus:   profile.ResolvedModelStatus,
		knowledgeLoaded:       knowledgeLoaded,
		knowledgeError:        knowledgeError,
		advisorModel:          advisorModel,
		advisorEffort:         advisorEffort,
		advisorState:          adv.State,
		reportsRoleStates:     reportsRoleStates(msg),
		prewalk:               prewalk,
		role:                  requestedRole,
		clientRole:            clientRole,
		assignedRole:          assignedRole,
		clankerAgent:          clankerAgent,
		clankerAgentAdmitted:  clankerAgent,
		clankerAgentByOwner:   clankerAgentByOwner,
		connectedAt:           now,
		roleSince:             now,
		lastPong:              now,
		capabilities:          caps,
		relayVersion:          declared.RelayVersion,
		relayVersionLastSeen:  time.Now(),
	}
	if modelPending {
		contributor.modelPendingSince = contributor.connectedAt
		h.logger.Info("[contribute-ws] admitted without a model; no work until it reports an accepted one",
			"username", profile.GitHubUsername, "limit", contributeModelPendingLimit)
	}

	// Hand the slot over from the pending counter to h.connections
	// under the same lock, so the connection is counted exactly once
	// and the total never dips (which would briefly let the cap be
	// exceeded) nor double-counts (which would halve it). The deferred
	// Add(-1) in HandleWS is disarmed by this flag.
	//
	// hivecommons/hive#24088: a socket that upgraded before the shutdown
	// drain but authenticates after it is not in the drain's snapshot, so it
	// is refused here with the drain's own close. The flag is read under
	// h.mu, and DrainForShutdown sets it before taking h.mu for its
	// snapshot, so every registration is either in that snapshot or sees the
	// flag. s.contributor stays nil on refusal, so releaseOnDisconnect has no
	// relay to release or audit.
	h.mu.Lock()
	if h.draining.Load() {
		h.mu.Unlock()
		h.logger.Info("[contribute-ws] refused authentication: hub is shutting down",
			"id", s.connID, "username", profile.GitHubUsername)
		closeWithReason(s.conn, websocket.CloseServiceRestart, wsDrainReason)
		return true
	}
	// The probe above counted the live runners without the lock, so two
	// runners authenticating at once could both see room under a max_runners
	// cap. Re-count here, under the same write lock that registers the
	// connection, so the count and the registration are one step.
	if clankerAgent && requestedRole != "" {
		if reason := h.clankerRunnerCapReasonLocked(profile.GitHubUsername, requestedRole, contributor); reason != "" {
			h.mu.Unlock()
			h.rejectRoleClaim(s.conn, profile, requestedRole, reason)
			return true
		}
	}
	h.connections[s.connID] = contributor
	h.mu.Unlock()
	s.contributor = contributor
	if !s.pendingReleased {
		s.pendingReleased = true
		h.pendingConns.Add(-1)
	}

	perms := relayTierPermissions(profile.TrustTier)

	announcement := (*config.ContributeAnnouncement)(nil)
	needsDecisionLabel := (config.HubConfig{}).ContributeNeedsDecisionLabelOrDefault()
	var managedRepos []string
	var relayVersionFloorWarning string
	if h.server != nil {
		announcement = h.server.activeContributeAnnouncement()
		if h.server.deps != nil && h.server.deps.Config != nil {
			needsDecisionLabel = h.server.deps.Config.HubView().ContributeNeedsDecisionLabelOrDefault()
			managedRepos = qualifiedManagedRepos(h.server.deps.Config)
			// Check relay version against configured floor.
			minRelayVersion := h.server.deps.Config.HubView().ContributeMinRelayVersion
			if RelayVersionBelowFloor(declared.RelayVersion, minRelayVersion) {
				relayVersionFloorWarning = fmt.Sprintf("Your relay version %q is below this hub's minimum required version %q. Please update your relay to the latest release.", declared.RelayVersion, minRelayVersion)
				h.logger.Info("[contribute-ws] relay below version floor",
					"username", profile.GitHubUsername,
					"relay_version", declared.RelayVersion,
					"floor", minRelayVersion)
			}
		}
	}
	if err := s.contributor.send(WSMessage{
		Type:          "auth_ok",
		Seq:           h.nextSeq(),
		ContributorID: profile.ContributorID,
		TrustTier:     profile.TrustTier,
		Permissions:   perms,
		Role:          requestedRole,
		// #2567: advertise the protocol version and the server capability
		// set so a client can learn what this deployed hub supports without
		// probing. Additive — an existing client ignores these unknown fields.
		ProtocolVersion:          contributorProtocolVersion,
		ServerCapabilities:       h.advertisedServerCapabilities(),
		TaskPauseMaxHoldS:        int(h.taskPauseMaxHold() / time.Second),
		ConnectionID:             s.connID,
		RelayVersionFloorWarning: relayVersionFloorWarning,
		// #7932: state the read limit rather than enforcing it silently.
		MaxMessageBytes:              wsMaxMessageSize,
		Announcement:                 announcement,
		ContributeNeedsDecisionLabel: &needsDecisionLabel,
		ManagedRepos:                 managedRepos,
		HelpLinks:                    h.server.contributeHelpLinks(),
		HiveName:                     h.server.contributeHiveName(),
		AuditShareRequested:          h.server.contributeAuditShareRequest(),
	}); err != nil {
		h.logger.Warn("[contribute-ws] failed to send auth_ok", "username", profile.GitHubUsername, "error", err)
		return true
	}
	// #22607: an older relay cannot send console diagnostics; say so in the
	// store, so a read for it reports an unsupported client, not silence.
	h.noteConsoleClient(s.contributor)
	if caps != nil && caps.DeclaresCapability(capExtExecOMP) {
		if h.server != nil && h.server.externalExecLinked(extExecEngineOMP) {
			s.contributor.startExternalPeer(context.Background(), h, strings.TrimSpace(msg.Incarnation), strings.TrimSpace(msg.WorkbenchVersion))
		}
	}

	s.deliverPendingOperatorMessages()

	h.lastRelayConnectNanos.Store(time.Now().UnixNano())
	h.auditRelay(s.contributor, agentaudit.AuditRelayConnected, nil,
		"backend", auditRelayText(msg.CLIBackend), "model", auditRelayText(msg.Model), "tier", profile.TrustTier,
		"relay_version", auditRelayText(declared.RelayProtocolVersion),
		"relay_started_at", auditRelayText(declared.RelayStartedAt),
		"model_exception", h.admittedByModelException(profile, msg.Model, msg.CLIBackend, msg.ReasoningEffort, msg.FusionTier))

	h.logger.Info("[contribute-ws] authenticated",
		"id", s.connID,
		"username", profile.GitHubUsername,
		"tier", profile.TrustTier,
		"cli", msg.CLIBackend,
		"role", requestedRole,
	)
	h.addPresence(s.contributor, "joined", msg.ReconnectReason, msg.PreviousConnectionID)

	select {
	case s.authDone <- s.contributor:
	default:
	}

	// Count a PROTOCOL-level Pong as liveness, exactly as the JSON
	// "pong" case below does (kubestellar/hive#5090). Now that the hub
	// emits real Ping control frames, a relay that answers only those —
	// which is what any conforming WebSocket client does automatically,
	// with no relay code at all — must not be false-timed-out by the
	// heartbeat sweep. gorilla invokes this handler from ReadMessage on
	// the read goroutine, which holds neither mu nor writeMu here, so
	// taking mu introduces no re-entrancy.
	s.contributor.ws.SetPongHandler(func(string) error {
		s.contributor.mu.Lock()
		s.contributor.lastPong = time.Now()
		s.contributor.mu.Unlock()
		return nil
	})

	go h.heartbeatLoop(s.contributor)

	return false
}

func (s *wsSession) handleStandbyDeclare(msg WSMessage) {
	if s.contributor == nil {
		return
	}
	// #24113: standby_declare names the model too; a refused relay's socket
	// is already closed.
	if s.settleModelPending(msg, time.Now()) {
		return
	}
	s.recheckReportedModel(msg)
	standby := msg.Standby
	if standby == nil {
		standby = &WSStandby{}
	}
	lanes := normalizeStandbyLanes(standby.Lanes)
	now := time.Now().UTC()
	accepted := make([]WSStandbyLane, 0, len(lanes))
	rejected := []WSStandbyLane{}
	config := standbyConfigFromConnection(s.contributor)
	key := standbyOutcomeKey(s.contributor.profile.GitHubUsername, config)
	if suspended, _ := s.h.standbySuspended(key); suspended {
		s.contributor.mu.Lock()
		s.contributor.standbyDeclared = true
		s.contributor.mu.Unlock()
		for _, lane := range lanes {
			rejected = append(rejected, WSStandbyLane{Lane: lane, Reason: string(standbypkg.ReasonSuspended)})
		}
		_ = s.contributor.send(WSMessage{Type: "standby_ack", Seq: msg.Seq, Standby: &WSStandby{Rejected: rejected}})
		return
	}
	s.contributor.mu.Lock()
	s.contributor.standbyDeclared = true
	if s.contributor.standby == nil {
		s.contributor.standby = map[string]StandbyConnectionState{}
	}
	for _, lane := range lanes {
		s.contributor.standby[lane] = StandbyConnectionState{
			Lane:            lane,
			CLIBackend:      s.contributor.cliBackend,
			Model:           s.contributor.model,
			ReasoningEffort: s.contributor.reasoningEffort,
			AdvisorModel:    s.contributor.advisorModel,
			AdvisorEffort:   s.contributor.advisorEffort,
			MaxConcurrent:   standby.MaxConcurrent,
			DailyCap:        standby.DailyCap,
			UpdatedAt:       now,
		}
		accepted = append(accepted, WSStandbyLane{Lane: lane, Reason: "accepted"})
	}
	s.contributor.mu.Unlock()
	_ = s.contributor.send(WSMessage{
		Type: "standby_ack",
		Seq:  msg.Seq,
		Standby: &WSStandby{
			Accepted: accepted,
			Rejected: rejected,
		},
	})
}

func (s *wsSession) handleStandbyRelease(msg WSMessage) {
	if s.contributor == nil {
		return
	}
	lanes := []string(nil)
	if msg.Standby != nil {
		lanes = normalizeStandbyLanes(msg.Standby.Lanes)
	}
	s.contributor.mu.Lock()
	if len(lanes) == 0 || (len(lanes) == 1 && lanes[0] == "all") {
		s.contributor.standby = nil
	} else {
		for _, lane := range lanes {
			delete(s.contributor.standby, lane)
		}
	}
	if len(s.contributor.standby) == 0 {
		s.contributor.standbyDeclared = false
	}
	s.contributor.mu.Unlock()
	_ = s.contributor.send(WSMessage{Type: "standby_ack", Seq: msg.Seq})
}

// handleQuotaHold records the relay's report that its quota guard has started
// or stopped holding all work (capability quota_hold_v1). The relay sends
// State "held" when it starts withholding `ready` for quota and "released"
// when it is about to ask again; any other value reads as released, which is
// what a hub that never heard the message assumes. The flag only feeds
// RoleCoverage: it changes no lease, no assignment and no standby state, and
// the relay still declines a pushed assignment on its own while held.
func (s *wsSession) handleQuotaHold(msg WSMessage) {
	if s.contributor == nil {
		return
	}
	held := strings.EqualFold(strings.TrimSpace(msg.State), "held")
	s.contributor.mu.Lock()
	changed := s.contributor.quotaHeld != held
	s.contributor.quotaHeld = held
	if changed && held {
		s.contributor.quotaHeldAt = time.Now()
	}
	s.contributor.mu.Unlock()
	if changed {
		reason := strings.TrimSpace(msg.Reason)
		if len(reason) > 64 {
			reason = reason[:64]
		}
		s.h.logger.Info("[contribute-ws] contributor relay quota hold changed",
			"id", s.contributor.connID,
			"username", contributorUsername(s.contributor),
			"held", held,
			"reason", reason)
	}
	// The relay's report and the hub's own quota hold do not fight
	// (contribute_quota_hold.go): while either says held the contributor is
	// held. A relay that says its hold is over ends a hub hold whose length
	// the hub only guessed; one carrying the provider's stated reset stands.
	if changed && !held && s.h.releaseGuessedContributorQuotaHold(identityOf(s.contributor), time.Now()) {
		s.h.logger.Info("[contribute-ws] "+contributorQuotaHoldReason+" ended: the relay reported its own quota hold released",
			"username", contributorUsername(s.contributor))
	}
}

// handleLoginHold records the relay's report that an expired login has started
// or stopped holding all work (capability login_hold_v1). State "held" with a
// Login of "github" or "ai_tool" starts it; any other State reads as released.
// Like handleQuotaHold it only feeds RoleCoverage and changes no lease,
// assignment or standby state.
func (s *wsSession) handleLoginHold(msg WSMessage) {
	if s.contributor == nil {
		return
	}
	held := strings.EqualFold(strings.TrimSpace(msg.State), "held")
	login := loginHoldAIToolValue
	if strings.EqualFold(strings.TrimSpace(msg.Login), loginHoldGitHubValue) {
		login = loginHoldGitHubValue
	}
	s.contributor.mu.Lock()
	changed := s.contributor.loginHeld != held
	s.contributor.loginHeld = held
	if held {
		s.contributor.loginHeldLogin = login
		if changed {
			s.contributor.loginHeldAt = time.Now()
		}
	} else {
		s.contributor.loginHeldLogin = ""
	}
	s.contributor.mu.Unlock()
	if changed {
		s.h.logger.Info("[contribute-ws] contributor relay login hold changed",
			"id", s.contributor.connID,
			"username", contributorUsername(s.contributor),
			"held", held,
			"login", login)
	}
}

// handleBusyElsewhere records the relay's report that it has started or
// finished working a task from another hive it is subscribed to (capability
// busy_elsewhere_v1). The relay sends State "busy" when such a task starts and
// "clear" when it ends; any other value reads as clear, which is what a hub
// that never heard the message assumes. The flag only feeds RoleCoverage: it
// changes no lease, assignment or standby state here.
func (s *wsSession) handleBusyElsewhere(msg WSMessage) {
	if s.contributor == nil {
		return
	}
	busy := strings.EqualFold(strings.TrimSpace(msg.State), "busy")
	s.contributor.mu.Lock()
	changed := s.contributor.busyElsewhere != busy
	s.contributor.busyElsewhere = busy
	s.contributor.mu.Unlock()
	if changed {
		s.logBusyElsewhereChange(busy, msg.Since, "relay")
	}
}

// logBusyElsewhereChange is the one log line for a busy_elsewhere transition.
// since is client-supplied, so it is bounded like quota_hold's reason; source
// names who cleared it ("relay" for the relay's own frame, "ready" when the
// relay asked this hub for work).
func (s *wsSession) logBusyElsewhereChange(busy bool, since, source string) {
	since = strings.TrimSpace(since)
	if len(since) > 40 {
		since = since[:40]
	}
	s.h.logger.Info("[contribute-ws] contributor relay busy on another hive changed",
		"id", s.contributor.connID,
		"username", contributorUsername(s.contributor),
		"busy_elsewhere", busy,
		"since", since,
		"source", source)
}

// handleReviewRound records the relay's report that its own PR review round has
// started ("active") or ended (any other State), capability review_round_v1
// (hivecommons/hive#28138). The round is no task of this hub's, so this only
// feeds the fleet card: it changes no lease, claim, assignment, coverage or
// offer. Since is client-supplied; one that is missing, malformed or in the
// future falls back to the time of receipt.
func (s *wsSession) handleReviewRound(msg WSMessage) {
	if s.contributor == nil {
		return
	}
	active := strings.EqualFold(strings.TrimSpace(msg.State), "active")
	var since time.Time
	if active {
		since = time.Now()
		if at, err := time.Parse(time.RFC3339, strings.TrimSpace(msg.Since)); err == nil && at.Before(since) {
			since = at
		}
	}
	s.contributor.mu.Lock()
	changed := s.contributor.reviewRound != active
	if changed {
		s.contributor.reviewRound = active
		s.contributor.reviewRoundAt = since
	}
	s.contributor.mu.Unlock()
	if changed {
		s.h.logger.Info("[contribute-ws] contributor relay review round changed",
			"id", s.contributor.connID,
			"username", contributorUsername(s.contributor),
			"active", active)
	}
}

func normalizeStandbyLanes(lanes []string) []string {
	if len(lanes) == 0 {
		return []string{"all"}
	}
	out := make([]string, 0, len(lanes))
	seen := map[string]struct{}{}
	for _, lane := range lanes {
		lane = strings.ToLower(strings.TrimSpace(lane))
		if lane == "" {
			continue
		}
		if len(lane) > 64 {
			lane = lane[:64]
		}
		if _, ok := seen[lane]; ok {
			continue
		}
		seen[lane] = struct{}{}
		out = append(out, lane)
	}
	if len(out) == 0 {
		return []string{"all"}
	}
	return out
}

func standbyDispatchKey(contributor, lane string) string {
	return strings.ToLower(strings.TrimSpace(contributor)) + "\x00" + strings.ToLower(strings.TrimSpace(lane))
}

func (h *ContributeWSHub) standbyDispatchWindow(contributor, lane string, now time.Time) []time.Time {
	if h == nil {
		return nil
	}
	key := standbyDispatchKey(contributor, lane)
	cutoff := now.Add(-rateLimitDayWindow)
	h.standbyMu.Lock()
	defer h.standbyMu.Unlock()
	if h.standbyDispatches == nil {
		h.standbyDispatches = map[string][]time.Time{}
	}
	times := h.standbyDispatches[key]
	kept := times[:0]
	for _, at := range times {
		if !at.Before(cutoff) {
			kept = append(kept, at)
		}
	}
	if len(kept) == 0 {
		delete(h.standbyDispatches, key)
		return nil
	}
	h.standbyDispatches[key] = kept
	return append([]time.Time(nil), kept...)
}

func (h *ContributeWSHub) recordStandbyDispatch(contributor, lane string, at time.Time) {
	if h == nil {
		return
	}
	key := standbyDispatchKey(contributor, lane)
	h.standbyMu.Lock()
	if h.standbyDispatches == nil {
		h.standbyDispatches = map[string][]time.Time{}
	}
	h.standbyDispatches[key] = append(h.standbyDispatches[key], at)
	h.standbyMu.Unlock()
}

// QualifiedStandbyCounts is the M in each paused lane's "N waiting, M qualify".
//
// laneItems carries each lane's queued work, keyed by lane, so the count can
// honour the item tiers of RFC #7629 S7. It may be nil: with the owner's
// item-tier list empty — the shipped state — item-tier matching is not in
// force, the queue is not consulted at all, and this is the S4 count unchanged.
func (h *ContributeWSHub) QualifiedStandbyCounts(lanes []string, laneItems map[string][]standbypkg.Item) map[string]int {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil || len(lanes) == 0 {
		return nil
	}
	cfg := h.server.deps.Config
	tiers := standbyTierMapFromConfig(cfg.HubView().StandbyModelTiers)
	itemTiers := standbyItemTiersFromConfig(cfg.HubView().StandbyItemTiers)
	out := make(map[string]int, len(lanes))
	now := time.Now()
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, lane := range lanes {
		agentCfg := cfg.Agents[lane]
		standbyCfg := agentCfg.Standby
		if standbyCfg == nil || !standbyCfg.IsStandbyEnabled() {
			continue
		}
		policy := standbypkg.LanePolicy{
			Floor:    standbypkg.NormalizeTier(standbyCfg.StandbyFloor()),
			DailyCap: standbyCfg.StandbyDailyCap(),
		}
		candidates := make([]standbypkg.Candidate, 0, len(h.connections))
		for _, conn := range h.connections {
			if conn == nil || conn.profile == nil {
				continue
			}
			conn.mu.Lock()
			state, ok := conn.standby[lane]
			if !ok {
				state, ok = conn.standby["all"]
			}
			conn.mu.Unlock()
			if !ok {
				continue
			}
			candidateConfig := standbyConfigFromState(state)
			suspended, _ := h.standbySuspended(standbyOutcomeKey(conn.profile.GitHubUsername, candidateConfig))
			candidate := standbypkg.Candidate{
				Contributor: conn.profile.GitHubUsername,
				Approved:    cfg.HubView().IsStandbyContributorApproved(conn.profile.GitHubUsername),
				Suspended:   suspended,
				Dispatches:  h.standbyDispatchWindow(conn.profile.GitHubUsername, lane, now),
				Config:      candidateConfig,
			}
			candidates = append(candidates, candidate)
		}
		queue := itemTiers.LaneQueue(laneItems[lane], standbyProposeItemTier)
		out[lane] = standbypkg.QualifiedCountForQueue(candidates, policy, queue, tiers, now)
	}
	return out
}

// standbyItemTiersFromConfig builds the owner's authoritative item-tier list.
//
// A list that does not validate yields the EMPTY list, matching
// standbyTierMapFromConfig: the config loader rejects such a list at boot, so
// reaching here means a Config assembled some other way, and an empty list is
// the safe reading of "the owner has not said which items are donatable".
func standbyItemTiersFromConfig(entries []config.StandbyItemTier) standbypkg.ItemTiers {
	itemEntries := make([]standbypkg.ItemTierEntry, 0, len(entries))
	for _, entry := range entries {
		itemEntries = append(itemEntries, standbypkg.ItemTierEntry{
			Repo:   entry.Repo,
			Label:  entry.Label,
			Tier:   standbypkg.NormalizeTier(entry.Tier),
			Signal: entry.Signal,
		})
	}
	items, err := standbypkg.NewItemTiers(itemEntries)
	if err != nil {
		return standbypkg.ItemTiers{}
	}
	return items
}

// standbyProposeItemTier is the classifier's non-authoritative tier candidate
// for an item. It is carried into the match for logging and decides nothing:
// ItemTiers.Match answers from the owner's list alone.
func standbyProposeItemTier(item standbypkg.Item) standbypkg.Tier {
	return standbypkg.NormalizeTier(classify.ProposeStandbyItemTierFromLabels(item.Labels).Tier)
}

// standbyLaneItems projects the dispatchable admission queue into the per-lane
// item lists QualifiedStandbyCounts takes. Its lane and held-item filters match
// standbyDispatchItem so the tile counts only work dispatch can offer.
func standbyLaneItems(lanes []string, queue []ReadyQueueItem) map[string][]standbypkg.Item {
	if len(lanes) == 0 || queue == nil {
		return nil
	}
	out := make(map[string][]standbypkg.Item, len(lanes))
	for _, lane := range lanes {
		items := make([]standbypkg.Item, 0, len(queue))
		for _, item := range queue {
			if item.Held || !strings.EqualFold(strings.TrimSpace(item.Lane), lane) {
				continue
			}
			items = append(items, standbypkg.Item{Repo: item.Repo, Labels: item.Labels})
		}
		out[lane] = items
	}
	return out
}

func (h *ContributeWSHub) SuspendedStandbyCounts(lanes []string) map[string]int {
	if h == nil || len(lanes) == 0 {
		return nil
	}
	out := make(map[string]int, len(lanes))
	laneSet := map[string]bool{}
	for _, lane := range lanes {
		laneSet[lane] = true
	}
	byKey := map[string][]standbypkg.Outcome{}
	keyLane := map[string]string{}
	h.completedMu.Lock()
	for _, rec := range h.standbyOutcomes {
		if rec.Key == "" {
			continue
		}
		byKey[rec.Key] = append(byKey[rec.Key], rec)
		if rec.Lane != "" {
			keyLane[rec.Key] = rec.Lane
		}
	}
	h.completedMu.Unlock()
	for key, rows := range byKey {
		lane := keyLane[key]
		if !laneSet[lane] {
			continue
		}
		if suspended, _ := standbypkg.SuspendState(rows, standbypkg.DefaultSuspendThreshold); suspended {
			out[lane]++
		}
	}
	return out
}

func standbyTierMapFromConfig(entries []config.StandbyModelTier) standbypkg.TierMap {
	tierEntries := make([]standbypkg.TierEntry, 0, len(entries))
	for _, entry := range entries {
		tierEntries = append(tierEntries, standbypkg.TierEntry{
			Config: standbypkg.Configuration{
				Backend:         entry.Backend,
				Model:           entry.Model,
				ReasoningEffort: entry.ReasoningEffort,
				AdvisorModel:    entry.AdvisorModel,
				AdvisorEffort:   entry.AdvisorReasoningEffort,
			},
			Tier: standbypkg.NormalizeTier(entry.Tier),
		})
	}
	tiers, err := standbypkg.NewTierMap(tierEntries)
	if err != nil {
		return standbypkg.TierMap{}
	}
	return tiers
}

func (s *wsSession) handleKnowledgeState(msg WSMessage) {
	if s.contributor == nil || msg.KnowledgeLoaded == nil {
		return
	}
	loaded := *msg.KnowledgeLoaded
	errText := sanitizeKnowledgeError(msg.KnowledgeError)
	if loaded {
		errText = ""
	}

	c := s.contributor
	username := ""
	c.mu.Lock()
	c.knowledgeLoaded = boolPtr(loaded)
	c.knowledgeError = errText
	if c.profile != nil {
		c.profile.KnowledgeLoaded = boolPtr(loaded)
		c.profile.KnowledgeError = errText
		username = c.profile.GitHubUsername
	}
	c.mu.Unlock()
	if username == "" {
		return
	}
	profile, err := saveContributorKnowledgeState(username, loaded, errText)
	if err != nil {
		// The self-report classifier keys on the message text, so the cause
		// goes in the message too (hivecommons/hive#23264); a bare message
		// filed every distinct failure under one unclassifiable issue.
		s.h.logger.Warn("[contribute-ws] failed to persist contributor knowledge state: "+err.Error(),
			"username", username, "error", err)
		return
	}
	if profile != nil {
		c.mu.Lock()
		if c.profile != nil && c.profile.GitHubUsername == username {
			c.profile = profile
		}
		c.mu.Unlock()
	}
}

// saveContributorKnowledgeState records the latest knowledge state reported by
// the contributor. The two fields are overwritten from the newest frame, so the
// update runs under the profile save lock instead of a load-then-CAS loop: a
// contributor with busy sessions kept losing that race and logged a version
// conflict on every frame (hivecommons/hive#24150). An unchanged state skips
// the write, so repeated frames no longer bump the profile version either.
func saveContributorKnowledgeState(username string, loaded bool, errText string) (*ContributorProfile, error) {
	return updateContributorProfile(username, func(p *ContributorProfile) bool {
		if p.KnowledgeLoaded != nil && *p.KnowledgeLoaded == loaded && p.KnowledgeError == errText {
			return false
		}
		p.KnowledgeLoaded = boolPtr(loaded)
		p.KnowledgeError = errText
		return true
	})
}

func cloneContributorProfileForSave(p *ContributorProfile) *ContributorProfile {
	if p == nil {
		return nil
	}
	cp := *p
	if p.KnowledgeLoaded != nil {
		v := *p.KnowledgeLoaded
		cp.KnowledgeLoaded = &v
	}
	if p.LastCompletedTask != nil {
		v := *p.LastCompletedTask
		cp.LastCompletedTask = &v
	}
	if p.CurrentTask != nil {
		v := *p.CurrentTask
		cp.CurrentTask = &v
	}
	cp.TierHistory = append([]ContributorTierChange(nil), p.TierHistory...)
	cp.LabelInterests = append([]string(nil), p.LabelInterests...)
	cp.AgentRoleGrants = append([]string(nil), p.AgentRoleGrants...)
	cp.Specializations = append([]string(nil), p.Specializations...)
	cp.Collaborators = append([]CollaboratorRecord(nil), p.Collaborators...)
	cp.ActiveTasks = append([]WSTaskAssign(nil), p.ActiveTasks...)
	return &cp
}

func refreshConnectionContributorProfile(dst, saved *ContributorProfile) {
	if dst == nil || saved == nil {
		return
	}
	dst.TrustTier = saved.TrustTier
	dst.TierHistory = append([]ContributorTierChange(nil), saved.TierHistory...)
	dst.TasksCompleted = saved.TasksCompleted
	dst.TasksWithPR = saved.TasksWithPR
	dst.TasksFailed = saved.TasksFailed
	dst.LastActive = saved.LastActive
	if saved.LastCompletedTask != nil {
		taskCopy := *saved.LastCompletedTask
		dst.LastCompletedTask = &taskCopy
	} else {
		dst.LastCompletedTask = nil
	}
	dst.Version = saved.Version
}

func saveConnectionContributorProfile(c *ContributorConnection, update func(*ContributorProfile) bool) (string, bool, error) {
	if c == nil {
		return "", false, nil
	}
	var username string
	var lastErr error
	for attempt := 0; attempt < contributorProfileSaveAttempts; attempt++ {
		var profile *ContributorProfile
		var promoted bool
		if attempt == 0 {
			c.mu.Lock()
			if c.profile == nil {
				c.mu.Unlock()
				return "", false, nil
			}
			promoted = update(c.profile)
			profile = cloneContributorProfileForSave(c.profile)
			username = profile.GitHubUsername
			c.mu.Unlock()
		} else {
			if username == "" {
				return "", false, lastErr
			}
			var err error
			profile, err = loadContributorProfile(username)
			if err != nil {
				return username, false, err
			}
			promoted = update(profile)
		}
		if err := saveContributorProfile(profile); err != nil {
			if errors.Is(err, errProfileConflict) {
				lastErr = err
				continue
			}
			return username, false, err
		}
		c.mu.Lock()
		if c.profile != nil && strings.EqualFold(c.profile.GitHubUsername, username) {
			refreshConnectionContributorProfile(c.profile, profile)
		}
		c.mu.Unlock()
		return username, promoted, nil
	}
	return username, false, lastErr
}

// handleReady is the dispatch phase: a contributor with no task asks for work
// and receives a selected task (or a no-work notice). stop=true closes the socket.
func (s *wsSession) handleReady(msg WSMessage) (stop bool) {
	h := s.h
	if s.contributor == nil {
		return false
	}
	if s.settleModelPending(msg, time.Now()) {
		return true
	}
	// #24191: the model a relay names on this ready is the one the task it is
	// handed will run on, so it goes through the filter again.
	s.recheckReportedModel(msg)
	s.contributor.mu.Lock()
	// #12805: the scope version this ready was sent under; selection only
	// proceeds when it matches the acknowledged scope (0 = not stated).
	s.contributor.readyScopeVersion = msg.ScopeVersion
	// Record the relay version and last-seen time from the ready message.
	// This lets the hub track which release each relay instance is running.
	if msg.RelayVersion != "" {
		s.contributor.relayVersion = msg.RelayVersion
		s.contributor.relayVersionLastSeen = time.Now()
	}
	// A relay asks for work only when it holds no task, so a ready also says
	// it is no longer busy on another hive (busy_elsewhere_v1). Clearing here
	// means a lost "clear" frame cannot keep the relay out of coverage once it
	// is back asking this hub.
	// A fix-only ready from a relay that still holds its primary task asks
	// for rework alongside that task (#24549); it must not release it.
	keepTask := msg.FixOnly && s.contributor.currentTask != nil
	var wasBusyElsewhere bool
	var abandoned *WSTaskAssign
	if !keepTask {
		wasBusyElsewhere = s.contributor.busyElsewhere
		s.contributor.busyElsewhere = false
		// Likewise its own review round: a relay in one asks for nothing.
		s.contributor.reviewRound = false
		s.contributor.reviewRoundAt = time.Time{}
		abandoned = s.contributor.currentTask
	}
	// #7317: captured under the same lock as currentTask so the run record
	// below can report the task's real wall-clock duration. On the session
	// that prompted the issue these land on the relay's own timeouts —
	// ~26 min is PANE_STALL_TIMEOUT_MS, ~10 min is CLI_READY_TIMEOUT_MS —
	// which is the most diagnostic number in the record, and it was being
	// discarded along with the rest of the abandonment.
	var abandonedAt time.Time
	if !keepTask {
		abandonedAt = s.contributor.runStartLocked()
		s.contributor.currentTask = nil
		// #2568: bump the generation on release so a re-`ready` abandon fences any
		// later message echoing the old generation for the just-abandoned task.
		s.contributor.currentTaskGen = h.nextTaskGen()
		s.contributor.lastLeaseRenew = time.Time{}
		s.contributor.tokenMintedAt = time.Time{}
		// #2537: clear any pending/delivered credential state with the task.
		s.contributor.pendingToken = ""
		s.contributor.credentialDelivered = false
		s.contributor.pendingExternalTask = nil
	}
	s.contributor.mu.Unlock()
	if wasBusyElsewhere {
		s.logBusyElsewhereChange(false, "", "ready")
	}
	if abandoned != nil {
		// C4: the relay explicitly gave up this task, so revoke its
		// server-issued lease — a later task_progress for it must not resurrect
		// ownership.
		h.revokeLease(identityOf(s.contributor), abandoned.TaskID)
		// #5097: same visibility gap as the disconnect path above — the
		// relay giving a task back by asking for new work left no trace in
		// the activity feed either.
		h.addActivity(s.contributor.profile.GitHubUsername, "released: gave the task back",
			s.contributor.role, s.contributor.cliBackend, s.contributor.model,
			s.contributor.reasoningEffort, s.contributor.reasoningEffortSource, taskDescOf(abandoned), s.contributor.modelSourceInfo())
		h.logger.Warn("[contribute-ws] task abandoned without completion",
			"username", s.contributor.profile.GitHubUsername,
			"abandoned_task", abandoned.TaskID,
		)
		h.recordTaskDecision(s.contributor.profile.GitHubUsername, decisionAbandoned, abandoned,
			"relay asked for new work while still holding this task")
		// kubestellar/hive#2545: a contributor that sends "ready" while
		// still holding a task (e.g. the relay's own MAX_TASK_DURATION_MS
		// watchdog gives up and requeues, or an agent that never actually
		// started work asks for something new) used to leave currentTask
		// set and booked no cooldown at all — worse than the disconnect
		// path immediately above (#2356/#2435), which does both. That left
		// the abandoned issue permanently out of activeIssues circulation
		// for the life of the connection: no PR, no failure record, no
		// re-offer, just a silently held slot. Clear currentTask (above)
		// so selectTask's activeIssues scan releases the issue, and mirror
		// the disconnect/task_failed paths by booking the SAME short
		// non-permanent failure cooldown, so the just-abandoned issue is
		// not instantly handed straight back to the same contributor in
		// the very selectTask call below. Synthetic pr-review tasks carry
		// Number == 0 and must not poison an issue key.
		if abandoned.Number > 0 {
			h.recordTaskFailureForTask(abandoned, false)
			h.bookReclaimCooldown(identityOf(s.contributor), abandoned.identityKey())
		}
		// #7317: and leave a durable trace. Everything above this line is
		// about ROUTING the abandoned issue (lease, cooldown, activity rail);
		// none of it survives for an operator to read later. The run log is
		// the only per-run record that does, and this path never wrote one —
		// so a contributor that handed eleven tasks back in two hours showed
		// a single row, and run-stats reported one failure for the session.
		h.appendAbandonedRun(s.contributor, abandoned, abandonCauseHandback, abandonedAt)
	}
	// Apply refreshed LiteLLM metadata after accounting for any previous
	// task. A fix-only poll can run alongside a primary task.
	if !keepTask && msg.Model != "" && msg.ModelSource != "" {
		c := s.contributor
		c.mu.Lock()
		if c.cliBackend == "litellm" && c.model == msg.Model {
			c.setModelProvenanceLocked(msg)
		}
		c.mu.Unlock()
	}
	h.logger.Info("[contribute-ws] ready for work",
		"username", s.contributor.profile.GitHubUsername,
		"role", s.contributor.role,
	)
	var task *WSMessage
	if s.contributor.selectionCancelled.Load() {
		// The socket closed while this ready waited for the worker.
		return false
	}
	if msg.FixOnly {
		task = h.selectFixOnlyTask(s.contributor)
	} else {
		task = h.selectTaskOrEval(s.contributor)
	}
	switch {
	case task == nil:
		// Reached when the claim selectTask committed was released while its
		// GitHub round-trips were still in flight — the socket dropped mid-mint
		// and the disconnect path cleared it (#7775). There is nothing to send.
		// Every other selectTask path returns an explicit message (#2436,
		// #2546); an unforeseen nil still fails safe (no send) rather than
		// panicking.
		h.logger.Info("[contribute-ws] no task to send",
			"username", s.contributor.profile.GitHubUsername,
		)
	case task.Type == "task_unavailable":
		// An explicit negative-ack rather than silence. #2436 finding 1/2/3
		// covers the enforced refusals (mint failure, disabled tier,
		// concurrency limit); #2546 adds the three formerly-silent
		// no-work-right-now reasons (contribution_suspended, hub_not_ready,
		// no_matching_work). Record the reason on the connection so the ops
		// tab can show WHY this clanker is idle, then send it.
		if !keepTask {
			s.contributor.mu.Lock()
			s.contributor.noteIdleReasonLocked(task.Reason, time.Now())
			s.contributor.mu.Unlock()
		}
		if err := s.contributor.send(*task); err != nil {
			// ErrCloseSent is expected teardown, not a hub defect (#16496):
			// the heartbeat loop closed this socket while selection ran, and
			// a flapping relay's repeated ready answers then fail here.
			// At Warn the slog feed filed each flap fleet-wide as
			// unclassified_error_repeated (#23916: 30 in 10m on one hive).
			level := slog.LevelWarn
			if errors.Is(err, websocket.ErrCloseSent) {
				level = slog.LevelInfo
			}
			h.logger.Log(context.Background(), level, "[contribute-ws] failed to send task_unavailable", "error", err)
			return true
		}
		// hivecommons/hive#23616: name the filters that dropped listed
		// work, the same counts the relay receives, so an operator can say
		// why a contributor was not offered an item the queue showed.
		h.logger.Info("[contribute-ws] task unavailable",
			"username", s.contributor.profile.GitHubUsername,
			"reason", task.Reason,
			"filtered", task.Filtered,
		)
	case task.Type == evalAssignType:
		// hivecommons/hive#22339: an eval dispatch is only this frame. It
		// holds no claim, lease or credential, so there is nothing to roll
		// back if the send fails beyond the slot it took in the eval queue.
		if err := s.contributor.send(*task); err != nil {
			// ErrCloseSent is expected teardown, not a hub defect (#16496, #23916).
			level := slog.LevelWarn
			if errors.Is(err, websocket.ErrCloseSent) {
				level = slog.LevelInfo
			}
			h.logger.Log(context.Background(), level, "[contribute-ws] failed to send eval_assign", "error", err, "eval_id", task.EvalID)
			return true
		}
	case task.Type == clankerReviewAssignType:
		// hivecommons/hive#25133: a ClankeR review holds a lane claim and an
		// offer, both released when the frame never reaches the relay.
		if err := s.contributor.send(*task); err != nil {
			level := slog.LevelWarn
			if errors.Is(err, websocket.ErrCloseSent) {
				level = slog.LevelInfo
			}
			h.logger.Log(context.Background(), level, "[contribute-ws] failed to send clanker_review_assign; releasing the claim", "error", err, "task", task.TaskID)
			h.releaseClankerReviewOffer(task.TaskID)
			return true
		}
	case task.Type == "task_assign_external":
		if err := s.contributor.send(*task); err != nil {
			// ErrCloseSent is expected teardown, not a hub defect (#16496, #23916).
			level := slog.LevelWarn
			if errors.Is(err, websocket.ErrCloseSent) {
				level = slog.LevelInfo
			}
			h.logger.Log(context.Background(), level, "[contribute-ws] failed to send external task assignment ack; releasing the claim", "error", err, "task", task.TaskID)
			h.rollbackAssignment(s.contributor, task.TaskID)
			return true
		}
		go h.dispatchExternalAssignment(s.contributor, *task)
	default:
		if err := s.contributor.send(*task); err != nil {
			// #7775: the socket is already gone — typically closed by the
			// heartbeat loop while this ready waited its turn. Undo the claim so
			// the disconnect path finds nothing to release: no release cooldown
			// on an issue the contributor never received, no lease left to
			// expire, no rate-window slot spent on a task that never shipped.
			// A Close frame can win the race with selection's GitHub calls.
			// ErrCloseSent is then expected teardown, not a hub defect (#16496).
			level := slog.LevelWarn
			if errors.Is(err, websocket.ErrCloseSent) {
				level = slog.LevelInfo
			}
			h.logger.Log(context.Background(), level, "[contribute-ws] failed to send task_assign; releasing the undelivered claim", "error", err, "task", task.TaskID)
			h.rollbackAssignment(s.contributor, task.TaskID)
			return true
		}
		pickupKey := task.TaskKey
		if pickupKey == "" {
			pickupKey = worksource.Ref{Repo: task.Repo, Number: task.Number}.Key()
		}
		taskDesc := assignDesc(task.Kind, pickupKey, task.Title, task.TaskID)
		if task.Role != "" {
			taskDesc = fmt.Sprintf("contributor ran %s task: %s", task.Role, taskDesc)
		}
		s.contributor.mu.Lock()
		s.contributor.auditTasks++
		s.contributor.mu.Unlock()
		h.auditRelay(s.contributor, agentaudit.AuditRelayTaskAssigned,
			&WSTaskAssign{TaskID: task.TaskID, Repo: task.Repo, Number: task.Number},
			"generation", task.TaskGen, "kind", task.Kind, "mcp", false)
		h.noteIssueAssigned(s.contributor, &WSTaskAssign{Kind: task.Kind, Repo: task.Repo, Number: task.Number}, time.Now())
		// The grab that starts the clanker's MTTR clock (hivecommons/hive#20604).
		h.noteClankerGrab(s.contributor.profile.GitHubUsername,
			&WSTaskAssign{Kind: task.Kind, Repo: task.Repo, Number: task.Number}, time.Now())
		h.addActivity(s.contributor.profile.GitHubUsername, "picked up", s.contributor.role, s.contributor.cliBackend, s.contributor.model, s.contributor.reasoningEffort, s.contributor.reasoningEffortSource, taskDesc, s.contributor.advisor())
		h.logger.Info("[contribute-ws] task assigned",
			"username", s.contributor.profile.GitHubUsername,
			"task", task.TaskID,
			"repo", task.Repo,
			"number", task.Number,
		)
		// #2537: the credential was withheld from the task_assign above and is
		// delivered only AFTER acceptance. In the DEFAULT trusted-source
		// auto-accept mode, the task already cleared admission and the per-tier
		// trust gate in selectTask, so acceptance is automatic HERE — after the
		// assignment is committed and sent — and the scoped credential is
		// delivered immediately. This preserves an unattended fleet's timing
		// (credential arrives right after task_assign) while making the ordering
		// provable: the credential leaves the hub only once acceptance is
		// recorded, never bundled with the metadata. In EXPLICIT-accept mode the
		// hub withholds here and waits for a task_accepted (handled below).
		//
		// A fix-pr task carries no task credential to withhold
		// (hivecommons/hive#26397): an own-push fix uses the relay's own
		// credential, and a lent one gets its key from deliverFixPushKey after
		// task_accepted. Logging "credential withheld" here made every fix-pr
		// dispatch look like a delivery problem when there was nothing to
		// deliver.
		if task.Kind == taskKindFixPR {
			// Nothing to deliver or withhold for a fix-pr task.
		} else if !h.requireExplicitAccept() && !contributorSupportsQuotaPreflight(s.contributor) {
			h.deliverTaskCredential(s.contributor, "auto_accept")
		} else {
			h.logger.Info("[contribute-ws] credential withheld pending explicit acceptance",
				"username", s.contributor.profile.GitHubUsername, "task", task.TaskID)
		}
	}

	return false
}

func (h *ContributeWSHub) dispatchExternalAssignment(c *ContributorConnection, ack WSMessage) {
	if h == nil || c == nil {
		return
	}
	c.mu.Lock()
	if c.currentTask == nil || c.currentTask.TaskID != ack.TaskID || c.pendingExternalTask == nil {
		c.mu.Unlock()
		h.logger.Info("[contribute-ws] external dispatch skipped: assignment no longer current", "task", ack.TaskID)
		return
	}
	task := *c.pendingExternalTask
	c.pendingExternalTask = nil
	c.mu.Unlock()

	if err := h.externalExecDispatch(context.Background(), task); err != nil {
		h.rollbackAssignment(c, task.TaskID)
		h.logger.Warn("[contribute-ws] external task dispatch failed",
			"username", contributorUsername(c), "task", task.TaskID, "repo", task.Repo,
			"number", task.Number, "engine", task.Engine, "error", err)
		h.recordDecision(decisionUsername(c), decisionRefused, task.TaskID, task.Repo, task.Number,
			"reason="+taskUnavailableExternalDispatchFailed+": "+err.Error())
		return
	}

	pickupKey := ack.TaskKey
	if pickupKey == "" {
		pickupKey = worksource.Ref{Repo: ack.Repo, Number: ack.Number}.Key()
	}
	taskDesc := assignDesc(ack.Kind, pickupKey, ack.Title, ack.TaskID)
	h.addActivity(contributorUsername(c), "external dispatch", c.role, c.cliBackend, c.model, c.reasoningEffort, c.reasoningEffortSource, taskDesc, c.advisor())
	h.logger.Info("[contribute-ws] external task dispatched",
		"username", contributorUsername(c),
		"task", task.TaskID,
		"repo", task.Repo,
		"number", task.Number,
		"engine", task.Engine,
	)
}

// handleTaskAccepted records that the contributor acknowledged its assignment.
func (s *wsSession) handleTaskAccepted(msg WSMessage) {
	h := s.h
	// #2537: a task_accepted is the client's explicit acceptance of the
	// assigned task. In EXPLICIT-accept mode the hub withheld the scoped
	// credential from task_assign and waits for exactly this message before
	// delivering it — so a task that is never accepted (declined, timed out,
	// or reconnected away) never receives a credential. acceptTaskCredential
	// delivers only when the acceptance is for the task this connection
	// currently holds; a stale/mismatched task_id is ignored. It is idempotent
	// via deliverTaskCredential, so in auto-accept mode (where the credential
	// already went out) this is a no-op, and a relay that re-asserts
	// task_accepted on reconnect cannot re-deliver.
	if s.contributor != nil {
		s.auditTaskAccepted(msg.TaskID)
		h.acceptTaskCredential(s.contributor, msg.TaskID)
		// hivecommons/hive#25022: a fix-pr task the hive lends a push key
		// gets that key now, never in its task_assign.
		h.deliverFixPushKey(s.contributor, msg.TaskID)
	}

}

// auditTaskAccepted records the relay's first task_accepted for the task this
// connection holds; a stale task id or a repeat assertion is not audited.
func (s *wsSession) auditTaskAccepted(taskID string) {
	c := s.contributor
	c.mu.Lock()
	var task *WSTaskAssign
	if c.currentTask != nil && c.currentTask.TaskID == taskID && c.auditAcceptedTask != taskID {
		t := *c.currentTask
		task = &t
		c.auditAcceptedTask = taskID
	}
	c.mu.Unlock()
	if task != nil {
		s.h.auditRelay(c, agentaudit.AuditRelayTaskAccepted, task)
	}
}

// handleTaskDeclined handles #6833: contributor-local quota preflight may
// decline an offered task after metadata but before the scoped credential is
// delivered. This is local capacity, not a task failure: release the lease
// and connection state without recording failure cooldown or trust impact.
//
// A decline with reason out_of_contributor_scope (hivecommons/hive#12805) is
// "not this contributor's work": it additionally hands back the hourly/daily
// rate-window slot the claim consumed, so it costs the contributor nothing.
func (s *wsSession) handleTaskDeclined(msg WSMessage) {
	h := s.h
	contributor := s.contributor
	if contributor == nil {
		return
	}
	if strings.HasPrefix(msg.TaskID, clankerReviewTaskIDPrefix) {
		s.h.releaseClankerReviewOffer(msg.TaskID)
		// A relay declining every review because its backend cannot sign in
		// is parked off the review lane for the refusal TTL, so the ask loop
		// does not book and free a claim per declined offer
		// (hivecommons/hive#28572).
		if strings.TrimSpace(msg.Reason) == clankerReviewSignInDecline {
			s.h.recordClankerReviewRefusal(decisionUsername(contributor), clankerReviewSignInMarker, time.Now())
		}
		return
	}
	contributor.mu.Lock()
	if contributor.currentTask != nil &&
		contributor.currentTask.TaskID == msg.TaskID &&
		msg.TaskGen != 0 &&
		msg.TaskGen == contributor.currentTaskGen &&
		!contributor.credentialDelivered &&
		contributor.pendingToken != "" {
		declined := contributor.currentTask
		assignedAt := contributor.taskAssignedAt
		contributor.currentTask = nil
		contributor.currentTaskGen = h.nextTaskGen()
		contributor.lastLeaseRenew = time.Time{}
		contributor.taskAssignedAt = time.Time{}
		contributor.clearResumeAnchorLocked()
		contributor.taskIssuedAt = time.Time{}
		contributor.currentPrompt = ""
		contributor.currentLabels = nil
		contributor.pendingToken = ""
		contributor.credentialDelivered = false
		contributor.tokenMintedAt = time.Time{}
		contributor.mu.Unlock()
		h.revokeLease(identityOf(contributor), msg.TaskID)
		h.auditRelay(contributor, agentaudit.AuditRelayTaskDeclined, declined, "reason", auditRelayText(msg.Reason))
		if msg.Reason == taskDeclinedOutOfScope {
			h.unrecordAssignment(tierMeterKey(contributor), assignedAt)
		}
		h.logger.Info("[contribute-ws] task declined by contributor preflight",
			"username", contributor.profile.GitHubUsername,
			"task", msg.TaskID,
			"reason", msg.Reason,
		)
		if declined != nil && declined.Number > 0 {
			h.clearReleaseCooldown(declined.Repo, declined.Number)
		}
		return
	}
	contributor.mu.Unlock()
	// hivecommons/hive#22629: a relay may decline a spawned fix-pr task it was
	// pushed (out_of_contributor_scope runs before fix handling). Such a task
	// lives in fixTasks, never as currentTask, so the check above cannot match
	// it; settle it here instead of leaving it booked in flight.
	if h.declineFixTask(contributor, msg) {
		return
	}
	h.logger.Warn("[contribute-ws] ignoring non-preflight task_declined",
		"username", contributor.profile.GitHubUsername,
		"task", msg.TaskID,
		"client_gen", msg.TaskGen,
		"reason", auditRelayText(msg.Reason),
	)
}

// handleRepoScope records a contributor repository scope (hivecommons/hive
// #12805) and answers with repo_scope_ack. A valid scope replaces the
// acknowledged one; a malformed scope clears it and fails the connection
// closed — selectTask serves it nothing until a valid scope arrives. Ids this
// hub does not offer are echoed back in unknown; they are kept in the scope
// (harmless: they never match a candidate) so the relay can show them.
func (s *wsSession) handleRepoScope(msg WSMessage) {
	h := s.h
	c := s.contributor
	if c == nil {
		return
	}
	scope, ids, reason := parseRepoScope(msg)
	ack := WSMessage{Type: "repo_scope_ack", Seq: h.nextSeq(), ScopeVersion: msg.ScopeVersion}
	if reason != "" {
		c.mu.Lock()
		c.repoScope = nil
		c.repoScopeInvalid = true
		c.mu.Unlock()
		accepted := false
		ack.Accepted = &accepted
		ack.Reason = reason
		h.logger.Warn("[contribute-ws] rejected malformed repo_scope; serving nothing until a valid scope arrives",
			"username", contributorUsername(c), "scope_version", msg.ScopeVersion, "reason", reason)
	} else {
		var unknown []string
		if scope.restricts() && h.server != nil {
			offered := make(map[string]struct{})
			for _, r := range h.server.contributeEligibleRepositories() {
				offered[r.ID] = struct{}{}
			}
			for _, id := range ids {
				if _, ok := offered[id]; !ok {
					unknown = append(unknown, id)
				}
			}
		}
		c.mu.Lock()
		c.repoScope = scope
		c.repoScopeInvalid = false
		c.mu.Unlock()
		accepted := true
		ack.Accepted = &accepted
		ack.Mode = scope.mode
		ack.Unknown = unknown
		h.logger.Info("[contribute-ws] repo_scope acknowledged",
			"username", contributorUsername(c), "scope_version", scope.version,
			"mode", scope.mode, "repositories", len(ids), "unknown", len(unknown))
	}
	if err := c.send(ack); err != nil {
		h.logger.Warn("[contribute-ws] failed to send repo_scope_ack", "error", err)
	}
}

// repoScopeGateReason is the connection-level half of the contributor scope
// gate (hivecommons/hive#12805), checked before any selection: a connection
// whose latest scope was malformed is served nothing, and a ready sent under a
// scope version the hub has not acknowledged waits. "" means proceed.
func repoScopeGateReason(c *ContributorConnection) string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return repoScopeGateReasonLocked(c)
}

// repoScopeGateReasonLocked is repoScopeGateReason for a caller that already
// holds c.mu (the fleet snapshot explains an undispatched fix with it).
func repoScopeGateReasonLocked(c *ContributorConnection) string {
	if c.repoScopeInvalid {
		return taskUnavailableRepoScopeInvalid
	}
	if c.readyScopeVersion != 0 && (c.repoScope == nil || c.repoScope.version != c.readyScopeVersion) {
		return taskUnavailableNoSelectedWork
	}
	return ""
}

// acknowledgedRepoScope snapshots the connection's acknowledged scope. Nil
// means unrestricted.
func acknowledgedRepoScope(c *ContributorConnection) *contributorRepoScope {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.repoScope
}

// handleTaskProgress is the lease phase: progress reports renew the lease and
// let a reconnecting relay re-assert the task it already holds.
func (s *wsSession) handleTaskProgress(msg WSMessage) {
	h := s.h
	if s.contributor != nil {
		s.contributor.mu.Lock()
		// C4 (CWE-862/639): a task_progress that arrives while this connection
		// holds NO task is a RESUME claim. The hub must NOT rebuild ownership
		// from the client's own task_id/repo/number fields — doing so let a
		// client assert ANY task and be minted a scoped GitHub credential for
		// work the server never assigned. A resume is honored ONLY when it
		// matches a server-issued lease (lookupLease) EXACTLY on
		// {identity, task_id, repo, number, generation} and is unexpired, and
		// only after the same admission gates a fresh assignment must pass
		// (suspension, disabled tier, revocation) still hold. Anything else is
		// rejected: the relay is told to re-`ready` for fresh work.
		if s.contributor.currentTask == nil {
			if msg.TaskID == "" {
				s.contributor.mu.Unlock()
				return
			}
			// A fix-pr task handed out at a task boundary runs as the
			// relay's primary task and reports progress like one, but it
			// is tracked in fixTasks and holds no lease. It is not a resume
			// claim: revoking it killed the fix mid-run.
			if _, fix := s.contributor.fixTasks[msg.TaskID]; fix {
				s.contributor.noteFixReportedLocked(msg.TaskID)
				// hivecommons/hive#24852: the fix dispatch lease follows
				// this progress the same way it follows a fix running
				// beside a primary task (the RenewLease call further
				// down): the expiry sweep re-arms an expired lease only
				// when the relay reported progress since the previous
				// arm, so a fix running as the primary must keep its
				// lease alive through its own progress reports.
				fixUser := ""
				if s.contributor.profile != nil {
					fixUser = s.contributor.profile.GitHubUsername
				}
				h.fixQueue().RenewLease(fixUser, msg.TaskID, fixqueue.DefaultLeaseTTL)
				s.contributor.mu.Unlock()
				return
			}
			identity := identityOf(s.contributor)
			canonRepo := h.canonicalRepoKey(msg.Repo)
			s.contributor.mu.Unlock()

			// After a 1006 reconnect this connection never saw the
			// task_assign, but the scheduler still books the fix-pr
			// dispatch to this contributor (completeFixTask does the same
			// fallback). Adopt it instead of revoking the fix mid-run; a
			// fix-pr the scheduler no longer holds falls through to the
			// lease check and is refused.
			if h.adoptInFlightFixTask(s.contributor, msg.TaskID) {
				return
			}

			lease := h.lookupLease(identity, msg.TaskID, canonRepo, msg.Number, msg.TaskGen, time.Now())
			if lease == nil {
				rejectStage := h.leaseStageForDecision(identity, msg.TaskID)
				// Expected outcome after a hub restart or lease expiry: the relay is told to
				// re-ready via task_revoke below, so this is not an error.
				h.logger.Info("[contribute-ws] task_progress resume rejected: no matching server-issued lease",
					"username", s.contributor.profile.GitHubUsername,
					"task", msg.TaskID,
					"repo", canonRepo,
					"stage", rejectStage,
					"client_gen", msg.TaskGen,
				)
				detail := "no matching server-issued lease; task_revoke sent"
				if rejectStage != "" {
					detail += "; stage=" + rejectStage
				}
				h.recordDecision(s.contributor.profile.GitHubUsername, decisionResumeRejected,
					msg.TaskID, canonRepo, msg.Number,
					detail)
				// Tell the relay this task is not (or no longer) its to hold, so
				// it stops reporting and re-asks for work rather than silently
				// believing it owns something the hub has no record of.
				_ = sendJSON(s.conn, WSMessage{Type: "task_revoke", Seq: h.nextSeq(), TaskID: msg.TaskID, Reason: "no active lease for this task"})
				return
			}
			// hivecommons/hive#13579: an issue in contributor cool-off is not
			// resumable either. The lease was issued before the drops that
			// tripped the cool-off; letting the same relay re-take it now is
			// exactly the reconnect loop the cool-off exists to break.
			if co, ok := h.inContributorCoolOff(contributorFlapKey(contributorFlapIdentity(s.contributor), lease.key)); ok {
				reason := co.Reason()
				h.recordDecision(s.contributor.profile.GitHubUsername, decisionResumeRejected,
					msg.TaskID, canonRepo, msg.Number,
					"refused: "+reason+"; withheld from this contributor until "+co.Until.UTC().Format(time.RFC3339))
				h.logger.Info("[contribute-ws] task_progress resume refused: issue in contributor cool-off (#13579)",
					"username", s.contributor.profile.GitHubUsername,
					"task", msg.TaskID, "repo", canonRepo, "number", msg.Number,
					"drops", co.Drops, "until", co.Until.UTC().Format(time.RFC3339))
				h.revokeLease(identity, msg.TaskID)
				h.auditRelay(s.contributor, agentaudit.AuditRelayTaskRevoked,
					&WSTaskAssign{TaskID: msg.TaskID, Repo: canonRepo, Number: msg.Number}, "reason", auditRelayText(reason))
				_ = sendJSON(s.conn, WSMessage{Type: "task_revoke", Seq: h.nextSeq(), TaskID: msg.TaskID, Reason: reason})
				return
			}
			// C4: re-run the same admission gates a fresh selectTask assignment
			// must pass. A task assigned before the operator suspended the queue,
			// disabled the tier, or revoked the contributor must NOT silently
			// resume (and re-mint a credential) after the gate closed.
			if reason := h.resumeGateReason(s.contributor); reason != "" {
				h.recordDecision(s.contributor.profile.GitHubUsername, decisionResumeRejected,
					msg.TaskID, canonRepo, msg.Number,
					"refused by the admission gate: "+reason)
				h.logger.Warn("[contribute-ws] task_progress resume refused by admission gate",
					"username", s.contributor.profile.GitHubUsername,
					"task", msg.TaskID,
					"reason", reason,
				)
				h.revokeLease(identity, msg.TaskID)
				h.auditRelay(s.contributor, agentaudit.AuditRelayTaskRevoked,
					&WSTaskAssign{TaskID: msg.TaskID, Repo: canonRepo, Number: msg.Number}, "reason", auditRelayText(reason))
				_ = sendJSON(s.conn, WSMessage{Type: "task_revoke", Seq: h.nextSeq(), TaskID: msg.TaskID, Reason: reason})
				return
			}
			var resumeHost, resumeForgeURL string
			forgejoResume := lease.forge == config.ForgeForgejo
			if forgejoResume {
				h.selectMu.Lock()
				caps, _ := capabilityRoutingInputs(s.contributor)
				var cfg *config.Config
				if h.server != nil && h.server.deps != nil {
					cfg = h.server.deps.Config
				}
				forge, host, forgeURL, eligible := contributorRepoIdentity(cfg, lease.repo)
				ledger := h.claimsLedger()
				admitted := false
				claimChanged := false
				if eligible && forge == config.ForgeForgejo && lease.number > 0 &&
					caps != nil && caps.DeclaresCapability("forgejo_contributor_v1") &&
					ledger != nil && ledger.AdmissionCheckInstalled() {
					result, err := h.claimIssueForContributor(s.contributor, lease.repo, lease.number)
					claimChanged = result.Outcome.Changed()
					admitted = err == nil && result.Outcome.Changed()
				}
				if !admitted {
					if claimChanged {
						ledger.ReleaseByHolderID(identity, "resume admission failed", leaseClaimKey(lease))
					}
					h.selectMu.Unlock()
					h.revokeLease(identity, lease.taskID)
					h.recordDecision(s.contributor.profile.GitHubUsername, decisionResumeRejected,
						lease.taskID, lease.repo, lease.number, "refused by Forgejo claim admission")
					_ = s.contributor.send(WSMessage{Type: "task_revoke", Seq: h.nextSeq(), TaskID: lease.taskID, Reason: "Forgejo claim admission failed"})
					return
				}
				resumeHost, resumeForgeURL = host, forgeURL
				// #28829: the forge identity the relay engages (host, forge
				// URL, forge login) describes the repository the resumed
				// session's credential is scoped to — the fix repository when
				// the lease carries one, which may live on another instance
				// than the issue's. resolveTaskFixRepo refuses a fix target on
				// a different forge than the issue's, so the forge kind the
				// admission above checked is unchanged.
				if strings.TrimSpace(lease.fixRepo) != "" {
					if _, fixHost, fixURL, fixEligible := contributorRepoIdentity(cfg, lease.fixRepo); fixEligible {
						resumeHost, resumeForgeURL = fixHost, fixURL
					}
				}
				// The admission check may perform network I/O; the original lease
				// must still exist before its task can be adopted.
				if h.lookupLease(identity, lease.taskID, lease.repo, lease.number, lease.gen, time.Now()) == nil {
					ledger.ReleaseByHolderID(identity, "lease revoked during resume admission", leaseClaimKey(lease))
					h.selectMu.Unlock()
					_ = s.contributor.send(WSMessage{Type: "task_revoke", Seq: h.nextSeq(), TaskID: lease.taskID, Reason: "no active lease for this task"})
					return
				}
			}
			// The forge login is resolved from the credential target
			// repository (#28829): the fix repository when the lease carries
			// one, the issue's own otherwise.
			loginRepo, _ := lease.leaseCredentialTarget()
			// Adopt the task from the AUTHORITATIVE lease record, not the client
			// fields: repo/number/tier are the server's, and the task keeps its
			// ORIGINAL generation so it stays fenced against any older-generation
			// straggler. lastLeaseRenew starts the wedged-task clock.
			//
			// The lease's canonical key comes along too (hivecommons/hive#7770).
			// Every guard that stops two contributors working one item keys on
			// identityKey() — the activeIssues scan in selectTask, the completion
			// and failure cooldowns — and identityKey() falls back to "repo#number"
			// only when Key is empty. For a Linear/Jira item Number is 0 and that
			// fallback is "", so a rebuild that copied repo and number alone left
			// a live connection working `acme/repo!ENG-123` with no identity at
			// all: the item dropped out of the double-assignment guard the moment
			// the old socket aged out, and finishing it booked a cooldown against
			// "". GitHub items were untouched only because Number > 0 recovers
			// their key. The lease has carried the key since #4245 (#5120); this
			// is the one consumer that never read it. ExternalID is recovered from
			// the same key so the task's display stays the native key rather than
			// "#0"; SourceType is not in the lease and a client-declared value is
			// not adopted here, exactly as repo and number are not.
			rebuilt := &WSTaskAssign{
				TaskID: lease.taskID,
				Kind:   msg.Kind,
				Stage:  lease.stage,
				Repo:   lease.repo,
				Forge:  lease.forge,
				// #28829: a resumed fix-repository task keeps its credential
				// target, so the refresh cycle re-mints for the repository the
				// fix belongs to.
				FixRepo:  lease.fixRepo,
				FixForge: lease.fixForge,
				Host:     resumeHost,
				ForgeURL: resumeForgeURL,
				// The relay credits a Forgejo PR to the task only when this user
				// opened it; rebuild it per contributor, as task_assign does —
				// resolved from the credential target repository (#28829).
				ForgeLogin: forgejoContributorLogin(h, lease.forge, loginRepo, s.contributor.profile.GitHubUsername),
				Number:     lease.number,
				Key:        lease.key,
				Title:      msg.Title,
				// A resumed bundle claim keeps holding its children (#22408).
				BundleKeys: append([]string(nil), lease.bundleKeys...),
				// A resumed task is still credited with the draft it finishes.
				FinishPR: lease.finishPR,
			}
			if lease.number == 0 {
				if ref, ok := worksource.ParseKey(lease.key); ok {
					rebuilt.ExternalID = ref.ExternalID
				}
			}
			s.contributor.mu.Lock()
			if forgejoResume && s.contributor.currentTask != nil {
				sameIssue := s.contributor.currentTask.Number == lease.number &&
					sameRepoSpelling(s.contributor.currentTask.Repo, lease.repo)
				s.contributor.mu.Unlock()
				if !sameIssue {
					h.claimsLedger().ReleaseByHolderID(identity, "task changed during resume admission", leaseClaimKey(lease))
				}
				h.selectMu.Unlock()
				return
			}
			s.contributor.currentTask = rebuilt
			s.contributor.currentTaskGen = lease.gen
			s.contributor.clearIdleReasonLocked()
			s.contributor.taskIssuedAt = lease.issuedAt
			s.contributor.lastLeaseRenew = time.Now()
			// The run log measures this task from its ORIGINAL assignment,
			// which the lease carries across a flap and a restart; a lease
			// written before it recorded that time leaves the start unknown.
			s.contributor.adoptedOnResume = true
			s.contributor.resumedAssignedAt = lease.assignedAt
			s.contributor.tmuxOutput = msg.TmuxOutput
			s.contributor.tmuxOutputTask = lease.taskID
			s.contributor.mu.Unlock()
			if forgejoResume {
				h.selectMu.Unlock()
			}

			// #4260: a resume is itself proof of life, so restart the lease
			// window alongside lastLeaseRenew. Without this a relay that
			// reconnected twice inside one lease window would be refused the
			// second time even though it never stopped working. A persist
			// failure is logged only (#8287): the in-memory window is kept, a
			// failed renew persist must not revoke a live task.
			if err := h.renewLease(identity, lease.taskID, time.Now()); err != nil {
				h.logger.Warn("[contribute-ws] resumed lease renewed in memory but not persisted",
					"username", identity, "task", lease.taskID, "error", err)
			}

			// #5322: the disconnect that preceded this resume booked a
			// speculative release cooldown on the issue (#2356's
			// duplicate-assign hedge). This resume proves the release never
			// happened — the original relay is back, on the original task,
			// under the original generation — so withdraw the hedge rather
			// than leave a live, in-flight issue stamped "recently released"
			// in the failure ledger for the rest of the window. Narrow by
			// construction: clearReleaseCooldown refuses to touch an issue
			// that carries a real consecutive-failure count. Keyed on the
			// task's identity (#7770), so the hedge booked for an external
			// item on disconnect is the one withdrawn here; the key is "" for
			// a synthetic task and the helper skips it.
			h.clearReleaseCooldownKey(rebuilt.identityKey())

			// hivecommons/hive#13579: a disconnect release that outlived the
			// grace window released the issue claim. The relay is back, so
			// re-assert it; if a hive agent took the issue meanwhile the
			// ledger keeps the higher claim and the takeover hook preempts
			// this relay the usual way.
			if lease.number > 0 && !forgejoResume {
				h.claimIssueForContributor(s.contributor, lease.repo, lease.number)
			}

			h.logger.Info("[contribute-ws] task resumed from server-issued lease",
				"username", s.contributor.profile.GitHubUsername,
				"task", lease.taskID, "repo", lease.repo, "number", lease.number)

			// #2610 finding 3: re-mint and push a fresh token_refresh so the
			// resumed session holds a valid token and re-arms the #2393 refresh
			// cycle. The credential is minted for the LEASE's tier (server-owned),
			// repository-scoped to the lease's repo (C4).
			h.resumeTaskToken(s.contributor, lease)
			return
		}

		// hivecommons/hive#22181: a fix-pr task the relay runs as its primary
		// task reports progress under the fix's own id and generation, while
		// the hub may still book a separate primary issue on this connection
		// (one the relay refused, say). That progress is the fix's, not the
		// issue's: comparing it against currentTaskGen revoked a legitimate
		// fix mid-run as "stale". Check it against the fix's own assignment.
		if msg.TaskID != "" && msg.TaskID != s.contributor.currentTask.TaskID {
			if _, fix := s.contributor.fixTasks[msg.TaskID]; fix {
				if fixGenerationAccepted(msg.TaskGen, s.contributor.fixTaskGens[msg.TaskID]) {
					s.contributor.noteFixReportedLocked(msg.TaskID)
					// Renew the fix task lease on progress.
					h.fixQueue().RenewLease(s.contributor.profile.GitHubUsername, msg.TaskID, fixqueue.DefaultLeaseTTL)
					s.contributor.mu.Unlock()
					return
				}
				staleGen := msg.TaskGen
				s.contributor.mu.Unlock()
				h.logger.Warn("[contribute-ws] stale-generation fix-pr task_progress rejected",
					"username", s.contributor.profile.GitHubUsername,
					"task", msg.TaskID,
					"client_gen", staleGen,
				)
				h.recordDecision(s.contributor.profile.GitHubUsername, decisionStaleGenRejected,
					msg.TaskID, "", 0,
					"fix-pr task_progress fenced: client_gen "+strconv.FormatUint(staleGen, 10)+" no longer matches the fix assignment; task_revoke sent")
				// The relay stops the fix on this revoke: settle it so the
				// fleet view does not keep a phantom in-flight slot.
				h.revokeFixTask(s.contributor, msg.TaskID)
				_ = s.contributor.send(WSMessage{Type: "task_revoke", Seq: h.nextSeq(), TaskID: msg.TaskID, Reason: "stale task generation; the task was released or reassigned"})
				return
			}
		}

		// A routine progress ping for a task the hub already tracks on THIS
		// connection. #2568 (the Gate): reject a STALE generation — a worker
		// whose task was revoked/reassigned (currentTaskGen bumped past what it
		// echoes) must not renew a lease it no longer owns. An unversioned relay
		// echoes 0 and is accepted (generationAccepted falls back to TaskID).
		if msg.TaskGen != 0 {
			s.contributor.sawTaskGen = true
		}
		if !generationAccepted(msg.TaskGen, s.contributor.currentTaskGen, s.contributor.sawTaskGen) {
			staleGen := msg.TaskGen
			s.contributor.mu.Unlock()
			h.logger.Warn("[contribute-ws] stale-generation task_progress rejected",
				"username", s.contributor.profile.GitHubUsername,
				"task", msg.TaskID,
				"client_gen", staleGen,
			)
			h.recordDecision(s.contributor.profile.GitHubUsername, decisionStaleGenRejected,
				msg.TaskID, "", 0,
				"task_progress fenced: client_gen "+strconv.FormatUint(staleGen, 10)+" no longer matches the assignment; task_revoke sent")
			// hivecommons/hive#16218: without a revoke the relay keeps pinging
			// every tick for a task it no longer owns, logging a WARN each time.
			// Live-connection write: go through send (writeMu + write deadline).
			_ = s.contributor.send(WSMessage{Type: "task_revoke", Seq: h.nextSeq(), TaskID: msg.TaskID, Reason: "stale task generation; the task was released or reassigned"})
			return
		}
		s.contributor.tmuxOutput = msg.TmuxOutput
		s.contributor.tmuxOutputTask = msg.TaskID
		// #4117: the relay re-detects the running model from the CLI's own
		// session transcript on every progress tick and piggybacks it here, so
		// a mid-session model switch (claude `/model`) is reflected instead of
		// staying stuck at the connect-time value. Same pattern as the
		// auth-time handler: only non-empty values overwrite — an older relay
		// omits both fields and nothing changes. Advisory display metadata,
		// exactly like the auth_response values it refreshes.
		//
		// hivecommons/hive#21253: a change of primary model is also booked as
		// ONE Live Activity line (after the lock is released, below), so the
		// feed records the switch (omp prewalk's handoff, a `/model`) instead
		// of only the connect-time model. A repeated tick with the same model
		// is not a change. On a change the effort is replaced even when the
		// relay sent none: the previous model's effort says nothing about the
		// new one, and keeping it would show it next to the wrong model.
		//
		// #21253 / #21934: omp prewalk's pair and the advisor pair refresh on
		// the same schedule (the relay re-reads omp's own records every
		// tick), BEFORE the model, so the running model can be matched to its
		// prewalk role. An explicit "disabled" clears a role; an unknown
		// report with no model changes nothing, as before.
		s.contributor.applyPrewalkReport(prewalkFromMessage(msg))
		// #21979: a relay that ever reported a role state on this
		// connection keeps meaning "used earlier, off now" by a stateless
		// advisor model, even on a frame that carries no state at all.
		if reportsRoleStates(msg) {
			s.contributor.reportsRoleStates = true
		}
		s.contributor.applyAdvisorReport(advisorFromReport(msg, s.contributor.reportsRoleStates))
		phaseTaskID := ""
		if s.contributor.currentTask != nil {
			phaseTaskID = s.contributor.currentTask.TaskID
		}
		// #21934: once this task's handoff was observed (on this connection
		// or one it reconnected from), a report naming the planner is a
		// launch-time selection, not omp switching back: the executor stays
		// (or, after a reconnect whose auth named the planner, becomes again)
		// the running model.
		handoffSeen := h.prewalkHandoffSeen(phaseTaskID)
		reportedModel := msg.Model
		if handoffSeen && s.contributor.prewalk.phaseFor(reportedModel) == prewalkPhasePlanning {
			reportedModel = s.contributor.prewalk.ExecutorModel
		}
		// #23090: an explicit unknown (agy's footer is gone) drops the model
		// last received instead of keeping it, and no role effort is read
		// from that stale model either.
		modelUnknown := reportsModelUnknown(msg)
		modelSwitched := false
		// #21934: a model playing a prewalk role runs at that role's effort,
		// whatever single effort the relay reported alongside it.
		reportedEffort := msg.ReasoningEffort
		effortModel := reportedModel
		if effortModel == "" && !modelUnknown {
			effortModel = s.contributor.model
		}
		if roleEffort := s.contributor.prewalk.roleEffort(effortModel); roleEffort != "" {
			reportedEffort = roleEffort
		}
		if reportedModel != "" {
			if reportedModel != s.contributor.model {
				modelSwitched = s.contributor.model != ""
				s.contributor.reasoningEffort = reportedEffort
				if s.contributor.profile != nil {
					s.contributor.profile.ReasoningEffort = reportedEffort
				}
			}
			s.contributor.model = reportedModel
			if s.contributor.profile != nil {
				s.contributor.profile.Model = reportedModel
			}
		} else if modelUnknown {
			s.contributor.forgetModelLocked()
		}
		if reportedEffort != "" {
			s.contributor.reasoningEffort = reportedEffort
			if s.contributor.profile != nil {
				s.contributor.profile.ReasoningEffort = reportedEffort
			}
		}
		// #22397: a mid-session effort change carries its provenance with
		// it, so the live record and profile never hold an effort whose
		// source is a stale earlier report. Absent or unrecognized is
		// unknown, the same rule as auth.
		if tier := sanitizeCapabilityField(sanitizeString(msg.FusionTier)); tier != "" {
			s.contributor.fusionTier = tier
		}
		reportedEffortSource := sanitizeReasoningEffortSource(msg.ReasoningEffortSource)
		s.contributor.reasoningEffortSource = reportedEffortSource
		if s.contributor.profile != nil {
			s.contributor.profile.ReasoningEffortSource = reportedEffortSource
		}
		// #23359: a mid-session model change carries its provenance with it.
		s.contributor.setModelProvenanceLocked(msg)
		// #25038: and the task's model breakdown with it, so a run that
		// never sends a terminal frame (abandoned, disconnected) is booked
		// with the last report.
		s.contributor.setModelsUsedLocked(msg.TaskID, msg.ModelsUsed)
		// #21934: the phase of the held task. With no task the running model
		// is only a selection, not evidence that a role did any work. The
		// first executor report for a task is the handoff, booked once per
		// task below; the planner stays in the pair throughout.
		prewalkHandoff := false
		switch {
		case phaseTaskID == "" || !s.contributor.prewalk.paired():
			s.contributor.prewalk.Phase = ""
		case handoffSeen:
			s.contributor.prewalk.Phase = prewalkPhaseExecuting
		default:
			phase := s.contributor.prewalk.phaseFor(s.contributor.model)
			if phase == prewalkPhaseExecuting {
				prewalkHandoff = h.markPrewalkHandoff(phaseTaskID)
			}
			s.contributor.prewalk.Phase = phase
		}
		// A switch between the two prewalk roles is not a free-standing model
		// switch: only the handoff itself is booked.
		if modelSwitched && s.contributor.prewalk.phaseFor(s.contributor.model) != "" {
			modelSwitched = false
		}
		// SECURITY (v4, kept over v2 #3153): v4 deliberately has NO
		// client-driven resume path here. A task_progress for a task the hub
		// does not already track is resumed ONLY through the authoritative
		// server lease (lookupLease) above; a relay may not rebuild currentTask
		// from its own self-reported msg.Repo/Number/Role and thereby self-mint
		// a scoped credential (C4). v2's client-asserted resume block was NOT
		// grafted — see the PR body "Consider porting to v4 separately".
		// #2568: renew the hub-owned lease on every progress report. This is
		// what distinguishes "working slowly but alive" (lease keeps renewing,
		// never reclaimed) from "connected but wedged" (lease goes stale and
		// cleanupLoop reclaims it after wsTaskTimeout).
		s.contributor.lastLeaseRenew = time.Now()
		// #4260: the task id is taken from the hub's OWN record of what this
		// connection holds, never from msg.TaskID, so the renewal cannot be
		// pointed at a task the client merely names. Captured here under the
		// connection lock and applied below without it, matching how the other
		// release paths call into the lease registry.
		heldTaskID := ""
		progressRunKey := ""
		progressStage := ""
		if s.contributor.currentTask != nil {
			heldTaskID = s.contributor.currentTask.TaskID
			progressRunKey = s.contributor.currentTask.identityKey()
			progressStage = s.contributor.currentTask.Stage
		}
		progressActor := s.contributor.profile.GitHubUsername
		progressBackend := s.contributor.cliBackend
		progressModel := s.contributor.model
		var switchUser, switchRole, switchCLI, switchModel, switchEffort, switchEffortSource string
		var switchAdv advisorInfo
		if (modelSwitched || prewalkHandoff) && s.contributor.profile != nil {
			switchUser, switchRole, switchCLI = s.contributor.profile.GitHubUsername, s.contributor.role, s.contributor.cliBackend
			switchModel, switchEffort, switchEffortSource, switchAdv = s.contributor.model, s.contributor.reasoningEffort, s.contributor.reasoningEffortSource, s.contributor.advisor()
			if prewalkHandoff {
				switchAdv.Prewalk.Phase = prewalkPhaseExecuting
			}
		}
		s.contributor.mu.Unlock()
		if switchUser != "" {
			h.addActivity(switchUser, "switched model", switchRole, switchCLI, switchModel, switchEffort, switchEffortSource, "", switchAdv)
		}
		// #4260: keep the lease registry's expiry on the same clock as
		// lastLeaseRenew above. Stamping it only at assignment meant a task
		// still healthily reporting progress past leaseTTL was never reclaimed
		// yet could no longer be re-adopted, so the next socket drop cost the
		// relay its in-flight work. A persist failure is logged only (#8287):
		// the in-memory window is kept, a failed renew persist must not revoke
		// a live task.
		if err := h.renewLease(identityOf(s.contributor), heldTaskID, time.Now()); err != nil {
			h.logger.Warn("[contribute-ws] lease renewed in memory but not persisted",
				"username", identityOf(s.contributor), "task", heldTaskID, "error", err)
		}
		appendRunDetailEvent(progressRunKey, runDetailPersistedEvent{
			Kind:    "task_progress",
			TaskID:  heldTaskID,
			Gen:     msg.TaskGen,
			Stage:   progressStage,
			Actor:   progressActor,
			Backend: progressBackend,
			Model:   progressModel,
			Summary: strings.TrimSpace(firstRunNonEmpty(msg.Summary, msg.Detail, msg.State, msg.Result)),
			Fields: map[string]any{
				"state":     msg.State,
				"pane_tail": boundPaneTail(msg.TmuxOutput),
			},
		})
	}

}

// applyTerminalModelSource records the model provenance a terminal frame
// (task_complete / task_failed) carries, so the run booked below reads the
// upstream the router actually served during this task, not whatever the
// last progress tick left behind. Same sanitized assign as the progress
// handler, but guarded: a frame that names no source (an older relay)
// keeps the contributor's existing state instead of wiping it to unknown,
// and a frame that names the current source but no resolved_model (a relay
// with no upstream known yet) preserves prior response evidence. Proxy
// configuration can change or disappear, so an omitted proxy resolution
// clears it.
//
// Callers must apply it only for a frame the hub has accepted for this
// connection: after the eval-task refusal and, on the primary path, after
// the stale-generation Gate and the held-task match, so a stale or refused
// frame cannot overwrite live provenance. The fix-pr branch is the one
// place that applies before settlement, and only once the frame is
// identified as a fix task this connection (or the scheduler, for the
// complete path) actually holds, because completeFixTask snapshot-records
// its activity entry from this state.
func (s *wsSession) applyTerminalModelSource(msg WSMessage) {
	if s.contributor == nil {
		return
	}
	s.contributor.mu.Lock()
	s.applyTerminalModelSourceLocked(msg)
	s.contributor.mu.Unlock()
}

// applyTerminalModelSourceLocked is applyTerminalModelSource for a caller
// already holding s.contributor.mu.
func (s *wsSession) applyTerminalModelSourceLocked(msg WSMessage) {
	if s.contributor == nil {
		return
	}
	// #25038: the per-task model breakdown refreshes even on the
	// preserved-evidence path below — the terminal frame is the task's last
	// and most complete report of what its session used.
	s.contributor.setModelsUsedLocked(msg.TaskID, msg.ModelsUsed)
	if msg.ModelSource == "" {
		return
	}
	c := s.contributor
	source := sanitizeModelSource(msg.ModelSource)
	if sanitizeResolvedModel(source, msg.ResolvedModel) == "" && source == c.modelSource &&
		c.resolvedModelSource != resolvedModelSourceProxyConfig {
		// Preserve recorded response evidence when a terminal frame omits it.
		// Proxy configuration can expire or become ambiguous at a new lookup.
		// The diagnostic status still travels (#25034): it names why the
		// proxy lookup did not resolve, not which upstream served, so it can
		// never contradict the evidence being preserved.
		c.setResolvedModelStatusLocked(sanitizeResolvedModelStatus(source, msg.ResolvedModelStatus))
		return
	}
	c.setModelProvenanceLocked(msg)
}

func (c *ContributorConnection) setModelProvenanceLocked(msg WSMessage) {
	c.modelSource = sanitizeModelSource(msg.ModelSource)
	c.resolvedModel = sanitizeResolvedModel(c.modelSource, msg.ResolvedModel)
	c.resolvedModelSource = sanitizeResolvedModelSource(c.resolvedModel, msg.ResolvedModelSource)
	c.setResolvedModelStatusLocked(sanitizeResolvedModelStatus(c.modelSource, msg.ResolvedModelStatus))
	if c.profile != nil {
		c.profile.ModelSource = c.modelSource
		c.profile.ResolvedModel = c.resolvedModel
		c.profile.ResolvedModelSource = c.resolvedModelSource
	}
}

// setModelsUsedLocked records the model breakdown a relay reported for the
// task in flight (hivecommons/hive#25038), bounded by sanitizeModelsUsed.
// The breakdown belongs to one task: the first frame naming a different task
// drops the previous task's report, and a frame that carries none keeps the
// last report for the SAME task — it is an older relay or a backend whose
// transcripts expose no models, never a report of "one model only".
func (c *ContributorConnection) setModelsUsedLocked(taskID string, reported []RunModelUsage) {
	if taskID != "" && taskID != c.modelsUsedTask {
		c.modelsUsedTask = taskID
		c.modelsUsed = nil
	}
	if len(reported) == 0 {
		return
	}
	c.modelsUsed = sanitizeModelsUsed(reported)
}

// setResolvedModelStatusLocked records the relay-reported lookup status on
// the connection and its profile (hivecommons/hive#25034).
func (c *ContributorConnection) setResolvedModelStatusLocked(status string) {
	c.resolvedModelStatus = status
	if c.profile != nil {
		c.profile.ResolvedModelStatus = status
	}
}

// handleTaskComplete is the settlement phase for successful work: PR linkage,
// ledgers, rewards, and releasing the task.
func (s *wsSession) handleTaskComplete(msg WSMessage) {
	h := s.h
	h.noteRoleTurnFinished(s.contributor, "ok")
	// hivecommons/hive#12436: a fix-pr task settles in the contributor's fix
	// queue (freeing its slot and refilling it) and never touches currentTask.
	// Terminal provenance is applied only once the frame is identified as a
	// held fix task, and before settlement records its activity snapshot.
	if s.contributor != nil && msg.TaskID != "" && h.fixTaskHeldForComplete(s.contributor, msg.TaskID) {
		s.applyTerminalModelSource(msg)
		if h.completeFixTaskFrame(s.contributor, msg) {
			h.logger.Info("[contribute-ws] fix-pr task done", "username", identityOf(s.contributor), "task", msg.TaskID)
			return
		}
	}
	// #22316/#22336: an eval task NEVER completes through task_complete. A
	// completion carrying a PR URL for an eval task is a sandbox policy
	// violation - refused, recorded, and never booked as production work.
	if s.rejectEvalTaskComplete(msg) {
		return
	}
	if s.contributor != nil {
		s.contributor.mu.Lock()
		// #2568 (the Gate, critical guarantee): a worker whose task was revoked
		// and reassigned — but that later wakes and reports completion carrying
		// the OLD generation — must NOT overwrite the new owner's state. Its
		// currentTaskGen was bumped past what it echoes, so reject the message
		// WITHOUT clearing currentTask (which may now hold the NEW owner's task).
		// An unversioned relay echoes 0 and is accepted, falling back to the
		// TaskID identity match below. Checked before any mutation.
		if msg.TaskGen != 0 {
			s.contributor.sawTaskGen = true
		}
		if s.contributor.currentTask != nil && !generationAccepted(msg.TaskGen, s.contributor.currentTaskGen, s.contributor.sawTaskGen) {
			staleGen := msg.TaskGen
			s.contributor.mu.Unlock()
			h.logger.Warn("[contribute-ws] stale-generation task_complete rejected",
				"username", s.contributor.profile.GitHubUsername,
				"task", msg.TaskID,
				"client_gen", staleGen,
			)
			h.recordDecision(s.contributor.profile.GitHubUsername, decisionStaleGenRejected,
				msg.TaskID, "", 0,
				"task_complete fenced: client_gen "+strconv.FormatUint(staleGen, 10)+" no longer matches the assignment")
			return
		}
		hasTask := s.contributor.currentTask != nil && s.contributor.currentTask.TaskID == msg.TaskID
		// Terminal provenance (#23828): applied only here, after the
		// stale-generation Gate above and the eval refusal, for the task
		// this connection actually holds, so the run booked below reads it
		// and a stale or refused frame cannot overwrite it.
		if hasTask {
			s.applyTerminalModelSourceLocked(msg)
		}
		completedTask := s.contributor.currentTask
		// #21931: the run configuration, captured from this task's
		// snapshot before the clear below can change the running model.
		completedRunConfig := h.runConfigLocked(s.contributor, msg.TaskID, true)
		completedLabels := append([]string(nil), s.contributor.currentLabels...)
		// Captured before the clear below. taskAssignedAt is zero for a
		// task adopted on the resume path; runStart is the run log's
		// duration anchor, which for such a task is the lease's original
		// assignment time (zero, and duration omitted, when unknown).
		taskAssignedAt := s.contributor.taskAssignedAt
		runStart := s.contributor.runStartLocked()
		// The relevance check needs when the task began even after a resume,
		// which leaves taskAssignedAt zero (#19985).
		taskIssuedAt := s.contributor.taskIssuedAt
		if !taskAssignedAt.IsZero() {
			taskIssuedAt = taskAssignedAt
		}
		// SECURITY (audit N9, CWE-862/639): clear ONLY when the reported
		// task_id actually matches the held assignment.
		//
		// This block used to run unconditionally, while revokeLease and
		// markTaskCompleted below run only `if hasTask`. So a completion
		// naming ANY other task released the assignment without revoking the
		// lease or booking a cooldown: the contributor went `ready` and was
		// minted a SECOND live repo credential under max_concurrent=1, and
		// the "unassigned task ignored" warning below said otherwise while
		// the state had in fact already been mutated.
		//
		// The #2568 Gate does not cover this: generationAccepted() returns
		// true whenever clientGen == 0, and omitting task_gen yields 0, so
		// the guard is opt-in from the client.
		if hasTask {
			if msg.Model != "" {
				s.contributor.model = msg.Model
				if s.contributor.profile != nil {
					s.contributor.profile.Model = msg.Model
				}
			} else if reportsModelUnknown(msg) {
				s.contributor.forgetModelLocked()
			}
			s.contributor.currentTask = nil
			// #2539: drop the previewable prompt with the task it belonged to
			// so the ops tab does not show a stale instruction after completion.
			s.contributor.currentPrompt = ""
			s.contributor.currentLabels = nil
			s.contributor.tokenMintedAt = time.Time{}
			s.contributor.taskAssignedAt = time.Time{}
			s.contributor.clearResumeAnchorLocked()
			s.contributor.taskIssuedAt = time.Time{}
			// #2537: clear any pending/delivered credential state with the task.
			s.contributor.pendingToken = ""
			s.contributor.credentialDelivered = false
		}
		// tmuxOutput is diagnostic only and carries no authority, so it is
		// recorded either way — it is often the only evidence of what a
		// confused relay was doing when it reported the wrong task. Tagged
		// with the task the relay NAMED, so a completion's final screen is
		// never mistaken for the next assignment's (#7605).
		s.contributor.tmuxOutput = msg.TmuxOutput
		s.contributor.tmuxOutputTask = msg.TaskID
		s.contributor.mu.Unlock()

		if hasTask {
			completedWorkItem := worksource.WorkItemContext{}
			if completedTask != nil {
				completedWorkItem = h.server.workItemContextForRun(runKeyOfLease(completedTask.identityKey(), completedTask.Repo))
			}
			// #2565: the reported PR URL is client-supplied (tmux-scraped by
			// the relay), so before it drives the LONG cooldown OR trust credit
			// we verify it server-side against GitHub — it must exist, have a
			// base repo matching THIS assignment, and be authored by this
			// contributor. Anything else (no URL, wrong repo/author, API error)
			// downgrades to an unverified/no-PR completion: the short cooldown
			// and no trust credit. This closes the hole #2437 left open (the
			// bar was "a PR was reported", still trusting an unverified field).
			// verifiedPR is the ONLY value allowed to unlock the PR-gated
			// rewards below; the raw msg.PRURL is never trusted directly again.
			verifiedPR := ""
			var prDetail ghpkg.PRVerification
			// What the worker itself said, before any pull request is counted.
			reportedVerdict := normalizeCompletionVerdict(msg.Verdict, msg.VerdictBlocked, msg.VerdictNeedsDecision, "")
			if completedTask != nil {
				prDetail = h.verifyReportedPRForTask(completedTask, msg.PRURL, s.contributor.profile.GitHubUsername)
				// #25717: a relay that opened the PR with the hive's App
				// token has the App bot as its author, not the contributor.
				prDetail = h.acceptRelayAppTokenPR(completedTask, prDetail, msg.PRURL, taskIssuedAt)
				// #19985: an older PR of the contributor's that the relay
				// scraped from the agent's output is not this task's work.
				prDetail = h.dropUnrelatedReportedPR(completedTask, prDetail, msg.PRURL, s.contributor.profile.GitHubUsername, taskIssuedAt)
				prDetail = dropPRBesideBlocked(completedTask, prDetail, reportedVerdict, taskIssuedAt)
				// A task told to finish an earlier task's draft is credited
				// with that pull request, whoever opened it.
				prDetail, msg.PRURL = h.acceptFinishedDraftPR(completedTask, prDetail, msg.PRURL, s.contributor.profile.GitHubUsername,
					reportedVerdict)
				// #17300: the scan ledger has usually not seen a PR the relay
				// just opened with its own token, so record the verified PR
				// before the revoke below decides whether the claim is kept.
				h.recordCompletionPRClaim(completedTask, msg.PRURL, s.contributor.profile.GitHubUsername, prDetail)
				h.auditPROutsideTask(completedTask, msg.PRURL, s.contributor.profile.GitHubUsername, prDetail)
			}
			// C4: a completion is terminal — revoke the server-issued lease so a
			// later task_progress for this task cannot resurrect ownership and be
			// re-minted a credential.
			// The run only reaches `completed` once the reported PR verified
			// (#10090); an unverified completion still drops the lease and its
			// worktree but leaves the run open.
			if completedTask != nil {
				h.completeWavefrontTask(completedTask, completedLabels, taskAssignedAt)
				if !prDetail.Verified || !h.completeImplementStage(identityOf(s.contributor), completedTask.TaskID, time.Now()) {
					// #22741: a PR-less completion (no_work_needed, blocked,
					// wrong_base, idle) is a normal end of the task, not a
					// revocation, so the claim ledger says so.
					releasePR := ""
					if prDetail.Verified {
						releasePR = msg.PRURL
					}
					releaseVerdict := normalizeCompletionVerdict(msg.Verdict, msg.VerdictBlocked, msg.VerdictNeedsDecision, releasePR)
					h.releaseImplementStageUnverified(identityOf(s.contributor), completedTask.TaskID, completionReleaseReason(releaseVerdict))
				}
			}
			if prDetail.Verified {
				verifiedPR = msg.PRURL
				if completedTask != nil {
					taskCopy := *completedTask
					go h.validatePRArtifactTrailers(&taskCopy, msg.PRURL)
				}
				if completedTask != nil && strings.TrimSpace(firstRunNonEmpty(verifiedPR, msg.PRURL)) != "" {
					taskCopy := *completedTask
					go h.postCompletionPRComment(context.Background(), &taskCopy, completedWorkItem, firstRunNonEmpty(verifiedPR, msg.PRURL))
				}
				if completedTask != nil && completedTask.StandbyLane != "" {
					if err := h.applyDonatedHold(msg.PRURL); err != nil {
						h.logger.Warn("[contribute-ws] donated standby PR verified but hold label failed; completion will not settle as shipped",
							"username", s.contributor.profile.GitHubUsername,
							"task", msg.TaskID,
							"pr_url", msg.PRURL,
							"standby_lane", completedTask.StandbyLane,
							"error", err)
						h.recordDecision(s.contributor.profile.GitHubUsername, decisionRefused,
							msg.TaskID, completedTask.Repo, completedTask.Number,
							"donated standby PR verified but required hold label failed: "+err.Error())
						verifiedPR = ""
					}
				}
				if verifiedPR != "" {
					if completedTask != nil && completedTask.StandbyLane != "" {
						h.recordVerifiedStandbyPR(s.contributor.profile.GitHubUsername, completedTask.StandbyLane,
							completedTask.Repo, msg.PRURL, taskAssignedAt)
					}
					// Off the read loop, deliberately. This is cosmetic
					// best-effort work that gates NOTHING — unlike
					// verifyReportedPR above, whose result decides the cooldown
					// and trust credit and so must be awaited. Inline it would
					// add up to two GitHub round trips (bounded by the App
					// client's 30s timeout, so ~60s worst case) to this
					// contributor's message loop, during which its pongs are not
					// read; wsHeartbeatTimeout is 90s, so a slow GitHub could
					// push a perfectly healthy contributor to `Stale` in the
					// fleet view for the sake of a PR-body edit.
					// Both calls rewrite the PR's description, so they run one
					// after the other in one goroutine: side by side, the later
					// write dropped the earlier one (hivecommons/hive#27925).
					// The second makes the PR↔issue link durable so the claim
					// ledger sees the issue as covered (hivecommons/hive#14763).
					var linkTask *WSTaskAssign
					if completedTask != nil {
						taskCopy := *completedTask
						linkTask = &taskCopy
					}
					// Who wrote the PR goes to the audit log first, whatever
					// happens to the description edit (hivecommons/hive#28260).
					runMeta, runUser := relayRunMeta(s.contributor)
					openedByRun := h.recordRelayPRAuthor(msg.PRURL, prDetail.CreatedAt, runStart, runMeta, runUser)
					go func(prURL, username string) {
						if openedByRun {
							h.reconcilePRAttribution(prURL, runMeta, username)
						}
						h.linkReportedPRToIssue(linkTask, prURL, username)
					}(msg.PRURL, runUser)
					// Draft-first (hivecommons/hive#22937): the verified
					// completion is the contributor's "done", so a draft PR
					// on a draft_first repo is marked ready for review now.
					if completedTask != nil {
						taskCopy := *completedTask
						go h.markDraftFirstReadyOnCompletion(&taskCopy, msg.PRURL)
					}
					// A MERGED fix retires the finding it addresses, so the
					// digest stops carrying work that is already done. Gated
					// on prDetail.Merged, not on verification alone: a PR
					// that merely exists is a fix in review, and closing
					// findings on it would retire them before anything
					// landed. The PR's OWN title is matched — the
					// assignment's issue title would match the finding it
					// was minted from on the mere existence of a PR.
					if prDetail.Merged {
						if completedTask != nil && completedTask.StandbyLane != "" {
							cfg := standbyConfigFromConnection(s.contributor)
							h.appendStandbyOutcome(standbyOutcomeRecord{
								Key:          standbyOutcomeKey(s.contributor.profile.GitHubUsername, cfg),
								Lane:         completedTask.StandbyLane,
								Repo:         completedTask.Repo,
								Number:       standbyPRNumber(msg.PRURL),
								DispatchedAt: taskAssignedAt.UTC(),
								Kind:         standbypkg.OutcomeMerged,
							})
						}
						h.closeAdvisoryForMergedPR(prDetail.Title, prDetail.MergedAt)
					}
				}
			}
			// #3987/#13146: normalize the completion's verdict. A verified PR
			// always wins; with none, recognized no-work and routing outcomes
			// are honoured while unknown values remain idle for compatibility.
			verdict := normalizeCompletionVerdict(msg.Verdict, msg.VerdictBlocked, msg.VerdictNeedsDecision, verifiedPR)
			// A draft is unfinished work: a worker that left one and reported
			// blocked did not ship (hivecommons/hive#27924). The draft stays
			// the issue's pull request; only the verdict and its booking change.
			blockedOnDraft := verifiedPR != "" && blockedBesideDraft(completedTask, prDetail, reportedVerdict)
			if blockedOnDraft {
				verdict = completionVerdictBlocked
			}
			// The relay itself reported an idle; the hub's own reclassifications
			// below may demote other verdicts to idle and keep their own booking.
			relayIdle := verdict == completionVerdictIdle
			verdictReason := strings.TrimSpace(msg.VerdictReason)
			wrongBaseTarget := ""
			// A parked wrong_base keeps the agent's own words: the hub's
			// finding alone ("no vN branch") tells the maintainer nothing to
			// act on (projectbluefin/utah#1272). Its one note is the park's
			// question, so the generic question and the gate-park re-booking
			// below skip it.
			wrongBaseParked := false
			if verdict == completionVerdictWrongBase {
				agentReason := sanitizeReportedReason(msg.VerdictReason)
				resolved, target, reason, park := h.resolveWrongBaseVerdict(
					completedTask, verdict, msg.VerdictTargetBranch)
				verdict, wrongBaseTarget, verdictReason = resolved, target, reason
				if park {
					wrongBaseParked = true
					verdictReason = wrongBaseParkReason(reason, agentReason)
					h.logger.Info("[contribute-ws] wrong-base verdict parked",
						"username", s.contributor.profile.GitHubUsername,
						"task", msg.TaskID,
						"target_branch", target,
						"detail", reason,
						"agent_reason", agentReason)
					if completedTask != nil {
						taskCopy := *completedTask
						go h.parkWrongBaseIssue(&taskCopy, msg.TaskID, s.contributor.profile.GitHubUsername,
							wrongBaseTarget, reason, agentReason)
					}
				}
			}
			// A blocked verdict whose reason is the contributor's OWN tooling
			// failing (push rejected, token scope, credentials) is not
			// blocked on anything outside the repo: book it idle so the
			// issue is re-offered, and lift the `blocked` label the relay
			// applied so the fleet's workflow gate does not park it until a
			// human notices (hivecommons/hive#11775, #11776).
			blockedWithoutReason := false
			if downgraded, ok := reclassifyToolingBlockedVerdict(verdict, verdictReason); ok {
				h.logger.Warn("[contribute-ws] blocked verdict reclassified: reason is the contributor's own tooling or says nothing, not an external dependency",
					"username", s.contributor.profile.GitHubUsername,
					"task", msg.TaskID,
					"verdict_reason", verdictReason)
				// ok means the verdict WAS blocked; which of the two grounds
				// demoted it is read here, while it is still certain.
				blockedWithoutReason = isBlockedVerdictReasonless(verdictReason)
				verdict = downgraded
				if completedTask != nil {
					go h.releaseToolingBlockedIssue(completedTask, s.contributor.profile.GitHubUsername, verdictReason)
				}
				// The failure is the contributor's, not the issue's: put it on
				// their Operations row so they can fix their token
				// (hivecommons/hive#24385).
				if !blockedWithoutReason {
					h.recordContributorCredentialProblem(contributorFlapIdentity(s.contributor), completedTask, verdictReason, time.Now())
				}
			}
			// "Nothing left to do" whose reason is that the worker's claim,
			// push or pull request failed says nothing about the issue: book
			// the idle it is, never an offer to close (hivecommons/hive#27695).
			if verdict == completionVerdictNoWorkNeeded && isWorkerFailureReport(verdictReason) {
				h.logger.Warn("[contribute-ws] no-work verdict reclassified: reason is the worker's own failure to finish, not a finding about the issue",
					"username", s.contributor.profile.GitHubUsername,
					"task", msg.TaskID,
					"verdict_reason", verdictReason)
				verdict, relayIdle = completionVerdictIdle, true
			}
			// A needs-decision verdict whose reason is the target repository's
			// OWN confirmation gate — "AGENTS.md says offer a spec and wait",
			// "registered sibling checkout missing" — is not a decision a
			// person must make: the dispatch was the acceptance. Book it idle
			// so the issue is re-offered once, and lift the decision label the
			// relay applied (hivecommons/hive#13059). The second such park on
			// the same issue is left standing for a maintainer.
			if completedTask != nil && !wrongBaseParked {
				if downgraded, ok := h.reclassifyGateParkVerdict(completedTask.identityKey(), verdict, verdictReason); ok {
					h.logger.Warn("[contribute-ws] needs-decision verdict reclassified: reason is the repository's own confirmation gate, not a maintainer decision",
						"username", s.contributor.profile.GitHubUsername,
						"task", msg.TaskID,
						"verdict_reason", verdictReason)
					verdict = downgraded
					go h.releaseGateParkedIssue(completedTask, s.contributor.profile.GitHubUsername, verdictReason)
				}
			}
			// A no-PR idle never goes on record without a reason: the hub
			// fills in what the completion signal says when the relay sent
			// none, so the log line and the run record below say why the
			// issue was dropped (contribute_idle_completions.go).
			if verdict == completionVerdictIdle && verifiedPR == "" {
				switch {
				case blockedWithoutReason:
					// The agent said blocked and nothing about what it waits
					// on; the hub demoted that to idle above. Whatever the
					// reason field held (nothing, or a footer) says nothing,
					// so the record says what the agent reported.
					verdictReason = idleCompletionBlockedNoReason
				case verdictReason != "":
					// The relay's own reason stands.
				case strings.TrimSpace(msg.PRURL) != "":
					// The relay did report a pull request; the hub booked
					// the completion without it. Say that, not that the
					// agent stopped without one.
					verdictReason = idleCompletionReportedPRReason(prDetail.Verified, prDetail.Reason)
				default:
					verdictReason = normalizeIdleCompletionReason("", msg.CompletionSignal)
				}
			}
			// A needs-decision verdict that stands parks the issue at 045 with
			// the relay's label alone; the hub posts the question when the
			// agent left none (contribute_needs_decision_park.go).
			if verdict == completionVerdictNeedsDecision && completedTask != nil && !wrongBaseParked {
				taskCopy := *completedTask
				if taskCopy.Kind == "issue" && taskCopy.ExternalID == "" {
					h.server.openContributorWait(contribWaitKindQuestion, s.contributor.profile.GitHubUsername,
						taskCopy.Repo, taskCopy.Number, taskCopy.URL, time.Now())
				}
				go h.postNeedsDecisionPark(&taskCopy, msg.TaskID, s.contributor.profile.GitHubUsername, verdictReason, taskAssignedAt)
			}
			if completedTask != nil {
				// A no-PR idle whose reason says the push to the fork was
				// rejected books a push hold, so the contributor is not
				// handed that repository again until it lapses
				// (contribute_repo_push_hold.go). Read first: a report
				// that books the hold, or arrives while it stands,
				// releases the issue below instead of completing it. The ledger is the only thing this
				// touches; the log line and the notice follow the booking.
				var pushHold repoPushHoldReport
				if verifiedPR == "" && verdict == completionVerdictIdle {
					pushHold = h.recordRepoPushHoldReport(s.contributor, completedTask, verdictReason)
				}
				if pushHold.releasesIssue() {
					// The work was lost to this contributor's fork, and the
					// hold (booked now or already standing) keeps them off
					// the repository: the issue gets the ten-minute release
					// cooldown, not the no-PR completion cooldown, so another
					// contributor is offered it soon. The idle reason is
					// still recorded.
					h.releaseIdleCompletionKey(completedTask.identityKey(),
						s.contributor.profile.GitHubUsername, verdictReason, msg.CompletionSignal)
				} else if relayIdle && verifiedPR == "" && verdict == completionVerdictIdle && strings.TrimSpace(msg.PRURL) == "" {
					// hivecommons/hive#23906: one contributor's idle drop
					// keeps THAT contributor off the issue (reclaim
					// cooldown) and holds it from everyone else only
					// briefly, until several contributors have dropped it.
					h.markIdleNoPRCompletionFor(identityOf(s.contributor), accountOf(s.contributor),
						completedTask.identityKey(), s.contributor.profile.GitHubUsername,
						verdictReason, msg.CompletionSignal)
				} else {
					// #2393 item 7 + #2565: the full week-long cooldown is applied
					// only for a VERIFIED PR; an unverified or no-PR completion gets
					// the short cooldown so the issue is not locked for a week (and,
					// per #2492/#2557, still gets a non-zero cooldown so it is not
					// instantly re-offered in a tight loop). #3987: a no_work_needed
					// verdict additionally books the durable offer-suppression
					// verdict (see markTaskCompletedVerdict).
					bookedPR := verifiedPR
					if blockedOnDraft {
						// A booked pull request would erase the blocked record.
						bookedPR = ""
					}
					h.markTaskCompletedVerdictKeySignal(completedTask.identityKey(), bookedPR,
						verdict, s.contributor.profile.GitHubUsername, verdictReason,
						msg.CompletionSignal)
				}
				// A no-PR idle keeps when its task started, so the
				// author-reply release can tell a question this task
				// asked from an older one (contribute_author_reply.go).
				h.stampIdleCompletionTaskStart(completedTask.identityKey(), runStart)
				// A branch the worker pushed and left without a pull request
				// is finished work: the hive opens the pull request.
				if verdict == completionVerdictIdle && verifiedPR == "" && strings.TrimSpace(msg.PRURL) == "" {
					taskCopy := *completedTask
					go h.openPushedBranchPRForTask(s.contributor, &taskCopy,
						h.issueTaskStart(s.contributor, taskCopy.Repo, taskCopy.Number, taskIssuedAt))
				}
				// A verified pull request proves this contributor can push
				// to their fork of the repository: forget the repository-wide
				// hold and its count, booked on the push target (taskPushTargetRepo: the fix repository when the task carries one, else the issue's). Per-PR rework holds stay until they lapse.
				// A no-PR idle announces what its reason did to the push hold above.
				switch {
				case verifiedPR != "":
					h.clearContributorRepoPushHold(contributorFlapIdentity(s.contributor), taskPushTargetRepo(completedTask))
					h.clearContributorCredentialProblem(contributorFlapIdentity(s.contributor))
				case verdict == completionVerdictIdle:
					h.announceRepoPushHold(s.contributor, completedTask, verdictReason, pushHold)
				}
				// #7871: a no_work_needed reason usually names WHAT settled
				// the issue. Verify the citation against GitHub and, if it
				// holds, record it in the claim ledger so the issue is
				// suppressed for the merged-claim window rather than one
				// cooldown. Off the read loop like reconcilePRAttribution:
				// several GitHub round trips must not stall this
				// contributor's pongs. A blocked verdict (#7924) is
				// deliberately NOT settled from: its reason names what the
				// issue is WAITING ON — typically a PR or build in another
				// repo — not what settled it, and recording that as a
				// settlement would be the wrong fact in the claim ledger.
				if verdict == completionVerdictNoWorkNeeded {
					// reporterProven=false: the WS relay's only handshake
					// credential is the registration token, whose login is
					// self-asserted at the unauthenticated register endpoint,
					// so the close demands the profile's GitHubVerifiedAt
					// before this username counts as anybody (verifiedCloseReporterTrusted).
					go h.settleThenCloseVerified(completedTask.Repo, completedTask.Number,
						verdictReason, msg.VerdictReasonKind, msg.Evidence,
						taskAssignedAt, s.contributor.profile.GitHubUsername, false)
				}
				// A blocked verdict that names its blocker (owner/repo#N, #N, an
				// issue or PR URL) is recorded as a native "blocked by" link or a
				// blocked-on PR marker, so the hive lifts `blocked` itself when
				// the blocker closes (hivecommons/hive#15023). After the booking
				// above: it marks the booked report as waiting.
				if verdict == completionVerdictBlocked {
					taskCopy := *completedTask
					go h.recordVerdictBlocker(&taskCopy, verdictReason)
				}
			}
			completedDesc := msg.TaskID
			if completedTask != nil {
				completedDesc = assignDesc(completedTask.Kind, completedTask.identityKey(), completedTask.Title, msg.TaskID)
			}
			provider := ""
			if s.contributor.cliBackend == "pi" {
				provider, _, _ = strings.Cut(s.contributor.model, "/")
			}
			// #24397: the feed names the PR the run opened — the VERIFIED one
			// only, never the relay's unverified msg.PRURL. #25715: the entry
			// also carries the hub's verdict, and for a run without a PR its
			// reason, so the feed never draws a run that produced nothing as a
			// green "completed".
			completedDurationS := 0
			if d, ok := runDurationSeconds(runStart, time.Now()); ok {
				completedDurationS = int(d)
			}
			h.addCompletedActivity(verifiedPR, verdict, verdictReason, completedDurationS, s.contributor.profile.GitHubUsername, s.contributor.role, s.contributor.cliBackend, s.contributor.model, s.contributor.reasoningEffort, s.contributor.reasoningEffortSource, completedDesc, s.contributor.advisor())
			h.logger.Info("[contribute-ws] task complete",
				"username", s.contributor.profile.GitHubUsername,
				"task", msg.TaskID,
				"task_gen", msg.TaskGen,
				"backend", s.contributor.cliBackend,
				// Provider is derived from Pi's one canonical provider/model input;
				// this evidence is not a second authority or routing signal.
				"provider", provider,
				"model", s.contributor.model,
				"result", msg.Result,
				"pr_verified", verifiedPR != "",
				"verdict", verdict,
				"verdict_reason", verdictReason,
				"verdict_target_branch", wrongBaseTarget,
				// normalized to a closed vocabulary so a client cannot
				// inject arbitrary text into the hub's structured logs.
				"completion_signal", normalizeCompletionSignal(msg.CompletionSignal),
				"needs_decision_label", func() string {
					if verdict == completionVerdictNeedsDecision {
						return h.configuredNeedsDecisionLabel()
					}
					return ""
				}(),
			)
			// Durable per-run record (task_run_log.go) — the same
			// normalized fields the slog line above carries, plus the
			// duration nothing recorded before. DECLARE only. The detailed
			// per-role usage (#22331) is converted from the frame's
			// role-keyed usage map once, here, so the record and the
			// derived per-role totals (#22335) read the same values.
			completedUsage := runUsageFromEvalRoles(msg.EvalUsage)
			runRec := TaskRunRecord{
				TaskID:              msg.TaskID,
				TaskGen:             msg.TaskGen,
				Username:            s.contributor.profile.GitHubUsername,
				Backend:             s.contributor.cliBackend,
				Provider:            provider,
				Model:               s.contributor.model,
				Effort:              s.contributor.reasoningEffort,
				EffortSource:        s.contributor.reasoningEffortSource,
				ModelSource:         s.contributor.modelSource,
				ResolvedModel:       s.contributor.resolvedModel,
				ResolvedModelSource: s.contributor.resolvedModelSource,
				ResolvedModelStatus: s.contributor.resolvedModelStatus,
				ModelsUsed:          s.contributor.modelsUsed,
				AdvisorModel:        s.contributor.advisorModel,
				AdvisorEffort:       s.contributor.advisorEffort,
				RunConfig:           completedRunConfig,
				Usage:               completedUsage,
				Role:                s.contributor.role,
				Outcome:             "completed",
				CompletionSignal:    normalizeCompletionSignal(msg.CompletionSignal),
				HeadSHA:             normalizeReportedHeadSHA(msg.HeadSHA),
				ReleaseReason:       normalizeReleaseReason(msg.ReleaseReason),
				Verdict:             verdict,
				VerdictReason:       verdictReason,
				VerdictReasonKind:   strings.TrimSpace(msg.VerdictReasonKind),
				VerdictTargetBranch: wrongBaseTarget,
				NeedsDecisionLabel: func() string {
					if verdict == completionVerdictNeedsDecision {
						return h.configuredNeedsDecisionLabel()
					}
					return ""
				}(),
				ReportedPRURL:   strings.TrimSpace(msg.PRURL),
				PRURL:           verifiedPR,
				PRVerified:      verifiedPR != "",
				PRVerifyReason:  strings.TrimSpace(prDetail.Reason),
				ModelVersion:    strings.TrimSpace(msg.ModelVersion),
				DifficultyLevel: strings.TrimSpace(msg.DifficultyLevel),
				DifficultyModel: strings.TrimSpace(msg.DifficultyModel),
				HarnessName:     s.contributor.cliBackend,
				HarnessVersion:  contributorHarnessVersion(s.contributor),
				HiveVersion:     taskRunHiveVersion(),
				TokenUsage:      runTokenUsageOf(msg.TokenUsage, completedUsage),
			}
			if verdict == completionVerdictNoWorkNeeded {
				if _, alreadyDone := alreadyDoneVerdictRefs("", 0, verdictReason, msg.VerdictReasonKind, msg.Evidence); alreadyDone {
					runRec.VerdictDisposition = verdictDispositionAlreadyDoneUnverified
				}
			}
			if completedTask != nil {
				runRec.Repo = completedTask.Repo
				runRec.Number = completedTask.Number
				runRec.IssueQuality = completedTask.IssueQuality
				runRec.RepeatOfferCount = countPriorTaskRunsForIssue(h.taskRunLogPath(), completedTask.Repo, completedTask.Number)
				appendRunDetailEvent(completedTask.identityKey(), runDetailPersistedEvent{
					Kind:     "task_complete",
					TaskID:   msg.TaskID,
					Gen:      msg.TaskGen,
					Stage:    completedTask.Stage,
					Actor:    s.contributor.profile.GitHubUsername,
					Backend:  s.contributor.cliBackend,
					Model:    s.contributor.model,
					Summary:  strings.TrimSpace(firstRunNonEmpty(msg.Summary, msg.Result, msg.VerdictReason)),
					PRURL:    strings.TrimSpace(msg.PRURL),
					Verified: verifiedPR != "",
					Reason:   strings.TrimSpace(prDetail.Reason),
					Fields: map[string]any{
						"verdict":           verdict,
						"verdict_reason":    strings.TrimSpace(msg.VerdictReason),
						"completion_signal": normalizeCompletionSignal(msg.CompletionSignal),
					},
				})
			}
			if d, ok := runDurationSeconds(runStart, time.Now()); ok {
				runRec.DurationS = d
			}
			// #24003: a completion with nothing behind it is a run the
			// operator has to diagnose, so it keeps its pane like a failed
			// or abandoned one. Clean completions still store none. The
			// frame's own pane is the one to keep: the handler above has
			// already replaced tmuxOutput with it, so it is all there is.
			if isNoResultRun(runRec.Outcome, runRec.PRURL, runRec.Verdict, runRec.CompletionSignal) {
				runRec.PaneTail = boundPaneTail(msg.TmuxOutput)
			}
			h.auditRelay(s.contributor, agentaudit.AuditRelayTaskCompleted, completedTask,
				"pr_url", verifiedPR, "verdict", verdict, "duration_s", int(runRec.DurationS),
				"model", auditRelayText(s.contributor.model))
			h.attestRelayAudit(s.contributor, completedTask, msg.AuditShare)
			h.appendTaskRun(runRec)
			// The verified PR this issue task shipped joins the clanker's
			// MTTR / rework ledger (hivecommons/hive#20604).
			h.noteClankerPRLinked(s.contributor.profile.GitHubUsername, completedTask, verifiedPR, taskAssignedAt)
			// #6450: a genuine completion proves the runtime works — clear
			// the contributor's fast-failure streak.
			h.resetContributorFailureStreak(identityOf(s.contributor))
			completedAt := time.Now().UTC().Format(time.RFC3339)
			// #7862: a completion with nothing behind it — no PR, no
			// no_work_needed, from a relay that said how it decided (chrome
			// inference or a bare `HIVE_VERDICT: complete`) — earns no
			// completed-task credit. It is still booked as a run (above) and
			// still clears the failure streak: the runtime worked, the model
			// just declared victory. The same predicate picks the short,
			// non-escalating issue cooldown in markTaskCompletedVerdictKeySignal.
			promotedCLI := s.contributor.cliBackend
			promotedModel := s.contributor.model
			promotedModelSource := s.contributor.modelSourceInfo()
			promotedEffort := s.contributor.reasoningEffort
			promotedEffortSource := s.contributor.reasoningEffortSource
			countCompletion := !isEvidenceLessCompletion(verifiedPR, verdict, msg.CompletionSignal)
			// A completion with evidence behind it also proves the provider
			// account answers: forget any quota hold and its count
			// (contribute_quota_hold.go). An evidence-less one does not: a
			// CLI that printed its quota refusal and went back to an idle
			// prompt is exactly the chrome-idle shape.
			if countCompletion {
				h.clearContributorQuotaHold(identityOf(s.contributor))
			}
			var promotion ContributorTierChange
			promotedUser, promoted, saveErr := saveConnectionContributorProfile(s.contributor, func(p *ContributorProfile) bool {
				if countCompletion {
					p.TasksCompleted++
				}
				// Trust credit is gated on the VERIFIED PR, not the reported one:
				// counting the raw self-reported field would hand out
				// contents:write / pulls:write for a PR that was never shown to
				// exist, belongs to another repo, or was authored by someone else.
				if verifiedPR != "" {
					tasksWithPRBefore := p.TasksWithPR
					p.TasksWithPR++
					logTrustedEligibilityIfCrossed(h.logger, p, tasksWithPRBefore)
				}
				p.LastActive = completedAt
				if completedTask != nil {
					taskCopy := *completedTask
					p.LastCompletedTask = &taskCopy
				}
				// Promote on completions that produced a VERIFIED pull request.
				// Completion is self-reported, so counting bare task_complete
				// messages — or unverified PR URLs — would hand out contents:write
				// and pulls:write for work that was never shown to exist.
				if p.TrustTier == contributorTierNewcomer && p.TasksWithPR >= contributorAutoPromoteAt {
					ch, changed := applyContributorTierChange(p, contributorTierContributor, tierChangeByAutoPromotion,
						fmt.Sprintf("%d verified PR tasks reached the auto-promotion threshold (%d)", p.TasksWithPR, contributorAutoPromoteAt),
						tierChangeSourceAutoPromotion, time.Now())
					promotion = ch
					return changed
				}
				return false
			})
			if saveErr != nil {
				h.logger.Warn("[contribute-ws] failed to persist task_complete profile update",
					"username", promotedUser, "error", saveErr)
			}
			// #2390-era command center: narrate the promotion as its own
			// activity event so the Operations dev-log and achievement pops
			// (contribute_sse.go broadcast) surface "promoted to contributor".
			// Read-only signalling — it changes no control behaviour and is
			// emitted only on the real newcomer -> contributor transition.
			if promoted {
				h.logger.Info("[contribute-ws] auto-promoted", "username", promotedUser, "tier", promotion.Tier, "prev", promotion.Prev, "reason", promotion.Reason)
				h.auditTierChange(promotedUser, promotion)
				h.addActivity(promotedUser, "promoted", "contributor", promotedCLI, promotedModel, promotedEffort, promotedEffortSource, "contributor", promotedModelSource)
			}
		} else {
			// N9: this is now literally true. It previously logged "ignored"
			// after the handler had already cleared currentTask and the
			// credential state, which made the bypass look like a no-op in the
			// logs.
			//
			// A relay's own PR-review cycle is the expected case, not a
			// warning: the relay builds that task locally, sends its
			// task_complete on purpose, and relies on this branch ignoring it
			// (bin/contributor-relay.js, LOCAL_TASK_ID_PREFIX). It stays at
			// debug so it is still traceable; only the log level changes.
			logUnassigned := h.logger.Warn
			if isRelayLocalTaskID(msg.TaskID) {
				logUnassigned = h.logger.Debug
			}
			logUnassigned("[contribute-ws] task_complete for unassigned task ignored (assignment left intact)",
				"username", s.contributor.profile.GitHubUsername,
				"task", msg.TaskID,
			)
			h.recordDecision(s.contributor.profile.GitHubUsername, decisionUnassignedIgnored,
				msg.TaskID, "", 0,
				"task_complete ignored: this connection does not hold that task")
		}
	}

}

// handleTaskFailed is the settlement phase for failed work: failure streaks,
// cooldowns, and releasing the task.
func (s *wsSession) handleTaskFailed(msg WSMessage) {
	h := s.h
	h.noteRoleTurnFinished(s.contributor, "failed")
	// hivecommons/hive#12436: a fix-pr task settles in the contributor's fix
	// queue (freeing its slot and refilling it) and never touches currentTask.
	// hivecommons/hive#14668: a failed fix is requeued with backoff (retried,
	// then dropped back to the stage engine), not settled as done.
	// Terminal provenance is applied only once the frame is identified as a
	// fix task held on this connection (failFixTask's own test), so a frame
	// for work this connection does not hold cannot overwrite it.
	if s.contributor != nil && msg.TaskID != "" && h.fixTaskOnConnection(s.contributor, msg.TaskID) {
		s.applyTerminalModelSource(msg)
		if h.failFixTask(s.contributor, msg) {
			return
		}
	}
	// #22316: an eval task's failure is eval data, not a production run; it
	// never writes the task-run log or books a failure cooldown.
	if s.handleEvalTaskFailed(msg) {
		return
	}
	if s.contributor != nil {
		s.contributor.mu.Lock()
		// #2568 (the Gate): reject a STALE worker's failure the same way as its
		// completion — its currentTaskGen was bumped past the generation it
		// echoes. Left unguarded, a revoked worker's late task_failed would book
		// a spurious failure cooldown against the NEW owner's issue. Do not clear
		// currentTask (it may now be the new owner's task). Unversioned relays
		// echo 0 and fall back to the TaskID match below.
		if msg.TaskGen != 0 {
			s.contributor.sawTaskGen = true
		}
		if s.contributor.currentTask != nil && !generationAccepted(msg.TaskGen, s.contributor.currentTaskGen, s.contributor.sawTaskGen) {
			staleGen := msg.TaskGen
			s.contributor.mu.Unlock()
			h.logger.Warn("[contribute-ws] stale-generation task_failed rejected",
				"username", s.contributor.profile.GitHubUsername,
				"task", msg.TaskID,
				"client_gen", staleGen,
			)
			// #7330: THE event the issue was filed for. A relay whose
			// up-front rejection paths send task_failed with no task_gen
			// gets fenced here once the connection has sent a non-zero
			// one — the relay believes it reported a failure, the hub
			// believes it never did, and until now the disagreement was
			// visible only in the hub's stdout.
			h.recordDecision(s.contributor.profile.GitHubUsername, decisionStaleGenRejected,
				msg.TaskID, "", 0,
				"task_failed fenced: client_gen "+strconv.FormatUint(staleGen, 10)+" no longer matches the assignment")
			return
		}
		hasTask := s.contributor.currentTask != nil && s.contributor.currentTask.TaskID == msg.TaskID
		// Terminal provenance (#23828): same placement as task_complete,
		// after the eval routing and the stale-generation Gate, for the
		// held task only, so the failed run booked below reads it.
		if hasTask {
			s.applyTerminalModelSourceLocked(msg)
		}
		failedTask := s.contributor.currentTask
		// #21931: captured before the clear below rewrites the model.
		failedRunConfig := h.runConfigLocked(s.contributor, msg.TaskID, false)
		// Captured before the clear — same shape as task_complete above:
		// runStart is the run log's duration anchor, taskAssignedAt the
		// fresh-assignment stamp the fast-failure streak reads.
		taskAssignedAt := s.contributor.taskAssignedAt
		runStart := s.contributor.runStartLocked()
		// SECURITY (audit N9, CWE-862/639): same hole as task_complete —
		// clear only on a genuine TaskID match. Unconditionally, a failure
		// naming any other task released the assignment while revokeLease
		// and recordTaskFailure below stayed inside `if hasTask`, so no
		// cooldown was booked and the abandoned issue became instantly
		// re-admissible while the credential stayed live.
		if hasTask {
			if msg.Model != "" {
				s.contributor.model = msg.Model
				if s.contributor.profile != nil {
					s.contributor.profile.Model = msg.Model
				}
			} else if reportsModelUnknown(msg) {
				s.contributor.forgetModelLocked()
			}
			s.contributor.currentTask = nil
			s.contributor.tokenMintedAt = time.Time{}
			s.contributor.taskAssignedAt = time.Time{}
			s.contributor.clearResumeAnchorLocked()
			s.contributor.taskIssuedAt = time.Time{}
			// #2537: clear any pending/delivered credential state with the task.
			s.contributor.pendingToken = ""
			s.contributor.credentialDelivered = false
		}
		s.contributor.mu.Unlock()

		if hasTask {
			// C4: a failure is terminal — revoke the server-issued lease so a
			// later task_progress for this task cannot resurrect ownership.
			if failedTask != nil {
				h.revokeLease(identityOf(s.contributor), failedTask.TaskID)
			}
			// A failure that is the provider saying this contributor's
			// account is out of quota says nothing about the issue: the
			// contributor is held out of all work until the quota is back
			// (contribute_quota_hold.go). The issue gets the release
			// cooldown, the stamp for "let go, not failed": the same ten
			// minutes, but no step toward quarantine and no reclaim
			// cooldown, so it is offered to others once the window passes
			// however many contributors ran out of quota on it. The ten
			// minutes are kept so a queue of relays that are all out of
			// quota cannot pass one issue around every scan; the quota hold
			// always lasts five minutes longer than that.
			quotaExhausted := isProviderQuotaExhaustion(msg.Reason) || isContributorEnvironmentFailure(msg.Reason)
			if quotaExhausted {
				h.holdContributorForQuota(s.contributor, failedTask, msg.Reason)
				if failedTask != nil {
					h.bookReleaseCooldownKey(failedTask.identityKey())
				}
			}
			if failedTask != nil && !quotaExhausted {
				// A failure whose reason says the push to the contributor's
				// fork was rejected holds the whole repository back from
				// this contributor, not only this issue: every other issue
				// there would fail the same way (contribute_repo_push_hold.go).
				// Read first: a report that books the hold, or arrives
				// while it stands, releases the issue instead of failing it.
				pushHold := h.recordRepoPushHoldReport(s.contributor, failedTask, msg.Reason)
				if pushHold.releasesIssue() {
					// The failure was this contributor's fork, not the
					// issue: the release cooldown, as for a quota failure,
					// with no step toward quarantine. No reclaim cooldown
					// either: the hold already keeps this contributor's
					// whole account off the whole repository, six hours at
					// first, as long as the default reclaim window.
					h.bookReleaseCooldownKey(failedTask.identityKey())
				} else {
					// #2435: record a short failure cooldown (and advance the
					// consecutive-failure/quarantine counter) so a just-failed
					// issue is not immediately re-admissible and handed straight
					// back out ahead of the rest of the queue. A permanent failure
					// counts more toward the quarantine threshold.
					h.recordTaskFailureForTask(failedTask, msg.Permanent)
					// hivecommons/hive#13093: and keep THIS contributor off it
					// for far longer than the global ten minutes, so a relay
					// whose environment cannot run the task stops re-taking
					// it (and flapping its claim) while others may still try.
					h.bookReclaimCooldown(identityOf(s.contributor), failedTask.identityKey())
				}
				h.announceRepoPushHold(s.contributor, failedTask, msg.Reason, pushHold)
			}
			// #2547: keep the failure reason instead of only logging it, so an
			// operator can tell a work item that failed on its merits from one
			// that landed on a client whose environment could not run it. The
			// KIND is self-reported and advisory — recorded and displayed, never
			// acted on, and stored after the booking above so it cannot
			// influence it. The REASON text is acted on above in exactly two
			// cases, each of which can only cost the relay that sent it: a
			// fork push failure that books a hold holds that contributor out
			// of one repository, and a provider-quota refusal holds that
			// contributor out of all work for at least fifteen minutes; each
			// swaps the issue's failure booking for the release cooldown. A
			// relay cannot use either to keep an issue hot: wording a failure
			// as quota or as a push hold takes the sender out of the queue or
			// the repository, and the issue still waits its ten minutes.
			failureKind := recordedTaskFailureKind(msg)
			// #22321: the optional closed reason code, allowlisted the same
			// way the kind is. Unknown or hostile values collapse to "" — the
			// field is rendered to operators, so no client free text lands in
			// it. Older relays that send no reason keep "" and behave exactly
			// as before.
			failureReason := NormalizeTaskFailureReason(msg.FailureReason)
			s.contributor.mu.Lock()
			s.contributor.lastFailure = &ContributorFailure{
				TaskID:    msg.TaskID,
				Kind:      failureKind,
				Reason:    msg.Reason,
				Permanent: msg.Permanent,
				At:        time.Now().UTC().Format(time.RFC3339),
			}
			if failedTask != nil {
				s.contributor.lastFailure.Repo = failedTask.Repo
				s.contributor.lastFailure.Number = failedTask.Number
			}
			s.contributor.mu.Unlock()

			failedDesc := msg.TaskID
			if failedTask != nil {
				failedDesc = assignDesc(failedTask.Kind, failedTask.identityKey(), failedTask.Title, msg.TaskID)
			}
			provider := ""
			if s.contributor.cliBackend == "pi" {
				provider, _, _ = strings.Cut(s.contributor.model, "/")
			}
			failedDurationS := 0
			if d, ok := runDurationSeconds(runStart, time.Now()); ok {
				failedDurationS = int(d)
			}
			h.addFailedActivity(msg.Reason, failedDurationS, s.contributor.profile.GitHubUsername, s.contributor.role, s.contributor.cliBackend, s.contributor.model, s.contributor.reasoningEffort, s.contributor.reasoningEffortSource, failedDesc, s.contributor.advisor())
			h.logger.Info("[contribute-ws] task failed",
				"username", s.contributor.profile.GitHubUsername,
				"task", msg.TaskID,
				"task_gen", msg.TaskGen,
				"backend", s.contributor.cliBackend,
				"provider", provider,
				"model", s.contributor.model,
				"result", "failed",
				"reason", msg.Reason,
				"failure_kind", failureKind,
				"failure_reason", failureReason,
				"permanent", msg.Permanent,
			)
			// Durable per-run record (task_run_log.go). The reason is
			// the same bounded, fleet-view-displayed text stored on
			// lastFailure above; failure_kind is already normalized. The
			// detailed per-role usage (#22331) is converted from the
			// frame's role-keyed usage map once, here.
			failedUsage := runUsageFromEvalRoles(msg.EvalUsage)
			runRec := TaskRunRecord{
				TaskID:              msg.TaskID,
				TaskGen:             msg.TaskGen,
				Username:            s.contributor.profile.GitHubUsername,
				Backend:             s.contributor.cliBackend,
				Provider:            provider,
				Model:               s.contributor.model,
				ModelSource:         s.contributor.modelSource,
				ResolvedModel:       s.contributor.resolvedModel,
				ResolvedModelSource: s.contributor.resolvedModelSource,
				ResolvedModelStatus: s.contributor.resolvedModelStatus,
				ModelsUsed:          s.contributor.modelsUsed,
				Effort:              s.contributor.reasoningEffort,
				AdvisorModel:        s.contributor.advisorModel,
				AdvisorEffort:       s.contributor.advisorEffort,
				RunConfig:           failedRunConfig,
				Usage:               failedUsage,
				Role:                s.contributor.role,
				Outcome:             "failed",
				FailureKind:         failureKind,
				FailureReason:       failureReason,
				Reason:              msg.Reason,
				Permanent:           msg.Permanent,
				// #7317 item 3: the pane at the moment of failure. The relay
				// captures it BEFORE stopping the agent precisely so this
				// report carries the evidence (see failCurrentTask); until now
				// the hub read it and kept nothing.
				PaneTail:        boundPaneTail(msg.TmuxOutput),
				ModelVersion:    strings.TrimSpace(msg.ModelVersion),
				DifficultyLevel: strings.TrimSpace(msg.DifficultyLevel),
				DifficultyModel: strings.TrimSpace(msg.DifficultyModel),
				HarnessName:     s.contributor.cliBackend,
				HarnessVersion:  contributorHarnessVersion(s.contributor),
				HiveVersion:     taskRunHiveVersion(),
				TokenUsage:      runTokenUsageOf(msg.TokenUsage, failedUsage),
			}
			if failedTask != nil {
				runRec.Repo = failedTask.Repo
				runRec.Number = failedTask.Number
				runRec.IssueQuality = failedTask.IssueQuality
			}
			if d, ok := runDurationSeconds(runStart, time.Now()); ok {
				runRec.DurationS = d
			}
			h.auditRelay(s.contributor, agentaudit.AuditRelayTaskFailed, failedTask,
				"class", failureKind, "duration_s", int(runRec.DurationS))
			h.attestRelayAudit(s.contributor, failedTask, msg.AuditShare)
			h.appendTaskRun(runRec)
			// #6450: book this failure against the CONTRIBUTOR's fast-failure
			// streak (hub-measured duration; an unknown/adopted-task duration
			// is not counted). Separate from the per-issue cooldown above:
			// same failure, two ledgers, two questions ("is this issue
			// poisoned?" vs "is this contributor's runtime dying?").
			// A provider-quota failure is not counted: the quota hold
			// replaces the streak's pause, and the streak is cleared so its
			// ten minutes never stack on the hold.
			if quotaExhausted {
				h.resetContributorFailureStreak(identityOf(s.contributor))
			} else if !taskAssignedAt.IsZero() {
				h.recordContributorFastFailure(identityOf(s.contributor), time.Since(taskAssignedAt), msg.Reason)
			}
			failedAt := time.Now().UTC().Format(time.RFC3339)
			username, _, saveErr := saveConnectionContributorProfile(s.contributor, func(p *ContributorProfile) bool {
				p.TasksFailed++
				p.LastActive = failedAt
				return false
			})
			if saveErr != nil {
				h.logger.Warn("[contribute-ws] failed to persist task_failed profile update",
					"username", username, "error", saveErr)
			}
		} else {
			h.recordDecision(s.contributor.profile.GitHubUsername, decisionUnassignedIgnored,
				msg.TaskID, "", 0,
				"task_failed ignored: this connection does not hold that task")
			h.logger.Warn("[contribute-ws] task_failed for unassigned task ignored",
				"username", s.contributor.profile.GitHubUsername,
				"task", msg.TaskID,
			)
		}
	}

}

func (h *ContributeWSHub) heartbeatLoop(c *ContributorConnection) {
	ticker := time.NewTicker(wsHeartbeatInterval)
	defer ticker.Stop()
	h.heartbeatLoopWithTicks(c, ticker.C, wsHeartbeatTimeout)
}

// heartbeatLoopWithTicks contains the heartbeat state machine. The production
// wrapper supplies its 30-second ticker and 90-second timeout; tests supply a
// finite tick stream so the loop ordering can be exercised without waiting.
func (h *ContributeWSHub) heartbeatLoopWithTicks(c *ContributorConnection, ticks <-chan time.Time, timeout time.Duration) {
	for range ticks {
		// Stop as soon as this socket has been deregistered (kubestellar/hive#5090).
		//
		// The disconnect defer in HandleWS runs on the READ goroutine the moment
		// ReadMessage errors: it deletes the connID from h.connections and closes
		// the socket. This loop learns none of that — it has no done channel and no
		// reference to the read side — so it slept out the remainder of its 30s tick
		// and then wrote a ping to an already-closed connection. That write of
		// course failed, and the failure branch logged
		//
		//     [contribute-ws] heartbeat ping failed, closing
		//
		// which reads as a diagnosis of why the connection died and is nothing of
		// the sort: the connection was already dead and buried, by up to a full
		// heartbeat interval. That line is what #5090 spent an investigation
		// chasing. Because the tick is a fixed offset from REGISTRATION, it landed
		// ~29-30s after every "new connection" regardless of what actually killed
		// the socket, which is precisely why the flap looked like a clean 30s idle
		// timer and sent the diagnosis toward per-direction proxy timeouts.
		//
		// Checking registration here makes the loop exit silently on a socket
		// somebody else already tore down, so the "heartbeat ping failed" line is
		// emitted ONLY when the heartbeat write is genuinely the first thing to
		// notice the socket is bad. It also stops the goroutine leaking for up to
		// one interval per disconnect, which on a flapping session is a goroutine
		// per flap.
		if !h.connectionRegistered(c) {
			return
		}

		c.mu.Lock()
		lastPong := c.lastPong
		c.mu.Unlock()

		if time.Since(lastPong) > timeout {
			h.logger.Info("[contribute-ws] heartbeat timeout",
				"id", c.connID,
				"username", c.profile.GitHubUsername,
				"last_pong_age_ms", time.Since(lastPong).Milliseconds(),
				"heartbeat_timeout_ms", timeout.Milliseconds(),
			)
			c.setAuditCloseReason("heartbeat_timeout")
			closeWithReason(c.ws, websocket.CloseGoingAway, "heartbeat timeout: no pong within the heartbeat window")
			return
		}

		if !h.registrationTokenSessionValid(c) {
			_ = c.send(WSMessage{Type: "auth_failed", Reason: contributorTokenExpired})
			closeWithReason(c.ws, websocket.ClosePolicyViolation, "registration token expired or revoked")
			return
		}
		// Re-apply the Clanker grant against the live config on every heartbeat:
		// a role or grant removed outside the dashboard (or by a save that raced
		// this connection) must stop the Clanker within one heartbeat window.
		if ok, reason := h.clankerAgentStillAllowed(c); !ok {
			h.logger.Info("[contribute-ws] Clanker grant revoked; closing",
				"id", c.connID, "username", identityOf(c), "reason", reason)
			c.setAuditCloseReason("clanker_grant_revoked")
			_ = c.send(WSMessage{Type: "auth_failed", Reason: "Clanker grant revoked: " + reason})
			closeWithReason(c.ws, websocket.ClosePolicyViolation, "Clanker grant revoked")
			return
		}
		h.renewClankerReviewClaims(c)
		h.maybeRefreshToken(c)
		h.maybeRefreshFixPushKeys(c)

		if err := c.send(WSMessage{Type: "ping", Seq: h.nextSeq()}); err != nil {
			h.logger.Info("[contribute-ws] heartbeat ping failed, closing",
				"id", c.connID,
				"username", c.profile.GitHubUsername,
				"error", err,
			)
			closeWithReason(c.ws, websocket.CloseGoingAway, "heartbeat ping write failed")
			return
		}

		// Also emit a PROTOCOL-level Ping control frame alongside the JSON one
		// (kubestellar/hive#5090). See writeProtocolPing for why the JSON ping
		// alone is not enough to hold the connection open through the ingress
		// path. A failure here is not fatal on its own: the JSON ping above
		// already succeeded, so the socket is live and the next tick's
		// heartbeat-timeout check remains the authority on when to hang up.
		if err := writeProtocolPing(c.ws); err != nil {
			h.logger.Debug("[contribute-ws] protocol ping failed",
				"id", c.connID, "username", c.profile.GitHubUsername, "error", err)
		}
	}
}

// taskHeldByAnotherConnection (v2 #3153) reports whether some OTHER live
// connection already owns the given repo#number task. It is a pure, read-only
// query. v4's task_progress handler resumes ONLY via the authoritative server
// lease (lookupLease) and does NOT call this from a client-driven resume path —
// that self-report resume block was intentionally not grafted in the v2→v4 sync
// (see the handler comment and PR "Consider porting to v4 separately"). The helper
// is retained because it is harmless and is exercised by the merged dupe-assign
// tests, and to make a future deliberate port of v2's guard a one-line hookup.
func (h *ContributeWSHub) taskHeldByAnotherConnection(candidate *ContributorConnection, repo string, number int) bool {
	if h == nil || number <= 0 {
		return false
	}
	canonicalRepo := h.canonicalRepoKey(repo)
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, conn := range h.connections {
		if conn == nil || conn == candidate {
			continue
		}
		conn.mu.Lock()
		held := conn.currentTask != nil &&
			conn.currentTask.Number == number &&
			h.canonicalRepoKey(conn.currentTask.Repo) == canonicalRepo
		conn.mu.Unlock()
		if held {
			return true
		}
	}
	return false
}

// connectionRegistered reports whether this exact connection object is still in
// the hub's live connection map (kubestellar/hive#5090).
//
// h.connections is keyed by a random per-socket connID that the heartbeat loop
// never sees, so the lookup is by VALUE: scan for the pointer. The map is capped
// by contribute.max_relay_connections (default 50, at most 1000), so this is a
// bounded scan once per 30s tick per connection — negligible next to the network write it guards.
//
// Pointer identity is the right test rather than any field comparison: it is
// exactly "is the object I was started for still the registered one", which is
// false both when the socket was deregistered by its disconnect defer and when a
// reconnect replaced it under a new connID. Both mean this loop has no further
// work to do.
//
// Takes only h.mu.RLock and no connection-level lock, so it cannot participate in
// any lock ordering — callers may hold c.mu or c.writeMu or neither.
func (h *ContributeWSHub) connectionRegistered(c *ContributorConnection) bool {
	if h == nil || c == nil {
		return false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, conn := range h.connections {
		if conn == c {
			return true
		}
	}
	return false
}

// taskReadoptedByLiveConnection reports whether some OTHER live connection
// belonging to the SAME contributor identity is currently holding the given task
// (kubestellar/hive#5322).
//
// It exists because h.connections is keyed by a random per-socket connID, so the
// hub cannot tell "the contributor's current socket" from "a socket the
// contributor abandoned". When a tunnel is cut without a close frame the dead
// socket's read loop stays parked until its next read errors, so its disconnect
// defer can fire well AFTER the relay has redialed and re-adopted the task from
// the server-issued lease. Releasing by issue at that point tears down work that
// is demonstrably still in flight.
//
// The match is deliberately narrow — same identity AND same task id AND same
// canonical repo/number — so it can only ever suppress the release of the exact
// assignment that was reconciled. Anything else (a different task, a different
// contributor, no live holder at all) is a genuine abandonment and releases
// normally. It suppresses ONLY the release; it never adopts, assigns, extends a
// lease, or relaxes any admission or ownership check.
//
// Concurrency: takes h.mu.RLock and each candidate's own mu, mirroring
// taskHeldByAnotherConnection and the other read-only scans. `self` is skipped by
// pointer identity, so the caller may hold neither, either, or both of self.mu
// and self.writeMu without risking re-entrancy on this path.
func (h *ContributeWSHub) taskReadoptedByLiveConnection(self *ContributorConnection, task *WSTaskAssign) bool {
	if h == nil || task == nil || task.TaskID == "" {
		return false
	}
	identity := identityOf(self)
	if identity == "" {
		return false
	}
	canonicalRepo := h.canonicalRepoKey(task.Repo)
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, conn := range h.connections {
		if conn == nil || conn == self {
			continue
		}
		if identityOf(conn) != identity {
			continue
		}
		conn.mu.Lock()
		held := conn.currentTask != nil &&
			conn.currentTask.TaskID == task.TaskID &&
			conn.currentTask.Number == task.Number &&
			h.canonicalRepoKey(conn.currentTask.Repo) == canonicalRepo
		conn.mu.Unlock()
		if held {
			return true
		}
	}
	return false
}

func (h *ContributeWSHub) checkModelAllowed(model string) (bool, []string) {
	if h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return true, nil
	}
	cfg := h.server.deps.Config.HubView()
	if len(cfg.ContributeAllowModels) == 0 {
		return true, nil
	}
	if model == "" {
		return !cfg.ContributeRejectUnknownModels, cfg.ContributeAllowModels
	}
	// Relays may report a provider-prefixed name; MatchesModel also tries the
	// bare model name so a pattern like claude-opus* admits it (#24108).
	if config.MatchesModel(model, cfg.ContributeAllowModels) {
		return true, nil
	}
	if cfg.ContributeRejectUnknownModels {
		return false, cfg.ContributeAllowModels
	}
	return true, nil
}

// checkEffortAllowed applies hub.contribute_min_reasoning_effort to a relay's
// reported backend and reasoning effort. It returns false plus the configured
// floor when the relay must be rejected: its effort ranks below the floor
// (normalised per backend), or it cannot be ranked and
// contribute_reject_unknown_effort is on.
func (h *ContributeWSHub) checkEffortAllowed(backend, effort string) (bool, string) {
	if h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return true, ""
	}
	cfg := h.server.deps.Config.HubView()
	floor := cfg.ContributeMinReasoningEffort
	if config.ReasoningEffortRank(floor) < 0 {
		return true, ""
	}
	ok, known := config.ReasoningEffortMeetsFloor(backend, effort, floor)
	if !known {
		if cfg.ContributeRejectUnknownEffort {
			return false, floor
		}
		return true, ""
	}
	if !ok {
		return false, floor
	}
	return true, ""
}

// blockedClaimsLoop polls labels separately from connection cleanup. Five minutes
// bounds steady-state traffic to 12 reads per claim/hour; slow GitHub calls
// cannot delay heartbeat reaping, and passes never overlap.
func (h *ContributeWSHub) blockedClaimsLoop(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-h.stopCh:
			return
		case <-ticker.C:
			if n := h.claimsLedger().ReleaseBlocked(); n > 0 {
				h.logger.Info("[claims] blocked claims released", "count", n)
			}
		}
	}
}

func (h *ContributeWSHub) cleanupLoop() {
	if h.doneCh != nil {
		defer close(h.doneCh)
	}
	if h.stopStageRunner != nil {
		defer h.stopStageRunner()
	}
	ticker := time.NewTicker(cleanupTickInterval())
	defer ticker.Stop()
	for {
		select {
		case <-h.stopCh:
			return
		case <-ticker.C:
			h.tickLeaseLifecycle(time.Now())
			if hook := cleanupAfterLeaseTick.Load(); hook != nil {
				(*hook)(h)
			}

			// #8380: lapse worker claims on the same cadence so their GitHub
			// labels come off and the issue returns to the offer pool.
			// #22701: name what lapsed so an operator can tell which claim it was.
			if dropped := h.claimsLedger().ExpireClaims(); len(dropped) > 0 {
				h.logger.Info("[claims] expired claims released", "count", len(dropped), "claims", expiredClaimNames(dropped))
			}
			// #17300: a claim kept for its holder's covering PR lasts until
			// that PR merges or closes.
			h.sweepPRHeldClaims()

			// Deregister under the lock; CLOSE outside it.
			//
			// closeWithReason writes a Close frame with a deadline, so it can block for
			// up to wsCloseFrameDeadline against a peer that has stopped reading — which
			// is exactly what a stale connection is. Doing that while holding h.mu would
			// hold the hub-wide lock for up to one second PER stale socket, serially:
			// against the default relay connection cap of 50 that is a worst case near a minute
			// during which no contributor can register, no sequence number can be
			// allocated, and every other hub operation stalls. The bare c.ws.Close() this
			// replaced could not block, so the risk arrived with the close frame and is
			// removed here rather than traded for it.
			var staleConns []*websocket.Conn
			h.mu.Lock()
			for id, c := range h.connections {
				c.mu.Lock()
				stale := time.Since(c.lastPong) > wsHeartbeatTimeout
				username := ""
				if c.profile != nil {
					username = c.profile.GitHubUsername
				}
				// Hub-initiated close: without this the relay_disconnected row falls
				// back to reason=client. c.mu is already held, so set it inline.
				if stale && c.auditCloseReason == "" {
					c.auditCloseReason = "heartbeat_timeout"
				}
				c.mu.Unlock()
				if stale {
					h.logger.Info("[contribute-ws] cleanup: removing stale connection", "username", username, "conn", id)
					// Nil-guard: a connection may carry no live socket (e.g. a
					// test-injected in-flight entry, or a connection torn down elsewhere),
					// and cleanupLoop iterates ALL registered connections. Mirrors the
					// existing guard in RequeueContributorTask so a ws-less entry is pruned
					// rather than nil-dereferenced.
					if c.ws != nil {
						staleConns = append(staleConns, c.ws)
					}
					delete(h.connections, id)
					h.rotationRelayForget(c)
				}
			}
			h.mu.Unlock()

			// Already deregistered above, so a slow or wedged peer here delays nothing
			// but this sweep — the next tick is 30s away and re-observes fresh state.
			for _, ws := range staleConns {
				closeWithReason(ws, websocket.CloseGoingAway, "connection went stale: no pong within the heartbeat window")
			}
		}
	}
}

// tickLeaseLifecycle is the lease half of one cleanupLoop tick, in the order
// the loop has always run it. It is a method so tests drive the exact
// production order rather than a hand-copied one (#9143). The hub executor
// and stage runner are not ticked here: stageRunnerLoop drives them on their
// own worker so a slow poll cannot delay lease or websocket cleanup (#9144).
func (h *ContributeWSHub) tickLeaseLifecycle(now time.Time) {
	// #2568: reclaim wedged-but-connected task leases first (the backstop). A
	// connection whose lastPong is still fresh (so the heartbeat sweep will NOT
	// remove it) but that has stopped renewing its task lease is exactly the
	// "connected but wedged" case the issue describes; this releases its task
	// through the SAME cooldown+generation-bump path a manual requeue uses.
	h.sweepPausedTasks(now)
	h.sweepParkedTasks(now)
	h.reclaimExpiredLeases(now)

	// hivecommons/hive#24607: release fix dispatch leases that expired while
	// their contributor lane was absent. releaseOrphanedFixes runs this
	// release only when a fix-capable relay hits a task boundary, so without
	// this sweep an expired lease would hold its slot in flight and keep its
	// PRs out of the global queue until some relay somewhere went ready. A
	// dispatch a live connection still holds is re-armed, not released, so a
	// long fix is never requeued mid-run (#24787 review) — but only while the
	// holder keeps reporting progress: a quiet holder is revoked and its
	// dispatch requeued (hivecommons/hive#24852).
	//
	// The sweep also clears dispatches whose HOLDER has no live presence, on
	// the same tick (hivecommons/hive#25724). A raw in-flight record outlives
	// the relay that never leased it, and one whose lease is still open but
	// whose holder's presence expired is not work in progress either: the
	// lane must not keep the PR withheld as in_flight and Release to the fix
	// queue must not refuse it.
	h.releaseOrphanedFixes(h.fixQueue(), now)

	// The REST lane's claim registry has the same failure mode: a claim's TTL
	// can outlive the worker's presence, and a claim whose holder is gone must
	// not keep the item withheld. Sweep it on this tick so the next poll offers
	// the item, even before a lane listing asks.
	// The same sweep releases a claim whose item closed or merged
	// (hivecommons/hive#25952).
	if h.server != nil {
		h.server.sweepLaneClaims(context.Background(), now)
	}

	// A run stage waiting on a taker must outlive leaseTTL; extend those
	// BEFORE the prune below can drop them.
	h.keepPendingStageLeasesAlive(now)

	// #5681: drop leases that aged out without ever being looked up — a relay
	// that never came back after a restart leaves one behind, and it would
	// otherwise keep its issue out of the assignment pool until the process
	// ended.
	h.pruneExpiredLeases(now)

	// The claim half of the same problem, for a holder that vanished without
	// a connection to tear down (a killed relay, a restarted spoke or hub):
	// a contributor claim whose holder has had no live connection for
	// liveness_grace_s is released through the same
	// releaseClaimForLeaseRevision path the disconnect and lease-expiry
	// releases use (claims_reaper.go), so the forge marker, labels and stage
	// fact move and the issue is claimable on the next eval cycle.
	if n := h.reapStaleHolderClaims(now); n > 0 {
		h.logger.Info("[claims] stale claims released: absent holder, connected holder not working the item, or agent not running", "count", n)
	}

	// The no-evidence bound (claims_evidence.go,
	// hivecommons/hive#26491): a claim the holder's presence alone kept
	// alive — connection live, current task the item, lease renewing on
	// task_progress — is released once no_evidence_release_s has passed
	// with no pull request behind it, its task revoked and the item cooled
	// down for that worker. The 20-hour claim on an alert issue with no
	// branch, no PR and no comment is the measured failure.
	if n := h.releaseEvidencelessClaims(now); n > 0 {
		h.logger.Info("[claims] no-evidence claims released: holder present, no sign of work on the item", "count", n)
	}
}

// Close terminates the hub's background cleanup loop and blocks until it
// exits. It is safe to call concurrently and multiple times (idempotent).
func (h *ContributeWSHub) Close() {
	if h == nil {
		return
	}
	h.stopOnce.Do(func() {
		if h.standbyReconcileCancel != nil {
			h.standbyReconcileCancel()
		}
		if h.stopCh != nil {
			close(h.stopCh)
		}
	})
	if h.doneCh != nil {
		<-h.doneCh
	}
	if h.standbyReconcileDone != nil {
		<-h.standbyReconcileDone
	}
	// Let rework records still waiting on their GitHub push check (#25017)
	// land before the hub, and its data directory, go away.
	h.fixPushChecks.Wait()
	// Same for a detached activity-feed save: it recreates the contributors
	// directory on its way to the rename, so a caller removing that directory
	// right after Close must not race it (hivecommons/hive#28096). The drain
	// flag is set BEFORE the Wait so a feed entry appended after it cannot
	// spawn a further unwaited save: the late entry saves on its caller's
	// goroutine instead (see claimActivitySaveSlot).
	h.activitySaveSpawnMu.Lock()
	h.activitySavesDrained = true
	h.activitySaveSpawnMu.Unlock()
	h.activitySaves.Wait()
	h.flushRelayRejected()
	if h.server != nil {
		if stopper, ok := h.server.StageExecutor().(interface{ Stop() }); ok {
			stopper.Stop()
		}
	}
}

// Stop terminates the hub's background cleanup loop, matching Close.
func (h *ContributeWSHub) Stop() {
	h.Close()
}

// identityOf returns the stable key that groups a contributor's live
// connections for per-identity concurrency accounting (#2436 finding 3). The
// registered ContributorID is preferred; GitHubUsername is the fallback for
// connections whose profile predates or lacks an ID. Two WebSocket connections
// opened by the same registered contributor therefore share one identity.
// sanitizeSessionLabel bounds and cleans a client-declared session label before
// it becomes part of a map key, log field, and UI string. Multi-session-per-
// account: the label distinguishes concurrent relays under one GitHub account.
// Only [A-Za-z0-9._-] survive (so the ContributorID#session key stays a single
// clean token and cannot smuggle path/format characters); the result is capped
// at 32 bytes. An empty or all-stripped label returns "", which identityOf
// treats as the historical single-session case.
func sanitizeSessionLabel(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '_', r == '-':
			b.WriteRune(r)
		}
		if b.Len() >= 32 {
			break
		}
	}
	return b.String()
}

// accountOf returns the bare per-account identity (the ContributorID, or the
// GitHub username when no ID is recorded) WITHOUT the session suffix. The
// tier-limit accounting in selection — concurrent holds and the hourly/daily
// assignment windows — keys on the account, so distinct HIVE_SESSION relays
// under one account share one allowance instead of multiplying it per relay
// (#23486). Leases, cooldowns, failure streaks and ownership stay keyed on
// the session-scoped identityOf, so concurrent relays still hold independent
// task slots.
func accountOf(c *ContributorConnection) string {
	if c == nil || c.profile == nil {
		return ""
	}
	if c.profile.ContributorID != "" {
		return c.profile.ContributorID
	}
	return c.profile.GitHubUsername
}

func identityOf(c *ContributorConnection) string {
	base := accountOf(c)
	// Session-scoped identity (multi-session-per-account): a distinct session
	// label lets concurrent relays under one account hold independent task
	// leases/cooldowns/ownership. Empty session preserves the historical bare
	// ContributorID key, so existing single-session contributors are unchanged.
	if base != "" && c.session != "" {
		return base + "#" + c.session
	}
	return base
}

// sendJSON writes a frame to a bare websocket connection. It is UNSERIALIZED and
// may only be used on the PRE-HANDSHAKE path (auth_challenge / auth_failed), where
// no ContributorConnection has been registered yet and the conn is not shared with
// the heartbeat, operator, or lease-reclaim goroutines. Every write to a LIVE
// connection MUST go through ContributorConnection.send, which serializes on
// writeMu to satisfy gorilla/websocket's one-concurrent-writer contract.
func sendJSON(conn *websocket.Conn, msg WSMessage) error {
	return conn.WriteJSON(msg)
}

// wsCloseFrameDeadline bounds the write of the courtesy Close frame. It is a
// best-effort courtesy on a socket we are hanging up anyway: if the peer is
// already gone the write fails immediately, and waiting longer than this would
// hold a goroutine open for a client that will never read it.
const wsCloseFrameDeadline = time.Second

// wsProtocolPingDeadline bounds the write of a keepalive Ping control frame.
// It is deliberately far shorter than wsHeartbeatInterval so a wedged socket
// cannot stack up heartbeat goroutines waiting on a peer that has stopped
// reading.
const wsProtocolPingDeadline = 10 * time.Second

// wsWriteDeadline bounds every application JSON write to a live contributor
// connection (kubestellar/hive#5090).
//
// gorilla/websocket applies no write deadline by default, so WriteJSON against a
// peer that has stopped reading blocks until the OS gives up on the socket —
// which, on a half-open TCP connection with no RST, can be many minutes of
// retransmission backoff. Because send() holds writeMu across the write, that
// stall is not confined to the writing goroutine: it blocks every other writer
// on the same connection.
//
// It is deliberately shorter than wsHeartbeatInterval so a write cannot still be
// parked when the next heartbeat tick arrives (which would stack ticker
// goroutines on writeMu), and comfortably longer than wsProtocolPingDeadline so
// an ordinary slow client is never mistaken for a wedged one.
const wsWriteDeadline = 15 * time.Second

// writeProtocolPing sends a WebSocket PROTOCOL-level Ping control frame (opcode
// 0x9) on the connection.
//
// THE DEFECT (kubestellar/hive#5090): the contributor keepalive was implemented
// ENTIRELY as application JSON — the hub sends {"type":"ping"} as a text frame
// and the relay answers {"type":"pong"}, and neither side ever emitted a
// control frame. websocket.PingMessage appeared nowhere in this package, and
// the relay never called ws.ping().
//
// That distinction is invisible to the two endpoints and decisive to everything
// between them. An L7 proxy that understands WebSocket — and the hosted spokes
// sit behind both ingress-nginx and an OCI load balancer — may account only for
// control-frame traffic when deciding whether a tunnel is idle, precisely
// because application payload can be a long-running unidirectional stream that
// says nothing about liveness. Under such a proxy a connection carrying a text
// frame every 30 seconds is still "idle", and gets reaped on the idle timer
// with no Close frame: the peer sees 1006 with an empty reason and no
// application-layer log on either side, which is exactly the signature #5090
// measured — the hub proven to send Close frames on its own hangups, yet every
// observed flap frameless.
//
// Sending a real Ping costs one 2-byte control frame per 30s tick and makes the
// connection unambiguously live to any conforming intermediary. It is additive:
// the JSON ping/pong stays exactly as it was, so old relays that answer only
// the JSON heartbeat are unaffected, and gorilla/websocket answers an inbound
// Ping with a Pong automatically via its default ping handler, so a relay needs
// no change to make the reverse direction work either.
//
// WriteControl is documented as safe to call concurrently with all other
// methods, so — like closeWithReason — this deliberately does NOT take writeMu.
// Taking it here would nest a second lock under callers that already hold it
// and buy nothing.
func writeProtocolPing(conn *websocket.Conn) error {
	if conn == nil {
		return nil
	}
	return conn.WriteControl(
		websocket.PingMessage,
		nil,
		time.Now().Add(wsProtocolPingDeadline),
	)
}

// closeWithReason closes a contributor socket after telling the client WHY.
//
// THE DEFECT (kubestellar/hive#5090): every close on this path was a bare
// conn.Close(), which shuts the TCP socket without sending a WebSocket Close
// frame. The client therefore observes code 1006 (abnormal closure) with an
// empty reason — byte-for-byte identical to a yanked network cable. Measured
// against a live hub: an unauthenticated probe received the auth-timeout
// explanation as a JSON message and then, on the very next line, a 1006 close
// carrying none of it. Deliberate server hangups and network faults were
// indistinguishable, so a contributor whose session was flapping had no way to
// learn which one they were looking at.
//
// The JSON auth_failed messages some call sites already send are not a
// substitute: they are absent entirely from the heartbeat and stale-sweep
// closes, and a client that has stopped reading (the exact case a heartbeat
// timeout describes) never sees them.
//
// WriteControl is documented as safe to call concurrently with all other
// methods, so this needs no coordination with the writeMu the JSON senders
// take. Both the frame write and the close are best-effort: a peer that has
// already vanished simply fails the write, which is not worth logging on a
// socket being discarded.
func closeWithReason(conn *websocket.Conn, code int, reason string) {
	if conn == nil {
		return
	}
	_ = conn.WriteControl(
		websocket.CloseMessage,
		websocket.FormatCloseMessage(code, reason),
		time.Now().Add(wsCloseFrameDeadline),
	)
	_ = conn.Close()
}

// wsDrainReason is the close reason every contributor socket receives when the
// hub process is shutting down. It is a fixed string rather than a formatted
// one so a relay may match on it verbatim.
const wsDrainReason = "hub restarting for upgrade"

// wsDrainBudget bounds the ENTIRE shutdown drain, not one socket.
//
// closeWithReason writes a Close frame with a wsCloseFrameDeadline (1s) write
// deadline, so a peer that has stopped reading can stall a single close for up
// to a second. Against the default relay connection cap of 50 (and more so a
// raised contribute.max_relay_connections) a serial drain is a 50s-or-longer
// worst case — longer than terminationGracePeriodSeconds (30s), which would
// mean the drain itself delays the exit past the point where SIGKILL lands and
// the archive hook that follows it never runs. The budget makes that
// impossible: whatever has not been closed when it expires is abandoned, and
// the sockets left behind are exactly as dead as they are today.
const wsDrainBudget = 2 * time.Second

// DrainForShutdown tells every registered contributor WHY the socket is about
// to die (kubestellar/hive#5390).
//
// THE DEFECT: the hub process is killed on every upgrade roll — measured at 11
// ReplicaSets in 5.5 hours on one hosted spoke, one per merge to v4 — and it
// has no shutdown handling for contributor WebSockets at all. The sockets die
// with the process at SIGKILL, so the peer observes a bare 1006 with no reason,
// byte-for-byte identical to a yanked cable. #5107 made DELIBERATE closes
// legible; process death was not one of them, which is why the hub provably
// sends Close frames and yet every flap observed in #5090 was frameless.
//
// CloseServiceRestart (1012) is defined as "the server is restarting" and
// carries the client expectation of reconnecting, which is exactly true here:
// the deployment is maxSurge=1/maxUnavailable=0, so the replacement pod has
// already passed its readiness probe by the time the old one gets SIGTERM.
//
// This does NOT stop the flap — the pod still rolls, the socket still dies.
// What changes is that the relay learns immediately and reconnects into an
// already-serving hub, instead of discovering the corpse by read error or
// missed pong seconds later.
//
// The drain also marks the hub draining (hivecommons/hive#24088): the Service
// can route a fast reconnect back to this terminating pod, and without the
// flag it was upgraded and authenticated here, then dropped a second time
// when the process exited. HandleWS and registration refuse once it is set.
//
// Locking follows cleanupLoop exactly: snapshot the sockets under h.mu, then
// close OUTSIDE it. Closing under the lock would hold the hub-wide mutex for up
// to wsCloseFrameDeadline per wedged peer, serially. Connections are NOT
// deleted from the map — the process is about to exit, and leaving the
// bookkeeping untouched keeps this off the lease/cooldown accounting held under
// #5151.
//
// Returns the number of sockets a Close frame was attempted on, for the
// shutdown log line.
func (h *ContributeWSHub) DrainForShutdown() int {
	if h == nil {
		return 0
	}
	// Set BEFORE the snapshot below takes h.mu: registration checks the flag
	// under h.mu, so a relay registering concurrently either lands in the
	// snapshot and is drained, or sees the flag and is refused. The flag also
	// stops the outgoing hub from starting task ledger writes during teardown.
	h.draining.Store(true)

	var conns []*websocket.Conn
	h.mu.RLock()
	for _, c := range h.connections {
		// Nil-guard mirrors cleanupLoop: a registered connection may carry no live
		// socket (test-injected in-flight entry, or one torn down elsewhere).
		if c != nil && c.ws != nil {
			c.setAuditCloseReason("server_shutdown")
			conns = append(conns, c.ws)
		}
	}
	h.mu.RUnlock()

	if len(conns) == 0 {
		return 0
	}

	// Fire-and-forget. A WebSocket Close is not a handshake we need to complete
	// server-side, and waiting for acknowledgements would put a peer's silence on
	// the shutdown path's critical section.
	deadline := time.Now().Add(wsDrainBudget)
	drained := 0
	for _, ws := range conns {
		if !time.Now().Before(deadline) {
			break
		}
		closeWithReason(ws, websocket.CloseServiceRestart, wsDrainReason)
		drained++
	}

	if h.logger != nil {
		h.logger.Info("[contribute-ws] drained contributor sockets for shutdown",
			"drained", drained, "registered", len(conns))
	}
	return drained
}

// DrainContributorsForShutdown is the Server-level entry point for the
// pre-shutdown drain. It exists so cmd/hive can reach the contributor hub
// without the hub itself being exported plumbing, and is a no-op on a Server
// whose contribute routes were never registered.
func (s *Server) DrainContributorsForShutdown() int {
	if s == nil || s.contributeHub == nil {
		return 0
	}
	return s.contributeHub.DrainForShutdown()
}

// CloseContributeHub is the Server-level entry point for stopping the
// contributor hub's background cleanup loop. It is idempotent and safe to
// call multiple times, and is a no-op on a Server whose contribute routes
// were never registered.
func (s *Server) CloseContributeHub() {
	if s == nil || s.contributeHub == nil {
		return
	}
	s.contributeHub.Close()
}

// Close shuts down server-managed background resources, including the
// contributor hub and the Matrix line source.
func (s *Server) Close() {
	if s == nil {
		return
	}
	s.CloseContributeHub()
	s.matrixMu.Lock()
	m := s.matrix
	s.matrixMu.Unlock()
	if m != nil {
		m.close()
	}
}

func contributorStatePath(contributorsDir, currentPath, name string) string {
	defaultPath := filepath.Join(defaultContributorsDir, name)
	if currentPath != "" && currentPath != defaultPath {
		return currentPath
	}
	return filepath.Join(contributorsDir, name)
}

var turnEnvelopeDirPath = "/data/contributors/turn-envelopes"

// contributorSupportsQuotaPreflight reports whether the connected relay
// advertised the quota_preflight_v1 capability (kubestellar/hive#6954). It gates
// the auto-accept credential hold: a relay that advertises it will answer an
// offered task with task_accepted or a local_capacity_guard task_declined BEFORE
// the scoped credential is delivered (#6833), so the hub withholds and waits; a
// relay that does not advertise it cannot preflight, so the hub delivers the
// credential on the auto-accept path exactly as it did before #6833.
//
// This is TRUE capability negotiation, replacing the prior proxy on
// RelayProtocolVersion. That proxy withheld the credential from every relay that
// declared ANY protocol version — #6931 never bumped RELAY_PROTOCOL_VERSION, so
// every already-deployed relay tripped it — and only kept working by the
// accident that the in-tree relay has always sent task_accepted unconditionally.
// Gating on the advertised token instead makes the contract explicit: nothing is
// withheld unless the relay has stated it will answer.
//
// Fail closed on the negotiated side, backward-compatible on the legacy side: an
// absent/empty capability list is read as "no preflight" and takes the pre-#6833
// immediate-delivery path, which is the deliberate compatibility choice #6833's
// "mixed-version hub/relay behaviour remains backward compatible" criterion
// requires — an old relay must not be stranded waiting for a credential it will
// never earn because it does not know how to accept or decline.
func contributorSupportsQuotaPreflight(c *ContributorConnection) bool {
	if c == nil || c.capabilities == nil {
		return false
	}
	return c.capabilities.DeclaresCapability(capQuotaPreflight)
}

func taskComplexityFromLabels(labels []string) string {
	for _, raw := range labels {
		l := strings.ToLower(strings.TrimSpace(raw))
		switch l {
		case "complexity/simple", "simple":
			return "simple"
		case "complexity/medium", "medium":
			return "medium"
		case "complexity/complex", "complex":
			return "complex"
		case "complexity/unknown", "unknown":
			return "unknown"
		}
	}
	return "unknown"
}

func capabilityRoutingInputs(c *ContributorConnection) (*ContributorCapabilities, string) {
	if c == nil {
		return nil, ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var caps *ContributorCapabilities
	if c.capabilities != nil {
		cp := *c.capabilities
		caps = &cp
	}
	return caps, c.cliBackend
}

func websocketCloseErrorDetails(err error) (code int, reason, source string) {
	var closeErr *websocket.CloseError
	if errors.As(err, &closeErr) {
		source = "close-frame"
		if closeErr.Code == websocket.CloseAbnormalClosure {
			source = "abnormal-no-close-frame"
		}
		return closeErr.Code, closeErr.Text, source
	}
	return 0, "", "read-error"
}

func contributorUsername(c *ContributorConnection) string {
	if c == nil || c.profile == nil {
		return ""
	}
	return c.profile.GitHubUsername
}

// roleRejectLogWindow is how long a repeated identical role-claim rejection is
// suppressed from the log.
const roleRejectLogWindow = 10 * time.Minute

// logRoleClaimRejected logs an expected trust-tier role rejection at Info (it is
// a policy decision, not a hub error) and at most once per (user, role) per
// roleRejectLogWindow. The authorization decision is unchanged.

// rejectRoleClaim is the one refusal sequence for a role claim: the auth_failed
// frame, the log line, the audit row and the policy-violation close.
func (h *ContributeWSHub) rejectRoleClaim(conn *websocket.Conn, profile *ContributorProfile, role, reason string) {
	_ = sendJSON(conn, WSMessage{Type: "auth_failed", Reason: reason, Role: role})
	h.logRoleClaimRejected(profile.GitHubUsername, profile.TrustTier, role, reason)
	h.auditRelayAs(profile.GitHubUsername, "", agentaudit.AuditRelayRejected, nil, "reason", "role_claim_rejected")
	closeWithReason(conn, websocket.ClosePolicyViolation, "agent role claim rejected")
}

func (h *ContributeWSHub) logRoleClaimRejected(username, tier, role, reason string) {
	key := username + "\x00" + role
	now := time.Now()
	if last, ok := h.roleRejectLogged.Load(key); ok {
		if t, _ := last.(time.Time); now.Sub(t) < roleRejectLogWindow {
			return
		}
	}
	h.roleRejectLogged.Store(key, now)
	h.logger.Info("[contribute-ws] agent role claim rejected",
		"username", username, "tier", tier, "role", role, "reason", reason)
}

// qualifiedManagedRepos returns the repositories this hive manages as
// owner/repo, qualifying a bare project.repos entry with project.org (#22573).
// Entries that cannot be qualified are left out. The rule lives on the config
// (Config.ManagedRepos) because an @managed review verdict grant resolves
// against the same set, so the board and review delivery cannot disagree
// about what this hive serves.
func qualifiedManagedRepos(cfg *config.Config) []string {
	return cfg.ManagedRepos()
}
