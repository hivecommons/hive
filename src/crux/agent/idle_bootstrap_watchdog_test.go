package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/config"
)

// TestIdleBootstrapKickDoesNotArmWatchdog: "READY" with no tool call is the
// right answer to the idle bootstrap prompt, so the post-kick watchdog must
// not nudge it into acting (#27106).
func TestIdleBootstrapKickDoesNotArmWatchdog(t *testing.T) {
	m := NewManager(map[string]config.AgentConfig{
		"vinf": {Backend: "vllm"},
	}, discardLogger(), ProjectContext{})
	m.mu.RLock()
	agent := m.agents["vinf"]
	m.mu.RUnlock()

	// A real kick arms the watchdog.
	m.mu.Lock()
	m.recordDeliveredKickLocked(agent, "[agent:vinf] scan the repo", "send-kick")
	m.mu.Unlock()
	if agent.lastInferKickAt.IsZero() {
		t.Fatal("a work kick must arm the post-kick watchdog")
	}
	agent.lastWatchdogNudge = inferenceActionNudgeMessage

	// The bootstrap prompt disarms it, even though a previous kick armed it.
	m.mu.Lock()
	m.recordDeliveredKickLocked(agent, inferenceIdleBootstrapPrompt, "startup")
	m.mu.Unlock()
	if !agent.lastInferKickAt.IsZero() || agent.lastInferKickPane != "" {
		t.Fatal("the idle bootstrap prompt must leave the watchdog disarmed")
	}
	if agent.lastWatchdogNudge != "" {
		t.Fatal("a new kick must clear the recorded watchdog nudge")
	}

	readyPane := "❯ " + inferenceIdleBootstrapPrompt + "\n⏺ READY\n❯ \n? for shortcuts"
	m.nudgeIfKickStalled("vinf", readyPane)
	if agent.ActionNudges != 0 || agent.StallNudges != 0 {
		t.Fatalf("bootstrap READY reply must not be nudged: action=%d stall=%d", agent.ActionNudges, agent.StallNudges)
	}
}

// TestWatchdogNudgeReachesTrajectoryIntent: a nudge Hive typed must be part
// of the intent trajectory review judges, so work it asked for is not read
// as defying the kick before it (#27106).
func TestWatchdogNudgeReachesTrajectoryIntent(t *testing.T) {
	if got := trajectoryIntent("do X", ""); got != "do X" {
		t.Fatalf("no nudge: intent = %q, want the kick unchanged", got)
	}
	got := trajectoryIntent("do X", inferenceActionNudgeMessage)
	if !strings.HasPrefix(got, "do X") || !strings.Contains(got, inferenceActionNudgeMessage) || !strings.Contains(got, "Hive itself") {
		t.Fatalf("nudge missing from intent: %q", got)
	}

	m := NewManager(map[string]config.AgentConfig{
		"vinf": {Backend: "vllm"},
	}, discardLogger(), ProjectContext{})
	m.mu.RLock()
	agent := m.agents["vinf"]
	m.mu.RUnlock()
	prosePane := "❯ [agent:vinf] fix it\n⏺ Here is a plan.\n❯ \n? for shortcuts"
	agent.lastInferKickAt = time.Now().Add(-inferenceActionNudgeGrace - time.Minute)
	agent.lastInferKickPane = paneContentHash("pane at kick delivery")
	m.nudgeIfKickStalled("vinf", prosePane)
	if agent.ActionNudges != 1 || agent.lastWatchdogNudge != inferenceActionNudgeMessage {
		t.Fatalf("action nudge must be recorded: nudges=%d recorded=%q", agent.ActionNudges, agent.lastWatchdogNudge)
	}
}
