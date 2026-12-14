package hub

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHostedPodObservation(t *testing.T) {
	tests := []struct {
		name, pods, events  string
		ready               bool
		reason, node, mount string
	}{
		{"zero pods", `{"items":[]}`, ``, false, "No hive pods", "", ""},
		{"sidecar ready", `{"items":[{"metadata":{"name":"hive-a","uid":"u"},"spec":{"nodeName":"node-a"},"status":{"containerStatuses":[{"name":"sidecar","ready":true},{"name":"hive","ready":false,"state":{"waiting":{"reason":"CrashLoopBackOff"}}}]}}]}`, ``, false, "CrashLoopBackOff", "node-a", ""},
		{"hive ready", `{"items":[{"metadata":{"name":"hive-a"},"status":{"containerStatuses":[{"name":"hive","ready":true},{"name":"sidecar","ready":false}]}}]}`, ``, true, "", "", ""},
		{"failed mount", `{"items":[{"metadata":{"name":"hive-a","uid":"u"},"spec":{"nodeName":"node-a"},"status":{"phase":"Pending"}}]}`, `{"items":[{"reason":"FailedMount","message":"CSI unavailable","involvedObject":{"kind":"Pod","name":"hive-a","uid":"u"}}]}`, false, "FailedMount: CSI unavailable", "node-a", "FailedMount: CSI unavailable"},
		{"old pod event ignored", `{"items":[{"metadata":{"name":"hive-a","uid":"new"},"spec":{"nodeName":"node-a"},"status":{"phase":"Pending"}}]}`, `{"items":[{"reason":"FailedMount","message":"old","involvedObject":{"kind":"Pod","name":"hive-a","uid":"old"}}]}`, false, "Pending", "node-a", ""},
		{"terminating ready pod", `{"items":[{"metadata":{"name":"hive-a","deletionTimestamp":"2026-01-01T00:00:00Z"},"status":{"containerStatuses":[{"name":"hive","ready":true}]}}]}`, ``, false, "No ready hive pods", "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			obs, err := observeHostedPods([]byte(tc.pods), []byte(tc.events), "c", "ns")
			if err != nil {
				t.Fatal(err)
			}
			if obs.ready != tc.ready || obs.reason != tc.reason || obs.node != tc.node || obs.mounts["node-a"] != tc.mount {
				t.Fatalf("observation = %+v", obs)
			}
		})
	}
	if _, err := observeHostedPods([]byte(`{`), nil, "c", "ns"); err == nil {
		t.Fatal("invalid pod JSON accepted")
	}
}

// TestHostedPodObservationFallback covers the #21227 path taken when the
// hive-id-filtered list is empty: the same namespace is re-listed with
// app=hive only, and the diagnosis must never collapse an unlabeled (or
// healthy) hive into "No hive pods".
func TestHostedPodObservationFallback(t *testing.T) {
	const ns = "hive-hosted-demo"
	tests := []struct {
		name, pods string
		ready      bool
		reason     string
	}{
		{
			name:  "labeled ready pod unchanged",
			pods:  `{"items":[{"metadata":{"name":"hive-a","namespace":"` + ns + `","labels":{"app":"hive","hive-id":"demo"}},"status":{"containerStatuses":[{"name":"hive","ready":true}]}}]}`,
			ready: true,
		},
		{
			name:  "unlabeled ready pod is healthy, never no pods",
			pods:  `{"items":[{"metadata":{"name":"hive-a","namespace":"` + ns + `"},"status":{"containerStatuses":[{"name":"hive","ready":true}]}}]}`,
			ready: true,
		},
		{
			name:   "unlabeled not-ready pod reports missing label",
			pods:   `{"items":[{"metadata":{"name":"hive-a","namespace":"` + ns + `"},"spec":{"nodeName":"node-a"},"status":{"phase":"Pending"}}]}`,
			reason: "pods present but missing hive-id label: Pending (1 pod(s) in namespace " + ns + ")",
		},
		{
			name:   "unlabeled pod keeps a specific not-ready reason",
			pods:   `{"items":[{"metadata":{"name":"hive-a","namespace":"` + ns + `"},"status":{"containerStatuses":[{"name":"hive","ready":false,"state":{"waiting":{"reason":"CrashLoopBackOff"}}}]}}]}`,
			reason: "pods present but missing hive-id label: CrashLoopBackOff (1 pod(s) in namespace " + ns + ")",
		},
		{
			name:   "no pods at all keeps the current message",
			pods:   `{"items":[]}`,
			reason: "No hive pods",
		},
		{
			name:   "pod in another namespace is not counted",
			pods:   `{"items":[{"metadata":{"name":"hive-a","namespace":"hive-hosted-other"},"status":{"containerStatuses":[{"name":"hive","ready":true}]}}]}`,
			reason: "No hive pods",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			obs, err := observeHostedPodsFallback([]byte(tc.pods), nil, "c", ns)
			if err != nil {
				t.Fatal(err)
			}
			if obs.ready != tc.ready || obs.reason != tc.reason {
				t.Fatalf("observation = %+v, want ready=%v reason=%q", obs, tc.ready, tc.reason)
			}
		})
	}
	if _, err := observeHostedPodsFallback([]byte(`{`), nil, "c", ns); err == nil {
		t.Fatal("invalid pod JSON accepted")
	}
	if _, err := observeHostedPodsFallback([]byte(`{}`), nil, "c", ns); err == nil {
		t.Fatal("missing items array accepted")
	}
}

