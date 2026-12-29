package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/watchdog"
)

// newWatchdogTestManager builds a Manager with one agent per backend, marked
// running, with the tmux seams faked so no subprocess ever runs.
func newWatchdogTestManager(t *testing.T, backends map[string]string) (*Manager, *map[string]string) {
	t.Helper()
	// NewManager silently loads whatever uid-map sits at UIDMapPath, and the
	// TestMain path is shared by the whole binary. A map leaked there by an
	// earlier test (any writer that skips stubUIDMapPath — the #5580 chain,
	// re-observed as #5631) hands these agents real UIDs, so AgentHome
	// resolves to a per-UID home instead of $HOME and LastProduction scans
	// the wrong directory, silently falling back to pane evidence. Watchdog
	// tests never exercise UID plumbing; isolate the path so no leak — past
	// or future — can reach them.
	stubUIDMapPath(t)
	cfgs := make(map[string]config.AgentConfig, len(backends))
	for name, backend := range backends {
		cfgs[name] = config.AgentConfig{Backend: backend}
	}
	m := NewManager(cfgs, discardLogger(), ProjectContext{})

	panes := make(map[string]string)
	termSeams(m).captureVisiblePane = func(a *AgentProcess) string { return panes[a.Name] }

	origExists := tmuxSessionExists
	tmuxSessionExists = func(_ *Manager, _ *AgentProcess) (bool, error) { return true, nil }
	t.Cleanup(func() { tmuxSessionExists = origExists })
	// Observe's bounded probe defers to whatever tmuxSessionExists is faked to
	// at call time, so tests keep scripting the session through one seam.
	origProbe := tmuxSessionProbe
	tmuxSessionProbe = func(_ context.Context, m *Manager, a *AgentProcess) (bool, error) {
		return tmuxSessionExists(m, a)
	}
	t.Cleanup(func() { tmuxSessionProbe = origProbe })

	for name := range backends {
		m.agents[name].State = StateRunning
		m.agents[name].HasLaunched = true
	}
	return m, &panes
}

// TestWatchdogObserveClassificationPerBackend runs REAL pane fixtures through
// the adapter (the manager's own cliPaneMarkers / paneShowsLoginPrompt
// tables) and the watchdog state machine, per backend — the RFC's
// getCLIState/classifyTmuxPane idiom end to end.
func TestWatchdogObserveClassificationPerBackend(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	settings := watchdog.DefaultSettings()
	staleChange := now.Add(-time.Hour)
	freshChange := now.Add(-time.Minute)

	cases := []struct {
		name       string
		backend    string
		pane       string
		lastChange time.Time
		needsLogin bool
		want       watchdog.PaneClass
	}{
		{
			name: "claude ready prompt", backend: "claude",
			pane: "Claude\n❯ ", lastChange: freshChange,
			want: watchdog.ClassReady,
		},
		{
			name: "claude login expired (RFC failure mode 1)", backend: "claude",
			pane: "● Login expired · Please run /login", lastChange: staleChange,
			want: watchdog.ClassAuthRequired,
		},
		{
			name: "claude oauth device screen", backend: "claude",
			pane: "Use the url below to sign in\nPaste code here if prompted", lastChange: staleChange,
			want: watchdog.ClassAuthRequired,
		},
		{
			name: "poller NeedsLogin flag alone", backend: "claude",
			pane: "Claude\n❯ ", lastChange: freshChange, needsLogin: true,
			want: watchdog.ClassAuthRequired,
		},
		{
			name: "agy first-run picker held for hours (RFC failure mode 2)", backend: "agy",
			pane: "Choose an accent\n[Next]  ↑/↓ Navigate", lastChange: staleChange,
			want: watchdog.ClassStuckOverlay,
		},
		{
			name: "codex ready banner", backend: "codex",
			pane: "OpenAI Codex\n› ", lastChange: freshChange,
			want: watchdog.ClassReady,
		},
		{
			name: "bob idle input box", backend: "bob",
			pane: "Bob-Shell\nEnter your prompt, / for commands", lastChange: freshChange,
			want: watchdog.ClassReady,
		},
		{
			name: "copilot device-flow login", backend: "copilot",
			pane: "Enter one-time code\ngithub.com/login/device", lastChange: staleChange,
			want: watchdog.ClassAuthRequired,
		},
		{
			name: "gemini dead at bash", backend: "gemini",
			pane: "agent@spoke:~$", lastChange: staleChange,
			want: watchdog.ClassShellPrompt,
		},
		{
			name: "pi context meter is ready", backend: "pi",
			pane: "↑37k ↓20k R756k CH99.6% $0.013 5.9%/1.0M (auto)", lastChange: freshChange,
			want: watchdog.ClassReady,
		},
		{
			name: "silent pane past grace", backend: "claude",
			pane: "", lastChange: staleChange,
			want: watchdog.ClassNoOutput,
		},
		{
			name: "unclassifiable output stays unknown", backend: "claude",
			pane: "streamed model tokens with no chrome at all", lastChange: staleChange,
			want: watchdog.ClassUnknown,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, panes := newWatchdogTestManager(t, map[string]string{"a1": tc.backend})
			(*panes)["a1"] = tc.pane
			m.agents["a1"].NeedsLogin = tc.needsLogin
			m.agents["a1"].LastPaneChange = tc.lastChange

			fleet := WatchdogFleet{M: m}
			obs, err := fleet.Observe("a1")
			if err != nil {
				t.Fatal(err)
			}
			if obs.Backend != tc.backend {
				t.Fatalf("backend = %q, want %q", obs.Backend, tc.backend)
			}
			got := watchdog.Classify(obs, now, settings)
			if got.Class != tc.want {
				t.Fatalf("classified %s (%s), want %s", got.Class, got.Reason, tc.want)
			}
		})
	}
}

