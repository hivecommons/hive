package kubejob

import (
	"context"
	"errors"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/sandbox"
)

// Event bodies for the progress-aware start grace (hivecommons/hive#22507).
const (
	// scheduledOnly is the silent shape of #22253: nothing past Scheduled.
	scheduledOnly = `{"items":[{"metadata":{"uid":"e1"},"reason":"Scheduled","message":"Successfully assigned hive/hive-kick-deps-1-abcde to node-a","count":1}]}`
	// mountOnly is a hung NFS mount: events past Scheduled, none of them a pull.
	mountOnly = `{"items":[{"metadata":{"uid":"e1"},"reason":"Scheduled","count":1},{"metadata":{"uid":"e2"},"reason":"FailedMount","message":"MountVolume.SetUp failed for volume \"ws\": mount failed: exit status 32","count":3}]}`
	// pulling is the cold-node shape of #22474: the kubelet is pulling the image.
	pulling = `{"items":[{"metadata":{"uid":"e1"},"reason":"Scheduled","count":1},{"metadata":{"uid":"e2"},"reason":"Pulling","message":"Pulling image \"us.icr.io/x/spyre-inference-dev:latest\"","count":1}]}`
	// pulled is the same pull finished: its Pulling now has a Pulled.
	pulled = `{"items":[{"metadata":{"uid":"e1"},"reason":"Scheduled","count":1},{"metadata":{"uid":"e2"},"reason":"Pulling","message":"Pulling image \"us.icr.io/x/spyre-inference-dev:latest\"","count":1},{"metadata":{"uid":"e3"},"reason":"Pulled","message":"Successfully pulled image \"us.icr.io/x/spyre-inference-dev:latest\" in 1m46s","count":1}]}`
	// cachedOnly is a node that already had the images: the kubelet pulled
	// nothing, so nothing here is progress.
	cachedOnly = `{"items":[{"metadata":{"uid":"e1"},"reason":"Scheduled","count":1},{"metadata":{"uid":"e2"},"reason":"Pulled","message":"Container image \"us.icr.io/x/spyre-inference-dev:latest\" already present on machine","count":1}]}`
)

// pullingPod is placed and waiting on its init container's image pull.
const pullingPod = `{"items":[{"metadata":{"name":"hive-kick-deps-1-abcde"},"spec":{"nodeName":"node-a"},"status":{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"True"},{"type":"PodReadyToStartContainers","status":"False"}],"initContainerStatuses":[{"name":"relay","state":{"waiting":{"reason":"PodInitializing"}}}]}}]}`

// A pod with no event past Scheduled still fails at the base grace, and so
// does one whose only events are a failing mount: neither is pulling.
func TestStartGraceSilenceFailsAtTheBase(t *testing.T) {
	for name, evs := range map[string]string{"scheduled only": scheduledOnly, "mount only": mountOnly, "images already present": cachedOnly, "events forbidden": ""} {
		t.Run(name, func(t *testing.T) {
			api := newFakeAPI()
			api.statuses = []string{statusPending}
			api.podLists = []string{sickPod}
			if evs == "" {
				api.eventsForbidden = true
			} else {
				api.eventLists = []string{evs}
			}
			srv := httptest.NewServer(api.handler(t))
			defer srv.Close()
			var ev events
			l := newLauncher(srv, Options{StartGrace: 2 * time.Minute, OnEvent: ev.add})
			l.Now = steppingClock()

			_, err := l.Run(context.Background(), specFor(preflightWorkspace))
			var fe *sandbox.FailError
			if !errors.As(err, &fe) || fe.Reason != sandbox.FailReasonJobNeverStarted {
				t.Fatalf("Run error = %v, want job_never_started at the base grace", err)
			}
			if !strings.Contains(fe.Message, "within 2m0s") {
				t.Errorf("message = %q, want the base grace", fe.Message)
			}
			if slices.Contains(ev.kinds(), EventStartExtended) {
				t.Errorf("events = %v: a silent pod must not extend the grace", ev.kinds())
			}
		})
	}
}

