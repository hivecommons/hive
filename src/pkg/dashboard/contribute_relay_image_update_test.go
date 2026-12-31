package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// hivecommons/hive#26601: opt-in auto-update for container-mode relays.
//
// A container relay runs from the contributor image, so the relay's own
// auto-update (of a git checkout) has nothing to update there. With
// HIVE_RELAY_AUTO_UPDATE on, the launcher watches the image instead
// (bin/relay-image-update.sh): on a newer image it asks the relay to drain,
// and when the relay is drained and idle it stops the container and starts
// itself again. These tests run the real library against a fake container
// runtime, and the real restart block from the Justfile against a fake `just`.

const relayImageUpdateLib = "../../../bin/relay-image-update.sh"

// relayImageUpdateFakeRuntime logs every call and answers the two image
// questions the library asks from the environment.
const relayImageUpdateFakeRuntime = `#!/usr/bin/env bash
echo "$*" >> "$FAKE_RUNTIME_LOG"
case "$1" in
  image) echo "$FAKE_LATEST_IMAGE" ;;
  inspect) echo "$FAKE_RUNNING_IMAGE" ;;
esac
exit 0
`

type relayImageUpdateRig struct {
	t                                 *testing.T
	dir, lib, status, control, marker string
}

func newRelayImageUpdateRig(t *testing.T) *relayImageUpdateRig {
	t.Helper()
	lib, err := filepath.Abs(relayImageUpdateLib)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(relayImageUpdateFakeRuntime), 0o755); err != nil {
		t.Fatal(err)
	}
	return &relayImageUpdateRig{t: t, dir: dir, lib: lib,
		status:  filepath.Join(dir, "relay-status.json"),
		control: filepath.Join(dir, "relay-control.json"),
		marker:  filepath.Join(dir, "restart-marker")}
}

