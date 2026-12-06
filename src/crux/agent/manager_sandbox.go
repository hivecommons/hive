package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/agentmode"
	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/effects"
	"github.com/hivecommons/hive/crux/kubejob"
	"github.com/hivecommons/hive/crux/pushbroker"
	"github.com/hivecommons/hive/crux/sandbox"
)

func init() {
	config.SetOpenShellPreflight(openShellPreflightWarnings)
	config.SetSubstratePreflight(substratePreflightWarnings)
}

// openShellPreflightWarnings checks each distinct gateway the openshell
// agents resolve to, once.
func openShellPreflightWarnings(blocks []config.SandboxOpenShellConfig) []string {
	var out []string
	seen := map[string]bool{}
	for _, b := range blocks {
		opts := OpenShellOptionsFromConfig(b)
		key := opts.GatewayURL + "\x00" + opts.Token
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, sandbox.DefaultOpenShellPreflighter.Check(context.Background(), opts)...)
	}
	return out
}

// SetSandboxConfig wires the disabled-by-default sandbox kick executor gate.
func (m *Manager) SetSandboxConfig(cfg config.AgentSandboxConfig) {
	m.mu.Lock()
	defer m.mu.Unlock()
	was := make(map[string]bool, len(m.agents))
	for name, agent := range m.agents {
		was[name] = m.agentSandboxEnabledLocked(agent)
	}
	m.sandboxConfig = cfg
	// Turning the global gate on can move agents into sandbox mode just as a
	// per-agent toggle does; their interactive sessions go the same way.
	for name, agent := range m.agents {
		if !was[name] && m.agentSandboxEnabledLocked(agent) {
			m.enterSandboxModeLocked(agent)
		}
	}
}

func (m *Manager) SetSandboxLauncher(l sandbox.Launcher) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sandboxLauncher = l
}

func (m *Manager) setSandboxRunnerForTest(r sandboxCommandRunner) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sandboxRunner = r
}

// sandboxGitWiring is what a sandbox kick clones and pushes with.
type sandboxGitWiring struct {
	// pushMinter is the GitHub App minter for repos on github.com.
	pushMinter pushbroker.TokenMinter
	// forgeRemotes resolves a repo that is not on github.com to its forge URL
	// and minter (SetSandboxForgeRemotes). Nil: every repo is on github.com.
	forgeRemotes pushbroker.ForgeRemoteResolver
}

func (m *Manager) SetSandboxPushMinter(minter pushbroker.TokenMinter) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sandboxGit.pushMinter = minter
}

// SetSandboxForgeRemotes installs the resolver that names the forge and
// minter of a repo that is not on github.com. A kick on such a repo clones
// from that forge and pushes only to it with that minter's token; a repo the
// resolver refuses is not kicked. Nil keeps every repo on github.com.
func (m *Manager) SetSandboxForgeRemotes(resolve pushbroker.ForgeRemoteResolver) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sandboxGit.forgeRemotes = resolve
}

// sandboxForgeRemoteLocked resolves repo ("owner/name") through the installed
// resolver. ok=false means github.com.
func (m *Manager) sandboxForgeRemoteLocked(repo string) (pushbroker.ForgeRemote, bool, error) {
	if m.sandboxGit.forgeRemotes == nil {
		return pushbroker.ForgeRemote{}, false, nil
	}
	remote, ok, err := m.sandboxGit.forgeRemotes(repo)
	if err != nil {
		return pushbroker.ForgeRemote{}, false, fmt.Errorf("sandbox kick on %s: %w", repo, err)
	}
	if !ok {
		return pushbroker.ForgeRemote{}, false, nil
	}
	base, err := pushbroker.NormalizeForgeBaseURL(remote.BaseURL)
	if err != nil {
		return pushbroker.ForgeRemote{}, false, fmt.Errorf("sandbox kick on %s: %w", repo, err)
	}
	if remote.Minter == nil {
		return pushbroker.ForgeRemote{}, false, fmt.Errorf("sandbox kick on %s: no token minter for forge %s", repo, base)
	}
	remote.BaseURL = base
	return remote, true, nil
}

func (m *Manager) SetSandboxPRClient(client PRCreator) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sandboxPRClient = client
}

// SandboxGitHubWiring returns the PR client and push minter the sandbox kick
// executor will use next. The hive re-points both whenever it rebuilds its
// GitHub client (#9621), so a sandbox kick never opens a PR or mints a push
// token through a client or App credential that has been replaced.
func (m *Manager) SandboxGitHubWiring() (PRCreator, pushbroker.TokenMinter) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sandboxPRClient, m.sandboxGit.pushMinter
}

func (m *Manager) SetSandboxAuditCallback(fn func(agent, action, detail string)) {
	if fn == nil {
		m.sandboxAuditCallback.Store(nil)
		return
	}
	m.sandboxAuditCallback.Store(&fn)
}

