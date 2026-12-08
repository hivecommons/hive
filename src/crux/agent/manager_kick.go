package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/logscrub"
	"go.opentelemetry.io/otel/attribute"
)

// noActionWatch is the no-action watchdog's per-kick baseline, embedded in
// AgentProcess and kept here so manager.go stays under the crux file-size
// ratchet. Guarded by m.mu like the rest of AgentProcess.
type noActionWatch struct {
	lastInferKickMarks  int       // tool-marker count after lastInferKickAnchor just after kick delivery
	lastInferKickAnchor string    // scrollback lines just above the screen at kick delivery; markers are counted only after them (#20214)
	lastInferKickBusyAt time.Time // last time a governor pass saw the kicked turn still working (#20214)
}

// SetRecordPromptCallback wires a function that persists a delivered kick
// prompt (agent, trigger, full text). Safe to call at any time; a nil fn
// clears it. Never takes m.mu — see recordPromptCallback.
func (m *Manager) SetRecordPromptCallback(fn func(agent, trigger, prompt string)) {
	if fn == nil {
		m.recordPromptCallback.Store(nil)
		return
	}
	m.recordPromptCallback.Store(&fn)
}

// recordPrompt fires the record-prompt callback if one is wired. Safe to call
// with m.mu held.
func (m *Manager) recordPrompt(agent, trigger, prompt string) {
	if fn := m.recordPromptCallback.Load(); fn != nil && *fn != nil {
		(*fn)(agent, trigger, prompt)
	}
}

// SetExplainModeDefaultResolver injects the resolver for the hive-wide default
// explain mode. Called from main.go with a closure over the live config, so a
// default changed from the dashboard applies to the next kick without a
// restart. A nil fn clears it, restoring the env-only fallback.
func (m *Manager) SetExplainModeDefaultResolver(fn func() string) {
	// Atomic store — no m.mu — so explainModeDefault can be read lock-free from
	// the kick and launch paths (see explainModeDefaultResolver docs).
	if fn == nil {
		m.explainModeDefaultResolver.Store(nil)
		return
	}
	m.explainModeDefaultResolver.Store(&fn)
}

// explainModeDefault returns the hive-wide default explain mode, or "" when no
// resolver was injected. Safe to call while holding m.mu.
func (m *Manager) explainModeDefault() string {
	fnp := m.explainModeDefaultResolver.Load()
	if fnp == nil || *fnp == nil {
		return ""
	}
	return (*fnp)()
}

// notRunningReason explains WHY an agent is not in StateRunning, in terms an
// operator can act on.
//
// The old wording — "agent <name> not running" — came from this same
// State != StateRunning check and conflated three unrelated situations: an
// agent the operator deliberately paused, one that failed to launch, and one
// that was stopped or never started. During a live incident it read as a
// launch failure on agents that were paused exactly as intended, and sent the
// investigation after a tmux problem that did not exist. Naming the state, and
// the pause trigger where there is one, is the whole fix.
//
// Caller holds m.mu.
func notRunningReason(agent *AgentProcess) string {
	switch {
	case agent.Paused || agent.State == StatePaused:
		reason := "it is paused"
		if t := strings.TrimSpace(agent.PausedTrigger); t != "" {
			reason += " (by " + t + ")"
		}
		if r := strings.TrimSpace(agent.PausedReason); r != "" {
			reason += ": " + r
		}
		return reason
	case agent.State == StateFailed:
		if desc := startBlockedDescription(agent); desc != "" {
			return "it is blocked after repeated failed starts: " + desc
		}
		reason := "it failed to start"
		if e := strings.TrimSpace(agent.LastError); e != "" {
			reason += ": " + e
		}
		return reason
	case agent.State == StateStopped:
		return "it is stopped"
	case agent.State == StateIdle:
		return "it has not been started yet"
	default:
		return "it is in state " + string(agent.State)
	}
}

// GovernorCadenceKickSource is the source the governor eval loop passes for
// its cadence kicks. It matches the "governor-eval" trigger the dispatcher
// already audits. Only kicks carrying it may be superseded by a queued
// mention: the governor re-sends a cadence kick on its next tick, whereas any
// other caller's message is one-shot (#12982).
const GovernorCadenceKickSource = crux.GovernorCadenceKickSource

func (m *Manager) SendKick(name string, message string) error {
	return m.SendKickWithSource(name, message, "")
}

// sendKick is SendKick with the delivery trigger spelled out; the trigger is
// what the audit log, prompt history and the canary-retry bookkeeping see.
func (m *Manager) sendKick(name, message, trigger string) error {
	return m.SendKickWithSource(name, message, trigger)
}

