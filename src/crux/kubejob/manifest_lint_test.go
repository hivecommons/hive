package kubejob

import (
	"testing"

	"github.com/hivecommons/hive/crux/podlint"
)

// TestJobManifestsKeepPodSpecInvariants renders the kick Job across the
// option shapes that add volumes, mounts and init containers, and lints each
// one: a test asserting a new volume exists encodes the change, not its
// safety (hivecommons/hive#22928). The fake API lints every Job a Run test
// creates as well; this covers shapes no Run test reaches.
func TestJobManifestsKeepPodSpecInvariants(t *testing.T) {
	venvCache := VolumeMount{Name: "hive-venv-cache", Claim: "hive-data", MountPath: "/data/cache/sandbox-venvs", SubPath: "cache/sandbox-venvs"}
	compile := VolumeMount{Name: "compile-cache", Claim: "compile-cache", MountPath: "/cache", ReadOnly: true}
	devices := Resources{
		Limits:   map[string]string{"nvidia.com/gpu": "1", "memory": "8Gi"},
		Requests: map[string]string{"ibm.com/spyre_vf": "1", "cpu": "2"},
	}
	for name, tc := range map[string]struct {
		opts   Options
		relays *relayPlan
	}{
		"plain":                         {opts: Options{WorkspaceClaim: "hive-data"}},
		"venv cache on workspace claim": {opts: Options{WorkspaceClaim: "hive-data", ExtraVolumes: []VolumeMount{venvCache}}},
		"claim repeated by extras": {opts: Options{WorkspaceClaim: "hive-data", ExtraVolumes: []VolumeMount{
			venvCache, compile, {Claim: "compile-cache", MountPath: "/also-cache"}, {Claim: "hive-data", MountPath: "/data/models", SubPath: "models"},
		}}},
		"devices with relays": {opts: Options{WorkspaceClaim: "hive-data", Resources: devices, ExtraVolumes: []VolumeMount{venvCache}}, relays: &relayPlan{image: "hive:test"}},
		"relays":              {opts: Options{WorkspaceClaim: "hive-data"}, relays: &relayPlan{image: "hive:test"}},
	} {
		l := &Launcher{Options: tc.opts}
		m := l.jobManifest("hive", "hive-kick-x", "deps", agentSpec(), tc.relays)
		for _, v := range podlint.Check(m) {
			t.Errorf("%s: %s", name, v)
		}
	}
}
