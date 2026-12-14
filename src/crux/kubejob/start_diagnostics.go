package kubejob

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// Pod start diagnostics (hivecommons/hive#22929). A kick pod that never
// starts used to leave only its phase and waiting reason
// ("phase=Pending;ready_to_start_containers=false;waiting=PodInitializing"),
// which reads as a broken node. The facts that decide it — whether the
// kubelet reported anything at all, how the pod's volumes are shaped, which
// node it sat on — were only visible by catching the live pod inside the
// start grace. They are now read off the pod before its Job is deleted and
// kept in the archived kick log and the failure message.

const (
	// diagEventsMax bounds how many events the archived log lists.
	diagEventsMax = 30
	// diagEventMessageMax bounds one event's message in the archived log.
	diagEventMessageMax = 240
	// diagSummaryMax bounds the one-line summary on the failure message.
	diagSummaryMax = 400
)

// podStartDiagnostics is what the start-failure path reads off the pod.
// readErr is set when the pod could not be read; eventsErr when its events
// could not (RBAC on events is optional).
type podStartDiagnostics struct {
	pod       string
	node      string
	volumes   []podVolume
	events    []podEvent
	readErr   string
	eventsErr string
}

// podVolume is one volume of the pod: its name and its source, with the
// claim it binds when the source is a persistentVolumeClaim.
type podVolume struct {
	name   string
	source string
	claim  string
}

// String renders the volume as name(source) or name(claim=x).
func (v podVolume) String() string {
	switch {
	case v.claim != "":
		return v.name + "(claim=" + v.claim + ")"
	case v.source != "":
		return v.name + "(" + v.source + ")"
	}
	return v.name
}

