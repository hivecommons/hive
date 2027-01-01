package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	standbypkg "github.com/hivecommons/hive/pkg/standby"
	"github.com/hivecommons/hive/pkg/worksource"
)

const (
	taskUnavailableModeCeiling = "mode_ceiling"
	// taskUnavailableLanePaused refuses a lane that is neither paused by
	// the governor nor degraded with failover_on_degraded on
	// (hivecommons/hive#29294). The wire value predates the degraded
	// trigger and is kept so existing clients keep matching it; the error
	// text names both conditions.
	taskUnavailableLanePaused  = "standby_lane_not_paused"
	taskUnavailablePrivateRepo = "private_repo"
)

type standbyDispatchCandidate struct {
	conn  *ContributorConnection
	state StandbyConnectionState
	tier  standbypkg.Tier
}

func (s *Server) handleContributeStandbyDispatch(w http.ResponseWriter, r *http.Request) {
	if !s.requireContributorWrite(w, r) {
		return
	}
	if s.contributeHub == nil {
		jsonError(w, "contribute hub not ready", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		Lane string `json:"lane"`
		Key  string `json:"key"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	if err := jsonDecode(r.Body, &body); err != nil {
		jsonError(w, "invalid request", http.StatusBadRequest)
		return
	}
	lane := strings.ToLower(strings.TrimSpace(body.Lane))
	key := strings.TrimSpace(body.Key)
	msg, err := s.contributeHub.DispatchStandby(lane, key)
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), taskUnavailableModeCeiling) {
			status = http.StatusForbidden
		}
		jsonError(w, err.Error(), status)
		return
	}
	s.auditFromRequest(r, "contribute_standby_dispatch", auditDetail("lane", msg.StandbyLane, "task", msg.TaskID), "")
	jsonResponse(w, map[string]any{
		"ok":           true,
		"task_id":      msg.TaskID,
		"standby_lane": msg.StandbyLane,
		"standby_tier": msg.StandbyTier,
		"repo":         msg.Repo,
		"number":       msg.Number,
	})
}

func jsonDecode(r interface{ Read([]byte) (int, error) }, v any) error {
	return json.NewDecoder(r).Decode(v)
}

func (h *ContributeWSHub) DispatchStandby(lane, key string) (*WSMessage, error) {
	return h.dispatchStandby(lane, lane, key, "", false)
}

// DispatchKickFailover routes one rendered native-agent kick to the first
// dispatchable item among refs. It reuses the standby dispatcher; the only
// guard this path bypasses is the lane-paused/degraded trigger, and only after
// the lane's explicit kick_failover switch opts in.
func DispatchKickFailover(s *Server, agent, renderedKick string, refs []string) (*WSMessage, error) {
	if s == nil || s.contributeHub == nil || s.deps == nil || s.deps.Config == nil {
		return nil, fmt.Errorf("standby kick failover unavailable")
	}
	cfg := s.deps.Config
	lane := cfg.BaseAgentName(agent)
	agentCfg, ok := cfg.Agents[lane]
	if !ok {
		return nil, fmt.Errorf("standby kick failover lane %q is unknown", lane)
	}
	if agentCfg.Standby == nil || !agentCfg.Standby.IsStandbyEnabled() {
		return nil, fmt.Errorf("%s", standbypkg.ReasonStandbyDisabled)
	}
	if !agentCfg.Standby.StandbyKickFailover() {
		return nil, fmt.Errorf("standby kick failover is not configured for lane %q", lane)
	}
	role := normalizeAgentRole(agentCfg.Role)
	if role == "" {
		role = normalizeAgentRole(lane)
	}
	if role == "" {
		return nil, fmt.Errorf("standby kick failover role is empty for lane %q", lane)
	}
	if len(refs) == 0 {
		return nil, fmt.Errorf("kick has no dispatchable issue references for lane %q", lane)
	}
	checkedRepos := map[string]bool{}
	for _, ref := range refs {
		separator := strings.IndexAny(ref, "#!")
		if separator <= 0 {
			continue
		}
		repo := strings.TrimSpace(ref[:separator])
		if repo == "" || checkedRepos[repo] {
			continue
		}
		checkedRepos[repo] = true
		if err := s.contributeHub.requireStandbyRepoVisibility(cfg, repo); err != nil {
			return nil, fmt.Errorf("kick failover reference %q: %w", ref, err)
		}
	}
	var lastErr error
	for _, ref := range refs {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			continue
		}
		msg, err := s.contributeHub.dispatchStandby(lane, role, ref, renderedKick, true)
		if err == nil {
			return msg, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("kick has no dispatchable issue references for lane %q", lane)
	}
	return nil, lastErr
}

func (h *ContributeWSHub) dispatchStandby(configLane, role, key, renderedKick string, kickFailover bool) (*WSMessage, error) {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return nil, fmt.Errorf("standby dispatch unavailable")
	}
	cfg := h.server.deps.Config
	item, err := h.standbyDispatchItem(role, key)
	if err != nil {
		return nil, err
	}
	if role == "" {
		role = strings.ToLower(strings.TrimSpace(item.Lane))
	}
	if role == "" {
		return nil, fmt.Errorf("standby lane required")
	}
	if configLane == "" {
		configLane = role
	}
	agentCfg, ok := cfg.Agents[configLane]
	if !ok {
		return nil, fmt.Errorf("%s", standbypkg.ReasonLaneUnknown)
	}
	if agentCfg.Standby == nil || !agentCfg.Standby.IsStandbyEnabled() {
		return nil, fmt.Errorf("%s", standbypkg.ReasonStandbyDisabled)
	}
	// A lane's queue is handed to standby contributors while the governor
	// pauses it (the original trigger) or while the lane-health latch marks
	// it degraded and its standby block opted into failover_on_degraded
	// (hivecommons/hive#29294). Everything downstream — qualification,
	// floors, caps, suspension, hold-gated completion — is the same path
	// either way.
	if !kickFailover && !h.standbyLaneCurrentlyPaused(configLane) && !h.standbyLaneFailoverEligible(configLane) {
		return nil, fmt.Errorf("%s: lane %q is not paused by the governor and not degraded for failover", taskUnavailableLanePaused, configLane)
	}
	if reason := standbyModeCeilingReason(cfg, configLane, item.Repo); reason != "" {
		return nil, fmt.Errorf("%s: %s", taskUnavailableModeCeiling, reason)
	}
	if err := h.requireStandbyRepoVisibility(cfg, item.Repo); err != nil {
		return nil, err
	}
	itemTiers := standbyItemTiersFromConfig(cfg.HubView().StandbyItemTiers)
	standbyItem := standbypkg.Item{Repo: item.Repo, Labels: item.Labels}
	itemMatch := itemTiers.Match(standbyItem, standbyProposeItemTier(standbyItem))
	cand, err := h.pickStandbyCandidateForRole(cfg, configLane, role, item.Repo, itemMatch)
	if err != nil {
		return nil, err
	}
	return h.assignStandbyTaskWithKick(cand.conn, item, role, cand.tier, cand.state, renderedKick)
}

func (h *ContributeWSHub) standbyLaneCurrentlyPaused(lane string) bool {
	lane = strings.ToLower(strings.TrimSpace(lane))
	if lane == "" || h == nil || h.server == nil {
		return false
	}
	h.server.statusMu.RLock()
	defer h.server.statusMu.RUnlock()
	if h.server.status == nil {
		return false
	}
	for _, paused := range h.server.status.Governor.SuppressedLanes {
		if strings.EqualFold(strings.TrimSpace(paused), lane) {
			return true
		}
	}
	return false
}

func (h *ContributeWSHub) requireStandbyRepoVisibility(cfg *config.Config, repoFull string) error {
	if cfg != nil && cfg.HubView().IsStandbyPrivateReposAllowed() {
		return nil
	}
	owner, repo, ok := strings.Cut(strings.TrimSpace(repoFull), "/")
	if !ok || strings.TrimSpace(owner) == "" || strings.TrimSpace(repo) == "" {
		return fmt.Errorf("%s: repository visibility unavailable", taskUnavailablePrivateRepo)
	}
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return fmt.Errorf("%s: repository visibility unavailable", taskUnavailablePrivateRepo)
	}
	ctx := h.server.deps.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	repoInfo, _, err := h.server.deps.GHClient.GetRepo(ctx, owner, repo)
	if err != nil || repoInfo == nil {
		return fmt.Errorf("%s: repository visibility unavailable", taskUnavailablePrivateRepo)
	}
	if repoInfo.GetPrivate() {
		return fmt.Errorf("%s: standby private repositories are not enabled", taskUnavailablePrivateRepo)
	}
	return nil
}

// AutoDispatchStandby runs S8's opt-in automatic path for lanes currently
// paused by the governor, plus lanes the lane-health latch marked degraded
// whose standby block opted into failover_on_degraded
// (hivecommons/hive#29294) — the caller passes Server.standbyDispatchLanes'
// answer, which is exactly that set. It deliberately reuses DispatchStandby,
// so the manual path remains the single implementation of qualification,
// caps, floors, suspension checks, task packaging and hold-gated completion.
func (h *ContributeWSHub) AutoDispatchStandby(lanes []string) {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return
	}
	cfg := h.server.deps.Config
	for _, lane := range lanes {
		lane = strings.ToLower(strings.TrimSpace(lane))
		if lane == "" {
			continue
		}
		standby := cfg.Agents[lane].Standby
		if standby == nil || !standby.Enabled || !standby.AutoDispatch {
			continue
		}
		if h.ciPressureStandbyAutoPaused(lane) {
			h.logger.Info("[contribute-ws] standby auto dispatch skipped", "lane", lane, "reason", filterCIPressure)
			continue
		}
		if _, err := h.DispatchStandby(lane, ""); err != nil {
			h.logger.Info("[contribute-ws] standby auto dispatch skipped", "lane", lane, "reason", err.Error())
		}
	}
}

// standbyModeCeilingReason says why a standby hand-out to lane cannot work, or
// "" when it can. The lane's agent must be able to open pull requests — in its
// own mode, and in the repository the item lives in: a repository held below
// the hive's ACMM level is written at its own level
// (hivecommons/hive#28677), and handing a contributor an item whose fix the
// relays would refuse there only buys a refused session. repo may be "" when
// the item names none.
func standbyModeCeilingReason(cfg *config.Config, lane, repo string) string {
	if cfg == nil {
		return "missing config"
	}
	acmm := cfg.ACMMLevelOrZero()
	agentCfg := cfg.Agents[lane]
	mode := crux.DefaultAgentMode(lane, acmm)
	if parsed, ok := crux.ParseAgentMode(strings.TrimSpace(agentCfg.Mode)); ok && strings.TrimSpace(agentCfg.Mode) != "" {
		mode = parsed
	}
	if !mode.CanCreatePRs() {
		return "lane " + lane + " mode " + mode.String() + " cannot create PRs"
	}
	if repo != "" {
		if level := cfg.EffectiveACMMLevelForRepo(repo); level > 0 && level < acmm && !crux.DefaultAgentMode(lane, level).CanCreatePRs() {
			return fmt.Sprintf("repository %s is held at ACMM L%d, where %s cannot create PRs", repo, level, lane)
		}
	}
	return ""
}

func (h *ContributeWSHub) standbyDispatchItem(lane, key string) (ReadyQueueItem, error) {
	snap := h.admissionQueueSnapshot(readyQueueDefaultLimit, withheldNone)
	for _, it := range snap.queue {
		if it.Held {
			continue
		}
		if key != "" && it.identityKey() != key {
			continue
		}
		if lane != "" && !strings.EqualFold(strings.TrimSpace(it.Lane), lane) {
			continue
		}
		return it, nil
	}
	if key != "" {
		return ReadyQueueItem{}, fmt.Errorf("standby item %q is not dispatchable", key)
	}
	if lane != "" {
		return ReadyQueueItem{}, fmt.Errorf("no dispatchable standby item in lane %q", lane)
	}
	return ReadyQueueItem{}, fmt.Errorf("no dispatchable standby item")
}

func (h *ContributeWSHub) pickStandbyCandidate(cfg *config.Config, lane, repo string, itemMatch standbypkg.ItemMatch) (standbyDispatchCandidate, error) {
	return h.pickStandbyCandidateForRole(cfg, lane, lane, repo, itemMatch)
}

func (h *ContributeWSHub) pickStandbyCandidateForRole(cfg *config.Config, configLane, role, repo string, itemMatch standbypkg.ItemMatch) (standbyDispatchCandidate, error) {
	agentCfg := cfg.Agents[configLane]
	policy := standbypkg.LanePolicy{
		Floor:    standbypkg.NormalizeTier(agentCfg.Standby.StandbyFloor()),
		DailyCap: agentCfg.Standby.StandbyDailyCap(),
	}
	tiers := standbyTierMapFromConfig(cfg.HubView().StandbyModelTiers)
	now := time.Now()
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, conn := range h.connections {
		if conn == nil || conn.profile == nil || h.relayWriteHold(conn) != "" {
			continue
		}
		conn.mu.Lock()
		// #24113 / #24191: a relay pending its model, or held on a refused
		// one, is not a candidate.
		if conn.currentTask != nil || conn.modelHeldLocked() {
			conn.mu.Unlock()
			continue
		}
		state, ok := conn.standby[role]
		if !ok {
			state, ok = conn.standby["all"]
		}
		conn.mu.Unlock()
		if !ok {
			continue
		}
		// A relay the hub is holding (provider quota exhausted, its
		// fork of this repository not pushable, or that fork archived,
		// #28935) would fail the item the same way ordinary work fails,
		// so it is not a candidate either; the scan falls through to
		// the next one.
		if reason := h.contributorHoldReason(conn, repo, now); reason != "" {
			h.logger.Info("[contribute-ws] standby candidate did not qualify", "lane", role, "username", conn.profile.GitHubUsername, "reason", reason)
			continue
		}
		candidateConfig := standbyConfigFromState(state)
		suspended, _ := h.standbySuspended(standbyOutcomeKey(conn.profile.GitHubUsername, candidateConfig))
		c := standbypkg.Candidate{
			Contributor: conn.profile.GitHubUsername,
			Approved:    cfg.HubView().IsStandbyContributorApproved(conn.profile.GitHubUsername),
			Suspended:   suspended,
			Dispatches:  h.standbyDispatchWindow(conn.profile.GitHubUsername, role, now),
			Config:      candidateConfig,
		}
		if ok, reason := standbypkg.Qualifies(c, policy, itemMatch, tiers, now); ok {
			return standbyDispatchCandidate{conn: conn, state: state, tier: tiers.Tier(c.Config)}, nil
		} else {
			h.logger.Info("[contribute-ws] standby candidate did not qualify", "lane", role, "username", conn.profile.GitHubUsername, "reason", reason)
		}
	}
	return standbyDispatchCandidate{}, fmt.Errorf("no qualified standby contributor for lane %q", role)
}

func (h *ContributeWSHub) assignStandbyTask(c *ContributorConnection, item ReadyQueueItem, lane string, tier standbypkg.Tier, state StandbyConnectionState) (*WSMessage, error) {
	return h.assignStandbyTaskWithKick(c, item, lane, tier, state, "")
}

func (h *ContributeWSHub) assignStandbyTaskWithKick(c *ContributorConnection, item ReadyQueueItem, lane string, tier standbypkg.Tier, state StandbyConnectionState, renderedKick string) (*WSMessage, error) {
	if c == nil || c.profile == nil {
		return nil, fmt.Errorf("standby contributor unavailable")
	}
	if notice := h.relayWriteHold(c); notice != "" {
		return nil, errors.New(notice)
	}
	h.selectMu.Lock()
	if h.standbyItemActive(item.identityKey()) {
		h.selectMu.Unlock()
		return nil, fmt.Errorf("standby item %q is already assigned", item.identityKey())
	}
	// One issue, one worker (#26157): decided under the lock the lane's claim
	// endpoint decides under, and held until the task is written below.
	unlockIssue, laneHolder := h.lockIssueForRelay(item.Repo, item.Number)
	defer unlockIssue()
	if laneHolder != nil {
		h.selectMu.Unlock()
		return nil, fmt.Errorf("standby item %q is held: %s", item.identityKey(), laneIssueHoldName(*laneHolder))
	}
	c.mu.Lock()
	if c.currentTask != nil {
		c.mu.Unlock()
		h.selectMu.Unlock()
		return nil, fmt.Errorf("standby contributor already has a task")
	}
	ref := worksource.Ref{Repo: item.Repo, Number: item.Number, SourceType: item.SourceType, ExternalID: item.ExternalID, URL: item.URL}
	taskID := fmt.Sprintf("ct-%s-%s-%d", item.Repo, taskIDSegment(ref), time.Now().Unix())
	gen := h.nextTaskGen()
	assignedAt := time.Now()
	assignment := &WSTaskAssign{
		TaskID:      taskID,
		Kind:        "issue",
		Role:        lane,
		Repo:        item.Repo,
		Number:      item.Number,
		Title:       item.Title,
		Labels:      item.Labels,
		Key:         item.identityKey(),
		SourceType:  item.SourceType,
		ExternalID:  item.ExternalID,
		URL:         item.URL,
		Complexity:  taskComplexityFromLabels(item.Labels),
		StandbyLane: lane,
		StandbyTier: tier.String(),
	}
	c.currentTask = assignment
	c.currentTaskGen = gen
	h.noteConsoleTask(c, assignment.TaskID, gen)
	c.lastLeaseRenew = assignedAt
	c.taskAssignedAt = assignedAt
	c.clearResumeAnchorLocked()
	c.currentLabels = item.Labels
	c.clearIdleReasonLocked()
	c.currentPrompt = ""
	c.pendingToken = ""
	c.credentialDelivered = false
	c.tokenMintedAt = time.Time{}
	unlockIssue()
	c.mu.Unlock()

	h.recordLeaseForKey(identityOf(c), taskID, item.Repo, item.Number, item.identityKey(), c.profile.TrustTier, gen, assignedAt)
	h.recordAssignment(tierMeterKey(c), assignedAt)
	h.selectMu.Unlock()

	ghToken, err := h.mintScopedToken(c.profile.TrustTier, item.Repo)
	if err != nil {
		h.rollbackAssignment(c, taskID)
		return nil, fmt.Errorf("standby token mint failed: %w", err)
	}
	canPush := h.contributorCanPush(item.Repo, c.profile.GitHubUsername)
	// hivecommons/hive#28935: a contributor who pushes to a fork must not be
	// dispatched against an archived one; every push would be refused.
	if !canPush {
		if fork, archived := h.contributorForkArchived(context.Background(), item.Repo, c.profile.GitHubUsername); archived {
			h.rollbackAssignment(c, taskID)
			return nil, fmt.Errorf("standby dispatch refused: fork %s of %s is archived; %s", fork, item.Repo, forkArchivedFix(false))
		}
	}
	hints := h.taskPromptRepoHints(item.Repo)
	hints.UnparkDecision = item.UnparkDecision
	hints.RemainderAsk = item.RemainderAsk
	prompt := renderedKick
	if strings.TrimSpace(prompt) == "" {
		prompt = buildTaskPromptForContributorWithHints(ref, item.Title, item.Labels, canPush, h.writingGuideSection(), hints)
		task := ghpkg.Issue{Repo: item.Repo, Number: item.Number, Title: item.Title, Labels: item.Labels, UnparkDecision: item.UnparkDecision}
		if policy := strings.TrimSpace(h.roleKickPrompt(lane, task)); policy != "" {
			prompt = buildStandbyTaskPrompt(prompt, lane, policy)
		} else {
			prompt = buildStandbyTaskPrompt(prompt, lane, "")
		}
	}
	prompt += attributionPromptInstruction(promptInvocationMeta(c))
	c.mu.Lock()
	if c.currentTask == nil || c.currentTask.TaskID != taskID {
		c.mu.Unlock()
		return nil, fmt.Errorf("standby claim released before dispatch")
	}
	c.currentPrompt = prompt
	c.pendingToken = ghToken
	c.credentialDelivered = false
	c.tokenMintedAt = time.Now()
	c.mu.Unlock()

	turnEnvelopeID := h.persistTurnEnvelopeForAssignment(c, assignment, gen, prompt, item.Labels)
	mcp := h.mintTaskMCPForAssignment(identityOf(c), assignment, assignedAt.Add(taskMCPLeaseTokenMaxTTL), c.profile.GitHubUsername)
	msg := &WSMessage{
		Type:           "task_assign",
		Seq:            h.nextSeq(),
		TaskID:         taskID,
		TaskGen:        gen,
		Kind:           "issue",
		Role:           lane,
		Repo:           item.Repo,
		Number:         item.Number,
		Title:          item.Title,
		URL:            item.URL,
		TaskKey:        item.identityKey(),
		SourceType:     item.SourceType,
		ExternalID:     item.ExternalID,
		Complexity:     taskComplexityFromLabels(item.Labels),
		MCP:            mcp,
		Prompt:         prompt,
		Labels:         item.Labels,
		ContribLabels:  []string{"contributor/" + c.profile.GitHubUsername},
		TurnEnvelopeID: turnEnvelopeID,
		StandbyLane:    lane,
		StandbyTier:    tier.String(),
	}
	if err := c.send(*msg); err != nil {
		h.rollbackAssignment(c, taskID)
		return nil, err
	}
	h.recordStandbyDispatch(c.profile.GitHubUsername, lane, assignedAt)
	h.addActivity(c.profile.GitHubUsername, "standby dispatched", c.role, state.CLIBackend, state.Model, state.ReasoningEffort, "", taskDescOf(assignment), c.advisor())
	return msg, nil
}

func (h *ContributeWSHub) standbyItemActive(key string) bool {
	key = strings.TrimSpace(key)
	if key == "" {
		return false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, conn := range h.connections {
		conn.mu.Lock()
		active := conn.currentTask != nil && conn.currentTask.identityKey() == key
		conn.mu.Unlock()
		if active {
			return true
		}
	}
	return false
}

func (h *ContributeWSHub) applyDonatedHold(prURL string) error {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return ghpkg.ErrNoGitHubClient
	}
	ref, err := ghpkg.ParsePRURL(prURL)
	if err != nil {
		return err
	}
	ctx := h.server.deps.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if err := h.server.deps.GHClient.AddLabels(ctx, ref.FullName(), ref.Number, []string{"hold"}); err != nil { // writeback:solicited donor submitted this PR through the standby donation workflow.
		return err
	}
	// Hive's local record of hold sources (#11564): this hold leaves no
	// marker on GitHub. A local write only; its failure never fails the hold.
	_ = ghpkg.RecordHoldSource(ghpkg.HoldKindPR, ref.FullName(), ref.Number, ghpkg.HoldSourceStandbyDonation)
	return nil
}
