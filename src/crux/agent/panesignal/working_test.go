package panesignal

import "testing"

// TestPaneShowsAgentWorking is the regression guard for #7085: modern TUI
// backends (Claude Code / Claude Fable) keep the "❯" input box rendered while
// the agent is actively working, so ShowsInputPrompt's "❯" check passes on
// a busy agent and a kick would Ctrl+C + /clear its in-flight work. The gate is
// safety-critical in BOTH directions — too loose keeps destroying live work,
// too tight wedges a genuinely idle agent forever — so the idle and
// scrollback-only cases below are hard regression guards, not nice-to-haves.
func TestPaneShowsAgentWorking(t *testing.T) {
	// The exact mid-task capture quoted in #7085: "❯" and the working
	// indicators ("◉ Working", "esc interrupt") are present at the same time.
	busyClaudeFable := ` ● Read shell output Waiting up to 420 seconds for command output       2m 35s
 /data/agents/scanner [⎇ deps-lucide*+%]              Session: 430 AIC used
────────────────────────────────────────────────────────────────────────────
❯
────────────────────────────────────────────────────────────────────────────
 ◉ Working · 42.6 KiB esc interrupt                            Claude Fable 5`

	// A genuine idle prompt: the "❯" input box is drawn but there is no
	// working indicator anywhere in the visible pane. Must read as ready.
	idlePrompt := `────────────────────────────────────────────────────────────────────────────
❯
────────────────────────────────────────────────────────────────────────────
 /data/agents/scanner [⎇ deps-lucide*+%]              Session: 430 AIC used
                                                              Claude Fable 5`

	// A COMPLETED task followed by a fresh idle prompt. The working marker
	// ("◉ Working ... esc interrupt") is from the finished turn and would only
	// appear here if a caller passed scrollback instead of the visible pane.
	// The visible region is idle and must read as ready — otherwise the agent
	// is never kicked again and the hive stalls silently.
	idleVisibleWorkingInScrollback := `────────────────────────────────────────────────────────────────────────────
❯
────────────────────────────────────────────────────────────────────────────
 done · 42.6 KiB                                              Claude Fable 5`

	escInterruptOnly := `Processing your request…
 ◉ Working · 12.1 KiB esc interrupt                            Claude Fable 5`

	spinnerOnly := ` ◉ Working · 3.0 KiB                                           Claude Fable 5
❯`

	waitingForBackgroundAgents := `❯
────────
 ● Waiting for background agents · 500 B esc stop agents`

	legacyEscToInterrupt := `❯
────────
 ◉ Working · 29.1 KiB esc to interrupt`

	ompRunningCancel := `⏺ Running… (esc to cancel)
❯`

	// Claude Code usage-limit auto-continue banner (#29301): renders "esc to cancel"
	// while parked at an idle prompt waiting for quota reset, not mid-turn.
	claudeUsageLimitAutoContinue := `  ⎿  You've hit your weekly limit · resets 6pm (America/New_York) · out of usage credits
────────────────────────────────────────────────────────────────────────────
❯
────────────────────────────────────────────────────────────────────────────
  ⚠ Usage limit reached · limit resets 6pm
    Continuing automatically at 6pm · esc to cancel · /usage-credits to continue now
  ⏵⏵ bypass permissions on (shift+tab to cycle)`

	// goose and codex render no working indicator at all; their idle panes
	// must never be misclassified as working.
	gooseIdle := "goose is ready\n> "
	codexIdle := "› \nPress enter to continue"

	cases := []struct {
		name string
		pane string
		want bool
	}{
		{"empty pane is not working", "", false},
		{"busy claude fable capture (#7085) is working", busyClaudeFable, true},
		{"genuine idle prompt is not working", idlePrompt, false},
		{"visible idle prompt, no working marker", idleVisibleWorkingInScrollback, false},
		{"esc interrupt footer is working", escInterruptOnly, true},
		{"working spinner is working", spinnerOnly, true},
		{"waiting for background agents footer is working", waitingForBackgroundAgents, true},
		{"legacy esc to interrupt footer is working", legacyEscToInterrupt, true},
		{"omp esc to cancel footer is working", ompRunningCancel, true},
		{"claude usage limit auto-continue banner is not working (#29301)", claudeUsageLimitAutoContinue, false},
		{"goose idle is not working", gooseIdle, false},
		{"codex idle is not working", codexIdle, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ShowsAgentWorking(tc.pane); got != tc.want {
				t.Errorf("ShowsAgentWorking(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

// TestPaneShowsAgentWorking_ReadinessContract ties the working check back to the
// readiness decision the way waitForInputPromptForAgent uses it: a pane is
// READY only when ShowsInputPrompt sees a prompt AND the visible pane is
// not actively working. The scrollback-only case is the critical one — the
// readiness path feeds the VISIBLE pane to ShowsAgentWorking, so a lingering
// marker in history must not block a genuinely idle agent.
func TestPaneShowsAgentWorking_ReadinessContract(t *testing.T) {
	// ready(visible) mirrors the gate in waitForInputPromptForAgent: the
	// visible pane decides "working", the (full) capture decides "has prompt".
	ready := func(visible, fullCapture string) bool {
		if ShowsAgentWorking(visible) {
			return false
		}
		return ShowsInputPrompt(fullCapture)
	}

	busy := ` ◉ Working · 42.6 KiB esc interrupt                            Claude Fable 5
❯`
	if ready(busy, busy) {
		t.Errorf("busy pane classified READY; must be not ready (#7085)")
	}

	idle := `────────────────────────────────────────────────────────────────────────────
❯
────────────────────────────────────────────────────────────────────────────
 idle                                                          Claude Fable 5`
	if !ready(idle, idle) {
		t.Errorf("idle pane classified NOT ready; must be ready (no regression)")
	}

	// The working marker is only in scrollback; the VISIBLE pane is idle.
	visibleIdle := "────────────\n❯\n────────────\n idle   Claude Fable 5"
	fullWithScrollback := " ◉ Working · 9 KiB esc interrupt\n" + visibleIdle
	if !ready(visibleIdle, fullWithScrollback) {
		t.Errorf("idle visible pane with working marker in scrollback classified " +
			"NOT ready; must be ready or the agent is never kicked again")
	}

	fullWithWaitingFooterScrollback := " ● Waiting for background agents · 500 B esc stop agents\n" + visibleIdle
	if !ready(visibleIdle, fullWithWaitingFooterScrollback) {
		t.Errorf("idle visible pane with background-agent footer in scrollback classified " +
			"NOT ready; must be ready because only the visible pane decides busy")
	}
}

// TestShowsCopilotBusyFooter is the #23126 guard: Copilot CLI 1.0.118 rotates
// its spinner glyph and shows "ctrl+c interrupt" mid-turn. The busy fixture is
// the tail of the ci-maintainer turn-end log archived 22s after its kick.
func TestShowsCopilotBusyFooter(t *testing.T) {
	busyCopilot := ` Ran 5 commands, read 1 file
────────────────────────────────────────────────────────────────────────────
❯
────────────────────────────────────────────────────────────────────────────
 ◎ Working · 1.8 KiB ctrl+c interrupt`

	idleCopilot := `● Opened the PR.
────────────────────────────────────────────────────────────────────────────
❯
────────────────────────────────────────────────────────────────────────────
 /data/agents/ci-maintainer                                  AI Credits: 4.02
 ctrl+c Exit · ctrl+r Expand recent`

	cases := []struct {
		name string
		pane string
		want bool
	}{
		{"1.0.118 busy capture (#23126)", busyCopilot, true},
		{"other spinner frame", "❯\n ◐ Working · 3.0 KiB", true},
		{"ctrl+c interrupt hint alone", "❯\n ctrl+c interrupt", true},
		{"idle copilot prompt", idleCopilot, false},
		{"transcript bullet is not a spinner", "● Working tree is clean.\n❯", false},
		{"empty pane", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ShowsCopilotBusyFooter(tc.pane); got != tc.want {
				t.Errorf("ShowsCopilotBusyFooter = %v, want %v", got, tc.want)
			}
			if got := ShowsAgentWorking(tc.pane); got != tc.want {
				t.Errorf("ShowsAgentWorking = %v, want %v", got, tc.want)
			}
		})
	}
}
