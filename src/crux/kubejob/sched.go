package kubejob

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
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
// grace.
//
// A cold node pulling a multi-GB image is also placed and not started, but it
// is making progress (#22509). Past the grace, wait reads the pod's events: a
// Pulling/Pulled event, or an image-pull waiting reason whose events advanced
// since the last check, extends the grace up to StartGraceCapFactor times it,
// and a pod still not started at that cap fails with
// sandbox.FailReasonJobStartStalled. A pod with no event past Scheduled still
// fails at the grace with job_never_started.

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
	// Event reasons the kubelet records while it pulls an image.
	eventPulling = "Pulling"
	eventPulled  = "Pulled"
)

// imagePullWaiting is the set of container waiting reasons an image pull can
// show; with advancing events they count as pull progress (#22509).
var imagePullWaiting = map[string]bool{
	"ContainerCreating": true,
	"ImagePullBackOff":  true,
	"ErrImagePull":      true,
}

// eventsNotProgress are pod event reasons that are not image-pull progress:
// placement, and the sandbox and mount failures #22253 fails fast on, which
// the kubelet repeats while the pod is stuck.
var eventsNotProgress = map[string]bool{
	"Scheduled":              true,
	"FailedScheduling":       true,
	"FailedMount":            true,
	"FailedAttachVolume":     true,
	"FailedCreatePodSandBox": true,
}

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
	// waitingReason is the first waiting container's reason (init
	// containers first), for the image-pull progress check.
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
	// pulling latches once the pod has shown image-pull progress past the
	// grace, so a pod that fails afterwards reports job_start_stalled.
	pulling bool
	// eventMark summarizes the pod's progress events at the last check, so
	// the next check can tell whether the event stream advanced.
	eventMark string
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
// is pulling its images gets up to the grace cap instead (#22509).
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
	elapsed := now.Sub(w.startSince)
	if elapsed < l.Options.startGrace() {
		return jobOutcome{}, false
	}
	if elapsed < l.Options.startGraceCap() && l.pullProgress(ctx, ns, st, w) {
		return jobOutcome{}, false
	}
	reason := sandbox.FailReasonJobNeverStarted
	if w.pulling {
		reason = sandbox.FailReasonJobStartStalled
	}
	return jobOutcome{failReason: reason, reason: st.detail, node: st.node}, true
}

// pullProgress reports whether the not-started pod is pulling its images: a
// Pulling or Pulled event, or an image-pull waiting reason whose progress
// events advanced since the last check. Only events past Scheduled (and past
// the mount and sandbox failures #22253 is about) count, so a silent pod is
// never progress. When the events cannot be read it keeps a pod that already
// showed progress going, and fails a silent one as before.
func (l *Launcher) pullProgress(ctx context.Context, ns string, st podState, w *podWatch) bool {
	pulling, mark, err := l.podPullEvents(ctx, ns, st.name)
	if err != nil {
		return w.pulling
	}
	advanced := mark != w.eventMark
	w.eventMark = mark
	if pulling || (advanced && imagePullWaiting[st.waitingReason]) {
		w.pulling = true
		return true
	}
	return false
}

// podPullEvents reads the pod's events: whether any is a Pulling or Pulled
// event, and a mark (count, total repeats, latest time) of the events that
// can be progress, which changes when the kubelet records a new one or
// repeats one.
func (l *Launcher) podPullEvents(ctx context.Context, ns, pod string) (bool, string, error) {
	path := fmt.Sprintf("/api/v1/namespaces/%s/events?fieldSelector=%s", ns, url.QueryEscape("involvedObject.name="+pod))
	raw, err := l.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return false, "", err
	}
	var list struct {
		Items []struct {
			Reason        string `json:"reason"`
			Count         int    `json:"count"`
			LastTimestamp string `json:"lastTimestamp"`
			EventTime     string `json:"eventTime"`
			Series        *struct {
				Count            int    `json:"count"`
				LastObservedTime string `json:"lastObservedTime"`
			} `json:"series"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return false, "", err
	}
	pulling, n, repeats, latest := false, 0, 0, ""
	for _, e := range list.Items {
		if eventsNotProgress[e.Reason] {
			continue
		}
		if e.Reason == eventPulling || e.Reason == eventPulled {
			pulling = true
		}
		n++
		repeats += e.Count
		at := e.LastTimestamp
		if at == "" {
			at = e.EventTime
		}
		if e.Series != nil {
			repeats += e.Series.Count
			if e.Series.LastObservedTime != "" {
				at = e.Series.LastObservedTime
			}
		}
		if at > latest {
			latest = at
		}
	}
	if n == 0 {
		return pulling, "", nil
	}
	return pulling, fmt.Sprintf("%d/%d/%s", n, repeats, latest), nil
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
