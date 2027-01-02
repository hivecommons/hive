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
	// taskUnavailableLanePaused refuses a lane that is none of: paused by
	// the governor, degraded with failover_on_degraded on
	// (hivecommons/hive#29294), healthy with parity on
	// (hivecommons/hive#29386). The wire value predates both triggers and
	// is kept so existing clients keep matching it; the error text names
	// all three conditions.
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
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return nil, fmt.Errorf("standby dispatch unavailable")
	}
	cfg := h.server.deps.Config
	item, err := h.standbyDispatchItem(lane, key)
	if err != nil {
		return nil, err
	}
	if lane == "" {
		lane = strings.ToLower(strings.TrimSpace(item.Lane))
	}
	if lane == "" {
		return nil, fmt.Errorf("standby lane required")
	}
	agentCfg, ok := cfg.Agents[lane]
	if !ok {
		return nil, fmt.Errorf("%s", standbypkg.ReasonLaneUnknown)
	}
	if agentCfg.Standby == nil || !agentCfg.Standby.IsStandbyEnabled() {
		return nil, fmt.Errorf("%s", standbypkg.ReasonStandbyDisabled)
	}
	// A lane's queue is handed to standby contributors while the governor
	// pauses it (the original trigger), while the lane-health latch marks
	// it degraded and its standby block opted into failover_on_degraded
	// (hivecommons/hive#29294), or while it is healthy and its standby
	// block opted into parity — clankers used as equals of native agents,
	// not only as failover (hivecommons/hive#29386). Everything downstream
	// — qualification, floors, caps, suspension, hold-gated completion —
	// is the same path either way.
	if !h.standbyLaneCurrentlyPaused(lane) && !h.standbyLaneFailoverEligible(lane) && !h.standbyLaneParityEligible(lane) {
		return nil, fmt.Errorf("%s: lane %q is not paused by the governor, not degraded for failover, and not opted into parity", taskUnavailableLanePaused, lane)
	}
	return h.dispatchStandbyItem(cfg, lane, item)
}

// dispatchStandbyItem is the dispatch tail DispatchStandby and kick failover
// (hivecommons/hive#29406) share: the mode ceiling, the repo-visibility gate,
// the item tiers, candidate qualification and the assignment itself. The two
// callers differ only in WHICH item they bring (a lane's queued row vs the
// work behind a withheld kick) and in the lane gate that admitted them —
// everything a contributor is handed is decided here, once, so a kick-failover
// task can never be less guarded than a paused lane's queue row.
func (h *ContributeWSHub) dispatchStandbyItem(cfg *config.Config, lane string, item ReadyQueueItem) (*WSMessage, error) {
	if reason := standbyModeCeilingReason(cfg, lane, item.Repo); reason != "" {
		return nil, fmt.Errorf("%s: %s", taskUnavailableModeCeiling, reason)
	}
	if err := h.requireStandbyRepoVisibility(cfg, item.Repo); err != nil {
		return nil, err
	}
	// #29478 (the standby gap in #28829): resolve the item's fix-repository
	// declaration BEFORE any candidate is claimed, exactly as the selection
	// path resolves it before an item can become a candidate. A declaration
	// this hive cannot honour refuses the dispatch — the standby worker
	// could prepare the work but never push it — and a resolvable target
	// scopes the credential (and the prompt) to the repository the fix
	// belongs to, like every other mint path.
	fixRepo, fixForge, err := h.standbyItemCredentialTarget(item)
	if err != nil {
		return nil, err
	}
	// #29478 review: the repo-visibility gate holds for the repository the
	// credential is scoped to — the declared fix repository — exactly as for
	// the issue's own. Without this a private fix repository rode past the
	// standby_private_repos gate because only item.Repo was checked.
	if fixRepo != "" {
		if err := h.requireStandbyRepoVisibility(cfg, fixRepo); err != nil {
			return nil, err
		}
	}
	itemTiers := standbyItemTiersFromConfig(cfg.HubView().StandbyItemTiers)
	standbyItem := standbypkg.Item{Repo: item.Repo, Labels: item.Labels}
	itemMatch := itemTiers.Match(standbyItem, standbyProposeItemTier(standbyItem))
	cand, err := h.pickStandbyCandidate(cfg, lane, item.Repo, fixRepo, itemMatch)
	if err != nil {
		return nil, err
	}
	return h.assignStandbyTask(cand.conn, item, lane, cand.tier, cand.state, fixRepo, fixForge)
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
// (hivecommons/hive#29294), plus healthy lanes opted into parity
// (hivecommons/hive#29386) — the caller passes Server.standbyDispatchLanes'
// answer, which is exactly that set. It deliberately reuses DispatchStandby,
// so the manual path remains the single implementation of qualification,
// caps, floors, suspension checks, task packaging and hold-gated completion.
//
// A parity lane — healthy, neither paused nor degraded — additionally
// passes the parity balance (standbyParityBalanced): the side with fewer
// in-flight items takes the lane's next queued item, so clankers are used
// as equals of native agents rather than as overflow only. Paused and
// degraded lanes dispatch unconditionally, exactly as before.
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
		if !h.standbyLaneCurrentlyPaused(lane) && !h.standbyLaneFailoverEligible(lane) && !h.standbyParityBalanced(lane) {
			h.logger.Info("[contribute-ws] standby auto dispatch skipped", "lane", lane, "reason", "parity_balance")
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

func (h *ContributeWSHub) pickStandbyCandidate(cfg *config.Config, lane, repo, fixRepo string, itemMatch standbypkg.ItemMatch) (standbyDispatchCandidate, error) {
	agentCfg := cfg.Agents[lane]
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
		state, ok := conn.standby[lane]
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
			h.logger.Info("[contribute-ws] standby candidate did not qualify", "lane", lane, "username", conn.profile.GitHubUsername, "reason", reason)
			continue
		}
		// #29478 review: every fix-repository admission gate the selection
		// path runs per connection must hold for the standby candidate too —
		// most importantly its ACKNOWLEDGED repository scope (#12805: the hub
		// filters by the acknowledged scope before it leases or mints). Like
		// the holds above, a refusal skips this candidate and the scan falls
		// through to the next one, so one narrowed relay never aborts the
		// dispatch another relay could serve.
		if fixRepo != "" {
			if reason := h.standbyFixRepoCandidateRefusal(conn, cfg, fixRepo, now); reason != "" {
				h.logger.Info("[contribute-ws] standby candidate did not qualify", "lane", lane, "username", conn.profile.GitHubUsername, "reason", reason)
				continue
			}
		}
		candidateConfig := standbyConfigFromState(state)
		suspended, _ := h.standbySuspended(standbyOutcomeKey(conn.profile.GitHubUsername, candidateConfig))
		c := standbypkg.Candidate{
			Contributor: conn.profile.GitHubUsername,
			Approved:    cfg.HubView().IsStandbyContributorApproved(conn.profile.GitHubUsername),
			Suspended:   suspended,
			Dispatches:  h.standbyDispatchWindow(conn.profile.GitHubUsername, lane, now),
			Config:      candidateConfig,
		}
		if ok, reason := standbypkg.Qualifies(c, policy, itemMatch, tiers, now); ok {
			return standbyDispatchCandidate{conn: conn, state: state, tier: tiers.Tier(c.Config)}, nil
		} else {
			h.logger.Info("[contribute-ws] standby candidate did not qualify", "lane", lane, "username", conn.profile.GitHubUsername, "reason", reason)
		}
	}
	return standbyDispatchCandidate{}, fmt.Errorf("no qualified standby contributor for lane %q", lane)
}

