package hivectl

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Launcher auto-update for relays started with the built-in launcher
// (#28142): the Go twin of bin/relay-image-update.sh (#26601), which only the
// Justfile's contribute-hive recipe runs.
//
// A container relay runs the relay and the agent CLI from the contributor
// image, so the relay's own auto-update (HIVE_RELAY_AUTO_UPDATE, which updates
// a git checkout) has nothing to update there. The launcher does it instead:
// with auto-update on, the launch watches the contributor image and, when a
// newer one is pulled, restarts the relay on it. Each pass:
//
//  1. pulls the contributor image and compares it with the image the running
//     container was created from;
//  2. when the pulled image is newer, asks the relay to drain: the request is
//     the same relay-control.json file `hivectl relay drain` writes (#24535),
//     so the current task runs to completion and no new one is taken;
//  3. once the relay reports that it is drained and holds no task, checks the
//     image once more (the status and control files are writable from inside
//     the container, so they alone never cause a restart), flags the restart
//     and stops the container. The launch loop sees the flag when the
//     container has stopped and starts itself again, which runs the new image.
//
// Nothing here interrupts a task, and nothing here removes an image: the
// launcher's own image bookkeeping does that at the next launch. A drain,
// pause or hand-back request an operator placed is never replaced and never
// turned into a restart. When the image is no longer newer at the re-check,
// the drain request this watcher wrote is withdrawn (removed, as `hivectl
// relay resume` removes it), so an unattended relay is not left drained with
// no restart coming.

const (
	// relayAutoUpdateEnv is the switch the relay's own auto-update (of a git
	// checkout) already reads; the launch reads it for the image instead. The
	// instance projection writes the relay's saved choice into it (#28142).
	relayAutoUpdateEnv = "HIVE_RELAY_AUTO_UPDATE"
	// relayAutoUpdateIntervalEnv is the check cadence in milliseconds, the
	// variable the relay reads too.
	relayAutoUpdateIntervalEnv = "HIVE_RELAY_AUTO_UPDATE_INTERVAL_MS"
	// relayAutoUpdateIntervalDefault mirrors the Justfile's cadence: 15
	// minutes.
	relayAutoUpdateIntervalDefault = 900
	// relayAutoUpdatePendingSeconds is how closely the image is re-checked
	// while this watcher's drain request stands, so the restart follows the
	// end of the task closely.
	relayAutoUpdatePendingSeconds = 15
	// relayImageUpdateRequestedBy marks this launcher's own drain request,
	// the same value bin/relay-image-update.sh writes.
	relayImageUpdateRequestedBy = "launcher-auto-update"
)

// relayAutoUpdateIntervalMin is the shortest cadence the watcher runs at, the
// Justfile's floor. A var, like relayStartupGrace, so a test can shorten it.
var relayAutoUpdateIntervalMin = 60

// relayImageUpdater is one launch's image watcher. Its goroutine runs until
// the launch's attempt ends (the context passed to start is cancelled) or it
// has flagged the restart.
type relayImageUpdater struct {
	plan      *relayLaunchPlan
	runtime   string
	image     string
	container string
	instance  *ProfileStore
	// pending is true while this watcher's drain request stands; it picks the
	// closer re-check cadence.
	pending bool
}

// relayImageUpdateSnapshot is the subset of relay-status.json the watcher
// reads: the run a control request must name, and whether the relay honours a
// drain and holds no task.
type relayImageUpdateSnapshot struct {
	PID         int             `json:"pid"`
	StartedAt   string          `json:"started_at"`
	Drain       bool            `json:"drain"`
	CurrentTask json.RawMessage `json:"current_task"`
	Tasks       json.RawMessage `json:"tasks"`
}

// readStatus reads the relay's status file. ok is false when it is missing, is
// not a regular file (the container can write there, and a FIFO would block
// the watcher and so the launch's exit) or does not name a run.
func (u *relayImageUpdater) readStatus() (relayImageUpdateSnapshot, bool) {
	var snap relayImageUpdateSnapshot
	data, err := readStagedFile(filepath.Join(u.instance.dir, "relay-status.json"), relayStateFileMaxBytes)
	if err != nil {
		return snap, false
	}
	if err := json.Unmarshal(data, &snap); err != nil {
		return snap, false
	}
	if snap.PID <= 0 || snap.StartedAt == "" {
		return snap, false
	}
	return snap, true
}

