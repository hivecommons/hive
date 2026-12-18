package agent

import (
	"fmt"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/kubejob"
	"github.com/hivecommons/hive/crux/sandbox"
)

// Audit actions for the Job runtime's infrastructure failures
// (hivecommons/hive#18811). Each detail names the node when it is known.
const (
	auditSandboxNodeUnhealthy      = "sandbox_node_unhealthy"
	auditSandboxNodeRetry          = "sandbox_node_unhealthy_retry"
	auditSandboxWaitingForNode     = "sandbox_waiting_for_node"
	auditSandboxWaitingForNodeFail = "sandbox_waiting_for_node_failed"
	// auditSandboxSetupFailed: a sandbox.setup command failed (#19574).
	auditSandboxSetupFailed = "sandbox_setup_failed"
	// auditSandboxTimeout: a kick hit its run deadline. Its detail names the
	// phase, elapsed time, last activity and kick log, and the audit
	// callback files one deduped work item per agent+repo series.
	auditSandboxTimeout = "sandbox_timeout"
	// auditSandboxWaitingForStart and auditSandboxJobNeverStarted: a placed
	// kick pod's sandbox did not start (#22253); the second is the failure
	// after the start grace, with the node and the pod-start detail.
	auditSandboxWaitingForStart = "sandbox_waiting_for_start"
	auditSandboxJobNeverStarted = "sandbox_job_never_started"
	// auditSandboxStartExtended and auditSandboxJobStartStalled: the pod was
	// pulling its images past the start grace, so the grace was extended, and
	// the failure at the extension's cap (#22507). auditSandboxNodeAvoided: a
	// node the job_never_started breaker keeps kicks off.
	auditSandboxStartExtended   = "sandbox_start_grace_extended"
	auditSandboxJobStartStalled = "sandbox_job_start_stalled"
	auditSandboxNodeAvoided     = "sandbox_node_avoided"
	// auditSandboxJobNeverStartedRetry: a never-started kick is being
	// re-created on another node, with the hung node and its pod-start
	// detail (#22510), so the audit trail names the node even when the
	// retry succeeds.
	auditSandboxJobNeverStartedRetry = "sandbox_job_never_started_retry"
	// neverStartedKeySep joins the (agent, node, pod-start detail) parts of the
	// never-started self-report key.
	neverStartedKeySep = "|"
)

// sandboxPhases holds the live phase of each in-flight sandboxed kick, keyed by
// the agent. It lives beside AgentProcess rather than on it because manager.go
// is at its crux file-size ratchet; every read and write is under m.mu anyway,
// the sync.Map only keeps the package-level table race-free across Managers.
var sandboxPhases sync.Map

func setSandboxPhase(a *AgentProcess, p crux.SandboxPhase) { sandboxPhases.Store(a, p) }

func clearSandboxPhase(a *AgentProcess) { sandboxPhases.Delete(a) }

// sandboxPhaseOf returns a copy of the agent's live phase, or nil.
func sandboxPhaseOf(a *AgentProcess) *crux.SandboxPhase {
	v, ok := sandboxPhases.Load(a)
	if !ok {
		return nil
	}
	p, ok := v.(crux.SandboxPhase)
	if !ok {
		return nil
	}
	return &p
}

