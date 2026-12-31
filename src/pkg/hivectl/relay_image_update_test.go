package hivectl

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// relayImageUpdateTest rigs one watcher over a fake runtime: latestID is what
// `image inspect` answers, runningID what the container's `inspect` answers,
// and stopped records a `stop` call.
type relayImageUpdateTest struct {
	updater   *relayImageUpdater
	plan      *relayLaunchPlan
	store     *ProfileStore
	stderr    *bytes.Buffer
	mu        sync.Mutex
	latestID  string
	runningID string
	pullErr   error
	stopped   bool
}

func newRelayImageUpdateTest(t *testing.T) *relayImageUpdateTest {
	t.Helper()
	store := NewProfileStore(t.TempDir())
	h := &relayImageUpdateTest{
		store:     store,
		stderr:    &bytes.Buffer{},
		latestID:  "sha256:newimage",
		runningID: "sha256:oldimage",
	}
	h.plan = &relayLaunchPlan{
		cfg:     RelayLaunchConfig{Instance: store},
		env:     &relayLaunchEnv{values: map[string]string{}, unsetKeys: map[string]bool{}},
		stderr:  h.stderr,
		runtime: "podman",
		image:   "hive-contributor:test",
	}
	h.updater = &relayImageUpdater{
		plan: h.plan, runtime: "podman", image: "hive-contributor:test",
		container: "hive-contributor-acme", instance: store,
	}
	prev := relayRuntimeRunCommand
	relayRuntimeRunCommand = func(_ context.Context, _ []string, stdout, _ io.Writer, argv ...string) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		switch {
		case len(argv) > 1 && argv[1] == "pull":
			return h.pullErr
		case len(argv) > 4 && argv[1] == "image" && argv[4] == "{{.Id}}":
			_, _ = stdout.Write([]byte(h.latestID))
		case len(argv) > 3 && argv[1] == "inspect" && argv[3] == "{{.Image}}":
			_, _ = stdout.Write([]byte(h.runningID))
		case len(argv) > 1 && argv[1] == "stop":
			h.stopped = true
		}
		return nil
	}
	t.Cleanup(func() { relayRuntimeRunCommand = prev })
	return h
}

// status writes the relay's status file the way the relay does.
func (h *relayImageUpdateTest) status(pid int, startedAt string, drain bool) {
	_ = os.WriteFile(filepath.Join(h.store.dir, "relay-status.json"),
		[]byte(fmt.Sprintf(`{"pid":%d,"started_at":%q,"drain":%t,"current_task":null,"tasks":[]}`, pid, startedAt, drain)), 0o600)
}

func (h *relayImageUpdateTest) control() (relayControlFile, error) {
	return readRelayControl(filepath.Join(h.store.dir, relayControlFileName))
}

func (h *relayImageUpdateTest) wasStopped() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.stopped
}

const imageUpdateTestRun = "2026-12-29T01:00:00Z"

// A newer image makes the watcher write its own drain request, naming the
// relay run the status describes, and stop nothing while a task runs.
func TestRelayImageUpdateOnceRequestsTheDrain(t *testing.T) {
	h := newRelayImageUpdateTest(t)
	h.status(4242, imageUpdateTestRun, false)

	h.updater.once(context.Background())

	control, err := h.control()
	if err != nil {
		t.Fatalf("no drain request was written: %v", err)
	}
	want := relayControlFile{
		Schema: RelayControlSchemaV1, Directive: relayDirectiveDrain,
		PID: 4242, StartedAt: imageUpdateTestRun,
		RequestedBy: relayImageUpdateRequestedBy,
	}
	control.RequestedAt = ""
	if control != want {
		t.Fatalf("drain request = %+v, want %+v", control, want)
	}
	if h.wasStopped() {
		t.Error("the watcher stopped the container while the relay held a task")
	}
	if h.plan.imageUpdateRestart.Load() {
		t.Error("the watcher flagged a restart before the relay was drained")
	}
	if !strings.Contains(h.stderr.String(), "a newer contributor image is ready") {
		t.Errorf("the launch log does not say the drain was asked for:\n%s", h.stderr.String())
	}
}

