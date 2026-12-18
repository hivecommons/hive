package agent

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/kubejob"
	"github.com/hivecommons/hive/crux/sandbox"
)

// neverStartedDetail is the stable pod-start detail kubejob reports for the
// incident (hivecommons/hive#22253): placed, sandbox never created.
const neverStartedDetail = "phase=Pending;ready_to_start_containers=false;waiting=ContainerCreating: Mounting NFS volume"

func neverStartedFailure(node string) (sandbox.Result, error) {
	return sandbox.Result{
		ExitCode:   kubejob.ExitCodeUnknown,
		Node:       node,
		FailReason: sandbox.FailReasonJobNeverStarted,
		FailDetail: neverStartedDetail,
	}, &sandbox.FailError{
		Reason:  sandbox.FailReasonJobNeverStarted,
		Node:    node,
		Message: "the kick pod on node " + node + " did not start its sandbox within 5m0s: " + neverStartedDetail,
	}
}

// A kick whose pod never starts is the infrastructure's failure: the agent
// goes back to idle (so the next cadence can retry), it is audited under its
// own action, and it is self-reported under sandbox_job_never_started - never
// as a kick timeout or an ordinary failed kick (#22253).
func TestJobNeverStartedIsReportedNotATimeout(t *testing.T) {
	res, err := neverStartedFailure("p1-worker-93")
	m, audits := infraManager(t, infraLauncher{res: res, err: err})
	rec := recordConditions(t, m)

	if err := m.SendKick("deps", "bump"); err != nil {
		t.Fatalf("SendKick: %v", err)
	}
	p := waitLastRun(t, m)
	if p.State != StateIdle {
		t.Errorf("state = %s, want idle: the agent never ran", p.State)
	}
	if p.SandboxLastRun.FailReason != sandbox.FailReasonJobNeverStarted || p.SandboxLastRun.Node != "p1-worker-93" {
		t.Errorf("run = %+v, want job_never_started on p1-worker-93", p.SandboxLastRun)
	}
	if !strings.Contains(p.LastError, "did not start its sandbox") {
		t.Errorf("LastError = %q, want the never-started reason", p.LastError)
	}
	if got := audits.find(auditSandboxJobNeverStarted); !strings.Contains(got, "node=p1-worker-93") || !strings.Contains(got, "detail="+neverStartedDetail) {
		t.Errorf("audit = %q, want the node and the pod-start detail", got)
	}
	// It must NOT be classified as a handled kick timeout or a generic kick
	// failure: those paths hide the node/storage cause.
	if got := audits.find(auditSandboxTimeout); got != "" {
		t.Errorf("never-started kick audited as a timeout: %q", got)
	}
	if got := audits.find("sandbox_failed"); got != "" {
		t.Errorf("never-started kick audited as a failed kick: %q", got)
	}

	obs := rec.observations(crux.ClassSandboxJobNeverStarted)
	if len(obs) != 1 {
		t.Fatalf("observations = %d, want 1", len(obs))
	}
	wantKey := "deps|p1-worker-93|" + neverStartedDetail
	if obs[0].Key != wantKey {
		t.Errorf("key = %q, want %q (agent|node|pod-start detail)", obs[0].Key, wantKey)
	}
}

// The class is keyed once per (agent, node, reason): two kicks that fail the
// same way land on one key, so they are one issue; a kick on another node is
// its own.
func TestJobNeverStartedKeyDedupesPerAgentNodeAndReason(t *testing.T) {
	res, err := neverStartedFailure("p1-worker-93")
	m, _ := infraManager(t, infraLauncher{res: res, err: err})
	rec := recordConditions(t, m)

	for i := 0; i < 2; i++ {
		if err := m.SendKick("deps", "bump"); err != nil {
			t.Fatalf("SendKick %d: %v", i, err)
		}
		waitLastRun(t, m)
	}
	obs := rec.observations(crux.ClassSandboxJobNeverStarted)
	if len(obs) != 2 {
		t.Fatalf("observations = %d, want one per kick", len(obs))
	}
	if obs[0].Key != obs[1].Key {
		t.Errorf("keys differ for the same (agent, node, reason): %q vs %q", obs[0].Key, obs[1].Key)
	}

	other := neverStartedKey("deps", sandbox.Result{Node: "p2-worker-04", FailDetail: neverStartedDetail})
	if other == obs[0].Key {
		t.Errorf("a different node folded into the same key: %q", other)
	}
}