func TestWatchdogObserveMissingSession(t *testing.T) {
	m, panes := newWatchdogTestManager(t, map[string]string{"a1": "claude"})
	(*panes)["a1"] = "❯"
	tmuxSessionExists = func(_ *Manager, _ *AgentProcess) (bool, error) { return false, nil }

	obs, err := WatchdogFleet{M: m}.Observe("a1")
	if err != nil {
		t.Fatal(err)
	}
	if obs.SessionExists {
		t.Fatal("session must be reported missing")
	}
	got := watchdog.Classify(obs, time.Now(), watchdog.DefaultSettings())
	if got.Class != watchdog.ClassNoSession {
		t.Fatalf("classified %s, want no-session", got.Class)
	}
	if obs.Pane != "" {
		t.Fatal("no capture must be attempted against a missing session")
	}
}

// blockingVisiblePaneTerminal is a terminal whose bounded capture behaves
// like a wedged tmux server: it never answers and only returns once ctx ends.
type blockingVisiblePaneTerminal struct {
	funcTerminal
	called chan struct{}
}

func (b blockingVisiblePaneTerminal) CaptureVisiblePaneContext(ctx context.Context, _ *AgentProcess) (string, error) {
	close(b.called)
	<-ctx.Done()
	return "", ctx.Err()
}

func shrinkObserveProbeTimeout(t *testing.T) {
	t.Helper()
	orig := observeProbeTimeout
	observeProbeTimeout = 50 * time.Millisecond
	t.Cleanup(func() { observeProbeTimeout = orig })
}

// TestWatchdogObserveWedgedSessionProbeIsUnobservable pins #16097: a tmux
// has-session that never answers must be cut off by the probe deadline and
// reported as an error (agent unobservable), never as "no session" — which
// the reconciler would read as dead and restart.
func TestWatchdogObserveWedgedSessionProbeIsUnobservable(t *testing.T) {
	m, _ := newWatchdogTestManager(t, map[string]string{"a1": "claude"})
	shrinkObserveProbeTimeout(t)
	tmuxSessionProbe = func(ctx context.Context, _ *Manager, _ *AgentProcess) (bool, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("Observe's session probe must carry a deadline")
		}
		<-ctx.Done()
		return false, ctx.Err()
	}

	done := make(chan error, 1)
	go func() {
		_, err := WatchdogFleet{M: m}.Observe("a1")
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Observe err = %v, want deadline exceeded", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Observe did not return: the session probe is unbounded")
	}
}

// TestWatchdogObserveWedgedCaptureIsUnobservable is the capture-pane half of
// #16097: the session exists but capture-pane hangs.
func TestWatchdogObserveWedgedCaptureIsUnobservable(t *testing.T) {
	m, _ := newWatchdogTestManager(t, map[string]string{"a1": "claude"})
	shrinkObserveProbeTimeout(t)
	term := blockingVisiblePaneTerminal{called: make(chan struct{})}
	m.terminal = term

	done := make(chan error, 1)
	go func() {
		_, err := WatchdogFleet{M: m}.Observe("a1")
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Observe err = %v, want deadline exceeded", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Observe did not return: the pane capture is unbounded")
	}
	select {
	case <-term.called:
	default:
		t.Fatal("Observe must capture through the context-bounded path")
	}
}