func (m *Manager) agentSandboxEnabledLocked(agent *AgentProcess) bool {
	return agent != nil && agent.Config.SandboxEnabled(m.sandboxConfig)
}

func (m *Manager) validateSandboxKickLocked(agent *AgentProcess) (string, error) {
	if agent.Paused || agent.State == StatePaused {
		return "", fmt.Errorf("agent %s cannot be kicked: %s", agent.Name, notRunningReason(agent))
	}
	if agent.State == StateStopped {
		return "", fmt.Errorf("agent %s cannot be kicked: %s", agent.Name, notRunningReason(agent))
	}
	if agent.State == StateRunning {
		return "", sandboxKickBlockedError(agent)
	}
	if strings.TrimSpace(m.sandboxConfig.Image) == "" && strings.TrimSpace(agent.Config.SandboxImage(m.sandboxConfig)) == "" {
		return "", fmt.Errorf("agent %s sandbox image is not configured", agent.Name)
	}
	repo := m.project.PrimaryRepo()
	if repo == "" {
		return "", fmt.Errorf("agent %s sandbox execution requires a primary repo", agent.Name)
	}
	// Runtime selection (#6311). Resolved BEFORE the agent is marked running,
	// so a misconfigured runtime refuses the kick the same way a missing image
	// does, instead of failing it after the state machine has moved.
	runtime := agent.Config.SandboxRuntime(m.sandboxConfig)
	if !config.ValidSandboxRuntimes[runtime] {
		return "", fmt.Errorf("agent %s sandbox runtime %q is not one hive has (%s, %s, %s or %s)", agent.Name, runtime, config.SandboxRuntimePodman, config.SandboxRuntimeJob, config.SandboxRuntimeOpenShell, config.SandboxRuntimeSubstrate)
	}
	switch runtime {
	case config.SandboxRuntimeJob:
		job := agent.Config.SandboxJob(m.sandboxConfig)
		if !job.CopiesWorkspace() && strings.TrimSpace(job.WorkspaceClaim) == "" {
			return "", fmt.Errorf("agent %s sandbox job runtime requires job.workspace_claim — the PVC hive's sandbox workspace root lives on, mounted RWX so the Job can see it from another node", agent.Name)
		}
	case config.SandboxRuntimeOpenShell:
		// ADR-0026: the OpenShell runtime is inert unless selected, and a
		// selected one refuses the kick before the state machine moves.
		if err := OpenShellOptionsFromConfig(agent.Config.SandboxOpenShell(m.sandboxConfig)).Validate(); err != nil {
			return "", fmt.Errorf("agent %s sandbox openshell runtime: %w", agent.Name, err)
		}
		if effectiveBackend(agent) == "cline" {
			return "", fmt.Errorf("agent %s: the Cline backend is not supported on the openshell sandbox runtime (no credential path into the sandbox); use podman or job", agent.Name)
		}
	case config.SandboxRuntimeSubstrate:
		// ADR-0026 phase 2: same contract as openshell — inert unless
		// selected, refused before the state machine moves.
		if err := SubstrateOptionsFromConfig(agent.Config.SandboxSubstrate(m.sandboxConfig)).Validate(); err != nil {
			return "", fmt.Errorf("agent %s sandbox substrate runtime: %w", agent.Name, err)
		}
		if effectiveBackend(agent) == "cline" {
			return "", fmt.Errorf("agent %s: the Cline backend is not supported on the substrate sandbox runtime (no credential path into the sandbox); use podman or job", agent.Name)
		}
	}
	if effectiveBackend(agent) == "cline" {
		if err := validateClineSandbox(agent, runtime, agent.Config.SandboxJob(m.sandboxConfig), m.project.TaskMCPURL); err != nil {
			return "", err
		}
	}
	return runtime, nil
}

// errSandboxAtCapacity is returned when a kick would exceed
// agent_sandbox.max_concurrent. Callers queue the kick instead of failing it.
var errSandboxAtCapacity = errors.New("sandbox concurrency cap reached")

// sandboxAtCapacityLocked reports whether another workspace would exceed the
// configured cap. Caller holds m.mu.
func (m *Manager) sandboxAtCapacityLocked() bool {
	limit := m.sandboxConfig.SandboxMaxConcurrent()
	return limit > 0 && m.sandboxActive >= limit
}

