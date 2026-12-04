package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/hivecommons/hive/pkg/datajanitor"
	"github.com/hivecommons/hive/pkg/surgery"
)

// configSurgerySubcommand is the break-glass config-surgery flow (#21167):
//
//	hive config-surgery status
//	hive config-surgery begin
//	hive config-surgery restore
//	hive config-surgery run [flags] -- <command> [args...]
//	hive config-surgery watch [-once]
//
// It replaces the ad-hoc "scale the Deployment to 0, start a pod that sleeps,
// edit /data, scale back up by hand" flow. Begin records the current replica
// count in a durable marker on the data volume AND on the Deployment
// annotations before draining; run always restores in a defer; watch is the
// independent restore path that survives the drained process (a CronJob reads
// the Deployment annotations and scales back after the surgery window).
// `pkg/surgery` holds the shared logic. RBAC: hive-sa's hive-self-upgrade Role
// grants get/patch on deployments and deployments/scale.
const configSurgerySubcommand = "config-surgery"

func runConfigSurgery(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printConfigSurgeryUsage(stderr)
		return 2
	}
	switch args[0] {
	case "status":
		return runSurgeryStatus(args[1:], stdout, stderr)
	case "begin":
		return runSurgeryBegin(args[1:], stdout, stderr)
	case "restore":
		return runSurgeryRestore(args[1:], stdout, stderr)
	case "run":
		return runSurgeryRun(args[1:], stdout, stderr)
	case "watch":
		return runSurgeryWatch(args[1:], stdout, stderr)
	case "-h", "--help", "help":
		printConfigSurgeryUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "hive %s: unknown subcommand %q\n", configSurgerySubcommand, args[0])
		printConfigSurgeryUsage(stderr)
		return 2
	}
}

func printConfigSurgeryUsage(w io.Writer) {
	fmt.Fprintf(w, `usage: hive %[1]s <status|begin|restore|run|watch> [flags] [-- command...]

Break-glass config surgery with a durable, automatic restore.

  status    print the pending surgery marker, if any
  begin     record the current replica count, then scale the Deployment to 0
  restore   return the Deployment to the recorded count (idempotent)
  run       begin, run the command, then always restore
  watch     restore a drained hive whose surgery process is gone (run this on
            a schedule, outside the hive Deployment)

`+"`watch`"+` reads the restore target from the Deployment annotations that
`+"`begin`"+` writes, so it needs no data volume and survives the hive, the
hub and the surgery pod being down. It acts only after the recorded window.

flags:
  -deployment string   Deployment to drain (default %q)
  -namespace string    namespace (default: this pod's service-account namespace)
  -data string         hive data volume holding the marker (default %q)
  -window duration     expected surgery window (default %s)
  -once                (watch) one pass, then exit
  -interval duration   (watch) pause between passes (default 1m)
`, configSurgerySubcommand, surgery.DefaultDeployment, datajanitor.DefaultDataRoot, surgery.DefaultWindow)
}

type surgeryFlags struct {
	deployment string
	namespace  string
	dataDir    string
	window     time.Duration
}