// relayImageUpdateNewer pulls the image and reports whether it is not the one
// the container was created from. A failed pull or an ID the runtime cannot
// report is no update.
func (u *relayImageUpdater) newer(ctx context.Context) bool {
	if _, err := relayRuntimeOutput(ctx, u.plan.env.environ(), u.runtime, "pull", u.image); err != nil {
		return false
	}
	latest, err := relayRuntimeOutput(ctx, u.plan.env.environ(), u.runtime, "image", "inspect", "--format", "{{.Id}}", u.image)
	if err != nil {
		return false
	}
	running, err := relayRuntimeOutput(ctx, u.plan.env.environ(), u.runtime, "inspect", "--format", "{{.Image}}", u.container)
	if err != nil {
		return false
	}
	trim := func(id string) string {
		return strings.TrimPrefix(strings.TrimSpace(strings.SplitN(id, "\n", 2)[0]), "sha256:")
	}
	latestID, runningID := trim(latest), trim(running)
	return latestID != "" && runningID != "" && latestID != runningID
}

// ownRequest reads this watcher's drain request for the relay run the snapshot
// describes, if still in force.
func (u *relayImageUpdater) ownRequest(snap relayImageUpdateSnapshot) (relayControlFile, bool) {
	control, err := readRelayControl(filepath.Join(u.instance.dir, relayControlFileName))
	return control, err == nil && control.Schema == RelayControlSchemaV1 && control.Directive == relayDirectiveDrain &&
		control.RequestedBy == relayImageUpdateRequestedBy &&
		control.PID == snap.PID && control.StartedAt == snap.StartedAt
}

// requestDrain writes a drain request for the relay run the snapshot
// describes. It writes nothing when the control file already holds a drain,
// pause or hand-back request for that run — an operator's hold, or this
// watcher's own earlier request.
func (u *relayImageUpdater) requestDrain(snap relayImageUpdateSnapshot) bool {
	path := filepath.Join(u.instance.dir, relayControlFileName)
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return false
	}
	if current, err := readRelayControl(path); err == nil &&
		current.PID == snap.PID && current.StartedAt == snap.StartedAt &&
		relayHoldingDirective(current.Directive) {
		return false
	}
	control := relayControlFile{
		Schema:      RelayControlSchemaV1,
		Directive:   relayDirectiveDrain,
		PID:         snap.PID,
		StartedAt:   snap.StartedAt,
		RequestedAt: relayControlNow().UTC().Format(time.RFC3339Nano),
		RequestedBy: relayImageUpdateRequestedBy,
	}
	// writeRelayControl replaces the file atomically through a temporary file
	// in the same directory, so a link the container planted at the path is
	// replaced, never followed — the same boundary the shell watcher keeps.
	return writeRelayControl(path, control) == nil
}

// withdraw removes this watcher's own drain request, as `hivectl relay
// resume` removes one, so the relay takes work again. The pass re-reads the
// control file first: an operator's request — or one this watcher did not
// write — is left alone.
func (u *relayImageUpdater) withdraw() {
	path := filepath.Join(u.instance.dir, relayControlFileName)
	control, err := readRelayControl(path)
	if err != nil ||
		control.Schema != RelayControlSchemaV1 || control.Directive != relayDirectiveDrain ||
		control.RequestedBy != relayImageUpdateRequestedBy {
		return
	}
	_ = os.Remove(path)
}

// relayImageUpdateIdle reports whether the relay honours a drain and holds no
// task, primary or parallel.
func relayImageUpdateIdle(snap relayImageUpdateSnapshot) bool {
	return snap.Drain && relayJSONEmpty(snap.CurrentTask) && relayNoHeldTasks(snap.Tasks)
}

// relayJSONEmpty reports whether a JSON value is absent or null.
func relayJSONEmpty(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed == "" || trimmed == "null"
}

// relayNoHeldTasks reports whether the tasks JSON value is an empty array (or
// absent), never an error: a status this watcher cannot read holds work.
func relayNoHeldTasks(tasks json.RawMessage) bool {
	if relayJSONEmpty(tasks) {
		return true
	}
	var held []json.RawMessage
	return json.Unmarshal(tasks, &held) == nil && len(held) == 0
}

