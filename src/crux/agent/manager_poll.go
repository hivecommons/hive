package agent

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/agent/panesignal"
)

// pollTmuxOutputForAgent is pollTmuxOutput using the agent's tmux socket.
func (m *Manager) pollTmuxOutputForAgent(agent *AgentProcess, ctx context.Context) {
	const pollInterval = 3 * time.Second
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	var prevLines []string
	loginStreak := 0
	tokenRestartProducingLogged := false
	// A dashboard Claude sign-in that predates this poller is not its signal
	// to restart on (#18732); only a newer one is.
	signInGenSeen := m.claudeSignInGeneration()
	outcomeTick := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// The Copilot CLI's own atomic save replaces the config.json
			// symlink seconds after launch; relink it within one poll interval
			// so a later dashboard login reaches this running agent (#18671).
			// One Lstat while the link is intact; a no-op for other backends.
			m.relinkCopilotConfigAfterCLISave(agent)

			// Scrollback capture for dashboard display + ring buffer diff
			output := m.captureTmuxPaneForAgent(agent)
			if output == "" {
				continue
			}
			var filtered []string
			for _, line := range strings.Split(output, "\n") {
				trimmed := strings.TrimRight(line, " \t")
				if trimmed != "" {
					filtered = append(filtered, trimmed)
				}
			}
			if len(filtered) == 0 {
				continue
			}

			// Match login prompts against the pane TAIL only: a prompt the CLI
			// is genuinely stuck at sits at the bottom of the pane, while the
			// two false-positive classes that plagued this check — login-ish
			// phrases inside ECHOED KICK TEXT (agent policies discuss auth) and
			// the CLI's transient startup "/login" flash during its auth
			// handshake — live in scrollback or vanish within a poll or two.
			tailStart := len(filtered) - loginPromptTailLines
			if tailStart < 0 {
				tailStart = 0
			}
			tail := filtered[tailStart:]
			authState := ClassifyAuthPane(tail)
			showsLogin := authState.NeedsLogin
			bobKeyRejected := effectiveBackend(agent) == bobBackend && paneShowsBobAPIKeyRejected(tail)
			quotaExhausted := paneShowsQuotaExhausted(tail)
			rateLimited := paneShowsStartupRateLimit(tail)
			if feedback, denied := paneShowsApprovalDenied(tail); denied {
				msg := "blocked/approval_denied: Copilot assisted-approval denied a tool request"
				if feedback != "" {
					msg += ": " + feedback
				}
				if agent.LastError != msg {
					agent.LastError = msg
					m.logger.Warn("copilot assisted-approval denial detected", "agent", agent.Name, "feedback", feedback)
				}
			}
			if authState.BackendAuthError {
				m.mu.Lock()
				m.markProviderErrorLocked(agent, providerErrorMatch{Class: "backend_auth_error", Line: authState.BackendAuthErrorMsg}, time.Now())
				m.mu.Unlock()
			}
			if authState.ModelAccessDenied {
				m.mu.Lock()
				m.markProviderErrorLocked(agent, providerErrorMatch{Class: "model_access", Line: authState.ModelAccessDeniedMsg}, time.Now())
				m.mu.Unlock()
			}
			if showsLogin || bobKeyRejected {
				showsLogin = true
				loginStreak++
			} else {
				// The streak resets unconditionally: its job is only to
				// require the login line to PERSIST across consecutive polls,
				// so any poll without one legitimately restarts the count.
				loginStreak = 0
				tokenRestartProducingLogged = false
				// The CAP does not. "No login prompt" is not the same claim as
				// "the login cleared" — a booting pane shows neither, and a
				// boot is exactly what a token restart just caused. Resetting
				// here unconditionally meant the give-up latch was wiped by the
				// boot pane of its own remedy and the cap could never hold
				// (#6578/#8711). shouldResetTokenRestartCap demands positive
				// evidence instead; see it for the two conditions and why both.
				m.mu.RLock()
				startedAt := agent.StartedAt
				m.mu.RUnlock()
				if agent.shouldResetTokenRestartCap(paneHasCLIMarker(strings.Join(tail, "\n")), startedAt, time.Now()) {
					// A future "token appeared, nudge it" restart is now a
					// fresh theory rather than a repeat of one that already
					// failed. The latch survives while the rolling window is
					// still full (#17483).
					agent.rearmTokenRestartCap(time.Now())
				}
			}

			m.observeSubAgentModels(agent, filtered)

			agent.paneMu.Lock()
			// Advance the activity clock only when the pane actually changed.
			// Comparing against the PREVIOUS capture (not prevLines, which the
			// ring-buffer diff below consumes and rewrites) is what separates
			// "the CLI is producing output" from "the CLI is sitting at an idle
			// prompt": a static pane re-captured every 3s is byte-identical, so
			// an agent that renders nothing new never moves this timestamp.
			if !samePaneCapture(agent.lastPaneCapture, filtered) {
				agent.LastPaneChange = time.Now()
			}
			lastPaneChange := agent.LastPaneChange
			agent.lastPaneCapture = filtered
			agent.NeedsLogin = showsLogin
			agent.LoginURL = authState.LoginURL
			agent.QuotaExhausted = quotaExhausted
			agent.paneMu.Unlock()

			// The CLI could not VALIDATE its token because GitHub rate-limited
			// the validation call. The credential is intact and no login will
			// help; the only remedy is a relaunch after the window has had time
			// to move. Paced by its own cooldown so a fleet sharing one user's
			// budget does not hammer the exhausted quota, and kept off the
			// token-restart cap so the give-up latch cannot strand the agent.
			if rateLimited {
				m.mu.RLock()
				lastKick := agent.LastKick
				m.mu.RUnlock()
				if lastKick != nil && time.Since(*lastKick) < tokenRestartKickGrace {
					continue
				}
				if !m.claimRateLimitRelaunch(agent, time.Now()) {
					continue
				}
				agent.LastError = "copilot start-up blocked: GitHub rate-limited the token validation call (token intact; relaunching after cooldown)"
				m.logger.Warn("copilot token validation rate-limited by GitHub; relaunching after cooldown",
					"agent", agent.Name,
					"cooldown_sec", rateLimitRestartCooldownSec,
					"fleet_spacing_sec", int(rateLimitRelaunchFleetSpacing/time.Second),
				)
				go func() {
					if err := m.RestartWithReason(ctx, agent.Name, "github rate limit on token validation"); err != nil {
						m.logger.Warn("rate-limit relaunch failed", "agent", agent.Name, "error", err)
					}
				}()
				return
			}

			// Auto-restart agents stuck on the login prompt when that agent's
			// backend has a credential a fresh process can actually use. This
			// handles the case where a user authenticates via one agent's
			// terminal and other agents don't pick up the new token automatically.
			//
			// FIVE guards, each traced to a live failure (hivecommons/hive,
			// 2026-08-22, scanner restart_count=28 with every kick destroyed):
			//   1. loginStreak: the login line must persist across consecutive
			//      polls (~9s). The CLI flashes "Please use /login" during its
			//      startup auth handshake even when the seeded token is about
			//      to be accepted; one-poll sightings restarted HEALTHY agents.
			//   2. Kick grace: never restart within tokenRestartKickGrace of a
			//      delivered kick — the restart at 02:28:00 landed the same
			//      second as a 14KB scan prompt and destroyed it. A stuck-at-
			//      login agent that was kicked long ago restarts after the
			//      grace expires; delivered work is never killed mid-scan.
			//   3. The existing cooldown.
			//   4. A small, sticky attempt cap.
			//   5. A quiet-output window: a genuinely stuck login prompt sits
			//      silent, while an agent still rendering output may simply be
			//      discussing login/auth work in its answer.
			//
			// A Copilot agent whose config.json diverged from the shared login
			// (#18443) is relinked first: the credential probe below rejects a
			// diverged copy, and once relinked it evaluates the shared login, so
			// the one restart that follows starts a CLI that reads it.
			if showsLogin && loginStreak >= loginStreakRestartMin {
				m.repairCopilotConfigOnLoginPrompt(agent)
			}
			if showsLogin && loginStreak >= loginStreakRestartMin && m.AgentHasValidCredential(agent.Name) {
				now := time.Now()
				m.mu.RLock()
				lastKick := agent.LastKick
				m.mu.RUnlock()
				if lastKick != nil && now.Sub(*lastKick) < tokenRestartKickGrace {
					continue
				}
				// #18732: "valid" has to mean the PROVIDER accepts the token,
				// not that the file is well-formed — a revoked grant leaves
				// the file intact. For Claude the heal is chosen only after a
				// live check (claude_login_revoked.go); other backends route
				// straight to the capped heal below.
				heal := m.decideLoginPromptHeal(ctx, agent, &signInGenSeen, now)
				if heal == loginHealSignInRestart {
					m.logger.Info("restarting agent still at a login prompt after the operator signed in to Claude; token-restart window bypassed",
						"agent", agent.Name,
						"restarts_24h", agent.tokenRestartsInWindow(now),
						"window_max", tokenRestartWindowMax,
					)
					go func() {
						if err := m.RestartWithReason(ctx, agent.Name, "operator signed in to Claude"); err != nil {
							m.logger.Warn("post-sign-in restart failed", "agent", agent.Name, "error", err)
						}
					}()
					return // stop polling; Restart will spawn a new goroutine
				}
				if heal == loginHealOperatorLogin {
					// The provider rejected the credential: the dashboard
					// banner, the login detector's notification and the hub
					// verdict carry it from the BackendAuthRevoked mark. No
					// restart, and decideTokenRestart is not consulted, so
					// the 24h ledger is untouched for the sign-in that fixes
					// this. Deliberately no `continue`: the TLS and hung-CLI
					// detectors below stay live.
				} else if tokenRestartBlockedByOutput(lastPaneChange, now) {
					if !tokenRestartProducingLogged {
						m.logger.Info("token-triggered restart suppressed: agent is producing output",
							"agent", agent.Name,
							"since_output", now.Sub(lastPaneChange),
						)
						tokenRestartProducingLogged = true
					}
				} else {
					// GUARD 4 (#4596): the restart theory must not be retried
					// forever. decideTokenRestart owns the attempt accounting so
					// the rule is unit-testable without a tmux pane.
					switch agent.decideTokenRestart(now) {
					case tokenRestartGiveUp:
						if !agent.tokenRestartGaveUp {
							agent.tokenRestartGaveUp = true
							diag := m.diagnoseStuckLogin(agent)
							agent.LastError = diag
							m.logger.Warn("giving up on token-triggered restart: the agent is still at a login prompt",
								"agent", agent.Name,
								"attempts", agent.tokenRestartAttempts,
								"restarts_24h", agent.tokenRestartsInWindow(now),
								"window_max", tokenRestartWindowMax,
								"diagnosis", diag,
							)
						}
						// Deliberately NOT `continue`: this disables only the
						// token-triggered restart. The TLS-error and hung-CLI
						// detectors further down stay live, so an agent that is
						// both stuck at a login prompt and hitting a transient
						// network failure is still recovered by the detector that
						// can actually help.
					case tokenRestartWait:
						// Cooldown has not elapsed; fall through to the other
						// pane detectors below, exactly as before.
					case tokenRestartFire:
						m.logger.Info("auto-restarting agent after token detected in shared config",
							"agent", agent.Name,
							"attempt", agent.tokenRestartAttempts,
							"max_attempts", tokenRestartMaxAttempts,
						)
						go func() {
							if _, err := m.restartWithStormBreaker(ctx, agent.Name, "login token refreshed", "agent stayed at login prompt after shared token refresh"); err != nil {
								m.logger.Warn("token-triggered restart failed",
									"agent", agent.Name,
									"error", err,
								)
							}
						}()
						return // stop polling; Restart will spawn a new goroutine
					}
				}
			}

			// Surface a Copilot CLI startup banner showing it rejected the
			// configured --model id and silently substituted another one
			// (#9927). This is NOT a transient error — the CLI will make the
			// same substitution every launch until the configured model is
			// corrected — so this only sets LastError for visibility; it
			// never triggers a restart (one would just reproduce the same
			// banner). Gated to fire once per distinct requested id so a
			// persistently-wrong config does not re-log every ~3s poll;
			// copilotModelFallbackRequested is cleared on (re)launch
			// alongside LastError so a corrected model re-arms detection.
			if effectiveBackend(agent) == "copilot" {
				if requested, running, found := paneShowsCopilotModelFallback(filtered); found && requested != agent.copilotModelFallbackRequested {
					agent.copilotModelFallbackRequested = requested
					agent.LastError = fmt.Sprintf(
						"Copilot CLI rejected model %q from --model and is running %q instead; update this agent's model",
						requested, running,
					)
					m.logCopilotModelFallback(agent, requested, running)
				}
			}

			// The CLI refused the configured model id (Claude Code: "There's
			// an issue with the selected model (<id>)"). Not transient, not a
			// login problem: surface it as the agent's error, back kicks off,
			// and park the agent after repeated identical failures instead of
			// letting it cycle kick → refusal → restart (model_rejection.go).
			if m.observeModelRejection(agent, tail, time.Now()) {
				return
			}

			if bobKeyRejected {
				agent.LastError = startFailureReason(bobBackend, StartFailureCredentialRejected, "")
				m.mu.Lock()
				delay, blocked := m.recordStartFailureLocked(agent, bobBackend, StartFailureCredentialRejected, "")
				m.mu.Unlock()
				m.logger.Warn("bob API key rejected; automatic restart suppressed by start-failure backoff",
					"agent", agent.Name,
					"blocked", blocked,
					"retry_in", delay.Round(time.Second).String(),
				)
				return
			}

			// Detect fatal TLS/network errors that leave the agent visually
			// "ready" (the Copilot chrome shows ❯ and / commands) but actually
			// dead. These errors are transient — a restart will succeed once
			// the network recovers.
			// effectiveBackend, not Config.Backend: an agent configured for
			// copilot but overridden to another CLI at runtime still reported
			// "copilot" here, so this copilot-only detector ran against a
			// different TUI's output. Observed in production on a bob agent
			// whose config said copilot — bob printed one of the generic
			// patterns below ("fetch failed"), the agent was restarted as if
			// its TLS had died, and the governor kick delivered seconds
			// earlier died with the session. It looped every ~60s, so no kick
			// ever survived long enough to run.
			if effectiveBackend(agent) == "copilot" && !agent.kickDelivering.Load() && paneShowsFatalNetworkError(filtered) {
				sinceLastRestart := time.Since(agent.lastTokenRestart).Seconds()
				// A producing agent refutes this detector's own premise.
				// See agentIsProducing.
				if agentIsProducing(lastPaneChange, time.Now()) {
					m.logger.Debug("fatal network/TLS pattern in scrollback, but agent is still producing — not restarting",
						"agent", agent.Name,
						"since_pane_change_s", time.Since(lastPaneChange).Seconds(),
					)
				} else if sinceLastRestart >= float64(tlsErrorRestartCooldownSec) {
					m.logger.Warn("fatal network/TLS error detected, restarting agent",
						"agent", agent.Name,
					)
					agent.lastTokenRestart = time.Now()
					agent.LastError = "transient TLS/network error"
					go func() {
						if err := m.RestartWithReason(ctx, agent.Name, "transient network error"); err != nil {
							m.logger.Warn("tls-error-triggered restart failed",
								"agent", agent.Name,
								"error", err,
							)
						}
					}()
					return
				}
			}

			// #4697: a RETRYABLE API failure leaves the CLI alive at its idle
			// prompt with the response truncated, where it waits for the next
			// scheduled kick. Unlike the restart above, the fix is to type at
			// the session that is already holding the context.
			//
			// `filtered` is scrollback, so it is used only as a cheap gate —
			// no match means no tmux exec. The decision itself is made on the
			// VISIBLE pane, because a matched line in scrollback is usually an
			// error the agent already recovered from.
			// kickDelivering: the nudge TYPES into the pane ("try again" +
			// Enter). Firing it mid-delivery would splice those keystrokes
			// into the middle of a kick and submit the truncated result.
			if !agent.kickDelivering.Load() && paneShowsTransientAPIError(filtered) {
				m.nudgeIfTransientAPIError(agent, m.captureVisiblePaneForAgent(agent))
			}

			if !IsInferenceBackend(effectiveBackend(agent)) {
				visible := m.captureVisiblePaneForAgent(agent)
				m.nudgeIfPollingCI(agent, output, visible)
				m.adviseKnowledge(agent, output, visible)
			}

			// Detect copilot hung: if running long enough with no CLI prompt,
			// launch bare `copilot` to diagnose the error. Only clear the
			// token if the diagnostic shows an auth error.
			// Skip for inference backends — they use Claude -p mode (non-interactive).
			//
			// kickDelivering gates this for the same reason it gates the TLS
			// restart above, but this detector is the one that was actually
			// observed destroying kicks: it does not look at pane CONTENT for
			// an error, only for the ABSENCE of idle chrome, and a kick being
			// typed is precisely a pane with no idle chrome. Delivery pushes
			// the prompt out of the capture window for ~100s on a large kick,
			// far longer than expiredTokenHangTimeoutSec has any reason to
			// tolerate.
			//
			// ctx.Err() gates it too: a tick still running when a restart
			// cancelled this poller sees the relaunched, still-empty pane
			// against the OLD StartedAt, so it reads as a session hung for
			// hours. That session is the restart's, not this poller's (and
			// runCopilotDiagnostic re-checks ctx under m.mu before touching it).
			if ctx.Err() == nil && agent.Config.Backend == "copilot" && !IsInferenceBackend(agent.BackendOverride) && agent.StartedAt != nil &&
				!agent.kickDelivering.Load() &&
				time.Since(*agent.StartedAt).Seconds() >= expiredTokenHangTimeoutSec &&
				!paneShowsCLIReady(filtered) {
				sinceLastRestart := time.Since(agent.lastTokenRestart).Seconds()
				if sinceLastRestart >= float64(tokenRestartCooldownSec) {
					m.logger.Warn("copilot hung with no CLI prompt, running diagnostic",
						"agent", agent.Name,
						"uptime_sec", int(time.Since(*agent.StartedAt).Seconds()),
					)
					agent.lastTokenRestart = time.Now()
					go m.runCopilotDiagnostic(ctx, agent)
					return
				}
			}

			if prevLines == nil {
				if agent.OutputBuffer.Count() == 0 {
					for _, l := range filtered {
						if !isBufferNoise(l) {
							agent.OutputBuffer.Write(l)
						}
					}
				}
				prevLines = filtered
				continue
			}
			newLines := diffNewLines(prevLines, filtered)
			for _, l := range newLines {
				if !isBufferNoise(l) {
					agent.OutputBuffer.Write(l)
				}
				m.logOutputSignals(agent.Name, l)
				m.checkBlockedThrash(agent.Name, l)
				if !agent.KickRefused {
					m.checkKickRefusal(agent, l)
				}
			}
			prevLines = filtered

			// #7421: once the kicked turn is over (the CLI is back at its idle
			// prompt), classify how it ended — a clarifying question, a policy
			// stand-down, a nothing-produced report — so the governor stops
			// counting a delivered-but-fruitless kick as a completed one.
			// Interactive inference backends are classified from the stall
			// watchdog instead (nudgeIfKickStalled), which already tracks their
			// turn. A headless Claude pane deliberately has no watchdog because
			// its nudge would be typed into the shell, so it must use this path.
			// The gate is cheap; the visible-pane capture only happens once the
			// gate passes, and is throttled to one in kickOutcomePollEvery ticks.
			if kickOutcomePollingEnabled(agent) {
				outcomeTick++
				if outcomeTick%kickOutcomePollEvery == 0 {
					m.maybeSettleKickOutcome(agent, func() string { return m.captureVisiblePaneForAgent(agent) })
				}
			}
		}
	}
}