// Once the relay honours the drain and holds no task, the watcher flags the
// restart and stops the container. This pass goes through the ownRequest() branch,
// so it pulls and re-checks the image before the stop — the
// re-check-before-restart defence: the container-writable status and control
// files alone never cause a restart.
func TestRelayImageUpdateOnceStopsTheDrainedRelay(t *testing.T) {
	h := newRelayImageUpdateTest(t)
	h.status(4242, imageUpdateTestRun, false)
	h.updater.once(context.Background())
	h.status(4242, imageUpdateTestRun, true)

	h.updater.once(context.Background())

	if !h.plan.imageUpdateRestart.Load() {
		t.Error("the watcher did not flag the restart of a drained, idle relay")
	}
	if !h.wasStopped() {
		t.Error("the watcher did not stop the drained relay's container")
	}
	if !strings.Contains(h.stderr.String(), "stopping the container") {
		t.Errorf("the launch log does not say the container was stopped:\n%s", h.stderr.String())
	}
}

// When the newer image is gone again before the restart, the watcher
// withdraws its own drain request and the relay takes work again.
func TestRelayImageUpdateOnceWithdrawsWhenTheImageIsNotNewer(t *testing.T) {
	h := newRelayImageUpdateTest(t)
	h.status(4242, imageUpdateTestRun, false)
	h.updater.once(context.Background())
	h.status(4242, imageUpdateTestRun, true)
	h.mu.Lock()
	h.latestID = h.runningID
	h.mu.Unlock()

	h.updater.once(context.Background())

	if _, err := h.control(); !os.IsNotExist(err) {
		t.Fatalf("the drain request was not withdrawn (err %v)", err)
	}
	if h.plan.imageUpdateRestart.Load() || h.wasStopped() {
		t.Error("the watcher restarted the relay although the image is no longer newer")
	}
	if !strings.Contains(h.stderr.String(), "the drain request is withdrawn") {
		t.Errorf("the launch log does not say the request was withdrawn:\n%s", h.stderr.String())
	}
}

// An operator's drain is never replaced, never withdrawn and never turned
// into a restart.
func TestRelayImageUpdateOnceLeavesAnOperatorsDrainAlone(t *testing.T) {
	h := newRelayImageUpdateTest(t)
	h.status(4242, imageUpdateTestRun, true)
	operators := relayControlFile{
		Schema: RelayControlSchemaV1, Directive: relayDirectiveDrain,
		PID: 4242, StartedAt: imageUpdateTestRun, RequestedAt: "2026-12-29T01:01:00Z",
	}
	if err := writeRelayControl(filepath.Join(h.store.dir, relayControlFileName), operators); err != nil {
		t.Fatal(err)
	}

	h.updater.once(context.Background())
	h.updater.once(context.Background())

	control, err := h.control()
	if err != nil {
		t.Fatalf("the operator's drain request was removed: %v", err)
	}
	if control != operators {
		t.Fatalf("the operator's drain request was changed to %+v", control)
	}
	if h.plan.imageUpdateRestart.Load() || h.wasStopped() {
		t.Error("the watcher turned an operator's drain into a restart")
	}
}

// Without a newer image the watcher writes nothing at all.
func TestRelayImageUpdateOnceDoesNothingWithoutANewerImage(t *testing.T) {
	h := newRelayImageUpdateTest(t)
	h.status(4242, imageUpdateTestRun, false)
	h.mu.Lock()
	h.latestID = h.runningID
	h.mu.Unlock()

	h.updater.once(context.Background())

	if _, err := h.control(); !os.IsNotExist(err) {
		t.Fatalf("a drain request was written without a newer image (err %v)", err)
	}
	if h.plan.imageUpdateRestart.Load() || h.wasStopped() {
		t.Error("the watcher restarted the relay without a newer image")
	}
}

