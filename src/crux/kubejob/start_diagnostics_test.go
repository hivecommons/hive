package kubejob

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/sandbox"
)

// sickPodTwoVolumesOneClaim is the #22922 shape: a pod stuck in
// PodInitializing whose spec binds one claim from two volume entries.
const sickPodTwoVolumesOneClaim = `{"items":[{"metadata":{"name":"hive-kick-deps-1-abcde"},"spec":{"nodeName":"node-a","volumes":[{"name":"workspace","persistentVolumeClaim":{"claimName":"hive-data"}},{"name":"home","persistentVolumeClaim":{"claimName":"hive-data"}},{"name":"relay-token","secret":{"secretName":"x"}}]},"status":{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"True"},{"type":"PodReadyToStartContainers","status":"False"}],"initContainerStatuses":[{"name":"relay","state":{"waiting":{"reason":"PodInitializing"}}}]}}]}`

// A never-started kick keeps the pod's node, volumes and events in its
// archived log and failure message, so "the kubelet reported nothing" and
// "two volumes on one claim" are visible after the pod is gone (#22929).
func TestNeverStartedArchivesPodDiagnostics(t *testing.T) {
	api := newFakeAPI()
	api.statuses = []string{statusPending}
	api.podLists = []string{sickPodTwoVolumesOneClaim}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{StartGrace: 2 * time.Minute})
	l.Now = steppingClock()

	res, err := l.Run(context.Background(), specFor(preflightWorkspace))
	var fe *sandbox.FailError
	if !errors.As(err, &fe) || fe.Reason != sandbox.FailReasonJobNeverStarted {
		t.Fatalf("Run error = %v, want job_never_started", err)
	}
	for _, want := range []string{"node: node-a", "workspace(claim=hive-data)", "home(claim=hive-data)", "relay-token(secret)", "claims bound by more than one volume: hive-data x2", "events (0): none"} {
		if !strings.Contains(res.Stderr, want) {
			t.Errorf("archived stderr lacks %q:\n%s", want, res.Stderr)
		}
	}
	for _, want := range []string{"node=node-a", "events=none", "shared_claims=hive-data x2"} {
		if !strings.Contains(fe.Message, want) {
			t.Errorf("message = %q, want %q", fe.Message, want)
		}
	}
	if strings.Contains(res.FailDetail, "events=") || strings.Contains(res.FailDetail, "volumes=") {
		t.Errorf("FailDetail = %q: it keys the self-report and must stay the stable pod-start detail", res.FailDetail)
	}
}

// The event list is rendered with reason, count and message, and the summary
// names each reason.
func TestStartDiagnosticsRendersEvents(t *testing.T) {
	api := newFakeAPI()
	api.podLists = []string{sickPodTwoVolumesOneClaim}
	api.eventLists = []string{mountOnly}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	d := newLauncher(srv, Options{}).startDiagnostics(context.Background(), "hive", "hive-kick-deps-1")
	if d.pod != "hive-kick-deps-1-abcde" || d.node != "node-a" || len(d.volumes) != 3 {
		t.Fatalf("diagnostics = %+v", d)
	}
	out := d.Render()
	for _, want := range []string{"events (2):", "Scheduled x1", "FailedMount x3: MountVolume.SetUp failed"} {
		if !strings.Contains(out, want) {
			t.Errorf("render lacks %q:\n%s", want, out)
		}
	}
	if s := d.Summary(); !strings.Contains(s, "events=Scheduledx1,FailedMountx3") {
		t.Errorf("summary = %q, want the event reasons", s)
	}
}

// Events the hive may not read are said to be unreadable, not "none": the
// two mean opposite things.
func TestStartDiagnosticsEventsForbidden(t *testing.T) {
	api := newFakeAPI()
	api.podLists = []string{sickPod}
	api.eventsForbidden = true
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	d := newLauncher(srv, Options{}).startDiagnostics(context.Background(), "hive", "hive-kick-deps-1")
	if !strings.Contains(d.Summary(), "events=unreadable") || !strings.Contains(d.Render(), "events: unreadable") {
		t.Errorf("summary = %q render = %q, want events unreadable", d.Summary(), d.Render())
	}
}

// A never-started attempt that is retried keeps its start diagnostics in the
// archived log even when the retry succeeds: only the last attempt's Result
// is returned, and the hung pod is the one worth archiving (#22929).
func TestNeverStartedRetryKeepsTheFirstAttemptsDiagnostics(t *testing.T) {
	api := newFakeAPI()
	api.statuses = []string{statusPending}
	api.podLists = []string{sickPod, sickPod, sickPod, strings.ReplaceAll(runningPod, "node-a", "node-b")}
	api.podNodes = []string{"node-b"}
	api.onJobGet = func() {
		if api.jobCreations == 2 {
			api.statuses = []string{statusComplete}
		}
	}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{StartGrace: 2 * time.Minute})
	l.Now = steppingClock()

	res, err := l.Run(context.Background(), specFor(preflightWorkspace))
	if err != nil {
		t.Fatalf("Run: %v (the retry on node-b started)", err)
	}
	note := strings.Index(res.Stdout, "attempt 1 on node node-a never started its pod")
	diag := strings.Index(res.Stdout, "--- kick pod start diagnostics ---")
	if note < 0 || diag < note {
		t.Fatalf("stdout = %q, want the first attempt's retry note followed by its start diagnostics", res.Stdout)
	}
	if !strings.Contains(res.Stdout[diag:], "pod: hive-kick-deps-1-abcde") {
		t.Errorf("stdout = %q, want the hung pod named in the archived diagnostics", res.Stdout)
	}
}

// The claim bound by more than one volume survives the summary cap: it sits
// ahead of the event and volume lists, which are trimmed first.
func TestStartDiagnosticsSummaryKeepsSharedClaimsUnderTheCap(t *testing.T) {
	d := podStartDiagnostics{pod: "p", node: "node-a"}
	for i := 0; i < 40; i++ {
		d.volumes = append(d.volumes, podVolume{name: "volume-with-a-long-name-" + strings.Repeat("x", 10), source: "emptyDir"})
		d.events = append(d.events, podEvent{Reason: "FailedMountWithALongReason"})
	}
	d.volumes = append(d.volumes, podVolume{name: "workspace", claim: "hive-data"}, podVolume{name: "home", claim: "hive-data"})
	s := d.Summary()
	if !strings.HasSuffix(s, "...") {
		t.Fatalf("summary = %q, want it cut at the cap", s)
	}
	if !strings.Contains(s, "shared_claims=hive-data x2") {
		t.Errorf("summary = %q, want shared_claims kept ahead of the cut", s)
	}
}
