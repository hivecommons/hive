package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/hivecommons/hive/pkg/hivectl"
)

// `hivectl relay` (#24535) reads and controls a saved relay. The start verb
// runs a detached supervisor that launches the relay from a hive checkout's
// Justfile when one resolves, or with the built-in checkout-free launcher
// otherwise (#24866).

// Seams for tests; production reads the real instance directory.
var (
	relayInstanceStatus     = hivectl.InstanceRelayStatus
	relayInstanceStop       = hivectl.StopRelayInstance
	relayInstanceDrain      = hivectl.DrainRelayInstance
	relayInstanceDrainCount = hivectl.DrainRelayInstanceForCount
	relayInstanceResume     = hivectl.ResumeRelayInstance
	relayInstancePause      = hivectl.PauseRelayInstance
	relayInstanceHandBack   = hivectl.HandBackRelayInstance
	relayInstanceStart      = hivectl.StartRelayInstance
	relayInstancePermit     = hivectl.PermitRelayInstance
	relayInstanceIntake     = hivectl.IntakeRelayInstance
	relayInstanceTask       = hivectl.ControlRelayTask
	relayInstanceLaunch     = hivectl.LaunchRelayContainer
	relayWatchInterval      = time.Second
	// relayExecutable is the hivectl the supervisor runs as.
	relayExecutable = os.Executable
	relayLookPath   = exec.LookPath
)

func newRelayCommand(env *commandEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "relay",
		Short: "Read and control a saved contributor relay without a hive checkout",
		Long: "Read and control the relay of a saved hive profile or named relay (see 'hivectl hives add --relay') " +
			"through the files it keeps in its instance directory, ~/.config/hive/instances/<name>, and the " +
			"container runtime its PID record names. No hive checkout or just is needed.\n\n" +
			"'-o json' prints the versioned status object (schema " + hivectl.RelayStatusSchemaV1 + "); readers must " +
			"ignore fields they do not know. stop, drain, pause, hand-back, resume and permit print one " + resultSchema + " object with the " +
			"relay's status as its data. start does too, once the relay has written its first status.",
		Example: `  hivectl relay start acme-opus --quota-reserve 25 -o json
  hivectl relay status acme-opus
  hivectl relay status acme-opus -o json --watch
  hivectl relay list
  hivectl relay logs acme-opus
  hivectl relay drain acme-opus
  hivectl relay pause acme-opus
  hivectl relay hand-back acme-opus
  hivectl relay resume acme-opus
  hivectl relay task pause acme-opus <task-id>
  hivectl relay stop acme-opus -o json`,
	}
	cmd.AddCommand(newRelayStatusCommand(env))
	cmd.AddCommand(newRelayListCommand(env))
	cmd.AddCommand(newRelayLogsCommand(env))
	cmd.AddCommand(reportsResult(env, newRelayStartCommand(env)))
	cmd.AddCommand(newRelaySuperviseCommand(env))
	cmd.AddCommand(newRelayLaunchCommand(env))
	cmd.AddCommand(reportsResult(env, newRelayStopCommand(env)))
	cmd.AddCommand(reportsResult(env, newRelayDrainCommand(env)))
	cmd.AddCommand(reportsResult(env, newRelayPauseCommand(env)))
	cmd.AddCommand(reportsResult(env, newRelayHandBackCommand(env)))
	cmd.AddCommand(reportsResult(env, newRelayResumeCommand(env)))
	cmd.AddCommand(reportsResult(env, newRelayPermitCommand(env)))
	cmd.AddCommand(reportsResult(env, newRelayIntakeCommand(env)))
	cmd.AddCommand(newRelayTaskCommand(env))
	return cmd
}

func newRelayPermitCommand(env *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "permit <name>",
		Short: "Let a running relay take one more new task past its cap",
		Long: "A relay started with HIVE_MAX_NEW_TASKS stops asking for work after that many new tasks, and " +
			"HIVE_FIX_ONLY starts it in that state; 'hivectl relay status' shows the cap as batch. Permit lets the " +
			"running relay take one more new task without a restart: it asks for work again, and returns once the " +
			"relay has taken the permit (within 15 seconds). Each permit allows one task, and permits do not carry " +
			"over a restart. A relay with no cap has nothing to permit, and permit says so. A drain, pause or " +
			"hand-back in force still holds the relay.",
		Args: argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.runRelayControl(cmd, args[0], "permit", relayInstancePermit)
		},
	}
}