// startDiagnostics reads the job's pod (node and volumes) and the pod's
// events. It never fails: what it cannot read it says it could not.
func (l *Launcher) startDiagnostics(ctx context.Context, ns, job string) podStartDiagnostics {
	var d podStartDiagnostics
	path := fmt.Sprintf("/api/v1/namespaces/%s/pods?labelSelector=%s", ns, fmt.Sprintf(labelSelectorFmt, jobLabelKey, job))
	raw, err := l.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		d.readErr = err.Error()
		return d
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				NodeName string                       `json:"nodeName"`
				Volumes  []map[string]json.RawMessage `json:"volumes"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		d.readErr = err.Error()
		return d
	}
	if len(list.Items) == 0 {
		d.readErr = "no pod found for the job"
		return d
	}
	// backoffLimit is 0, so there is at most one pod; take the last.
	item := list.Items[len(list.Items)-1]
	d.pod, d.node = item.Metadata.Name, item.Spec.NodeName
	d.volumes = parseVolumes(item.Spec.Volumes)

	epath := fmt.Sprintf("/api/v1/namespaces/%s/events?fieldSelector=%s", ns, url.QueryEscape("involvedObject.name="+d.pod))
	raw, err = l.do(ctx, http.MethodGet, epath, nil)
	if err != nil {
		d.eventsErr = err.Error()
		return d
	}
	var events struct {
		Items []podEvent `json:"items"`
	}
	if err := json.Unmarshal(raw, &events); err != nil {
		d.eventsErr = err.Error()
		return d
	}
	d.events = events.Items
	return d
}

// parseVolumes reads each volume's name and source kind off a pod spec's
// volumes, in order.
func parseVolumes(raw []map[string]json.RawMessage) []podVolume {
	out := make([]podVolume, 0, len(raw))
	for _, v := range raw {
		var pv podVolume
		if n, ok := v["name"]; ok {
			_ = json.Unmarshal(n, &pv.name)
		}
		var kinds []string
		for k := range v {
			if k != "name" {
				kinds = append(kinds, k)
			}
		}
		sort.Strings(kinds)
		pv.source = strings.Join(kinds, "+")
		if c, ok := v["persistentVolumeClaim"]; ok {
			var claim struct {
				ClaimName string `json:"claimName"`
			}
			if json.Unmarshal(c, &claim) == nil {
				pv.claim = claim.ClaimName
			}
		}
		out = append(out, pv)
	}
	return out
}

// sharedClaims names each claim more than one volume binds, with its count,
// so a volume-shape regression (#22922: two entries on one claim) stands out.
func (d podStartDiagnostics) sharedClaims() []string {
	count := map[string]int{}
	var order []string
	for _, v := range d.volumes {
		if v.claim == "" {
			continue
		}
		if count[v.claim] == 0 {
			order = append(order, v.claim)
		}
		count[v.claim]++
	}
	var out []string
	for _, c := range order {
		if count[c] > 1 {
			out = append(out, fmt.Sprintf("%s x%d", c, count[c]))
		}
	}
	return out
}

// eventCount is how many times the kubelet reported the event.
func (e podEvent) eventCount() int {
	if e.Series != nil && e.Series.Count > 0 {
		return e.Series.Count
	}
	if e.Count > 0 {
		return e.Count
	}
	return 1
}

// boundRunes trims s to max runes, marking the cut.
func boundRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}

// Summary is the one-line, bounded form for the failure message the
// dashboard shows: node, any claim bound by more than one volume, the event
// reasons (or that there were none) and the volumes.
func (d podStartDiagnostics) Summary() string {
	if d.readErr != "" {
		return "pod unreadable: " + d.readErr
	}
	var parts []string
	node := d.node
	if node == "" {
		node = "none"
	}
	parts = append(parts, "node="+node)
	// shared_claims is the signal that settled #22922; it goes right after
	// the node so the summary cap trims the event and volume lists first.
	if shared := d.sharedClaims(); len(shared) > 0 {
		parts = append(parts, "shared_claims="+strings.Join(shared, ","))
	}
	switch {
	case d.eventsErr != "":
		parts = append(parts, "events=unreadable")
	case len(d.events) == 0:
		parts = append(parts, "events=none")
	default:
		reasons := make([]string, 0, len(d.events))
		for _, e := range d.events {
			reasons = append(reasons, e.Reason+"x"+strconv.Itoa(e.eventCount()))
		}
		parts = append(parts, "events="+strings.Join(reasons, ","))
	}
	vols := make([]string, 0, len(d.volumes))
	for _, v := range d.volumes {
		vols = append(vols, v.String())
	}
	parts = append(parts, "volumes="+strings.Join(vols, ","))
	return boundRunes(strings.Join(parts, "; "), diagSummaryMax)
}

// Render is the multi-line form for the archived kick log: the pod, its node,
// every volume and every event (bounded), so the failure can be diagnosed
// after the pod is gone.
func (d podStartDiagnostics) Render() string {
	var b strings.Builder
	b.WriteString("--- kick pod start diagnostics ---\n")
	if d.readErr != "" {
		fmt.Fprintf(&b, "pod: unreadable (%s)\n", d.readErr)
		return b.String()
	}
	node := d.node
	if node == "" {
		node = "(not scheduled)"
	}
	fmt.Fprintf(&b, "pod: %s\nnode: %s\n", d.pod, node)
	fmt.Fprintf(&b, "volumes (%d):\n", len(d.volumes))
	for _, v := range d.volumes {
		fmt.Fprintf(&b, "  %s\n", v)
	}
	if shared := d.sharedClaims(); len(shared) > 0 {
		fmt.Fprintf(&b, "claims bound by more than one volume: %s\n", strings.Join(shared, ", "))
	}
	switch {
	case d.eventsErr != "":
		fmt.Fprintf(&b, "events: unreadable (%s; grant get and list on events, deploy/k8s/sandbox-job-rbac.yaml)\n", d.eventsErr)
	case len(d.events) == 0:
		b.WriteString("events (0): none — the kubelet reported nothing for this pod\n")
	default:
		fmt.Fprintf(&b, "events (%d):\n", len(d.events))
		for i, e := range d.events {
			if i == diagEventsMax {
				fmt.Fprintf(&b, "  ... %d more\n", len(d.events)-diagEventsMax)
				break
			}
			when := e.LastTimestamp
			if when == "" {
				when = e.EventTime
			}
			if when != "" {
				when += " "
			}
			msg := boundRunes(strings.Join(strings.Fields(e.Message), " "), diagEventMessageMax)
			fmt.Fprintf(&b, "  %s%s x%d: %s\n", when, e.Reason, e.eventCount(), msg)
		}
	}
	return b.String()
}
