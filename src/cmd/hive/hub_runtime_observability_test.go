package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/tracing"
)

// Tests for the hub runtime-observability wiring (hivecommons/hive#26087).
// The HIVE_MODE=hub branch of bootConfigWith returns before the spoke-only
// wiring at the bottom of that phase, so a hub used to run with no
// GOMEMLIMIT, no pprof listener, no `mem:` lines and a silently ignored otel
// block. These pin the two calls the branch now makes before runHub, against
// the same bootConfigDeps fakes the spoke path is tested through.

// tracedConfig wires initTracing into a recorder the hub tests read back.
func tracedConfig(f *bootConfigFake, traced *tracing.Config) {
	f.deps.initTracing = func(_ context.Context, cfg tracing.Config) (func(context.Context) error, error) {
		*traced = cfg
		return func(context.Context) error { f.traceShutdown = true; return nil }, nil
	}
}

// TestBootConfigWith_HubModeWiresRuntimeObservabilityAndTracing is the
// regression test for the whole gap: a hub boot must run the same runtime
// observability and tracing wiring a spoke gets, before the hub starts. None
// of these assertions held before #26087 — the branch went straight to
// runHub.
func TestBootConfigWith_HubModeWiresRuntimeObservabilityAndTracing(t *testing.T) {
	f := newBootConfigFake(t)
	f.env["HIVE_MODE"] = "hub"
	f.env[hiveConfigEnv] = "/etc/hive/hub.yaml"

	hubCfg := &config.Config{}
	hubCfg.HiveID = "hub-test-id"
	hubCfg.Policies.Branch = "v6"
	// Loopback with an ephemeral port: the listener really binds (that is the
	// gap being fixed) without ever contending a fixed port with another test.
	hubCfg.Debug.PprofAddr = "127.0.0.1:0"
	hubCfg.OTel.Enabled = true
	hubCfg.OTel.Endpoint = "collector:4318"
	f.deps.loadHubConfig = func(string) (*config.Config, error) { return hubCfg, nil }

	var traced tracing.Config
	tracedConfig(f, &traced)

	b := &boot{}
	returned, ok, _ := runBootConfig(t, b, f.deps)
	if !returned || ok {
		t.Fatalf("returned=%v ok=%v, want returned=true ok=false", returned, ok)
	}
	if !f.hubRun || f.hubConfigPath != "/etc/hive/hub.yaml" {
		t.Fatalf("hubRun=%v path=%q, want the hub started on the HIVE_CONFIG path", f.hubRun, f.hubConfigPath)
	}

	// Tracing was initialized from the hub config's otel block, with the hub
	// service-name default so hub spans are distinguishable from spoke spans.
	if !traced.Enabled || traced.Endpoint != "collector:4318" {
		t.Fatalf("tracing config = %+v, want the hub config's otel block", traced)
	}
	if traced.ServiceName != "hub" {
		t.Fatalf("service name = %q, want the hub default \"hub\"", traced.ServiceName)
	}
	if traced.HiveID != "hub-test-id" || traced.Branch != "v6" {
		t.Fatalf("tracing identity = %q/%q, want the hub config's", traced.HiveID, traced.Branch)
	}

	logs := f.log.String()
	for _, want := range []string{
		"runtime: memory limit",
		"runtime: pprof listening (loopback only)",
		"mem: runtime snapshot",
		"otel tracing enabled",
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("hub boot log missing %q:\n%s", want, logs)
		}
	}

	// The pprof stop and the tracing shutdown are registered on the boot's
	// cleanup stack, which runBoot drains when the hub branch returns false
	// after runHub — the same LIFO contract the spoke's cleanups follow.
	b.cleanup.run()
	if !f.traceShutdown {
		t.Fatal("tracing shutdown was not registered on the cleanup stack")
	}
}

// TestBootConfigWith_HubModeKeepsExplicitServiceName pins that the "hub"
// default only fills an ABSENT otel.service_name: an operator who named the
// hub explicitly keeps that name.
func TestBootConfigWith_HubModeKeepsExplicitServiceName(t *testing.T) {
	f := newBootConfigFake(t)
	f.env["HIVE_MODE"] = "hub"
	hubCfg := &config.Config{}
	hubCfg.OTel.Enabled = true
	hubCfg.OTel.ServiceName = "fleet-hub"
	f.deps.loadHubConfig = func(string) (*config.Config, error) { return hubCfg, nil }

	var traced tracing.Config
	tracedConfig(f, &traced)

	returned, ok, _ := runBootConfig(t, &boot{}, f.deps)
	if !returned || ok || !f.hubRun {
		t.Fatalf("returned=%v ok=%v hubRun=%v, want the hub started", returned, ok, f.hubRun)
	}
	if traced.ServiceName != "fleet-hub" {
		t.Fatalf("service name = %q, want the configured \"fleet-hub\"", traced.ServiceName)
	}
}

// TestBootConfigWith_HubModeMissingHubConfigWiresDefaultsSilently: a hub can
// run without a config file (wireHubHooks treats that as fine); the
// observability wiring must be equally quiet and still run, with tracing
// resolving to its disabled default rather than being skipped.
func TestBootConfigWith_HubModeMissingHubConfigWiresDefaultsSilently(t *testing.T) {
	f := newBootConfigFake(t)
	f.env["HIVE_MODE"] = "hub"
	f.deps.loadHubConfig = func(string) (*config.Config, error) { return nil, os.ErrNotExist }

	var traced tracing.Config
	tracedConfig(f, &traced)

	b := &boot{}
	returned, ok, _ := runBootConfig(t, b, f.deps)
	if !returned || ok || !f.hubRun {
		t.Fatalf("returned=%v ok=%v hubRun=%v, want the hub started", returned, ok, f.hubRun)
	}
	if strings.Contains(f.log.String(), "hub runtime observability") {
		t.Fatalf("a missing config is not an error, but it warned:\n%s", f.log.String())
	}
	if traced.Enabled || traced.ServiceName != "hub" {
		t.Fatalf("tracing config = %+v, want disabled tracing under the hub service name", traced)
	}
	if !strings.Contains(f.log.String(), "runtime: memory limit") {
		t.Fatalf("observability wiring did not run:\n%s", f.log.String())
	}
	b.cleanup.run()
}

// TestBootConfigWith_HubModeBrokenHubConfigWarnsAndStillRuns: a config that
// exists but cannot be parsed costs the otel/pprof settings (warned, like
// wireHubHooks) — never the hub itself.
func TestBootConfigWith_HubModeBrokenHubConfigWarnsAndStillRuns(t *testing.T) {
	f := newBootConfigFake(t)
	f.env["HIVE_MODE"] = "hub"
	f.deps.loadHubConfig = func(string) (*config.Config, error) { return nil, errors.New("yaml: bad") }

	var traced tracing.Config
	tracedConfig(f, &traced)

	b := &boot{}
	returned, ok, _ := runBootConfig(t, b, f.deps)
	if !returned || ok || !f.hubRun {
		t.Fatalf("returned=%v ok=%v hubRun=%v, want the hub started anyway", returned, ok, f.hubRun)
	}
	if !strings.Contains(f.log.String(), "hub runtime observability: failed to load config") {
		t.Fatalf("a broken config must warn, got:\n%s", f.log.String())
	}
	if traced.Enabled {
		t.Fatalf("tracing = %+v, want the disabled default after a load failure", traced)
	}
	b.cleanup.run()
}