func TestHostedPodHealthLifecycleAndCorrelation(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tracker := newHostedPodHealthTracker(15 * time.Minute)
	present := map[string]bool{"a": true, "b": true, "c": true}
	mount := func(cluster, node string) hostedPodObservation {
		return hostedPodObservation{cluster: cluster, namespace: "ns", node: node, reason: "FailedMount: disk", mounts: map[string]string{node: "FailedMount: disk"}}
	}
	observations := map[string]hostedPodObservation{"a": mount("one", "node"), "b": mount("one", "node"), "c": mount("two", "node")}
	if got := tracker.update(now, present, observations); len(got) != 0 {
		t.Fatalf("early incidents: %+v", got)
	}
	if got := tracker.update(now.Add(14*time.Minute), present, nil); len(got) != 0 {
		t.Fatalf("premature incidents: %+v", got)
	}
	got := tracker.update(now.Add(15*time.Minute), present, nil)
	if len(got) != 3 || !got["a"].CSICorrelated || !got["b"].CSICorrelated || got["c"].CSICorrelated || got["a"].Node != "node" || !got["a"].Since.Equal(now) {
		t.Fatalf("incidents: %+v", got)
	}
	got = tracker.update(now.Add(16*time.Minute), present, map[string]hostedPodObservation{"a": {ready: true}})
	if _, ok := got["a"]; ok || got["b"].CSICorrelated {
		t.Fatalf("recovery did not clear incident/correlation: %+v", got)
	}
	got = tracker.update(now.Add(17*time.Minute), map[string]bool{"a": true, "c": true}, map[string]hostedPodObservation{"a": mount("one", "node")})
	if _, ok := got["b"]; ok {
		t.Fatalf("deleted hive retained: %+v", got)
	}
	if _, ok := got["a"]; ok {
		t.Fatalf("new incident inherited timer: %+v", got)
	}
	got = tracker.update(now.Add(32*time.Minute), map[string]bool{"a": true, "c": true}, nil)
	if !got["a"].Since.Equal(now.Add(17 * time.Minute)) {
		t.Fatalf("new incident start = %v", got["a"].Since)
	}
}

func TestHostedPodHealthThreshold(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{{"", 15 * time.Minute}, {"bad", 15 * time.Minute}, {"0s", 15 * time.Minute}, {"3m", 3 * time.Minute}} {
		t.Setenv("HIVE_HOSTED_POD_NO_READY_THRESHOLD", tc.value)
		if got := hostedPodHealthThreshold(); got != tc.want {
			t.Errorf("%q: %v, want %v", tc.value, got, tc.want)
		}
	}
	if !strings.Contains(hostedPodDetail("FailedMount", "unavailable"), "unavailable") {
		t.Fatal("event detail omitted")
	}
}

func TestHostedPodHealthPersistenceAndEventError(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "state.json")
	tracker := newHostedPodHealthTracker(time.Minute)
	obs := hostedPodObservation{cluster: "c", namespace: "ns", node: "node", reason: "FailedMount: volume", podIdentity: "pod-uid", mounts: map[string]string{"node": "FailedMount: volume"}}
	tracker.update(now, map[string]bool{"a": true, "b": true}, map[string]hostedPodObservation{"a": obs, "b": obs})
	if err := tracker.save(path); err != nil {
		t.Fatal(err)
	}
	restored := newHostedPodHealthTracker(time.Minute)
	if err := restored.load(path); err != nil {
		t.Fatal(err)
	}
	unknown := hostedPodObservation{cluster: "c", namespace: "ns", podIdentity: "pod-uid", reason: "Pending", eventsUnknown: true}
	got := restored.update(now.Add(time.Minute), nil, map[string]hostedPodObservation{"a": unknown})
	if !got["a"].Since.Equal(now) || !got["a"].CSICorrelated || got["a"].Reason != "FailedMount: volume" {
		t.Fatalf("restored incident: %+v", got)
	}
	unknown.podIdentity = "new-pod"
	got = restored.update(now.Add(2*time.Minute), nil, map[string]hostedPodObservation{"a": unknown})
	if got["a"].CSICorrelated || got["a"].Reason != "Pending" {
		t.Fatalf("old pod event retained: %+v", got)
	}
}