// A pod that is pulling past the base grace gets the extension, and fails at
// the cap as job_start_stalled, with no retry elsewhere: the node is not sick.
func TestStartGracePullingExtendsAndFailsAtTheCap(t *testing.T) {
	api := newFakeAPI()
	api.statuses = []string{statusPending}
	api.podLists = []string{pullingPod}
	api.eventLists = []string{pulling}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	var ev events
	breaker := NewNodeBreaker()
	l := newLauncher(srv, Options{StartGrace: 2 * time.Minute, OnEvent: ev.add})
	l.Breaker = breaker
	l.Now = steppingClock()

	res, err := l.Run(context.Background(), specFor(preflightWorkspace))
	var fe *sandbox.FailError
	if !errors.As(err, &fe) || fe.Reason != sandbox.FailReasonJobStartStalled {
		t.Fatalf("Run error = %v, want job_start_stalled", err)
	}
	for _, want := range []string{"node-a", "still pulling its images (pulling for ", "not already present on the node", "within 8m0s", "4x the start grace", "waiting=PodInitializing"} {
		if !strings.Contains(fe.Message, want) {
			t.Errorf("message %q missing %q", fe.Message, want)
		}
	}
	if res.FailReason != sandbox.FailReasonJobStartStalled || res.Node != "node-a" || res.FailDetail == "" {
		t.Errorf("result = %+v", res)
	}
	if api.jobCreations != 1 {
		t.Errorf("Jobs created = %d, want 1: a stalled pull is not retried on another node", api.jobCreations)
	}
	if !api.deleted {
		t.Error("a stalled Job must be deleted so the agent's slot is released")
	}
	// One pod read per poll and one minute per read: past the 8m cap, never
	// failing at the 2m base.
	if api.podListGets < 8 {
		t.Errorf("pod reads = %d, want the watch to run to the 8m cap", api.podListGets)
	}
	want := []string{EventWaitingForStart, EventStartExtended}
	if got := ev.kinds(); !reflect.DeepEqual(got, want) {
		t.Errorf("events = %v, want %v", got, want)
	}
	if got := breaker.Avoided(time.Unix(1700000000, 0)); len(got) != 0 {
		t.Errorf("avoided = %v: a stalled pull must not count against the node", got)
	}
}

// A pull that finishes inside the cap starts the pod and the kick succeeds.
func TestStartGracePullFinishingInsideTheCapSucceeds(t *testing.T) {
	api := newFakeAPI()
	// Pending for the base grace and beyond, then the pod starts, then the
	// Job completes.
	api.statuses = []string{statusPending, statusPending, statusPending, statusPending, statusPending, statusComplete}
	api.podLists = []string{pullingPod, pullingPod, pullingPod, pullingPod, runningPod}
	api.eventLists = []string{pulling}
	api.podNodes = []string{"node-a"}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	var ev events
	l := newLauncher(srv, Options{StartGrace: 2 * time.Minute, OnEvent: ev.add})
	l.Now = steppingClock()

	res, err := l.Run(context.Background(), specFor(preflightWorkspace))
	if err != nil {
		t.Fatalf("Run: %v (the pull finished inside the cap)", err)
	}
	if res.FailReason != "" || api.jobCreations != 1 {
		t.Errorf("result = %+v, jobs = %d, want one clean run", res, api.jobCreations)
	}
	want := []string{EventWaitingForStart, EventStartExtended, EventStarted}
	if got := ev.kinds(); !reflect.DeepEqual(got, want) {
		t.Errorf("events = %v, want %v", got, want)
	}
}

