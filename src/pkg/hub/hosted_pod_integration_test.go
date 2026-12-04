package hub

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHostedPodIncidentRedactedForNonAdmin(t *testing.T) {
	incident := hostedPodIncident{Reason: "FailedMount /mnt/pvc-1", Node: "worker-1", Since: time.Now(), CSICorrelated: true}
	body, _ := json.Marshal(MyHiveEntry{HostedPodIncident: hostedPodView(incident, false), HealthVerdict: hostedPodVerdict(incident, false, 0, 1)})
	for _, leak := range []string{"FailedMount", "worker-1", "pvc-1", "other hives", "csiCorrelated"} {
		if strings.Contains(string(body), leak) {
			t.Fatalf("non-admin payload leaks %q: %s", leak, body)
		}
	}
}

func TestHostedPodIncidentVerdictAndAlert(t *testing.T) {
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	incident := hostedPodIncident{Reason: "FailedMount", Node: "worker-1", Since: since, CSICorrelated: true}
	verdict := hostedPodVerdict(incident, true, 3, 4)
	if verdict.State != HealthStateRed || !strings.Contains(verdict.Reason, "FailedMount") || !strings.Contains(verdict.Reason, "worker-1") || !strings.Contains(verdict.Reason, "other hives") {
		t.Fatalf("verdict = %+v", verdict)
	}
	entry := MyHiveEntry{RegistryEntry: RegistryEntry{ID: "hosted-a", Online: false}, HostedPodIncident: hostedPodView(incident, true), HealthVerdict: verdict}
	body, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"hostedPodIncident"`) || !strings.Contains(string(body), `"csiCorrelated":true`) {
		t.Fatalf("incident missing from JSON: %s", body)
	}
	state := newAlertState()
	summary := evaluateAlerts(state, []alertHive{alertHiveFromEntry(entry)}, nil, since.Add(time.Hour))
	found := false
	for _, alert := range summary.Alerts {
		if alert.Type == AlertTypeHostedPodNotReady {
			found = alert.Severity == AlertSeverityCritical && strings.Contains(alert.Reason, "worker-1")
		}
	}
	if !found {
		t.Fatalf("missing critical hosted pod alert: %+v", summary.Alerts)
	}
}

func TestHostedPodIncidentNotifiesOnceUntilRecovery(t *testing.T) {
	withTempAlertStatePath(t)
	var mu sync.Mutex
	fail := true
	var messages []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		messages = append(messages, string(body))
		if fail {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	recorded := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), messages...)
	}
	defer server.Close()
	t.Setenv("HIVE_NTFY_SERVER", server.URL)
	t.Setenv("HIVE_NTFY_TOPIC", "alerts")
	s := &HubServer{logger: slog.New(slog.NewTextHandler(io.Discard, nil)), alerts: newAlertState()}
	incident := hostedPodIncident{HiveID: "hosted-a", ClusterID: "cluster-a", Namespace: "ns-a", Node: "node-a", Reason: "FailedMount", Since: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	s.updateHostedPodIncidents(map[string]hostedPodIncident{"hosted-a": incident})
	mu.Lock()
	fail = false
	mu.Unlock()
	s.updateHostedPodIncidents(map[string]hostedPodIncident{"hosted-a": incident})
	incident.CSICorrelated = true
	s.updateHostedPodIncidents(map[string]hostedPodIncident{"hosted-a": incident})
	if got := recorded(); len(got) != 2 || !strings.Contains(got[1], "hosted-a") || !strings.Contains(got[1], "node-a") {
		t.Fatalf("messages after failure, retry and repeated observation = %v", got)
	}
	restarted := &HubServer{logger: s.logger, alerts: newAlertState()}
	restarted.loadAlertState()
	restarted.updateHostedPodIncidents(map[string]hostedPodIncident{"hosted-a": incident})
	if got := recorded(); len(got) != 2 {
		t.Fatalf("restart repeated a delivered notification: %v", got)
	}
	s = restarted
	s.updateHostedPodIncidents(nil)
	incident.Since = incident.Since.Add(time.Hour)
	s.updateHostedPodIncidents(map[string]hostedPodIncident{"hosted-a": incident})
	if got := recorded(); len(got) != 3 {
		t.Fatalf("messages after recovery and recurrence = %v", got)
	}
}