func newRelayTaskCommand(env *commandEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "task",
		Short: "Pause, resume or hand back one task of a running relay by id (#24846 H13)",
		Long: "Acts on the one task named by its task id (see 'hivectl relay status -o json', field tasks), " +
			"leaving the relay's other tasks and its asking for work alone. The task is the relay's primary " +
			"task or one of its parallel fix sessions. Each verb returns once the relay has applied it (within " +
			"15 seconds); a relay older than this hivectl ignores it. pause needs the task's hive to support " +
			"task_pause_v1 and hand-back task_release_v1. A task paused by the relay-wide pause is resumed " +
			"with 'hivectl relay resume'. park (headless relays, hive with task_park_v1) freezes the task, hands " +
			"the relay's slot to new work and keeps the task on the hive's pause clock; unpark needs a free slot. " +
			"Parked tasks live in the relay's memory: a relay restart or a hive reconnect ends them.",
		Example: "  hivectl relay task park acme-opus 3f9c1d\n  hivectl relay task unpark acme-opus 3f9c1d\n  hivectl relay task pause acme-opus 3f9c1d\n  hivectl relay task resume acme-opus 3f9c1d\n  hivectl relay task hand-back acme-opus 3f9c1d",
	}
	for _, v := range []struct{ use, action, short string }{
		{"pause", hivectl.RelayTaskPause, "Freeze one task's agent and tell its hive the task is paused"},
		{"resume", hivectl.RelayTaskResume, "Thaw one paused task"},
		{"hand-back", hivectl.RelayTaskHandBack, "Release one task to the hive for another contributor"},
		{"park", hivectl.RelayTaskPark, "Freeze a headless task and free the relay's slot for new work (#24846 H14)"},
		{"unpark", hivectl.RelayTaskUnpark, "Bring a parked task back; the relay's slot must be free"},
	} {
		cmd.AddCommand(reportsResult(env, &cobra.Command{
			Use:   v.use + " <name> <task-id>",
			Short: v.short,
			Args:  argsExact(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				act := func(ctx context.Context, instance *hivectl.ProfileStore) (bool, error) {
					return relayInstanceTask(ctx, instance, args[1], v.action)
				}
				return env.runRelayControl(cmd, args[0], "task "+v.use, act)
			},
		}))
	}
	return cmd
}

func newRelayIntakeCommand(env *commandEnv) *cobra.Command {
	var stop, resume bool
	var hives []string
	cmd := &cobra.Command{
		Use:   "intake <name> (--stop | --resume) [--hive <hive>]...",
		Short: "Take no new tasks, rework included, from every hive or from named hives (#24846 H9)",
		Long: "Stops a running relay taking new tasks without a restart and without touching profiles.yml. " +
			"While stopped it asks the hive for nothing and declines what the hive pushes anyway, fix-pr rework " +
			"included; a task already running continues. Without --hive it applies to every hive the relay " +
			"serves; --hive (a host or hive URL, repeatable) limits it to those hives. --resume lifts it again, " +
			"and a restart also takes work again. 'hivectl relay status' shows the stop as intake. Unlike drain, " +
			"it can be set per hive and it refuses rework. The command returns once the relay reports it " +
			"(within 15 seconds); a relay older than this hivectl ignores it.",
		Example: "  hivectl relay intake acme-opus --stop\n  hivectl relay intake acme-opus --stop --hive hive.example\n  hivectl relay intake acme-opus --resume",
		Args:    argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if stop == resume {
				return &usageError{message: "pass exactly one of --stop or --resume"}
			}
			act := func(ctx context.Context, instance *hivectl.ProfileStore) (bool, error) {
				return relayInstanceIntake(ctx, instance, stop, hives)
			}
			return env.runRelayControl(cmd, args[0], "intake", act)
		},
	}
	cmd.Flags().BoolVar(&stop, "stop", false, "take no new tasks, rework included")
	cmd.Flags().BoolVar(&resume, "resume", false, "take new tasks again")
	cmd.Flags().StringArrayVar(&hives, "hive", nil, "limit to this hive (host or URL); repeatable")
	return cmd
}

