package podlint

import (
	"strings"
	"testing"
)

func job(pod map[string]any) map[string]any {
	return map[string]any{
		"apiVersion": "batch/v1",
		"kind":       "Job",
		"spec":       map[string]any{"template": map[string]any{"spec": pod}},
	}
}

func rules(vs []Violation) []string {
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		out = append(out, v.Rule)
	}
	return out
}

func TestCleanJobHasNoViolations(t *testing.T) {
	// Typed nested maps, as kubejob builds them: Check normalizes them.
	pod := map[string]any{
		"volumes": []map[string]any{
			{"name": "workspace", "persistentVolumeClaim": map[string]string{"claimName": "hive-data"}},
			{"name": "relays", "emptyDir": map[string]string{"sizeLimit": "64Mi"}},
		},
		"initContainers": []map[string]any{{
			"name":         "relays",
			"resources":    map[string]any{"limits": map[string]string{"cpu": "100m", "memory": "64Mi", "hugepages-2Mi": "0"}},
			"volumeMounts": []map[string]any{{"name": "relays", "mountPath": "/relays"}},
		}},
		"containers": []map[string]any{{
			"name":      "agent",
			"resources": map[string]any{"limits": map[string]string{"nvidia.com/gpu": "1"}},
			"volumeMounts": []map[string]any{
				{"name": "workspace", "mountPath": "/workspace", "subPath": "deps"},
				{"name": "workspace", "mountPath": "/data/cache/sandbox-venvs", "subPath": "cache/sandbox-venvs"},
				{"name": "relays", "mountPath": "/relays", "readOnly": true},
			},
		}},
	}
	if vs := Check(job(pod)); len(vs) != 0 {
		t.Fatalf("Check = %v, want none", vs)
	}
}

func TestClaimAsTwoVolumes(t *testing.T) {
	// The #22922 venv-cache shape: the workspace claim again as its own volume.
	pod := map[string]any{
		"volumes": []any{
			map[string]any{"name": "workspace", "persistentVolumeClaim": map[string]any{"claimName": "hive-data"}},
			map[string]any{"name": "hive-venv-cache", "persistentVolumeClaim": map[string]any{"claimName": "hive-data"}},
			map[string]any{"name": "other", "persistentVolumeClaim": map[string]any{"claimName": "other"}},
		},
		"containers": []any{map[string]any{"name": "agent"}},
	}
	vs := Check(job(pod))
	if len(vs) != 1 || vs[0].Rule != RuleOneVolumePerClaim {
		t.Fatalf("Check = %v, want one %s", vs, RuleOneVolumePerClaim)
	}
	if vs[0].Path != "spec.template.spec.volumes" || !strings.Contains(vs[0].Detail, `"hive-venv-cache"`) {
		t.Errorf("violation = %s", vs[0])
	}
}

func TestDuplicateMountPathWithinAContainer(t *testing.T) {
	pod := map[string]any{
		"volumes": []any{
			map[string]any{"name": "a", "emptyDir": map[string]any{}},
			map[string]any{"name": "b", "emptyDir": map[string]any{}},
		},
		"containers": []any{map[string]any{
			"name": "agent",
			"volumeMounts": []any{
				map[string]any{"name": "a", "mountPath": "/cache"},
				map[string]any{"name": "b", "mountPath": "/cache/"},
			},
		}},
		// The same path in two different containers is fine.
		"initContainers": []any{map[string]any{
			"name":         "init",
			"volumeMounts": []any{map[string]any{"name": "a", "mountPath": "/cache"}},
		}},
	}
	vs := Check(job(pod))
	if len(vs) != 1 || vs[0].Rule != RuleUniqueMountPath || vs[0].Path != "spec.template.spec.containers[0].volumeMounts" {
		t.Fatalf("Check = %v, want one %s on containers[0]", vs, RuleUniqueMountPath)
	}
}

func TestInitContainerDeviceRequest(t *testing.T) {
	pod := map[string]any{
		"initContainers": []any{map[string]any{
			"name": "init",
			"resources": map[string]any{
				"limits":   map[string]any{"cpu": "1", "nvidia.com/gpu": "1"},
				"requests": map[string]any{"ibm.com/spyre_vf": "1", "memory": "1Gi"},
			},
		}},
		"containers": []any{map[string]any{
			"name":      "agent",
			"resources": map[string]any{"limits": map[string]any{"nvidia.com/gpu": "1"}},
		}},
	}
	vs := Check(job(pod))
	if got := strings.Join(rules(vs), ","); got != RuleInitNoDevices+","+RuleInitNoDevices {
		t.Fatalf("Check = %v, want two %s", vs, RuleInitNoDevices)
	}
}

func TestFindsPodSpecInEachKind(t *testing.T) {
	bad := map[string]any{
		"volumes": []any{
			map[string]any{"name": "a", "persistentVolumeClaim": map[string]any{"claimName": "c"}},
			map[string]any{"name": "b", "persistentVolumeClaim": map[string]any{"claimName": "c"}},
		},
		"containers": []any{map[string]any{"name": "x"}},
	}
	for name, tc := range map[string]struct {
		manifest any
		path     string
	}{
		"pod":        {map[string]any{"kind": "Pod", "spec": bad}, "spec.volumes"},
		"deployment": {map[string]any{"kind": "Deployment", "spec": map[string]any{"template": map[string]any{"spec": bad}}}, "spec.template.spec.volumes"},
		"cronjob": {map[string]any{"kind": "CronJob", "spec": map[string]any{"jobTemplate": map[string]any{"spec": map[string]any{
			"template": map[string]any{"spec": bad}}}}}, "spec.jobTemplate.spec.template.spec.volumes"},
		"bare pod spec": {bad, "spec.volumes"},
	} {
		vs := Check(tc.manifest)
		if len(vs) != 1 || vs[0].Path != tc.path {
			t.Errorf("%s: Check = %v, want one violation at %s", name, vs, tc.path)
		}
	}
}

func TestNoPodSpecNoViolations(t *testing.T) {
	for _, m := range []any{
		nil,
		map[string]any{"kind": "NetworkPolicy", "spec": map[string]any{}},
		map[string]any{"kind": "Secret"},
		func() {}, // does not marshal
	} {
		if vs := Check(m); len(vs) != 0 {
			t.Errorf("Check(%T) = %v, want none", m, vs)
		}
	}
}
