package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux"
)

// Kick dispatch phases and KickDispatch are defined in pkg/crux as part
// of the Crux runtime surface (hivecommons/hive#13536); aliased here.
const (
	KickPhasePending   = crux.KickPhasePending
	KickPhaseDelivered = crux.KickPhaseDelivered
	KickPhaseFailed    = crux.KickPhaseFailed
)

// KickDispatch is the observable outcome of one asynchronous kick; see
// crux.KickDispatch.
type KickDispatch = crux.KickDispatch

// kickDispatchRegistry holds the latest dispatch per agent plus the in-flight
// guard. It is deliberately independent of m.mu: the background delivery
// goroutine settles a dispatch while holding no manager lock at all, and a
// concurrent poll of KickDispatchState must never contend with the launch
// path.
type kickDispatchRegistry struct {
	mu      sync.Mutex
	byAgent map[string]*KickDispatch
}

func (r *kickDispatchRegistry) begin(name string) (*KickDispatch, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.byAgent == nil {
		r.byAgent = make(map[string]*KickDispatch)
	}
	if cur, ok := r.byAgent[name]; ok && cur.Pending() {
		// Already in flight. Return the existing dispatch and refuse to start
		// a second delivery — this is the exactly-once guarantee.
		return cur, false
	}
	d := &KickDispatch{Agent: name, Phase: KickPhasePending, QueuedAt: time.Now()}
	r.byAgent[name] = d
	return d, true
}

func (r *kickDispatchRegistry) settle(name, phase, errMsg string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.byAgent[name]
	if !ok || !d.Pending() {
		return
	}
	d.Phase = phase
	d.Error = errMsg
	d.SettledAt = time.Now()
}

// settleDispatch settles ONE specific dispatch, and only while it is still the
// agent's current pending one. A delivery goroutine must settle the dispatch
// it was started for, never "whatever is pending for this agent now": after a
// restart cancels its dispatch (#7363) a fresh SendKickAsync may already have
// registered a new one, and the stale goroutine's failure must not be written
// over that live dispatch.
func (r *kickDispatchRegistry) settleDispatch(d *KickDispatch, phase, errMsg string) {
	if d == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, ok := r.byAgent[d.Agent]
	if !ok || cur != d || !d.Pending() {
		return
	}
	d.Phase = phase
	d.Error = errMsg
	d.SettledAt = time.Now()
}

// cancel fails the agent's pending dispatch, if any, with the given reason and
// reports whether one was pending. Called by the restart path (#7363): the
// operator's poll then sees "failed: cancelled by restart" right away instead
// of "pending" for however long the relaunched CLI takes to show a prompt —
// and the goroutine behind it, which checks the kick epoch before typing,
// never delivers.
func (r *kickDispatchRegistry) cancel(name, reason string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.byAgent[name]
	if !ok || !d.Pending() {
		return false
	}
	d.Phase = KickPhaseFailed
	d.Error = reason
	d.SettledAt = time.Now()
	return true
}

func (r *kickDispatchRegistry) get(name string) (KickDispatch, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.byAgent[name]
	if !ok {
		return KickDispatch{}, false
	}
	return *d, true
}

func (r *kickDispatchRegistry) recordForTest(d KickDispatch) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.byAgent == nil {
		r.byAgent = make(map[string]*KickDispatch)
	}
	cp := d
	r.byAgent[d.Agent] = &cp
}

// KickDispatchState returns the most recent asynchronous kick dispatch for an
// agent and whether one exists. The dashboard polls this to report the true
// outcome after answering the POST with 202.
func (m *Manager) KickDispatchState(name string) (KickDispatch, bool) {
	return m.kickDispatches.get(name)
}

// RecordKickDispatchForTest seeds a KickDispatch directly into the manager's
// registry. TEST HOOK ONLY: used by dashboard package tests to exercise
// handleKickStatus response formatting without running a live background kick
// delivery goroutine.
func (m *Manager) RecordKickDispatchForTest(d KickDispatch) {
	m.kickDispatches.recordForTest(d)
}

// ValidateKick checks the fast deterministic preconditions for a kick without
// claiming an in-flight slot or delivering a prompt. It exists for callers that
// must delay message construction until another subsystem is ready while still
// preserving the dashboard API's synchronous 400 contract for non-running
// agents.
func (m *Manager) ValidateKick(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	agent, ok := m.agents[name]
	if !ok {
		return fmt.Errorf("agent %s not found", name)
	}
	if m.agentSandboxEnabledLocked(agent) {
		_, err := m.validateSandboxKickLocked(agent)
		return err
	}
	return m.validatePaneKickLocked(agent, name)
}

