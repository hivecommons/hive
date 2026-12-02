package hub

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const hostedPodHealthDefaultThreshold = 15 * time.Minute
const hostedPodHealthTimeout = 15 * time.Second

// hostedPodHealthThreshold accepts a Go duration, for example 15m.
func hostedPodHealthThreshold() time.Duration {
	d, err := time.ParseDuration(os.Getenv("HIVE_HOSTED_POD_NO_READY_THRESHOLD"))
	if err != nil || d <= 0 {
		return hostedPodHealthDefaultThreshold
	}
	return d
}

type hostedPodIncident struct {
	HiveID, ClusterID, Namespace, Node, Reason string
	Since                                      time.Time
	CSICorrelated                              bool
}

type hostedPodObservation struct {
	cluster, namespace string
	ready              bool
	reason, node       string
	podIdentity        string
	eventsUnknown      bool
	mounts             map[string]string // node -> FailedMount message
}

type hostedPodHealthState struct {
	since       time.Time
	observation hostedPodObservation
}

// The tracker is owned by a single poller; callers must publish its returned
// snapshot under their own lock if it is read from other goroutines.
type hostedPodHealthTracker struct {
	threshold time.Duration
	states    map[string]hostedPodHealthState
	next      int
	loaded    bool
}

func newHostedPodHealthTracker(threshold time.Duration) *hostedPodHealthTracker {
	if threshold <= 0 {
		threshold = hostedPodHealthDefaultThreshold
	}
	return &hostedPodHealthTracker{threshold: threshold, states: make(map[string]hostedPodHealthState)}
}

type hostedPodHealthDiskState struct {
	Since       time.Time         `json:"since"`
	Cluster     string            `json:"cluster"`
	Namespace   string            `json:"namespace"`
	Node        string            `json:"node"`
	Reason      string            `json:"reason"`
	PodIdentity string            `json:"podIdentity"`
	Mounts      map[string]string `json:"mounts,omitempty"`
}

func (t *hostedPodHealthTracker) load(path string) error {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var states map[string]hostedPodHealthDiskState
	if err := json.Unmarshal(data, &states); err != nil {
		return err
	}
	for id, state := range states {
		t.states[id] = hostedPodHealthState{since: state.Since, observation: hostedPodObservation{cluster: state.Cluster, namespace: state.Namespace, node: state.Node, reason: state.Reason, podIdentity: state.PodIdentity, mounts: state.Mounts}}
	}
	return nil
}

func (t *hostedPodHealthTracker) save(path string) error {
	states := make(map[string]hostedPodHealthDiskState, len(t.states))
	for id, state := range t.states {
		o := state.observation
		states[id] = hostedPodHealthDiskState{Since: state.since, Cluster: o.cluster, Namespace: o.namespace, Node: o.node, Reason: o.reason, PodIdentity: o.podIdentity, Mounts: o.mounts}
	}
	data, err := json.Marshal(states)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".hosted-pod-health-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func (t *hostedPodHealthTracker) finishPoll(s *HubServer, now time.Time, present map[string]bool, observations map[string]hostedPodObservation) map[string]hostedPodIncident {
	incidents := t.update(now, present, observations)
	if t.loaded {
		if err := t.save(filepath.Join(filepath.Dir(saasHivesDir), "hosted-pod-health.json")); err != nil {
			s.logger.Warn("hosted pod health: could not save state", "error", err)
		}
	}
	return incidents
}

type hostedPodList struct {
	Items []struct {
		Metadata struct {
			Name              string     `json:"name"`
			UID               string     `json:"uid"`
			DeletionTimestamp *time.Time `json:"deletionTimestamp"`
		} `json:"metadata"`
		Spec struct {
			NodeName string `json:"nodeName"`
		} `json:"spec"`
		Status struct {
			Phase      string `json:"phase"`
			Reason     string `json:"reason"`
			Message    string `json:"message"`
			Conditions []struct {
				Type    string `json:"type"`
				Status  string `json:"status"`
				Reason  string `json:"reason"`
				Message string `json:"message"`
			} `json:"conditions"`
			InitContainerStatuses []hostedPodContainerStatus `json:"initContainerStatuses"`
			ContainerStatuses     []hostedPodContainerStatus `json:"containerStatuses"`
		} `json:"status"`
	} `json:"items"`
}

type hostedPodContainerStatus struct {
	Name  string `json:"name"`
	Ready bool   `json:"ready"`
	State struct {
		Waiting *struct {
			Reason  string `json:"reason"`
			Message string `json:"message"`
		} `json:"waiting"`
		Terminated *struct {
			Reason  string `json:"reason"`
			Message string `json:"message"`
		} `json:"terminated"`
	} `json:"state"`
}

