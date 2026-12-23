package main

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/runtimeobs"
	"github.com/hivecommons/hive/pkg/tracing"
)

// startRuntimeObservability wires pkg/runtimeobs into the boot: the soft
// memory limit, the loopback-only pprof listener (debug.pprof_addr) and the
// periodic `mem:` log line (hivecommons/hive#14681). Nothing here is fatal —
// a bind failure only costs the profiles, never the hive.
func (b *boot) startRuntimeObservability() {
	b.startRuntimeObservabilityWith(b.ctx, b.cfg)
}

// startRuntimeObservabilityWith is startRuntimeObservability with the context
// and config injected, so hub mode can run the identical wiring with its own
// (agent-free) config (hivecommons/hive#26087). cfg must be non-nil; the pprof
// address is read from it exactly as the spoke path reads b.cfg.
func (b *boot) startRuntimeObservabilityWith(ctx context.Context, cfg *config.Config) {
	out := runtimeobs.ApplyMemoryLimit(nil, nil)
	b.logger.Info("runtime: memory limit",
		"source", out.Source,
		"gomemlimit", out.Limit,
		"cgroup_limit", out.CgroupLimit,
		"percent", runtimeobs.MemoryLimitPercent,
	)

	addr := cfg.Debug.EffectivePprofAddr()
	if addr != "" && !runtimeobs.IsLoopbackAddr(addr) {
		b.logger.Warn("runtime: debug.pprof_addr is not a loopback address; using the default",
			"configured", addr, "default", config.DefaultPprofAddr)
		addr = config.DefaultPprofAddr
	}
	bound, stop, err := runtimeobs.StartPprof(addr, b.logger)
	switch {
	case err != nil:
		b.logger.Warn("runtime: pprof listener not started", "addr", addr, "error", err)
	case bound == "":
		b.logger.Info("runtime: pprof listener disabled", "key", "debug.pprof_addr")
	default:
		b.cleanup.push(stop)
		b.logger.Info("runtime: pprof listening (loopback only)", "addr", bound, "path", "/debug/pprof/")
	}

	runtimeobs.StartLogger(ctx, b.logger, nil)
	b.logger.Info("mem: runtime snapshot", runtimeobs.Take().LogAttrs()...)
}

// hubOTelServiceName is the OTLP resource service.name a hub defaults to when
// otel.service_name is unset: "hub", not the spoke's "hive", so an operator
// who turns tracing on fleet-wide can tell the coordinator's spans from the
// spokes' (hivecommons/hive#26087).
const hubOTelServiceName = "hub"

// wireHubRuntimeObservability gives the hub process the runtime signals every
// spoke gets (hivecommons/hive#26087). The hub branch of bootConfigWith
// returns before the spoke-only wiring at the bottom of that phase, so a hub —
// the fleet's single control plane — ran with no cgroup-derived GOMEMLIMIT, no
// pprof listener, no periodic `mem:` lines, and a silently ignored otel block.
// This runs the same two calls the spoke gets, against the hub's own config,
// before the hub starts serving.
//
// The cleanups land on the same deferStack runBoot already drains when the
// branch returns false after runHub, so the pprof listener, the mem-line
// logger and the tracing exporter shut down with the hub, LIFO, exactly like
// the spoke's.
func (b *boot) wireHubRuntimeObservability(deps bootConfigDeps) {
	// The hub config is agent-free (a hub runs no agents); a missing file is
	// not an error — a hub can run without one, and observability then takes
	// its defaults. Any other load failure only costs the otel/pprof settings,
	// never the hub: the same never-fatal contract as the spoke wiring.
	cfg, err := deps.loadHubConfig(b.configPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			b.logger.Warn("hub runtime observability: failed to load config; using defaults",
				"path", b.configPath, "error", err)
		}
		cfg = &config.Config{}
	}

	// One context for the mem-line logger and the tracing provider, cancelled
	// on the cleanup stack when the hub stops.
	ctx, cancel := context.WithCancel(context.Background())
	b.cleanup.push(cancel)
	b.startRuntimeObservabilityWith(ctx, cfg)

	// Tracing, with the same never-fatal error handling as the spoke path: a
	// tracing setup error must not stop the hub. The service name defaults to
	// "hub" so hub spans are distinguishable from spoke spans in a collector
	// both report to.
	otelCfg := cfg.EffectiveOTel()
	serviceName := strings.TrimSpace(otelCfg.ServiceName)
	if serviceName == "" {
		serviceName = hubOTelServiceName
	}
	traceShutdown, traceErr := deps.initTracing(ctx, tracing.Config{
		Enabled:     otelCfg.Enabled,
		Endpoint:    otelCfg.Endpoint,
		Headers:     otelCfg.Headers,
		ServiceName: serviceName,
		Insecure:    otelCfg.Insecure,
		SampleRatio: otelCfg.SampleRatio,
		HiveID:      cfg.HiveID,
		Branch:      cfg.Policies.Branch,
		// Same reach anchors as the spoke (#3973): the ldflags-baked commit
		// of THIS binary and the Deployment-declared image ("" outside a
		// cluster), so hub spans attribute to the code that actually runs.
		Commit: gitShort,
		Image:  deps.selfImage(),
	})
	if traceErr != nil {
		b.logger.Warn("tracing init failed; continuing without tracing", "error", traceErr)
	} else if otelCfg.Enabled {
		b.logger.Info("otel tracing enabled", "endpoint", otelCfg.Endpoint, "service_name", serviceName)
	}
	b.cleanup.push(func() {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), traceShutdownTimeout)
		defer shutdownCancel()
		if err := traceShutdown(shutdownCtx); err != nil {
			b.logger.Warn("tracing shutdown error", "error", err)
		}
	})
}