// SendKickAsync validates a kick's preconditions synchronously and then
// performs the slow delivery in the background, returning as soon as the kick
// is queued.
//
// The returned bool reports whether THIS call started a new delivery. False
// with a nil error means a delivery for the same agent was already in flight
// and this call was deduplicated — the operator's second click is a no-op, not
// a second prompt.
//
// A non-nil error is a genuine, definitive failure (agent unknown, paused,
// stopped, no tmux session, sandbox kick rejected) and callers should report it
// as such. Sandbox-backed agents keep the synchronous path entirely: their
// kick has no pane wait, so there is no slow leg to move off the request.
//
// MUST NOT be called with m.mu held.
func (m *Manager) SendKickAsync(name string, message string) (started bool, err error) {
	m.mu.Lock()

	agent, ok := m.agents[name]
	if !ok {
		m.mu.Unlock()
		return false, fmt.Errorf("agent %s not found", name)
	}

	// Sandbox kicks start a container, not a pane wait. They are already fast
	// and fully synchronous, so run them inline and report the real result.
	if m.agentSandboxEnabledLocked(agent) {
		sErr := m.startSandboxKickLocked(agent, message, "sandbox-kick")
		recordKickFailureLocked(agent, sErr)
		if errors.Is(sErr, errSandboxAtCapacity) {
			// Queue an over-cap kick instead of failing it (#21499).
			_, qerr := m.enqueueKickLocked(name, "", message)
			m.mu.Unlock()
			if qerr != nil {
				return false, qerr
			}
			if _, fresh := m.kickDispatches.begin(name); fresh {
				m.kickDispatches.settle(name, KickPhaseDelivered, "")
			}
			return true, nil
		}
		m.mu.Unlock()
		if sErr != nil {
			return false, sErr
		}
		// Record it as already delivered so a client polling the dispatch
		// state settles immediately instead of waiting out its poll budget on
		// a kick that never had an asynchronous leg.
		if _, fresh := m.kickDispatches.begin(name); fresh {
			m.kickDispatches.settle(name, KickPhaseDelivered, "")
		}
		return true, nil
	}

	if err := m.validatePaneKickLocked(agent, name); err != nil {
		recordKickFailureLocked(agent, err)
		m.mu.Unlock()
		return false, err
	}

	m.mu.Unlock()

	// Claim the in-flight slot BEFORE spawning, so two concurrent callers can
	// never both spawn. The loser returns started=false with no error.
	dispatch, fresh := m.kickDispatches.begin(name)
	if !fresh {
		m.logger.Info("kick already in flight, not delivering again", "name", name)
		return false, nil
	}

	go func() {
		if dErr := m.deliverKickAsync(name, message); dErr != nil {
			m.kickDispatches.settleDispatch(dispatch, KickPhaseFailed, dErr.Error())
			m.logger.Warn("async kick delivery failed", "name", name, "error", dErr)
			return
		}
		m.kickDispatches.settleDispatch(dispatch, KickPhaseDelivered, "")
	}()

	return true, nil
}

func (m *Manager) validatePaneKickLocked(agent *AgentProcess, name string) error {
	if agent.State != StateRunning {
		if m.sharedPool == nil || agent.State != StateStopped || agent.Paused || agent.OperatorStopped {
			return fmt.Errorf("agent %s cannot be kicked: %s", name, notRunningReason(agent))
		}
	}
	if remaining := m.providerErrorBackoffRemainingLocked(agent, time.Now()); remaining > 0 {
		class, line := agent.ProviderErrorClass, agent.ProviderErrorLine
		return fmt.Errorf("agent %s blocked: inference (%s): %s; next provider probe in %v",
			name, class, line, remaining.Round(time.Second))
	}
	if err := m.restartKickHoldErrLocked(agent, time.Now()); err != nil {
		return err
	}
	if agent.State == StateRunning && !m.tmuxSessionExistsForAgent(agent) {
		return fmt.Errorf("tmux session %s not found", agent.tmuxSession)
	}
	return nil
}

