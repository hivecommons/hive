package kubejob

import (
	"context"
	"errors"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/sandbox"
)

// Pod bodies for the start-grace watch. sickPod is the incident shape from
// hivecommons/hive#22253: placed on a node, Init:0/1, sandbox never created,
// only the kubelet's waiting state. readyPod is a pod whose sandbox is up.
const (
	sickPod = `{"items":[{"metadata":{"name":"hive-kick-deps-1-abcde"},"spec":{"nodeName":"node-a"},"status":{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"True"},{"type":"PodReadyToStartContainers","status":"False"}],"initContainerStatuses":[{"name":"relay","state":{"waiting":{"reason":"ContainerCreating","message":"Mounting NFS volume"}}}],"containerStatuses":[]}}]}`
	// oldClusterSickPod has no PodReadyToStartContainers condition (a cluster
	// before 1.29) and no status with a state at all: the second signal.
	oldClusterSickPod = `{"items":[{"metadata":{"name":"hive-kick-deps-1-abcde"},"spec":{"nodeName":"node-a"},"status":{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"True"}]}}]}`
	// runningPod has its sandbox up (phase Running): nothing to fail.
	runningPod = `{"items":[{"metadata":{"name":"hive-kick-deps-1-abcde"},"spec":{"nodeName":"node-a"},"status":{"phase":"Running","conditions":[{"type":"PodScheduled","status":"True"},{"type":"PodReadyToStartContainers","status":"True"}],"containerStatuses":[{"name":"kick","state":{"running":{}}}]}}]}`
)

func TestRunStuckPodFailsFastWithJobNeverStarted(t *testing.T) {
	api := newFakeAPI()
	api.statuses = []string{statusPending}
	api.podLists = []string{sickPod}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	var ev events
	l := newLauncher(srv, Options{StartGrace: 2 * time.Minute, OnEvent: ev.add})
	l.Now = steppingClock()

	res, err := l.Run(context.Background(), specFor(preflightWorkspace))
	var fe *sandbox.FailError
	if !errors.As(err, &fe) || fe.Reason != sandbox.FailReasonJobNeverStarted {
		t.Fatalf("Run error = %v, want job_never_started", err)
	}
	if fe.Node != "node-a" {
		t.Errorf("FailError.Node = %q, want node-a", fe.Node)
	}
	for _, want := range []string{"node-a", "did not start its sandbox", "phase=Pending", "ready_to_start_containers=false", "ContainerCreating"} {
		if !strings.Contains(fe.Message, want) {
			t.Errorf("message %q missing %q", fe.Message, want)
		}
	}
	if res.FailReason != sandbox.FailReasonJobNeverStarted || res.Node != "node-a" || res.ExitCode != exitCodeUnknown {
		t.Errorf("result = %+v", res)
	}
	if res.FailDetail == "" || !strings.Contains(res.FailDetail, "ContainerCreating") {
		t.Errorf("FailDetail = %q, want the pod-start detail", res.FailDetail)
	}
	if strings.Contains(res.FailDetail, "hive-kick-deps-1") {
		t.Errorf("FailDetail = %q must not carry the pod name: it keys a self-report", res.FailDetail)
	}
	if !api.deleted {
		t.Error("a never-started Job must be deleted so the agent's slot is released")
	}
	// The pod was already placed on the first read, so no EventScheduled: the
	// sandbox-not-started warning, the retry on another node (#22507), and the
	// retry's own warning, since this fake never starts any pod.
	if api.jobCreations != 2 {
		t.Errorf("Jobs created = %d, want the original and one retry on another node", api.jobCreations)
	}
	want := []string{EventWaitingForStart, EventNodeRetry, EventNeverStartedRetry, EventWaitingForStart}
	if got := ev.kinds(); !reflect.DeepEqual(got, want) {
		t.Errorf("events = %v, want %v", got, want)
	}
}