// TestTmuxCmdContextHonoursCancelledContext checks the bounded builder runs
// the same command line as tmuxCmd and refuses to run once ctx is done, so
// no real tmux is ever spawned here.
func TestTmuxCmdContextHonoursCancelledContext(t *testing.T) {
	m, _ := newWatchdogTestManager(t, map[string]string{"a1": "claude"})
	agent := m.agents["a1"]
	agent.tmuxSocket = "hive-a1"

	plain := m.tmuxCmd(agent, "has-session", "-t", "hive-a1")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	bounded := m.tmuxCmdContext(ctx, agent, "has-session", "-t", "hive-a1")
	if fmt.Sprint(plain.Args) != fmt.Sprint(bounded.Args) {
		t.Fatalf("tmuxCmdContext args = %v, want tmuxCmd's %v", bounded.Args, plain.Args)
	}
	// Start reports a missing tmux binary before ctx, so only require that
	// nothing ran successfully; the probes below pin the ctx error.
	if err := bounded.Run(); err == nil {
		t.Fatal("Run with cancelled ctx must fail without running tmux")
	}

	exists, err := probeTmuxSession(ctx, m, agent)
	if exists || !errors.Is(err, context.Canceled) {
		t.Fatalf("probeTmuxSession(cancelled) = %v, %v; want false, context.Canceled", exists, err)
	}
	pane, err := (tmuxTerminal{manager: m}).CaptureVisiblePaneContext(ctx, agent)
	if pane != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("CaptureVisiblePaneContext(cancelled) = %q, %v; want \"\", context.Canceled", pane, err)
	}
}

func TestWatchdogObserveUnknownAgent(t *testing.T) {
	m, _ := newWatchdogTestManager(t, map[string]string{"a1": "claude"})
	if _, err := (WatchdogFleet{M: m}).Observe("ghost"); err == nil {
		t.Fatal("unknown agent must error, not fabricate an observation")
	}
}

func TestWatchdogAgentNamesOnlyRunningLaunchedAgents(t *testing.T) {
	m, _ := newWatchdogTestManager(t, map[string]string{
		"running": "claude", "stopped": "claude", "unlaunched": "claude",
	})
	m.agents["stopped"].State = StateStopped
	m.agents["unlaunched"].HasLaunched = false

	names := WatchdogFleet{M: m}.AgentNames()
	if len(names) != 1 || names[0] != "running" {
		t.Fatalf("AgentNames = %v, want [running] — stopped/unlaunched agents belong to the crash-recovery loop", names)
	}
}

// TestWatchdogAgentNamesExcludesQuietByDesign asserts the quiet-by-design
// invariant: an agent whose pane is SUPPOSED to be silent is never handed to
// the reconciler, because the reconciler's only reading of a silent pane is
// "dead, restart it". On-demand agents idle until summoned and sandboxed
// agents hold no persistent tmux session at all, so both would be restarted
// forever. The plain running agent in the same table is the positive control:
// it proves the filter excludes these two classes specifically rather than
// returning an empty list for some unrelated reason.
func TestWatchdogAgentNamesExcludesQuietByDesign(t *testing.T) {
	m, _ := newWatchdogTestManager(t, map[string]string{
		"plain": "claude", "ondemand": "claude", "sandboxed": "claude",
	})

	onDemand := m.agents["ondemand"].Config
	onDemand.OnDemand = true
	m.agents["ondemand"].Config = onDemand

	// SandboxEnabled is an AND of the global switch and the per-agent
	// override, so both have to be set for the agent to actually be sandboxed.
	m.sandboxConfig = config.AgentSandboxConfig{Enabled: true}
	sandboxed := m.agents["sandboxed"].Config
	enabled := true
	sandboxed.Sandbox = &config.AgentSandboxOverride{Enabled: &enabled}
	m.agents["sandboxed"].Config = sandboxed

	// Positive control: the same manager, same states — only the two
	// quiet-by-design flags differ.
	if !m.agents["sandboxed"].Config.SandboxEnabled(m.sandboxConfig) {
		t.Fatal("precondition: the sandboxed agent must actually read as sandboxed")
	}

	names := WatchdogFleet{M: m}.AgentNames()
	if len(names) != 1 || names[0] != "plain" {
		t.Fatalf("AgentNames = %v, want [plain] — on-demand and sandboxed agents are quiet by design and must never be reconciled", names)
	}
}