// once is one pass, as described at the top of this file. It logs one line
// when it asks for the drain, one when it withdraws the request, and one when
// it stops the container.
func (u *relayImageUpdater) once(ctx context.Context) {
	if u.plan.imageUpdateRestart.Load() {
		return
	}
	snap, ok := u.readStatus()
	if !ok {
		u.pending = false
		return
	}
	checked := false
	if _, ok := u.ownRequest(snap); ok {
		u.pending = true
	} else {
		u.pending = false
		if !u.newer(ctx) {
			return
		}
		checked = true
		if !u.requestDrain(snap) {
			return
		}
		u.pending = true
		u.log("a newer contributor image is ready. This relay finishes its current task, takes no new one, then restarts on the new image (#26601).")
	}
	if !relayImageUpdateIdle(snap) {
		return
	}
	// relay-status.json and relay-control.json are both writable from inside
	// the container, so they alone never lead to a stop and a restart: a
	// container could forge this launcher's drain request and an idle status.
	// Before the restart is flagged, the image is checked again (pulled once
	// more) unless this pass has just done so. When it is no longer newer, the
	// drain request is withdrawn — removed, as `hivectl relay resume` removes
	// it (#24535), so the relay takes work again — because no restart is
	// coming. Only this watcher's own request ever reaches here, so an
	// operator's drain, pause or hand-back is never withdrawn.
	if !checked && !u.newer(ctx) {
		u.withdraw()
		u.pending = false
		u.log("the newer contributor image is gone before the restart; the drain request is withdrawn and this relay takes work again (#26601).")
		return
	}
	u.plan.imageUpdateRestart.Store(true)
	// The drain alone can be withdrawn. Mark only our own request at the
	// point of the stop, and keep the restart independent of this hint.
	if control, ok := u.ownRequest(snap); ok {
		control.UpdateRestart = true
		_ = writeRelayControl(filepath.Join(u.instance.dir, relayControlFileName), control)
	}
	u.log("the relay is drained and idle; stopping the container to restart on the new image (#26601).")
	u.plan.stopContainer(u.container)
}

func (u *relayImageUpdater) log(message string) {
	fmt.Fprintf(u.plan.stderr, "[%s] Auto-update: %s\n", time.Now().UTC().Format("15:04:05"), message)
}

// relayAutoUpdateInterval parses the cadence: HIVE_RELAY_AUTO_UPDATE_INTERVAL_MS
// in milliseconds, at least 60 seconds, default 15 minutes.
func relayAutoUpdateInterval(value string) int {
	ms, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || ms <= 0 {
		return relayAutoUpdateIntervalDefault
	}
	seconds := ms / 1000
	if seconds < relayAutoUpdateIntervalMin {
		return relayAutoUpdateIntervalMin
	}
	return seconds
}

// newRelayImageUpdater builds this launch's image watcher, or nil when
// auto-update is off for it. It says why on the launch log, the way the
// Justfile's contribute-hive recipe does.
func (p *relayLaunchPlan) newRelayImageUpdater(containerName string) *relayImageUpdater {
	if !relayTruthy(p.env.value(relayAutoUpdateEnv)) {
		return nil
	}
	if p.rootless {
		fmt.Fprintln(p.stderr, "Auto-update: off under rootless Docker; restart the relay to move to a newer image (#26601)")
		return nil
	}
	if os.Getenv("HIVE_SKIP_PULL") == "true" {
		fmt.Fprintln(p.stderr, "Auto-update: off while HIVE_SKIP_PULL=true keeps the local image (#26601)")
		return nil
	}
	return &relayImageUpdater{
		plan: p, runtime: p.runtime, image: p.image, container: containerName,
		instance: p.cfg.Instance,
	}
}

// startRelayImageUpdateWatch runs the watcher's passes on the cadence, closer
// while its drain request stands, until cancelled. The returned CancelFunc
// stops it and waits, like the launch's other timers.
func (p *relayLaunchPlan) startRelayImageUpdateWatch(u *relayImageUpdater) context.CancelFunc {
	watchCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		interval := time.Duration(relayAutoUpdateInterval(p.env.value(relayAutoUpdateIntervalEnv))) * time.Second
		pending := time.Duration(relayAutoUpdatePendingSeconds) * time.Second
		pause := interval
		timer := time.NewTimer(pause)
		defer timer.Stop()
		for {
			select {
			case <-watchCtx.Done():
				return
			case <-timer.C:
			}
			u.once(watchCtx)
			if u.pending {
				pause = pending
			} else {
				pause = interval
			}
			timer.Reset(pause)
		}
	}()
	return relayStopTimer(cancel, done)
}

// relaySavedAutoUpdate reports the saved auto-update choice (#28142) for the
// relay whose instance directory is instance: the root profiles.yml two levels
// up (InstanceStore nests <root>/instances/<name>). False when no saved entry
// or file names it: auto-update stays off unless someone turns it on.
func relaySavedAutoUpdate(instance *ProfileStore) bool {
	if instance == nil {
		return false
	}
	root := NewProfileStore(filepath.Dir(filepath.Dir(instance.dir)))
	set, err := root.Load()
	if err != nil || set == nil {
		return false
	}
	profile, relay := set.FindInstance(filepath.Base(instance.dir))
	switch {
	case relay != nil && relay.AutoUpdate != nil:
		return *relay.AutoUpdate
	case relay != nil:
		return false
	case profile != nil && profile.AutoUpdate != nil:
		return *profile.AutoUpdate
	}
	return false
}