// A status the watcher cannot read (missing, or not naming a run) is no
// update, and never stops the container.
func TestRelayImageUpdateOnceIgnoresAnUnreadableStatus(t *testing.T) {
	h := newRelayImageUpdateTest(t)
	_ = os.WriteFile(filepath.Join(h.store.dir, "relay-status.json"), []byte(`{"pid":0}`), 0o600)

	h.updater.once(context.Background())

	if _, err := h.control(); !os.IsNotExist(err) {
		t.Fatalf("a drain request was written without a readable status (err %v)", err)
	}
	if h.plan.imageUpdateRestart.Load() || h.wasStopped() {
		t.Error("the watcher restarted the relay without a readable status")
	}
}

func TestRelayAutoUpdateInterval(t *testing.T) {
	for _, tt := range []struct {
		value string
		want  int
	}{
		{"", relayAutoUpdateIntervalDefault},
		{"900000", 900},
		{"61000", 61},
		{"60000", 60},
		{"10", relayAutoUpdateIntervalMin},
		{"0", relayAutoUpdateIntervalDefault},
		{"bogus", relayAutoUpdateIntervalDefault},
		{"090000", 90}, // decimal, not octal, as the Justfile's 10# ensures
	} {
		if got := relayAutoUpdateInterval(tt.value); got != tt.want {
			t.Errorf("relayAutoUpdateInterval(%q) = %d, want %d", tt.value, got, tt.want)
		}
	}
}

