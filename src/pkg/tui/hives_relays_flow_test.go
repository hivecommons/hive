package tui

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hivecommons/hive/pkg/hivectl"
	"github.com/hivecommons/hive/pkg/tui/panes"
)

// The relay launcher's lifecycle messages (#24315): a launch that fails, one
// that is polled until it comes up or gives up, a launcher that exits, a stop
// and a watch view, each delivered as the background commands would.
func TestHivesRelayLifecycleMessages(t *testing.T) {
	h := newHivesHarness(t, seededWithRelay())
	withRelays(t, h, "claude")
	h.open(t)
	id := h.model.hivesID
	const name = "acme-opus"

	// Every message for an overlay that has since been replaced is dropped.
	for _, stale := range []tea.Msg{
		hivesRelayStatusMsg{overlayID: id + 1, name: name, status: panes.RelayStatusRunning},
		hivesRelayPollMsg{overlayID: id + 1, name: name, poll: 1},
		hivesRelayStartedMsg{overlayID: id + 1, name: name, err: errors.New("stale")},
		hivesRelayExitedMsg{overlayID: id + 1, name: name, err: errors.New("stale")},
		hivesRelayStoppedMsg{overlayID: id + 1, name: name, err: errors.New("stale")},
		hivesRelayWatchedMsg{overlayID: id + 1, err: errors.New("stale")},
	} {
		if cmd := h.send(t, stale); cmd != nil {
			t.Errorf("%T for a stale overlay produced a command", stale)
		}
	}
	if strings.Contains(h.view(), "stale") || relayStatus(h, name) != panes.RelayStatusStopped {
		t.Fatalf("a stale message changed the overlay:\n%s", h.view())
	}

	h.send(t, hivesRelayStartedMsg{overlayID: id, name: name, err: errors.New("launcher missing")})
	if !strings.Contains(h.view(), "launcher missing") {
		t.Errorf("a failed launch is not shown:\n%s", h.view())
	}

	if cmd := h.send(t, hivesRelayStartedMsg{overlayID: id, name: name, launch: relayLaunch{log: "launch.log", wait: func() error { return nil }}}); cmd == nil {
		t.Fatal("a started relay is neither waited for nor polled")
	}
	if !h.model.hives.RelayStarting(name) || !strings.Contains(h.view(), "starting") {
		t.Fatalf("a launched relay is not marked starting:\n%s", h.view())
	}

	// A poll that still finds it stopped schedules the next one.
	if cmd := h.send(t, hivesRelayStatusMsg{overlayID: id, name: name, status: panes.RelayStatusStopped, poll: 1}); cmd == nil {
		t.Fatal("a starting relay seen stopped was not polled again")
	}
	cmd := h.send(t, hivesRelayPollMsg{overlayID: id, name: name, poll: 2})
	if cmd == nil {
		t.Fatal("a poll tick did not read the status")
	}
	if msg, ok := cmd().(hivesRelayStatusMsg); !ok || msg.poll != 2 || msg.status != panes.RelayStatusStopped {
		t.Fatalf("poll read = %#v", msg)
	}
	if relayPollAfter(id, name, 3) == nil {
		t.Fatal("relayPollAfter returned no tick")
	}

	// After the last poll the overlay stops waiting and says where to look.
	if cmd := h.send(t, hivesRelayStatusMsg{overlayID: id, name: name, status: panes.RelayStatusStopped, poll: relayStartPolls}); cmd != nil {
		t.Error("the last poll scheduled another")
	}
	if h.model.hives.RelayStarting(name) || !strings.Contains(h.view(), "has not come up yet") {
		t.Errorf("the overlay did not give up on the relay:\n%s", h.view())
	}

	// A launcher that exits with an error clears the mark and re-reads.
	h.send(t, hivesRelayStartedMsg{overlayID: id, name: name, launch: relayLaunch{log: "launch.log", wait: func() error { return nil }}})
	if cmd := h.send(t, hivesRelayExitedMsg{overlayID: id, name: name, log: "launch.log", err: errors.New("exit status 1")}); cmd == nil {
		t.Error("an exited launcher did not re-read the status")
	}
	if h.model.hives.RelayStarting(name) || !strings.Contains(h.view(), "launcher exited") {
		t.Errorf("an exited launcher is not reported:\n%s", h.view())
	}

	h.send(t, hivesRelayStoppedMsg{overlayID: id, name: name, err: errors.New("relay stop failed")})
	if !strings.Contains(h.view(), "relay stop failed") {
		t.Errorf("a failed stop is not shown:\n%s", h.view())
	}

	if cmd := h.send(t, hivesRelayWatchedMsg{overlayID: id, err: errors.New("tty gone")}); cmd == nil {
		t.Error("returning from the watch view did not re-read the relays")
	}
	if !strings.Contains(h.view(), "watch view: tty gone") {
		t.Errorf("a failed watch view is not shown:\n%s", h.view())
	}

	// With the overlay closed, relay messages are ignored.
	closed := h.model
	closed.hives = nil
	if _, cmd := closed.handleHivesRelay(hivesRelayStatusMsg{overlayID: id, name: name}); cmd != nil {
		t.Error("a relay message with no overlay produced a command")
	}
}