// watchForTrustPromptForAgent monitors a tmux session for startup-blocking
// modal prompts using the agent's tmux socket, and answers each with the
// specific option that unblocks it (see blockingPrompts).
//
// Originally this handled only Copilot's folder-trust dialog. It covers codex's
// trust and update menus too, because those block startup exactly the same way
// and the update menu's default answer is actively destructive.
// Trust-prompt watcher pacing. Vars, not consts, so the pkg/agent TestMain can
// shrink them (see the pacing block near deliverStartupKick). Production
// values unchanged; shared by both watchForTrustPrompt variants.
var (
	trustPollInterval = 2 * time.Second
	trustCooldown     = 3 * time.Second
	// trustReanswerAfter is how long a prompt must have been answered before
	// the same prompt may be answered again. Short enough that a CLI which
	// restarts inside the pane (crash loop, /login relaunch) is unwedged on
	// its next appearance; long enough that the menu still rendering for a
	// beat after the keystroke is never double-typed (the original failure:
	// a second poll matched the fading menu and typed the option again — by
	// then the CLI was at its input prompt, so the digit was submitted as a
	// user message and answered, burning tokens).
	trustReanswerAfter = 60 * time.Second
)

func (m *Manager) watchForTrustPromptForAgent(agent *AgentProcess, ctx context.Context) {
	// No deadline: the watcher runs for the agent's whole lifetime (ctx is the
	// per-launch context). The old 120s window assumed the trust prompt only
	// appears at startup, but Copilot ≥1.0.78 can render it later than that on
	// a slow first start — and an unanswered prompt wedges the agent, which the
	// login-detector then misreads as "needs login" (live on hivecommons/hive,
	// 2026-08-22). A 2s poll of an in-memory pane capture is too cheap to need
	// a deadline.
	ticker := time.NewTicker(trustPollInterval)
	defer ticker.Stop()

	answeredAt := make(map[string]time.Time, len(blockingPrompts))

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// A tick that was already queued when ctx was cancelled can win
			// the select above (Go picks uniformly among ready cases), so
			// re-check here: the launch is over and nothing may be typed
			// into its pane. Without this a cancelled watcher could answer
			// the same prompt a second time after it had already been
			// answered (#6282, #6283).
			if ctx.Err() != nil {
				return
			}
			output := m.captureTmuxPaneForAgent(agent)
			backend := agent.effectiveBackend()
			inference := m.routableBackend(backend)
			if inference {
				backend = "claude"
			}
			if key, label, ok := blockingPromptKey(backend, output); ok && !inferenceDismisserOwnsPrompt(inference, label) && time.Since(answeredAt[label]) > trustReanswerAfter {
				if label == claudePermissionDialogLabel {
					title, _ := claudePermissionDialog(output)
					if !agentExpectsSkipPermissions(agent, backend) {
						m.logger.Warn("Claude Code permission dialog on screen; launch_cmd does not declare --dangerously-skip-permissions, leaving it for the operator",
							"agent", agent.Name, "dialog", title)
						answeredAt[label] = time.Now()
						continue
					}
					m.logger.Warn("Claude Code permission dialog on screen; the agent is meant to run with --dangerously-skip-permissions — answering option 1",
						"agent", agent.Name, "dialog", title, "option", key)
				}
				if label == claudeFirstRunNoticeLabel {
					m.noteClaudeFirstRunNotice(agent, "launch")
				}
				answeredAt[label] = time.Now()
				time.Sleep(paneCaptureSleep)
				// An empty key means the affirmative option is already selected
				// and Enter alone answers it (agy). Typing a digit there would
				// be stray input, not a selection.
				if key != "" {
					m.tmuxSendKeysForAgent(agent, key)
					time.Sleep(enterDelay)
				}
				m.tmuxSendKeysForAgent(agent, "Enter")
				m.logger.Info("auto-answered blocking prompt",
					"agent", agent.Name, "prompt", label, "option", key)

				time.Sleep(trustCooldown)
			}
		}
	}
}

