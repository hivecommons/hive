package dashboard

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/hivedoctor"
)

// The hive-doctor ClankeR role (hivecommons/hive#24939): a contributor relay
// that watches this hive's health on the owner's behalf, diagnoses failing
// signals from data the hive already exposes, and files issues carrying
// enough context to act on.
//
// This file is the dashboard side: it derives the health snapshot from the
// published status payload, exposes the connected doctors and the snapshot on
// /api/status for the sidebar's Hive Doctors section, and dispatches
// diagnosis tasks to connected doctor relays within the role's volume bounds.
// The signal derivation, prompt and bounds live in pkg/hivedoctor.

// HiveDoctorsStatus is the /api/status block behind the sidebar's Hive
// Doctors section: the contributor relays currently connected in the
// hive-doctor role (each listed by the user id running the Clanker, which IS
// the agent identity), the health snapshot table a hover or click renders,
// and the failing signals the doctor lane currently sees.
type HiveDoctorsStatus struct {
	Connected []HiveDoctorEntry      `json:"connected,omitempty"`
	Snapshot  []hivedoctor.Field     `json:"snapshot,omitempty"`
	Signals   []HiveDoctorSignalView `json:"signals,omitempty"`
}

// HiveDoctorEntry is one connected hive-doctor relay.
type HiveDoctorEntry struct {
	ContributorID string `json:"contributor_id"`
	// Login is the GitHub user id running the Clanker. The role runs under
	// the contributor's own identity, so this is the agent identity shown.
	Login       string `json:"login"`
	CLIBackend  string `json:"cli_backend,omitempty"`
	Model       string `json:"model,omitempty"`
	TrustTier   string `json:"trust_tier,omitempty"`
	ConnectedAt string `json:"connected_at,omitempty"`
	// CurrentTask is the running diagnosis task id, empty when idle.
	CurrentTask string `json:"current_task,omitempty"`
}

// HiveDoctorSignalView is one failing signal as the status payload reports
// it: read-only, for the operator watching the doctor lane.
type HiveDoctorSignalView struct {
	Key     string `json:"key"`
	Summary string `json:"summary"`
	Checked string `json:"checked,omitempty"`
}

// AttachHiveDoctors builds the status payload's hiveDoctors block: the
// connected doctor relays, the health snapshot table, and the failing
// signals. Pure computation over already-collected state — no I/O — so it is
// safe on the status publish path next to AttachFleetReport.
func (s *Server) AttachHiveDoctors(status *StatusPayload, version, commit string) *HiveDoctorsStatus {
	if status == nil {
		return nil
	}
	snap := s.buildHiveDoctorSnapshot(status, version, commit)
	signals := hivedoctor.DeriveSignals(snap)
	block := &HiveDoctorsStatus{
		Connected: s.hiveDoctorConnected(),
		Snapshot:  snap.Table(),
		Signals:   make([]HiveDoctorSignalView, 0, len(signals)),
	}
	for _, sig := range signals {
		block.Signals = append(block.Signals, HiveDoctorSignalView{Key: sig.Key, Summary: sig.Summary, Checked: sig.Checked})
	}
	if len(block.Connected) == 0 && len(block.Signals) == 0 {
		// No doctors and nothing failing: keep the payload byte-compatible
		// with a hive that never adopted the role.
		block = nil
	}
	status.HiveDoctors = block
	return block
}

// hiveDoctorConnected lists the relays currently connected in the
// hive-doctor role. The role was verified at auth time (tier, delegatable
// allow-list and the per-contributor grant); this only reports presence.
func (s *Server) hiveDoctorConnected() []HiveDoctorEntry {
	if s == nil || s.contributeHub == nil {
		return nil
	}
	return s.contributeHub.HiveDoctorConnected()
}

// HiveDoctorConnected returns the connected hive-doctor relays.
func (h *ContributeWSHub) HiveDoctorConnected() []HiveDoctorEntry {
	if h == nil {
		return nil
	}
	var out []HiveDoctorEntry
	h.mu.RLock()
	for _, c := range h.connections {
		if c == nil {
			continue
		}
		c.mu.Lock()
		if normalizeAgentRole(c.role) != hivedoctor.RoleHiveDoctor || c.profile == nil {
			c.mu.Unlock()
			continue
		}
		entry := HiveDoctorEntry{
			ContributorID: c.profile.ContributorID,
			Login:         c.profile.GitHubUsername,
			CLIBackend:    c.profile.CLIBackend,
			Model:         c.profile.Model,
			TrustTier:     c.profile.TrustTier,
			ConnectedAt:   c.connectedAt.UTC().Format(time.RFC3339),
		}
		if c.currentTask != nil {
			entry.CurrentTask = c.currentTask.TaskID
		}
		c.mu.Unlock()
		out = append(out, entry)
	}
	h.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Login < out[j].Login })
	return out
}