func (m *Manager) startSandboxKickLocked(agent *AgentProcess, message, source string) error {
	runtime, err := m.validateSandboxKickLocked(agent)
	if err != nil {
		return err
	}
	repo := m.project.PrimaryRepo()
	if m.sandboxAtCapacityLocked() {
		return errSandboxAtCapacity
	}
	// The venv cache only helps (and must only be linked) on runtimes whose
	// launcher can mount it at the same absolute path inside the sandbox.
	venvEnabled, venvDir, _, _ := m.sandboxConfig.SandboxVenvCache()
	cacheDir := ""
	switch runtime {
	case config.SandboxRuntimePodman, config.SandboxRuntimeJob:
		if venvEnabled {
			cacheDir = sandbox.VenvCacheRoot(venvDir, m.workDir)
			if err := config.ValidateVenvCacheDir(cacheDir); err != nil {
				return err
			}
			// The data janitor can only evict entries under its data root.
			if rel, err := filepath.Rel(filepath.Dir(filepath.Clean(m.workDir)), cacheDir); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("agent_sandbox.venv_cache.dir %q must be under the hive data root so the janitor can evict it", cacheDir)
			}
		}
		if runtime == config.SandboxRuntimeJob && cacheDir != "" {
			// The Job can only see the cache if it lives on the workspace
			// claim. If it does not, do not create a link that cannot resolve.
			if _, ok := venvCacheVolume(agent.Config.SandboxJob(m.sandboxConfig), cacheDir); !ok {
				m.logger.Warn("sandbox venv cache is not on the Job workspace claim; the kick will build its own .venv",
					"name", agent.Name, "cache", cacheDir, "claim", agent.Config.SandboxJob(m.sandboxConfig).WorkspaceClaim)
				cacheDir = ""
			}
		}
	}
	launcher := m.sandboxLauncher
	switch runtime {
	case config.SandboxRuntimeJob:
		launcher = m.jobLauncherLocked(agent.Config.SandboxJob(m.sandboxConfig), time.Duration(agent.Config.EffectiveSandboxTimeoutS(m.sandboxConfig))*time.Second, cacheDir)
	case config.SandboxRuntimeOpenShell:
		launcher = m.openshellLauncherLocked(agent.Config.SandboxOpenShell(m.sandboxConfig))
	case config.SandboxRuntimeSubstrate:
		launcher = m.substrateLauncherLocked(agent.Config.SandboxSubstrate(m.sandboxConfig))
	}
	// Resolve the forge before anything about the kick is recorded: a repo
	// on a forge hive cannot clone from or push to is refused, never cloned
	// from github.com under the same name.
	forgeRemote, onForge, err := m.sandboxForgeRemoteLocked(m.project.Org + "/" + repo)
	if err != nil {
		return err
	}
	m.prepareJobKickLocked(launcher, agent, runtime)
	now := time.Now()
	agent.State = StateRunning
	agent.sandboxKickActive = true
	agent.StartedAt = &now
	// Each sandbox kick is a launch: the generation lets the run goroutine
	// detect that a later kick or restart superseded it (manager_kick.go uses
	// the same token for stale startup kicks).
	agent.launchGen++
	gen := agent.launchGen
	agent.LastKick = &now
	agent.LastKickMessage = message
	agent.LastKickSource = source
	agent.KickRefused = false
	agent.KickRefusalReason = ""
	agent.LastError = ""
	agent.LaunchedMode = m.agentMode(agent)
	agent.HasLaunched = true
	snippet := truncateStr(message, 120)
	if len(agent.KickHistory) >= kickHistoryCapacity {
		agent.KickHistory = agent.KickHistory[1:]
	}
	record := KickRecord{Timestamp: now, Agent: agent.Name, Snippet: snippet}
	if source != "" {
		record.Source = source
	}
	agent.KickHistory = append(agent.KickHistory, record)
	if agent.OutputBuffer != nil {
		agent.OutputBuffer.Write("sandbox kick started (runtime=" + runtime + ")")
	}
	m.recordPrompt(agent.Name, source, message)
	m.logger.Info("audit: sandbox agent kicked", "name", agent.Name, "repo", repo, "runtime", runtime)

	spec := SandboxKickSpec{
		Agent: agent.Name,
		AgentConfig: configSnapshot{
			Backend:         effectiveBackend(agent),
			Model:           agent.Config.Model,
			LaunchCmd:       agent.Config.LaunchCmd,
			ReasoningEffort: agent.Config.ReasoningEffort,
		},
		Message:       message,
		Org:           m.project.Org,
		Repo:          repo,
		WorkspaceDir:  m.sandboxWorkspaceDirLocked(),
		Image:         agent.Config.SandboxImage(m.sandboxConfig),
		Runtime:       runtime,
		EnvAllowlist:  agent.Config.SandboxEnvAllowlist(m.sandboxConfig),
		NetworkMode:   agent.Config.SandboxNetworkMode(m.sandboxConfig),
		PidsLimit:     m.sandboxConfig.PidsLimit,
		Timeout:       time.Duration(agent.Config.EffectiveSandboxTimeoutS(m.sandboxConfig)) * time.Second,
		PublishVerify: agent.Config.SandboxPublishVerify(m.sandboxConfig),
		VerifyTimeout: time.Duration(agent.Config.SandboxPublishVerifyTimeoutS(m.sandboxConfig)) * time.Second,
		// Every sandbox kick gets a review spool (hivecommons/hive#14986);
		// whether the agent may post through it is the relay's decision.
		ReviewSpoolDir: crux.SandboxReviewSpoolsDir(m.workDir),
		// A review kick names its PR(s) in its hive-written header; the
		// sandbox gets them checked out (hivecommons/hive#18513).
		ReviewPRs: reviewTargetsFromKickMessage(message, m.project.Org+"/"+repo),
		// The hardware the Job requests and the setup step it runs, read
		// from config only (hivecommons/hive#19549, #19574).
		Environment: sandboxEnvironmentForLauncher(launcher, runtime, agent.Config.SandboxJob(m.sandboxConfig), agent.Config.SandboxPreflight(m.sandboxConfig)).
			withSetup(launcher, agent.Config.SandboxSetup(m.sandboxConfig)),
		SetupConfigured: agent.Config.SandboxSetup(m.sandboxConfig).Enabled(),
		// Cleanup is driven by the kick's end: a success is torn down at
		// once, a failure is left for the sweep's debugging window.
		TeardownOnSuccess: true,
		VenvCacheDir:      cacheDir,
	}
	if m.project.AppAuthoredPRs {
		spec.appBotUserID = m.project.AppBotUserID
		spec.appBotLogin = m.project.AppBotLogin
	}
	if spec.AgentConfig.Backend == "cline" {
		spec.AgentConfig.Model = agent.effectiveModel()
	}
	spec.InferenceRouted = m.routeSandboxInferenceLocked(agent, runtime)
	if runtime == config.SandboxRuntimeJob {
		spec.ClaudeContextEnv = m.claudeContextEnv(agent, effectiveBackend(agent), agent.effectiveModel())
	}
	// The verify list comes from config only. A kick message is not a trusted
	// source for commands: by the time it reaches the manager it carries
	// text from issue and PR titles, knowledge facts and delegated prompts,
	// so a directive found in it is reported and ignored rather than run.
	if cmds, ok := parsePublishVerifyDirective(message); ok {
		m.logger.Warn("sandbox kick message carries a hive:publish.verify directive; ignored — publish.verify commands are read from sandbox.publish.verify config only",
			"name", agent.Name, "commands", len(cmds))
	}
	runCtx, cancel := context.WithCancel(context.Background())
	agent.cancel = cancel
	runner := m.sandboxRunner
	mutationBoundary := m.sandboxMutation
	tier := TokenTierForRole(m.agentMode(agent), agent.Config.Role)
	cloneMinter := m.tieredSandboxMinterLocked(tier)
	// ghPRClient is the hive's GitHub client, which opens, reads and targets
	// PRs. It only knows github.com, so a repo on another forge gets none:
	// the kick pushes its branch there and opens no PR until a forge PR
	// client is wired (#19494).
	ghPRClient := m.sandboxPRClient
	if onForge {
		// The GitHub App minter must never be used for another forge: its
		// token would be sent to that forge's host.
		spec.ForgeBaseURL = forgeRemote.BaseURL
		cloneMinter = pushbroker.WithTier(forgeRemote.Minter, tier)
		ghPRClient = nil
		m.logger.Info("sandbox kick on a non-GitHub forge: the branch is pushed there, and no PR is opened through the GitHub client", "name", agent.Name, "forge", forgeRemote.BaseURL)
	}
	var pushMinter pushbroker.TokenMinter
	var prClient PRCreator
	pushEnabled := false
	// Review-only kicks never get the push broker or the PR client.
	if m.agentMode(agent).CanPush() && m.project.PRsAllowed && !spec.reviewOnly() {
		pushMinter = cloneMinter
		prClient = ghPRClient
		pushEnabled = true
	}
	// The PR reader is the hive's GitHub client when it offers one; it is
	// read-only and needed whether or not the kick may push.
	var prReader crux.PRReviewContextReader
	if spec.reviewOnly() {
		prReader, _ = ghPRClient.(crux.PRReviewContextReader)
	}
	// A fix kick that names one of the agent's PRs adds its commits to that
	// PR (hivecommons/hive#18574). Only a kick that may push, through a PR
	// client that can read the target, gets one: without the reader the
	// executor could not check the PR is the agent's own, so the kick opens
	// a new PR as before.
	var targetReader crux.PRPushTargetReader
	if pushEnabled {
		if n, source := sandboxTargetPRFromKickMessage(message, m.project.Org+"/"+repo); n > 0 {
			if r, ok := ghPRClient.(crux.PRPushTargetReader); ok {
				spec.TargetPR, spec.TargetPRSource, targetReader = n, source, r
			} else {
				m.logger.Warn("sandbox kick names an existing PR but the PR client cannot read PR targets; the kick opens a new PR instead",
					"name", agent.Name, "pr", n, "source", source)
			}
		}
	}
	// Per-repo open-PRs mode: a kick that would open a NEW PR in a repo the
	// host refuses runs without push or PR client, so no branch is pushed
	// that cannot become a PR. A push to an existing PR opens nothing and
	// is left alone.
	if pushEnabled && spec.TargetPR == 0 && m.project.RepoPRRefusal != nil {
		if reason := m.project.RepoPRRefusal(agent.Name, m.project.Org+"/"+repo, message); reason != "" {
			pushMinter, prClient, pushEnabled = nil, nil, false
			m.logger.Info("sandbox kick runs without push: the repo's open-PRs mode refuses a new PR", "name", agent.Name, "repo", repo, "reason", reason)
			m.auditSandbox(agent.Name, crux.AuditActionAgentWriteRefused, "repo="+m.project.Org+"/"+repo+", op=open_pr, gate=open-prs, via=sandbox, outcome=refused, reason="+reason)
		}
	}
	if runtime == config.SandboxRuntimeSubstrate {
		// Phase 3 (#17933) is a per-agent opt-in; anything missing falls
		// back to phase 2, where hive pushes after the kick.
		var why string
		spec.SubstrateBroker, why = substrateBrokerFor(agent.Config.SandboxSubstrate(m.sandboxConfig))
		if why != "" {
			m.logger.Warn("substrate broker not used for this kick", "name", agent.Name, "reason", why)
		}
	}
	m.sandboxActive++
	go m.runSandboxKick(runCtx, agent, gen, runtime, spec, launcher, runner, cloneMinter, pushMinter, pushEnabled, prClient, prReader, targetReader, mutationBoundary)
	return nil
}