// prepareJobKickLocked wires sandbox.preflight, sandbox.setup and the
// scheduling events into the launcher of a job-runtime kick. A test factory's
// launcher is left alone. A preflight or setup configured for another runtime
// is reported and ignored: both only have a meaning on the Job runtime, where
// they run in the Job's own container.
func (m *Manager) prepareJobKickLocked(launcher sandbox.Launcher, agent *AgentProcess, runtime string) {
	preflight := agent.Config.SandboxPreflight(m.sandboxConfig)
	setup := agent.Config.SandboxSetup(m.sandboxConfig)
	if runtime != config.SandboxRuntimeJob {
		if len(preflight.Commands) > 0 {
			m.logger.Warn("sandbox.preflight is set but the runtime is not job; the preflight is ignored", "name", agent.Name, "runtime", runtime)
		}
		if setup.Enabled() {
			m.logger.Warn("sandbox.setup is set but the runtime is not job; the setup step is ignored", "name", agent.Name, "runtime", runtime)
		}
		return
	}
	kl, ok := launcher.(*kubejob.Launcher)
	if !ok {
		return
	}
	kl.Options.Preflight = preflight.Commands
	kl.Options.PreflightTimeout = time.Duration(preflight.TimeoutS) * time.Second
	kl.Options.PreflightTotalTimeout = time.Duration(preflight.TotalTimeoutS) * time.Second
	kl.Options.PreflightRetryDelay = time.Duration(preflight.RetryDelayS) * time.Second
	kl.Options.Setup = setup.Commands
	kl.Options.SetupHealth = setup.HealthCommands
	kl.Options.SetupTimeout = time.Duration(setup.TimeoutS) * time.Second
	kl.Options.SetupTotalTimeout = time.Duration(setup.TotalTimeoutS) * time.Second
	name := agent.Name
	kl.Options.OnEvent = func(e kubejob.Event) { m.onJobEvent(name, e) }
}

// onJobEvent records what the launcher reports while a Job is placed: the
// pod waiting for a node (shown on the dashboard until it lands) and a
// preflight failure that is being retried on another node.
func (m *Manager) onJobEvent(name string, e kubejob.Event) {
	m.mu.Lock()
	defer m.mu.Unlock()
	agent, ok := m.agents[name]
	if !ok {
		return
	}
	switch e.Kind {
	case kubejob.EventWaitingForNode:
		setSandboxPhase(agent, crux.SandboxPhase{Phase: sandbox.FailReasonWaitingForNode, Detail: e.Detail, Since: time.Now()})
		if agent.OutputBuffer != nil {
			agent.OutputBuffer.Write("sandbox Job waiting for a node: " + e.Detail)
		}
		m.auditSandbox(name, auditSandboxWaitingForNode, "reason="+e.Detail)
	case kubejob.EventScheduled:
		clearSandboxPhase(agent)
	case kubejob.EventWaitingForStart:
		setSandboxPhase(agent, crux.SandboxPhase{Phase: sandbox.FailReasonJobNeverStarted, Detail: e.Detail, Since: time.Now()})
		if agent.OutputBuffer != nil {
			agent.OutputBuffer.Write("sandbox Job pod on " + e.Node + " has not started: " + e.Detail)
		}
		m.auditSandbox(name, auditSandboxWaitingForStart, fmt.Sprintf("node=%s %s", e.Node, e.Detail))
	case kubejob.EventStarted:
		clearSandboxPhase(agent)
	case kubejob.EventStartExtended:
		if agent.OutputBuffer != nil {
			agent.OutputBuffer.Write("sandbox Job pod on " + e.Node + " is still pulling its images; start grace extended: " + e.Detail)
		}
		m.auditSandbox(name, auditSandboxStartExtended, fmt.Sprintf("node=%s %s", e.Node, e.Detail))
	case kubejob.EventNodeAvoided:
		if agent.OutputBuffer != nil {
			agent.OutputBuffer.Write("sandbox Job avoids node " + e.Node + ": its kick pods keep failing to start")
		}
		m.auditSandbox(name, auditSandboxNodeAvoided, "node="+e.Node)
	case kubejob.EventNodeRetry:
		if agent.OutputBuffer != nil {
			agent.OutputBuffer.Write("sandbox kick failed on node " + e.Node + " before the agent ran; retrying on another node")
		}
		m.auditSandbox(name, auditSandboxNodeRetry, fmt.Sprintf("node=%s reason=%s", e.Node, e.Detail))
	case kubejob.EventNeverStartedRetry:
		// The retry elsewhere may succeed, leaving no failed Result to name
		// this node: report it now, under the key its own final failure
		// would use, so a sick node always becomes a filed issue (#22253).
		m.auditSandbox(name, auditSandboxJobNeverStartedRetry, fmt.Sprintf("node=%s detail=%s", e.Node, e.Detail))
		m.observeCondition(crux.ClassSandboxJobNeverStarted, neverStartedKey(name, sandbox.Result{Node: e.Node, FailDetail: e.Detail}), e.Message, "")
	}
}

