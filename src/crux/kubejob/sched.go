package kubejob

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/sandbox"
)

// Fail-fast on a Job that cannot start (#18811, #22253). A Job whose pod can
// never be placed (no node matches, a device is exhausted) used to hold the
// agent's slot until the kick timeout; wait reads the pod while it has no node
// and gives up with sandbox.FailReasonWaitingForNode once PodScheduled has been
// False/Unschedulable for the schedule timeout. A Job whose pod IS placed but
// whose sandbox or containers never start (a hung container-runtime sandbox, a
// hung NFS/RWX mount) used to hold the slot for the whole activeDeadlineSeconds
// and then fail as an ordinary timeout; wait now also reads that pod's start
// state and gives up with sandbox.FailReasonJobNeverStarted after the start
// grace, or, when the pod is pulling its images, with
// sandbox.FailReasonJobStartStalled at the extended grace (start_progress.go,
// #22507).

const (
	podScheduledCond = "PodScheduled"
	unschedulable    = "Unschedulable"
	// podReadyToStartContainersCond is the kubelet's condition for "the pod's
	// sandbox exists and its containers may be created" (Kubernetes 1.29+). It
	// stays False while sandbox setup or a volume mount hangs, which is
	// exactly the never-started state #22253 reports; older clusters omit it,
	// so the container-status signals below carry the detection there.
	podReadyToStartContainersCond = "PodReadyToStartContainers"
	podPhaseRunning               = "Running"
	podPhaseSucceeded             = "Succeeded"
	podPhaseFailed                = "Failed"
	stateRunning                  = "running"
	stateWaiting                  = "waiting"
	// scheduleMessageMax bounds the scheduler's message quoted in the error.
	scheduleMessageMax = 500
	// startDetailMax bounds the never-started detail carried in the error and
	// in the self-report key.
	startDetailMax = 300
)

// podState is what the pod watch reads off the Job's pod.
type podState struct {
	name          string
	node          string
	unschedulable bool
	message       string
	// started reports that the pod's sandbox or a container has got going:
	// PodReadyToStartContainers is True, the phase is Running/Succeeded/Failed,
	// or a container or init container is running or terminated. A waiting
	// container (ContainerCreating, CreateContainerConfigError) is NOT
	// started: image pulls happen after the sandbox is up, so a pod that has
	// only ever waited never got a working sandbox and mount set.
	started bool
	// detail is a stable (no pod name, no elapsed time) description of why the
	// pod has not started: phase, PodReadyToStartContainers and the last
	// waiting reason/message.
	detail string
	// waitingReason is the first waiting container's reason, raw.
	waitingReason string
}

// podWatch is the watch's state across polls.
type podWatch struct {
	scheduled bool
	node      string
	since     time.Time
	// startSince is when the pod was first seen placed but not started.
	startSince time.Time
	// started latches once the pod's sandbox is up, so a long kick stops
	// reading the pod on every poll.
	started bool
	// pulling is whether an image pull was in flight at the last poll;
	// pulledMarker fingerprints the finished pulls and pulledAt is when it
	// last advanced. Either extends the start grace, up to its cap (see
	// podWatch.progressing); extended latches once the extension was
	// reported.
	pulling      bool
	pulledMarker string
	pulledAt     time.Time
	extended     bool
	// pullSince is when a pull (in flight or finished) was first seen;
	// pullTook is the longest pull time a kubelet Pulled reported; cached is
	// whether the kubelet reported an image already present. The failure
	// message names which the pod did, so a slow pull is not read as a sick
	// node (#22915).
	pullSince time.Time
	pullTook  time.Duration
	cached    bool
}

func (w *podWatch) waiting() bool  { return !w.since.IsZero() }
func (w *podWatch) starting() bool { return !w.startSince.IsZero() }