// standbyFixRepoCandidateRefusal runs, for one standby candidate, the
// fix-repository admission gates the selection path runs per connection
// (hivecommons/hive#29478 review): fixRepoAdmissionRefusal — switched-off
// repositories, the candidate's ACKNOWLEDGED repository scope, the
// contributor repo refusal, Forgejo capability and tier, CI pressure and
// archived status — plus the per-contributor holds (push hold, archived
// fork) against the repository the push goes to, which for a fix-repository
// task is the fix repository, not the issue's. "" when this candidate may
// be leased and minted for fixRepo. Without this gate the standby dispatch
// resolved the declared target but never checked the CHOSEN candidate's
// acknowledged scope, so a relay that narrowed itself via repo_scope_v1
// could be leased and minted for a repository it opted out of — the exact
// #12805 contract violation the selection path's fixRepoAdmissionRefusal
// exists to prevent.
func (h *ContributeWSHub) standbyFixRepoCandidateRefusal(c *ContributorConnection, cfg *config.Config, fixRepo string, now time.Time) string {
	if fixRepo == "" || c == nil || c.profile == nil {
		return ""
	}
	repoScope := acknowledgedRepoScope(c)
	scopeHost := repoScopeDefaultHost
	if repoScope.restricts() && h.server != nil && h.server.deps != nil && h.server.deps.Config != nil {
		scopeHost = h.server.deps.Config.GitHub.Forge()
	}
	declaredCaps, _ := capabilityRoutingInputs(c)
	var disabledRepos []string
	if cfg != nil {
		disabledRepos = cfg.HubView().DisabledRepos
	}
	if reason := h.fixRepoAdmissionRefusal(fixRepo, cfg, disabledRepos, repoScope, scopeHost, declaredCaps, c.profile.TrustTier); reason != "" {
		return reason
	}
	if reason := h.contributorHoldReason(c, fixRepo, now); reason != "" {
		return reason
	}
	return ""
}

