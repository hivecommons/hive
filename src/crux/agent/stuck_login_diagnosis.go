package agent

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/claude"
)

// logTokenRestartGiveUp latches the token-restart give-up, records the
// diagnosis as the agent's LastError and logs the WARN that feeds the
// agent_login_restart_gave_up selfreport.
//
// The WARN carries the evidence a reader of that report cannot fetch
// (#23412): the login line the detector matched and a bounded tail of the
// pane it was matched in. The diagnosis alone ended in "check the CLI's own
// output in the agent terminal", which nobody triaging a fleet report can
// open, so a report whose credential files both look correct said nothing
// about what the CLI actually printed. The slog feed scrubs and bounds the
// attributes before storage; `token=` query values are redacted here as well
// because the local log line is not stored through that feed.
func (m *Manager) logTokenRestartGiveUp(agent *AgentProcess, tail []string, now time.Time) {
	agent.tokenRestartGaveUp = true
	diag := m.diagnoseStuckLogin(agent)
	agent.LastError = diag
	loginLine, _ := loginPromptLine(tail)
	m.logger.Warn("giving up on token-triggered restart: the agent is still at a login prompt",
		"agent", agent.Name,
		"backend", effectiveBackend(agent),
		"attempts", agent.tokenRestartAttempts,
		"restarts_24h", agent.tokenRestartsInWindow(now),
		"window_max", tokenRestartWindowMax,
		"login_line", redactTokenQueryValues(strings.TrimSpace(loginLine)),
		"diagnosis", diag,
		"pane_tail", redactTokenQueryValues(truncateTail(strings.Join(tail, "\n"), startupKickDropPaneTailRunes)),
	)
}

// claudeProviderCheckSentence states the provider's last live verdict on
// credPath (#18732's per-file cache), so a diagnosis of "both files look
// correct" also says whether the server accepted the token, could not be
// asked, or has not been asked. It reports only what the cache recorded and
// draws no conclusion from it.
func (m *Manager) claudeProviderCheckSentence(credPath string) string {
	m.mu.RLock()
	var verdict claude.CredentialVerdict
	var detail string
	checked := false
	if entry := m.claudeLogin.verified[credPath]; entry != nil && !entry.at.IsZero() {
		verdict, detail, checked = entry.verdict, entry.detail, true
	}
	m.mu.RUnlock()
	if !checked {
		return " No live provider check of this credential is on record."
	}
	if detail == "" {
		return fmt.Sprintf(" The provider's last live check of this credential was %s.", verdict)
	}
	return fmt.Sprintf(" The provider's last live check of this credential was %s (%s).", verdict, detail)
}