// buildHiveDoctorSnapshot derives the doctor's health snapshot from the live
// status payload plus the two build-info values the publish path already
// resolves for the self-report. Every field comes from data the hive already
// exposes: deep health, the provider spending-limit signal, relay holds, the
// governor's lane queue depths, the CI failure signal store, and the GitHub
// reachability tracker.
func (s *Server) buildHiveDoctorSnapshot(status *StatusPayload, version, commit string) hivedoctor.Snapshot {
	snap := hivedoctor.Snapshot{
		Version: version,
		Commit:  commit,
	}
	if status != nil {
		snap.HiveID = status.HiveID
		snap.LaneQueueDepths = status.Governor.LaneQueueDepths
		if status.GitHubReachability != nil {
			snap.GitHubReachable = status.GitHubReachability.State != "down"
			if !snap.GitHubReachable {
				snap.GitHubReachability = strings.TrimSpace(status.GitHubReachability.Classification + " " + status.GitHubReachability.LastError)
			}
		}
		snap.HealthOK, snap.HealthFailing = deepHealthFailing(status.DeepHealth)
	}
	// Provider quota: the same spending-limit signal the heartbeat and the
	// fleet report read.
	if msg, _, _, rebuffs := InferenceBudgetExceeded(); strings.TrimSpace(msg) != "" {
		snap.ProviderQuotaExhausted = true
		snap.ProviderQuota = fmt.Sprintf("%s (%d rebuffs)", strings.TrimSpace(msg), rebuffs)
	}
	// Relay state: connected relays and the holds keeping them from work.
	if s != nil && s.contributeHub != nil {
		snap.RelaysOnline = s.contributeHub.ActiveCount()
		snap.RelayHolds = s.contributeHub.relayHoldSummaries(time.Now())
	}
	// CI state: the shared failure-signal store the /api/status view reads.
	if st := ghpkg.CIFailureSignals().Snapshot(); st.Count > 0 {
		snap.CIFailures = st.Count
		if st.Last != nil {
			snap.LastCIFailure = fmt.Sprintf("%s#%d check %s", st.Last.Repo, st.Last.Number, st.Last.Check)
		}
	}
	return snap
}

// deepHealthFailing reads the DeepHealth map the header Health pill renders
// from: overall verdict plus the names of the failing checks.
func deepHealthFailing(deep map[string]any) (bool, []string) {
	if deep == nil {
		// No deep health attached (very early boot): not failing either.
		return true, nil
	}
	healthOK := true
	if st, ok := deep["status"].(string); ok {
		switch strings.TrimSpace(st) {
		case "degraded", "critical":
			healthOK = false
		}
	}
	if fails, ok := deep["fails"].(int); ok && fails > 0 {
		healthOK = false
	}
	var failing []string
	if checks, ok := deep["checks"].([]any); ok {
		for _, raw := range checks {
			check, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if st, _ := check["status"].(string); st == "fail" {
				name, _ := check["name"].(string)
				if name == "" {
					name = "unnamed check"
				}
				failing = append(failing, name)
			}
		}
	}
	sort.Strings(failing)
	return healthOK, failing
}

// relayHoldSummaries names the holds keeping connected relays from work, in
// "login: reason" form, for the doctor's relay-state signal.
func (h *ContributeWSHub) relayHoldSummaries(now time.Time) []string {
	if h == nil {
		return nil
	}
	var out []string
	h.mu.RLock()
	for _, c := range h.connections {
		if c == nil || c.profile == nil {
			continue
		}
		c.mu.Lock()
		login := c.profile.GitHubUsername
		if login == "" {
			login = c.profile.ContributorID
		}
		held := c.quotaHeld || c.loginHeld
		c.mu.Unlock()
		if held {
			out = append(out, login+": provider quota or login hold")
			continue
		}
		if reason := h.contributorHoldReason(c, "", now); reason != "" {
			out = append(out, login+": "+reason)
		}
	}
	h.mu.RUnlock()
	sort.Strings(out)
	return out
}

// hiveDoctorReportRepo resolves where the doctor files issues: the
// self-report repo when an operator set one (governor.fleet_report.repo),
// else the project's primary repo, else the first watched repo. Reusing the
// existing settings keeps the role configurable without a new key.
func hiveDoctorReportRepo(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	if repo := strings.TrimSpace(cfg.Governor.FleetReport.Repo); repo != "" {
		return repo
	}
	if repo := strings.TrimSpace(cfg.Project.PrimaryRepo); repo != "" {
		return repo
	}
	if repos := cfg.Project.Repos; len(repos) > 0 {
		for _, repo := range repos {
			if repo = strings.TrimSpace(repo); repo != "" {
				return repo
			}
		}
	}
	return ""
}

