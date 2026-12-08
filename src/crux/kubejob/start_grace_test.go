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
	// only event is the sandbox-not-started warning.
	want := []string{EventWaitingForStart}
	if got := ev.kinds(); !reflect.DeepEqual(got, want) {
		t.Errorf("events = %v, want %v", got, want)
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
	// The pull-progress cap is a fixed 4 x the grace, not a knob (#22509).
	if got := (Options{}).startGraceCap(); got != 20*time.Minute {
		t.Errorf("default start grace cap = %s, want 20m", got)
	}
	if got := (Options{StartGrace: 90 * time.Second}).startGraceCap(); got != 6*time.Minute {
		t.Errorf("configured start grace cap = %s, want 6m", got)
	}
}

// Pod and event bodies for the progress-aware grace (#22509). pullingPod is
// the cold-node shape: placed, Init waiting on PodInitializing while the
// kubelet pulls a multi-GB image. backOffPod waits on ImagePullBackOff.
const (
	pullingPod = `{"items":[{"metadata":{"name":"hive-kick-deps-1-abcde"},"spec":{"nodeName":"node-a"},"status":{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"True"},{"type":"PodReadyToStartContainers","status":"False"}],"initContainerStatuses":[{"name":"relay","state":{"waiting":{"reason":"PodInitializing"}}}],"containerStatuses":[]}}]}`
	backOffPod = `{"items":[{"metadata":{"name":"hive-kick-deps-1-abcde"},"spec":{"nodeName":"node-a"},"status":{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"True"}],"containerStatuses":[{"name":"kick","state":{"waiting":{"reason":"ImagePullBackOff","message":"Back-off pulling image"}}}]}}]}`

	scheduledOnlyEvents = `{"items":[{"reason":"Scheduled","count":1,"lastTimestamp":"2026-12-08T10:00:00Z"}]}`
	pullingEvents       = `{"items":[{"reason":"Scheduled","count":1,"lastTimestamp":"2026-12-08T10:00:00Z"},{"reason":"Pulling","count":1,"lastTimestamp":"2026-12-08T10:00:01Z"}]}`
	backOffEvents1      = `{"items":[{"reason":"Scheduled","count":1,"lastTimestamp":"2026-12-08T10:00:00Z"},{"reason":"BackOff","count":1,"lastTimestamp":"2026-12-08T10:01:00Z"}]}`
	backOffEvents2      = `{"items":[{"reason":"Scheduled","count":1,"lastTimestamp":"2026-12-08T10:00:00Z"},{"reason":"BackOff","count":2,"lastTimestamp":"2026-12-08T10:02:00Z"}]}`
	mountEvents         = `{"items":[{"reason":"Scheduled","count":1,"lastTimestamp":"2026-12-08T10:00:00Z"},{"reason":"FailedMount","count":3,"lastTimestamp":"2026-12-08T10:04:00Z"}]}`
)

// TestRunStartGraceProgress drives the wait with a clock that steps a minute
// per pod read: with a 2m grace the first check past the grace is the third
// pod read and the 8m cap is the ninth.
func TestRunStartGraceProgress(t *testing.T) {
	cases := []struct {
		name          string
		podLists      []string
		statuses      []string
		events        []string
		wantReason    string // "" = the kick completes
		wantEventGets int
		wantMessage   string
	}{
		{
			name:          "silent past the grace fails at the base grace",
			podLists:      []string{sickPod},
			statuses:      []string{statusPending},
			events:        []string{scheduledOnlyEvents},
			wantReason:    sandbox.FailReasonJobNeverStarted,
			wantEventGets: 1,
			wantMessage:   "did not start its sandbox within 2m0s",
		},
		{
			name:          "mount failures are not pull progress",
			podLists:      []string{sickPod},
			statuses:      []string{statusPending},
			events:        []string{mountEvents},
			wantReason:    sandbox.FailReasonJobNeverStarted,
			wantEventGets: 1,
		},
		{
			name:          "pulling past the grace extends and fails at the cap",
			podLists:      []string{pullingPod},
			statuses:      []string{statusPending},
			events:        []string{pullingEvents},
			wantReason:    sandbox.FailReasonJobStartStalled,
			wantEventGets: 6,
			wantMessage:   "was still pulling its images and did not start its sandbox within 8m0s (4 x the 2m0s start grace)",
		},
		{
			name:          "a back-off whose events stop advancing fails as stalled",
			podLists:      []string{backOffPod},
			statuses:      []string{statusPending},
			events:        []string{backOffEvents1, backOffEvents2},
			wantReason:    sandbox.FailReasonJobStartStalled,
			wantEventGets: 3,
		},
		{
			name:          "a pull that finishes inside the cap succeeds",
			podLists:      []string{pullingPod, pullingPod, pullingPod, pullingPod, runningPod},
			statuses:      []string{statusPending, statusPending, statusPending, statusPending, statusPending, statusComplete},
			events:        []string{pullingEvents},
			wantEventGets: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI()
			api.statuses = tc.statuses
			api.podLists = tc.podLists
			api.podEvents = tc.events
			api.podNodes = []string{"node-a"}
			srv := httptest.NewServer(api.handler(t))
			defer srv.Close()
			l := newLauncher(srv, Options{StartGrace: 2 * time.Minute})
			l.Now = steppingClock()

			res, err := l.Run(context.Background(), specFor(preflightWorkspace))
			if tc.wantReason == "" {
				if err != nil || res.FailReason != "" {
					t.Fatalf("Run = %+v, %v; want a normal completion", res, err)
				}
			} else {
				var fe *sandbox.FailError
				if !errors.As(err, &fe) || fe.Reason != tc.wantReason {
					t.Fatalf("Run error = %v, want %s", err, tc.wantReason)
				}
				if res.FailReason != tc.wantReason || res.Node != "node-a" {
					t.Errorf("result = %+v", res)
				}
				if tc.wantMessage != "" && !strings.Contains(fe.Message, tc.wantMessage) {
					t.Errorf("message %q missing %q", fe.Message, tc.wantMessage)
				}
				if !api.deleted {
					t.Error("a pod that did not start must have its Job deleted")
				}
			}
			if api.eventGets != tc.wantEventGets {
				t.Errorf("event reads = %d, want %d", api.eventGets, tc.wantEventGets)
			}
		})
	}
}
