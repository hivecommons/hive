package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/kubejob"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/meetings/quorumproc"
)

// withQuorumPodSupervisor replaces the pod-mode supervisor seam for one test.
func withQuorumPodSupervisor(t *testing.T, fn func(context.Context, *config.Config, *slog.Logger) (quorumSupervisor, error)) {
	t.Helper()
	prev := newQuorumPodSupervisor
	newQuorumPodSupervisor = fn
	t.Cleanup(func() { newQuorumPodSupervisor = prev })
}

// withQuorumPodStarter replaces the pod runner seam for one test.
func withQuorumPodStarter(t *testing.T, starter quorumPodStarter) {
	t.Helper()
	prev := newQuorumPodStarter
	newQuorumPodStarter = func() quorumPodStarter { return starter }
	t.Cleanup(func() { newQuorumPodStarter = prev })
}

// withQuorumPodKubernetes pins the pod mode's Kubernetes requirement.
func withQuorumPodKubernetes(t *testing.T, on bool) {
	t.Helper()
	prev := quorumPodOnKubernetes
	quorumPodOnKubernetes = func() bool { return on }
	t.Cleanup(func() { quorumPodOnKubernetes = prev })
}

// quorumPodWireCfg is a config whose meetings are on in pod mode.
func quorumPodWireCfg() *config.Config {
	return &config.Config{
		HiveID:   "spoke-42",
		Meetings: config.MeetingsConfig{Enabled: true, Quorum: config.MeetingsQuorumConfig{Mode: config.MeetingsQuorumModePod}},
	}
}

func TestWireMeetingsPodModeStartsPodSupervisor(t *testing.T) {
	fake := &fakeQuorumSup{}
	withQuorumPodSupervisor(t, func(_ context.Context, got *config.Config, _ *slog.Logger) (quorumSupervisor, error) {
		if got.HiveID != "spoke-42" {
			t.Fatalf("the pod supervisor must get the config, hive id %q", got.HiveID)
		}
		return fake, nil
	})
	// The child constructor must never be reached: pod mode never falls
	// back to the child process.
	withQuorumSupervisor(t, func(quorumproc.Options) (quorumSupervisor, error) {
		t.Fatal("pod mode must not build the child supervisor")
		return nil, nil
	})
	sup := wireMeetings(context.Background(), quorumPodWireCfg(), slog.New(slog.DiscardHandler))
	if sup == nil || !fake.started {
		t.Fatal("pod mode must wire and start the pod supervisor")
	}
}

func TestWireMeetingsPodModeNeverFallsBack(t *testing.T) {
	withQuorumPodSupervisor(t, func(context.Context, *config.Config, *slog.Logger) (quorumSupervisor, error) {
		return nil, errors.New("no namespace")
	})
	withQuorumSupervisor(t, func(quorumproc.Options) (quorumSupervisor, error) {
		t.Fatal("a failed pod supervisor must not fall back to the child")
		return nil, nil
	})
	if sup := wireMeetings(context.Background(), quorumPodWireCfg(), slog.New(slog.DiscardHandler)); sup != nil {
		t.Fatal("a construction error must leave meetings unwired")
	}
	startFails := &fakeQuorumSup{startErr: errors.New("admission denied")}
	withQuorumPodSupervisor(t, func(context.Context, *config.Config, *slog.Logger) (quorumSupervisor, error) {
		return startFails, nil
	})
	if sup := wireMeetings(context.Background(), quorumPodWireCfg(), slog.New(slog.DiscardHandler)); sup != nil || !startFails.stopped {
		t.Fatal("a start error must stop and drop the pod supervisor")
	}
}

func TestQuorumPodSupervisorRequiresKubernetes(t *testing.T) {
	withQuorumPodKubernetes(t, false)
	withQuorumPodStarter(t, starterFunc(func(context.Context, kubejob.QuorumPodOptions) (*kubejob.QuorumPod, error) {
		t.Fatal("the pod runner must not be built off Kubernetes")
		return nil, nil
	}))
	_, err := quorumPodSupervisor(context.Background(), quorumPodWireCfg(), slog.New(slog.DiscardHandler))
	if err == nil || !strings.Contains(err.Error(), "requires Kubernetes") {
		t.Fatalf("off Kubernetes the mode must be refused, got %v", err)
	}
}

