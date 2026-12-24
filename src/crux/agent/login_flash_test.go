package agent

import (
	"testing"
	"time"
)

// hivecommons/hive#26814: a Claude agent sat idle at its signed-in input
// prompt while the login line its own CLI had printed during startup — while
// redeeming the refresh grant — stayed inside the pane-tail window the login
// detector reads. Nothing an idle agent produces pushes the line out, so the
// poller saw a login prompt on every tick, spent the whole token-restart
// budget on an agent that had already healed, and latched
// agent_login_restart_gave_up with a pane tail whose bottom was the ready
// input box.
//
// These tests drive the REAL detectors over REAL pane text, so they fail if
// either the rule or the strings it depends on regress.

// The pane tail the #26814 give-up WARN carried (the report's own evidence):
// the login line, then the input box the CLI drew once it was signed in —
// suggestion placeholder, box border, permission-mode footer.
var staleLoginFlashPane = []string{
	"✻ Crunched for 2m 31s",
	"Not logged in · run /login",
	"──────────────────────────────────────────",
	`❯ Try "fix typecheck errors"`,
	"──────────────────────────────────────────",
	"  ⏵⏵ bypass permissions on (shift+tab to cycle)",
}

// The pane of a CLI that is genuinely signed out: the login status is the
// last content line, above the footer chrome Claude Code draws at all times
// (the relay pins the same shape — bin/contributor-relay.test.js, "the claude
// login and trust gates still win over the persistent chrome"). No input-box
// suggestion: a signed-out session has nothing to suggest.
var signedOutPane = []string{
	"Not logged in · Please run /login",
	"  ⏵⏵ auto mode on (shift+tab to cycle) · ← for agents",
}

func TestStaleLoginFlashUnderTheReadyPromptIsNotALoginPrompt(t *testing.T) {
	if paneShowsLoginPrompt(staleLoginFlashPane) {
		t.Fatal("a login line the CLI painted its signed-in input box under " +
			"is startup flash, not a login prompt — this is what restart-looped " +
			"a healed idle agent to the cap and filed a false " +
			"agent_login_restart_gave_up (#26814)")
	}
	if line, ok := loginPromptLine(staleLoginFlashPane); ok {
		t.Fatalf("loginPromptLine matched %q in a pane whose bottom is the ready input box", line)
	}
}

// The poller-level contract: an agent idling at that pane must not burn the
// token-restart budget on it. Before the fix this loop fired the cap's worth
// of restarts and latched the give-up, which is the selfreport's exact shape.
func TestTokenRestartLeavesAHealedIdleAgentAlone(t *testing.T) {
	const pollInterval = 3 * time.Second

	a := &AgentProcess{Name: "ci-maintainer"}
	now := time.Now()
	started := now
	startedAt := &started
	loginStreak := 0
	fires := 0

	for elapsed := time.Duration(0); elapsed < 2*time.Hour; elapsed += pollInterval {
		if a.simulatePollTick(t, staleLoginFlashPane, startedAt, now, &loginStreak) {
			fires++
		}
		now = now.Add(pollInterval)
	}

	if fires != 0 {
		t.Fatalf("fired %d token restarts on an agent at its ready prompt; want 0 (#26814)", fires)
	}
	if a.tokenRestartGaveUp {
		t.Fatal("latched tokenRestartGaveUp on an agent at its ready prompt — " +
			"the false agent_login_restart_gave_up selfreport of #26814")
	}
}

// The shapes that must keep counting as a login prompt. Each is a real
// screen; discounting any of them would break the heal this whole mechanism
// exists for.
func TestStaleLoginFlashDiscountSparesGenuineLoginPanes(t *testing.T) {
	// A 401 is a request that just failed: Claude Code prefixes every API
	// error with its login hint, and the input box below it can still carry a
	// suggestion. The restart IS the fix for this shape (an access token that
	// aged out under a long-lived session), so the line stays live.
	fortyOne := []string{
		`● Please run /login · API Error: 401 {"type":"error","error":{"type":"authentication_error"}}`,
		`❯ Try "run the tests again"`,
	}
	// The login menu's cursor is an option row ("❯ 1. …"), never a quoted
	// suggestion, so the menu stays a login prompt.
	loginMenu := []string{
		" Claude Code can be used with your Claude subscription or billed based on API usage.",
		"",
		" Select login method:",
		"",
		" ❯ 1. Claude account with subscription",
		"   2. Anthropic Console account",
	}
	// A suggestion ABOVE the login line is older than it: the CLI was ready,
	// then lost its session. The login line was painted last, so it is live.
	signedOutAfterWorking := []string{
		`❯ Try "finish the review"`,
		"Not logged in · run /login",
	}
	for name, pane := range map[string][]string{
		"signed-out status above the footer": signedOutPane,
		"401 error line above the input box": fortyOne,
		"login menu":                         loginMenu,
		"suggestion above the login line":    signedOutAfterWorking,
	} {
		t.Run(name, func(t *testing.T) {
			if !paneShowsLoginPrompt(pane) {
				t.Errorf("genuine login pane read as ready: %q", pane)
			}
		})
	}
}
