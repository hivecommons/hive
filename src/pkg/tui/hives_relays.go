package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hivecommons/hive/pkg/hivectl"
	"github.com/hivecommons/hive/pkg/tui/panes"
)

// Relays in the Hives overlay, the app half (#24315).
//
// Relay entries live in profiles.yml and are mutated through pkg/hivectl like
// every other hive edit. Starting, stopping and watching a relay go through the
// same commands an operator types — `just contribute-hive-instance <name>`,
// `just contribute-stop <name>` and the watch view `contribute-watch <name>`
// opens — so the overlay adds no second launcher.

const (
	// relayStatusTimeout bounds one PID-record read (it may ask docker).
	relayStatusTimeout = 5 * time.Second
	// relayStartPoll is how often a starting relay's status is re-read, and
	// relayStartPolls how many times before the overlay stops waiting.
	relayStartPoll  = 2 * time.Second
	relayStartPolls = 90
	// relayStopTimeout bounds `just contribute-stop <name>`.
	relayStopTimeout = 60 * time.Second
)

// relayLaunch is a relay launcher started in the background: where its
// output goes, and how to wait for it to exit.
type relayLaunch struct {
	log  string
	wait func() error
}

type (
	hivesRelayStatusMsg struct {
		overlayID uint64
		name      string
		status    panes.RelayStatus
		// poll is the start-poll attempt this read belongs to; 0 for a plain read.
		poll int
	}
	hivesRelayStartedMsg struct {
		overlayID uint64
		name      string
		launch    relayLaunch
		err       error
	}
	hivesRelayExitedMsg struct {
		overlayID uint64
		name      string
		log       string
		err       error
	}
	hivesRelayPollMsg struct {
		overlayID uint64
		name      string
		poll      int
	}
	hivesRelayStoppedMsg struct {
		overlayID uint64
		name      string
		err       error
	}
	hivesRelayWatchedMsg struct {
		overlayID uint64
		err       error
	}
)

func (hivesRelayStatusMsg) hivesRelayMsg()  {}
func (hivesRelayStartedMsg) hivesRelayMsg() {}
func (hivesRelayExitedMsg) hivesRelayMsg()  {}
func (hivesRelayPollMsg) hivesRelayMsg()    {}
func (hivesRelayStoppedMsg) hivesRelayMsg() {}
func (hivesRelayWatchedMsg) hivesRelayMsg() {}

// hivesRelayMsg marks the relay messages so both Update switches route them
// to handleHivesRelay with one case.
type hivesRelayMsg interface{ hivesRelayMsg() }

