package agent

import (
	"fmt"
	"time"
)

// kickChunkPauseUnlocked waits out one delivery pause with m.mu released,
// then re-acquires it and re-validates that the kick still belongs to the
// session it was pinned to. Despite the name it backs every unlocked pause
// in delivery, not only the inter-chunk one: the setup pauses (Ctrl-C/Ctrl-U,
// /clear, text-to-Enter) and the pre-Enter pause use it too (#22757).
//
// Returns false if the agent disappeared, was replaced, restarted, or was
// paused/stopped by an operator while unlocked, meaning the remaining chunks
// must not be typed — the pane they would land in is a different run's, or
// the operator took the agent out of service. This mirrors the epoch
// revalidation SendKick already does around waitForInputPromptForAgent
// (#7363).
//
// The identity check is deliberately pointer-based as well as epoch-based: a
// replacement AgentProcess for the same name starts its kickEpoch at zero, so
// an epoch comparison alone could alias a fresh object as "unchanged".
//
// Always returns with m.mu held, including on the false path, so callers can
// keep their `Locked` contract.
func (m *Manager) kickChunkPauseUnlocked(agent *AgentProcess, epoch int, d time.Duration) bool {
	name := agent.Name
	wasHalted := kickOperatorHaltedLocked(agent)
	m.mu.Unlock()
	time.Sleep(d)
	m.mu.Lock()
	current, ok := m.agents[name]
	if !ok || current != agent {
		return false
	}
	if agent.kickEpoch != epoch {
		return false
	}
	// Pause and Stop change State but do not bump kickEpoch, and both can land
	// while m.mu is released. An operator halt must stop the typist too.
	// Only a transition during the pause counts: callers have already checked
	// the agent was deliverable when delivery began.
	return wasHalted || !kickOperatorHaltedLocked(agent)
}

// kickOperatorHaltedLocked reports whether an operator Pause or Stop has
// taken the agent out of service. Caller holds m.mu.
func kickOperatorHaltedLocked(agent *AgentProcess) bool {
	return agent.Paused || agent.State == StatePaused || agent.State == StateStopped
}

// kickAbandonedErr is the error for a kick abandoned after an unlocked pause
// reported the session gone. typed says whether any kick text had already
// reached the pane (the final pre-Enter pause) or not (setup pauses). attrs
// are extra log attributes for the call site's context; the mid-send path
// passes sent_runes/total_runes so a partially typed kick is visible in the
// log. Caller holds m.mu, so the state read here is the one that ended the
// pause.
func (m *Manager) kickAbandonedErr(agent *AgentProcess, trigger string, typed bool, attrs ...any) error {
	if kickOperatorHaltedLocked(agent) && m.agents[agent.Name] == agent {
		m.logger.Info("kick delivery abandoned: agent paused or stopped during delivery",
			"agent", agent.Name, "trigger", trigger, "typed", typed)
		return fmt.Errorf("%w: agent %s cannot be kicked: %s", errKickCancelledByOperator, agent.Name, notRunningReason(agent))
	}
	stage := "setup"
	if typed {
		stage = "send, before submit"
	}
	m.logger.Warn("kick delivery abandoned: agent restarted during "+stage,
		append([]any{"agent", agent.Name, "trigger", trigger}, attrs...)...)
	return fmt.Errorf("%w: agent %s restarted during kick %s", errKickCancelledByRestart, agent.Name, stage)
}