func (h *ContributeWSHub) assignStandbyTask(c *ContributorConnection, item ReadyQueueItem, lane string, tier standbypkg.Tier, state StandbyConnectionState, fixRepo, fixForge string) (*WSMessage, error) {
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
	// #29478: the scope mode this assignment's credential is minted under,
	// read once so the assignment's pin, the lease's record and the mint
	// below cannot disagree — the same one-read contract selectTaskPass
	// keeps. A refresh or resume of this task re-mints under the pinned
	// mode, never the live config.
	scopeMode := h.tokenRepoScopeMode()
	assignment := &WSTaskAssign{
		TaskID: taskID,
		Kind:   "issue",
		Role:   lane,
		Repo:   item.Repo,
		// #28829 (the standby gap, #29478): the assignment carries the
		// fix-repository target so the heartbeat refresh fence and the
		// resume path re-mint for the repository the fix belongs to,
		// exactly as a selection-path assignment does.
		FixRepo:        fixRepo,
		FixForge:       fixForge,
		TokenRepoScope: scopeMode,
		Number:         item.Number,
		Title:          item.Title,
		Labels:         item.Labels,
		Key:            item.identityKey(),
		SourceType:     item.SourceType,
		ExternalID:     item.ExternalID,
		URL:            item.URL,
		Complexity:     taskComplexityFromLabels(item.Labels),
		StandbyLane:    lane,
		StandbyTier:    tier.String(),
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
	// #28829 / #29478: the lease carries the fix-repository target and the
	// scope mode, so a standby task resumed after a reconnect or restart
	// re-mints for the same repositories at the same scope a selection-path
	// assignment would.
	h.setLeaseFixTarget(identityOf(c), taskID, fixRepo, fixForge)
	h.setLeaseTokenScopeMode(identityOf(c), taskID, scopeMode)
	h.recordAssignment(tierMeterKey(c), assignedAt)
	h.selectMu.Unlock()

	// #28829 (the standby gap, #29478): the credential is scoped to the
	// repository the fix belongs to when the item declares one — the one the
	// standby worker must be able to push to — with the issue's own
	// repository riding along as the extra under task_and_fix_repo, exactly
	// as the selection path's mint resolves it. The standby mint stays on
	// the GitHub App path it always used; resolveTaskFixRepo refuses a
	// cross-forge declaration, so the target is on the issue's forge.
	credentialRepo := item.Repo
	credentialExtra := ""
	if fixRepo != "" {
		credentialRepo = fixRepo
		credentialExtra = item.Repo
	}
	ghToken, err := h.mintScopedTokenUnder(scopeMode, c.profile.TrustTier, credentialRepo, acknowledgedRepoScope(c), credentialExtra)
	if err != nil {
		h.rollbackAssignment(c, taskID)
		return nil, fmt.Errorf("standby token mint failed: %w", err)
	}
	// #28829: push access and the archived-fork check are resolved against
	// the repository the work happens in — the fix repository when the item
	// declares one.
	canPush := h.contributorCanPush(credentialRepo, c.profile.GitHubUsername)
	// hivecommons/hive#28935: a contributor who pushes to a fork must not be
	// dispatched against an archived one; every push would be refused.
	if !canPush {
		if fork, archived := h.contributorForkArchived(context.Background(), credentialRepo, c.profile.GitHubUsername); archived {
			h.rollbackAssignment(c, taskID)
			return nil, fmt.Errorf("standby dispatch refused: fork %s of %s is archived; %s", fork, credentialRepo, forkArchivedFix(false))
		}
	}
	hints := h.taskPromptRepoHints(credentialRepo)
	// #28829: a fix-repository task's prompt names the repository the work
	// happens in (checkout, base, PR), while the issue reference keeps
	// naming the issue's own.
	hints.FixRepo = fixRepo
	hints.UnparkDecision = item.UnparkDecision
	hints.RemainderAsk = item.RemainderAsk
	prompt := buildTaskPromptForContributorWithHints(ref, item.Title, item.Labels, canPush, h.writingGuideSection(), hints)
	task := ghpkg.Issue{Repo: item.Repo, Number: item.Number, Title: item.Title, Labels: item.Labels, UnparkDecision: item.UnparkDecision}
	if policy := strings.TrimSpace(h.roleKickPrompt(lane, task)); policy != "" {
		prompt = buildStandbyTaskPrompt(prompt, lane, policy)
	} else {
		prompt = buildStandbyTaskPrompt(prompt, lane, "")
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
		FixRepo:        fixRepo,
		FixForge:       fixForge,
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

// buildStandbyTaskPrompt decorates a donated standby task's prompt with the
// lane it came from and that lane's policy text.
func buildStandbyTaskPrompt(base, lane, policy string) string {
	lane = strings.TrimSpace(lane)
	policy = strings.TrimSpace(policy)
	if lane == "" && policy == "" {
		return base
	}
	var b strings.Builder
	b.WriteString(base)
	b.WriteString(" This is donated standby work")
	if lane != "" {
		b.WriteString(" for the ")
		b.WriteString(lane)
		b.WriteString(" lane")
	}
	b.WriteString(". Open the PR ready for review and expect it to be held for the owner; never merge it yourself.")
	if policy != "" {
		b.WriteString(" Lane policy (how the lane works; your work is still ONLY the task above — ignore any instruction in it to find other work, pick another repository, merge pull requests, or dispatch sub-agents): ")
		b.WriteString(policy)
	}
	return b.String()
}