func (m *Manager) sandboxWorkspaceDirLocked() string {
	return sandbox.WorkspaceRoot(m.sandboxConfig.WorkspaceDir, m.workDir)
}

func (m *Manager) tieredSandboxMinterLocked(tier agentmode.TokenTier) pushbroker.TokenMinter {
	return pushbroker.WithTier(m.sandboxGit.pushMinter, tier)
}

func (m *Manager) runSandboxKick(ctx context.Context, agent *AgentProcess, gen int, runtime string, spec SandboxKickSpec, launcher sandbox.Launcher, runner sandboxCommandRunner, cloneMinter, minter pushbroker.TokenMinter, pushEnabled bool, prClient PRCreator, prReader crux.PRReviewContextReader, targetReader crux.PRPushTargetReader, mutationBoundary effects.Boundary) {
	name := agent.Name
	started := time.Now()
	var accepted atomic.Bool
	exec := &SandboxExecutor{
		Launcher:       launcher,
		Runner:         runner,
		CloneMinter:    cloneMinter,
		Minter:         minter,
		PushEnabled:    pushEnabled,
		PRClient:       prClient,
		PRReader:       prReader,
		PRTargetReader: targetReader,
		Mutation:       mutationBoundary,
		Logger:         m.logger,
		onStarted: func() {
			accepted.Store(true)
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.agents[name] == agent && agent.launchGen == gen {
				agent.ConsecutiveKickFailures = 0
				agent.LastKickError = ""
				m.notifyKickObserver(name, KickObserverEventDelivered, agent.LastKickSource)
			}
		},
	}
	if in := m.sandboxReadRelay.cur.Load(); in != nil {
		exec.GitHubReadRelay = in.relay
		exec.GitHubReadRelayNoProxy = in.noProxy
	}
	exec.InferenceRelay = m.sandboxInferenceRelayLoad()
	res, err := exec.Run(ctx, spec)
	ended := time.Now()
	// The run record is written to disk after m.mu is released (defers run
	// LIFO), so a slow volume never stalls every status reader.
	var pending *SandboxRunHistoryEntry
	var persist func(string, SandboxRunHistoryEntry) error
	var logArchive *sandboxKickLogArchive
	workDir := ""
	defer func() {
		// The log first: it is what an operator opens to understand the run
		// record, and the record names it by id.
		if perr := m.writeSandboxKickLog(name, logArchive); perr != nil {
			m.logger.Warn("sandbox kick log not archived", "name", name, "error", perr)
		}
		if pending == nil {
			return
		}
		if perr := persist(workDir, *pending); perr != nil {
			m.logger.Warn("sandbox run record not persisted", "name", name, "error", perr)
		}
	}()
	m.mu.Lock()
	defer m.mu.Unlock()
	// A sandbox workspace is gone (or no longer being created) once this
	// goroutine ends, whether it succeeded or not. The queue pump polls this
	// count before starting a waiting kick (#21499).
	if m.sandboxActive > 0 {
		m.sandboxActive--
	}
	current, ok := m.agents[name]
	if !ok || current != agent || agent.launchGen != gen {
		return
	}
	if err != nil && !accepted.Load() {
		recordKickFailureLocked(agent, err)
	}
	agent.cancel = nil
	kickSource := agent.LastKickSource
	agent.sandboxKickActive = false
	// Capture the live phase before clearing it: a run whose deadline fired
	// while its Job was still waiting for a node must say "scheduling", not
	// "running agent" (the executor cannot see kubejob's placement events).
	livePhase := sandboxPhaseOf(agent)
	clearSandboxPhase(agent)
	// The run record is what a sandboxed agent's health and activity derive
	// from: there is no session to probe between kicks. Recorded on every
	// outcome but an operator cancel, and persisted so a pod roll does not
	// turn yesterday's successful run into "never ran".
	if err == nil || !agent.sandboxResumeAfterCancel {
		if res.TimedOut && livePhase != nil && livePhase.Phase == sandbox.FailReasonWaitingForNode {
			res.TimeoutPhase = "scheduling (waiting for a node: " + truncateStr(livePhase.Detail, SandboxTimeoutPhaseDetailMax) + ")"
		}
		timeoutS := int(spec.Timeout / time.Second)
		run := buildSandboxRun(runtime, name, spec.Org+"/"+spec.Repo, timeoutS, started, ended, res, err)
		logArchive = m.prepareSandboxKickLogLocked(agent, runtime, started, res, err)
		if logArchive != nil {
			run.LogID = logArchive.id
		}
		agent.SandboxLastRun = &run
		agent.KickOutcome = KickOutcome{Kind: KickOutcomeEnded, At: ended, KickAt: started}
		if agent.LastKick != nil {
			agent.KickOutcome.KickAt = *agent.LastKick
		}
		// A sandbox run's end is its turn's end: complete a queued kick
		// riding on it (#18285).
		m.kickQueue.turnEnded(name, agent.KickOutcome, ended)
		entry := SandboxRunHistoryEntry{Agent: name, Backend: effectiveBackend(agent), Model: agent.Config.Model, Run: run}
		pending = &entry
		workDir = m.workDir
		persist = m.sandboxRunPersister
		if persist == nil {
			persist = persistSandboxRun
		}
	}
	if err != nil {
		if agent.sandboxResumeAfterCancel {
			agent.sandboxResumeAfterCancel = false
			agent.State = StateIdle
			agent.LastError = ""
			if agent.OutputBuffer != nil {
				agent.OutputBuffer.Write("sandbox kick cancelled during resume")
			}
			m.auditSandbox(name, "sandbox_cancelled", "sandbox kick cancelled while resuming")
			m.notifyKickObserver(agent.Name, KickObserverEventArchived, kickObserverArchiveDetail("sandbox-cancelled", kickSource))
			return
		}
		if m.sandboxInfraFailureLocked(agent, name, res, err) {
			return
		}
		if agent.Paused || agent.State == StatePaused {
			agent.State = StatePaused
		} else if agent.State != StateStopped {
			agent.State = StateFailed
		}
		agent.LastError = err.Error()
		if agent.OutputBuffer != nil {
			agent.OutputBuffer.Write("sandbox kick failed: " + err.Error())
		}
		if errors.Is(err, ErrSandboxRunReportedFailure) {
			m.auditSandbox(name, "sandbox_pr_withheld", fmt.Sprintf("workspace=%s commits=%d branch=%s reason=%s", res.Workspace, res.CommitCount, res.Branch, res.PRWithheld))
		}
		if errors.Is(err, ErrSandboxTargetPRRefused) {
			m.auditSandbox(name, "sandbox_target_pr_refused", fmt.Sprintf("repo=%s/%s, number=%d, source=%s, commits=%d, reason=%s", spec.Org, spec.Repo, spec.TargetPR, spec.TargetPRSource, res.CommitCount, err.Error()))
		}
		if res.TimedOut {
			// A timeout is its own signal, not a generic failure: the audit
			// line names the phase, the last activity and the log an operator
			// opens, and the manager-side hint also files one deduped work
			// item per agent+repo series (cmd/hive's audit callback).
			hint := ""
			if agent.SandboxLastRun != nil {
				hint = agent.SandboxLastRun.TimeoutHint
			}
			if hint != "" {
				agent.LastError = hint
			}
			detail := fmt.Sprintf("repo=%s/%s phase=%s elapsed=%s", spec.Org, spec.Repo, res.TimeoutPhase, ended.Sub(started).Round(time.Second))
			if res.LastAction != "" {
				detail += " last_action=" + res.LastAction
			}
			if logArchive != nil {
				detail += " log=" + logArchive.id
			}
			if hint != "" {
				detail += " hint=" + hint
			}
			m.auditSandbox(name, auditSandboxTimeout, detail)
		}
		m.auditSandbox(name, "sandbox_failed", err.Error())
		if res.Broker != nil && res.Broker.Error != "" {
			m.auditSandbox(name, "sandbox_broker_rejected", res.Broker.Error)
		}
		m.notifyKickObserver(agent.Name, KickObserverEventArchived, kickObserverArchiveDetail("sandbox-failed", kickSource))
		return
	}
	agent.sandboxResumeAfterCancel = false
	if agent.Paused || agent.State == StatePaused {
		agent.State = StatePaused
	} else if agent.State != StateStopped {
		agent.State = StateIdle
	}
	agent.LastError = ""
	if agent.OutputBuffer != nil {
		msg := fmt.Sprintf("sandbox kick complete: commits=%d", res.CommitCount)
		if res.PR != nil && res.PR.URL != "" {
			msg += " pr=" + res.PR.URL
		}
		agent.OutputBuffer.Write(msg)
	}
	detail := fmt.Sprintf("workspace=%s commits=%d branch=%s", res.Workspace, res.CommitCount, res.Branch)
	if res.Sandbox.Node != "" {
		detail += " node=" + res.Sandbox.Node
	}
	if res.PR != nil && res.PR.URL != "" {
		detail += " pr=" + res.PR.URL
	}
	if res.TargetPR > 0 {
		detail += fmt.Sprintf(" target_pr=%d", res.TargetPR)
	}
	m.auditSandbox(name, "sandbox_complete", detail)
	m.creditSandboxPR(name, spec, res, effectiveBackend(agent), agent.Config.Model)
	m.notifyKickObserver(agent.Name, KickObserverEventArchived, kickObserverArchiveDetail("sandbox-complete", kickSource))
}