// TestDeadSessionRecoveryOwnershipTransfer asserts the handover is real in
// both directions: with the watchdog owning recovery the manager's crash loop
// stops restarting missing-session agents, and with ownership back it restarts
// them again. The owned-by-crash-loop case is the positive control — without
// it, the first assertion could pass because the fixture never looked crashed.
func TestDeadSessionRecoveryOwnershipTransfer(t *testing.T) {
	newCrashedManager := func(t *testing.T) *Manager {
		t.Helper()
		// Recovery runs `tmux new-session`. Against a real tmux server the
		// session one subtest creates survives into the next, where
		// missing-session recovery (#11832) sees "duplicate session", adopts
		// it as alive and restarts nothing — so the subtests must not share
		// a server. A fake tmux that accepts every command keeps them hermetic.
		writeFakeTmux(t, "#!/bin/sh\nexit 0\n")
		m, _ := newWatchdogTestManager(t, map[string]string{"a1": "claude"})
		// The session is gone: the crash loop's missing-session branch.
		orig := tmuxSessionExists
		tmuxSessionExists = func(_ *Manager, _ *AgentProcess) (bool, error) { return false, nil }
		t.Cleanup(func() { tmuxSessionExists = orig })
		started := time.Now().Add(-time.Hour)
		m.agents["a1"].StartedAt = &started
		return m
	}

	t.Run("positive control: crash loop owns it by default", func(t *testing.T) {
		m := newCrashedManager(t)
		restarted := m.CheckAndRestartCrashedAgents(context.Background())
		if len(restarted) != 1 || restarted[0] != "a1" {
			t.Fatalf("restarted = %v, want [a1] — the crash loop owns dead sessions by default", restarted)
		}
	})

	t.Run("watchdog owning recovery stops the crash loop restarting it", func(t *testing.T) {
		m := newCrashedManager(t)
		m.SetDeadSessionRecoveryOwner(true)
		restarted := m.CheckAndRestartCrashedAgents(context.Background())
		if len(restarted) != 0 {
			t.Fatalf("restarted = %v, want none: two owners means the watchdog's ladder throttles nothing", restarted)
		}
	})

	t.Run("ownership is reversible", func(t *testing.T) {
		m := newCrashedManager(t)
		m.SetDeadSessionRecoveryOwner(true)
		if n := len(m.CheckAndRestartCrashedAgents(context.Background())); n != 0 {
			t.Fatalf("precondition: watchdog-owned must not restart, got %d", n)
		}
		m.SetDeadSessionRecoveryOwner(false)
		if n := len(m.CheckAndRestartCrashedAgents(context.Background())); n != 1 {
			t.Fatalf("handing ownership back must restore crash-loop recovery, got %d", n)
		}
	})
}

// TestWatchdogQueuedWork covers the readiness noise gate's inputs: an absent
// queue source is Unknown (never assumed empty), and an advisory-tier agent
// reports an empty queue because it cannot drain one by design.
func TestWatchdogQueuedWork(t *testing.T) {
	t.Run("no queue source is unknown, not empty", func(t *testing.T) {
		m, _ := newWatchdogTestManager(t, map[string]string{"a1": "claude"})
		if _, known := (WatchdogFleet{M: m}).QueuedWork("a1"); known {
			t.Fatal("an absent queue source must report unknown, never a confident zero")
		}
	})

	t.Run("queue source is consulted", func(t *testing.T) {
		m, _ := newWatchdogTestManager(t, map[string]string{"a1": "claude"})
		// The test manager's zero ProjectContext is ACMM level 0, whose
		// level-default mode is ADVISORY for every agent — which the
		// exemption below must honour. Run this agent at a producing level
		// so the queue source, not the exemption, decides the answer.
		m.project.ACMMLevel = 5
		fleet := WatchdogFleet{M: m, Queued: func() (int, bool) { return 7, true }}
		n, known := fleet.QueuedWork("a1")
		if !known || n != 7 {
			t.Fatalf("QueuedWork = (%d, %v), want (7, true)", n, known)
		}
	})

	t.Run("advisory agents cannot drain the queue", func(t *testing.T) {
		m, _ := newWatchdogTestManager(t, map[string]string{"advisor": "claude"})
		cfg := m.agents["advisor"].Config
		cfg.Mode = "ADVISORY"
		m.agents["advisor"].Config = cfg

		fleet := WatchdogFleet{M: m, Queued: func() (int, bool) { return 42, true }}
		n, known := fleet.QueuedWork("advisor")
		if !known || n != 0 {
			t.Fatalf("QueuedWork = (%d, %v), want (0, true): a backlog an advisory agent cannot touch is not its fault", n, known)
		}
	})

	t.Run("level-default advisory agent with cleared Config.Mode", func(t *testing.T) {
		m, _ := newWatchdogTestManager(t, map[string]string{"supervisor": "claude"})
		cfg := m.agents["supervisor"].Config
		cfg.Mode = ""
		m.agents["supervisor"].Config = cfg
		m.project.ACMMLevel = 6

		fleet := WatchdogFleet{M: m, Queued: func() (int, bool) { return 7, true }}
		n, known := fleet.QueuedWork("supervisor")
		if !known || n != 0 {
			t.Fatalf("QueuedWork = (%d, %v), want (0, true): the supervisor's level-default mode is ADVISORY", n, known)
		}
	})

	t.Run("unknown agent is unknown", func(t *testing.T) {
		m, _ := newWatchdogTestManager(t, map[string]string{"a1": "claude"})
		fleet := WatchdogFleet{M: m, Queued: func() (int, bool) { return 7, true }}
		if _, known := fleet.QueuedWork("ghost"); known {
			t.Fatal("an unknown agent must not report a confident queue depth")
		}
	})
}