// sandboxInfraFailureLocked handles a kick that failed for the infrastructure's
// reason (node_unhealthy, waiting_for_node, job_never_started,
// job_start_stalled): the agent never
// ran, so it goes back to Idle with the reason, not to Failed, and nothing that
// watches Failed agents (restart, escalation, a failure-fix loop) sees it. The
// next cadence tries again. It reports whether it handled the failure.
func (m *Manager) sandboxInfraFailureLocked(agent *AgentProcess, name string, res SandboxKickResult, err error) bool {
	reason := res.Sandbox.FailReason
	if reason == "" {
		return false
	}
	if reason == sandbox.FailReasonSetupFailed {
		// The setup step's failure is the kick's (the repo's script, its
		// mirror): it fails like any other kick, with the reason recorded
		// and audited (#19574).
		m.auditSandbox(name, auditSandboxSetupFailed, fmt.Sprintf("node=%s reason=%s workspace=%s", res.Sandbox.Node, err.Error(), res.Workspace))
		return false
	}
	if reason == sandbox.FailReasonJobNeverStarted {
		// The pod was placed but its sandbox never came up: a bad node,
		// container runtime or storage backend, not anything the agent did.
		// Report it once per (agent, node, pod-start detail) so it becomes a
		// filed issue instead of an ordinary "kick timed out" (#22253).
		m.observeCondition(crux.ClassSandboxJobNeverStarted, neverStartedKey(name, res.Sandbox), err.Error(), "")
	}
	if reason == sandbox.FailReasonJobStartStalled {
		// The pod kept pulling past the extended grace (#22507): reported
		// under its own class so the fleet sees a pull problem, not a silent
		// node.
		m.observeCondition(crux.ClassSandboxJobStartStalled, neverStartedKey(name, res.Sandbox), err.Error(), "")
	}
	if agent.Paused || agent.State == StatePaused {
		agent.State = StatePaused
	} else if agent.State != StateStopped {
		agent.State = StateIdle
	}
	agent.LastError = err.Error()
	if agent.OutputBuffer != nil {
		agent.OutputBuffer.Write("sandbox kick not run: " + err.Error())
	}
	action := auditSandboxNodeUnhealthy
	switch reason {
	case sandbox.FailReasonWaitingForNode:
		action = auditSandboxWaitingForNodeFail
	case sandbox.FailReasonJobNeverStarted:
		action = auditSandboxJobNeverStarted
	case sandbox.FailReasonJobStartStalled:
		action = auditSandboxJobStartStalled
	}
	detail := fmt.Sprintf("node=%s reason=%s workspace=%s", res.Sandbox.Node, err.Error(), res.Workspace)
	if (reason == sandbox.FailReasonJobNeverStarted || reason == sandbox.FailReasonJobStartStalled) && res.Sandbox.FailDetail != "" {
		detail += " detail=" + res.Sandbox.FailDetail
	}
	m.auditSandbox(name, action, detail)
	return true
}

// neverStartedKey is the self-report key a never-started kick is filed under:
// agent, node and the pod-start detail, so one bad node or storage backend is
// one issue and a later kick on another node is not folded into it.
func neverStartedKey(agent string, res sandbox.Result) string {
	node := res.Node
	if node == "" {
		node = "unknown-node"
	}
	detail := res.FailDetail
	if detail == "" {
		detail = "unknown-detail"
	}
	return agent + neverStartedKeySep + node + neverStartedKeySep + detail
}
