package dashboard

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

func (h *ContributeWSHub) ActiveCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	seen := make(map[string]bool)
	for _, c := range h.connections {
		if c.profile != nil && c.profile.GitHubUsername != "" {
			seen[c.profile.GitHubUsername] = true
		}
	}
	return len(seen)
}

// LastHeartbeats returns, per connected GitHub username (as the profile
// spells it), the freshest pong across that contributor's live sockets.
// It is the registry-wide form of the lookup Presence() does for one
// author, so callers can apply the presence window themselves.
func (h *ContributeWSHub) LastHeartbeats() map[string]time.Time {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make(map[string]time.Time)
	for _, c := range h.connections {
		c.mu.Lock()
		user := ""
		if c.profile != nil {
			user = c.profile.GitHubUsername
		}
		pong := c.lastPong
		c.mu.Unlock()
		if user == "" {
			continue
		}
		if pong.After(out[user]) {
			out[user] = pong
		}
	}
	return out
}

// relayConnectedSince reports whether a relay finished authenticating at or
// after since. Only the timestamp counts: a relay that connected before the
// window and merely stayed up wrote no relay_* row in it, so counting it
// would make the relay_audit_coverage check fail for an idle connection.
// Relays connected after a hub restart re-authenticate and refresh the stamp.
func (h *ContributeWSHub) relayConnectedSince(since time.Time) bool {
	return h.lastRelayConnectNanos.Load() >= since.UnixNano()
}

func (h *ContributeWSHub) ActiveSessionCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.connections)
}

type ContributorLiveState struct {
	Active      bool           `json:"active"`
	CurrentTask *WSTaskAssign  `json:"current_task,omitempty"`
	Tasks       []WSTaskAssign `json:"tasks,omitempty"`
	Sessions    int            `json:"sessions"`
	Role        string         `json:"role,omitempty"`
	// CanUpdateWorkflows is false when any live session declared a token
	// without the workflow scope (#23930), true when every declaring session
	// has it, and nil when none could tell.
	CanUpdateWorkflows *bool `json:"can_update_workflows,omitempty"`
}

func (h *ContributeWSHub) LiveStates() map[string]ContributorLiveState {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make(map[string]ContributorLiveState, len(h.connections))
	for _, c := range h.connections {
		c.mu.Lock()
		cid := ""
		if c.profile != nil {
			cid = c.profile.ContributorID
		}
		role := c.role
		var canUpdateWorkflows *bool
		if c.capabilities != nil {
			canUpdateWorkflows = c.capabilities.CanUpdateWorkflows
		}
		stale := time.Since(c.lastPong) > wsHeartbeatTimeout
		var task *WSTaskAssign
		if c.currentTask != nil && !stale {
			t := *c.currentTask
			task = &t
		}
		c.mu.Unlock()
		if cid != "" && !stale {
			existing := out[cid]
			existing.Active = true
			existing.Sessions++
			if role != "" {
				existing.Role = role
			}
			if canUpdateWorkflows != nil && (existing.CanUpdateWorkflows == nil || *existing.CanUpdateWorkflows) {
				v := *canUpdateWorkflows
				existing.CanUpdateWorkflows = &v
			}
			if task != nil {
				existing.CurrentTask = task
				dupe := false
				for _, t := range existing.Tasks {
					if t.TaskID == task.TaskID {
						dupe = true
						break
					}
				}
				if !dupe {
					existing.Tasks = append(existing.Tasks, *task)
				}
			}
			out[cid] = existing
		}
	}
	return out
}

// RelayInstanceView is a per-connection relay instance summary for the
// contributor listing. It carries the hive release version the relay reported
// and when it was last seen (via a ready message).
type RelayInstanceView struct {
	RelayVersion         string `json:"relay_version,omitempty"`
	RelayVersionLastSeen string `json:"relay_version_last_seen,omitempty"`
	Session              string `json:"session,omitempty"`
	Role                 string `json:"role,omitempty"`
	ConnectedAt          string `json:"connected_at,omitempty"`
	Stale                bool   `json:"stale,omitempty"`
}

// RelayInstances returns a map of contributor ID to their live relay instances
// with version and last-seen info. Used by the contributor listing to show
// which release each relay instance is running.
func (h *ContributeWSHub) RelayInstances() map[string][]RelayInstanceView {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make(map[string][]RelayInstanceView)
	for _, c := range h.connections {
		c.mu.Lock()
		cid := ""
		if c.profile != nil {
			cid = c.profile.ContributorID
		}
		session := c.session
		role := c.role
		relayVersion := c.relayVersion
		relayVersionLastSeen := c.relayVersionLastSeen
		connectedAt := c.connectedAt
		stale := time.Since(c.lastPong) > wsHeartbeatTimeout
		c.mu.Unlock()
		if cid != "" && !stale {
			var lastSeen string
			if !relayVersionLastSeen.IsZero() {
				lastSeen = relayVersionLastSeen.UTC().Format(time.RFC3339)
			}
			out[cid] = append(out[cid], RelayInstanceView{
				RelayVersion:         relayVersion,
				RelayVersionLastSeen: lastSeen,
				Session:              session,
				Role:                 role,
				ConnectedAt:          connectedAt.UTC().Format(time.RFC3339),
				Stale:                stale,
			})
		}
	}
	return out
}