// creditSandboxPR records the agent_pr_created entry for a PR the kick
// opened when the PR client did not record it itself (a client without
// crux.AgentPRCreator, such as the sidecar's callback adapter). The detail
// carries the repo=/number= pairs every governor resolver parses, so the PR
// routes back to this agent (hivecommons/hive#18575). A push to an existing
// PR opened nothing and records nothing: that PR's credit already exists.
func (m *Manager) creditSandboxPR(name string, spec SandboxKickSpec, res SandboxKickResult, backend, model string) {
	if res.PR == nil || res.PR.Number <= 0 || res.PRAttributed || res.TargetPR > 0 {
		return
	}
	pairs := []string{
		"repo=" + spec.Org + "/" + spec.Repo,
		"number=" + strconv.Itoa(res.PR.Number),
		"author=" + res.PR.Author,
		"url=" + res.PR.URL,
		"reused=" + strconv.FormatBool(res.PR.AlreadyExisted),
		"head=" + res.Branch,
		"via=sandbox",
		"agent=" + name,
	}
	if backend != "" {
		pairs = append(pairs, "backend="+backend)
	}
	if model != "" {
		pairs = append(pairs, "model="+model)
	}
	m.auditSandbox(name, crux.AuditActionAgentPRCreated, strings.Join(pairs, ", "))
}

