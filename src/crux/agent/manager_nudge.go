package agent

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
)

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

// stallNudgeTailLines bounds the pane excerpt attached to an agent_stall
// self-report as scrubbed diagnostics.
const stallNudgeTailLines = 15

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

// disarmInferenceKickWatchdog clears the post-kick watchdog so no "continue"
// or action nudge follows the current kick. nudgeIfKickStalled returns early
// while lastInferKickAt is zero. Used for the idle bootstrap prompt, whose
// expected answer is prose with no tool call (#27106). Caller must hold m.mu.
func disarmInferenceKickWatchdog(agent *AgentProcess) {
	agent.lastInferKickAt = time.Time{}
	agent.lastInferKickPane = ""
	agent.lastInferKickVisible = ""
	agent.lastInferKickAnchor = ""
	agent.lastInferKickMarks = 0
	agent.lastInferKickBusyAt = time.Time{}
	agent.stallNudgeSent = false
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
		agent.lastWatchdogNudge = inferenceStallNudgeMessage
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
	agent.lastWatchdogNudge = inferenceActionNudgeMessage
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