// TestWatchdogQueuedWorkRefs asserts the fleet names the items behind its
// hive-wide queue count, and always reports the queue as hive-wide.
func TestWatchdogQueuedWorkRefs(t *testing.T) {
	var _ watchdog.QueuedWorkLister = WatchdogFleet{}

	if refs, hiveWide := (WatchdogFleet{}).QueuedWorkRefs("a1"); refs != nil || !hiveWide {
		t.Fatalf("QueuedWorkRefs without a source = (%v, %v), want (nil, true)", refs, hiveWide)
	}
	want := []watchdog.QueuedRef{{Ref: "acme/widgets#7", Kind: "issue", URL: "https://github.com/acme/widgets/issues/7"}}
	fleet := WatchdogFleet{QueuedRefs: func() []watchdog.QueuedRef { return want }}
	refs, hiveWide := fleet.QueuedWorkRefs("a1")
	if !hiveWide || len(refs) != 1 || refs[0] != want[0] {
		t.Fatalf("QueuedWorkRefs = (%+v, %v), want (%+v, true)", refs, hiveWide, want)
	}
}

// TestWatchdogObserveCarriesStartedAt asserts the launch timestamp reaches the
// classifier, which is what lets boot grace suppress dead verdicts.
func TestWatchdogObserveCarriesStartedAt(t *testing.T) {
	m, _ := newWatchdogTestManager(t, map[string]string{"a1": "claude"})
	started := time.Date(2026, 8, 23, 11, 30, 0, 0, time.UTC)
	m.agents["a1"].StartedAt = &started

	obs, err := WatchdogFleet{M: m}.Observe("a1")
	if err != nil {
		t.Fatal(err)
	}
	if !obs.StartedAt.Equal(started) {
		t.Fatalf("StartedAt = %v, want %v — without it boot grace cannot apply", obs.StartedAt, started)
	}
	if !obs.LastLaunchAt.IsZero() {
		t.Fatalf("LastLaunchAt = %v, want zero before any CLI launch is recorded", obs.LastLaunchAt)
	}
}

// TestWatchdogObserveCarriesLastLaunchAt pins the manager half of #17320: a
// mid-life CLI relaunch must reach the classifier as LastLaunchAt, distinct
// from the agent's original StartedAt, or the relaunch gets no boot grace and
// its login-chrome flash pages an operator.
func TestWatchdogObserveCarriesLastLaunchAt(t *testing.T) {
	m, _ := newWatchdogTestManager(t, map[string]string{"a1": "copilot"})
	started := time.Date(2026, 8, 23, 11, 30, 0, 0, time.UTC)
	relaunched := started.Add(22 * time.Hour)
	m.agents["a1"].StartedAt = &started
	m.agents["a1"].lastCLILaunchAt = relaunched

	obs, err := WatchdogFleet{M: m}.Observe("a1")
	if err != nil {
		t.Fatal(err)
	}
	if !obs.StartedAt.Equal(started) {
		t.Fatalf("StartedAt = %v, want %v — a relaunch must not rewrite the agent's start", obs.StartedAt, started)
	}
	if !obs.LastLaunchAt.Equal(relaunched) {
		t.Fatalf("LastLaunchAt = %v, want %v — without it a relaunch gets no boot grace", obs.LastLaunchAt, relaunched)
	}
}

// TestMarkCLILaunchedLockedStampsEveryLaunchField guards the single write
// point launchInTmux uses: StartedAt, the launch generation stale startup-kick
// goroutines check, and the relaunch timestamp the watchdog dates boot grace
// from must all move together.
func TestMarkCLILaunchedLockedStampsEveryLaunchField(t *testing.T) {
	m, _ := newWatchdogTestManager(t, map[string]string{"a1": "copilot"})
	agent := m.agents["a1"]
	first := time.Date(2026, 8, 23, 11, 30, 0, 0, time.UTC)
	second := first.Add(22 * time.Hour)

	m.mu.Lock()
	gen := agent.launchGen
	m.markCLILaunchedLocked(agent, first)
	m.markCLILaunchedLocked(agent, second)
	m.mu.Unlock()

	if agent.StartedAt == nil || !agent.StartedAt.Equal(second) {
		t.Fatalf("StartedAt = %v, want %v", agent.StartedAt, second)
	}
	if agent.launchGen != gen+2 {
		t.Fatalf("launchGen = %d, want %d — one increment per launch", agent.launchGen, gen+2)
	}
	if !agent.lastCLILaunchAt.Equal(second) {
		t.Fatalf("lastCLILaunchAt = %v, want %v", agent.lastCLILaunchAt, second)
	}
}