func (m *Manager) SendKickWithSource(name string, message string, source string) (err error) {
	// Agent-kick span. No-op with zero export cost when tracing is disabled
	// (the default). SendKick has no context parameter, so this span roots at
	// Background; it still captures the kick leg of the governor→agent
	// lifecycle. Ended before delivery bookkeeping via defer.
	_, span := m.startSpan(context.Background(), "agent.send_kick")
	defer span.End()

	// Kick duration/outcome metrics; role stays kickRoleUnknown until the
	// name resolves to a configured agent (kick_metrics.go).
	start, role := time.Now(), kickRoleUnknown
	defer func() { recordKick(role, start, err) }()

	m.mu.Lock()
	defer m.mu.Unlock()

	agent, ok := m.agents[name]
	if !ok {
		return fmt.Errorf("agent %s not found", name)
	}
	// Preserve the identity across unlocked waits: a removed/replaced agent
	// must not receive a stale attempt's failure.
	kickAgent := agent
	defer func() {
		if m.agents[name] == kickAgent {
			recordKickFailureLocked(kickAgent, err)
		}
	}()
	role = name
	span.SetAttributes(attribute.String("agent.name", role))

	trigger := "send-kick"
	if strings.TrimSpace(source) != "" {
		trigger = strings.TrimSpace(source)
	}

	if m.agentSandboxEnabledLocked(agent) {
		err := m.startSandboxKickLocked(agent, message, trigger)
		if errors.Is(err, errSandboxAtCapacity) {
			// At the hive-wide workspace cap: queue rather than let /data
			// accumulate another sandbox tree (#21499). The queue pump starts
			// this kick when a slot frees.
			_, qerr := m.enqueueKickLocked(agent.Name, "", message)
			return qerr
		}
		return err
	}

	if agent.State != StateRunning {
		if m.sharedPool != nil && agent.State == StateStopped && !agent.Paused && !agent.OperatorStopped {
			// Re-lock before every return: the deferred Unlock above must
			// always pair with a held mutex.
			m.mu.Unlock()
			err := m.Start(context.Background(), name)
			m.mu.Lock()
			if err != nil {
				return fmt.Errorf("auto-start stopped agent for kick: %w", err)
			}
			agent, ok = m.agents[name]
			if !ok || agent.State != StateRunning {
				return fmt.Errorf("agent %s failed to enter running state", name)
			}
		} else if m.deferStartupKickLocked(agent, message, trigger) {
			return nil
		} else {
			return fmt.Errorf("agent %s cannot be kicked: %s", name, notRunningReason(agent))
		}
	}
	if m.deferStartupKickLocked(agent, message, trigger) {
		return nil
	}
	if remaining := m.providerErrorBackoffRemainingLocked(agent, time.Now()); remaining > 0 {
		return fmt.Errorf("agent %s blocked: inference (%s): %s; next provider probe in %v",
			name, agent.ProviderErrorClass, agent.ProviderErrorLine, remaining.Round(time.Second))
	}
	if err := m.restartKickHoldErrLocked(agent, time.Now()); err != nil {
		return err
	}

	if !m.tmuxSessionExistsForAgent(agent) {
		return fmt.Errorf("tmux session %s not found", agent.tmuxSession)
	}

	// Detect a crashed CLI (bare shell) or a CLI stuck on a consent screen
	// and restart before sending the kick. A consent pane contains "❯" so it
	// passes the marker check, but a kick typed into it is consumed by the
	// menu — or by bash once the default "No, exit" selection exits the CLI
	// (observed live: "-bash: NEVER: command not found").
	// A Claude permission dialog is a blocking prompt too, but a restart
	// relaunches into the same dialog; the prompt wait below answers it in
	// place (or names it in the error) instead.
	pane := m.captureVisiblePaneForAgent(agent)
	if (!paneHasCLIMarker(pane) || paneShowsConsentScreen(pane)) && !paneShowsClaudePermissionDialog(pane) {
		consentScreen := paneShowsConsentScreen(pane)
		m.mu.Unlock()
		// Answer the bypass consent screen in place: a restart relaunches
		// into the same screen and the kick never lands (#14307).
		if !consentScreen || !m.acceptBypassConsentForKick(agent, pane) {
			m.logger.Warn("agent CLI crashed or stuck on consent screen, restarting before kick",
				"name", name, "consent_screen", consentScreen)
			if err := m.restartForKick(context.Background(), name); err != nil {
				m.mu.Lock()
				return fmt.Errorf("failed to restart crashed agent %s: %w", name, err)
			}
			if !m.waitForCLIReadyForAgent(agent) {
				m.mu.Lock()
				return fmt.Errorf("agent %s CLI did not become ready after restart", name)
			}
		}
		m.mu.Lock()
		agent, ok = m.agents[name]
		if !ok {
			return fmt.Errorf("agent %s disappeared after restart", name)
		}
	}

	// Pin the delivery to the current session (#7363) — see deliverKickAsync
	// for the full rationale. Captured after this kick's own recovery restart
	// so that restart does not cancel the kick it was made for.
	epoch := agent.kickEpoch

	// Wait for the input prompt (❯) before sending — the CLI may be
	// showing a trust prompt or still initializing even though
	// tmuxPaneHasCLI matched a broad marker like "Copilot".
	m.mu.Unlock()
	if ready, reason := m.waitForInputPromptForAgentReason(agent, m.kickEpochChangedFn(agent, epoch)); !ready {
		m.mu.Lock()
		if agent.kickEpoch != epoch {
			return fmt.Errorf("%w: agent %s restarted while the kick was waiting for its input prompt", errKickCancelledByRestart, name)
		}
		m.markKickUndeliverableLocked(agent, time.Now(), reason)
		return m.kickNotReadyErrorLocked(agent, time.Now(), kickPromptNotReadyErr(name, reason))
	}
	m.mu.Lock()
	agent, ok = m.agents[name]
	if !ok {
		return fmt.Errorf("agent %s disappeared while waiting for input prompt", name)
	}
	if agent.kickEpoch != epoch {
		return fmt.Errorf("%w: agent %s restarted while the kick was waiting for its input prompt", errKickCancelledByRestart, name)
	}
	if agent.State != StateRunning {
		return fmt.Errorf("agent %s cannot be kicked: %s", name, notRunningReason(agent))
	}
	if remaining := m.providerErrorBackoffRemainingLocked(agent, time.Now()); remaining > 0 {
		return fmt.Errorf("agent %s blocked: inference (%s): %s; next provider probe in %v",
			name, agent.ProviderErrorClass, agent.ProviderErrorLine, remaining.Round(time.Second))
	}
	if err := m.restartKickHoldErrLocked(agent, time.Now()); err != nil {
		return err
	}

	message, trigger, fromQueue := m.nextDeferredMentionKickLocked(agent, message, trigger)
	if err := m.deliverKickLocked(agent, message, trigger); err != nil {
		return err
	}
	if fromQueue {
		removeDeferredMentionKickLocked(agent, trigger)
	}

	return nil
}

// deliverKickLocked types a message into the agent's CLI and records the
// kick bookkeeping (LastKick, history, stall watchdog, audit log). Callers
// must hold m.mu and must already have verified the CLI is ready for input
// (crash detect + waitForCLIReadyForAgent + waitForInputPromptForAgent) —
// this function does no readiness checking of its own.
func (m *Manager) deliverKickLocked(agent *AgentProcess, message, trigger string) error {
	// Consume the one-shot resume flag first, before any early return, so a
	// skipped delivery cannot leave it armed for an unrelated later kick.
	skipClear := agent.resumeSkipClear
	agent.resumeSkipClear = false
	// Claim the pane for the whole of delivery so the pane poller does not
	// mistake a kick-in-progress for a hung CLI and restart the session out
	// from under the typist. See AgentProcess.kickDelivering.
	//
	// The claim is exclusive, not just advisory. m.mu is released across the
	// inter-chunk pauses below (#7417), so a second delivery for this agent
	// can now reach this point while the first is still typing; before that
	// change the lock alone made it impossible. Two typists sharing one pane
	// would interleave their chunks into a single corrupt prompt.
	if !agent.kickDelivering.CompareAndSwap(false, true) {
		// Expected back-pressure, not a defect: callers treat ErrAgentBusy
		// as "retry later". Info keeps it out of the warn-level selfreport.
		m.logger.Info("kick delivery skipped: another kick is already being typed into this pane",
			"agent", agent.Name, "trigger", trigger)
		return fmt.Errorf("%w: agent %s kick delivery already in progress", crux.ErrAgentBusy, agent.Name)
	}
	defer agent.kickDelivering.Store(false)
	agent.lastKickInput = message

	visible := m.captureVisiblePaneForAgent(agent)
	if err := m.checkKickPromptReadyLocked(agent, visible, trigger); err != nil {
		return err
	}

	// Archive the PREVIOUS kick's scrollback and clear the history before any
	// input touches the pane, so each archived kick log is cleanly delimited
	// (#4296). Must be the first thing this function does.
	m.rotateKickLogOnKickLocked(agent)

	// The caller has already waited for input readiness. Codex can exit on
	// Ctrl+C at that prompt, leaving the subsequent task to be executed by
	// bash. Clear its input with Ctrl+U alone. Goose skips clearing entirely.
	backend := effectiveBackend(agent)
	if backend == "cline" && agent.Config.LaunchCmd == "" {
		return m.deliverClineKickLocked(agent, message, trigger)
	}
	if agentUsesAgyHeadless(backend, agent) {
		return m.deliverAgyHeadlessKickLocked(agent, message, trigger)
	}
	// Route on the pane's launch-time shape, not the live config: a live toggle-off
	// must not type into the bash shim. A live toggle-on (or a kick racing the
	// first launch) has no per-kick command yet and is refused by the
	// headless path rather than guessed at; the next relaunch applies it.
	if paneIsClaudeHeadless(agent) || m.agentUsesClaudeHeadless(backend, agent) {
		return m.deliverClaudeHeadlessKickLocked(agent, message, trigger, skipClear)
	}
	if backend != "goose" {
		// codex and opencode quit on Ctrl+C at an empty prompt, so a kick
		// clears the input line with Ctrl+U alone for them.
		if backend != codexBackend && backend != "opencode" {
			if err := m.tmuxSendKeysForAgent(agent, "C-c"); err != nil {
				return m.kickDeliveryFailedLocked(agent, "clear input", err)
			}
			time.Sleep(staleCheckDelay)
		}
		if err := m.tmuxSendKeysForAgent(agent, "C-u"); err != nil {
			return m.kickDeliveryFailedLocked(agent, "clear input", err)
		}
		time.Sleep(staleCheckDelay)
	}

	// Persistent CLI memory is drained into draft knowledge entries
	// (hivecommons/hive#17033) and then wiped (hivecommons/hive#17032) before
	// the conversation /clear below, and both are skipped on the same resume
	// kicks: a resumed session is continuing prior work, not starting a
	// fresh turn.
	if !skipClear {
		m.drainCLIMemoryForKick(agent, backend)
		m.clearCLIMemoryForKick(agent, backend)
	}
	if agent.Config.ClearOnKick && !skipClear {
		if err := m.tmuxSendLiteralForAgent(agent, "/clear"); err != nil {
			return m.kickDeliveryFailedLocked(agent, "send text", err)
		}
		time.Sleep(textToEnterDelay)
		if err := m.tmuxSendEntersForAgent(agent); err != nil {
			return m.kickDeliveryFailedLocked(agent, "submit prompt", err)
		}
		time.Sleep(clearBeforeKickDelay)
	}

	// Weak OSS models served over inference backends often answer a kick
	// with a prose plan addressed to a reader and execute zero tool calls
	// (observed live: litellm/vllm + deepseek-r1-14b produced a coherent
	// PLAN and returned to the idle prompt without running anything).
	// Append an action-forcing block here — where the effective backend is
	// knowable — instead of editing the kick templates, which are shared
	// with commercial CLI backends that do not need it.
	message = kickMessageWithSuffixes(message,
		IsInferenceBackend(effectiveBackend(agent)),
		resolveExplainMode(agent.Config, m.explainModeDefault()))

	// Send message in chunks (400 rune max per chunk, rune-safe).
	//
	// m.mu is released across each inter-chunk pause. A kick carrying a large
	// ${PR_LIST}/${ISSUE_LIST} runs to tens of kilobytes, and at chunkSize
	// per chunkDelay that is minutes of typing. Holding the manager lock for
	// that whole span starves everything that needs it — measured on a
	// 350-PR kick: 209 seconds during which the dashboard was unresponsive,
	// the hub heartbeat timed out and shipped LAST-GOOD stale stats to stay
	// online, and the LLM proxy dropped other agents' in-flight requests
	// (#7417). Pausing unlocked drops the hold to one chunk at a time.
	runes := []rune(message)
	if len(runes) <= chunkSize {
		if err := m.tmuxSendLiteralForAgent(agent, message); err != nil {
			return m.kickDeliveryFailedLocked(agent, "send text", err)
		}
	} else {
		epoch := agent.kickEpoch
		for offset := 0; offset < len(runes); offset += chunkSize {
			end := offset + chunkSize
			if end > len(runes) {
				end = len(runes)
			}
			if err := m.tmuxSendLiteralForAgent(agent, string(runes[offset:end])); err != nil {
				return m.kickDeliveryFailedLocked(agent, "send text", err)
			}
			if end >= len(runes) {
				break // no pause after the final chunk
			}
			if !m.kickChunkPauseUnlocked(agent, epoch, chunkDelay) {
				// The session this kick was pinned to is gone. Abandon the
				// remaining chunks rather than type them into a pane that now
				// belongs to a different run, and leave LastKick unset so the
				// governor does not record a kick that was never delivered.
				m.logger.Warn("kick delivery abandoned: agent restarted mid-send",
					"agent", agent.Name, "trigger", trigger,
					"sent_runes", end, "total_runes", len(runes))
				return fmt.Errorf("%w: agent %s restarted mid-send", errKickCancelledByRestart, agent.Name)
			}
		}
	}

	// Text and Enter must always be separate calls with a delay between
	time.Sleep(textToEnterDelay)
	if err := m.tmuxSendEntersForAgent(agent); err != nil {
		return m.kickDeliveryFailedLocked(agent, "submit prompt", err)
	}

	m.recordDeliveredKickLocked(agent, message, trigger)
	return nil
}