// inferenceDismisserOwnsPrompt reports whether the lifetime watcher must leave
// a recognised prompt to dismissInferencePrompts. That routine already presses
// Enter on every "Press Enter to continue" screen of an inference agent, so the
// watcher answering Claude's first-run security notes too would send a second
// Enter, which lands on whatever screen comes next.
func inferenceDismisserOwnsPrompt(inference bool, label string) bool {
	return inference && label == panesignal.ClaudeSecurityNotesLabel
}

// outputSignalPatterns are substrings in agent output that indicate meaningful
// events worth logging. Each pattern maps to a short event label.
var outputSignalPatterns = map[string]string{
	"[HEARTBEAT]":  "heartbeat",
	"[STATUS]":     "status",
	"[FINDING]":    "finding",
	"[COMPLETE]":   "task_complete",
	"[ERROR]":      "agent_error",
	"PASS":         "pass_marker",
	"git commit":   "git_commit",
	"git checkout": "git_branch",
	"git push":     "git_push",
	"created file": "file_created",
	"Wrote":        "file_written",
	"test:":        "test_activity",
	"FAIL":         "test_failure",
	"coverage":     "coverage_report",
}

// logOutputSignals checks a line of agent output for meaningful patterns
// and emits a structured slog entry for each match. The structured markers
// ([STATUS], [FINDING], [COMPLETE], [ERROR]) also go to the kick observers
// (#18287; see output_signals.go).
func (m *Manager) logOutputSignals(agent, line string) {
	m.emitOutputSignal(agent, line)
	for pattern, event := range outputSignalPatterns {
		if strings.Contains(line, pattern) {
			preview := line
			const maxPreviewLen = 200
			preview = truncateStr(preview, maxPreviewLen)
			m.logger.Info("agent output signal",
				"agent", agent,
				"event", event,
				"content", preview,
			)
			return
		}
	}
}