// hiveDoctorRoleConfigured reports whether the hive has the hive-doctor role
// armed: the agent exists and is enabled, and the role is in the hub's
// delegatable allow-list. The per-contributor grant is checked per
// connection at claim time; this is the hive-wide gate the sweep consults so
// an unconfigured hive never dispatches.
func hiveDoctorRoleConfigured(cfg *config.Config) bool {
	if cfg == nil {
		return false
	}
	agent, ok := cfg.Agents[hivedoctor.RoleHiveDoctor]
	if !ok || !agent.Enabled {
		return false
	}
	return cfg.Hub.IsContributeRoleDelegatable(hivedoctor.RoleHiveDoctor)
}

// HiveDoctorSweep is the doctor lane's run: derive the failing signals from
// the just-published status, and dispatch a diagnosis task for each within
// the volume bounds. It piggybacks on status publication like the standby
// auto-dispatch, with its own pacing floor so a fast publish cycle cannot
// turn it into a tight loop.
func (h *ContributeWSHub) HiveDoctorSweep(s *Server, status *StatusPayload, version, commit string) {
	if h == nil || s == nil || s.deps == nil || s.deps.Config == nil || status == nil {
		return
	}
	cfg := s.deps.Config
	if !hiveDoctorRoleConfigured(cfg) {
		return
	}
	now := time.Now()
	h.hiveDoctorMu.Lock()
	if !h.hiveDoctorLastSweep.IsZero() && now.Sub(h.hiveDoctorLastSweep) < hivedoctor.SweepInterval {
		h.hiveDoctorMu.Unlock()
		return
	}
	h.hiveDoctorLastSweep = now
	state := h.hiveDoctorState
	h.hiveDoctorMu.Unlock()

	snap := s.buildHiveDoctorSnapshot(status, version, commit)
	signals := hivedoctor.DeriveSignals(snap)
	if len(signals) == 0 {
		return
	}
	runCount := 0
	for _, sig := range signals {
		if ok, reason := hivedoctor.AllowDispatch(state, sig, runCount, now); !ok {
			h.logger.Info("[hive-doctor] signal not dispatched", "signal", sig.Key, "reason", reason)
			continue
		}
		msg, err := h.DispatchHiveDoctor(s, sig, snap)
		if err != nil {
			h.logger.Info("[hive-doctor] dispatch failed", "signal", sig.Key, "reason", err.Error())
			// A failed dispatch does not consume the signal's gap or the
			// daily budget: nothing was sent to a relay.
			continue
		}
		runCount++
		h.hiveDoctorMu.Lock()
		hivedoctor.RecordDispatch(&h.hiveDoctorState, sig, now)
		state = h.hiveDoctorState
		h.hiveDoctorMu.Unlock()
		h.logger.Info("[hive-doctor] diagnosis task dispatched",
			"signal", sig.Key, "task", msg.TaskID, "repo", msg.Repo)
	}
}

