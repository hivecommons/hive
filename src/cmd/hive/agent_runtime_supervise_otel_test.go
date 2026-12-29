package main

import (
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/api/client"
	cruxconfig "github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/pkg/config"
)

// cruxSidecarOTelEnv must stay silent when otel is off: the child then keeps
// the no-op providers the operator never opted into (#28137).
func TestCruxSidecarOTelEnv_DisabledYieldsNothing(t *testing.T) {
	if env := cruxSidecarOTelEnv(config.OTelConfig{Endpoint: "collector:4318"}); env != nil {
		t.Fatalf("disabled otel produced env %v", env)
	}
	if env := cruxSidecarOTelEnv(config.OTelConfig{Headers: map[string]string{"a": "b"}, Insecure: true, SampleRatio: 0.5}); env != nil {
		t.Fatalf("disabled otel produced env %v", env)
	}
}

// Every configured setting maps onto the standard variable the child's SDK
// reads; unset settings emit nothing so the inherited container environment
// stays in charge, mirroring pkg/tracing's config-over-env precedence in the
// hive process.
func TestCruxSidecarOTelEnv_TranslatesConfiguredSettings(t *testing.T) {
	env := cruxSidecarOTelEnv(config.OTelConfig{
		Enabled:     true,
		Endpoint:    " collector:4318 ",
		Headers:     map[string]string{"z-token": "sec,ret=x", "authorization": "100%"},
		Insecure:    true,
		SampleRatio: 0.25,
	})
	want := []string{
		// Per-signal endpoint variables carry the URL as written, matching
		// the WithEndpointURL semantics pkg/tracing installs in hive itself;
		// the shared OTEL_EXPORTER_OTLP_ENDPOINT would be treated as a base
		// URL with /v1/traces and /v1/metrics appended.
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=collector:4318",
		"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT=collector:4318",
		// Sorted keys; values percent-encode the structural bytes (",", "=",
		// "%") the exporters' baggage-style parser splits and unescapes on.
		"OTEL_EXPORTER_OTLP_HEADERS=authorization=100%25,z-token=sec%2Cret%3Dx",
		"OTEL_EXPORTER_OTLP_INSECURE=true",
		"OTEL_TRACES_SAMPLER=parentbased_traceidratio",
		"OTEL_TRACES_SAMPLER_ARG=0.25",
	}
	if !reflect.DeepEqual(env, want) {
		t.Fatalf("env = %v\nwant %v", env, want)
	}
}

// A config that names no endpoint of its own leaves the child to inherit
// the OTEL_EXPORTER_OTLP_* endpoint variables from the container, exactly as
// hive's own exporters do (pkg/tracing); the other configured settings still
// apply.
func TestCruxSidecarOTelEnv_EndpointFromEnvStaysUnset(t *testing.T) {
	env := cruxSidecarOTelEnv(config.OTelConfig{Enabled: true, Headers: map[string]string{"k": "v"}})
	want := []string{"OTEL_EXPORTER_OTLP_HEADERS=k=v"}
	if !reflect.DeepEqual(env, want) {
		t.Fatalf("env = %v\nwant %v", env, want)
	}
}

// service_name is never forwarded: the child reports its own service so its
// telemetry stays distinguishable from the hive process's.
func TestCruxSidecarOTelEnv_ServiceNameNotForwarded(t *testing.T) {
	env := cruxSidecarOTelEnv(config.OTelConfig{Enabled: true, Endpoint: "c:4318", ServiceName: "my-hive"})
	for _, e := range env {
		if strings.HasPrefix(e, "OTEL_SERVICE_NAME=") || strings.HasPrefix(e, "OTEL_RESOURCE_ATTRIBUTES=") {
			t.Fatalf("service name forwarded to child: %v", env)
		}
	}
}

// Under CRUX_SUPERVISE=child the supervisor's Env carries the translated
// otel block, the propagation is logged once, and a configured service_name
// logs the one divergence instead of leaving it silent.
func TestNewCruxRuntimeSupervision_PropagatesOTelToChild(t *testing.T) {
	s, log := newOTelSupervisionFor(t, cruxconfig.SuperviseChild, config.OTelConfig{
		Enabled:     true,
		Endpoint:    "collector:4318",
		ServiceName: "my-hive",
	})
	if s.supervisor == nil {
		t.Fatal("child supervision without a supervisor")
	}
	want := []string{
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=collector:4318",
		"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT=collector:4318",
	}
	if !reflect.DeepEqual(s.supervisor.Env, want) {
		t.Fatalf("supervisor env = %v\nwant %v", s.supervisor.Env, want)
	}
	out := log.String()
	if !strings.Contains(out, "otel config propagated to the crux serve child") {
		t.Fatalf("propagation not logged:\n%s", out)
	}
	if !strings.Contains(out, "service_name applies to the hive process only") {
		t.Fatalf("service_name divergence not logged:\n%s", out)
	}
}

// A disabled otel block leaves the child's env untouched and says nothing.
func TestNewCruxRuntimeSupervision_NoOTelEnvWhenDisabled(t *testing.T) {
	s, log := newOTelSupervisionFor(t, cruxconfig.SuperviseChild, config.OTelConfig{})
	if s.supervisor == nil {
		t.Fatal("child supervision without a supervisor")
	}
	if len(s.supervisor.Env) != 0 {
		t.Fatalf("disabled otel produced supervisor env %v", s.supervisor.Env)
	}
	if out := log.String(); strings.Contains(out, "otel") {
		t.Fatalf("disabled otel logged propagation:\n%s", out)
	}
}

// External supervision spawns no child, so no env is built and nothing is
// logged about the child's telemetry.
func TestNewCruxRuntimeSupervision_ExternalChildHasNoOTelEnv(t *testing.T) {
	s, log := newOTelSupervisionFor(t, cruxconfig.SuperviseExternal, config.OTelConfig{
		Enabled:     true,
		Endpoint:    "collector:4318",
		ServiceName: "my-hive",
	})
	if s.supervisor != nil {
		t.Fatal("external supervision spawned a child supervisor")
	}
	if out := log.String(); strings.Contains(out, "otel") {
		t.Fatalf("external supervision logged otel propagation:\n%s", out)
	}
}

// newOTelSupervisionFor builds supervision for a sidecar client runtime
// (never started, so the fake binary and unreachable server are fine) under
// the given otel config, capturing the boot logger.
func newOTelSupervisionFor(t *testing.T, supervise cruxconfig.Supervision, otel config.OTelConfig) (*cruxRuntimeSupervision, *syncLogBuffer) {
	t.Helper()
	cfg := cruxconfig.RuntimeConfig{
		Mode:      cruxconfig.ModeSidecar,
		Server:    "127.0.0.1:1",
		Token:     "tok",
		Supervise: supervise,
		Binary:    filepath.Join(t.TempDir(), "no-such-crux"),
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	rt, err := client.New(cfg.Server, cfg.Token)
	if err != nil {
		t.Fatal(err)
	}
	var log syncLogBuffer
	logger := slog.New(slog.NewTextHandler(&log, nil))
	hr, err := hostRuntime(cfg, rt, logger)
	if err != nil {
		t.Fatal(err)
	}
	s := newCruxRuntimeSupervision(cfg, otel, hr, logger)
	if s == nil {
		t.Fatal("no supervision for a sidecar client")
	}
	return s, &log
}