// relaySavedAutoUpdate reads the choice the saved relay carries, copies
// included, and reports false when there is nothing to read.
func TestRelaySavedAutoUpdate(t *testing.T) {
	on, off := true, false
	root := NewProfileStore(t.TempDir())
	if err := root.Save(&ProfileSet{
		Version: ProfilesVersion, Active: "acme",
		Profiles: []Profile{{
			Name: "acme", Hub: "wss://acme.example/contribute", RegistrationToken: "tok",
			AutoUpdate: &on,
			Relays: []Relay{
				{Name: "on-relay", Backend: "claude", Model: "claude-opus-4-6", AutoUpdate: &on},
				{Name: "off-relay", Backend: "claude", Model: "claude-opus-4-6", AutoUpdate: &off},
				{Name: "unset-relay", Backend: "claude", Model: "claude-opus-4-6"},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		want bool
	}{
		{"acme", true},
		{"acme.2", true}, // a copy of the hive's own relay inherits the choice
		{"on-relay", true},
		{"on-relay.3", true}, // a copy of a named relay inherits it too
		{"off-relay", false},
		{"unset-relay", false},
	} {
		if got := relaySavedAutoUpdate(root.InstanceStore(tt.name)); got != tt.want {
			t.Errorf("relaySavedAutoUpdate(%s) = %t, want %t", tt.name, got, tt.want)
		}
	}
	if got := relaySavedAutoUpdate(NewProfileStore(filepath.Join(root.dir, "instances", "nobody"))); got {
		t.Error("relaySavedAutoUpdate reported a choice for a relay that is not saved")
	}
}

// The projection writes the saved choice into the instance's contributor.env
// as the variable both launchers read: 1 on, 0 off, absent when the relay
// carries no choice at all.
func TestProjectProfileAutoUpdate(t *testing.T) {
	on, off := true, false
	base := NewProfileStore(t.TempDir())
	if err := base.Save(&ProfileSet{
		Version: ProfilesVersion, Active: "acme",
		Profiles: []Profile{{
			Name: "acme", Hub: "wss://acme.example/contribute", RegistrationToken: "tok",
			AutoUpdate: &off,
			Relays: []Relay{
				{Name: "on-relay", Backend: "claude", Model: "claude-opus-4-6", AutoUpdate: &on},
				{Name: "unset-relay", Backend: "claude", Model: "claude-opus-4-6"},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	projected := func(name string) string {
		t.Helper()
		dir, err := base.ProjectProfile(name)
		if err != nil {
			t.Fatalf("project %s: %v", name, err)
		}
		env, err := readEnvFile(NewProfileStore(dir).EnvPath())
		if err != nil {
			t.Fatalf("read the projection of %s: %v", name, err)
		}
		return env.value(relayAutoUpdateEnv)
	}
	if got := projected("on-relay"); got != "1" {
		t.Errorf("on-relay projected %q, want \"1\"", got)
	}
	if got := projected("acme"); got != "0" {
		t.Errorf("the hive's own off choice projected %q, want \"0\"", got)
	}
	// A relay with no choice leaves the key out, so an operator's hand-set
	// HIVE_RELAY_AUTO_UPDATE keeps governing it.
	if got := projected("unset-relay"); got != "" {
		t.Errorf("unset-relay projected %q, want no value", got)
	}
	// An earlier projection's value must not survive the choice's removal.
	set, err := base.Load()
	if err != nil {
		t.Fatal(err)
	}
	set.Profiles[0].Relays[0].AutoUpdate = nil
	if err := base.Save(set); err != nil {
		t.Fatal(err)
	}
	if got := projected("on-relay"); got != "" {
		t.Errorf("a choice removed from the relay left %q behind in the projection", got)
	}
}

// The launch starts the watcher only with auto-update on, and a newer image
// restarts the relay on it: the launch log names the watcher, the drain
// request it wrote, the stop and the restart, and the container runs twice.
func TestLaunchRelayContainerAutoUpdateRestartsOnNewImage(t *testing.T) {
	h := newRelayLaunchHarness(t, "codex")
	on := true
	set, err := h.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	set.Profiles[0].Relays[0].AutoUpdate = &on
	if err := h.store.Save(set); err != nil {
		t.Fatal(err)
	}
	// Shorten the cadence and the startup grace to the test's scale, and let
	// the launch pull (the harness pins HIVE_SKIP_PULL=true, which keeps the
	// watcher off).
	prevMin := relayAutoUpdateIntervalMin
	relayAutoUpdateIntervalMin = 0
	t.Cleanup(func() { relayAutoUpdateIntervalMin = prevMin })
	prevGrace := relayStartupGrace
	relayStartupGrace = 100 * time.Millisecond
	t.Cleanup(func() { relayStartupGrace = prevGrace })
	t.Setenv(relayAutoUpdateIntervalEnv, "1")
	t.Setenv("HIVE_SKIP_PULL", "false")
	// Keep the pull's progress reporting off the network and off any real
	// runtime socket: the fake runtime answers the pull itself.
	prevLayers := relayImageLayers
	relayImageLayers = func(context.Context, string) map[string]int64 { return nil }
	t.Cleanup(func() { relayImageLayers = prevLayers })
	instance := h.store.InstanceStore("acme-relay")
	// The status is there before the launch projects the instance directory.
	if err := os.MkdirAll(instance.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeInstanceStatus := func(pid int) {
		status := fmt.Sprintf(`{"pid":%d,"started_at":%q,"drain":true,"current_task":null,"tasks":[]}`, pid, imageUpdateTestRun)
		if err := os.WriteFile(filepath.Join(instance.dir, "relay-status.json"), []byte(status), 0o600); err != nil {
			t.Errorf("write the instance status: %v", err)
		}
	}
	writeInstanceStatus(4242)
	var mu sync.Mutex
	containerImage := "sha256:oldimage"
	containersStopped := make(chan struct{})
	logsFollowed := 0
	// Compose over the harness's wrapper: the watcher's questions are
	// answered here, everything else keeps the harness's answers.
	harnessRun := relayRuntimeRunCommand
	relayRuntimeRunCommand = func(ctx context.Context, env []string, stdout, stderr io.Writer, argv ...string) error {
		switch {
		case len(argv) > 4 && argv[1] == "image" && argv[4] == "{{.Id}}":
			_, _ = stdout.Write([]byte("sha256:newimage"))
			return nil
		case len(argv) > 3 && argv[1] == "inspect" && argv[3] == "{{.Image}}":
			mu.Lock()
			_, _ = stdout.Write([]byte(containerImage))
			mu.Unlock()
			return nil
		case len(argv) > 1 && argv[1] == "stop":
			// The stop the watcher ordered: the container now runs the new
			// image, ends `logs -f` as a real stop does, and the restarted
			// relay is a new run that the old drain request does not name.
			mu.Lock()
			containerImage = "sha256:newimage"
			mu.Unlock()
			writeInstanceStatus(4243)
			select {
			case <-containersStopped:
			default:
				close(containersStopped)
			}
			return nil
		case len(argv) > 2 && argv[1] == "logs" && argv[2] == "-f":
			// The first container runs until the watcher stops it; the
			// restarted one exits on its own, ending the launch.
			mu.Lock()
			logsFollowed++
			first := logsFollowed == 1
			mu.Unlock()
			if first {
				select {
				case <-containersStopped:
				case <-time.After(30 * time.Second):
					t.Error("the watcher never stopped the container")
				}
			}
			return nil
		}
		return harnessRun(ctx, env, stdout, stderr, argv...)
	}

	if err := h.launch(t); err != nil {
		t.Fatalf("launch: %v\n%s", err, h.stderr.String())
	}
	log := h.stderr.String()
	for _, want := range []string{
		"Auto-update: " + ContributorImageRef() + " is checked every",
		"a newer contributor image is ready",
		"stopping the container",
		"Auto-update: restarting this relay on the new contributor image",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("the launch log does not say %q:\n%s", want, log)
		}
	}
	if runs := countContainerRuns(h); runs != 2 {
		t.Fatalf("the contributor container ran %d times, want 2 (once, once on the new image)", runs)
	}
	var restartHints []bool
	for _, call := range h.fake.all() {
		if len(call) > 2 && call[1] == "run" && call[2] == "-d" {
			restartHints = append(restartHints, slices.Contains(call, "-e=HIVE_RELAY_IMAGE_UPDATE_RESTART=1"))
		}
	}
	if !slices.Equal(restartHints, []bool{false, true}) {
		t.Errorf("update hints for the two launches = %v, want only the restart marked", restartHints)
	}
	control, err := readRelayControl(filepath.Join(instance.dir, relayControlFileName))
	if err != nil {
		t.Fatalf("the watcher wrote no drain request: %v", err)
	}
	if control.Directive != relayDirectiveDrain || control.RequestedBy != relayImageUpdateRequestedBy || control.PID != 4242 || !control.UpdateRestart {
		t.Fatalf("drain request = %+v, want the watcher's own for run 4242", control)
	}
}

// Without the choice nothing changes: no watcher line, one container run and
// no drain request.
func TestLaunchRelayContainerAutoUpdateOffByDefault(t *testing.T) {
	h := newRelayLaunchHarness(t, "codex")

	if err := h.launch(t); err != nil {
		t.Fatalf("launch: %v\n%s", err, h.stderr.String())
	}
	if strings.Contains(h.stderr.String(), "Auto-update:") {
		t.Errorf("the launch logged an auto-update line without the choice:\n%s", h.stderr.String())
	}
	if runs := countContainerRuns(h); runs != 1 {
		t.Fatalf("the contributor container ran %d times, want 1", runs)
	}
	if _, err := os.Stat(filepath.Join(h.store.InstanceStore("acme-relay").dir, relayControlFileName)); !os.IsNotExist(err) {
		t.Errorf("a drain request exists without the choice (err %v)", err)
	}
}

// countContainerRuns counts the detached contributor container runs the fake
// runtime recorded.
func countContainerRuns(h *relayLaunchHarness) int {
	runs := 0
	for _, call := range h.fake.all() {
		if len(call) > 2 && call[1] == "run" && call[2] == "-d" {
			runs++
		}
	}
	return runs
}
