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

// Every terminal path that deletes the Job must first read the pod's
// container log tail into the result, so the kick archive keeps whatever the
// pod produced (hivecommons/hive#22528). A pod that never had a container (or
// was never placed at all) has nothing to read, and that must not fail the
// kick's bookkeeping.

// A job_never_started kick reads the container log tail before its Job is
// deleted: the retry carries both attempts' tails in its result.
func TestRunNeverStartedCapturesPodLogTailBeforeDelete(t *testing.T) {
	api := newFakeAPI()
	api.statuses = []string{statusPending}
	api.podLists = []string{sickPod}
	api.logs = []string{"FailedMount: mount failed: exit status 32\n"}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{StartGrace: 2 * time.Minute})
	l.Now = steppingClock()

	res, err := l.Run(context.Background(), specFor(preflightWorkspace))
	var fe *sandbox.FailError
	if !errors.As(err, &fe) || fe.Reason != sandbox.FailReasonJobNeverStarted {
		t.Fatalf("Run error = %v, want job_never_started", err)
	}
	if !api.deleted {
		t.Error("a never-started Job must be deleted so the agent's slot is released")
	}
	if api.logGets == 0 {
		t.Error("the pod log was never read before the delete")
	}
	// The sick attempt is retried once on another node, so both tails ride
	// along in the final result.
	if got := strings.Count(res.Stdout, "FailedMount: mount failed: exit status 32"); got != 2 {
		t.Errorf("res.Stdout carries %d copies of the pod log tail, want both attempts':\n%s", got, res.Stdout)
	}
}

// A job_start_stalled kick (image pulls past the cap) reads the container log
// tail before its Job is deleted.
func TestRunStartStalledCapturesPodLogTailBeforeDelete(t *testing.T) {
	api := newFakeAPI()
	api.statuses = []string{statusPending}
	api.podLists = []string{pullingPod}
	api.eventLists = []string{pulling}
	api.logs = []string{"Pulling image without progress\n"}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{StartGrace: 2 * time.Minute})
	l.Now = steppingClock()

	res, err := l.Run(context.Background(), specFor(preflightWorkspace))
	var fe *sandbox.FailError
	if !errors.As(err, &fe) || fe.Reason != sandbox.FailReasonJobStartStalled {
		t.Fatalf("Run error = %v, want job_start_stalled", err)
	}
	if !api.deleted {
		t.Error("a stalled Job must be deleted so the agent's slot is released")
	}
	if api.logGets == 0 {
		t.Error("the pod log was never read before the delete")
	}
	if !strings.Contains(res.Stdout, "Pulling image without progress") {
		t.Errorf("res.Stdout = %q, want the pod log tail", res.Stdout)
	}
}

// A pod with no container log to read (never scheduled, or a container the
// kubelet refuses to serve) does not fail the kick's bookkeeping: the capture
// is empty and the Job still goes.
func TestRunWaitingForNodePodWithoutALogDoesNotFailBookkeeping(t *testing.T) {
	api := newFakeAPI()
	api.statuses = []string{statusPending}
	api.podLists = []string{unschedulablePod}
	api.logBody = ""
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{ScheduleTimeout: 3 * time.Minute})
	l.Now = steppingClock()

	res, err := l.Run(context.Background(), specFor(preflightWorkspace))
	var fe *sandbox.FailError
	if !errors.As(err, &fe) || fe.Reason != sandbox.FailReasonWaitingForNode {
		t.Fatalf("Run error = %v, want waiting_for_node", err)
	}
	if !api.deleted {
		t.Error("the unschedulable Job must be deleted so the agent's slot is released")
	}
	if res.Stdout != "" {
		t.Errorf("res.Stdout = %q, want nothing from a pod that never had a container", res.Stdout)
	}
}