func newRelayStatusCommand(env *commandEnv) *cobra.Command {
	var watch bool
	cmd := &cobra.Command{
		Use:   "status <name>",
		Short: "Show a relay's state, tasks and isolation",
		Long: "Print one snapshot of the relay's status. The one-line form names the primary task and any other " +
			"work the relay holds, a review round or parallel fix included. With --watch, print a new one " +
			"each time it changes, one JSON object per line with -o json, until interrupted.",
		Args: argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.runRelayStatus(cmd, args[0], watch)
		},
	}
	cmd.Flags().BoolVar(&watch, "watch", false, "keep printing the status on every change")
	return cmd
}

func newRelayStartCommand(env *commandEnv) *cobra.Command {
	var quotaReserve, memory, quotaGuard string
	var wait time.Duration
	var count int
	var ignoreMemory, autoUpdate bool
	cmd := &cobra.Command{
		Use:   "start <name>",
		Short: "Start a relay under a detached supervisor and wait for its first status",
		Long: "Start the relay in the background under 'hivectl relay supervise', which owns the launch for the " +
			"whole run (its staging dirs, credential re-staging and sync-back, and cleanup), and return once the " +
			"relay has written its first status. If the supervisor exits first, or --wait runs out, start fails " +
			"and prints the end of the launch log, ~/.config/hive/instances/<name>/relay-launch.log. Starting a " +
			"relay that is already running, or already starting, waits for it and reports no change.\n\n" +
			"--quota-reserve sets this run's quota reserve (the percentage left that holds new work), over the " +
			"one saved with the relay; relay status reports it as quota.reserve_percent.\n\n" +
			"--auto-update turns the launcher's contributor-image auto-update on or off for this saved relay " +
			"(#28142): the choice is saved with the relay, survives restarts, reaches its copies, applies with a " +
			"checkout's launcher and with the built-in one alike, and relay status reports it as auto_update. On " +
			"a newer image the relay finishes what it holds, takes nothing new, and restarts on the new image.\n\n" +
			"The supervisor launches the relay with the launcher of a hive checkout when one resolves — the " +
			"Justfile named by $" + hivectl.RelayLauncherEnv + ", or the nearest one above the working directory, " +
			"with just on PATH — and otherwise with hivectl's own built-in launcher, which runs the contributor " +
			"container from " + hivectl.ContributorImageRef() + " with the same staging and cleanup rules, needing " +
			"no checkout, no just and no node. krun and native (local) relays still need a checkout's launcher.\n\n" +
			"--count N keeps exactly N copies of the relay running: <name>, <name>.2, <name>.3 and so on, each in its " +
			"own container. Run it again with another number to scale. Scaling down stops idle copies first and lets a " +
			"busy copy finish its task; run the command again later to stop that one. Scaling up resumes the copies an " +
			"earlier, lower count drained; a drain asked for with 'relay drain', or by the launcher's image update, is " +
			"left alone — that copy keeps running and counts towards N — and the command names in its warnings the " +
			"copies it puts back to work and the ones it leaves drained. It starts only as many copies as " +
			"fit in the free memory (HIVE_CONTAINER_MEMORY each, 4g by default) unless --ignore-memory is given. The memory " +
			"check works on Linux only, and HIVE_CONTAINER_MEMORY=none turns it off.",
		Args: argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if memory != "" && !hivectl.ValidContainerMemory(memory) {
				return &usageError{message: fmt.Sprintf("invalid --memory %q: must be a size such as 6g or 6144m, or none", memory)}
			}
			switch quotaGuard {
			case "", "ask", "pause", "off":
			default:
				return &usageError{message: fmt.Sprintf("invalid --quota-guard %q: must be ask, pause or off", quotaGuard)}
			}
			// --auto-update is a saved choice, not a per-run one: nil leaves
			// whatever the relay already saved (#28142).
			var choice *bool
			if cmd.Flags().Changed("auto-update") {
				choice = &autoUpdate
			}
			if cmd.Flags().Changed("count") {
				return env.runRelayStartCount(cmd, args[0], quotaReserve, memory, quotaGuard, choice, count, wait, ignoreMemory)
			}
			return env.runRelayStart(cmd, args[0], quotaReserve, memory, quotaGuard, choice, wait)
		},
	}
	cmd.Flags().StringVar(&quotaReserve, "quota-reserve", "", "this run's quota reserve, a whole percentage from 0 to 100")
	cmd.Flags().StringVar(&memory, "memory", "", "memory limit of each container for this start, such as 6g or 6144m, or none (default: $HIVE_CONTAINER_MEMORY, else 4g)")
	cmd.Flags().StringVar(&quotaGuard, "quota-guard", "", "quota guard of this start: ask or pause hold new work when quota is low or cannot be read; off takes work with no quota check (default: $HIVE_CONTRIBUTOR_QUOTA_GUARD, else ask)")
	cmd.Flags().BoolVar(&autoUpdate, "auto-update", false, "save the launcher's contributor-image auto-update choice for this relay: on keeps it current, off pins it (relay status reports it as auto_update)")
	cmd.Flags().DurationVar(&wait, "wait", 10*time.Minute, "how long to wait for the relay's first status")
	cmd.Flags().IntVar(&count, "count", 1, "keep exactly this many copies of the relay running, from 1 to 32")
	cmd.Flags().BoolVar(&ignoreMemory, "ignore-memory", false, "with --count, start copies even when free memory looks too small")
	return cmd
}

