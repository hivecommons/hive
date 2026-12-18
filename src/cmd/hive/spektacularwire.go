package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux/pushbroker"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/planengine"
	// Linking the engine packages registers them: spektacular is the default
	// (runs.engine unset), openspec and speckit are optional selections.
	_ "github.com/hivecommons/hive/pkg/openspec"
	_ "github.com/hivecommons/hive/pkg/speckit"
	_ "github.com/hivecommons/hive/pkg/spektacular"
)

// wireSpektacularRunner installs the Spektacular stage runner on the
// dashboard server when runs.spektacular.enabled is set
// (hivecommons/hive#8303). It is the one place the two worlds meet:
// pkg/dashboard exposes its lease registry as primitives and never imports
// pkg/spektacular (its internal-import ratchet), and pkg/spektacular takes
// that registry through an interface. It reports whether a runner was
// installed; with the feature off (the default) nothing is constructed and
// no Spektacular process is ever started.
func wireSpektacularRunner(cfg *config.Config, srv *dashboard.Server, logger *slog.Logger) bool {
	return wireSpektacularRunnerWithCloneAuth(cfg, srv, logger, nil)
}

func wireSpektacularRunnerWithCloneAuth(cfg *config.Config, srv *dashboard.Server, logger *slog.Logger, cloneAuth dashboard.SpekHubCloneAuth) bool {
	return wirePlanningEngine(cfg, srv, logger, cloneAuth, true)
}

// wirePlanningEngine builds the planning engine selected by runs.engine
// (ADR-0021), probes it, publishes the probe through SetSpektacularStatus and
// installs the stage observer when the selected engine's block is enabled.
// With runs.engine unset that is exactly runs.spektacular.enabled. An unknown
// engine installs no runner and never falls back to another engine.
//
// The hub executor install step is optional so rewireSpektacular's keep path
// (hivecommons/hive#10069) can rebuild the stage runner and re-probe without
// installing a new executor — doing so would swap out the kept one and stop
// it via dashboard.Server.SetStageExecutor's old-vs-new comparison, even
// though the swap is immediately reverted.
func wirePlanningEngine(cfg *config.Config, srv *dashboard.Server, logger *slog.Logger, cloneAuth dashboard.SpekHubCloneAuth, installExecutor bool) bool {
	if cfg == nil || srv == nil || !cfg.Runs.PlanningEngineEnabled() {
		return false
	}
	name := cfg.Runs.EngineOrDefault()
	build, ok := planengine.Lookup(name)
	if !ok {
		srv.SetStageRunner(nil)
		if logger != nil {
			logger.Error("[planengine] unknown runs.engine; no stage runner installed",
				"engine", name, "registered", strings.Join(planengine.Names(), ", "))
		}
		return false
	}
	engine, err := build(cfg.Runs, logger)
	if err != nil || engine == nil {
		srv.SetStageRunner(nil)
		if logger != nil {
			logger.Error("[planengine] engine build failed; no stage runner installed", "engine", name, "error", err)
		}
		return false
	}
	binary := planningEngineBinary(cfg.Runs)
	probe, err := engine.Probe(context.Background())
	srv.SetSpektacularStatus(dashboard.FrontendSpektacular{Engine: engine.Name(), Present: probe.Present, Version: probe.Version, Binary: probe.Binary})
	if logger != nil {
		if err != nil || !probe.Present {
			// The observer is still installed (ADR-0021 AC-4(b)) so stages
			// are picked up once the binary appears; until then the hub
			// executor fails each stage it would launch with this reason
			// rather than running an agent that cannot drive it.
			logger.Error("[spektacular] binary not available; run stages will fail until it is installed",
				"binary", binary, "error", err)
		} else {
			logger.Info("[spektacular] binary detected", "binary", probe.Binary, "version", probe.Version)
		}
	}
	srv.SetStageRunner(&planEngineObserver{runner: &planengine.Runner{
		Engine:   engine,
		Poll:     planningEnginePoll(cfg.Runs),
		Registry: planengine.NewLeaseRegistryAdapter(srv, engine),
		Logger:   logger,
	}})
	// The hub executor is Spektacular-specific: its stage prompts drive the
	// spektacular CLI's workflow verbs, which the optional engines do not
	// have. Selecting another engine installs the observer only; authoring
	// for those engines stays with the relay/contributor path.
	if installExecutor && name == config.RunsEngineSpektacular && cfg.Runs.Spektacular.HubExecutorEnabled() {
		backend := cfg.Runs.Spektacular.HubExecutor.BackendOrDefault(defaultAgentBackend(cfg))
		exec := dashboard.NewSpekHubExecutor(srv, cfg.Runs, backend, "", cloneAuth, logger)
		srv.SetStageExecutor(exec)
		if logger != nil {
			logger.Info("[spektacular] hub executor installed",
				"identity", exec.Identity,
				"backend", exec.Backend,
				"max_concurrent", cfg.Runs.Spektacular.HubExecutor.MaxConcurrentOrDefault(),
				"max_stage_retries", cfg.Runs.MaxStageRetriesOrDefault())
		}
	}
	if logger != nil {
		logger.Info("[spektacular] stage runner installed",
			"engine", engine.Name(),
			"binary", binary,
			"poll", planningEnginePoll(cfg.Runs).String())
	}
	return true
}