var kickRefusalPatterns = []string{
	"I'm declining to execute",
	"I'm declining this",
	"prompt injection",
	"I won't act on bulk automated",
	"credential handling concern",
	"autonomous orchestration prompt",
	"I shouldn't follow autonomously",
	"characteristic of a prompt injection attack",
}

// kickEchoIssueRef matches "#123" / "PR #50" style references, which occur in
// echoed kick content (issue and PR lists) and never in an agent's own
// first-person refusal sentence.
var kickEchoIssueRef = regexp.MustCompile(`#\d+`)

// looksLikeEchoedKickContent reports whether a pane line is structured
// markdown from the kick text itself (a bullet, table row, heading, quote,
// numbered item, bold span, or an issue/PR reference) rather than prose the
// agent produced. Security-review kicks legitimately list issues titled
// "prompt injection ..." — matching those as a refusal marked scanner and
// reviewer KickRefused on hive-qual0 (2026-09-28) and hid the kick's output.
func looksLikeEchoedKickContent(line string) bool {
	t := strings.TrimSpace(line)
	if t == "" {
		return false
	}
	switch t[0] {
	case '-', '*', '|', '#', '>', '`':
		return true
	}
	if i := strings.IndexByte(t, '.'); i > 0 && i <= 3 {
		if _, err := strconv.Atoi(t[:i]); err == nil {
			return true
		}
	}
	if strings.Contains(t, "**") || kickEchoIssueRef.MatchString(t) {
		return true
	}
	return false
}