func newRelaySuperviseCommand(env *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:    "supervise <name>",
		Short:  "Run a relay's launcher in the foreground and supervise it (run by 'relay start')",
		Hidden: true,
		Long: "Run the relay's launcher and stay until it exits, recording this process in the instance " +
			"directory so 'relay stop' can wait for it and 'relay status' can report it dead. SIGTERM, SIGINT or SIGHUP " +
			"is passed to the launcher, whose cleanup runs before this exits. 'relay start' runs this detached.",
		Args: argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.runRelaySupervise(cmd, args[0])
		},
	}
}

// newRelayLaunchCommand is the built-in checkout-free launcher (#24866):
// the Go twin of the Justfile's contribute-hive container branch. Hidden —
// `relay supervise` runs it; a human reading the launch log can re-run it.
func newRelayLaunchCommand(env *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:    "launch <name>",
		Short:  "Run a relay's contributor container without a hive checkout (run by 'relay supervise')",
		Hidden: true,
		Long: "Project the relay's instance, stage the backend's CLI config into ephemeral directories, run the " +
			"contributor container from " + hivectl.ContributorImageRef() + " and stay until it exits, running the " +
			"credential sync-backs and deleting every staging dir on the way out. `relay supervise` runs this when " +
			"no hive checkout's Justfile resolves; krun and native (local) relays still need a checkout's launcher.",
		Args: argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.runRelayLaunch(cmd, args[0])
		},
	}
}

func newRelayStopCommand(env *commandEnv) *cobra.Command {
	var only bool
	cmd := &cobra.Command{
		Use:   "stop <name>",
		Short: "Stop a relay and wait for it to exit",
		Long: "End the relay and return once it and its container have exited. A container relay is stopped " +
			"with its recorded docker or podman runtime (a krun container is removed); a native relay gets " +
			"SIGTERM, then SIGKILL after 10 seconds. The relay's shutdown drops its hub connection, which " +
			"releases any task it held. Stopping a relay that is not running succeeds. " +
			"Copies started with 'relay start --count' are stopped too; name one copy, such as <name>.2, to stop only that one, " +
			"or pass --only to stop <name> itself and leave its copies running.",
		Args: argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.runRelayStop(cmd, args[0], only)
		},
	}
	cmd.Flags().BoolVar(&only, "only", false, "stop only this relay and leave its copies running")
	return cmd
}