func TestQuorumPodOptionsMapConfig(t *testing.T) {
	dir := t.TempDir()
	vexa := filepath.Join(dir, "vexa")
	if err := os.WriteFile(vexa, []byte("tenant\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	discord := filepath.Join(dir, "discord")
	if err := os.WriteFile(discord, []byte("bot-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := quorumPodWireCfg()
	cfg.Meetings.Vexa = config.MeetingsVexaConfig{URL: "https://vexa/", APIKeyFile: vexa}
	cfg.Meetings.Discord = config.MeetingsDiscordConfig{TokenFile: discord}
	cfg.Meetings.Quorum.Pod = config.MeetingsQuorumPodConfig{
		Resources:    config.SandboxJobResources{Requests: map[string]string{"cpu": "500m"}},
		NodeSelector: map[string]string{"pool": "meetings"},
		Tolerations:  []config.SandboxJobToleration{{Key: "noise", Operator: "Exists"}},
	}
	opts := quorumPodOptions(context.Background(), cfg, slog.New(slog.DiscardHandler))
	if opts.ID != "spoke-42" {
		t.Fatalf("the Job name's id is the hive id, got %q", opts.ID)
	}
	if opts.VexaAPIKey != "tenant" || opts.VexaURL != "https://vexa" || opts.DiscordToken != "bot-token" {
		t.Fatalf("credentials must resolve as the child's do: vexa key set=%v url=%q discord set=%v",
			opts.VexaAPIKey != "", opts.VexaURL, opts.DiscordToken != "")
	}
	if opts.Resources.Requests["cpu"] != "500m" || opts.NodeSelector["pool"] != "meetings" {
		t.Fatalf("scheduling must pass through: %+v %+v", opts.Resources, opts.NodeSelector)
	}
	if len(opts.Tolerations) != 1 || opts.Tolerations[0].Key != "noise" || opts.Tolerations[0].Operator != "Exists" {
		t.Fatalf("tolerations must pass through: %+v", opts.Tolerations)
	}
}

func TestQuorumPodStartFuncWrapsRunner(t *testing.T) {
	opts := kubejob.QuorumPodOptions{ID: "x"}
	var got kubejob.QuorumPodOptions
	start := quorumPodStartFunc(starterFunc(func(_ context.Context, o kubejob.QuorumPodOptions) (*kubejob.QuorumPod, error) {
		got = o
		return nil, errors.New("admission policy outdated")
	}), opts)
	if _, err := start(context.Background()); err == nil || !strings.Contains(err.Error(), "admission policy outdated") {
		t.Fatalf("a start error must surface, got %v", err)
	}
	if got.ID != "x" {
		t.Fatalf("the starter must receive the options, got %+v", got)
	}
	// A started pod becomes one supervised instance. Exited is not checked: a
	// zero QuorumPod has no exit channel, only a real start makes one.
	withQuorumPodStarter(t, starterFunc(func(context.Context, kubejob.QuorumPodOptions) (*kubejob.QuorumPod, error) {
		return &kubejob.QuorumPod{}, nil
	}))
	inst, err := quorumPodStartFunc(newQuorumPodStarter(), opts)(context.Background())
	if err != nil || inst == nil || inst.Stop == nil {
		t.Fatalf("a started pod must become an instance, got %+v (%v)", inst, err)
	}
}

// starterFunc adapts a function to the quorumPodStarter interface.
type starterFunc func(context.Context, kubejob.QuorumPodOptions) (*kubejob.QuorumPod, error)

func (f starterFunc) StartQuorumPod(ctx context.Context, opts kubejob.QuorumPodOptions) (*kubejob.QuorumPod, error) {
	return f(ctx, opts)
}

func TestStartLeftoverQuorumJobRemovalSkippedInPodMode(t *testing.T) {
	// Neutralize the meetings env overrides so the config fields decide.
	t.Setenv(config.MeetingsEnabledEnv, "")
	t.Setenv(config.MeetingsQuorumModeEnv, "")
	var calls atomic.Int32
	prev := newQuorumJobRemover
	newQuorumJobRemover = func() quorumJobRemover {
		calls.Add(1)
		return fakeQuorumJobRemover{}
	}
	t.Cleanup(func() { newQuorumJobRemover = prev })

	// Pod mode on: the pod start's takeover owns the hive-quorum-* Jobs, so
	// the boot cleanup must stand down.
	startLeftoverQuorumJobRemoval(context.Background(), quorumPodWireCfg(), nil, slog.New(slog.DiscardHandler))
	// Child mode (the default), meetings off and no config still reap: only
	// the three below may start the remover.
	child := quorumPodWireCfg()
	child.Meetings.Quorum.Mode = config.MeetingsQuorumModeChild
	startLeftoverQuorumJobRemoval(context.Background(), child, nil, slog.New(slog.DiscardHandler))
	off := quorumPodWireCfg()
	off.Meetings.Enabled = false
	startLeftoverQuorumJobRemoval(context.Background(), off, nil, slog.New(slog.DiscardHandler))
	startLeftoverQuorumJobRemoval(context.Background(), nil, nil, slog.New(slog.DiscardHandler))

	deadline := time.Now().Add(2 * time.Second)
	for calls.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	// Give a wrongly spawned pod-mode goroutine time to land too.
	time.Sleep(50 * time.Millisecond)
	if got := calls.Load(); got != 3 {
		t.Fatalf("the cleanup must run for every non-pod boot and stand down in pod mode (want 3, got %d)", got)
	}
}