// deliverAgyHeadlessKickLocked returns an error when the prompt file could
// not be written or the pane write failed and the kick was therefore never
// sent.
func (m *Manager) deliverAgyHeadlessKickLocked(agent *AgentProcess, message, trigger string) error {
	if err := m.tmuxSendKeysForAgent(agent, "C-u"); err != nil {
		return m.kickDeliveryFailedLocked(agent, "clear input", err)
	}
	time.Sleep(staleCheckDelay)

	message = kickMessageWithSuffixes(message, false, resolveExplainMode(agent.Config, m.explainModeDefault()))
	promptFile := filepath.Join(agentStateDir, fmt.Sprintf(".hive-agy-prompt-%s.txt", agent.Name))
	if err := writeAgentStateFile(promptFile, []byte(message)); err != nil {
		m.logger.Warn("failed to write agy headless prompt", "name", agent.Name, "error", err)
		return m.kickDeliveryFailedLocked(agent, "write headless prompt", err)
	}

	model := agent.Config.Model
	if agent.ModelOverride != "" {
		model = agent.ModelOverride
	}
	model = normalizeModelNameForBackend(model, "agy", false)
	// ClearOnKick maps to a new agy conversation: there is no TUI to /clear.
	// The repeat-failure switch is read per kick, so turning it off stops the
	// next turn's records without a relaunch.
	cmd := agyHeadlessTurnShellCommand(agyTurnRunnerBinary(), "agy", model, agent.Config.ReasoningEffort, promptFile, agent.Config.ClearOnKick, m.repeatFailureAgyRecordFile(agent))
	if err := m.tmuxSendLiteralForAgent(agent, cmd); err != nil {
		return m.kickDeliveryFailedLocked(agent, "send text", err)
	}
	time.Sleep(textToEnterDelay)
	if err := m.tmuxSendEntersForAgent(agent); err != nil {
		return m.kickDeliveryFailedLocked(agent, "submit prompt", err)
	}

	m.recordDeliveredKickLocked(agent, message, trigger)
	return nil
}

// kickDeliveryFailedLocked records a failed pane write without advancing the
// successful-kick clock. Caller holds m.mu. Never include prompt text in errors.
func (m *Manager) kickDeliveryFailedLocked(agent *AgentProcess, stage string, err error) error {
	err = fmt.Errorf("agent %s kick delivery failed (%s): %w", agent.Name, stage, err)
	m.markKickUndeliverableLocked(agent, time.Now(), err.Error())
	return err
}

// recordKickFailureLocked counts delivery failures, not busy or restart deferrals.
// Caller holds m.mu.
func recordKickFailureLocked(agent *AgentProcess, err error) {
	if err == nil || errors.Is(err, errKickHeldAfterRestart) ||
		errors.Is(err, errKickCancelledByRestart) || errors.Is(err, crux.ErrAgentBusy) {
		return
	}
	agent.ConsecutiveKickFailures++
	agent.LastKickError = logscrub.RedactPaneTokens(logscrub.ScrubString(err.Error()))
}

func (m *Manager) recordDeliveredKickLocked(agent *AgentProcess, message, trigger string) {
	now := time.Now()
	agent.ConsecutiveKickFailures = 0
	agent.LastKickError = ""
	m.resetBusyVisibilityLocked(agent)
	agent.LastKick = &now
	agent.LastKickMessage = message
	agent.LastKickSource = trigger
	agent.KickRefused = false
	agent.KickRefusalReason = ""
	agent.canaryRetryDone = trigger == kickTriggerCanaryRetry
	// The session now holds this kick's output; the next rotation point
	// (kick, restart, shutdown) must archive it before it is destroyed.
	agent.kickLogPending = true

	// Arm the post-kick watchdog for inference agents: the watcher loop
	// sends a "continue" nudge if the pane freezes at an idle prompt, and
	// an action nudge if the model responds with prose but runs no tools.
	// A headless_turns pane is a shell between turns: the watchdog's
	// "continue" and action nudges would be typed into bash, and each turn
	// already ends on its own when claude -p exits.
	if backend := effectiveBackend(agent); IsInferenceBackend(backend) && !paneIsClaudeHeadless(agent) {
		m.recordInferenceKick(agent, now)
	}
	// #4697: a new kick is a new incident, so the transient-API-error budget
	// starts over. Reset for EVERY backend, not just inference ones — this is
	// the CLI-backend watchdog's only per-kick anchor, and leaving a spent
	// budget in place would make one bad kick window silence the nudge for the
	// life of the process. Clearing the cooldown too lets a fresh kick that
	// fails immediately be recovered without waiting it out.
	agent.transientNudgesThisKick = 0
	agent.lastTransientNudge = time.Time{}
	agent.ciPollBaseline = -1
	agent.ciPollCommandBaseline = nil
	// The nudge is the recovery: a new kick after one was sent closes the
	// ci_poll_nudge report as self-recovered instead of leaving it open (#16588).
	if agent.ciPollNudgeSent {
		m.clearCondition(crux.ClassCIPollNudge, agent.Name)
	}
	agent.ciPollNudgeSent = false
	agent.AwaitingCI = false

	previewBody := kickPreviewBody(message)
	const maxSnippetLen = 120
	snippet := truncateStr(previewBody, maxSnippetLen)
	record := KickRecord{Timestamp: now, Agent: agent.Name, Snippet: snippet}
	if trigger != "send-kick" {
		record.Source = trigger
	}
	if len(agent.KickHistory) >= kickHistoryCapacity {
		agent.KickHistory = agent.KickHistory[1:]
	}
	agent.KickHistory = append(agent.KickHistory, record)

	const maxKickPreviewLen = 200
	kickPreview := truncateStr(previewBody, maxKickPreviewLen)
	m.logger.Info("audit: agent kicked",
		"name", agent.Name,
		"message_len", len(message),
		"preview", kickPreview,
		"canary", previewBody != message,
		"trigger", trigger,
	)

	// Persist the FULL prompt text. The log line above and KickRecord.Snippet
	// only carry a truncated preview, which is not enough to answer "what was
	// my agent asked to do?".
	m.recordPrompt(agent.Name, trigger, message)

	m.notifyKickObserver(agent.Name, KickObserverEventDelivered, trigger)
}