// A job_never_started kick is re-created once with the silent node excluded,
// and succeeds there.
func TestNeverStartedRetriesOnAnotherNode(t *testing.T) {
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
	var ev events
	l := newLauncher(srv, Options{StartGrace: 2 * time.Minute, OnEvent: ev.add})
	l.Now = steppingClock()

	res, err := l.Run(context.Background(), specFor(preflightWorkspace))
	if err != nil {
		t.Fatalf("Run: %v (the retry on node-b started)", err)
	}
	if api.jobCreations != 2 {
		t.Fatalf("Jobs created = %d, want the original and one retry", api.jobCreations)
	}
	first, second := api.createdAll[0], api.createdAll[1]
	if strings.Contains(manifestJSON(t, first), "NotIn") {
		t.Errorf("the first attempt already excluded a node: %s", manifestJSON(t, first))
	}
	retry := manifestJSON(t, second)
	for _, want := range []string{`"key":"kubernetes.io/hostname"`, `"operator":"NotIn"`, `"values":["node-a"]`} {
		if !strings.Contains(retry, want) {
			t.Errorf("retry manifest lacks %s: %s", want, retry)
		}
	}
	if res.Node != "node-b" || res.FailReason != "" {
		t.Errorf("result = %+v, want a clean run on node-b", res)
	}
	if !strings.Contains(res.Stdout, "attempt 1 on node node-a never started its pod") {
		t.Errorf("stdout = %q, want the retry note", res.Stdout)
	}
	if !slices.Contains(ev.kinds(), EventNodeRetry) {
		t.Errorf("events = %v, want a node retry", ev.kinds())
	}
}