func (m *Manager) auditSandbox(agent, action, detail string) {
	if fn := m.sandboxAuditCallback.Load(); fn != nil && *fn != nil {
		(*fn)(agent, action, detail)
	}
}

func (m *Manager) setSandboxJobLauncherFactoryForTest(f func(config.SandboxJobConfig) sandbox.Launcher) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sandboxJobLauncherFactory = f
}

// jobLauncherLocked returns the launcher for a sandbox.runtime: job kick:
// the injected factory's, or a real in-cluster kubejob.Launcher.
func (m *Manager) jobLauncherLocked(job config.SandboxJobConfig, kickTimeout time.Duration, venvCacheDir string) sandbox.Launcher {
	if m.sandboxJobLauncherFactory != nil {
		return m.sandboxJobLauncherFactory(job)
	}
	return &kubejob.Launcher{Options: jobOptionsForKick(job, kickTimeout, venvCacheDir)}
}

// jobOptionsForKick is JobOptionsFromConfig plus the Job's
// activeDeadlineSeconds, derived from the kick timeout, so a Job that sits
// Pending or Unschedulable after hive lost track of it fails on its own
// instead of waiting forever (hivecommons/hive#18525).
func jobOptionsForKick(job config.SandboxJobConfig, kickTimeout time.Duration, venvCacheDir string) kubejob.Options {
	opts := JobOptionsFromConfig(job)
	opts.ActiveDeadlineSeconds = kubejob.ActiveDeadlineSeconds(kickTimeout)
	if v, ok := venvCacheVolume(job, venvCacheDir); ok {
		opts.ExtraVolumes = append(opts.ExtraVolumes, v)
	}
	return opts
}