func TestWatchdogFleetPauseRestartDelegation(t *testing.T) {
	m, _ := newWatchdogTestManager(t, map[string]string{"a1": "claude"})
	fleet := WatchdogFleet{M: m}

	if fleet.IsPaused("a1") {
		t.Fatal("agent starts unpaused")
	}
	if err := fleet.Pause("a1", watchdog.CrashLoopTrigger, "test escalation"); err != nil {
		t.Fatal(err)
	}
	if !fleet.IsPaused("a1") {
		t.Fatal("pause must delegate to the manager")
	}
	if got := m.agents["a1"].PausedTrigger; got != watchdog.CrashLoopTrigger {
		t.Fatalf("PausedTrigger = %q, want %q", got, watchdog.CrashLoopTrigger)
	}
	if fleet.IsPaused("ghost") {
		t.Fatal("unknown agent is not paused")
	}
	if err := fleet.Restart(context.Background(), "ghost"); err == nil {
		t.Fatal("restarting an unknown agent must error")
	}
}

func TestWatchdogSetConditionsFlowsToSnapshot(t *testing.T) {
	m, _ := newWatchdogTestManager(t, map[string]string{"a1": "claude"})
	fleet := WatchdogFleet{M: m}
	conds := []watchdog.Condition{{
		Type: watchdog.ConditionReady, Status: watchdog.ConditionFalse,
		Reason: "shell-prompt", LastTransitionTime: time.Now(),
	}}
	fleet.SetConditions("a1", conds)
	fleet.SetConditions("ghost", conds) // must not panic

	snap := m.AllStatuses()["a1"]
	if len(snap.WatchdogConditions) != 1 || snap.WatchdogConditions[0].Reason != "shell-prompt" {
		t.Fatalf("conditions must ride AllStatuses snapshots, got %+v", snap.WatchdogConditions)
	}
}

func TestWatchdogLastProduction(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	m, _ := newWatchdogTestManager(t, map[string]string{"a1": "claude", "b1": "bob"})
	fleet := WatchdogFleet{M: m}

	// Pin the invariant every assertion below rests on: with UID 0, AgentHome
	// is $HOME, so the evidence written under this test's HOME is the evidence
	// LastProduction scans. A nonzero UID means a uid-map leaked into
	// NewManager and re-routed the scan to a per-UID home — which used to
	// surface as a baffling "LastProduction is the pane time, two hours off"
	// failure (#5631) instead of naming the cause.
	for _, name := range []string{"a1", "b1"} {
		if uid := m.agents[name].UID; uid != 0 {
			t.Fatalf("agent %s inherited UID %d from a leaked uid-map; AgentHome would skip $HOME and miss the state-file evidence", name, uid)
		}
	}

	// No evidence anywhere: pane never changed, no state dirs.
	if _, ok := fleet.LastProduction("a1"); ok {
		t.Fatal("no evidence must report ok=false")
	}
	if _, ok := fleet.LastProduction("ghost"); ok {
		t.Fatal("unknown agent has no evidence")
	}

	// Both fixtures derive from ONE clock read so their 1h59m spread is fixed
	// by construction: pane evidence sits 2h back (coincidentally the
	// watchdog's NoProductionFor default — no production threshold is in play
	// here) and the state-file mtime 1m back, so the mtime must win.
	now := time.Now()

	// Pane activity alone is evidence.
	paneTime := now.Add(-2 * time.Hour).Truncate(time.Second)
	m.agents["a1"].LastPaneChange = paneTime
	got, ok := fleet.LastProduction("a1")
	if !ok || !got.Equal(paneTime) {
		t.Fatalf("LastProduction = %v ok=%v, want pane change %v", got, ok, paneTime)
	}

	// A newer conversation-file mtime wins.
	projDir := filepath.Join(home, ".claude", "projects", claudeProjectDirName(filepath.Join(m.workDir, "a1")))
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	convo := filepath.Join(projDir, "session.jsonl")
	if err := os.WriteFile(convo, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	newer := now.Add(-time.Minute).Truncate(time.Second)
	if err := os.Chtimes(convo, newer, newer); err != nil {
		t.Fatal(err)
	}
	got, ok = fleet.LastProduction("a1")
	if !ok || !got.Equal(newer) {
		t.Fatalf("LastProduction = %v ok=%v, want state-file mtime %v", got, ok, newer)
	}

	// A backend with no known state dirs still reports pane evidence.
	m.agents["b1"].LastPaneChange = paneTime
	got, ok = fleet.LastProduction("b1")
	if !ok || !got.Equal(paneTime) {
		t.Fatalf("bob LastProduction = %v ok=%v, want %v", got, ok, paneTime)
	}
}

func TestWatchdogLastProductionClaudeUsesAgentProjectOnly(t *testing.T) {
	root := t.TempDir()
	oldSharedHome := sharedAgentHome
	sharedAgentHome = filepath.Join(root, "home")
	t.Cleanup(func() { sharedAgentHome = oldSharedHome })

	m, _ := newWatchdogTestManager(t, map[string]string{"alpha": "claude", "beta": "claude"})
	m.workDir = filepath.Join(root, "agents")
	fleet := WatchdogFleet{M: m}

	for name, uid := range map[string]int{"alpha": 2001, "beta": 2002} {
		m.agents[name].UID = uid
		home := interactiveHomePath(name)
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(sharedAgentHome, ".claude"), filepath.Join(home, ".claude")); err != nil {
			t.Fatal(err)
		}
	}

	alphaTime := time.Date(2026, 9, 23, 10, 0, 0, 0, time.UTC)
	betaTime := alphaTime.Add(2 * time.Hour)
	writeClaudeProjectEvidence(t, sharedAgentHome, m.workDir, "alpha", alphaTime)
	writeClaudeProjectEvidence(t, sharedAgentHome, m.workDir, "beta", betaTime)

	got, ok := fleet.LastProduction("alpha")
	if !ok || !got.Equal(alphaTime) {
		t.Fatalf("alpha LastProduction = %v ok=%v, want its own project mtime %v", got, ok, alphaTime)
	}
	got, ok = fleet.LastProduction("beta")
	if !ok || !got.Equal(betaTime) {
		t.Fatalf("beta LastProduction = %v ok=%v, want its own project mtime %v", got, ok, betaTime)
	}
}

