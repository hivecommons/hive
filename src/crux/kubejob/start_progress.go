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
//
// Only a pull still in flight (a Pulling event with no Pulled for the same
// image, or a pull back-off or failure) holds the extension. A finished pull
// (Pulled) is progress only when it is new: it buys one base grace from the
// poll that first saw it, and a kubelet "already present on machine" is no
// pull at all. So a pod whose images are in place and whose runtime then
// hangs fails as job_never_started a base grace after its last pull, not at
// the cap as job_start_stalled, and is retried and counted by the breaker.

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

// isImagePull reports whether an event is the kubelet pulling an image. A
// Pulled that says the image was already present is not: nothing was pulled.
func (e podEvent) isImagePull() bool {
	switch e.Reason {
	case eventReasonPulling:
		return true
	case eventReasonPulled:
		return !e.alreadyPresent()
	case eventReasonBackOff, eventReasonFailed:
		return strings.Contains(strings.ToLower(e.Message), "image")
	}
	return false
}

// alreadyPresent reports a kubelet Pulled for an image it did not pull.
func (e podEvent) alreadyPresent() bool {
	return strings.Contains(strings.ToLower(e.Message), "already present")
}

// image is the first double-quoted name in the event's message, the image a
// Pulling or Pulled event is about; "" when there is none.
func (e podEvent) image() string {
	_, rest, ok := strings.Cut(e.Message, `"`)
	if !ok {
		return ""
	}
	name, _, ok := strings.Cut(rest, `"`)
	if !ok {
		return ""
	}
	return name
}

// pullActivity is the pod's image-pull activity read off its events: inFlight
// fingerprints the pulls still running or retrying, done the pulls that have
// finished. Either is "" when there is none. cached reports a kubelet
// "already present on machine" for at least one image, and took is the
// longest pull time a finished Pulled reports (#22915).
type pullActivity struct {
	inFlight, done string
	cached         bool
	took           time.Duration
}

// pullTook is the pull time a kubelet Pulled reports ("Successfully pulled
// image \"x\" in 1m46.2s (1m46.2s including waiting)"), 0 when it names none.
func (e podEvent) pullTook() time.Duration {
	_, rest, ok := strings.Cut(e.Message, `" in `)
	if !ok {
		return 0
	}
	f := strings.Fields(rest)
	if len(f) == 0 {
		return 0
	}
	d, err := time.ParseDuration(strings.TrimRight(f[0], ".,"))
	if err != nil || d < 0 {
		return 0
	}
	return d
}

// pullMarker reads the pod's events and returns its image-pull activity. A
// waiting status of ImagePullBackOff or ErrImagePull makes every event past
// Scheduled count as a pull in flight, so a back-off cycle that the kubelet
// reports under another reason still advances the marker.
func (l *Launcher) pullMarker(ctx context.Context, ns, pod, waitingReason string) pullActivity {
	path := fmt.Sprintf("/api/v1/namespaces/%s/events?fieldSelector=%s", ns, url.QueryEscape("involvedObject.name="+pod))
	raw, err := l.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		eventsUnreadable.Do(func() {
			slog.Warn("kubejob: cannot list the kick pod's events, so the start grace cannot see an image pull and stays at its base (grant get and list on events, deploy/k8s/sandbox-job-rbac.yaml)", "err", err)
		})
		return pullActivity{}
	}
	var list struct {
		Items []podEvent `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return pullActivity{}
	}
	pullWaiting := waitingReason == waitingImagePullBackOff || waitingReason == waitingErrImagePull
	pulled := map[string]bool{}
	cached, took := false, time.Duration(0)
	for _, e := range list.Items {
		if e.Reason == eventReasonPulled {
			if e.alreadyPresent() {
				cached = true
			} else {
				pulled[e.image()] = true
				took = max(took, e.pullTook())
			}
		}
	}
	var inFlight, done []string
	for _, e := range list.Items {
		switch {
		case e.Reason == eventReasonScheduled:
		case pullWaiting:
			inFlight = append(inFlight, e.mark())
		case !e.isImagePull():
		case e.Reason == eventReasonPulled:
			done = append(done, e.mark())
		case e.Reason == eventReasonPulling && pulled[e.image()]:
			// That pull has finished; its Pulled is the progress.
		default:
			inFlight = append(inFlight, e.mark())
		}
	}
	return pullActivity{inFlight: strings.Join(inFlight, ","), done: strings.Join(done, ","), cached: cached, took: took}
}

// observePull records image-pull progress on the watch: whether a pull is in
// flight now, when a pull was first seen, when a finished pull was last seen
// to advance, and whether the kubelet found an image already present.
func (l *Launcher) observePull(ctx context.Context, ns string, st podState, w *podWatch, now time.Time) {
	if st.name == "" {
		return
	}
	act := l.pullMarker(ctx, ns, st.name, st.waitingReason)
	w.pulling = act.inFlight != ""
	w.cached = w.cached || act.cached
	w.pullTook = max(w.pullTook, act.took)
	if w.pullSince.IsZero() && (act.inFlight != "" || act.done != "") {
		w.pullSince = now
	}
	if act.done != "" && act.done != w.pulledMarker {
		w.pulledMarker, w.pulledAt = act.done, now
	}
}

// progressing reports whether the pod is pulling its images: a pull is in
// flight, or one finished less than a base grace ago.
func (w *podWatch) progressing(now time.Time, grace time.Duration) bool {
	return w.pulling || (!w.pulledAt.IsZero() && now.Sub(w.pulledAt) < grace)
}
