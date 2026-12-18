package agent

// Regression tests for #22757: kick delivery must not hold Manager.mu across
// its fixed setup sleeps (C-c/C-u, /clear, text-to-Enter), on the interactive
// path or on either headless path. A held lock starves AllStatuses, the
// dashboard and the hub heartbeat for the length of the sleeps.

import (
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// kickSetupCase configures one delivery path under test.
type kickSetupCase struct {
	name  string
	setup func(t *testing.T, agent *AgentProcess)
}

var kickSetupCases = []kickSetupCase{
	{"interactive cli", func(*testing.T, *AgentProcess) {}},
	{"claude headless", func(t *testing.T, a *AgentProcess) {
		a.Config.Backend = "litellm"
		a.Config.HeadlessTurns = boolPtrHT(true)
		a.claudeHeadlessTurnCmd = "'claude' '--model' 'qwen'"
		t.Cleanup(func() { _ = os.Remove(filepath.Join(agentStateDir, ".hive-claude-prompt-"+a.Name+".txt")) })
	}},
	{"agy headless", func(t *testing.T, a *AgentProcess) {
		a.Config.Backend = "agy"
		t.Cleanup(func() { _ = os.Remove(filepath.Join(agentStateDir, ".hive-agy-prompt-"+a.Name+".txt")) })
	}},
}

// slowKickDelays stretches every setup pause to d for the test.
func slowKickDelays(t *testing.T, d time.Duration) {
	t.Helper()
	oldStale, oldText, oldClear := staleCheckDelay, textToEnterDelay, clearBeforeKickDelay
	staleCheckDelay, textToEnterDelay, clearBeforeKickDelay = d, d, d
	t.Cleanup(func() { staleCheckDelay, textToEnterDelay, clearBeforeKickDelay = oldStale, oldText, oldClear })
}

// startKickAtFirstClear runs a kick in a goroutine and returns once it is
// inside its first setup pause (the C-u / C-c clear has been sent). submitted
// flips when the delivery reaches its final Enter, which is after every pause.
func startKickAtFirstClear(t *testing.T, tc kickSetupCase) (m *Manager, agent *AgentProcess, submitted *atomic.Bool, result chan error) {
	t.Helper()
	m, agent, _ = kickLogTestManager(t, "")
	tc.setup(t, agent)
	termSeams(m).captureVisiblePane = func(*AgentProcess) string {
		return claudeHeadlessReadyMarker + "\n" + agyHeadlessReadyMarker + "\n❯ "
	}
	inSetup := make(chan struct{})
	var once atomic.Bool
	submitted = &atomic.Bool{}
	termSeams(m).sendKeys = func(_ *AgentProcess, keys ...string) {
		for _, k := range keys {
			switch k {
			case "C-u", "C-c":
				if once.CompareAndSwap(false, true) {
					close(inSetup)
				}
			case "Enter":
				submitted.Store(true)
			}
		}
	}
	termSeams(m).sendLiteral = func(*AgentProcess, string) {}
	result = make(chan error, 1)
	go func() { result <- deliverKickHeld(m, agent, "analyze coverage", "send-kick") }()
	select {
	case <-inSetup:
	case <-time.After(5 * time.Second):
		t.Fatal("delivery never reached its first setup pause")
	}
	return m, agent, submitted, result
}

func TestDeliverKick_SetupPausesDoNotHoldManagerLock(t *testing.T) {
	for _, tc := range kickSetupCases {
		t.Run(tc.name, func(t *testing.T) {
			slowKickDelays(t, 400*time.Millisecond)
			m, agent, submitted, result := startKickAtFirstClear(t, tc)

			got := make(chan struct{})
			go func() { m.AllStatuses(); close(got) }()
			select {
			case <-got:
			case <-time.After(3 * time.Second):
				t.Fatal("AllStatuses blocked while a kick delivery was in its setup pause (#22757)")
			}
			// If the lock had been held through every pause, AllStatuses could
			// only have returned after the final Enter.
			if submitted.Load() {
				t.Fatal("AllStatuses only returned after delivery finished: m.mu was held across the setup pauses")
			}
			if err := <-result; err != nil {
				t.Fatalf("delivery failed: %v", err)
			}
			if agent.LastKick == nil {
				t.Error("delivered kick not recorded")
			}
		})
	}
}

func TestDeliverKick_RestartDuringSetupAbandonsKick(t *testing.T) {
	for _, tc := range kickSetupCases {
		t.Run(tc.name, func(t *testing.T) {
			slowKickDelays(t, 200*time.Millisecond)
			m, agent, submitted, result := startKickAtFirstClear(t, tc)

			m.mu.Lock()
			agent.kickEpoch++
			m.mu.Unlock()

			err := <-result
			if !errors.Is(err, errKickCancelledByRestart) {
				t.Fatalf("err = %v, want errKickCancelledByRestart", err)
			}
			if agent.LastKick != nil {
				t.Error("an abandoned kick must leave LastKick unset")
			}
			if submitted.Load() {
				t.Error("Enter was sent for an abandoned kick")
			}
			if agent.kickDelivering.Load() {
				t.Error("kickDelivering claim not released after abandon")
			}
		})
	}
}