// diagnoseStuckLogin explains why an agent is still sitting at a login prompt
// after the token-triggered restart has been tried and has not worked.
//
// It exists because that state is genuinely unreadable from the outside. The
// operator sees an ordinary login menu — byte-identical to the one a
// never-authenticated agent shows — while every file-level check hive performs
// reports success. #4596 burned several rounds of investigation on exactly this
// (including two retractions), and the thing that would have shortened it is a
// single line naming which of the two Claude auth files is the problem.
//
// The message is written for whoever reads the container log or the agent's
// LastError in the dashboard, so it says what was observed, what it means, and
// what will not fix it. It never claims more than it measured: where the
// session state cannot be classified it says so rather than guessing.
func (m *Manager) diagnoseStuckLogin(agent *AgentProcess) string {
	backend := effectiveBackend(agent)
	uid := agent.UID
	home := AgentHome(agent.Name, uid, backend)

	// Only claude splits auth across a token file and a session-state file, so
	// only claude gets the specific diagnosis. Everything else gets an honest
	// generic one rather than a claude-shaped guess.
	if backend != "claude" {
		return fmt.Sprintf(
			"still at a login prompt after %d restarts with a valid shared credential present; "+
				"restarting does not clear it, so the agent needs an interactive login "+
				"(backend %q, HOME %q)",
			tokenRestartMaxAttempts, backend, home)
	}

	// HasUsableToken, matching the gate the heal itself used to get here
	// (configHasTokens): the diagnosis must describe the credential the
	// restarts were attempted against, and a routinely-expired-but-refreshable
	// one is a credential those restarts could legitimately have used.
	credPath := ""
	credValid := false
	for _, p := range agentClaudeCredentialPaths(agent.Name, uid, backend) {
		if claude.HasUsableToken(p) {
			credPath, credValid = p, true
			break
		}
	}

	session := inspectClaudeSession(claudeSessionFile(home))

	switch {
	case credValid && session.State == claudeSessionSkeleton:
		// The #4596 signature. Both halves measured, so this can be stated
		// plainly rather than hedged.
		return fmt.Sprintf(
			"credential at %s is present and valid, but the Claude session state at %s carries no "+
				"signed-in identity (%s missing), so the CLI re-runs onboarding and shows the login menu. "+
				"Restarting cannot fix this — it re-reads the same file. Interactive-auth agents share "+
				"HOME %s while running under per-agent UIDs, and Claude Code rewrites .claude.json "+
				"wholesale, so another agent starting up can overwrite a signed-in state. "+
				"See hivecommons/hive#4596",
			credPath, session.Path, claudeOAuthAccountKey, home)

	case credValid && session.State == claudeSessionUnreadable:
		// Unreadable means unreadable BY THE HIVE PROCESS. Under the
		// per-agent home layout that is the NORMAL state of a healthy
		// signed-in agent — the CLI rewrites its session file agent-owned at
		// 0600, which the hive user cannot read — so nothing about the
		// agent's own view can be concluded from here. An earlier version of
		// this message claimed the CLI itself could not load the identity,
		// and that claim sent a real investigation down a permissions
		// rabbit hole on a file the agent could read fine.
		return fmt.Sprintf(
			"credential at %s is present and valid, but the Claude session state at %s is not readable "+
				"by the hive process (normal when the agent's CLI owns it at 0600), so whether it carries "+
				"a signed-in identity cannot be determined from here — the agent itself may read it fine. "+
				"Check the agent terminal before treating this as a permission problem. "+
				"See hivecommons/hive#4596.",
			credPath, session.Path) + m.claudeProviderCheckSentence(credPath)

	case credValid && session.State == claudeSessionSignedIn:
		// Both files look right, so the cause is elsewhere (a CLI that read
		// them before they were written, an expired-but-parseable token the
		// server rejects, a version that changed the schema). Say exactly
		// that instead of inventing a mechanism.
		return fmt.Sprintf(
			"credential at %s is valid and the session state at %s carries a signed-in identity, yet the "+
				"agent is still at a login prompt after %d restarts. Both files look correct, so the cause "+
				"is not on-disk state; check the CLI's own output in the agent terminal (the give-up log line "+
				"carries the login line the detector matched and the pane tail).",
			credPath, session.Path, tokenRestartMaxAttempts) + m.claudeProviderCheckSentence(credPath)

	case credValid:
		return fmt.Sprintf(
			"credential at %s is present and valid, but the Claude session state at %s could not be "+
				"classified (%s). The agent is still at a login prompt after %d restarts.",
			credPath, session.Path, session.State, tokenRestartMaxAttempts) + m.claudeProviderCheckSentence(credPath)

	default:
		// configHasTokens() gated the restart on the SHARED path, which this
		// agent may not resolve to. Worth naming: it is why the restart fired
		// for an agent that has no credential of its own.
		return fmt.Sprintf(
			"no valid credential found for this agent (searched %v) although a shared credential exists; "+
				"the agent needs an interactive login. Session state at %s is %s",
			agentClaudeCredentialPaths(agent.Name, uid, backend), session.Path, session.State)
	}
}

// tokenRestartAction is what the pane poller should do about an agent sitting
// at a login prompt while a valid shared credential exists.
type tokenRestartAction int

const (
	// tokenRestartWait — the cooldown has not elapsed yet. Do nothing.
	tokenRestartWait tokenRestartAction = iota
	// tokenRestartFire — issue a restart. The attempt has already been
	// recorded by decideTokenRestart, so the caller must actually restart.
	tokenRestartFire
	// tokenRestartGiveUp — the restart theory has failed
	// tokenRestartMaxAttempts times; stop restarting and diagnose instead.
	tokenRestartGiveUp
)

// decideTokenRestart records and answers whether to issue another
// token-triggered restart.
//
// Split out of pollTmuxOutputForAgent so the rule can be tested without a tmux
// pane: the loop it guards only reaches this point after a real pane capture,
// which made the previous inline version reachable only in production. The
// accounting lives here (not in the caller) so "decided to fire" and "counted
// an attempt" cannot drift apart — the bug this guards against is precisely an
// attempt that is retried without ever being counted.
//
// Caller holds no lock; these fields belong to this agent's pane poller, the
// same goroutine that owns lastTokenRestart.
func (a *AgentProcess) decideTokenRestart(now time.Time) tokenRestartAction {
	if a.tokenRestartAttempts >= tokenRestartMaxAttempts {
		return tokenRestartGiveUp
	}
	if a.tokenRestartsInWindow(now) >= tokenRestartWindowMax {
		return tokenRestartGiveUp
	}
	if now.Sub(a.lastTokenRestart).Seconds() < float64(tokenRestartCooldownSec) {
		return tokenRestartWait
	}
	a.recordTokenRestart(now)
	return tokenRestartFire
}

// recordTokenRestart books one token-triggered restart: the attempt counter,
// the cooldown clock and the rolling 24h ledger all move together. Shared by
// decideTokenRestart and the operator-sign-in restart (#18732), which fires
// outside the cap but must still be counted against the fresh ledger.
func (a *AgentProcess) recordTokenRestart(now time.Time) {
	a.tokenRestartAttempts++
	a.lastTokenRestart = now
	a.tokenRestartFiredAt = append(a.tokenRestartFiredAt, now)
	// A fresh attempt is a new theory: if this episode also fails, the
	// give-up diagnosis must log again, once.
	a.tokenRestartGaveUp = false
}