func TestHeartbeatHealthyClearsPullOnlyIncident(t *testing.T) {
	now := time.Now()
	s := &HubServer{registry: Registry{Hives: []RegistryEntry{
		{ID: "fresh", Online: true, LastHeartbeat: now.Add(-time.Minute).Format(time.RFC3339)},
		{ID: "stale", Online: true, LastHeartbeat: now.Add(-time.Hour).Format(time.RFC3339)},
		{ID: "offline", Online: false, LastHeartbeat: now.Format(time.RFC3339)},
	}}}
	if !s.heartbeatHealthy("fresh", now) {
		t.Fatal("fresh online hive not healthy")
	}
	for _, id := range []string{"stale", "offline", "missing"} {
		if s.heartbeatHealthy(id, now) {
			t.Fatalf("%s reported healthy", id)
		}
	}
	tracker := newHostedPodHealthTracker(time.Minute)
	present := map[string]bool{"fresh": true}
	tracker.update(now, present, map[string]hostedPodObservation{"fresh": {cluster: "old", reason: "No hive pods"}})
	if got := tracker.update(now.Add(2*time.Minute), present, nil); len(got) != 1 {
		t.Fatalf("incident not raised: %v", got)
	}
	if got := tracker.update(now.Add(3*time.Minute), present, map[string]hostedPodObservation{"fresh": {ready: true}}); len(got) != 0 {
		t.Fatalf("incident not cleared: %v", got)
	}
}

// The vllm-d cluster is configured pull_only: the hub cannot run kubectl
// against its API server, but the hives are reachable over HTTPS and
// heartbeat every minute. The pod probe must fall back to that heartbeat and
// must never manufacture a red incident from "kubectl unreachable".
func TestHostedPodUnreachableClusterButHeartbeatServingNotRed(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()

	now := time.Now()
	const id = "hosted-available-vllmd-16"

	s := newHubServerForTest(t)
	s.clusters = map[string]ClusterConfig{"vllm-d": {ID: "vllm-d", PullOnly: true}}
	s.mu.Lock()
	s.registry.Hives = []RegistryEntry{{
		ID: id, ClusterID: "vllm-d", Online: true,
		LastHeartbeat: now.Add(-time.Minute).Format(time.RFC3339),
	}}
	s.mu.Unlock()

	if err := saveSaaSHive(&SaaSHive{ID: id, ClusterID: "vllm-d", Status: statusAvailable}); err != nil {
		t.Fatalf("save hive: %v", err)
	}

	tracker := newHostedPodHealthTracker(time.Minute)
	if got := tracker.poll(s, now); len(got) != 0 {
		t.Fatalf("pull-only cluster with a fresh heartbeat raised incidents: %+v", got)
	}
	// A second poll past the no-ready threshold must still be clean: the
	// heartbeat is the liveness evidence, not a probe we cannot run.
	if got := tracker.poll(s, now.Add(2*time.Minute)); len(got) != 0 {
		t.Fatalf("incident appeared after threshold despite a serving hive: %+v", got)
	}
}

// "Unreachable and no evidence" is UNKNOWN, never red: an absent observation
// is not proof of a dead pod, so the tracker records nothing and the hive's
// verdict resolves to unknown (grey/amber) rather than green or red.
func TestHostedPodUnreachableNoEvidenceIsUnknownNotRed(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tracker := newHostedPodHealthTracker(time.Minute)
	present := map[string]bool{"hosted-available-vllmd-17": true}

	if got := tracker.update(now, present, nil); len(got) != 0 {
		t.Fatalf("missing observation raised an incident: %+v", got)
	}
	if got := tracker.update(now.Add(time.Hour), present, nil); len(got) != 0 {
		t.Fatalf("missing observation fabricated a red incident after the threshold: %+v", got)
	}
	if len(tracker.states) != 0 {
		t.Fatalf("missing observation recorded state %+v — unknown must stay unknown", tracker.states)
	}

	// The registry-side verdict for the same no-evidence case is unknown.
	v := hiveHealthFor(RegistryEntry{ID: "hosted-available-vllmd-17", Online: false}, agentFleetRollup{}, GitHubAppHealth{}, 0, now)
	if v.State != HealthStateUnknown {
		t.Fatalf("no-evidence hive verdict = %q, want %q", v.State, HealthStateUnknown)
	}
}

// A genuinely failed pod (crash-looping, not ready) is still RED after the
// threshold — the fix must not blanket-green real problems.
func TestHostedPodGenuinelyFailedIsRed(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	const id = "hosted-available-vllmd-18"
	tracker := newHostedPodHealthTracker(time.Minute)
	present := map[string]bool{id: true}
	broken := hostedPodObservation{cluster: "vllm-d", namespace: "ns", reason: "CrashLoopBackOff"}

	if got := tracker.update(now, present, map[string]hostedPodObservation{id: broken}); len(got) != 0 {
		t.Fatalf("incident raised before threshold: %+v", got)
	}
	got := tracker.update(now.Add(2*time.Minute), present, nil)
	incident, ok := got[id]
	if !ok {
		t.Fatalf("genuinely failed pod produced no incident: %+v", got)
	}
	v := hostedPodVerdict(incident, true, 0, 2)
	if v.State != HealthStateRed {
		t.Fatalf("failed pod verdict = %q, want %q", v.State, HealthStateRed)
	}
}