func newRelayDrainCommand(env *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "drain <name>",
		Short: "Stop a relay asking for new work; its current task runs to completion",
		Long: "Ask the running relay to stop asking for new work. Its current task runs to completion, then it " +
			"stays connected and idle until 'hivectl relay resume'. The request is a file the relay owns in its " +
			"instance directory, so it reaches native, container and krun relays alike, and it applies to this " +
			"run of the relay only: a restarted relay is not drained. Draining a drained relay succeeds.",
		Args: argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.runRelayControl(cmd, args[0], "drain", relayInstanceDrain)
		},
	}
}

func newRelayPauseCommand(env *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "pause <name>",
		Short: "Freeze the current task's agent; the relay takes no new work",
		Long: "Ask the running relay to freeze its current task's agent and take no new work, and return once the " +
			"agent has stopped (within 15 seconds). Where the hive supports it the task is reported paused, so the " +
			"hive keeps it for this relay up to its maximum hold (the status's hold_deadline) and then releases it " +
			"to others. 'hivectl relay resume' thaws the agent and the same task continues. A relay with no task " +
			"is paused too, taking no new work. Pausing a paused relay succeeds.",
		Args: argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.runRelayControl(cmd, args[0], "pause", relayInstancePause)
		},
	}
}

func newRelayHandBackCommand(env *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "hand-back <name>",
		Short: "Give the current task back to the hive; the relay stays connected",
		Long: "Ask the running relay to give its current task back to the hive at once, stop its agent, and stay " +
			"connected without taking new work until 'hivectl relay resume'. The hive books no failure and can " +
			"offer the issue to another contributor straight away. Returns once the hive has acknowledged the " +
			"release, or after 15 seconds; the status's hand_back says where it stands. Handing back again " +
			"before a resume succeeds and changes nothing.",
		Args: argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.runRelayControl(cmd, args[0], "hand back", relayInstanceHandBack)
		},
	}
}

func newRelayResumeCommand(env *commandEnv) *cobra.Command {
	return &cobra.Command{
		Use:   "resume <name>",
		Short: "Undo a drain, pause or hand-back; the relay carries on",
		Long: "Withdraw a drain, pause or hand-back request. A paused relay thaws its agent and the same task " +
			"continues; a drained or handed-back relay asks for work again. Resuming a relay with no request succeeds.",
		Args: argsExact(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.runRelayControl(cmd, args[0], "resume", relayInstanceResume)
		},
	}
}

// relayTarget resolves a saved profile or relay name to its display name, the
// hive it serves, its instance directory, and the loaded profile set.
func (e *commandEnv) relayTarget(cmd *cobra.Command, name string) (string, string, *hivectl.ProfileStore, *hivectl.ProfileSet, error) {
	if !validOutput(e.options.output) {
		return "", "", nil, nil, &usageError{message: fmt.Sprintf("invalid --output %q; expected table, json, yaml, or jsonl", e.options.output)}
	}
	deps, err := e.hivesDeps()
	if err != nil {
		return "", "", nil, nil, err
	}
	set, err := loadProfiles(cmd, deps, false)
	if err != nil {
		return "", "", nil, nil, err
	}
	profile, relay := set.FindInstance(name)
	if relay != nil {
		return relay.Name, profile.Hub, deps.store.InstanceStore(relay.Name), set, nil
	}
	if profile != nil {
		return profile.Name, profile.Hub, deps.store.InstanceStore(profile.Name), set, nil
	}
	return "", "", nil, nil, &usageError{message: fmt.Sprintf("no saved hive or relay named %q; see 'hivectl hives list'", name)}
}

func (e *commandEnv) runRelayStatus(cmd *cobra.Command, name string, watch bool) error {
	display, hive, instance, _, err := e.relayTarget(cmd, name)
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	if !watch {
		return e.printRelayStatus(cmd, relayInstanceStatus(ctx, display, hive, instance))
	}
	var last string
	for {
		status := relayInstanceStatus(ctx, display, hive, instance)
		key, _ := json.Marshal(status)
		if string(key) != last {
			last = string(key)
			if err := e.printRelayStatusLine(cmd, status); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(relayWatchInterval):
		}
	}
}