// rearmTokenRestartCap is the poller's per-boot re-arm: it zeroes the attempt
// counter but keeps the give-up latch while the rolling window ledger would
// make decideTokenRestart give up again straight away. Clearing it
// unconditionally made every pane flap (login line gone, then back) re-run the
// give-up WARN and diagnosis, once per flap rather than once per episode
// (#17483). The ledger itself is deliberately not reset: that would re-enable
// the restart storm the window ended (#6578).
func (a *AgentProcess) rearmTokenRestartCap(now time.Time) {
	a.tokenRestartAttempts = 0
	if a.tokenRestartsInWindow(now) < tokenRestartWindowMax {
		a.tokenRestartGaveUp = false
	}
}

// tokenRestartsInWindow prunes the rolling ledger to tokenRestartWindow and
// returns how many token-triggered restarts fired inside it.
func (a *AgentProcess) tokenRestartsInWindow(now time.Time) int {
	cutoff := now.Add(-tokenRestartWindow)
	kept := a.tokenRestartFiredAt[:0]
	for _, at := range a.tokenRestartFiredAt {
		if at.After(cutoff) {
			kept = append(kept, at)
		}
	}
	a.tokenRestartFiredAt = kept
	return len(kept)
}

// clearTokenRestartCap is the operator-facing reset: it re-arms the per-boot
// cap, the give-up latch AND the rolling window ledger together, so a reset
// or resume genuinely allows the heal to run again. The poller's own re-arm
// (rearmTokenRestartCap) deliberately leaves the ledger alone and keeps the
// latch while the ledger is full.
func (a *AgentProcess) clearTokenRestartCap() {
	a.tokenRestartAttempts = 0
	a.tokenRestartGaveUp = false
	a.tokenRestartFiredAt = nil
}

// tokenRestartBlockedByOutput answers whether a token-triggered login restart
// should be vetoed because the pane is still changing. A genuinely stuck login
// prompt is silent; recent output means the login text may be the agent's own
// work, not the CLI awaiting authentication. Zero means the poller has no
// output-change observation yet, so it is treated as quiet and does not block.
func tokenRestartBlockedByOutput(lastOutput, now time.Time) bool {
	if lastOutput.IsZero() {
		return false
	}
	return now.Sub(lastOutput) < tokenRestartQuietWindow
}

// shouldResetTokenRestartCap answers whether a pane that is NOT showing a login
// prompt is evidence the login actually CLEARED — the only condition under
// which the attempt counter and the give-up latch may be re-armed.
//
// The absence of a login prompt is NOT that evidence on its own, and treating
// it as such is what made the cap unenforceable (#6578). A pane also shows no
// login prompt while the CLI is still booting — which is the state every token
// restart produces moments after it fires. So reaching the cap always cleared
// the cap:
//
//	3 restarts → tokenRestartGaveUp latched → the 3rd restart relaunches the
//	CLI → its boot pane has no login prompt → latch cleared → the CLI finishes
//	booting and paints the prompt again → repeat, forever.
//
// Observed live on three hives at up to ×1334 restarts/24h — one every ~65s,
// which is exactly tokenRestartCooldownSec plus a boot: the loop ran at the
// cooldown's own period because the cap re-armed on every cycle.
//
// Two conditions must BOTH hold, because each covers a hole the other leaves:
//
//   - past the boot grace, so the pane has had time to paint at all. Mirrors
//     watchdog.Classify's `booting` guard (classify.go), which already refuses
//     to draw conclusions from a pane younger than BootGrace, and reuses this
//     package's own cliBootGraceSeconds so the two cannot drift.
//   - a CLI marker on screen, so something actually rendered. Time alone is
//     not enough: a CLI slower than the grace to paint, or one that died into
//     a bare shell, would otherwise re-arm the cap on an empty pane.
//
// Failing closed is deliberate. Not resetting costs one thing — the cap stays
// engaged, so an agent that has already failed three restarts keeps its
// operator-facing diagnosis instead of silently restarting again. Resetting
// wrongly costs the restart storm this function exists to end.
//
// A nil StartedAt cannot be dated, so it gets NO grace rather than an unbounded
// one — the same rule watchdog.Classify applies to an undatable observation.
// The pane-marker condition still gates the reset in that case.
//
// Caller holds no lock for the cap fields (they belong to this agent's pane
// poller); startedAt is passed in because it is owned by the manager and must
// be read under its lock.
func (a *AgentProcess) shouldResetTokenRestartCap(paneReady bool, startedAt *time.Time, now time.Time) bool {
	if !paneReady {
		return false
	}
	if startedAt == nil {
		return true
	}
	return now.Sub(*startedAt) >= time.Duration(cliBootGraceSeconds)*time.Second
}