func newSurgeryFlagSet(name string, stderr io.Writer) (*flag.FlagSet, *surgeryFlags) {
	fs := flag.NewFlagSet(configSurgerySubcommand+" "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	f := &surgeryFlags{}
	fs.StringVar(&f.deployment, "deployment", surgery.DefaultDeployment, "Deployment to drain")
	fs.StringVar(&f.namespace, "namespace", "", "namespace (default: this pod's service-account namespace)")
	fs.StringVar(&f.dataDir, "data", datajanitor.DefaultDataRoot, "hive data volume holding the surgery marker")
	fs.DurationVar(&f.window, "window", surgery.DefaultWindow, "expected surgery window")
	return fs, f
}

func (f *surgeryFlags) scaler() (*surgery.K8sScaler, error) {
	if f.namespace == "" {
		s, err := surgery.NewInClusterScaler(f.deployment)
		if err != nil {
			return nil, fmt.Errorf("not running in a cluster; pass -namespace: %w", err)
		}
		return s, nil
	}
	return &surgery.K8sScaler{Deployment: f.deployment, Namespace: f.namespace}, nil
}

func (f *surgeryFlags) options(scaler *surgery.K8sScaler) surgery.Options {
	opts := surgery.DefaultOptions()
	opts.Deployment = f.deployment
	opts.Namespace = scaler.Namespace
	opts.Window = f.window
	return opts
}

func (f *surgeryFlags) controller() (*surgery.Controller, error) {
	scaler, err := f.scaler()
	if err != nil {
		return nil, err
	}
	return surgery.NewController(surgery.NewFileStore(f.dataDir), scaler, f.options(scaler)), nil
}

// newWatchdog is a var so a test can supply a scaler without a cluster. In
// production it builds the in-cluster scaler and the marker store; the watchdog
// does not need the volume, but reads the marker when the path is available.
var newWatchdog = func(f *surgeryFlags) (*surgery.Watchdog, error) {
	scaler, err := f.scaler()
	if err != nil {
		return nil, err
	}
	return surgery.NewWatchdog(scaler, surgery.NewFileStore(f.dataDir), f.options(scaler)), nil
}

func runSurgeryStatus(args []string, stdout, stderr io.Writer) int {
	fs, f := newSurgeryFlagSet("status", stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	store := surgery.NewFileStore(f.dataDir)
	m, err := store.Load()
	if err != nil {
		fmt.Fprintf(stderr, "hive %s status: %v\n", configSurgerySubcommand, err)
		return 1
	}
	if m == nil {
		fmt.Fprintf(stdout, "no pending config surgery (%s absent)\n", store.Path())
		return 0
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(m)
	return 0
}

func runSurgeryBegin(args []string, stdout, stderr io.Writer) int {
	fs, f := newSurgeryFlagSet("begin", stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "hive %s begin: unexpected arguments %v\n", configSurgerySubcommand, fs.Args())
		return 2
	}
	c, err := f.controller()
	if err != nil {
		fmt.Fprintf(stderr, "hive %s begin: %v\n", configSurgerySubcommand, err)
		return 1
	}
	m, err := c.Begin(context.Background())
	if err != nil {
		fmt.Fprintf(stderr, "hive %s begin: %v\n", configSurgerySubcommand, err)
		if errors.Is(err, surgery.ErrSurgeryPending) {
			fmt.Fprintf(stderr, "run `hive %s restore` to finish the pending surgery first\n", configSurgerySubcommand)
		}
		return 1
	}
	fmt.Fprintf(stdout, "surgery %s: %s/%s drained, prior replicas %d, window ends %s\n",
		m.ID, m.Namespace, m.Deployment, m.PriorReplicas, m.WindowEnd.UTC().Format(time.RFC3339))
	fmt.Fprintf(stdout, "restore with `hive %s restore` when the edit is done\n", configSurgerySubcommand)
	return 0
}

func runSurgeryRestore(args []string, stdout, stderr io.Writer) int {
	fs, f := newSurgeryFlagSet("restore", stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "hive %s restore: unexpected arguments %v\n", configSurgerySubcommand, fs.Args())
		return 2
	}
	c, err := f.controller()
	if err != nil {
		fmt.Fprintf(stderr, "hive %s restore: %v\n", configSurgerySubcommand, err)
		return 1
	}
	scaled, err := c.Restore(context.Background())
	if err != nil {
		fmt.Fprintf(stderr, "hive %s restore: %v\n", configSurgerySubcommand, err)
		fmt.Fprintf(stderr, "the marker was kept; fix the cluster access and retry, or scale manually:\n")
		fmt.Fprintf(stderr, "  kubectl -n <namespace> scale deployment/%s --replicas=<prior>\n", f.deployment)
		return 1
	}
	if scaled {
		fmt.Fprintln(stdout, "hive restored to its prior replica count")
	} else {
		fmt.Fprintln(stdout, "nothing to restore (no pending marker, or the hive was already running)")
	}
	return 0
}

// signalContext returns a context cancelled on SIGINT/SIGTERM. A var so tests
// need no real signals.
var signalContext = func() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
}

func runSurgeryRun(args []string, stdout, stderr io.Writer) int {
	fs, f := newSurgeryFlagSet("run", stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	argv := fs.Args()
	if len(argv) == 0 {
		fmt.Fprintf(stderr, "hive %s run: a command is required, e.g. `hive %s run -- sh -c '...'`\n",
			configSurgerySubcommand, configSurgerySubcommand)
		return 2
	}
	c, err := f.controller()
	if err != nil {
		fmt.Fprintf(stderr, "hive %s run: %v\n", configSurgerySubcommand, err)
		return 1
	}
	ctx, cancel := signalContext()
	defer cancel()
	err = surgery.Run(ctx, c, func(ctx context.Context) error {
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Stdin = os.Stdin
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		return cmd.Run()
	})
	if err != nil {
		fmt.Fprintf(stderr, "hive %s run: %v\n", configSurgerySubcommand, err)
		return 1
	}
	return 0
}

// surgeryAlertExitCode is what `watch -once` returns when a Deployment is at 0
// replicas with no recorded restore target. A CronJob treats a non-zero exit as
// a failed Job, which is the alert.
const surgeryAlertExitCode = 3

func runSurgeryWatch(args []string, stdout, stderr io.Writer) int {
	fs, f := newSurgeryFlagSet("watch", stderr)
	once := fs.Bool("once", false, "run one pass and exit")
	interval := fs.Duration("interval", time.Minute, "pause between passes")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "hive %s watch: unexpected arguments %v\n", configSurgerySubcommand, fs.Args())
		return 2
	}
	if *interval <= 0 {
		fmt.Fprintf(stderr, "hive %s watch: -interval must be positive\n", configSurgerySubcommand)
		return 2
	}
	wd, err := newWatchdog(f)
	if err != nil {
		fmt.Fprintf(stderr, "hive %s watch: %v\n", configSurgerySubcommand, err)
		return 1
	}
	ctx, cancel := signalContext()
	defer cancel()
	for {
		obs, err := wd.Check(ctx)
		if err != nil {
			fmt.Fprintf(stderr, "hive %s watch: %v\n", configSurgerySubcommand, err)
			return 1
		}
		fmt.Fprintf(stdout, "%s: %s/%s replicas=%d prior=%d action=%s",
			configSurgerySubcommand, obs.Namespace, obs.Deployment,
			obs.Replicas, obs.PriorReplicas, obs.Action)
		if obs.Detail != "" {
			fmt.Fprintf(stdout, " (%s)", obs.Detail)
		}
		fmt.Fprintln(stdout)
		if obs.Action == surgery.WatchAlert {
			fmt.Fprintf(stderr, "ALERT: %s/%s is at %d replicas with no recorded restore target\n",
				obs.Namespace, obs.Deployment, obs.Replicas)
			if *once {
				return surgeryAlertExitCode
			}
		}
		if *once {
			return 0
		}
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(*interval):
		}
	}
}