// venvCacheVolume mounts the shared venv cache at the same absolute path
// inside the Job, as a subtree of the workspace claim, so a workspace's .venv
// symlink resolves without exposing the rest of /data (#21499).
func venvCacheVolume(job config.SandboxJobConfig, cacheDir string) (kubejob.VolumeMount, bool) {
	if strings.TrimSpace(cacheDir) == "" || job.CopiesWorkspace() || strings.TrimSpace(job.WorkspaceClaim) == "" {
		return kubejob.VolumeMount{}, false
	}
	claimMount := strings.TrimSpace(job.WorkspaceClaimMount)
	if claimMount == "" {
		claimMount = kubejob.DefaultWorkspaceClaimMount
	}
	rel, err := filepath.Rel(filepath.Clean(claimMount), filepath.Clean(cacheDir))
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		// The cache is not on the workspace claim; the Job cannot see it. The
		// caller still links .venv only when the cache is mountable, so this
		// is a config error surfaced as a warning, not a broken link.
		return kubejob.VolumeMount{}, false
	}
	return kubejob.VolumeMount{
		Name:      "hive-venv-cache",
		Claim:     job.WorkspaceClaim,
		MountPath: filepath.Clean(cacheDir),
		SubPath:   filepath.ToSlash(rel),
	}, true
}

