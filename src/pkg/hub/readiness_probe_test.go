package hub

import "testing"

// readinessProbePath is the endpoint the hosted template's readinessProbe must
// target. Keep in sync with pkg/dashboard.ReadinessPath.
const readinessProbePath = "/api/readyz"

// renderedHiveProbe returns the hive container's probe map by name.
func renderedHiveProbe(t *testing.T, name string) map[string]any {
	t.Helper()
	manifest := renderProvisionManifest(t, true, true)
	deploy := manifestObject(t, manifest, "Deployment", "hive")
	spec := manifestMap(t, deploy["spec"], "Deployment spec")
	tmpl := manifestMap(t, spec["template"], "pod template")
	podSpec := manifestMap(t, tmpl["spec"], "pod spec")
	containers, ok := podSpec["containers"].([]any)
	if !ok || len(containers) == 0 {
		t.Fatalf("pod spec containers = %T, want a non-empty list", podSpec["containers"])
	}
	for _, c := range containers {
		container := manifestMap(t, c, "container")
		if container["name"] != "hive" {
			continue
		}
		return manifestMap(t, container[name], "hive "+name)
	}
	t.Fatalf("rendered Deployment has no container named hive")
	return nil
}

func probePath(t *testing.T, probe map[string]any) string {
	t.Helper()
	httpGet := manifestMap(t, probe["httpGet"], "probe httpGet")
	path, ok := httpGet["path"].(string)
	if !ok {
		t.Fatalf("probe httpGet.path = %v (%T), want a string", httpGet["path"], httpGet["path"])
	}
	return path
}

// TestHostedReadinessProbeTargetsReadyz is the hosted-spoke regression guard.
// Readiness must gate on serving (/api/readyz), not on /api/health, which
// answers mid-boot. The startup probe stays on /api/health so it can pass
// during boot, and liveness stays on /api/livez.
func TestHostedReadinessProbeTargetsReadyz(t *testing.T) {
	if got := probePath(t, renderedHiveProbe(t, "readinessProbe")); got != readinessProbePath {
		t.Errorf("hosted readinessProbe path = %q, want %q", got, readinessProbePath)
	}
	if got := probePath(t, renderedHiveProbe(t, "startupProbe")); got != "/api/health" {
		t.Errorf("hosted startupProbe path = %q, want /api/health", got)
	}
	if got := probePath(t, renderedHiveProbe(t, "livenessProbe")); got != "/api/livez" {
		t.Errorf("hosted livenessProbe path = %q, want /api/livez", got)
	}
}

// TestHostedRolloutStrategyIsZeroDowntime pins the strategy the early-Ready bug
// depends on: the old pod may only be retired after the surge pod is Ready.
func TestHostedRolloutStrategyIsZeroDowntime(t *testing.T) {
	manifest := renderProvisionManifest(t, true, true)
	deploy := manifestObject(t, manifest, "Deployment", "hive")
	spec := manifestMap(t, deploy["spec"], "Deployment spec")
	strategy := manifestMap(t, spec["strategy"], "Deployment strategy")
	if strategy["type"] != "RollingUpdate" {
		t.Fatalf("strategy.type = %v, want RollingUpdate", strategy["type"])
	}
	rolling := manifestMap(t, strategy["rollingUpdate"], "strategy.rollingUpdate")
	if got, ok := rolling["maxSurge"].(int); !ok || got != rolloutMaxSurge {
		t.Errorf("maxSurge = %v, want %d", rolling["maxSurge"], rolloutMaxSurge)
	}
	if got, ok := rolling["maxUnavailable"].(int); !ok || got != rolloutMaxUnavailable {
		t.Errorf("maxUnavailable = %v, want %d", rolling["maxUnavailable"], rolloutMaxUnavailable)
	}
	if replicas, ok := spec["replicas"].(int); !ok || replicas != 1 {
		t.Errorf("replicas = %v, want 1", spec["replicas"])
	}
}