func (e *commandEnv) runRelayStart(cmd *cobra.Command, name, quotaReserve, memory, quotaGuard string, autoUpdate *bool, wait time.Duration) error {
	display, hive, instance, set, err := e.relayTarget(cmd, name)
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	if autoUpdate != nil {
		if err := e.saveRelayAutoUpdate(cmd, display, set, *autoUpdate); err != nil {
			return err
		}
	}
	status, started, err := e.startRelayTarget(ctx, cmd, display, hive, instance, quotaReserve, memory, quotaGuard, wait)
	if err != nil {
		return err
	}
	e.noteChanged(started)
	return e.reportRelayStatus(cmd, status)
}

// saveRelayAutoUpdate persists the --auto-update choice (#28142) on the saved
// hive or relay name resolves to — a copy's base, so the choice reaches every
// copy — and says so on stderr. Unlike --memory or --quota-guard this is a
// saved choice, not a per-run one: it survives restarts and applies however
// the relay is started.
func (e *commandEnv) saveRelayAutoUpdate(cmd *cobra.Command, name string, set *hivectl.ProfileSet, on bool) error {
	// A copy resolves to its base, the saved entry every copy derives from —
	// but a saved name that merely looks like a copy (acme-opus.2) is that
	// entry itself, the precedence FindInstance keeps: a saved name wins.
	if set.IsRelayCopy(name) {
		base, _, _ := hivectl.SplitRelayCopyName(name)
		name = base
	}
	profile, relay := set.FindInstance(name)
	var target **bool
	switch {
	case relay != nil:
		target = &relay.AutoUpdate
	case profile != nil:
		target = &profile.AutoUpdate
	default:
		return &usageError{message: fmt.Sprintf("no saved hive or relay named %q; see 'hivectl hives list'", name)}
	}
	if *target != nil && **target == on {
		return nil
	}
	*target = &on
	deps, err := e.hivesDeps()
	if err != nil {
		return err
	}
	if err := commit(deps, set); err != nil {
		return err
	}
	choice := "off"
	if on {
		choice = "on"
	}
	_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Auto-update: saved %s for relay %s; it applies when the relay (re)starts, and to its copies (#28142)\n", choice, name)
	return nil
}

// startRelayTarget starts one instance and waits for its first status. It is
// the whole of `relay start <name>` and one step of `relay start --count`.
func (e *commandEnv) startRelayTarget(ctx context.Context, cmd *cobra.Command, display, hive string, instance *hivectl.ProfileStore, quotaReserve, memory, quotaGuard string, wait time.Duration) (hivectl.RelayStatusV1, bool, error) {
	var none hivectl.RelayStatusV1
	if quotaReserve != "" {
		if err := (hivectl.QuotaReserve{MinRemainingPct: quotaReserve}).Validate(); err != nil {
			return none, false, &usageError{message: fmt.Sprintf("invalid --quota-reserve %q: must be a whole percentage from 0 to 100", quotaReserve)}
		}
	}
	exe, err := relayExecutable()
	if err != nil {
		return none, false, fmt.Errorf("start relay %s: locate hivectl: %w", display, err)
	}
	launcher := ""
	// An AI client starts `hivectl mcp` in its own project folder, which must
	// not pick the launcher; a Justfile named by the person still counts.
	if ctx.Value(mcpCallKey{}) == nil || os.Getenv(hivectl.RelayLauncherEnv) != "" {
		cwd, _ := os.Getwd()
		launcher, err = hivectl.ResolveRelayLauncher(cwd)
	}
	if err != nil {
		return none, false, fmt.Errorf("start relay %s: %w", display, err)
	}
	if launcher != "" {
		if _, err := relayLookPath("just"); err != nil {
			return none, false, fmt.Errorf("start relay %s: the relay launcher needs just on PATH: %w", display, err)
		}
		// Named before spawning, so a start that fails still says which
		// Justfile it ran; stdout stays the status alone.
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "Relay launcher:", launcher)
	} else {
		// No Justfile resolved: the built-in launcher runs the container
		// (#24866); no checkout, no just, no node needed.
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "Relay launcher: builtin (contributor image "+hivectl.ContributorImageRef()+")")
	}
	status, started, err := relayInstanceStart(ctx, hivectl.RelayStartOptions{
		Name: display, Hive: hive, Instance: instance, Executable: exe,
		Launcher: launcher, QuotaReserve: quotaReserve, Memory: memory, QuotaGuard: quotaGuard, Wait: wait,
	})
	if err != nil {
		return status, started, fmt.Errorf("start relay %s: %w", display, err)
	}
	return status, started, nil
}