// defaultRelayEnv wires the production relay controls over store.
func defaultRelayEnv(env *hivesEnv, store *hivectl.ProfileStore) {
	env.checkedBackends = store.CheckedBackends
	env.relayRunning = func(ctx context.Context, name string) (bool, error) {
		r, err := hivectl.RunningContributor(ctx, store.InstanceStore(name))
		return r != nil, err
	}
	env.checkAdmission = func(ctx context.Context, hub, token, backend, model, effort string) (hivectl.AdmissionCheck, error) {
		return hivectl.CheckAdmission(ctx, hub, token, backend, model, effort, hivesProbeTimeout)
	}
	env.forgetInstance = store.ForgetInstanceCredentials
	env.startRelay = func(name string) (relayLaunch, error) {
		return startRelayLauncher(store.InstanceDir(name), name)
	}
	env.stopRelay = func(ctx context.Context, name string) error {
		out, err := justCommand(ctx, "contribute-stop", name).CombinedOutput()
		if err != nil {
			return fmt.Errorf("just contribute-stop %s: %w: %s", name, err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	env.watchRelay = func(name string) (*exec.Cmd, error) {
		exe, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("locate hivectl for the watch view: %w", err)
		}
		cmd := exec.Command(exe, "tui", "--watch")
		cmd.Env = append(os.Environ(), "HIVE_CONTRIBUTOR_CONFIG_DIR="+store.InstanceDir(name))
		return cmd, nil
	}
}

// justCommand runs a recipe of the Justfile `just contribute-tui` exported as
// HIVE_JUSTFILE, or of the Justfile just finds from the working directory.
func justCommand(ctx context.Context, args ...string) *exec.Cmd {
	if justfile := os.Getenv("HIVE_JUSTFILE"); justfile != "" {
		args = append([]string{"--justfile", justfile, "--working-directory", filepath.Dir(justfile)}, args...)
	}
	// Fixed binary "just" run without a shell, argv only: HIVE_JUSTFILE comes
	// from the operator's own environment (set by `just contribute-tui`) and
	// relay names pass ValidateRelayName, so no input from another principal
	// reaches the command line.
	return exec.CommandContext(ctx, "just", args...) // #nosec G702 -- operator-local env and validated relay names only, no shell
}

// startRelayLauncher runs `just contribute-hive-instance <name>` detached,
// with its output in the instance's relay-launch.log.
func startRelayLauncher(dir, name string) (relayLaunch, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return relayLaunch{}, fmt.Errorf("create relay instance dir %s: %w", dir, err)
	}
	logPath := filepath.Join(dir, "relay-launch.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return relayLaunch{}, fmt.Errorf("open relay launch log: %w", err)
	}
	defer func() { _ = logFile.Close() }()
	cmd := justCommand(context.Background(), "contribute-hive-instance", name)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	detachRelay(cmd)
	if err := cmd.Start(); err != nil {
		return relayLaunch{}, fmt.Errorf("start just contribute-hive-instance %s: %w", name, err)
	}
	return relayLaunch{log: logPath, wait: cmd.Wait}, nil
}

// relayRows projects a profile's relays for the overlay; statuses are read
// afterwards, so every row starts as "checking…".
func relayRows(p hivectl.Profile) []panes.RelayRow {
	if len(p.Relays) == 0 {
		return nil
	}
	rows := make([]panes.RelayRow, 0, len(p.Relays))
	for _, r := range p.Relays {
		rows = append(rows, panes.RelayRow{Name: r.Name, Hive: p.Name, Backend: r.Backend, Model: r.Model, Effort: r.Effort})
	}
	return rows
}

// readRelayStatuses issues one status read per relay.
func (m model) readRelayStatuses(overlayID uint64, rows []panes.HiveRow) tea.Cmd {
	var cmds []tea.Cmd
	for _, row := range rows {
		for _, r := range row.Relays {
			cmds = append(cmds, m.readRelayStatus(overlayID, r.Name, 0))
		}
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

func (m model) readRelayStatus(overlayID uint64, name string, poll int) tea.Cmd {
	running := m.hivesEnv.relayRunning
	return func() tea.Msg {
		status := panes.RelayStatusStopped
		if running == nil {
			status = panes.RelayStatusUnknown
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), relayStatusTimeout)
			defer cancel()
			ok, err := running(ctx, name)
			switch {
			case err != nil:
				status = panes.RelayStatusUnknown
			case ok:
				status = panes.RelayStatusRunning
			}
		}
		return hivesRelayStatusMsg{overlayID: overlayID, name: name, status: status, poll: poll}
	}
}

// updateHivesRelayKey handles the relay bindings on the list screen. handled
// is false for any other key.
func (m model) updateHivesRelayKey(k string) (model, tea.Cmd, bool) {
	switch k {
	case "n":
		next, _ := m.hives.BeginAddRelay()
		m.hives = &next
		return m, nil, true
	case "m":
		next, _ := m.hives.BeginEditRelay()
		m.hives = &next
		return m, nil, true
	case "o":
		next, action, ok := m.hives.ToggleRelay()
		m.hives = &next
		if !ok {
			return m, nil, true
		}
		if action.Kind == panes.HivesActionStartRelay {
			return m, m.startRelay(m.hivesID, action.Relay), true
		}
		return m, m.stopRelay(m.hivesID, action.Relay), true
	case "w":
		relay, ok := m.hives.SelectedRelay()
		if !ok || m.hivesEnv.watchRelay == nil {
			return m, nil, true
		}
		cmd, err := m.hivesEnv.watchRelay(relay.Name)
		if err != nil {
			next := m.hives.SetActionError(err)
			m.hives = &next
			return m, nil, true
		}
		id := m.hivesID
		return m, tea.ExecProcess(cmd, func(err error) tea.Msg { return hivesRelayWatchedMsg{overlayID: id, err: err} }), true
	case "d":
		if _, ok := m.hives.SelectedRelay(); ok {
			next, _ := m.hives.BeginRemoveRelay()
			m.hives = &next
			return m, nil, true
		}
	}
	return m, nil, false
}

func (m model) startRelay(overlayID uint64, name string) tea.Cmd {
	env := m.hivesEnv
	return func() tea.Msg {
		if env.startRelay == nil || env.relayRunning == nil {
			return hivesRelayStartedMsg{overlayID: overlayID, name: name, err: errors.New("relay controls are unavailable: no hive config directory")}
		}
		ctx, cancel := context.WithTimeout(context.Background(), relayStatusTimeout)
		running, err := env.relayRunning(ctx, name)
		cancel()
		if err == nil && running {
			return hivesRelayStartedMsg{overlayID: overlayID, name: name, err: fmt.Errorf("relay %q is already running", name)}
		}
		launch, err := env.startRelay(name)
		return hivesRelayStartedMsg{overlayID: overlayID, name: name, launch: launch, err: err}
	}
}

func (m model) stopRelay(overlayID uint64, name string) tea.Cmd {
	env := m.hivesEnv
	return func() tea.Msg {
		if env.stopRelay == nil {
			return hivesRelayStoppedMsg{overlayID: overlayID, name: name, err: errors.New("relay controls are unavailable: no hive config directory")}
		}
		ctx, cancel := context.WithTimeout(context.Background(), relayStopTimeout)
		defer cancel()
		return hivesRelayStoppedMsg{overlayID: overlayID, name: name, err: env.stopRelay(ctx, name)}
	}
}

func (m model) handleHivesRelay(msg hivesRelayMsg) (tea.Model, tea.Cmd) {
	if m.hives == nil {
		return m, nil
	}
	switch msg := msg.(type) {
	case hivesRelayStatusMsg:
		if msg.overlayID != m.hivesID {
			return m, nil
		}
		next := m.hives.SetRelayStatus(msg.name, msg.status)
		m.hives = &next
		if msg.poll == 0 || msg.status == panes.RelayStatusRunning || !next.RelayStarting(msg.name) {
			return m, nil
		}
		if msg.poll >= relayStartPolls {
			next = next.SetRelayStarting(msg.name, false).SetActionResult(fmt.Sprintf("relay %q has not come up yet; see the instance's relay-launch.log", msg.name))
			m.hives = &next
			return m, nil
		}
		return m, relayPollAfter(msg.overlayID, msg.name, msg.poll+1)
	case hivesRelayPollMsg:
		if msg.overlayID != m.hivesID {
			return m, nil
		}
		return m, m.readRelayStatus(msg.overlayID, msg.name, msg.poll)
	case hivesRelayStartedMsg:
		if msg.overlayID != m.hivesID {
			return m, nil
		}
		if msg.err != nil {
			next := m.hives.SetActionError(msg.err)
			m.hives = &next
			return m, nil
		}
		next := m.hives.SetActionResult(fmt.Sprintf("✓ starting relay %q in the background; launch log: %s", msg.name, msg.launch.log)).SetRelayStarting(msg.name, true)
		m.hives = &next
		launch, id, name := msg.launch, msg.overlayID, msg.name
		wait := func() tea.Msg {
			err := launch.wait()
			return hivesRelayExitedMsg{overlayID: id, name: name, log: launch.log, err: err}
		}
		return m, tea.Batch(wait, m.readRelayStatus(id, name, 1))
	case hivesRelayExitedMsg:
		if msg.overlayID != m.hivesID {
			return m, nil
		}
		next := m.hives.SetRelayStarting(msg.name, false)
		if msg.err != nil {
			next = next.SetActionResult(fmt.Sprintf("relay %q launcher exited: %v; see %s", msg.name, msg.err, msg.log))
		}
		m.hives = &next
		return m, m.readRelayStatus(msg.overlayID, msg.name, 0)
	case hivesRelayStoppedMsg:
		if msg.overlayID != m.hivesID {
			return m, nil
		}
		if msg.err != nil {
			next := m.hives.SetActionError(msg.err)
			m.hives = &next
			return m, nil
		}
		next := m.hives.SetActionResult(fmt.Sprintf("✓ stopped relay %q", msg.name))
		m.hives = &next
		return m, m.readRelayStatus(msg.overlayID, msg.name, 0)
	case hivesRelayWatchedMsg:
		if msg.overlayID != m.hivesID {
			return m, nil
		}
		if msg.err != nil {
			next := m.hives.SetActionError(fmt.Errorf("watch view: %w", msg.err))
			m.hives = &next
		}
		return m, m.readRelayStatuses(msg.overlayID, m.hives.Rows())
	}
	return m, nil
}

func relayPollAfter(overlayID uint64, name string, poll int) tea.Cmd {
	return tea.Tick(relayStartPoll, func(time.Time) tea.Msg {
		return hivesRelayPollMsg{overlayID: overlayID, name: name, poll: poll}
	})
}

// applyRelayAction performs the profile half of a relay add, edit or remove.
// The relay must be stopped to change, its backend must have passed the
// preflight here, and the hive's model rules are asked before saving.
func applyRelayAction(env hivesEnv, set *hivectl.ProfileSet, action panes.HivesAction) (string, error) {
	if action.Kind != panes.HivesActionAddRelay {
		if err := refuseRunningRelay(env, action.Name); err != nil {
			return "", err
		}
	}
	if action.Kind == panes.HivesActionRemoveRelay {
		removed, hive, err := set.RemoveRelay(action.Name)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("✓ removed relay %q from %q", removed.Name, hive), nil
	}
	relay := hivectl.Relay{Name: action.Relay, Backend: action.Backend, Model: action.Model, Effort: action.Effort}
	if err := hivectl.ValidateRelay(relay); err != nil {
		return "", err
	}
	if err := requireCheckedBackend(env, relay.Backend); err != nil {
		return "", err
	}
	hive := action.Name
	if action.Kind == panes.HivesActionEditRelay {
		profile, _ := set.FindRelay(action.Name)
		if profile == nil {
			return "", fmt.Errorf("%w: %q", hivectl.ErrRelayNotFound, action.Name)
		}
		hive = profile.Name
	}
	profile, _ := set.Find(hive)
	if profile == nil {
		return "", fmt.Errorf("%w: %q", hivectl.ErrProfileNotFound, hive)
	}
	note := ""
	if env.checkAdmission != nil {
		check, err := env.checkAdmission(context.Background(), profile.Hub, profile.RegistrationToken, relay.Backend, relay.Model, relay.Effort)
		switch {
		case err != nil:
			note = fmt.Sprintf("; %s's model rules could not be checked (%v), the relay checks again at launch", profile.Name, err)
		case !check.Allowed:
			return "", fmt.Errorf("%s would refuse this relay: %s", profile.Name, check.Refusal())
		case strings.TrimSpace(check.Note) != "":
			note = "; " + profile.Name + ": " + strings.TrimSpace(check.Note)
		}
	}
	if action.Kind == panes.HivesActionEditRelay {
		updated, err := set.UpdateRelay(action.Name, relay.Backend, relay.Model, relay.Effort)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("✓ relay %q now runs %s%s", updated.Name, relaySummary(updated), note), nil
	}
	if err := set.AddRelay(hive, relay); err != nil {
		return "", err
	}
	return fmt.Sprintf("✓ added relay %q to %q (%s); o starts it%s", relay.Name, hive, relaySummary(relay), note), nil
}

func relaySummary(r hivectl.Relay) string {
	effort := r.Effort
	if effort == "" {
		effort = "default effort"
	} else {
		effort = "effort " + effort
	}
	return r.Backend + ", " + r.Model + ", " + effort
}

func refuseRunningRelay(env hivesEnv, name string) error {
	if env.relayRunning == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), relayStatusTimeout)
	defer cancel()
	running, err := env.relayRunning(ctx, name)
	if err != nil {
		return fmt.Errorf("read relay %q status: %w", name, err)
	}
	if running {
		return errors.New(panes.RelayRunningRefusal(name))
	}
	return nil
}

func requireCheckedBackend(env hivesEnv, backend string) error {
	if env.checkedBackends == nil {
		return nil
	}
	checked, err := env.checkedBackends()
	if err != nil {
		return err
	}
	for _, b := range checked {
		if b == backend {
			return nil
		}
	}
	return fmt.Errorf("backend %q has not passed the preflight on this machine; run 'just contribute-check %s' first", backend, backend)
}

func isRelayAction(kind panes.HivesActionKind) bool {
	return kind == panes.HivesActionAddRelay || kind == panes.HivesActionEditRelay || kind == panes.HivesActionRemoveRelay
}