// planningEnginePoll returns the selected engine's poll cadence. The speckit
// engine answers from the documented project state rather than a CLI verb,
// but the cadence is still the observer's concern and comes from its block.
func planningEnginePoll(runs config.RunsConfig) time.Duration {
	switch runs.EngineOrDefault() {
	case config.RunsEngineOpenSpec:
		return runs.OpenSpec.PollInterval()
	case config.RunsEngineSpecKit:
		return runs.SpecKit.PollInterval()
	default:
		return runs.Spektacular.PollInterval()
	}
}

// planningEngineBinary returns the selected engine's configured executable,
// for the boot log lines that name what the probe looked for.
func planningEngineBinary(runs config.RunsConfig) string {
	switch runs.EngineOrDefault() {
	case config.RunsEngineOpenSpec:
		return runs.OpenSpec.BinaryOrDefault()
	case config.RunsEngineSpecKit:
		return runs.SpecKit.BinaryOrDefault()
	default:
		return runs.Spektacular.BinaryOrDefault()
	}
}

// planEngineObserver adapts the planengine observer to the dashboard's
// StageRunner (Tick without a result; the observer logs its own result).
type planEngineObserver struct {
	runner *planengine.Runner
}

func (o *planEngineObserver) Tick(ctx context.Context, now time.Time) {
	o.runner.Tick(ctx, now)
}

// spektacularRewireMu serializes live rewires: two dashboard saves racing
// must not interleave their runner/executor swaps.
var spektacularRewireMu sync.Mutex