func (r *relayImageUpdateRig) write(path, body string) {
	r.t.Helper()
	if err := os.WriteFile(path, []byte(body+"\n"), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *relayImageUpdateRig) read(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// pass runs relay_image_update_once once. latest is the image the tag points
// at after the pull; the container always runs "sha256:old".
func (r *relayImageUpdateRig) pass(latest string) string {
	r.t.Helper()
	script := `source "$1" || exit 90
relay_image_update_once docker ghcr.io/example/hive-contributor:test hive-contributor-test "$2" "$3" "$4"`
	cmd := exec.Command("bash", "-c", script, "pass", r.lib, r.status, r.control, r.marker)
	cmd.Env = append(os.Environ(),
		"PATH="+r.dir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"FAKE_RUNTIME_LOG="+filepath.Join(r.dir, "runtime.log"),
		"FAKE_LATEST_IMAGE="+latest, "FAKE_RUNNING_IMAGE=sha256:old")
	out, err := cmd.Output()
	if err != nil {
		r.t.Fatalf("relay_image_update_once: %v\n%s", err, out)
	}
	return string(out)
}

// calls lists the runtime calls made so far that start with verb.
func (r *relayImageUpdateRig) calls(verb string) []string {
	var found []string
	for _, line := range strings.Split(r.read(filepath.Join(r.dir, "runtime.log")), "\n") {
		if strings.HasPrefix(line, verb+" ") {
			found = append(found, line)
		}
	}
	return found
}

const (
	relayImageUpdateWorking     = `{"pid":95,"started_at":"2026-12-23T17:59:42.784Z","drain":false,"current_task":{"task_id":"t1"},"tasks":[]}`
	relayImageUpdateDrained     = `{"pid":95,"started_at":"2026-12-23T17:59:42.784Z","drain":true,"current_task":null,"tasks":[]}`
	relayImageUpdateDrainedBusy = `{"pid":95,"started_at":"2026-12-23T17:59:42.784Z","drain":true,"current_task":{"task_id":"t1"},"tasks":[]}`
)

func TestRelayImageUpdateLeavesACurrentRelayAlone(t *testing.T) {
	r := newRelayImageUpdateRig(t)
	r.write(r.status, relayImageUpdateWorking)
	out := r.pass("sha256:old")
	if got := r.read(r.control); got != "" {
		t.Errorf("control file for a relay on the current image: got %q, want none", got)
	}
	if len(r.calls("stop")) != 0 || out != "" {
		t.Errorf("a relay on the current image was touched: stop calls %v, output %q", r.calls("stop"), out)
	}
	if len(r.calls("pull")) != 1 {
		t.Errorf("pull calls for one pass: got %v, want exactly one", r.calls("pull"))
	}
}

func TestRelayImageUpdateDrainsARelayOnAnOlderImage(t *testing.T) {
	r := newRelayImageUpdateRig(t)
	r.write(r.status, relayImageUpdateWorking)
	out := r.pass("sha256:new")
	control := r.read(r.control)
	if strings.Contains(control, "update_restart") {
		t.Fatalf("a pending drain is not an update stop: %s", control)
	}
	for _, want := range []string{
		`"schema":"hive.relay.control/v1"`, `"directive":"drain"`, `"pid":95`,
		`"started_at":"2026-12-23T17:59:42.784Z"`, `"requested_by":"launcher-auto-update"`,
	} {
		if !strings.Contains(control, want) {
			t.Errorf("drain request for a relay on an older image: got %q, want it to contain %s", control, want)
		}
	}
	if !strings.Contains(out, "Auto-update: a newer contributor image is ready") {
		t.Errorf("output when the drain is requested: got %q", out)
	}
	if info, err := os.Stat(r.control); err == nil && info.Mode().Perm() != 0o600 {
		t.Errorf("control file mode: got %o, want 600", info.Mode().Perm())
	}
	if len(r.calls("stop")) != 0 || r.read(r.marker) != "" || relayImageUpdatePathExists(r.marker) {
		t.Errorf("a relay with a task in flight was stopped: stop calls %v", r.calls("stop"))
	}
}

func TestRelayImageUpdateRestartsADrainedIdleRelay(t *testing.T) {
	r := newRelayImageUpdateRig(t)
	r.write(r.status, relayImageUpdateWorking)
	r.pass("sha256:new")
	r.write(r.status, relayImageUpdateDrainedBusy)
	r.pass("sha256:new")
	if got := r.calls("stop"); len(got) != 0 || relayImageUpdatePathExists(r.marker) {
		t.Fatalf("the relay was stopped while its task was still running: stop calls %v", got)
	}
	r.write(r.status, relayImageUpdateDrained)
	out := r.pass("sha256:new")
	if got := strings.Join(r.calls("stop"), "|"); got != "stop hive-contributor-test" {
		t.Errorf("runtime stop calls for a drained idle relay on an older image: got %q, want %q", got, "stop hive-contributor-test")
	}
	if !relayImageUpdatePathExists(r.marker) {
		t.Errorf("restart marker for a drained idle relay on an older image: missing")
	}
	if control := r.read(r.control); !strings.Contains(control, `"update_restart":true`) {
		t.Errorf("the relay cannot identify the update stop: %s", control)
	}
	if !strings.Contains(out, "stopping the container to restart on the new image") {
		t.Errorf("output when the container is stopped: got %q", out)
	}
	if got := len(r.calls("pull")); got != 2 {
		t.Errorf("pull calls: got %d, want 2 (one before the drain request, one re-check before the stop, none while the task runs)", got)
	}
}

// TestRelayImageUpdateIgnoresAForgedRequestOnTheCurrentImage: the status and
// control files are writable from inside the container, so a forged
// launcher-auto-update drain request plus a drained, idle status must not
// stop the container when the image is not newer.
func TestRelayImageUpdateIgnoresAForgedRequestOnTheCurrentImage(t *testing.T) {
	r := newRelayImageUpdateRig(t)
	r.write(r.status, relayImageUpdateDrained)
	r.write(r.control, `{"schema":"hive.relay.control/v1","directive":"drain","pid":95,"started_at":"2026-12-23T17:59:42.784Z","requested_by":"launcher-auto-update"}`)
	out := r.pass("sha256:old")
	if got := r.calls("stop"); len(got) != 0 || relayImageUpdatePathExists(r.marker) {
		t.Errorf("a forged request on the current image stopped the container: stop calls %v, output %q", got, out)
	}
	if len(r.calls("pull")) != 1 {
		t.Errorf("pull calls for a forged request: got %v, want the image checked once", r.calls("pull"))
	}
}

func TestRelayImageUpdateLeavesAnOperatorHoldAlone(t *testing.T) {
	r := newRelayImageUpdateRig(t)
	operator := `{"schema":"hive.relay.control/v1","directive":"drain","pid":95,"started_at":"2026-12-23T17:59:42.784Z","requested_at":"2026-12-23T18:00:00Z"}`
	r.write(r.control, operator)
	r.write(r.status, relayImageUpdateDrained)
	out := r.pass("sha256:new")
	if got := r.read(r.control); got != operator {
		t.Errorf("an operator's drain request was replaced: got %q", got)
	}
	if len(r.calls("stop")) != 0 || relayImageUpdatePathExists(r.marker) || out != "" {
		t.Errorf("a relay an operator drained was restarted: stop calls %v, output %q", r.calls("stop"), out)
	}
}

func TestRelayImageUpdateIgnoresARequestForAnEarlierRun(t *testing.T) {
	r := newRelayImageUpdateRig(t)
	r.write(r.control, `{"schema":"hive.relay.control/v1","directive":"drain","pid":95,"started_at":"2026-12-22T00:00:00.000Z","requested_at":"x","requested_by":"launcher-auto-update"}`)
	r.write(r.status, relayImageUpdateDrained)
	r.pass("sha256:old")
	if len(r.calls("stop")) != 0 || relayImageUpdatePathExists(r.marker) {
		t.Errorf("a request left for an earlier run stopped this run: stop calls %v", r.calls("stop"))
	}
}

func relayImageUpdatePathExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// relayImageUpdateRestartBlock returns contribute-hive's auto-update restart
// block from the Justfile.
func relayImageUpdateRestartBlock(t *testing.T) string {
	t.Helper()
	src := justfileSource(t)
	start := strings.Index(src, "# Auto-update restart (#26601)")
	if start < 0 {
		t.Fatal("contribute-hive auto-update restart block not found in the Justfile")
	}
	end := strings.Index(src[start:], `FINAL_EXIT=$("$RUNTIME" inspect`)
	if end < 0 {
		t.Fatal("end of the auto-update restart block not found in the Justfile")
	}
	return src[start : start+end]
}

// runRelayImageUpdateRestart runs the restart block with a fake `just` and
// returns what the operator sees followed by what the fake `just` recorded.
func runRelayImageUpdateRestart(t *testing.T, withMarker bool) string {
	t.Helper()
	dir := t.TempDir()
	block := relayImageUpdateRestartBlock(t)
	for old, repl := range map[string]string{
		"{{justfile_directory()}}": dir, "{{just_executable()}}": "just", "{{justfile()}}": "Justfile",
		"{{backend}}": "claude", "{{mode}}": "docker",
	} {
		block = strings.ReplaceAll(block, old, repl)
	}
	if strings.Contains(block, "{{") {
		t.Fatalf("unhandled just interpolation in the auto-update restart block: %s", block)
	}
	fake := "#!/usr/bin/env bash\necho \"just $* skip=${HIVE_SKIP_VERSION_CHECK:-} update=${HIVE_RELAY_IMAGE_UPDATE_RESTART:-}\"\n"
	if err := os.WriteFile(filepath.Join(dir, "just"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "restart-marker")
	if withMarker {
		if err := os.WriteFile(marker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := "set -euo pipefail\nIMAGE_UPDATE_MARKER='" + marker + "'\n" +
		"cleanup_container() { echo cleanup; }\n" + block + "echo reached-the-end\n"
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("auto-update restart block: %v\n%s", err, out)
	}
	return string(out)
}

func TestContributeHiveRestartsAfterAnImageUpdate(t *testing.T) {
	out := runRelayImageUpdateRestart(t, true)
	cleanup := strings.Index(out, "cleanup\n")
	relaunch := strings.Index(out, "just --justfile Justfile contribute-hive claude docker skip=true update=1")
	if cleanup < 0 || relaunch < 0 || cleanup > relaunch {
		t.Errorf("restart after an image update: got %q, want the cleanup and then the launcher started again with the version check skipped", out)
	}
	if strings.Contains(out, "reached-the-end") {
		t.Errorf("the launcher carried on after starting itself again: %q", out)
	}
}

func TestContributeHiveDoesNotRestartWithoutAnImageUpdate(t *testing.T) {
	out := runRelayImageUpdateRestart(t, false)
	if strings.TrimSpace(out) != "reached-the-end" {
		t.Errorf("a stop that was not an image update: got %q, want the launcher to carry on to its normal exit", out)
	}
}

// The watcher is started only on the opt-in switch and is stopped with the
// container: a watcher that outlives its launcher would stop the next relay
// started under the same container name.
func TestContributeHiveStartsAndStopsTheImageUpdateWatcher(t *testing.T) {
	src := justfileSource(t)
	for _, want := range []string{
		`case "$(printf '%s' "${HIVE_RELAY_AUTO_UPDATE:-}" | tr '[:upper:]' '[:lower:]')" in`,
		`source "{{justfile_directory()}}/bin/relay-image-update.sh"`,
		`relay_image_update_watch "$RUNTIME" "{{hive_image}}" "${CONTAINER_NAME}"`,
		`kill "${IMAGE_UPDATE_PID}" 2>/dev/null || true`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("contribute-hive does not contain %s", want)
		}
	}
	// The recipe runs under `set -u` and cleanup_container reads
	// IMAGE_UPDATE_PID on every exit path, while it is assigned only in the
	// opt-in block: without an initializer here every launch with
	// auto-update off died on an unbound variable in the cleanup trap.
	for _, want := range []string{`IMAGE_UPDATE_MARKER=""`, `IMAGE_UPDATE_PID=""`} {
		if !strings.Contains(src, want) {
			t.Errorf("contribute-hive does not initialize %s before cleanup_container reads it", want)
		}
	}
	// The initializer must come before the function that reads it.
	init := strings.Index(src, `IMAGE_UPDATE_PID=""`)
	read := strings.Index(src, `kill "${IMAGE_UPDATE_PID}"`)
	if init < 0 || read < 0 || init > read {
		t.Errorf("IMAGE_UPDATE_PID is not initialized before cleanup_container reads it")
	}
	lib, err := os.ReadFile(relayImageUpdateLib)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(lib), `kill -0 "$launcher" 2>/dev/null || return 0`) {
		t.Error("relay_image_update_watch must return when its launcher is gone")
	}
}