// A node the breaker has tripped is excluded from every kick's first attempt,
// and the exclusion is surfaced.
func TestBreakerTrippedNodeIsAvoided(t *testing.T) {
	api := newFakeAPI()
	api.statuses = []string{statusComplete}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	var ev events
	l := newLauncher(srv, Options{OnEvent: ev.add})
	now := l.now()
	for i := 0; i < nodeBreakerThreshold; i++ {
		l.Breaker.RecordNeverStarted("node-sick", now)
	}

	if _, err := l.Run(context.Background(), specFor(preflightWorkspace)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if m := manifestJSON(t, api.created); !strings.Contains(m, `"operator":"NotIn"`) || !strings.Contains(m, `"values":["node-sick"]`) {
		t.Errorf("manifest does not avoid the tripped node: %s", m)
	}
	var avoided []string
	for _, e := range ev.all {
		if e.Kind == EventNodeAvoided {
			avoided = append(avoided, e.Node)
		}
	}
	if !reflect.DeepEqual(avoided, []string{"node-sick"}) {
		t.Errorf("avoided events = %v, want node-sick", avoided)
	}
}

// The breaker trips a node after nodeBreakerThreshold failures inside the
// window, avoids it for the cooldown, and restores it after.
func TestNodeBreakerTripsAndRestores(t *testing.T) {
	b := NewNodeBreaker()
	t0 := time.Unix(1700000000, 0)
	for i := 0; i < nodeBreakerThreshold-1; i++ {
		if b.RecordNeverStarted("node-a", t0.Add(time.Duration(i)*time.Minute)) {
			t.Fatalf("tripped after %d failures, want %d", i+1, nodeBreakerThreshold)
		}
	}
	if got := b.Avoided(t0.Add(5 * time.Minute)); len(got) != 0 {
		t.Fatalf("avoided = %v before the threshold", got)
	}
	tripAt := t0.Add(10 * time.Minute)
	if !b.RecordNeverStarted("node-a", tripAt) {
		t.Fatalf("not tripped at %d failures", nodeBreakerThreshold)
	}
	if got := b.Avoided(tripAt.Add(nodeBreakerCooldown - time.Second)); !reflect.DeepEqual(got, []string{"node-a"}) {
		t.Errorf("avoided inside the cooldown = %v, want node-a", got)
	}
	if got := b.Avoided(tripAt.Add(nodeBreakerCooldown)); len(got) != 0 {
		t.Errorf("avoided after the cooldown = %v, want node-a restored", got)
	}

	// Failures spread wider than the window never trip it.
	b = NewNodeBreaker()
	for i := 0; i < 2*nodeBreakerThreshold; i++ {
		if b.RecordNeverStarted("node-b", t0.Add(time.Duration(i)*nodeBreakerWindow)) {
			t.Fatalf("tripped by failures %s apart", nodeBreakerWindow)
		}
	}
	if b.RecordNeverStarted("", t0) {
		t.Error("an unknown node must never trip")
	}
}

func TestPodEventIsImagePull(t *testing.T) {
	cases := []struct {
		reason, message string
		want            bool
	}{
		{"Pulling", `Pulling image "x"`, true},
		{"Pulled", `Successfully pulled image "x" in 1m46s`, true},
		{"Pulled", `Container image "x" already present on machine`, false},
		{"BackOff", `Back-off pulling image "x"`, true},
		{"Failed", `Failed to pull image "x": unauthorized`, true},
		{"BackOff", "Back-off restarting failed container", false},
		{"FailedMount", "MountVolume.SetUp failed", false},
		{"Scheduled", "Successfully assigned", false},
	}
	for _, tc := range cases {
		if got := (podEvent{Reason: tc.reason, Message: tc.message}).isImagePull(); got != tc.want {
			t.Errorf("isImagePull(%s, %q) = %v, want %v", tc.reason, tc.message, got, tc.want)
		}
	}
}

// A waiting ImagePullBackOff counts any event past Scheduled as pull
// activity, so a back-off reported under another reason still extends.
func TestPullMarkerFollowsAnImagePullBackOff(t *testing.T) {
	api := newFakeAPI()
	api.eventLists = []string{mountOnly}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	l := newLauncher(srv, Options{})
	if got := l.pullMarker(context.Background(), "hive", "p", "ContainerCreating"); got != (pullActivity{}) {
		t.Errorf("marker for a hung mount = %+v, want none", got)
	}
	if got := l.pullMarker(context.Background(), "hive", "p", waitingImagePullBackOff); got.inFlight == "" {
		t.Error("marker for an ImagePullBackOff with events = empty, want a pull in flight")
	}
}

// A Pulling is in flight only until a Pulled names the same image; a Pulled
// is a finished pull, and an "already present" Pulled is no pull at all.
func TestPullMarkerSplitsInFlightFromFinished(t *testing.T) {
	for name, tc := range map[string]struct {
		events         string
		inFlight, done bool
	}{
		"pulling":                {pulling, true, false},
		"pulled":                 {pulled, false, true},
		"images already present": {cachedOnly, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			api := newFakeAPI()
			api.eventLists = []string{tc.events}
			srv := httptest.NewServer(api.handler(t))
			defer srv.Close()
			got := newLauncher(srv, Options{}).pullMarker(context.Background(), "hive", "p", "PodInitializing")
			if (got.inFlight != "") != tc.inFlight || (got.done != "") != tc.done {
				t.Errorf("activity = %+v, want in flight %v, finished %v", got, tc.inFlight, tc.done)
			}
		})
	}
}

// A pod that pulled its images and then does not start is not a stalled
// pull: a base grace after the pull finished it fails as job_never_started,
// counts against its node and is retried and reported elsewhere, instead of
// waiting out the cap as job_start_stalled (review on #22513).
func TestStartGraceFinishedPullThenSilenceIsNeverStarted(t *testing.T) {
	api := newFakeAPI()
	api.statuses = []string{statusPending}
	api.podLists = []string{pullingPod}
	api.eventLists = []string{pulling, pulling, pulling, pulled}
	srv := httptest.NewServer(api.handler(t))
	defer srv.Close()
	var ev events
	breaker := NewNodeBreaker()
	l := newLauncher(srv, Options{StartGrace: 2 * time.Minute, OnEvent: ev.add})
	l.Breaker = breaker
	l.Now = steppingClock()

	_, err := l.Run(context.Background(), specFor(preflightWorkspace))
	var fe *sandbox.FailError
	if !errors.As(err, &fe) || fe.Reason != sandbox.FailReasonJobNeverStarted {
		t.Fatalf("Run error = %v, want job_never_started after the pull finished", err)
	}
	if !strings.Contains(fe.Message, "pulled its images but did not start its sandbox within 2m0s of the last pull") {
		t.Errorf("message = %q, want the finished-pull wording", fe.Message)
	}
	if !strings.Contains(fe.Message, "of it pulling)") {
		t.Errorf("message = %q, want how long the pod was seen pulling (#22915)", fe.Message)
	}
	if api.jobCreations != 2 {
		t.Errorf("Jobs created = %d, want the original and one retry", api.jobCreations)
	}
	kinds := ev.kinds()
	for _, want := range []string{EventStartExtended, EventNodeRetry, EventNeverStartedRetry} {
		if !slices.Contains(kinds, want) {
			t.Errorf("events = %v, want %s", kinds, want)
		}
	}
	if api.podListGets >= 16 {
		t.Errorf("pod reads = %d: the watch ran to the cap on both attempts", api.podListGets)
	}
}