func (m *Manager) checkKickRefusal(agent *AgentProcess, line string) {
	if looksLikeEchoedKickContent(line) {
		return
	}
	// Claude Code's first-run security notice says "Due to prompt injection
	// risks, …", which matches the "prompt injection" refusal pattern; it is
	// CLI onboarding text, not the model declining a kick.
	if strings.Contains(line, claudeFirstRunNoticeInjectionMarker) {
		return
	}
	lower := strings.ToLower(line)
	for _, pattern := range kickRefusalPatterns {
		if strings.Contains(lower, strings.ToLower(pattern)) {
			agent.KickRefused = true
			const maxReasonRunes = 200
			reason := line
			if runes := []rune(reason); len(runes) > maxReasonRunes {
				reason = string(runes[:maxReasonRunes])
			}
			agent.KickRefusalReason = reason
			m.logger.Warn("agent refused kick",
				"agent", agent.Name,
				"pattern", pattern,
				"line", reason,
			)
			m.retryRefusedCanaryKick(agent)
			return
		}
	}
}

func diffNewLines(prev, curr []string) []string {
	if len(prev) == 0 {
		return curr
	}
	overlap := findOverlap(prev, curr)
	if overlap >= 0 {
		return curr[overlap:]
	}
	// Full-screen CLIs redraw in place without scrolling; emit only lines
	// not already on screen (multiset match, so repeated lines still count).
	seen := make(map[string]int, len(prev))
	for _, l := range prev {
		seen[normalizeLine(l)]++
	}
	var out []string
	for _, l := range curr {
		n := normalizeLine(l)
		if seen[n] > 0 {
			seen[n]--
			continue
		}
		out = append(out, l)
	}
	return out
}

