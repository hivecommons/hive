package kubejob

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Progress-aware start grace (hivecommons/hive#22507). A kick pod pulls the
// relay image and the agent image before it starts; on a cold node with a
// large backend image that is minutes of legitimate work, and the plain start
// grace (#22253) failed it as job_never_started while the kubelet was still
// pulling. The watch therefore reads the pod's events while it waits: once it
// sees the pod pull (a Pulling or Pulled event, an image-pull back-off or
// failure, or a waiting ImagePullBackOff/ErrImagePull status whose event
// stream advanced) the grace is extended to startGraceCapFactor times the
// base, and the kick fails at that cap as job_start_stalled. A pod with no
// image-pull event past Scheduled (a hung sandbox, a hung volume mount, whose
// only events are FailedMount or none) still fails at the base grace as
// job_never_started.

const (
	// startGraceCapFactor bounds the extension: a progressing pod may wait
	// this many start graces in all before it fails as job_start_stalled.
	startGraceCapFactor = 4
	// eventReasonPulling and eventReasonPulled are the kubelet's image-pull
	// events; eventReasonBackOff and eventReasonFailed are an image-pull
	// back-off or failure when their message names an image.
	eventReasonPulling = "Pulling"
	eventReasonPulled  = "Pulled"
	eventReasonBackOff = "BackOff"
	eventReasonFailed  = "Failed"
	// eventReasonScheduled is the scheduler's event; it is never progress.
	eventReasonScheduled = "Scheduled"
	// waitingImagePullBackOff and waitingErrImagePull are the container
	// waiting reasons of an image pull that is retrying.
	waitingImagePullBackOff = "ImagePullBackOff"
	waitingErrImagePull     = "ErrImagePull"
)

// eventsUnreadable is logged once per process when the pod's events cannot be
// listed: the start grace then cannot see a pull and stays at its base.
var eventsUnreadable sync.Once

// startGraceCap is the longest a progressing pod may go without starting.
func (o Options) startGraceCap() time.Duration {
	return startGraceCapFactor * o.startGrace()
}

// podEvent is the subset of a core/v1 Event the start watch reads.
type podEvent struct {
	Metadata struct {
		UID string `json:"uid"`
	} `json:"metadata"`
	Reason        string `json:"reason"`
	Message       string `json:"message"`
	Count         int    `json:"count"`
	LastTimestamp string `json:"lastTimestamp"`
	EventTime     string `json:"eventTime"`
	Series        *struct {
		Count            int    `json:"count"`
		LastObservedTime string `json:"lastObservedTime"`
	} `json:"series"`
}

// mark is a fingerprint of one event that changes whenever the event recurs.
func (e podEvent) mark() string {
	parts := []string{e.Metadata.UID, e.Reason, strconv.Itoa(e.Count), e.LastTimestamp, e.EventTime}
	if e.Series != nil {
		parts = append(parts, strconv.Itoa(e.Series.Count), e.Series.LastObservedTime)
	}
	return strings.Join(parts, "/")
}

// isImagePull reports whether an event is the kubelet pulling an image.
func (e podEvent) isImagePull() bool {
	switch e.Reason {
	case eventReasonPulling, eventReasonPulled:
		return true
	case eventReasonBackOff, eventReasonFailed:
		return strings.Contains(strings.ToLower(e.Message), "image")
	}
	return false
}

// pullMarker reads the pod's events and returns a fingerprint of its
// image-pull activity, "" when there is none. A waiting status of
// ImagePullBackOff or ErrImagePull makes every event past Scheduled count as
// pull activity, so a back-off cycle that the kubelet reports under another
// reason still advances the marker.
func (l *Launcher) pullMarker(ctx context.Context, ns, pod, waitingReason string) string {
	path := fmt.Sprintf("/api/v1/namespaces/%s/events?fieldSelector=%s", ns, url.QueryEscape("involvedObject.name="+pod))
	raw, err := l.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		eventsUnreadable.Do(func() {
			slog.Warn("kubejob: cannot list the kick pod's events, so the start grace cannot see an image pull and stays at its base (grant get and list on events, deploy/k8s/sandbox-job-rbac.yaml)", "err", err)
		})
		return ""
	}
	var list struct {
		Items []podEvent `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return ""
	}
	pullWaiting := waitingReason == waitingImagePullBackOff || waitingReason == waitingErrImagePull
	var marks []string
	for _, e := range list.Items {
		if e.Reason == eventReasonScheduled {
			continue
		}
		if pullWaiting || e.isImagePull() {
			marks = append(marks, e.mark())
		}
	}
	return strings.Join(marks, ",")
}

// observePull records image-pull progress on the watch: the pull marker
// advanced since the last check.
func (l *Launcher) observePull(ctx context.Context, ns string, st podState, w *podWatch) {
	if st.name == "" {
		return
	}
	marker := l.pullMarker(ctx, ns, st.name, st.waitingReason)
	if marker == "" || marker == w.pullMarker {
		return
	}
	w.pullMarker = marker
	w.pulling = true
}