// The retried node is reported on its own event, with the stable pod-start
// detail, so the manager can file it even when the retry succeeds.
func TestNeverStartedRetryReportsTheSickNode(t *testing.T) {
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
	var ev events
	l := newLauncher(srv, Options{StartGrace: 2 * time.Minute, OnEvent: ev.add})
	l.Now = steppingClock()

	if _, err := l.Run(context.Background(), specFor(preflightWorkspace)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	var got []Event
	for _, e := range ev.all {
		if e.Kind == EventNeverStartedRetry {
			got = append(got, e)
		}
	}
	if len(got) != 1 || got[0].Node != "node-a" || got[0].Detail == "" || !strings.Contains(got[0].Message, "node-a") {
		t.Errorf("never-started retry events = %+v, want one for node-a with the pod-start detail and failure line", got)
	}
}

// A never-started pod says whether its images were already present on the
// node or showed no pull at all, so an operator is sent to the node only when
// the pull is ruled out (#22915).
func TestNeverStartedMessageNamesCachedImages(t *testing.T) {
	for name, tc := range map[string]struct {
		events     string
		wantCached bool
	}{
		"images already present": {cachedOnly, true},
		"scheduled only":         {scheduledOnly, false},
		"mount only":             {mountOnly, false},
	} {
		t.Run(name, func(t *testing.T) {
			api := newFakeAPI()
			api.statuses = []string{statusPending}
			api.podLists = []string{sickPod}
			api.eventLists = []string{tc.events}
			srv := httptest.NewServer(api.handler(t))
			defer srv.Close()
			l := newLauncher(srv, Options{StartGrace: 2 * time.Minute})
			l.Now = steppingClock()

			_, err := l.Run(context.Background(), specFor(preflightWorkspace))
			var fe *sandbox.FailError
			if !errors.As(err, &fe) || fe.Reason != sandbox.FailReasonJobNeverStarted {
				t.Fatalf("Run error = %v, want job_never_started", err)
			}
			cached := strings.Contains(fe.Message, "images already present on the node")
			if cached != tc.wantCached {
				t.Errorf("message = %q, want images-already-present %v", fe.Message, tc.wantCached)
			}
			if !tc.wantCached && !strings.Contains(fe.Message, "showed no image pull") {
				t.Errorf("message = %q, want the no-pull wording", fe.Message)
			}
		})
	}
}

// The kubelet's own pull time is read off a Pulled event, so the message can
// say how long the pull took even when it finished between two polls.
func TestPodEventPullTook(t *testing.T) {
	for msg, want := range map[string]time.Duration{
		`Successfully pulled image "x" in 1m46s`: 106 * time.Second,
		`Successfully pulled image "x" in 31m30.5s (31m30.5s including waiting). Image size: 7290000000 bytes.`: 31*time.Minute + 30500*time.Millisecond,
		`Container image "x" already present on machine`:                                                        0,
		`Pulling image "x"`: 0,
	} {
		if got := (podEvent{Reason: "Pulled", Message: msg}).pullTook(); got != want {
			t.Errorf("pullTook(%q) = %v, want %v", msg, got, want)
		}
	}
}