// rewireSpektacular re-applies runs.spektacular from the live config after a
// dashboard edit (#9172). The runner only carries config, so it is always
// rebuilt; the binary is re-probed so the Extensions card shows what is now
// installed. The hub executor is different: while it is running a stage it
// owns the in-flight bookkeeping that keeps that stage's lease alive and its
// worktree unswept, so a busy executor whose settings changed is never swapped
// out from under the stage. Then nothing is touched and false is returned; the
// dashboard retries on every stage worker tick until the executor is idle. An
// executor whose settings did not change is kept as is.
func rewireSpektacular(cfg *config.Config, srv *dashboard.Server, logger *slog.Logger, cloneAuth dashboard.SpekHubCloneAuth) bool {
	if cfg == nil || srv == nil {
		return false
	}
	spektacularRewireMu.Lock()
	defer spektacularRewireMu.Unlock()

	current := srv.StageExecutor()
	keepExecutor := false
	if current != nil {
		if spekExecutorUpToDate(current, cfg) {
			keepExecutor = true
		} else if current.Status().Running > 0 {
			if logger != nil {
				logger.Info("[spektacular] config change deferred until the hub executor's running stage finishes",
					"running", current.Status().Running)
			}
			return false
		}
	}

	if !cfg.Runs.PlanningEngineEnabled() {
		srv.SetStageRunner(nil)
		srv.SetStageExecutor(nil)
		srv.ClearSpektacularStatus()
		if logger != nil {
			logger.Info("[spektacular] stage runner removed (" + cfg.Runs.PlanningEngineSetting() + " is off)")
		}
		return true
	}
	if keepExecutor {
		// Rebuild the runner and re-probe the binary only; installing a new
		// executor here would swap the kept one out from under itself and
		// stop it, even though the swap is reverted right after
		// (hivecommons/hive#10069). Leaving it alone keeps its held
		// generations and activity — and keeps it running.
		wirePlanningEngine(cfg, srv, logger, cloneAuth, false)
	} else {
		srv.SetStageExecutor(nil)
		wireSpektacularRunnerWithCloneAuth(cfg, srv, logger, cloneAuth)
	}
	return true
}

// spekExecutorUpToDate reports whether the installed executor was built from
// the same settings the live config would build it from now.
func spekExecutorUpToDate(current dashboard.StageExecutor, cfg *config.Config) bool {
	exec, ok := current.(*dashboard.SpekHubExecutor)
	if !ok || !cfg.Runs.Spektacular.Enabled || !cfg.Runs.Spektacular.HubExecutorEnabled() {
		return false
	}
	want := dashboard.NewSpekHubExecutor(nil, cfg.Runs, cfg.Runs.Spektacular.HubExecutor.BackendOrDefault(defaultAgentBackend(cfg)), "", nil, nil)
	return exec.Backend == want.Backend && exec.Model == want.Model && exec.Identity == want.Identity &&
		reflect.DeepEqual(exec.Config, cfg.Runs)
}

func spektacularCloneAuth(minter pushbroker.TokenMinter) dashboard.SpekHubCloneAuth {
	if minter == nil {
		return nil
	}
	return func(ctx context.Context, repo, dir string) ([]string, string, func(), error) {
		token, err := minter.MintPushToken(ctx, repo)
		if err != nil {
			return nil, "", func() {}, err
		}
		if strings.TrimSpace(token) == "" {
			return nil, "", func() {}, errors.New("empty clone token")
		}
		path := filepath.Join(dir, dashboard.SpekHubCloneCredentialFilePrefix+strings.NewReplacer("/", "-", "#", "-").Replace(strings.TrimSpace(repo))+"-"+strconv.FormatInt(time.Now().UnixNano(), 10))
		if err := os.WriteFile(path, []byte("https://x-access-token:"+token+"@github.com\n"), 0o600); err != nil {
			return nil, "", func() {}, err
		}
		return []string{"-c", "credential.helper=store --file=" + path}, token, func() { _ = os.Remove(path) }, nil
	}
}

func defaultAgentBackend(cfg *config.Config) string {
	if cfg != nil {
		names := make([]string, 0, len(cfg.Agents))
		for name := range cfg.Agents {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			a := cfg.Agents[name]
			if a.Enabled && strings.TrimSpace(a.Backend) != "" {
				return strings.TrimSpace(a.Backend)
			}
		}
	}
	return config.DefaultSpektacularHubExecutorBackend
}

// lazySpektacularCloneAuth resolves the minter at launch time so an App that
// arrives or is rebuilt after boot is used by the hub executor. With no
// minter it clones anonymously, as an unset CloneAuth does.
func lazySpektacularCloneAuth(minter func() pushbroker.TokenMinter) dashboard.SpekHubCloneAuth {
	return func(ctx context.Context, repo, dir string) ([]string, string, func(), error) {
		auth := spektacularCloneAuth(minter())
		if auth == nil {
			return nil, "", func() {}, nil
		}
		return auth(ctx, repo, dir)
	}
}