type hostedPodEventList struct {
	Items []struct {
		Reason         string `json:"reason"`
		Message        string `json:"message"`
		InvolvedObject struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
			UID  string `json:"uid"`
		} `json:"involvedObject"`
	} `json:"items"`
}

func hostedPodDetail(reason, message string) string {
	if reason == "" {
		return message
	}
	if message == "" {
		return reason
	}
	return reason + ": " + message
}

// observeHostedPods parses a successful list. Events are optional; only events
// belonging to a currently listed pod can diagnose or correlate a mount failure.
func observeHostedPods(podJSON, eventJSON []byte, cluster, namespace string) (hostedPodObservation, error) {
	var pods hostedPodList
	if err := json.Unmarshal(podJSON, &pods); err != nil {
		return hostedPodObservation{}, err
	}
	if pods.Items == nil {
		return hostedPodObservation{}, errors.New("pod list has no items array")
	}
	obs := hostedPodObservation{cluster: cluster, namespace: namespace, mounts: make(map[string]string)}
	if len(pods.Items) == 0 {
		obs.reason = "No hive pods"
		return obs, nil
	}
	sort.Slice(pods.Items, func(i, j int) bool { return pods.Items[i].Metadata.Name < pods.Items[j].Metadata.Name })
	for _, pod := range pods.Items {
		if pod.Metadata.DeletionTimestamp == nil {
			obs.podIdentity += pod.Metadata.Name + "\x00" + pod.Metadata.UID + "\x00" + pod.Spec.NodeName + "\x00"
		}
	}
	var events hostedPodEventList
	_ = json.Unmarshal(eventJSON, &events)
	for _, pod := range pods.Items {
		if pod.Metadata.DeletionTimestamp != nil {
			continue
		}
		for _, c := range pod.Status.ContainerStatuses {
			if c.Name == "hive" && c.Ready {
				obs.ready = true
				return obs, nil
			}
		}
		if obs.node == "" {
			obs.node = pod.Spec.NodeName
		}
		for _, event := range events.Items {
			if event.Reason != "FailedMount" || event.InvolvedObject.Kind != "Pod" || event.InvolvedObject.Name != pod.Metadata.Name || (event.InvolvedObject.UID != "" && event.InvolvedObject.UID != pod.Metadata.UID) {
				continue
			}
			detail := hostedPodDetail(event.Reason, event.Message)
			if pod.Spec.NodeName != "" {
				obs.mounts[pod.Spec.NodeName] = detail
			}
			if !strings.HasPrefix(obs.reason, "FailedMount") {
				obs.reason = detail
				obs.node = pod.Spec.NodeName
			}
		}
		if obs.reason != "" {
			continue
		}
		for i, statuses := range [][]hostedPodContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses} {
			for _, status := range statuses {
				if i == 1 && status.Name != "hive" {
					continue
				}
				if status.State.Waiting != nil {
					obs.reason = hostedPodDetail(status.State.Waiting.Reason, status.State.Waiting.Message)
				} else if status.State.Terminated != nil {
					obs.reason = hostedPodDetail(status.State.Terminated.Reason, status.State.Terminated.Message)
				}
				if obs.reason != "" {
					break
				}
			}
			if obs.reason != "" {
				break
			}
		}
		if obs.reason == "" {
			for _, c := range pod.Status.Conditions {
				if c.Status == "False" && (c.Reason != "" || c.Message != "") {
					obs.reason = hostedPodDetail(c.Reason, c.Message)
					break
				}
			}
		}
		if obs.reason == "" {
			obs.reason = hostedPodDetail(pod.Status.Reason, pod.Status.Message)
		}
		if obs.reason == "" {
			obs.reason = pod.Status.Phase
		}
	}
	if obs.reason == "" {
		obs.reason = "No ready hive pods"
	}
	return obs, nil
}