// deliverKickAsync is the slow half of SendKickAsync, run on its own
// goroutine. It re-checks liveness under the lock (the agent can be paused or
// restarted between queueing and delivery), recovers a crashed or
// consent-wedged CLI, waits for the input prompt, and types the message.
//
// It holds NO lock on entry and holds none on return; every m.mu acquisition
// below is balanced within this function, mirroring SendKick's unlock/relock
// dance around the two slow waits.
func (m *Manager) deliverKickAsync(name, message string) (err error) {
	m.mu.Lock()
	agent, ok := m.agents[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("agent %s not found", name)
	}
	kickAgent := agent
	defer func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.agents[name] == kickAgent {
			recordKickFailureLocked(kickAgent, err)
		}
	}()
	if agent.State != StateRunning {
		if m.sharedPool != nil && agent.State == StateStopped && !agent.Paused && !agent.OperatorStopped {
			m.mu.Unlock()
			if err := m.Start(context.Background(), name); err != nil {
				return fmt.Errorf("auto-start stopped agent for kick: %w", err)
			}
			m.mu.Lock()
			agent, ok = m.agents[name]
			if !ok || agent.State != StateRunning {
				m.mu.Unlock()
				return fmt.Errorf("agent %s failed to enter running state", name)
			}
		} else {
			reason := notRunningReason(agent)
			m.mu.Unlock()
			return fmt.Errorf("agent %s cannot be kicked: %s", name, reason)
		}
	}
	if remaining := m.providerErrorBackoffRemainingLocked(agent, time.Now()); remaining > 0 {
		class, line := agent.ProviderErrorClass, agent.ProviderErrorLine
		m.mu.Unlock()
		return fmt.Errorf("agent %s blocked: inference (%s): %s; next provider probe in %v",
			name, class, line, remaining.Round(time.Second))
	}

	// Detect a crashed CLI (bare shell) or a CLI stuck on a consent screen and
	// restart before sending — identical to SendKick's recovery. A consent pane
	// contains "❯" so it passes the marker check, but a kick typed into it is
	// consumed by the menu, or by bash once "No, exit" exits the CLI.
	pane := m.captureVisiblePaneForAgent(agent)
	if !paneHasCLIMarker(pane) || paneShowsConsentScreen(pane) {
		consentScreen := paneShowsConsentScreen(pane)
		backend := effectiveBackend(agent) // read under m.mu; see logCLIRestartBeforeKick
		m.mu.Unlock()
		// Answer the bypass consent screen in place: a restart relaunches
		// into the same screen and the kick never lands (#14307).
		if !consentScreen || !m.acceptBypassConsentForKick(agent, pane) {
			if consentScreen {
				// Same wedge bookkeeping as SendKick — see noteConsentWedge.
				m.noteConsentWedge(name)
			}
			m.logCLIRestartBeforeKick(name, backend, pane, consentScreen)
			if err := m.restartForKick(context.Background(), name); err != nil {
				return fmt.Errorf("failed to restart crashed agent %s: %w", name, err)
			}
			if !m.waitForCLIReadyForAgent(agent) {
				return fmt.Errorf("agent %s CLI did not become ready after restart", name)
			}
		}
		m.mu.Lock()
		agent, ok = m.agents[name]
		if !ok {
			m.mu.Unlock()
			return fmt.Errorf("agent %s disappeared after restart", name)
		}
	}

	// Pin this delivery to the agent's CURRENT session (#7363). Captured after
	// the recovery restart above, which this delivery itself initiated, and
	// checked again before typing: any OTHER restart that lands while we wait
	// below — an operator's dashboard restart above all — bumps the epoch, and
	// this message is then dropped rather than typed into the relaunched CLI.
	// A restart is the operator saying "stop"; replaying the very work it
	// interrupted is how a 71 KB prompt looped forever on a live spoke.
	epoch := agent.kickEpoch

	// Wait for the input prompt (❯) before sending — the CLI may be showing a
	// trust prompt or still initializing even though the pane matched a broad
	// marker like "Copilot". This is the leg that can take up to
	// inputPromptTimeout and is exactly why this function is not on the request
	// path. Exhausting it is a genuine failure and is reported as one. The
	// wait also returns early the moment a restart invalidates this kick, so
	// the goroutine does not linger for the whole relaunch.
	m.mu.Unlock()
	if ready, reason := m.waitForInputPromptForAgentReason(agent, m.kickEpochChangedFn(agent, epoch)); !ready {
		if m.kickEpochChanged(agent, epoch) {
			return fmt.Errorf("%w: agent %s restarted while the kick was waiting for its input prompt", errKickCancelledByRestart, name)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		notReady := kickPromptNotReadyErr(name, reason)
		if current, ok := m.agents[name]; ok && current == agent && agent.kickEpoch == epoch {
			now := time.Now()
			m.markKickUndeliverableLocked(agent, now, reason)
			// A live turn is a busy deferral, not a delivery failure: wrap
			// ErrAgentBusy so the deferred recordKickFailureLocked skips it
			// and deep health does not count a working agent as down.
			return m.kickNotReadyErrorLocked(agent, now, notReady)
		}
		return notReady
	}

	m.mu.Lock()
	defer m.mu.Unlock()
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
	return m.deliverKickLocked(agent, message, "send-kick")
}