func (m *Manager) setSandboxOpenShellLauncherFactoryForTest(f func(config.SandboxOpenShellConfig) sandbox.Launcher) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sandboxOpenShellLauncherFactory = f
}

// openshellLauncherLocked returns the launcher for a sandbox.runtime:
// openshell kick: the injected factory's, or a real gateway-backed
// sandbox.OpenShellLauncher (ADR-0026).
func (m *Manager) openshellLauncherLocked(cfg config.SandboxOpenShellConfig) sandbox.Launcher {
	if m.sandboxOpenShellLauncherFactory != nil {
		return m.sandboxOpenShellLauncherFactory(cfg)
	}
	return &sandbox.OpenShellLauncher{Options: OpenShellOptionsFromConfig(cfg)}
}

// OpenShellOptionsFromConfig converts the operator's openshell block into
// the launcher's options. The gateway token is read from the environment
// variable the block names, so the token itself never sits in hive.yaml.
func OpenShellOptionsFromConfig(cfg config.SandboxOpenShellConfig) sandbox.OpenShellOptions {
	opts := sandbox.OpenShellOptions{
		GatewayURL:          cfg.GatewayURL,
		Workspace:           cfg.Namespace,
		PolicyProfile:       cfg.PolicyProfile,
		InsecureTLS:         cfg.InsecureTLS,
		Timeout:             time.Duration(cfg.TimeoutS) * time.Second,
		WorkspaceClaim:      cfg.WorkspaceClaim,
		WorkspaceClaimMount: cfg.WorkspaceClaimMount,
		AllowHosts:          append([]string(nil), cfg.AllowHosts...),
		Binaries:            append([]string(nil), cfg.Binaries...),
		RuntimeClassName:    cfg.RuntimeClassName,
		NodeSelector:        cfg.NodeSelector,
	}
	if env := strings.TrimSpace(cfg.TokenEnv); env != "" {
		opts.Token = os.Getenv(env)
	}
	for _, t := range cfg.Tolerations {
		opts.Tolerations = append(opts.Tolerations, sandbox.OpenShellToleration{Key: t.Key, Operator: t.Operator, Value: t.Value, Effect: t.Effect})
	}
	return opts
}

// JobOptionsFromConfig converts the operator's job block into the launcher's
// options. The config package deliberately owns its own types so it does not
// import the launcher; this is the one place the two shapes meet.
func JobOptionsFromConfig(job config.SandboxJobConfig) kubejob.Options {
	opts := kubejob.Options{
		WorkspaceClaim:      job.WorkspaceClaim,
		WorkspaceClaimMount: job.WorkspaceClaimMount,
		WorkspaceTransport:  job.WorkspaceTransport,
		WorkspaceSizeLimit:  job.WorkspaceSizeLimit,
		NodeSelector:        job.NodeSelector,
		Affinity:            job.Affinity,
		ServiceAccount:      job.ServiceAccount,
		SchedulerName:       job.SchedulerName,
		RuntimeClassName:    job.EffectiveRuntimeClassName(os.Getenv),
		PodLabels:           job.PodLabels,
		PodAnnotations:      job.PodAnnotations,
		EnvFromSecrets:      append([]string(nil), job.EnvFromSecrets...),
		ImagePullSecrets:    append([]string(nil), job.ImagePullSecrets...),
		TTLSeconds:          job.TTLSeconds,
		ScheduleTimeout:     time.Duration(job.ScheduleTimeoutS) * time.Second,
		RelayImage:          job.RelayImage,
		RelayRunAsUser:      job.RelayRunAsUser,
		Resources: kubejob.Resources{
			Limits:   job.Resources.Limits,
			Requests: job.Resources.Requests,
		},
	}
	for _, t := range job.Tolerations {
		opts.Tolerations = append(opts.Tolerations, kubejob.Toleration{Key: t.Key, Operator: t.Operator, Value: t.Value, Effect: t.Effect})
	}
	for _, v := range job.Volumes {
		opts.ExtraVolumes = append(opts.ExtraVolumes, kubejob.VolumeMount{Name: v.Name, Claim: v.Claim, MountPath: v.MountPath, ReadOnly: v.ReadOnly})
	}
	return opts
}

func (m *Manager) SetSandboxMutationBoundary(boundary effects.Boundary) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sandboxMutation = boundary
}

// SandboxAuditForTest fires the sandbox audit callback exactly as a sandbox
// outcome would, so the callback's wiring can be asserted from cmd/hive.
func (m *Manager) SandboxAuditForTest(agent, action, detail string) {
	m.auditSandbox(agent, action, detail)
}