// RelayPeerSummary is the minimal projection of one connected relay the
// Settings > Extensions tab renders (hivecommons/hive#28841): who the relay
// acts for and which relay capabilities it declared. Nothing else from the
// fleet snapshot — no work rows, no prompt previews, no policy — so the tab
// hydrates from a few hundred bytes instead of the full snapshot.
type RelayPeerSummary struct {
	// Name is the relay's public identity: the contributor's GitHub username,
	// or their contributor id when no username is on the profile. Empty when
	// the connection has no profile yet; the caller renders "peer" then.
	Name string `json:"name,omitempty"`
	// Capabilities is a copy of the handshake-declared RelayCapabilities
	// (ext-exec/*, run-stage, …), exactly what the fleet rows publish. Nil
	// for a relay that declared none.
	Capabilities []string `json:"capabilities,omitempty"`
}

// RelayPeers returns one RelayPeerSummary per connected relay, the same rows
// FleetSnapshot().Clankers projects but cut to name + relay capabilities. It
// walks only the live connection registry — no PR index, no work rows — so it
// stays cheap no matter how much in-flight work the fleet carries. Read-only.
func (h *ContributeWSHub) RelayPeers() []RelayPeerSummary {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]RelayPeerSummary, 0, len(h.connections))
	for _, c := range h.connections {
		c.mu.Lock()
		var peer RelayPeerSummary
		if c.profile != nil {
			peer.Name = c.profile.GitHubUsername
			if peer.Name == "" {
				peer.Name = c.profile.ContributorID
			}
		}
		if c.capabilities != nil {
			peer.Capabilities = append([]string(nil), c.capabilities.RelayCapabilities...)
		}
		c.mu.Unlock()
		out = append(out, peer)
	}
	return out
}

// RoleBreakdown returns a count of active connections grouped by role.
// Connections without a role (task-driven mode) are counted under "task-driven".
func (h *ContributeWSHub) RoleBreakdown() map[string]int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	breakdown := make(map[string]int)
	for _, c := range h.connections {
		c.mu.Lock()
		role := c.role
		c.mu.Unlock()
		if role == "" {
			role = ClankerTaskDrivenRole
		}
		breakdown[role]++
	}
	return breakdown
}