func TestWatchdogLastProductionClaudeProjectNameExact(t *testing.T) {
	root := t.TempDir()
	oldSharedHome := sharedAgentHome
	sharedAgentHome = filepath.Join(root, "home")
	t.Cleanup(func() { sharedAgentHome = oldSharedHome })

	m, _ := newWatchdogTestManager(t, map[string]string{"sec": "claude", "sec-check": "claude"})
	m.workDir = filepath.Join(root, "agents")
	fleet := WatchdogFleet{M: m}

	for name, uid := range map[string]int{"sec": 2001, "sec-check": 2002} {
		m.agents[name].UID = uid
		home := interactiveHomePath(name)
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(sharedAgentHome, ".claude"), filepath.Join(home, ".claude")); err != nil {
			t.Fatal(err)
		}
	}

	secTime := time.Date(2026, 9, 23, 8, 0, 0, 0, time.UTC)
	secCheckTime := secTime.Add(3 * time.Hour)
	writeClaudeProjectEvidence(t, sharedAgentHome, m.workDir, "sec", secTime)
	writeClaudeProjectEvidence(t, sharedAgentHome, m.workDir, "sec-check", secCheckTime)

	got, ok := fleet.LastProduction("sec")
	if !ok || !got.Equal(secTime) {
		t.Fatalf("sec LastProduction = %v ok=%v, want exact project mtime %v", got, ok, secTime)
	}
}

func TestWatchdogLastProductionCodexUsesPerAgentCodexHome(t *testing.T) {
	root := t.TempDir()
	overrideCodexHomePrefix(t, filepath.Join(root, ".codex-"))
	t.Setenv("HOME", filepath.Join(root, "shared-home"))
	m, _ := newWatchdogTestManager(t, map[string]string{"alpha": "codex", "beta": "codex"})
	fleet := WatchdogFleet{M: m}

	alphaTime := time.Date(2026, 9, 23, 9, 0, 0, 0, time.UTC)
	betaTime := alphaTime.Add(90 * time.Minute)
	writeCodexSessionEvidence(t, "alpha", alphaTime)
	writeCodexSessionEvidence(t, "beta", betaTime)

	got, ok := fleet.LastProduction("alpha")
	if !ok || !got.Equal(alphaTime) {
		t.Fatalf("alpha codex LastProduction = %v ok=%v, want own CODEX_HOME mtime %v", got, ok, alphaTime)
	}
	got, ok = fleet.LastProduction("beta")
	if !ok || !got.Equal(betaTime) {
		t.Fatalf("beta codex LastProduction = %v ok=%v, want own CODEX_HOME mtime %v", got, ok, betaTime)
	}
}