func TestHivesRelayKeysWithoutControlsAndWatch(t *testing.T) {
	h := newHivesHarness(t, seededWithRelay())
	f := withRelays(t, h, "claude")
	h.open(t)
	selectRelay(t, h, "acme-opus")

	// The watch view: a failure to build it is shown, a built one is exec'd.
	if cmd := h.send(t, key("w")); cmd != nil {
		t.Error("a watch view that could not be built was run")
	}
	if !strings.Contains(h.view(), "no watch in tests") {
		t.Errorf("the watch failure is not shown:\n%s", h.view())
	}
	h.model.hivesEnv.watchRelay = func(string) (*exec.Cmd, error) { return exec.Command("true"), nil }
	if cmd := h.send(t, key("w")); cmd == nil {
		t.Error("w on a relay did not open the watch view")
	}

	// Without a config directory the launcher and stop are unavailable.
	h.model.hivesEnv.startRelay = nil
	h.run(t, h.send(t, key("o")))
	if !strings.Contains(h.view(), "unavailable") {
		t.Errorf("a start without controls is not refused:\n%s", h.view())
	}
	f.running["acme-opus"] = true
	h.run(t, h.send(t, hivesRelayStatusMsg{overlayID: h.model.hivesID, name: "acme-opus", status: panes.RelayStatusRunning}))
	h.model.hivesEnv.stopRelay = nil
	h.run(t, h.send(t, key("o")))
	if !strings.Contains(h.view(), "unavailable") {
		t.Errorf("a stop without controls is not refused:\n%s", h.view())
	}

	// A relay already running when the launch is asked is not started twice.
	h.model.hivesEnv.startRelay = func(string) (relayLaunch, error) {
		t.Fatal("a running relay was started again")
		return relayLaunch{}, nil
	}
	if msg := h.model.startRelay(h.model.hivesID, "acme-opus")().(hivesRelayStartedMsg); msg.err == nil || !strings.Contains(msg.err.Error(), "already running") {
		t.Errorf("start of a running relay = %v", msg.err)
	}
}

func TestHivesRemoveRelayFromTheOverlay(t *testing.T) {
	h := newHivesHarness(t, seededWithRelay())
	withRelays(t, h, "claude")
	var forgotten []string
	h.model.hivesEnv.forgetInstance = func(name string) error {
		forgotten = append(forgotten, name)
		return nil
	}
	h.open(t)
	selectRelay(t, h, "acme-opus")

	h.send(t, key("d"))
	if !h.model.hives.Typing() || !strings.Contains(h.view(), "Remove relay") {
		t.Fatalf("d on a relay did not open its removal confirmation:\n%s", h.view())
	}
	typeText(h, t, "acme-opus")
	h.run(t, h.send(t, tea.KeyMsg{Type: tea.KeyEnter}))
	if _, r := h.profiles(t).FindRelay("acme-opus"); r != nil {
		t.Fatal("the relay is still saved")
	}
	if len(forgotten) != 1 || forgotten[0] != "acme-opus" {
		t.Errorf("credential copies forgotten for %v", forgotten)
	}
	if p, _ := h.profiles(t).Find("acme"); p == nil || p.RegistrationToken != "tok-acme" {
		t.Errorf("removing a relay touched its hive: %+v", p)
	}
}