// FleetClanker is a read-only view of one connected contributor ("clanker")
// session as the operator-facing Management & Operations tab renders it. It
// carries only what the contributor handshake already put on the wire plus the
// live connection timing the hub already tracks, and RelayKey, a hash of the
// hub's own connection ID — no secrets, no new state.
type FleetClanker struct {
	// RelayKey tells two relays of the same contributor apart on the page. It
	// is a hash of the connection ID, which itself stays in the hub, so it
	// changes when the relay reconnects.
	RelayKey string `json:"relay_key,omitempty"`

	ContributorID   string `json:"contributor_id"`
	GitHubUsername  string `json:"github_username,omitempty"`
	CLIBackend      string `json:"cli_backend,omitempty"`
	Model           string `json:"model,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	// ReasoningEffortSource is the provenance of ReasoningEffort
	// (hivecommons/hive#22397): explicit_override, observed,
	// inferred_default or unknown.
	ReasoningEffortSource string `json:"reasoning_effort_source,omitempty"`
	// ModelSource / ResolvedModel: provenance of Model and a router alias's
	// upstream model (hivecommons/hive#23359). ResolvedModelStatus is why
	// the relay's LiteLLM lookup did not resolve the alias
	// (hivecommons/hive#25034).
	ModelSource         string `json:"model_source,omitempty"`
	ResolvedModel       string `json:"resolved_model,omitempty"`
	ResolvedModelSource string `json:"resolved_model_source,omitempty"`
	ResolvedModelStatus string `json:"resolved_model_status,omitempty"`
	KnowledgeLoaded     *bool  `json:"knowledge_loaded,omitempty"`
	KnowledgeError      string `json:"knowledge_error,omitempty"`
	// AdvisorModel / AdvisorEffort: the second model reviewing this
	// contributor's work and its effort (hivecommons/hive#7760); omitted for a
	// single-model backend.
	AdvisorModel       string        `json:"advisor_model,omitempty"`
	AdvisorEffort      string        `json:"advisor_effort,omitempty"`
	Role               string        `json:"role,omitempty"`
	ClientRole         string        `json:"client_role,omitempty"`
	AssignedRole       string        `json:"assigned_agent_role,omitempty"`
	RoleMismatch       string        `json:"role_mismatch,omitempty"`
	TrustTier          string        `json:"trust_tier,omitempty"`
	EligibleForTrusted bool          `json:"eligible_for_trusted,omitempty"`
	ConnectedAt        string        `json:"connected_at,omitempty"`
	LastActivity       string        `json:"last_activity,omitempty"`
	Stale              bool          `json:"stale,omitempty"`
	CurrentTask        *WSTaskAssign `json:"current_task,omitempty"`
	// ReviewRound: the relay reports it is running its own PR review round
	// (hivecommons/hive#28138). Not a task of this hub's, so it is never in
	// CurrentTask or InFlight; the page shows the relay as reviewing.
	ReviewRound          bool   `json:"review_round,omitempty"`
	ReviewRoundStartedAt string `json:"review_round_started_at,omitempty"`
	// HiveReview: the hive handed this relay one pull request to review
	// (clanker_review_assign, hivecommons/hive#28572). Like ReviewRound it is
	// no issue-queue task, so it is never in CurrentTask or InFlight; the
	// page shows the relay as reviewing, on this pull request.
	HiveReview *FleetHiveReview `json:"hive_review,omitempty"`

	// Prewalk*: omp prewalk's planner and executor (hivecommons/hive#21253);
	// omitted unless the relay reported both.
	PrewalkPlannerModel   string `json:"prewalk_planner_model,omitempty"`
	PrewalkPlannerEffort  string `json:"prewalk_planner_effort,omitempty"`
	PrewalkExecutorModel  string `json:"prewalk_executor_model,omitempty"`
	PrewalkExecutorEffort string `json:"prewalk_executor_effort,omitempty"`
	// PrewalkState / AdvisorState are "enabled" or "disabled" when the relay
	// said so explicitly, omitted when unknown (hivecommons/hive#21934), so
	// Operations can show "advisor off" instead of a stale advisor.
	// AdvisorState is also "used_earlier" when a relay that reports role
	// states sent an advisor model with no state: used this run, off now
	// (hivecommons/hive#21979). A relay predating #21934 reads "enabled".
	// PrewalkPhase is where the CURRENT task is in the prewalk: "planning"
	// or "executing" (after the handoff). Omitted with no task in hand: the
	// running model of an idle relay is a selection, not work.
	PrewalkState string `json:"prewalk_state,omitempty"`
	PrewalkPhase string `json:"prewalk_phase,omitempty"`
	AdvisorState string `json:"advisor_state,omitempty"`

	// IdleReason is the machine-readable reason this clanker currently has no work
	// (#2546): one of the taskUnavailable* reasons last sent to it. Empty when the
	// clanker is actively working (CurrentTask or ReviewRound set) or has never been refused. It
	// lets the operator distinguish "idle: no_matching_work" from "idle:
	// contribution_suspended" instead of an undifferentiated idle. Read-only.
	IdleReason string `json:"idle_reason,omitempty"`
	// PromptPreview is the exact assignment prompt built for CurrentTask (#2539),
	// surfaced read-only so an operator can see the instruction the agent is
	// running. It NEVER contains the minted github_token — the token travels on the
	// task_assign WSMessage separately and is not stored here. Empty when idle.
	PromptPreview string `json:"prompt_preview,omitempty"`
	// Capabilities is the client-declared runtime posture from the handshake
	// (#2547 declare half): container runtime, OS/arch, agent/relay versions,
	// credential type. Nil when the client declared none (unversioned client).
	// Surfaced read-only exactly like CLIBackend/Model/Role so the Operations tab
	// COULD display it; it is NEVER used to route or gate work.
	Capabilities *ContributorCapabilities `json:"capabilities,omitempty"`
	// RelayVersion is the hive release version this relay instance reported
	// (e.g. "v6.242.0"). Optional; empty for older relays. Surfaced read-only
	// so the Operations tab can show which release each contributor runs.
	RelayVersion string `json:"relay_version,omitempty"`
	// RelayVersionLastSeen is when this relay instance last reported its
	// version (in a ready message). Optional; zero if never reported.
	RelayVersionLastSeen string `json:"relay_version_last_seen,omitempty"`
	// LastFailure is the most recent task failure this clanker reported (#2547),
	// surfaced read-only so an operator can attribute a run of failures instead
	// of inferring the cause from a tmux tail. Its Kind is SELF-REPORTED by the
	// client and advisory — the hub records and displays it, and never routes,
	// gates, or adjusts a work item's failure cooldown on it. Nil until this
	// connection has failed a task.
	LastFailure *ContributorFailure `json:"last_failure,omitempty"`
	// PaneTail is the last few lines of the agent's terminal pane as the relay
	// most recently reported them in a task_progress (#7317 item 3) — what the
	// agent is showing RIGHT NOW, for the operator asking "why has this clanker
	// been silent for twenty minutes". Set only while CurrentTask is in flight
	// (idle, the last pane is stale) and bounded/redacted by boundPaneTail like
	// the stored copy on a TaskRunRecord. handleContributeFleet strips it for
	// any viewer paneTailViewer does not admit. Diagnostic only: nothing routes
	// on it.
	PaneTail []string `json:"pane_tail,omitempty"`
	// LabelInterests (#2677) mirrors the contributor's own OPT-IN label-affinity
	// list (#2637, ContributorProfile.LabelInterests) so an operator can see
	// fleet-wide who prefers what without cross-referencing each profile
	// separately. Strictly READ-ONLY here: an operator never sets or edits this
	// through the fleet view — it stays contributor-owned via the existing
	// PUT /api/contribute/interests. Omitted when the contributor has declared
	// none.
	LabelInterests []string `json:"label_interests,omitempty"`
	// AgentRoleGrants is the operator-managed grant list for privileged spoke
	// agent roles. It is shown to owner/read-write viewers in the fleet row; the
	// server-side mutation endpoint remains the enforcement boundary.
	AgentRoleGrants []string `json:"agent_role_grants,omitempty"`
	// RelayRoleAssigned: the owner chose AssignedRole for this relay, not for
	// all of the contributor's relays.
	RelayRoleAssigned bool `json:"relay_role_assigned,omitempty"`
	// SameNameRelays is how many of the contributor's connected relays share
	// this relay's name, itself included; a role set for the relay applies to
	// all of them. 0 means it has no name, so it cannot have its own role.
	SameNameRelays   int                          `json:"same_name_relays,omitempty"`
	OperatorMessages []ContributorOperatorMessage `json:"operator_messages,omitempty"`
	// Protocol compares the contributor-protocol version this client DECLARED
	// against the one this hub speaks (#2547 peer-compatibility criterion,
	// building on the versions #2567 put on the wire). Always set — an
	// unversioned relay reports verdict "unknown", which is a supported state,
	// not a fault. Derived per snapshot from Capabilities.RelayProtocolVersion;
	// it stores nothing new and, like Capabilities, is never routed or gated on.
	Protocol *ProtocolCompat `json:"protocol,omitempty"`
	// FleetRework (hivecommons/hive#12502): the relay's parallel capacity,
	// every item in flight (primary + fix-pr sub-sessions) tagged new/rework,
	// the fix-queue depth and the contributor's stage-072 PRs not yet
	// dispatched to them. See contribute_fleet_rework.go.
	FleetRework
}

// fleetRelayKey is the public stand-in for a connection ID.
func fleetRelayKey(connID string) string {
	if connID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(connID))
	return hex.EncodeToString(sum[:8])
}

// FleetWorkItem is a read-only view of one in-flight task the fleet is working,
// surfaced the way the operator work-list lists items (repo / number / title /
// who is on it / status). Derived entirely from live connection state — the hub
// tracks currentTask per connection; nothing here is fabricated.
type FleetWorkItem struct {
	TaskID         string `json:"task_id"`
	Kind           string `json:"kind,omitempty"`
	Repo           string `json:"repo,omitempty"`
	Number         int    `json:"number,omitempty"`
	Title          string `json:"title,omitempty"`
	ContributorID  string `json:"contributor_id,omitempty"`
	GitHubUsername string `json:"github_username,omitempty"`
	CLIBackend     string `json:"cli_backend,omitempty"`
	Status         string `json:"status"`
	// Labels are the chosen issue's labels (#2539), shown alongside the prompt
	// preview in the ops Task panel. Metadata only.
	Labels []string `json:"labels,omitempty"`
	// PromptPreview is the exact prompt shipped for this work item (#2539),
	// surfaced read-only in the ops Task panel so the instruction is legible
	// before/as it runs. It NEVER contains the github_token. Empty if unknown.
	PromptPreview string `json:"prompt_preview,omitempty"`
	// WorkKind is "new" or "rework" (FleetWorkKind*), mirrored from the
	// contributor's in-flight list so the "Reworking PRs" filter can select
	// active repairs (hivecommons/hive#22587). Empty when unknown.
	WorkKind string `json:"work_kind,omitempty"`
	// Mode is the fix-pr dispatch mode (spawn / preempt / boundary) for a
	// repair running beside or instead of the primary task; empty otherwise.
	Mode string `json:"mode,omitempty"`
	// PrimaryRef and PrimaryURL mirror the main task from the in-flight repair.
	PrimaryRef string `json:"primary_ref,omitempty"`
	PrimaryURL string `json:"primary_url,omitempty"`
	// URL links the row to its issue or PR when the task carried one.
	URL string `json:"url,omitempty"`
	// Who is FleetWhoContributor for a relay-connected contributor's row and
	// FleetWhoHive for one of the hive's own agents (hivecommons/hive#23606).
	Who string `json:"who,omitempty"`
	// Role is the hive agent role this contributor's relay is acting as
	// ("scanner", "reviewer" and so on): the connection's effective role, the
	// same value clankers[].role carries. Empty for a relay doing ordinary
	// contributor work. Never set on a hive row; those use AgentRole.
	Role string `json:"role,omitempty"`
	// StartedAt is when this work began (RFC 3339, UTC): the hub's assignment
	// time for a contributor's task or repair, the agent's start for a hive
	// row. Empty when unknown.
	StartedAt string `json:"started_at,omitempty"`
	// The fields below are set only on hive rows (see contribute_fleet_hive.go)
	// and are the whole public projection of the agent: display name, role,
	// what it is doing (FleetActivity*) and its model.
	AgentName string `json:"agent_name,omitempty"`
	AgentRole string `json:"agent_role,omitempty"`
	Activity  string `json:"activity,omitempty"`
	Model     string `json:"model,omitempty"`
}

// FleetSnapshot is the read-only payload the Management & Operations tab hydrates
// from. Everything is derived from the hub's current live connections — it adds
// no enforcement and mutates nothing.
type FleetSnapshot struct {
	Clankers []FleetClanker  `json:"clankers"`
	Work     []FleetWorkItem `json:"work"`
}

// FleetHiveReview is the one pull request the hive handed this relay to review
// (hivecommons/hive#28572): the offer the hub booked in clankerReviewOffers,
// read-only. TaskID rides along for the work-row identity but is not serialized.
type FleetHiveReview struct {
	Repo      string `json:"repo"`
	Number    int    `json:"number"`
	URL       string `json:"url,omitempty"`
	StartedAt string `json:"started_at,omitempty"`
	TaskID    string `json:"-"`
}

// FleetSnapshot returns the current connected-clanker fleet and its in-flight
// work, read-only, from the hub's live connection registry. A connection whose
// last pong is older than wsHeartbeatTimeout is reported with Stale=true and its
// in-flight task is treated as no longer active (matching LiveStates()).
func (h *ContributeWSHub) FleetSnapshot() FleetSnapshot {
	openPRs := h.openPRIndex()
	h.warmReworkPRStates(openPRs)
	// The hive-assigned reviews, by connection, gathered before the hub lock:
	// a relay holding one is reviewing, not idle (hivecommons/hive#28572).
	hiveReviews := h.clankerReviewsByConn()
	h.mu.RLock()
	defer h.mu.RUnlock()
	snap := FleetSnapshot{
		Clankers: make([]FleetClanker, 0, len(h.connections)),
		Work:     make([]FleetWorkItem, 0),
	}
	// One Fleet work row per contributor and target, however many sockets or
	// in-flight entries name it (hivecommons/hive#22588).
	seenWork := map[string]bool{}
	// Fix-pr task IDs held by every live socket in the hive, gathered before
	// any row lock is taken so no two connections are ever locked at once.
	// The fix queue is global, so a dispatch held by another contributor's
	// relay is live, not orphaned (hivecommons/hive#24835); this is the same
	// set releaseOrphanedFixes uses (heldFixTaskIDs). heldFixTaskIDs is the
	// authority for what counts as held; this loop mirrors it only because
	// that helper takes h.mu.RLock and FleetSnapshot already holds it. Keep
	// the two in step when either changes.
	heldFix := map[string]bool{}
	sameName := map[[2]string]int{}
	for _, c := range h.connections {
		c.mu.Lock()
		for id := range c.fixTasks {
			heldFix[id] = true
		}
		if c.profile != nil && c.session != "" {
			sameName[[2]string{c.profile.ContributorID, c.session}]++
		}
		c.mu.Unlock()
	}
	for _, c := range h.connections {
		c.mu.Lock()
		fc := FleetClanker{
			RelayKey:              fleetRelayKey(c.connID),
			CLIBackend:            c.cliBackend,
			Model:                 c.model,
			ReasoningEffort:       c.reasoningEffort,
			ReasoningEffortSource: c.reasoningEffortSource,
			ModelSource:           c.modelSource,
			ResolvedModel:         c.resolvedModel,
			ResolvedModelSource:   c.resolvedModelSource,
			ResolvedModelStatus:   c.resolvedModelStatus,
			KnowledgeLoaded:       c.knowledgeLoaded,
			KnowledgeError:        c.knowledgeError,
			AdvisorModel:          c.advisorModel,
			AdvisorEffort:         c.advisorEffort,
			Role:                  c.role,
			ClientRole:            c.clientRole,
			AssignedRole:          c.assignedRole,
			ConnectedAt:           c.connectedAt.UTC().Format(time.RFC3339),
			LastActivity:          c.lastPong.UTC().Format(time.RFC3339),
			Stale:                 time.Since(c.lastPong) > wsHeartbeatTimeout,
		}
		fc.PrewalkPlannerModel, fc.PrewalkPlannerEffort = c.prewalk.PlannerModel, c.prewalk.PlannerEffort
		fc.PrewalkExecutorModel, fc.PrewalkExecutorEffort = c.prewalk.ExecutorModel, c.prewalk.ExecutorEffort
		fc.PrewalkState, fc.AdvisorState = c.prewalk.State, c.advisorState
		if c.currentTask != nil {
			fc.PrewalkPhase = c.prewalk.Phase
		}
		if c.assignedRole != "" && normalizeAgentRole(c.clientRole) != "" && normalizeAgentRole(c.clientRole) != effectiveAssignedAgentRole(c.assignedRole) {
			if c.assignedRole == "none" {
				fc.RoleMismatch = fmt.Sprintf("client requested %s; owner assigned general work", c.clientRole)
			} else {
				fc.RoleMismatch = fmt.Sprintf("client requested %s; owner assigned %s", c.clientRole, c.assignedRole)
			}
		}
		// #2547: surface the client-declared capabilities read-only (a copy so the
		// snapshot never aliases live connection state). Nil for unversioned clients.
		if c.capabilities != nil {
			capsCopy := *c.capabilities
			fc.Capabilities = &capsCopy
		}
		// Relay version from this connection (hive release version, e.g. "v6.242.0").
		// Surfaced read-only for version tracking and floor warning visibility.
		fc.RelayVersion = c.relayVersion
		if !c.relayVersionLastSeen.IsZero() {
			fc.RelayVersionLastSeen = c.relayVersionLastSeen.UTC().Format(time.RFC3339)
		}
		// #2547 peer-compatibility: derive the hub-vs-client protocol comparison
		// from the version already declared above. Always present so the operator
		// row can show the hub's own version even when the client declared none —
		// a bare "proto 1.1" chip with nothing to compare it against was the gap.
		declaredVersion := ""
		if c.capabilities != nil {
			declaredVersion = c.capabilities.RelayProtocolVersion
		}
		compat := peerProtocolCompat(declaredVersion)
		fc.Protocol = &compat
		// #2547: same treatment for the last reported failure — a copy, with the
		// client's free-text reason redacted and bounded. Reason is the only
		// CLIENT-CONTROLLED free text on this snapshot: it is an error string the
		// relay chose, so it can carry a token it happened to print, and it has no
		// length the client is obliged to respect. Both are handled here, at the
		// boundary where it becomes operator-visible.
		if c.lastFailure != nil {
			failCopy := *c.lastFailure
			failCopy.Reason = truncateFailureReason(redactTokens(failCopy.Reason))
			fc.LastFailure = &failCopy
		}
		if c.profile != nil {
			fc.ContributorID = c.profile.ContributorID
			fc.GitHubUsername = c.profile.GitHubUsername
			fc.TrustTier = c.profile.TrustTier
			fc.EligibleForTrusted = contributorEligibleForTrusted(c.profile)
			fc.SameNameRelays = sameName[[2]string{c.profile.ContributorID, c.session}]
			_, fc.RelayRoleAssigned = c.profile.RelayAgentRoles[c.session]
			// #2677: mirror the contributor's own label interests read-only (a copy
			// so the snapshot never aliases the live profile slice).
			if len(c.profile.LabelInterests) > 0 {
				fc.LabelInterests = append([]string(nil), c.profile.LabelInterests...)
			}
			if len(c.profile.AgentRoleGrants) > 0 {
				fc.AgentRoleGrants = append([]string(nil), c.profile.AgentRoleGrants...)
			}
			if len(c.profile.OperatorMessages) > 0 {
				fc.OperatorMessages = append([]ContributorOperatorMessage(nil), c.profile.OperatorMessages...)
			}
		}
		var task *WSTaskAssign
		var promptPreview string
		var taskLabels []string
		if c.currentTask != nil && !fc.Stale {
			t := *c.currentTask
			task = &t
			// #2539: surface the stored prompt (never the token) for the active
			// task so the ops tab can preview the instruction being run.
			promptPreview = c.currentPrompt
			if len(c.currentLabels) > 0 {
				taskLabels = append([]string(nil), c.currentLabels...)
			}
			// #7317 item 3: and the pane the agent is showing for it. A bounded,
			// redacted copy — never the live slice — for the same aliasing reason
			// as every other field on this snapshot. Only a pane the relay
			// reported for THIS task (#7605): until its first progress frame the
			// stored pane is still the previous task's final screen.
			fc.PaneTail = c.paneTailFor(task.TaskID)
		}
		if c.reviewRound && !fc.Stale {
			fc.ReviewRound = true
			fc.ReviewRoundStartedAt = c.reviewRoundAt.UTC().Format(time.RFC3339)
		}
		// The hive's own review offer on this connection: the relay is
		// reviewing that pull request (hivecommons/hive#28572).
		if offer, ok := hiveReviews[c.connID]; ok && !fc.Stale {
			fc.HiveReview = &FleetHiveReview{
				Repo:      offer.Repo,
				Number:    offer.Number,
				URL:       fmt.Sprintf("https://github.com/%s/pull/%d", offer.Repo, offer.Number),
				StartedAt: offer.OfferedAt.UTC().Format(time.RFC3339),
				TaskID:    offer.TaskID,
			}
		}
		// #2546: when the clanker is NOT actively working, expose why it is idle so
		// the operator sees "idle: no_matching_work" etc. Suppressed while a task is
		// in flight (the reason, if any, is stale then).
		if task == nil && !fc.ReviewRound && fc.HiveReview == nil {
			fc.IdleReason = c.lastIdleReason
		}
		fc.FleetRework = h.fleetReworkFor(c, fc.Stale, openPRs, heldFix)
		c.mu.Unlock()
		fc.CurrentTask = task
		fc.PromptPreview = promptPreview
		if task != nil {
			item := FleetWorkItem{
				TaskID:         task.TaskID,
				Kind:           task.Kind,
				Repo:           task.Repo,
				Number:         task.Number,
				Title:          task.Title,
				ContributorID:  fc.ContributorID,
				GitHubUsername: fc.GitHubUsername,
				CLIBackend:     fc.CLIBackend,
				Status:         "in-progress",
				Who:            FleetWhoContributor,
				Role:           fc.Role,
				Labels:         taskLabels,
				PromptPreview:  promptPreview,
				URL:            task.URL,
			}
			for _, in := range fc.FleetRework.InFlight {
				if in.TaskID == task.TaskID && in.Mode == "" {
					item.WorkKind = in.Kind
					item.StartedAt = in.StartedAt
					break
				}
			}
			// Listed once even when another of this contributor's sockets
			// reports the same target.
			if key := fleetWorkKey(fc.ContributorID+"/"+fc.GitHubUsername, item.Repo, item.Number, item.TaskID); !seenWork[key] {
				seenWork[key] = true
				snap.Work = append(snap.Work, item)
			}
		}
		// The hive-assigned review is work in flight too, with its own row,
		// so the work list and the relay's card agree that it is reviewing
		// (hivecommons/hive#28572).
		if fc.HiveReview != nil {
			key := fleetWorkKey(fc.ContributorID+"/"+fc.GitHubUsername, fc.HiveReview.Repo, fc.HiveReview.Number, fc.HiveReview.TaskID)
			if !seenWork[key] {
				seenWork[key] = true
				snap.Work = append(snap.Work, FleetWorkItem{
					TaskID:         fc.HiveReview.TaskID,
					Kind:           "clanker-review",
					Repo:           fc.HiveReview.Repo,
					Number:         fc.HiveReview.Number,
					ContributorID:  fc.ContributorID,
					GitHubUsername: fc.GitHubUsername,
					CLIBackend:     fc.CLIBackend,
					Status:         "in-progress",
					Who:            FleetWhoContributor,
					Role:           fc.Role,
					URL:            fc.HiveReview.URL,
					StartedAt:      fc.HiveReview.StartedAt,
				})
			}
		}
		// hivecommons/hive#22588: a spawned (or preempting) fix-pr repair is
		// dispatched work the relay is running, yet only the primary task used
		// to become a Fleet work row, so a relay repairing a PR with no primary
		// task showed an empty card. Every dispatched repair on the in-flight
		// list gets its own row, once. Queued but undispatched repairs are not
		// on InFlight (they are PendingReworkPRs) and so never count.
		for _, in := range fc.FleetRework.InFlight {
			if task != nil && in.TaskID == task.TaskID && in.Mode == "" {
				continue
			}
			if task != nil && in.Repo == task.Repo && in.Number == task.Number {
				continue
			}
			key := fleetWorkKey(fc.ContributorID+"/"+fc.GitHubUsername, in.Repo, in.Number, in.TaskID)
			if seenWork[key] {
				continue
			}
			seenWork[key] = true
			snap.Work = append(snap.Work, FleetWorkItem{
				TaskID:         in.TaskID,
				Kind:           in.TaskKind,
				Repo:           in.Repo,
				Number:         in.Number,
				Title:          in.Title,
				ContributorID:  fc.ContributorID,
				GitHubUsername: fc.GitHubUsername,
				CLIBackend:     fc.CLIBackend,
				Status:         "in-progress",
				Who:            FleetWhoContributor,
				Role:           fc.Role,
				WorkKind:       in.Kind,
				Mode:           in.Mode,
				PrimaryRef:     in.PrimaryRef,
				PrimaryURL:     in.PrimaryURL,
				URL:            in.URL,
				StartedAt:      in.StartedAt,
			})
		}
		snap.Clankers = append(snap.Clankers, fc)
	}
	// Deterministic order so the operator view is stable across polls.
	sort.Slice(snap.Clankers, func(i, j int) bool {
		if snap.Clankers[i].ConnectedAt != snap.Clankers[j].ConnectedAt {
			return snap.Clankers[i].ConnectedAt < snap.Clankers[j].ConnectedAt
		}
		return snap.Clankers[i].ContributorID < snap.Clankers[j].ContributorID
	})
	sort.Slice(snap.Work, func(i, j int) bool {
		if snap.Work[i].Repo != snap.Work[j].Repo {
			return snap.Work[i].Repo < snap.Work[j].Repo
		}
		return snap.Work[i].Number < snap.Work[j].Number
	})
	return snap
}

// fleetWorkKey identifies one Fleet work row: the contributor plus the
// target PR or issue, or the task ID when the task names no target.
func fleetWorkKey(who, repo string, number int, taskID string) string {
	if repo == "" || number == 0 {
		return strings.ToLower(who) + "|task:" + taskID
	}
	return strings.ToLower(who) + "|" + strings.ToLower(repo) + "#" + fmt.Sprint(number)
}

// CooldownCounts returns two read-only tallies the Operations/Management tabs
// surface next to the ready queue (see handleContributeFleet):
//
//   - cooldown: how many completed issues are STILL within their cooldown window
//     and therefore held out of selection. It counts only NON-expired entries in
//     completedTasks (an entry past its cooldownForLocked() period is expired-but-
//     not-yet-swept and must not inflate the count — it matches what
//     isTaskInCooldown would actually gate). When cooldown is disabled by the
//     operator kill-switch (cooldownEnabled()==false), nothing is gated, so this
//     is 0.
//   - inFlight: how many distinct issues are currently held by a live
//     connection — reuses activeIssueKeys(), the SAME set selectTask uses as its
//     double-assign guard and ReadyQueue uses to exclude in-flight work.
//
// Read-only: it mutates nothing (unlike isTaskInCooldown it does not sweep
// expired entries) and adds no enforcement.
func (h *ContributeWSHub) CooldownCounts() (cooldown, inFlight int) {
	// cooldown: count non-expired completedTasks under the completion lock. When the
	// operator kill-switch disables cooldown, nothing is gated, so the count is 0.
	if h.cooldownEnabled() {
		h.completedMu.Lock()
		for key, t := range h.completedTasks {
			if time.Since(t) <= h.cooldownForLocked(key) {
				cooldown++
			}
		}
		h.completedMu.Unlock()
	}

	// inFlight: distinct issues held by a live connection — the same activeIssues
	// set selectTask's guard and ReadyQueue use, so the header count matches what is
	// actually excluded from "ready".
	inFlight = len(h.activeIssueKeys())
	return cooldown, inFlight
}

// HeldCount returns how many OPERATOR-HELD issues are also present in the current
// actionable universe — i.e. held issues that WOULD be offerable if not parked. It
// mirrors what the ready queue actually surfaces as Held (ReadyQueue appends exactly
// these), so the header "N on hold" tally matches the greyed rows the operator sees,
// rather than counting stale hold keys for issues no longer actionable. Read-only:
// it mutates nothing and adds no enforcement. Uses the SAME canonical "%s#%d" key
// form (repo.Full # number) every admission check builds, so it cannot silently miss
// on a repo-name spelling mismatch (the #2648 class of bug).
func (h *ContributeWSHub) HeldCount() int {
	if h == nil || h.server == nil {
		return 0
	}
	var hold map[string]struct{}
	if h.server.deps != nil && h.server.deps.Config != nil {
		hold = queueHoldSet(h.server.deps.Config.HubView().ContributeQueueHold)
	}
	if len(hold) == 0 {
		return 0
	}
	h.server.statusMu.RLock()
	status := h.server.status
	h.server.statusMu.RUnlock()
	if status == nil {
		return 0
	}
	count := 0
	for _, repo := range status.Repos {
		for _, raw := range repo.ActionableIssues {
			b, err := json.Marshal(raw)
			if err != nil {
				continue
			}
			var issue map[string]any
			if err := json.Unmarshal(b, &issue); err != nil {
				continue
			}
			number := 0
			switch n := issue["number"].(type) {
			case float64:
				number = int(n)
			case int:
				number = n
			}
			if number == 0 {
				continue
			}
			if _, isHeld := hold[fmt.Sprintf("%s#%d", repo.Full, number)]; isHeld {
				count++
			}
		}
	}
	return count
}

// WorkingByContributor counts the items each contributor is working on right
// now: the primary task plus every fix task in flight across their live relay
// connections, keyed by lowercase GitHub login. Only work actually in hand is
// counted, so a connection that is merely open contributes nothing and the
// number reads as load rather than presence. A connection whose last pong is
// older than wsHeartbeatTimeout is skipped, matching LiveStates, so a stalled
// relay does not keep its tasks on the board. It is what the left menu's
// contributor hover shows beside "completed".
func (h *ContributeWSHub) WorkingByContributor() map[string]int {
	if h == nil {
		return nil
	}
	// A hive-assigned review is work in hand too, counted the same way
	// (hivecommons/hive#28572).
	hiveReviews := h.clankerReviewsByConn()
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make(map[string]int)
	for _, c := range h.connections {
		if c == nil {
			continue
		}
		c.mu.Lock()
		login := ""
		if c.profile != nil {
			login = strings.ToLower(strings.TrimSpace(c.profile.GitHubUsername))
		}
		stale := time.Since(c.lastPong) > wsHeartbeatTimeout
		working := len(c.fixTasks)
		if c.currentTask != nil {
			working++
		}
		if _, reviewing := hiveReviews[c.connID]; reviewing {
			working++
		}
		c.mu.Unlock()
		if login == "" || working == 0 || stale {
			continue
		}
		out[login] += working
	}
	return out
}

func (h *ContributeWSHub) ActiveConnections() []ContributorConnection {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]ContributorConnection, 0, len(h.connections))
	for _, c := range h.connections {
		c.mu.Lock()
		out = append(out, ContributorConnection{
			profile:         c.profile,
			cliBackend:      c.cliBackend,
			model:           c.model,
			reasoningEffort: c.reasoningEffort,
			role:            c.role,
			clientRole:      c.clientRole,
			assignedRole:    c.assignedRole,
			connectedAt:     c.connectedAt,
			currentTask:     c.currentTask,
			tmuxOutput:      append([]string{}, c.tmuxOutput...),
			tmuxOutputTask:  c.tmuxOutputTask,
		})
		c.mu.Unlock()
	}
	return out
}