func writeClaudeProjectEvidence(t *testing.T, home, workDir, agentName string, mtime time.Time) {
	t.Helper()
	dir := filepath.Join(home, ".claude", "projects", claudeProjectDirName(filepath.Join(workDir, agentName)))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func writeCodexSessionEvidence(t *testing.T, agentName string, mtime time.Time) {
	t.Helper()
	dir := filepath.Join(codexHomePath(agentName), "sessions", "2026", "09", "23")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func TestNewestMtimeBounds(t *testing.T) {
	if _, ok := newestMtime(filepath.Join(t.TempDir(), "missing")); ok {
		t.Fatal("missing dir has no mtime")
	}
	root := t.TempDir()
	// Files below the depth bound are ignored.
	deep := filepath.Join(root, "a", "b", "c", "d")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	deepFile := filepath.Join(deep, "too-deep.txt")
	if err := os.WriteFile(deepFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(deepFile, future, future); err != nil {
		t.Fatal(err)
	}
	shallow := filepath.Join(root, "recent.txt")
	if err := os.WriteFile(shallow, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	want := time.Now().Add(-time.Minute).Truncate(time.Second)
	if err := os.Chtimes(shallow, want, want); err != nil {
		t.Fatal(err)
	}
	got, ok := newestMtime(root)
	if !ok || !got.Equal(want) {
		t.Fatalf("newestMtime = %v ok=%v, want shallow file %v (depth bound must hold)", got, ok, want)
	}

	capped := t.TempDir()
	stale := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	for i := 0; i < productionScanMaxEntries+50; i++ {
		path := filepath.Join(capped, fmt.Sprintf("a-%03d.jsonl", i))
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, stale, stale); err != nil {
			t.Fatal(err)
		}
	}
	recent := time.Now().Add(-30 * time.Second).Truncate(time.Second)
	recentPath := filepath.Join(capped, "z-recent.jsonl")
	if err := os.WriteFile(recentPath, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(recentPath, recent, recent); err != nil {
		t.Fatal(err)
	}
	got, ok = newestMtime(capped)
	if !ok || !got.Equal(recent) {
		t.Fatalf("newestMtime with capped files = %v ok=%v, want newest-by-age %v", got, ok, recent)
	}
}

// TestWatchdogObserveCredentialProvenIsClaudeOnly pins the restriction that
// keeps the reconciler's alert suppression honest.
//
// Observation.CredentialProven exists so the watchdog can tell "login prompt
// over a credential a restart can redeem" from "genuinely logged out" and skip
// paging an operator for the former. That is only safe where the evidence is
// proof of USABILITY. credentialFileProves verifies an expiry for claude, but
// answers copilot and codex by the PRESENCE of a token file — and a
// stale-but-present copilot token is precisely the state an operator must be
// told about. Letting presence read as proof would silence the alert that is
// the only signal their fleet is logged out.
func TestWatchdogObserveCredentialProvenIsClaudeOnly(t *testing.T) {
	stageSharedClaudeCredential(t, map[string]any{
		"accessToken": "sk-ant-oat-live",
		"expiresAt":   time.Now().Add(4 * time.Hour).UnixMilli(),
	})
	m, panes := newWatchdogTestManager(t, map[string]string{
		"scanner": "claude",
		"helper":  "copilot",
	})
	// Presence-only evidence for copilot: credentialFileProves returns true on
	// a held token without ever checking whether it still works.
	m.SetCopilotToken("gho_stale_but_present")
	(*panes)["scanner"] = "❯ "
	(*panes)["helper"] = "❯ "

	fleet := WatchdogFleet{M: m}

	obs, err := fleet.Observe("scanner")
	if err != nil {
		t.Fatalf("observe claude agent: %v", err)
	}
	if !obs.CredentialProven {
		t.Fatal("claude agent with a live credential must report CredentialProven: its expiry is verifiable")
	}

	obs, err = fleet.Observe("helper")
	if err != nil {
		t.Fatalf("observe copilot agent: %v", err)
	}
	if obs.CredentialProven {
		t.Fatal("copilot evidence is presence-only and must never read as proof — doing so suppresses the operator's re-authentication alert")
	}
}

// #11910: WatchdogFleet reports the governor's deliberate kick suppression to
// the reconciler; a nil func means no suppression (the pre-#11910 behaviour).
func TestWatchdogKickSuppressedReason(t *testing.T) {
	var _ watchdog.KickSuppressionReporter = WatchdogFleet{}

	if got := (WatchdogFleet{}).KickSuppressedReason("strategist"); got != "" {
		t.Errorf("nil KickSuppressed must report no suppression, got %q", got)
	}
	f := WatchdogFleet{KickSuppressed: func(name string) string {
		if name == "strategist" {
			return "cadence paused in idle mode"
		}
		return ""
	}}
	if got := f.KickSuppressedReason("strategist"); got != "cadence paused in idle mode" {
		t.Errorf("KickSuppressedReason(strategist) = %q, want the injected reason", got)
	}
	if got := f.KickSuppressedReason("scanner"); got != "" {
		t.Errorf("KickSuppressedReason(scanner) = %q, want \"\"", got)
	}
}