// While the grace runs, the dashboard shows the pod as not started, so an
// operator sees the hang before it becomes a failure.
func TestWaitingForStartEventShowsThePhase(t *testing.T) {
	res, err := neverStartedFailure("p1-worker-93")
	m, audits := infraManager(t, infraLauncher{res: res, err: err})

	m.onJobEvent("deps", kubejob.Event{Kind: kubejob.EventWaitingForStart, Node: "p1-worker-93", Detail: neverStartedDetail})
	ph := m.AllStatuses()["deps"].SandboxPhase
	if ph == nil || ph.Phase != sandbox.FailReasonJobNeverStarted || ph.Detail != neverStartedDetail {
		t.Fatalf("phase = %+v, want job_never_started", ph)
	}
	if got := audits.find(auditSandboxWaitingForStart); !strings.Contains(got, "node=p1-worker-93") {
		t.Errorf("audit = %q, want the node", got)
	}
}

// A kick whose pod kept pulling past the extended grace (#22507) is the
// infrastructure's failure too, but it is audited and self-reported under its
// own reason, so the fleet sees a pull problem rather than a silent node.
func TestJobStartStalledIsReportedUnderItsOwnClass(t *testing.T) {
	const detail = "phase=Pending;ready_to_start_containers=false;waiting=PodInitializing"
	res := sandbox.Result{ExitCode: kubejob.ExitCodeUnknown, Node: "p1-worker-77", FailReason: sandbox.FailReasonJobStartStalled, FailDetail: detail}
	err := &sandbox.FailError{Reason: sandbox.FailReasonJobStartStalled, Node: "p1-worker-77", Message: "the kick pod on node p1-worker-77 was still pulling its images and had not started its sandbox within 20m0s (4x the start grace): " + detail}
	m, audits := infraManager(t, infraLauncher{res: res, err: err})
	rec := recordConditions(t, m)

	if err := m.SendKick("deps", "bump"); err != nil {
		t.Fatalf("SendKick: %v", err)
	}
	p := waitLastRun(t, m)
	if p.State != StateIdle {
		t.Errorf("state = %s, want idle: the agent never ran", p.State)
	}
	if got := audits.find(auditSandboxJobStartStalled); !strings.Contains(got, "node=p1-worker-77") || !strings.Contains(got, "detail="+detail) {
		t.Errorf("audit = %q, want the node and the pod-start detail", got)
	}
	if got := audits.find(auditSandboxJobNeverStarted); got != "" {
		t.Errorf("a stalled pull audited as never-started: %q", got)
	}
	if obs := rec.observations(crux.ClassSandboxJobStartStalled); len(obs) != 1 || obs[0].Key != "deps|p1-worker-77|"+detail {
		t.Errorf("stalled observations = %+v, want one keyed agent|node|detail", obs)
	}
	if obs := rec.observations(crux.ClassSandboxJobNeverStarted); len(obs) != 0 {
		t.Errorf("never-started observations = %d, want 0 for a stalled pull", len(obs))
	}
}

// A node that never started its pod is reported even when the retry on
// another node succeeds: the retry event lands under the same key as the
// node's own final failure would (review on #22513), and the retry itself is
// audited with the node and the pod-start detail (#22510).
func TestNeverStartedRetryIsReportedUnderTheNodesKey(t *testing.T) {
	res, err := neverStartedFailure("p1-worker-93")
	m, audits := infraManager(t, infraLauncher{res: res, err: err})
	rec := recordConditions(t, m)

	m.onJobEvent("deps", kubejob.Event{Kind: kubejob.EventNeverStartedRetry, Node: "p1-worker-93", Detail: neverStartedDetail, Message: err.Error()})
	if got := audits.find(auditSandboxJobNeverStartedRetry); !strings.Contains(got, "node=p1-worker-93") || !strings.Contains(got, "detail="+neverStartedDetail) {
		t.Errorf("audit = %q, want the hung node and the pod-start detail", got)
	}
	obs := rec.observations(crux.ClassSandboxJobNeverStarted)
	if len(obs) != 1 {
		t.Fatalf("observations = %d, want 1", len(obs))
	}
	if want := neverStartedKey("deps", res); obs[0].Key != want {
		t.Errorf("key = %q, want %q (the key the node's own failure uses)", obs[0].Key, want)
	}
}