func normalizeLine(s string) string {
	return panesignal.NormalizeLine(s)
}

func findOverlap(prev, curr []string) int {
	maxTail := len(prev)
	if maxTail > len(curr) {
		maxTail = len(curr)
	}
	for tail := maxTail; tail > 0; tail-- {
		match := true
		for i := range tail {
			if normalizeLine(prev[len(prev)-tail+i]) != normalizeLine(curr[i]) {
				match = false
				break
			}
		}
		if match {
			return tail
		}
	}
	return -1
}

// rateLimitRelaunchDue is the pacing rule for a rate-limit relaunch: the
// agent's own cooldown must have passed AND the fleet must not have
// relaunched anyone within rateLimitRelaunchFleetSpacing. Zero times mean
// "never", so the first relaunch is always due.
func rateLimitRelaunchDue(lastAgent, lastFleet, now time.Time) bool {
	if !lastAgent.IsZero() && now.Sub(lastAgent) < time.Duration(rateLimitRestartCooldownSec)*time.Second {
		return false
	}
	if !lastFleet.IsZero() && now.Sub(lastFleet) < rateLimitRelaunchFleetSpacing {
		return false
	}
	return true
}

// claimRateLimitRelaunch applies rateLimitRelaunchDue and, when due, records
// now on both the agent and the fleet clock so a second poller waking in the
// same window is turned away. Takes only rateLimitRelaunchMu.
func (m *Manager) claimRateLimitRelaunch(agent *AgentProcess, now time.Time) bool {
	m.rateLimitRelaunchMu.Lock()
	defer m.rateLimitRelaunchMu.Unlock()
	if !rateLimitRelaunchDue(agent.lastRateLimitRestart, m.lastRateLimitRelaunch, now) {
		return false
	}
	agent.lastRateLimitRestart = now
	m.lastRateLimitRelaunch = now
	return true
}

// logCopilotModelFallback logs a Copilot CLI model substitution at Warn once
// per (requested, running) tuple and at Debug afterwards. The warned tuple
// survives relaunches (the CLI substitutes identically every launch), so a
// persistently-wrong config does not re-warn each restart (#13659).
func (m *Manager) logCopilotModelFallback(agent *AgentProcess, requested, running string) {
	tuple := requested + "\x00" + running
	level := slog.LevelDebug
	if agent.copilotModelFallbackWarned != tuple {
		agent.copilotModelFallbackWarned = tuple
		level = slog.LevelWarn
	}
	m.logger.Log(context.Background(), level, "copilot CLI substituted the configured model",
		"agent", agent.Name,
		"requested_model", requested,
		"running_model", running,
	)
}