// A job_never_started retry does not wait out the preflight retry delay: the
// kick already waited its whole start grace in silence, and the retry excludes
// the hung node, so the delay would only stall it further (#22510).
func TestNeverStartedRetryDoesNotWaitOutTheRetryDelay(t *testing.T) {
	api := newFakeAPI()
	api.statuses = []string{statusPending}
	api.podLists = []string{sickPod}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	opts := Options{StartGrace: 2 * time.Minute, PreflightRetryDelay: time.Hour}
	l := newLauncher(srv, opts)
	l.Now = steppingClock()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := l.Run(ctx, specFor(preflightWorkspace))
	var fe *sandbox.FailError
	if !errors.As(err, &fe) || fe.Reason != sandbox.FailReasonJobNeverStarted {
		t.Fatalf("Run error = %v, want job_never_started after an immediate retry", err)
	}
	if api.jobCreations != 2 {
		t.Errorf("Jobs created = %d, want the retry placed without waiting out the delay", api.jobCreations)
	}
}

func TestRunStuckPodOnAnOldClusterAlsoTrips(t *testing.T) {
	api := newFakeAPI()
	api.statuses = []string{statusPending}
	api.podLists = []string{oldClusterSickPod}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{StartGrace: time.Minute})
	l.Now = steppingClock()

	res, err := l.Run(context.Background(), specFor(preflightWorkspace))
	var fe *sandbox.FailError
	if !errors.As(err, &fe) || fe.Reason != sandbox.FailReasonJobNeverStarted {
		t.Fatalf("Run error = %v, want job_never_started without the PodReadyToStartContainers condition", err)
	}
	if !strings.Contains(fe.Message, "phase=Pending") || strings.Contains(fe.Message, "ready_to_start_containers") {
		t.Errorf("message = %q, want the phase and no ready condition the cluster never set", fe.Message)
	}
	if !api.deleted || res.FailReason != sandbox.FailReasonJobNeverStarted {
		t.Errorf("result = %+v deleted=%v", res, api.deleted)
	}
}

func TestRunStartedPodIsUnaffectedByTheGrace(t *testing.T) {
	api := newFakeAPI()
	// The pod is stuck on the first read, then its sandbox starts and the Job
	// finishes: the detector must reset, not fail a healthy (slow) pod.
	api.statuses = []string{statusPending, statusPending, statusPending, statusComplete}
	api.podLists = []string{sickPod, runningPod}
	api.podNodes = []string{"node-a"}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{StartGrace: time.Minute})
	l.Now = steppingClock()

	res, err := l.Run(context.Background(), specFor(preflightWorkspace))
	if err != nil {
		t.Fatalf("Run: %v (the pod started before the grace)", err)
	}
	if res.FailReason != "" {
		t.Errorf("result = %+v, want a normal completion with no fail reason", res)
	}
}

func TestPodStateStartSignals(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		started bool
		detail  string
	}{
		{"sandbox not ready, init waiting", sickPod, false, "phase=Pending;ready_to_start_containers=false;waiting=ContainerCreating: Mounting NFS volume"},
		{"no condition and no status state", oldClusterSickPod, false, "phase=Pending"},
		{"running sandbox", runningPod, true, "phase=Running;ready_to_start_containers=true"},
	}
	api := newFakeAPI()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api.podLists = []string{tc.body}
			api.podListGets = 0
			srv := httptest.NewServer(api.handler(t))
			defer srv.Close()
			st, err := newLauncher(srv, Options{}).podState(context.Background(), "hive", "hive-kick-deps-1")
			if err != nil {
				t.Fatalf("podState: %v", err)
			}
			if st.started != tc.started {
				t.Errorf("started = %v, want %v", st.started, tc.started)
			}
			if st.detail != tc.detail {
				t.Errorf("detail = %q, want %q", st.detail, tc.detail)
			}
		})
	}
}

func TestStartGraceDefaultAndOverride(t *testing.T) {
	if DefaultStartGrace != 5*time.Minute {
		t.Fatalf("DefaultStartGrace = %s, want 5m", DefaultStartGrace)
	}
	if got := (Options{}).startGrace(); got != DefaultStartGrace {
		t.Errorf("unset start grace = %s, want the default", got)
	}
	if got := (Options{StartGrace: 90 * time.Second}).startGrace(); got != 90*time.Second {
		t.Errorf("configured start grace = %s, want 90s", got)
	}
}