// runRelaySupervise runs the launcher `relay start` resolved — `just
// contribute-hive-instance <name>` from a hive checkout, or hivectl's own
// built-in launcher when no Justfile resolves (#24866) — and supervises it
// until it exits.
func (e *commandEnv) runRelaySupervise(cmd *cobra.Command, name string) error {
	display, _, instance, _, err := e.relayTarget(cmd, name)
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	var launch *exec.Cmd
	if os.Getenv(hivectl.RelayLauncherBuiltinEnv) == "builtin" {
		launch, err = e.builtinRelayLauncher(cmd, display)
		if err != nil {
			return err
		}
	} else {
		cwd, _ := os.Getwd()
		launcher, err := hivectl.ResolveRelayLauncher(cwd)
		if err != nil {
			return err
		}
		if launcher == "" {
			launch, err = e.builtinRelayLauncher(cmd, display)
			if err != nil {
				return err
			}
		} else {
			// Fixed binary, argv only, no shell: the Justfile is the
			// operator's own checkout and the name resolved to a saved relay
			// or hive above.
			launch = exec.Command("just", "--justfile", launcher, "--working-directory", filepath.Dir(launcher), // #nosec G204 -- operator-local Justfile and a saved relay name
				"contribute-hive-instance", display)
		}
	}
	launch.Stdout, launch.Stderr = cmd.OutOrStdout(), cmd.ErrOrStderr()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(stop)
	if err := hivectl.SuperviseRelay(ctx, instance, launch, stop); err != nil {
		return fmt.Errorf("relay %s: %w", display, err)
	}
	return nil
}

// builtinRelayLauncher self-executes the built-in checkout-free launcher
// (#24866): the supervisor keeps one machinery for both launchers — the
// launcher is a child process group it can signal and wait for.
func (e *commandEnv) builtinRelayLauncher(cmd *cobra.Command, display string) (*exec.Cmd, error) {
	exe, err := relayExecutable()
	if err != nil {
		return nil, fmt.Errorf("locate hivectl for the relay launcher: %w", err)
	}
	// Fixed argv, no shell: this binary and a name that resolved to a saved
	// relay or hive above.
	return exec.Command(exe, "relay", "launch", display), nil // #nosec G204 -- this binary, validated relay name
}

// runRelayLaunch runs the built-in checkout-free launcher in the foreground:
// project, stage, run the contributor container, wait, clean up (#24866).
func (e *commandEnv) runRelayLaunch(cmd *cobra.Command, name string) error {
	display, _, instance, _, err := e.relayTarget(cmd, name)
	if err != nil {
		return err
	}
	deps, err := e.hivesDeps()
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := relayInstanceLaunch(ctx, hivectl.RelayLaunchConfig{
		Name: display, Root: deps.store, Instance: instance,
		Stdout: cmd.OutOrStdout(), Stderr: cmd.ErrOrStderr(),
	}); err != nil {
		if errors.Is(err, hivectl.ErrRelayLaunchSignalled) {
			// The launcher was stopped by a signal and cleaned up after
			// itself, as the Justfile's stop_container_on_signal does; its
			// exit status is the stop, not a failure.
			return err
		}
		return fmt.Errorf("launch relay %s: %w", display, err)
	}
	return nil
}