// startupKickDropPaneTailLines bounds the pane excerpt logged when a startup
// kick is dropped because the CLI never became ready.
const startupKickDropPaneTailLines = 15

// startupKickDropPaneTailRunes caps that excerpt from its end. The slog feed
// keeps only the first 4096 bytes of a report's diagnostics and pane_tail is
// the last attr, so a wide TUI pane (box-drawing runes are 3 bytes) would
// otherwise lose its newest lines, where the error usually is. 1000 runes is
// at most ~3000 bytes for such panes, leaving room for the other attrs.
const startupKickDropPaneTailRunes = 1000

// deliverStartupKick delivers a bootstrap prompt to a freshly launched agent
// once its CLI is actually ready for input, mirroring SendKick's readiness
// chain (CLI marker visible, input prompt shown, not parked on a consent
// screen — the consent check lives inside waitForInputPromptForAgent). It
// runs fire-and-forget in a goroutine, bounded by cliReadyTimeout +
// inputPromptTimeout. If the CLI never becomes ready the prompt is dropped
// with a warning rather than typed into a bare bash pane — the crash
// detector restarts the agent and the next launch builds a fresh bootstrap.
// gen is the agent's launch generation at spawn time; a mismatch at delivery
// time means the agent was relaunched while we waited (the new launch owns
// its own startup kick, so this one is stale and dropped). That restart or
// stop drop is expected and logged at Info so it is not self-reported.
func (m *Manager) deliverStartupKick(agent *AgentProcess, prompt string, gen int) {
	if !m.waitForCLIReadyForAgent(agent) {
		// Unlike the input-prompt wait, the CLI-ready wait dumps no pane, so
		// without this excerpt the agent_pane_timeout self-report carried only
		// name/session/trigger and could not say why the CLI never started
		// (#22178). The slog feed scrubs and bounds it before storage.
		m.logger.Warn("startup kick dropped: CLI never became ready",
			"name", agent.Name, "session", agent.tmuxSession, "trigger", "startup",
			"backend", effectiveBackend(agent),
			"pane_tail", truncateTail(paneTail(m.captureTmuxPaneForAgent(agent), startupKickDropPaneTailLines), startupKickDropPaneTailRunes))
		m.recordStartupKickFailure(agent, gen, fmt.Errorf("agent %s CLI never became ready for startup kick", agent.Name))
		m.clearStartupKickInFlight(agent, gen)
		return
	}
	if !m.waitForInputPromptForAgent(agent) {
		m.logger.Warn("startup kick dropped: CLI never reached input prompt",
			"name", agent.Name, "session", agent.tmuxSession, "trigger", "startup")
		m.recordStartupKickFailure(agent, gen, fmt.Errorf("agent %s CLI never reached input prompt for startup kick", agent.Name))
		m.clearStartupKickInFlight(agent, gen)
		return
	}

	// bob needs an extra settle window that the other TUIs do not. Its UI is a
	// React/Ink app (its crashes surface as React reconciler stack traces), and
	// Ink paints the input box on an early render pass — so the placeholder
	// that waitForInputPromptForAgent matches can be visible before the
	// reconciler has finished mounting the input component and attached its
	// stdin handler. Text typed in that window is painted into the pane but
	// never reaches component state, so the kick is silently swallowed and bob
	// stays idle — the exact failure this change exists to fix. claude/copilot/
	// gemini do not need this: their input handlers are live as soon as the
	// prompt renders, which is why the delay is bob-only rather than a new
	// universal pause in the shared path.
	//
	// Read outside m.mu: effectiveBackend is a pure field read and this path
	// must not hold the lock while sleeping.
	if effectiveBackend(agent) == bobBackend {
		time.Sleep(bobInputHandlerSettleDelay)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	current, ok := m.agents[agent.Name]
	if !ok || current != agent || agent.launchGen != gen {
		m.logger.Info("startup kick dropped: agent restarted or stopped while waiting",
			"name", agent.Name, "trigger", "startup")
		return
	}
	defer func() {
		agent.startupKickInFlight = false
	}()
	if agent.State != StateRunning {
		m.logger.Info("startup kick dropped: agent restarted or stopped while waiting",
			"name", agent.Name, "trigger", "startup")
		return
	}
	trigger := startupKickTrigger
	if agent.pendingStartupKick != "" {
		prompt = agent.pendingStartupKick
		if agent.pendingStartupSource != "" {
			trigger = agent.pendingStartupSource
		} else {
			trigger = "send-kick"
		}
		agent.pendingStartupKick = ""
		agent.pendingStartupSource = ""
	}
	prompt, trigger, fromQueue := m.nextDeferredMentionKickLocked(agent, prompt, trigger)
	if prompt == "" {
		return
	}
	if err := m.deliverKickLocked(agent, prompt, trigger); err != nil {
		recordKickFailureLocked(agent, err)
		m.logger.Warn("startup kick delivery failed", "name", agent.Name, "error", err)
		return
	}
	if fromQueue {
		removeDeferredMentionKickLocked(agent, trigger)
	}
}

// recordStartupKickFailure ignores work invalidated by a newer launch.
func (m *Manager) recordStartupKickFailure(agent *AgentProcess, gen int, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.agents[agent.Name] == agent && agent.launchGen == gen && agent.State == StateRunning {
		recordKickFailureLocked(agent, err)
	}
}

// inferenceKickActionSuffix is appended to every kick sent to an agent whose
// effective backend is a self-hosted inference backend (vllm/llm-d/litellm).
// Weak OSS models tend to answer a kick conversationally — describing steps
// for someone else to follow — instead of acting; this block demands
// immediate tool execution. Commercial CLI backends don't receive it.
//
// It names no GitHub tool: the suffix reaches every agent on these backends,
// including the supervisor, whose policy forbids all GitHub use. An agent that
// may use gh learns that from its policy (hivecommons/hive#20038).
//
// The failure sentence covers responses before the work is done, not the
// final one: a model that read it literally never sent a reply without a tool
// call, so its turn never ended and the governor's kicks went undeliverable
// for hours (hivecommons/hive#20356). The closing sentence lets the pass end.
const inferenceKickActionSuffix = "IMPORTANT — EXECUTE, DO NOT NARRATE: " +
	"You have real tools (a shell and file edit). Perform the work NOW in " +
	"this session. Do not describe steps for someone else, do not summarize " +
	"a plan and stop. Begin immediately by running your first command. " +
	"Until your pass is done, every response that contains no tool execution is a failure. " +
	inferenceKickPassEndAllowance

// inferenceKickPassEndAllowance is the last sentence of
// inferenceKickActionSuffix: the one tool-free reply that ends the turn.
const inferenceKickPassEndAllowance = "When your pass is done, reply with the summary and no tool call."

// inferenceIdleBootstrapPrompt is the first message a fresh inference-backend
// session receives when its launch carries no task. It used to be "Await
// further instructions." followed by inferenceKickActionSuffix ("Begin
// immediately by running your first command"): with no task and an order to
// act, the agent went looking for work in its workspace, found a stale
// agent-written .kick note, and spent every session acting on it (#19559).
// The idle bootstrap therefore says plainly that there is nothing to do, and
// kickMessageWithSuffixes never appends the action suffix to it.
const inferenceIdleBootstrapPrompt = "You are an AI agent. No task yet: reply READY and wait for your next message. " +
	"Do not run commands or read workspace files until a task arrives."

// explainKickSuffixBrief and explainKickSuffixFull are appended to a kick when
// the agent's resolved explain mode is brief/full (#3887).
//
// The terseness instruction they sit next to has a real rationale — agents told
// to explain themselves narrate INSTEAD of acting, which is why every policy
// carries "Output Rules — Terse Mode" and why inferenceKickActionSuffix exists
// at all. Relaxing that outright would trade one debugging problem for a worse
// one, so these blocks are written to preserve it:
//
//   - Acting first is restated as the hard requirement, and an explanation with
//     no tool call is named as a failure, so the block cannot be read as
//     permission to reply with prose. This matters most on the inference
//     backends, where both suffixes are present.
//   - Explanation is confined to lines carrying config.ExplainLinePrefix, so it
//     is separable from the agent's real output at read time instead of being
//     interleaved into it (see handleAgentFullLog's explain filter).
//   - Terse mode is suspended ONLY on those prefixed lines. Compressing the
//     explanation to caveman-speak would defeat the point of asking for it,
//     while leaving terse mode in force everywhere else keeps the agent's
//     actual output — logs, bead titles, PR bodies — exactly as it was.
//
// Appended per-kick rather than baked into the policy files because the option
// is per-agent and toggleable at runtime; editing prompts would make it a
// fleet-wide, redeploy-gated behavior change, which the issue explicitly did
// not want.
const explainKickSuffixBrief = "EXPLAIN MODE (brief) — DEBUGGING AID, NOT A LICENCE TO NARRATE: " +
	"Do the work exactly as you otherwise would; tool execution is still the " +
	"requirement and a response that only explains is a failure. In addition, " +
	"before each tool call emit ONE line starting with " + config.ExplainLinePrefix +
	" giving your reason for that specific call (what you expect it to show or " +
	"change). Keep every other line unchanged. Terse-mode output rules are " +
	"suspended on " + config.ExplainLinePrefix + " lines only — write those in " +
	"plain, complete sentences so a human debugging you can read them."

const explainKickSuffixFull = explainKickSuffixBrief +
	" Additionally, when the work for this kick is finished, emit a closing " +
	"block of " + config.ExplainLinePrefix + " lines covering: the goal as you " +
	"understood it, the approach you chose, the alternatives you considered and " +
	"why you rejected them, and what evidence would have changed your decision. " +
	"This block comes AFTER the work, never instead of it."

// kickMessageWithSuffixes composes the message actually typed into an agent's
// CLI from the caller's kick text plus the backend/mode-dependent suffixes.
//
// Split out of deliverKickLocked so the composition — in particular the ORDER
// of the two suffixes — is testable without a tmux session. On an inference
// backend both apply, and the action-forcing block must be read first: the
// explain block then reads as a qualification of "execute, do not narrate"
// rather than as a later instruction overriding it.
//
// The idle bootstrap (inferenceIdleBootstrapPrompt) is returned unchanged: it
// carries no task, so neither "execute now" nor "explain each tool call"
// applies to it (#19559).
func kickMessageWithSuffixes(message string, isInference bool, explainMode string) string {
	if message == inferenceIdleBootstrapPrompt {
		return message
	}
	if isInference {
		message += "\n\n" + inferenceKickActionSuffix
	}
	if suffix := explainKickSuffix(explainMode); suffix != "" {
		message += "\n\n" + suffix
	}
	return message
}

// explainKickSuffix returns the kick suffix for a resolved explain mode, or ""
// when explanation is off. Modes are resolved by resolveExplainMode, so an
// unknown value here is treated as off rather than defaulted to a mode.
func explainKickSuffix(mode string) string {
	switch mode {
	case config.ExplainModeBrief:
		return explainKickSuffixBrief
	case config.ExplainModeFull:
		return explainKickSuffixFull
	default:
		return ""
	}
}

// resolveExplainMode returns the explain mode in force for an agent, given the
// hive-wide default already resolved by the caller (see Manager.explainModeDefault).
//
// Precedence, and the tri-state is the point: an explicit per-agent value —
// INCLUDING "off" — always wins, so an operator who turned explanation on
// fleet-wide does not force it onto an agent that opted out. Only an unset
// agent inherits the hive default. An invalid value in either place resolves to
// off, so a typo degrades to today's behavior rather than to an unexpected mode.
//
// hiveDefault is "" only when no resolver was injected (tests, bare setups);
// the env var is read here so that path keeps behaving as it did before the
// governor.explain_mode setting existed (#4712). When a resolver IS wired,
// config.GovernorConfig.ResolveExplainModeDefault has already applied the
// config-over-env precedence and never returns "".
func resolveExplainMode(cfg config.AgentConfig, hiveDefault string) string {
	mode := cfg.ExplainMode
	if mode == "" {
		mode = strings.TrimSpace(hiveDefault)
	}
	if mode == "" {
		mode = strings.TrimSpace(os.Getenv(config.ExplainModeEnvVar))
	}
	switch mode {
	case config.ExplainModeBrief, config.ExplainModeFull:
		return mode
	default:
		return config.ExplainModeOff
	}
}

const (
	// inferenceKickStallTimeout is how long after a kick an unchanged, idle
	// pane counts as a stalled kick (message swallowed without a response).
	inferenceKickStallTimeout = 5 * time.Minute
	// inferenceStallNudgeMessage is the literal message typed into the CLI to
	// unstick a stalled kick.
	inferenceStallNudgeMessage = "continue"
	// transientAPIErrorNudgeMessage is typed into a CLI agent that dropped back
	// to its idle prompt after a retryable API failure (#4697).
	//
	// "try again", not the "continue" above, because the two situations differ:
	// a stalled kick was never consumed, so "continue" means "get on with it",
	// while here a request FAILED mid-flight and the work needs re-attempting.
	// "try again" is also the exact wording an operator used on the live pane
	// in #4697, which recovered the agent every time — no reason to ship an
	// untested synonym in place of the phrase with evidence behind it.
	transientAPIErrorNudgeMessage = "try again"
	// transientAPIErrorNudgeCooldown is the minimum gap between two nudges for
	// the same agent. The error line remains on screen after the nudge is
	// typed, so the next poll still matches; this is what stops a single
	// incident from firing every 3s until the pane scrolls.
	transientAPIErrorNudgeCooldown = 90 * time.Second
	// transientAPIErrorMaxNudgesPerKick caps how many times one kick window may
	// be nudged. A connection that fails three times in a row is not a blip the
	// hive can type its way out of; past the cap the agent surfaces LastError
	// and waits for an operator instead of nudging forever.
	transientAPIErrorMaxNudgesPerKick = 3
	// transientAPIErrorTailLines is how much of the VISIBLE pane is examined.
	// Scrollback is deliberately excluded: an error the agent already recovered
	// from stays in history forever, and matching it there would re-nudge a
	// working agent. Sized to cover the error block plus the idle prompt under
	// it without reaching back into the previous response.
	transientAPIErrorTailLines = 12
	// cliInputPromptMarker is the CLI's idle input prompt indicator.
	cliInputPromptMarker = "❯"
	// inferenceActionNudgeGrace is the minimum time after a kick before the
	// no-action check may fire, so the watcher never misreads the brief
	// post-Enter window (kick echoed, spinner not yet rendered) as a
	// completed prose-only response.
	inferenceActionNudgeGrace = 2 * time.Minute
	// inferenceActionNudgeMaxTurn is the longest kicked turn the no-action
	// check still treats as a possible prose-only reply. A prose-only answer
	// to a kick finishes in seconds to a couple of minutes; a turn that kept
	// the CLI busy longer than this did real work (#20214), even when the
	// pane no longer shows the tool markers (cleared or reset mid-turn).
	inferenceActionNudgeMaxTurn = 5 * time.Minute
	// inferenceActionNudgeMessage is typed into the CLI when the model
	// answered a kick with prose only — a plan addressed to a reader with
	// zero tool executions (observed live with weak OSS models on
	// inference backends, e.g. deepseek-r1-14b via litellm/vllm).
	inferenceActionNudgeMessage = "You produced a plan but executed nothing. Execute it yourself NOW using your tools, starting with step 1. Do not reply with prose only."
	// inferenceMaxOutputTokensDefault caps CLAUDE_CODE_MAX_OUTPUT_TOKENS for
	// inference-backend agents. 16384 is a safe universal floor across the
	// commercial models operators point litellm at: Azure GPT-4o allows at
	// most 16384 completion tokens and 400s ("max_tokens is too large:
	// 128000. This model supports at most 16384 completion tokens") on
	// anything higher; GPT-4.1/GPT-5 and most vLLM/Claude backends meet or
	// exceed 16384. A previous 128000 value (chosen so verbose OSS models
	// would not truncate) made every request to a capped commercial model
	// fail. 16384 output tokens is still generous for agent work, so we
	// trade "never truncate huge OSS outputs" for "works on capped
	// commercial models" — the correct default.
	inferenceMaxOutputTokensDefault = 16384
	// cliActiveCounterMarker appears inside Claude Code's live activity
	// spinner, e.g. "✶ Infusing… (18s · ↓ 94 tokens)" (verified against
	// Claude Code v2.1.204). The completed form ("✻ Worked for 26s") has no
	// counter, so this distinguishes an in-flight response from a finished
	// one on versions whose footer no longer shows cliWorkingMarker.
	cliActiveCounterMarker = "s · ↓"
)

// recordInferenceKick arms the post-kick stall watchdog for an inference
// agent: remembers when the kick was delivered and what the pane looked like
// right after delivery. Caller must hold m.mu.
func (m *Manager) recordInferenceKick(agent *AgentProcess, at time.Time) {
	visible := m.captureVisiblePaneForAgent(agent)
	m.creditStallRecoveryLocked(agent, paneContentHash(visible))
	agent.lastInferKickAt = at
	agent.lastInferKickPane = paneContentHash(visible)
	agent.lastInferKickVisible = visible
	agent.stallNudgeSent = false
	// Baseline for the no-action check: markers already in scrollback from
	// work done before this kick must not count as post-kick tool activity.
	// The capture is a moving window, so the baseline is anchored to lines
	// that are already in scrollback rather than taken over the whole window
	// (#20214).
	capture := m.captureTmuxPaneForAgent(agent)
	agent.lastInferKickAnchor = scrollbackAnchor(capture, visible)
	agent.lastInferKickMarks, _ = toolMarkersAfterAnchor(capture, agent.lastInferKickAnchor)
	agent.lastInferKickBusyAt = time.Time{}
	agent.actionNudgeSent = false
}

// creditStallRecoveryLocked credits a stall recovery when a nudge is
// outstanding and the pane has moved off the hash recorded at the previous
// kick, then clears the armed state. Called before a new kick or a
// provider-error disarm would reset it unseen. Caller must hold m.mu.
func (m *Manager) creditStallRecoveryLocked(agent *AgentProcess, paneHash string) {
	if !agent.stallNudgeSent {
		return
	}
	if agent.lastInferKickPane != "" && paneHash != agent.lastInferKickPane {
		agent.StallRecoveries++
		m.clearCondition(crux.ClassAgentStall, agent.Name)
	}
	agent.stallNudgeSent = false
}

// stallNudgeTailLines bounds the pane excerpt attached to an agent_stall
// self-report as scrubbed diagnostics.
const stallNudgeTailLines = 15

// observeStallNudgeLocked self-reports a swallowed "continue" nudge
// (#13470): the host reporter applies its nudge-streak threshold and a
// recovery (creditStallRecoveryLocked / the pane moving after a nudge)
// clears the condition, so the count is consecutive unrecovered nudges.
// Numbers and timestamps in the message are normalised out of the
// fingerprint, so one issue per hive version collects every agent. Caller
// holds m.mu.
func (m *Manager) observeStallNudgeLocked(agent *AgentProcess, pane string, now time.Time) {
	sinceKick := now.Sub(agent.lastInferKickAt).Round(time.Minute)
	msg := fmt.Sprintf("agent stalled after kick: %d continue nudge(s) sent without the pane moving (last kick %s, %s ago; pane frozen at hash %s)",
		agent.StallNudges, agent.lastInferKickAt.UTC().Format(time.RFC3339), roundDurationForHumans(sinceKick), agent.lastInferKickPane)
	diag := fmt.Sprintf("agent=%s lane=%s backend=%s stall_nudges=%d stall_recoveries=%d kick_stall_timeout=%s\n--- pane tail (%d lines) ---\n%s",
		agent.Name, agent.Config.Role, effectiveBackend(agent), agent.StallNudges, agent.StallRecoveries, inferenceKickStallTimeout, stallNudgeTailLines, paneTail(pane, stallNudgeTailLines))
	m.observeCondition(crux.ClassAgentStall, agent.Name, msg, diag)
}

// nudgeIfKickStalled watches an inference agent after a kick and corrects
// two distinct failure modes, sending at most one nudge each (so at most two
// combined nudges per kick):
//
//   - Frozen pane: the pane has not changed since the kick was delivered and
//     the stall timeout elapsed — the CLI swallowed the message. Sends the
//     "continue" nudge (counted in StallNudges).
//   - Prose-only response: the pane changed (the CLI consumed the kick), the
//     response completed back at the idle input prompt, but the tool-marker
//     count has not risen above the baseline recorded at kick delivery — the
//     model narrated a plan instead of acting. Sends the action nudge
//     (counted in ActionNudges).
//
// A CLI that is mid-response (paneShowsActiveWork) is always left alone, and
// post-kick tool activity disarms the watchdog entirely.
func (m *Manager) nudgeIfKickStalled(name, pane string) {
	now := time.Now()
	m.mu.Lock()
	agent, ok := m.agents[name]
	if !ok || agent.lastInferKickAt.IsZero() || agent.lastInferKickPane == "" {
		m.mu.Unlock()
		return
	}
	if paneShowsActiveWork(pane) {
		// Remember how long the kicked turn has kept the CLI busy, so the
		// no-action check can tell a long turn from a quick prose reply
		// however coarse the governor tick is (#20214).
		agent.lastInferKickBusyAt = now
		m.mu.Unlock()
		return
	}
	if !strings.Contains(pane, cliInputPromptMarker) {
		m.mu.Unlock()
		return
	}
	sinceKick := now.Sub(agent.lastInferKickAt)
	if match, ok := classifyProviderError(paneAfterKickBaseline(pane, agent.lastInferKickVisible)); ok {
		m.creditStallRecoveryLocked(agent, paneContentHash(pane))
		if match.Class == ModelRejectedClass {
			// Counted per turn, so the same refusal re-read on every stall
			// check is one failure, and the Nth parks the agent instead of
			// cycling backoff → kick → refusal forever.
			count, _, park := m.recordModelRejectionLocked(agent, match, now)
			m.mu.Unlock()
			if park {
				m.parkForModelRejection(name, match.Model, count)
			}
			return
		}
		backoff := m.markProviderErrorLocked(agent, match, now)
		attempt := agent.providerErrorBackoffAttempt
		m.mu.Unlock()

		m.logger.Warn("inference provider error detected, backing off kicks instead of sending action nudge",
			"name", name,
			"class", match.Class,
			"attempt", attempt,
			"backoff", backoff.Round(time.Second),
			"error", match.Line)
		return
	}
	m.clearProviderErrorLocked(agent, now)

	if paneContentHash(pane) == agent.lastInferKickPane {
		// Frozen pane: the CLI never consumed the kick.
		if agent.stallNudgeSent || sinceKick < inferenceKickStallTimeout {
			m.mu.Unlock()
			return
		}
		agent.stallNudgeSent = true
		agent.StallNudges++
		totalNudges := agent.StallNudges
		m.observeStallNudgeLocked(agent, pane, now)
		m.mu.Unlock()

		m.logger.Warn("inference agent stalled after kick, sending continue nudge",
			"name", name,
			"minutes_since_kick", int(sinceKick.Minutes()),
			"total_nudges", totalNudges)
		m.tmuxSendLiteralForAgent(agent, inferenceStallNudgeMessage)
		time.Sleep(textToEnterDelay)
		m.tmuxSendEntersForAgent(agent)
		return
	}

	if agent.stallNudgeSent {
		// The pane moved after a stall nudge: the nudge recovered the stall.
		agent.StallRecoveries++
		agent.stallNudgeSent = false
		m.clearCondition(crux.ClassAgentStall, agent.Name)
	}

	// The pane moved since the kick — the CLI consumed it and the response
	// completed (idle prompt, no active-work indicator). That is the end of
	// the kicked turn: classify how it ended (#7421) before deciding whether
	// it needs an action nudge.
	if sinceKick >= kickOutcomeGrace {
		m.settleKickOutcomeLocked(agent, pane, now)
	}
	// Check whether any tools ran since the kick before declaring the
	// response prose-only.
	if agent.actionNudgeSent || sinceKick < inferenceActionNudgeGrace {
		m.mu.Unlock()
		return
	}
	if kickTurnLength(agent) >= inferenceActionNudgeMaxTurn {
		// A long turn is evidence of work, not a prose-only reply (#20214).
		// The length is how long the turn was seen busy, not the time
		// since the kick: with a governor tick longer than the cutoff, the
		// time since the kick would pass it before the first check.
		agent.lastInferKickPane = ""
		m.mu.Unlock()
		return
	}
	if marks, ok := toolMarkersAfterAnchor(m.captureTmuxPaneForAgent(agent), agent.lastInferKickAnchor); !ok || marks != agent.lastInferKickMarks {
		// More markers: real tool activity since the kick, the agent is
		// acting. Anchor gone or fewer markers: the pane was cleared or
		// reset, or the kick-time lines scrolled out of the capture window,
		// so the count says nothing about this turn (#20214). Either way,
		// disarm rather than nudge.
		agent.lastInferKickPane = ""
		m.mu.Unlock()
		return
	}
	agent.actionNudgeSent = true
	agent.ActionNudges++
	totalActionNudges := agent.ActionNudges
	m.mu.Unlock()

	m.logger.Warn("inference agent answered kick with prose only, sending action nudge",
		"name", name,
		"minutes_since_kick", int(sinceKick.Minutes()),
		"total_action_nudges", totalActionNudges)
	m.tmuxSendLiteralForAgent(agent, inferenceActionNudgeMessage)
	time.Sleep(textToEnterDelay)
	m.tmuxSendEntersForAgent(agent)
}

// nudgeIfTransientAPIError recovers a CLI agent that a retryable API failure
// left parked at its idle prompt (#4697).
//
// THE GAP THIS FILLS. Every neighbouring recovery path deliberately excludes
// this case: the crash watcher wants a dead process and the CLI is alive; the
// fatal-network restart (paneShowsFatalNetworkError) is copilot-only and would
// be the wrong medicine anyway, since a restart throws away the very context
// that makes recovery cheap; the login detector wants a login prompt; #4400 and
// #4583 handle errors retrying CANNOT fix. And nudgeIfKickStalled — the one
// piece that already types "continue" at a frozen pane — is armed only from
// recordInferenceKick, which sits behind an IsInferenceBackend guard, so CLI
// backends never arm it. The result was an agent that is healthy,
// authenticated, under quota, mid-task and one Enter from resuming, sitting
// idle until the next scheduled kick hours later.
//
// pane must be the VISIBLE pane, not scrollback — see transientAPIErrorTailLines.
//
// Every precondition is a refusal to nudge something that is not stuck:
//
//   - inference backends are skipped: nudgeIfKickStalled already covers them,
//     and two watchdogs typing at one pane would race;
//   - paneShowsActiveWork or a missing idle prompt means the CLI is streaming
//     or mid-retry (Claude Code retries some failures itself, rendering a
//     countdown) — interrupting that would CAUSE the stall it is meant to fix;
//   - an authorization or quota failure on screen is re-checked here even
//     though the pattern list excludes both, because Claude Code prefixes every
//     API failure with the same "API Error:" chrome and a nudge into a wall
//     burns tokens to no effect.
func (m *Manager) nudgeIfTransientAPIError(agent *AgentProcess, pane string) {
	// Inference backends have their own watchdog; see the doc comment.
	if IsInferenceBackend(effectiveBackend(agent)) {
		return
	}
	tail := paneTail(pane, transientAPIErrorTailLines)
	if tail == "" {
		return
	}
	// Mid-response or mid-retry: leave it alone.
	if paneShowsActiveWork(tail) || !paneShowsEmptyInputPrompt(tail) {
		return
	}
	lines := strings.Split(tail, "\n")
	if !paneShowsTransientAPIError(lines) {
		return
	}
	// Guardrails: never nudge an error a retry cannot clear.
	if paneShowsQuotaExhausted(lines) {
		return
	}
	for _, line := range lines {
		if lineShowsUpstreamAuthorizationError(line) {
			return
		}
	}
	if m.tmuxSessionHasAttachedClientForAgent(agent) {
		return
	}

	now := time.Now()
	m.mu.Lock()
	if now.Sub(agent.lastTransientNudge) < transientAPIErrorNudgeCooldown {
		m.mu.Unlock()
		return
	}
	if agent.transientNudgesThisKick >= transientAPIErrorMaxNudgesPerKick {
		// Past the cap the failure is an operator problem. Surface it once —
		// re-stamping LastError every poll would hide whatever else the agent
		// reports — and stop typing.
		if agent.LastError == "" {
			agent.LastError = "repeated transient API errors; nudges exhausted"
		}
		m.mu.Unlock()
		return
	}
	agent.lastTransientNudge = now
	agent.transientNudgesThisKick++
	agent.TransientNudges++
	attempt, total := agent.transientNudgesThisKick, agent.TransientNudges
	m.mu.Unlock()

	m.logger.Warn("CLI agent idle after a transient API error, sending retry nudge",
		"name", agent.Name,
		"attempt", attempt,
		"max_per_kick", transientAPIErrorMaxNudgesPerKick,
		"total_nudges", total)
	m.tmuxSendLiteralForAgent(agent, transientAPIErrorNudgeMessage)
	time.Sleep(textToEnterDelay)
	m.tmuxSendEntersForAgent(agent)
}

const (
	enterCount = 3
	chunkSize  = 400
	// cliBootGraceSeconds is how long after StartedAt a bare pane (no CLI
	// marker) is tolerated before CheckAndRestartCrashedAgents treats it as a
	// crash. It matches the production cliReadyTimeout (60s) so a still-booting
	// CLI is never restarted underneath itself, which would spawn a second
	// concurrent CLI.
	cliBootGraceSeconds = 60
)

// Pacing seams (#4717/#4693/#4688). These are package VARS, not consts, so the
// pkg/agent TestMain can shrink them for the whole suite: they accumulate to
// well over the default 10m `go test` timeout when 440 tests pay production
// pacing (1-3s sleeps, 60-120s poll deadlines) against stub CLIs that render
// instantly. Production values are unchanged. Outside TestMain, a test may
// override one for its own body only if it restores the original via
// t.Cleanup (or defer); this is safe because no test in the package uses
// t.Parallel. Relationships the values encode (bobInputHandlerSettleDelay
// distinct from every tmux-pacing delay, and far below inputPromptTimeout) are
// pinned by TestBobSettleDelay_* and must be preserved by any test override.
var (
	clearBeforeKickDelay    = 2 * time.Second
	enterDelay              = 300 * time.Millisecond
	textToEnterDelay        = 1 * time.Second
	chunkDelay              = 1 * time.Second
	staleCheckDelay         = 1 * time.Second
	cliReadyPollInterval    = 2 * time.Second
	cliReadyTimeout         = 60 * time.Second
	inputPromptPollInterval = 2 * time.Second
	inputPromptTimeout      = 120 * time.Second
	// preLaunchShellClearDelay gives bash time to process the C-c that
	// clears stale PS2 quote-continuation state before the launch command
	// is typed into the pane.
	preLaunchShellClearDelay = 500 * time.Millisecond
	// bobInputHandlerSettleDelay is an extra pause applied ONLY to the bob
	// backend after its input prompt becomes visible, before its startup kick
	// is typed. bob's TUI is React/Ink: Ink paints the input box on an early
	// render pass, so the placeholder can be on screen before the reconciler
	// finishes mounting the input component and attaching its stdin handler.
	// Typing in that gap paints characters that never reach component state —
	// the kick is swallowed and bob sits idle. It is deliberately NOT reused
	// from textToEnterDelay/staleCheckDelay (1s each): those cover tmux
	// keystroke pacing, a different concern, and a value that merely happens
	// to work is what this constant exists to avoid. 3s is a conservative
	// multiple of the observed 1s pacing unit, chosen because over-waiting
	// costs one agent a few seconds once per launch while under-waiting
	// silently loses the bootstrap prompt entirely.
	bobInputHandlerSettleDelay = 3 * time.Second
	// sessionReadyDelay is how long a freshly created tmux session's shell is
	// given to initialize before the launch command is typed into it. Without
	// it, $(cat /tmp/.hive-bootstrap-*.txt) can fail because the shell isn't
	// ready to process command substitution yet.
	sessionReadyDelay = 2 * time.Second
)

func (m *Manager) SeedLastKick(name string, t time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if agent, ok := m.agents[name]; ok {
		agent.LastKick = &t
	}
}

func (m *Manager) SeedKickHistory(name string, records []KickRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if agent, ok := m.agents[name]; ok {
		if len(records) > kickHistoryCapacity {
			records = records[len(records)-kickHistoryCapacity:]
		}
		agent.KickHistory = make([]KickRecord, len(records))
		copy(agent.KickHistory, records)
	}
}

const (
	providerErrorBackoffBaseDefault = 2 * time.Minute
	providerErrorBackoffMaxDefault  = 30 * time.Minute
	ProviderErrorBackoffBaseEnv     = "HIVE_PROVIDER_ERROR_BACKOFF_BASE"
	ProviderErrorBackoffMaxEnv      = "HIVE_PROVIDER_ERROR_BACKOFF_MAX"
)

// cliChromeFooterMarkers are hint-bar fragments that the Copilot CLI renders
// on a line BELOW the input box (e.g. "/ commands · ? help · tab next tab" and
// "@ files · # issues", each right-padded with the backend name). Claude Code
// puts nothing under its prompt, so paneShowsEmptyInputPrompt originally
// assumed "❯" was the last non-empty line — which is never true on a copilot
// pane. That made the idle check permanently false for every copilot agent and
// silently disabled the transient-API-error watchdog for them, since its call
// site requires this function to return true.
var cliChromeFooterMarkers = []string{
	"/ commands",
	"? help",
	"tab next tab",
	"@ files",
	"# issues",
}

// lineIsCLIChrome reports whether a trailing line is decoration rather than
// content: the box rules that bracket the input area, or a hint footer.
//
// Only ever applied to lines BELOW the prompt while scanning upward, so it
// cannot mask real output: scanning stops at the first non-chrome line.
func lineIsCLIChrome(line string) bool {
	if line == "" {
		return true
	}
	if strings.TrimLeft(line, "─━—-") == "" {
		return true
	}
	for _, marker := range cliChromeFooterMarkers {
		if strings.Contains(line, marker) {
			return true
		}
	}
	return false
}

const (
	// ciPollNudgeThreshold is how many CI-status commands a single kick may
	// run before the agent is told to stop polling (#9673).
	ciPollNudgeThreshold = 3
	// ciPollNudgeWallClock is the other half of the #9673 ask: a single
	// blocking `gh run watch` can sit under the count threshold (it is one
	// command) while still burning the whole kick on a saturated runner
	// pool. Once the kick has run this long AND at least one CI-poll command
	// has been seen, treat it the same as crossing the count threshold.
	ciPollNudgeWallClock = 10 * time.Minute
	// ciPollReportMinPolls is how many CI-poll commands a nudged kick must
	// have run before the nudge is also self-reported to the fleet (#13863).
	// A lone poll past the wall clock is a normal post-push check: the agent
	// is still nudged in-session, but the fleet only hears about repeated
	// polling. The kick text allows up to two status checks on the same run
	// (e.g. diagnosing a failed check), so two polls followed by stopping is
	// permitted behaviour, not a loop; report from 3, matching
	// ciPollNudgeThreshold (#14327).
	ciPollReportMinPolls = 3
	ciPollNudgeMessage   = "Stop polling CI. Do not run gh run watch/view, gh pr checks, or gh pr view --json statusCheckRollup again this turn: leave the PR as is and move to the next work-list item. The automerge sweep handles green PRs."
)

func (m *Manager) SendGitHubAPIBudgetNudge(name, message string) {
	m.mu.Lock()
	agent := m.agents[name]
	m.mu.Unlock()
	if agent == nil || message == "" {
		return
	}
	if m.tmuxSessionHasAttachedClientForAgent(agent) {
		return
	}
	m.logger.Warn("agent reached GitHub API budget, sending stop-polling nudge", "name", agent.Name)
	m.tmuxSendLiteralForAgent(agent, message)
	time.Sleep(textToEnterDelay)
	m.tmuxSendEntersForAgent(agent)
}

// ciPollCommandRe matches the CI-status commands the #9673 guard counts.
// Alongside `gh run watch|view|list` and `gh pr checks`, agents commonly
// poll their own PR's checks via `gh pr view --json statusCheckRollup` (and
// the rarer `gh pr status`) instead — those bypassed the guard entirely
// before this pattern was added, since neither contains "run" or "checks".
var ciPollCommandRe = regexp.MustCompile(`\bgh (?:run (?:watch|view|list)\b|pr checks\b|pr view\b[^` + "\n" + `]*\bstatusCheckRollup\b|pr status\b)`)

// ciPollProhibitionRe matches the tail of text that precedes a command name
// when the command is being forbidden rather than run ("no `gh run watch`",
// "do not run gh pr checks"). The kick prompt and policy text quote the
// polling commands exactly this way.
var ciPollProhibitionRe = regexp.MustCompile("(?i)\\b(?:no|not|never|don't|avoid|without)\\s+(?:\\w+\\s+)?[`'\"]*$")

// ciLogReadRe identifies diagnostic log reads, rather than CI-status polls.
var ciLogReadRe = regexp.MustCompile(`^gh run view\b[^\n;|&]*\s--log(?:-failed)?(?:=true)?(?:\s|$)`)