func TestApplyRelayActionRefusalsAndNotes(t *testing.T) {
	set := seededWithRelay()
	add := panes.HivesAction{Kind: panes.HivesActionAddRelay, Name: "acme", Relay: "acme-two", Backend: "claude", Model: "opus"}
	allowed := func(context.Context, string, string, string, string, string) (hivectl.AdmissionCheck, error) {
		return hivectl.AdmissionCheck{Allowed: true, Note: "model exception applies"}, nil
	}
	checked := func() ([]string, error) { return []string{"claude"}, nil }

	cases := []struct {
		name   string
		env    hivesEnv
		action panes.HivesAction
		want   string
	}{
		{name: "status unreadable", env: hivesEnv{relayRunning: func(context.Context, string) (bool, error) { return false, errors.New("docker down") }},
			action: panes.HivesAction{Kind: panes.HivesActionRemoveRelay, Name: "acme-opus"}, want: "docker down"},
		{name: "invalid relay", action: panes.HivesAction{Kind: panes.HivesActionAddRelay, Name: "acme", Relay: "bad name", Backend: "claude", Model: "m"}, want: "bad name"},
		{name: "checked list unreadable", env: hivesEnv{checkedBackends: func() ([]string, error) { return nil, errors.New("checked-backends unreadable") }},
			action: add, want: "checked-backends unreadable"},
		{name: "unchecked backend", env: hivesEnv{checkedBackends: func() ([]string, error) { return []string{"codex"}, nil }}, action: add, want: "just contribute-check claude"},
		{name: "unknown relay", action: panes.HivesAction{Kind: panes.HivesActionEditRelay, Name: "nope", Relay: "nope", Backend: "claude", Model: "m"}, want: "nope"},
		{name: "unknown hive", action: panes.HivesAction{Kind: panes.HivesActionAddRelay, Name: "nope", Relay: "r1", Backend: "claude", Model: "m"}, want: "nope"},
		{name: "unknown relay removed", action: panes.HivesAction{Kind: panes.HivesActionRemoveRelay, Name: "nope"}, want: "nope"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if note, err := applyRelayAction(tc.env, seededWithRelay(), tc.action); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("applyRelayAction = %q, %v; want an error mentioning %q", note, err, tc.want)
			}
		})
	}

	note, err := applyRelayAction(hivesEnv{checkedBackends: checked, checkAdmission: allowed}, set, add)
	if err != nil || !strings.Contains(note, "model exception applies") || !strings.Contains(note, "default effort") {
		t.Fatalf("add with a hub note = %q, %v", note, err)
	}
	unreachable := func(context.Context, string, string, string, string, string) (hivectl.AdmissionCheck, error) {
		return hivectl.AdmissionCheck{}, errors.New("hub unreachable")
	}
	edit := panes.HivesAction{Kind: panes.HivesActionEditRelay, Name: "acme-opus", Relay: "acme-opus", Backend: "claude", Model: "sonnet", Effort: "low"}
	note, err = applyRelayAction(hivesEnv{checkedBackends: checked, checkAdmission: unreachable}, set, edit)
	if err != nil || !strings.Contains(note, "could not check acme's model rules") || !strings.Contains(note, "effort low") {
		t.Fatalf("edit with an unreachable hub = %q, %v", note, err)
	}
	if _, r := set.FindRelay("acme-opus"); r == nil || r.Model != "sonnet" {
		t.Fatalf("edit not applied: %+v", r)
	}
}

// The production wiring over a store with no relay running and no `just` on
// PATH: reads answer from the instance directory, and the launcher and stop
// report a missing binary rather than hanging or panicking.
func TestDefaultRelayEnvOverAnEmptyStore(t *testing.T) {
	dir := t.TempDir()
	store := hivectl.NewProfileStore(dir)
	if err := os.WriteFile(filepath.Join(dir, "checked-backends"), []byte("codex\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HIVE_JUSTFILE", filepath.Join(dir, "Justfile"))
	env := &hivesEnv{}
	defaultRelayEnv(env, store)

	if backends, err := env.checkedBackends(); err != nil || len(backends) != 1 || backends[0] != "codex" {
		t.Errorf("checkedBackends = %v, %v", backends, err)
	}
	if running, err := env.relayRunning(context.Background(), "r1"); err != nil || running {
		t.Errorf("relayRunning = %v, %v; want false, nil", running, err)
	}
	if err := env.forgetInstance("r1"); err != nil {
		t.Errorf("forgetInstance on a missing instance = %v", err)
	}
	cmd, err := env.watchRelay("r1")
	if err != nil {
		t.Fatalf("watchRelay = %v", err)
	}
	if want := "HIVE_CONTRIBUTOR_CONFIG_DIR=" + store.InstanceDir("r1"); cmd.Env[len(cmd.Env)-1] != want {
		t.Errorf("watch view env ends %q, want %q", cmd.Env[len(cmd.Env)-1], want)
	}
	if got := justCommand(context.Background(), "contribute-hive-instance", "r1").Args; len(got) < 5 || got[1] != "--justfile" || got[len(got)-1] != "r1" {
		t.Errorf("just argv = %v", got)
	}
	// #24535: stopping goes through hivectl's own relay control now, not
	// just, so an empty store (no PID records, no just on PATH) stops
	// cleanly: a relay that is not running stops successfully.
	if err := env.stopRelay(context.Background(), "r1"); err != nil {
		t.Errorf("stopRelay over an empty store = %v, want nil", err)
	}
	if _, err := env.startRelay("r1"); err == nil || !strings.Contains(err.Error(), "contribute-hive-instance r1") {
		t.Errorf("startRelay without just = %v", err)
	}
	if _, err := os.Stat(filepath.Join(store.InstanceDir("r1"), "relay-launch.log")); err != nil {
		t.Errorf("the launch log was not created: %v", err)
	}
}