func (e *commandEnv) runRelayStop(cmd *cobra.Command, name string, only bool) error {
	display, hive, instance, _, err := e.relayTarget(cmd, name)
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	copiesStopped := false
	if !only {
		copiesStopped, err = e.stopRelayCopies(ctx, cmd, display)
		if err != nil {
			return err
		}
	}
	stopped, err := relayInstanceStop(ctx, instance)
	if err != nil {
		return fmt.Errorf("stop relay %s: %w", display, err)
	}
	if err := e.forgetStoppedRelayCopy(cmd, display); err != nil {
		return err
	}
	e.noteChanged(stopped > 0 || copiesStopped)
	return e.reportRelayStatus(cmd, relayInstanceStatus(ctx, display, hive, instance))
}

// runRelayControl runs drain, pause, hand-back or resume and reports the
// resulting status.
func (e *commandEnv) runRelayControl(cmd *cobra.Command, name, verb string, act func(context.Context, *hivectl.ProfileStore) (bool, error)) error {
	display, hive, instance, _, err := e.relayTarget(cmd, name)
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	changed, err := act(ctx, instance)
	if err != nil {
		return fmt.Errorf("%s relay %s: %w", verb, display, err)
	}
	e.noteChanged(changed)
	return e.reportRelayStatus(cmd, relayInstanceStatus(ctx, display, hive, instance))
}

// reportRelayStatus prints a state-changing verb's resulting status: as the
// result object's data in a structured format, as one line otherwise.
func (e *commandEnv) reportRelayStatus(cmd *cobra.Command, status hivectl.RelayStatusV1) error {
	if e.result != nil {
		e.result.data = status
		_, err := fmt.Fprintln(cmd.OutOrStdout(), relayStatusLine(status))
		return err
	}
	return e.printRelayStatus(cmd, status)
}

func (e *commandEnv) printRelayStatus(cmd *cobra.Command, status hivectl.RelayStatusV1) error {
	if e.options.output == "table" {
		_, err := fmt.Fprintln(cmd.OutOrStdout(), relayStatusLine(status))
		return err
	}
	return e.print(cmd, status)
}

// printRelayStatusLine is the --watch form: JSON is always one object per line.
func (e *commandEnv) printRelayStatusLine(cmd *cobra.Command, status hivectl.RelayStatusV1) error {
	switch e.options.output {
	case "json", "jsonl":
		return json.NewEncoder(cmd.OutOrStdout()).Encode(status)
	default:
		return e.printRelayStatus(cmd, status)
	}
}

// relayStatusLine is the one-line human summary.
func relayStatusLine(s hivectl.RelayStatusV1) string {
	parts := []string{s.Name + ": " + s.State}
	if s.Reason != "" {
		parts[0] += " (" + s.Reason + ")"
	}
	if s.Task != nil {
		task := "task"
		if s.Task.Repo != "" {
			task += " " + s.Task.Repo
		}
		if s.Task.Number != nil {
			task += fmt.Sprintf("#%d", *s.Task.Number)
		}
		if s.Task.ID != "" {
			task += " [" + s.Task.ID + "]"
		}
		parts = append(parts, task)
	}
	for _, t := range s.Tasks {
		if s.Task != nil && s.Task.ID != "" && t.ID == s.Task.ID {
			continue
		}
		held := t.Role
		if held == "" {
			held = "task"
		}
		held = strings.ReplaceAll(held, "_", " ")
		if t.Repo != "" {
			held += " " + t.Repo
		}
		if t.Number != nil {
			held += fmt.Sprintf("#%d", *t.Number)
		}
		if t.State != "" {
			held += " " + t.State
		}
		parts = append(parts, held)
	}
	if s.Isolation != nil {
		iso := s.Isolation.Runtime
		if s.Isolation.Mode != "" {
			iso += "/" + s.Isolation.Mode
		}
		parts = append(parts, iso)
	}
	if s.AutoUpdate {
		parts = append(parts, "auto-update on")
	}
	if s.Hive != "" {
		parts = append(parts, s.Hive)
	}
	return strings.Join(parts, " · ")
}