// update consumes successful observations; missing observations are unknown,
// not recovery. present contains registry hive IDs, including unreachable ones.
func (t *hostedPodHealthTracker) update(now time.Time, present map[string]bool, observations map[string]hostedPodObservation) map[string]hostedPodIncident {
	if present != nil {
		for id := range t.states {
			if !present[id] {
				delete(t.states, id)
			}
		}
	}
	for id, obs := range observations {
		if obs.ready {
			delete(t.states, id)
			continue
		}
		state, ok := t.states[id]
		if ok && obs.eventsUnknown && state.observation.cluster == obs.cluster && state.observation.namespace == obs.namespace && state.observation.podIdentity == obs.podIdentity {
			obs.mounts = state.observation.mounts
			if strings.HasPrefix(state.observation.reason, "FailedMount") {
				obs.reason = state.observation.reason
				obs.node = state.observation.node
			}
		}
		if !ok || state.observation.cluster != obs.cluster || state.observation.namespace != obs.namespace {
			state.since = now
		}
		state.observation = obs
		t.states[id] = state
	}
	counts := make(map[string]int)
	for _, state := range t.states {
		for node := range state.observation.mounts {
			counts[state.observation.cluster+"\x00"+node]++
		}
	}
	incidents := make(map[string]hostedPodIncident)
	for id, state := range t.states {
		if now.Sub(state.since) < t.threshold {
			continue
		}
		o := state.observation
		incident := hostedPodIncident{HiveID: id, ClusterID: o.cluster, Namespace: o.namespace, Node: o.node, Reason: o.reason, Since: state.since}
		var nodes []string
		for node := range o.mounts {
			if counts[o.cluster+"\x00"+node] >= 2 {
				nodes = append(nodes, node)
			}
		}
		if len(nodes) > 0 {
			sort.Strings(nodes)
			incident.Node = nodes[0]
			incident.Reason = o.mounts[nodes[0]]
			incident.CSICorrelated = true
		}
		incidents[id] = incident
	}
	return incidents
}

func (t *hostedPodHealthTracker) poll(s *HubServer, now time.Time) map[string]hostedPodIncident {
	if !t.loaded {
		if err := t.load(filepath.Join(filepath.Dir(saasHivesDir), "hosted-pod-health.json")); err != nil {
			s.logger.Warn("hosted pod health: could not load state", "error", err)
		} else {
			t.loaded = true
		}
	}
	hives, registryOK := listSaaSHivesWithReadStatus()
	if !registryOK {
		return t.finishPoll(s, now, nil, nil)
	}
	present := make(map[string]bool, len(hives))
	observations := make(map[string]hostedPodObservation)
	type job struct {
		id, namespace string
		cluster       *ClusterConfig
	}
	var jobs []job
	for _, h := range hives {
		present[h.ID] = true
		cluster := s.clusterForHive(&h)
		if cluster != nil && cluster.KubectlReachable() {
			jobs = append(jobs, job{h.ID, hostedNamespaceForHive(&h), cluster})
		}
	}
	if len(jobs) == 0 {
		return t.finishPoll(s, now, present, observations)
	}
	// Bound both concurrency and total sweep duration. Rotate the first job so
	// a large unreachable cluster cannot indefinitely starve later hives.
	ctx, cancel := context.WithTimeout(context.Background(), 2*hostedPodHealthTimeout)
	defer cancel()
	queue := make(chan job, len(jobs))
	for i := range jobs {
		queue <- jobs[(t.next+i)%len(jobs)]
	}
	t.next = (t.next + 32) % len(jobs)
	close(queue)
	var mu sync.Mutex
	var workers sync.WaitGroup
	for i := 0; i < 32 && i < len(jobs); i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for j := range queue {
				if ctx.Err() != nil {
					return
				}
				callCtx, callCancel := context.WithTimeout(ctx, hostedPodHealthTimeout)
				pods, err := kubectlForClusterContext(callCtx, j.cluster, "get", "pods", "-n", j.namespace, "-l", "app=hive,hive-id="+j.id, "-o", "json").Output()
				callCancel()
				if err != nil {
					s.logger.Debug("hosted pod health: could not list pods", "hive_id", j.id, "cluster", j.cluster.ID, "error", err)
					continue
				}
				obs, err := observeHostedPods(pods, nil, j.cluster.ID, j.namespace)
				if err != nil {
					s.logger.Warn("hosted pod health: invalid pod list", "hive_id", j.id, "error", err)
					continue
				}
				if !obs.ready && obs.podIdentity != "" {
					callCtx, callCancel = context.WithTimeout(ctx, hostedPodHealthTimeout)
					events, eventErr := kubectlForClusterContext(callCtx, j.cluster, "get", "events", "-n", j.namespace, "--field-selector", "reason=FailedMount", "-o", "json").Output()
					callCancel()
					var parsed hostedPodEventList
					if eventErr == nil {
						eventErr = json.Unmarshal(events, &parsed)
					}
					if eventErr == nil && parsed.Items == nil {
						eventErr = errors.New("event list has no items array")
					}
					if eventErr == nil {
						obs, err = observeHostedPods(pods, events, j.cluster.ID, j.namespace)
						if err != nil {
							continue
						}
					} else {
						obs.eventsUnknown = true
						s.logger.Debug("hosted pod health: could not list events", "hive_id", j.id, "error", eventErr)
					}
				}
				mu.Lock()
				observations[j.id] = obs
				mu.Unlock()
			}
		}()
	}
	workers.Wait()
	return t.finishPoll(s, now, present, observations)
}