// waitJob polls the Job until a Complete or Failed condition, the schedule or
// start grace timeout, or ctx ending.
func (l *Launcher) waitJob(ctx context.Context, ns, name, jobPath string) (jobOutcome, error) {
	interval := l.Options.PollInterval
	if interval <= 0 {
		interval = DefaultPollInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var watch podWatch
	for {
		raw, err := l.do(ctx, http.MethodGet, jobPath, nil)
		if err != nil {
			if ctx.Err() != nil {
				return jobOutcome{node: watch.node}, fmt.Errorf("kubejob: %w", ctx.Err())
			}
			// Transient API error: keep polling; the context still bounds us.
		} else if finished, ok := parseJobStatus(raw); ok {
			finished.node = watch.node
			return finished, nil
		} else if tripped, ok := l.watchPod(ctx, ns, name, &watch); ok {
			return tripped, nil
		}
		select {
		case <-ctx.Done():
			return jobOutcome{node: watch.node}, fmt.Errorf("kubejob: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

// watchPod reads the Job's pod. While it has no node it reports the outcome
// once it has been Unschedulable for the schedule timeout; once placed it
// reports the outcome once the sandbox has not started for the start grace.
func (l *Launcher) watchPod(ctx context.Context, ns, job string, w *podWatch) (jobOutcome, bool) {
	if w.started {
		return jobOutcome{}, false
	}
	st, err := l.podState(ctx, ns, job)
	if err != nil || st.name == "" {
		return jobOutcome{}, false
	}
	if st.node != "" {
		w.scheduled, w.node = true, st.node
		if w.waiting() {
			w.since = time.Time{}
			l.emit(Event{Kind: EventScheduled, Node: st.node})
		}
		return l.watchStart(ctx, ns, st, w)
	}
	if !st.unschedulable {
		if w.waiting() {
			w.since = time.Time{}
			l.emit(Event{Kind: EventScheduled})
		}
		return jobOutcome{}, false
	}
	now := l.now()
	if !w.waiting() {
		w.since = now
		l.emit(Event{Kind: EventWaitingForNode, Detail: st.message})
	}
	if now.Sub(w.since) >= l.Options.scheduleTimeout() {
		return jobOutcome{failReason: sandbox.FailReasonWaitingForNode, reason: st.message}, true
	}
	return jobOutcome{}, false
}

// watchStart reports the outcome once a placed pod has gone the start grace
// without starting its sandbox or a container: a hung container runtime or a
// hung volume mount cannot recover inside the kick, and waiting out
// activeDeadlineSeconds hides the cause (hivecommons/hive#22253). A pod that
// is pulling its images gets up to the grace's cap instead and then fails as
// job_start_stalled (#22507).
func (l *Launcher) watchStart(ctx context.Context, ns string, st podState, w *podWatch) (jobOutcome, bool) {
	if st.started {
		wasStarting := w.starting()
		w.started, w.startSince = true, time.Time{}
		if wasStarting {
			l.emit(Event{Kind: EventStarted, Node: st.node})
		}
		return jobOutcome{}, false
	}
	now := l.now()
	if !w.starting() {
		w.startSince = now
		l.emit(Event{Kind: EventWaitingForStart, Node: st.node, Detail: st.detail})
	}
	l.observePull(ctx, ns, st, w, now)
	elapsed := now.Sub(w.startSince)
	if elapsed < l.Options.startGrace() {
		return jobOutcome{}, false
	}
	if !w.progressing(now, l.Options.startGrace()) {
		// Silence: no pull in flight and none finished within the last
		// base grace. A pod whose images are in place and still has not
		// started is a node problem, not a slow pull.
		out := jobOutcome{failReason: sandbox.FailReasonJobNeverStarted, reason: st.detail, node: st.node}
		out.imagesCached = w.cached && w.pullSince.IsZero()
		if !w.pulledAt.IsZero() {
			out.pulledFor = elapsed
			out.pullingFor = max(w.pulledAt.Sub(w.pullSince), w.pullTook)
		}
		return out, true
	}
	if elapsed >= l.Options.startGraceCap() {
		out := jobOutcome{failReason: sandbox.FailReasonJobStartStalled, reason: st.detail, node: st.node}
		if !w.pullSince.IsZero() {
			out.pullingFor = now.Sub(w.pullSince)
		}
		return out, true
	}
	if !w.extended {
		w.extended = true
		l.emit(Event{Kind: EventStartExtended, Node: st.node, Detail: st.detail})
	}
	return jobOutcome{}, false
}

// containerState is the subset of a container status's state the start watch
// reads: its state key plus the waiting reason and message.
type containerState struct {
	Name  string `json:"name"`
	State map[string]struct {
		Reason  string `json:"reason"`
		Message string `json:"message"`
	} `json:"state"`
}

// podState reads the Job's pod: where it landed, why it cannot, or why its
// sandbox has not started.
func (l *Launcher) podState(ctx context.Context, ns, job string) (podState, error) {
	path := fmt.Sprintf("/api/v1/namespaces/%s/pods?labelSelector=%s", ns, fmt.Sprintf(labelSelectorFmt, jobLabelKey, job))
	raw, err := l.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return podState{}, err
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				NodeName string `json:"nodeName"`
			} `json:"spec"`
			Status struct {
				Phase      string `json:"phase"`
				Conditions []struct {
					Type    string `json:"type"`
					Status  string `json:"status"`
					Reason  string `json:"reason"`
					Message string `json:"message"`
				} `json:"conditions"`
				ContainerStatuses     []containerState `json:"containerStatuses"`
				InitContainerStatuses []containerState `json:"initContainerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return podState{}, err
	}
	if len(list.Items) == 0 {
		return podState{}, nil
	}
	// backoffLimit is 0, so there is at most one pod; take the last.
	item := list.Items[len(list.Items)-1]
	st := podState{name: item.Metadata.Name, node: item.Spec.NodeName}
	switch item.Status.Phase {
	case podPhaseRunning, podPhaseSucceeded, podPhaseFailed:
		st.started = true
	}
	readyToStart := ""
	for _, c := range item.Status.Conditions {
		switch {
		case c.Type == podScheduledCond && c.Status == "False" && c.Reason == unschedulable:
			st.unschedulable = true
			st.message = strings.TrimSpace(c.Message)
			if r := []rune(st.message); len(r) > scheduleMessageMax {
				st.message = string(r[:scheduleMessageMax]) + "..."
			}
		case c.Type == podReadyToStartContainersCond:
			readyToStart = c.Status
			if c.Status == condStatusTrue {
				st.started = true
			}
		}
	}
	// Init containers first: they run (and hang) before the kick container.
	waitingReason, waitingMessage := "", ""
	for _, statuses := range [][]containerState{item.Status.InitContainerStatuses, item.Status.ContainerStatuses} {
		for _, cs := range statuses {
			for key, v := range cs.State {
				switch key {
				case stateRunning, stateTerminated:
					st.started = true
				case stateWaiting:
					if waitingReason == "" {
						waitingReason, waitingMessage = strings.TrimSpace(v.Reason), strings.TrimSpace(v.Message)
					}
				}
			}
		}
	}
	st.detail = neverStartedDetail(item.Status.Phase, readyToStart, waitingReason, waitingMessage)
	st.waitingReason = waitingReason
	return st, nil
}

// neverStartedDetail renders the stable detail a never-started pod carries:
// its phase, PodReadyToStartContainers (when the cluster sets it) and the last
// waiting reason and message, bounded. It names no pod, node or elapsed time,
// so it can key a self-report.
func neverStartedDetail(phase, readyToStart, waitingReason, waitingMessage string) string {
	var parts []string
	if phase != "" {
		parts = append(parts, "phase="+phase)
	}
	if readyToStart != "" {
		parts = append(parts, "ready_to_start_containers="+strings.ToLower(readyToStart))
	}
	if waitingReason != "" {
		parts = append(parts, "waiting="+waitingReason)
	}
	detail := strings.Join(parts, ";")
	if waitingMessage != "" {
		waitingMessage = strings.Join(strings.Fields(waitingMessage), " ")
		if detail != "" {
			detail += ": "
		}
		detail += waitingMessage
	}
	if r := []rune(detail); len(r) > startDetailMax {
		detail = string(r[:startDetailMax]) + "..."
	}
	return detail
}

// podDetails is the kick container's exit code and the node the pod ran on.
type podDetails struct {
	exitCode int
	node     string
}

// podDetails reads both off the pod, with exitCodeUnknown and "" when it cannot.
func (l *Launcher) podDetails(ctx context.Context, ns, pod string) podDetails {
	out := podDetails{exitCode: exitCodeUnknown}
	path := fmt.Sprintf("/api/v1/namespaces/%s/pods/%s", ns, pod)
	raw, err := l.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return out
	}
	var p struct {
		Spec struct {
			NodeName string `json:"nodeName"`
		} `json:"spec"`
		Status struct {
			ContainerStatuses []struct {
				Name  string `json:"name"`
				State map[string]struct {
					ExitCode int `json:"exitCode"`
				} `json:"state"`
			} `json:"containerStatuses"`
		} `json:"status"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return out
	}
	out.node = p.Spec.NodeName
	for _, cs := range p.Status.ContainerStatuses {
		if cs.Name != containerName {
			continue
		}
		if term, ok := cs.State[stateTerminated]; ok {
			out.exitCode = term.ExitCode
		}
	}
	return out
}