// DispatchHiveDoctor hands one failing signal to a connected hive-doctor
// relay as a diagnosis task. The task is synthetic — no GitHub issue exists
// for it yet; the doctor's job is to diagnose and file (or comment on) one.
// It reuses the standby dispatch mechanics: candidate selection, lease,
// scoped credential, task MCP and the assignment envelope.
func (h *ContributeWSHub) DispatchHiveDoctor(s *Server, sig hivedoctor.Signal, snap hivedoctor.Snapshot) (*WSMessage, error) {
	if h == nil || s == nil || s.deps == nil || s.deps.Config == nil {
		return nil, fmt.Errorf("hive doctor dispatch unavailable")
	}
	cfg := s.deps.Config
	if !hiveDoctorRoleConfigured(cfg) {
		return nil, fmt.Errorf("hive-doctor role is not configured")
	}
	repo := hiveDoctorReportRepo(cfg)
	if repo == "" {
		return nil, fmt.Errorf("no report repository configured for the hive doctor")
	}
	c := h.pickHiveDoctorCandidate(repo)
	if c == nil {
		return nil, fmt.Errorf("no connected hive-doctor contributor")
	}
	prompt := hivedoctor.BuildPrompt(sig, snap, repo)
	taskKey := "hive-doctor/" + sig.Key
	taskID := fmt.Sprintf("doc-%s-%d", sanitizeSignalKey(sig.Key), time.Now().Unix())
	assignedAt := time.Now()

	h.selectMu.Lock()
	c.mu.Lock()
	if c.currentTask != nil {
		c.mu.Unlock()
		h.selectMu.Unlock()
		return nil, fmt.Errorf("hive-doctor contributor already has a task")
	}
	gen := h.nextTaskGen()
	assignment := &WSTaskAssign{
		TaskID: taskID,
		Kind:   "issue",
		Role:   hivedoctor.RoleHiveDoctor,
		Repo:   repo,
		Title:  "Hive health: " + sig.Summary,
		// Key carries the synthetic identity: no GitHub issue exists for a
		// doctor task yet (the doctor files it), so Number stays 0 and Key
		// keeps the double-assignment guard distinct per signal.
		Key: taskKey,
	}
	c.currentTask = assignment
	c.currentTaskGen = gen
	h.noteConsoleTask(c, taskID, gen)
	c.lastLeaseRenew = assignedAt
	c.taskAssignedAt = assignedAt
	c.clearResumeAnchorLocked()
	c.clearIdleReasonLocked()
	c.currentPrompt = ""
	c.pendingToken = ""
	c.credentialDelivered = false
	c.tokenMintedAt = time.Time{}
	c.mu.Unlock()

	h.recordLeaseForKey(identityOf(c), taskID, repo, 0, taskKey, c.profile.TrustTier, gen, assignedAt)
	h.recordAssignment(accountOf(c), assignedAt)
	h.selectMu.Unlock()

	ghToken, err := h.mintScopedToken(c.profile.TrustTier, repo)
	if err != nil {
		h.rollbackAssignment(c, taskID)
		return nil, fmt.Errorf("hive-doctor token mint failed: %w", err)
	}
	c.mu.Lock()
	if c.currentTask == nil || c.currentTask.TaskID != taskID {
		c.mu.Unlock()
		return nil, fmt.Errorf("hive-doctor claim released before dispatch")
	}
	c.currentPrompt = prompt
	c.pendingToken = ghToken
	c.credentialDelivered = false
	c.tokenMintedAt = time.Now()
	c.mu.Unlock()

	turnEnvelopeID := h.persistTurnEnvelopeForAssignment(c, assignment, gen, prompt, nil)
	mcp := h.mintTaskMCPForAssignment(identityOf(c), assignment, assignedAt.Add(taskMCPLeaseTokenMaxTTL), c.profile.GitHubUsername)
	msg := &WSMessage{
		Type:    "task_assign",
		Seq:     h.nextSeq(),
		TaskID:  taskID,
		TaskGen: gen,
		Kind:    "issue",
		Role:    hivedoctor.RoleHiveDoctor,
		Repo:    repo,
		Title:   "Hive health: " + sig.Summary,
		TaskKey: taskKey,
		MCP:     mcp,
		Prompt:  prompt,
		// The doctor works in the contributor's own name; the role adds no
		// attribution beyond the task's role marker.
		ContribLabels:  []string{"contributor/" + c.profile.GitHubUsername},
		TurnEnvelopeID: turnEnvelopeID,
	}
	if err := c.send(*msg); err != nil {
		h.rollbackAssignment(c, taskID)
		return nil, err
	}
	state := standbyConfigFromConnection(c)
	h.addActivity(c.profile.GitHubUsername, "hive doctor dispatched", hivedoctor.RoleHiveDoctor, state.Backend, state.Model, state.ReasoningEffort, "", taskDescOf(assignment), c.advisor())
	return msg, nil
}

// pickHiveDoctorCandidate selects an idle connected relay in the hive-doctor
// role. The role claim was verified at auth (trust tier, delegatable
// allow-list, per-contributor grant); the grant is re-asserted here so a
// grant revoked mid-connection cannot keep dispatching.
func (h *ContributeWSHub) pickHiveDoctorCandidate(repo string) *ContributorConnection {
	now := time.Now()
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, c := range h.connections {
		if c == nil || c.profile == nil {
			continue
		}
		c.mu.Lock()
		role := normalizeAgentRole(c.role)
		busy := c.currentTask != nil || c.modelHeldLocked()
		c.mu.Unlock()
		if role != hivedoctor.RoleHiveDoctor || busy {
			continue
		}
		if !hasAgentRoleGrant(c.profile, hivedoctor.RoleHiveDoctor) {
			continue
		}
		if reason := h.contributorHoldReason(c, repo, now); reason != "" {
			h.logger.Info("[hive-doctor] candidate did not qualify", "username", c.profile.GitHubUsername, "reason", reason)
			continue
		}
		return c
	}
	return nil
}

// sanitizeSignalKey makes a signal key safe for a task id segment.
func sanitizeSignalKey(key string) string {
	key = strings.ToLower(strings.TrimSpace(key))
	var b strings.Builder
	for _, r := range key {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		out = "signal"
	}
	return out
}
