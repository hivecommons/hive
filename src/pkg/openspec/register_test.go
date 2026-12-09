package openspec

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/planengine"
)

func TestRegister_OpenSpecIsAnOptionalEngine(t *testing.T) {
	build, ok := planengine.Lookup("openspec")
	if !ok || build == nil {
		t.Fatal(`planengine.Lookup("openspec") found no builder`)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cases := []struct {
		name       string
		cfg        config.RunsConfig
		wantBinary string
	}{
		{name: "default binary", cfg: config.RunsConfig{}, wantBinary: config.DefaultOpenSpecBinary},
		{name: "configured binary", cfg: config.RunsConfig{OpenSpec: config.OpenSpecConfig{Binary: "/opt/bin/openspec", PollIntervalS: 7}}, wantBinary: "/opt/bin/openspec"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eng, err := build(tc.cfg, logger)
			if err != nil {
				t.Fatalf("build: %v", err)
			}
			probed, err := eng.Probe(context.Background())
			if err != nil && probed.Binary == "" {
				t.Fatalf("probe: %v", err)
			}
			if probed.Binary != tc.wantBinary {
				t.Fatalf("probe binary = %q, want %q", probed.Binary, tc.wantBinary)
			}
		})
	}
}

func TestRegister_DoesNotDisplaceTheDefaultEngine(t *testing.T) {
	// Registering the optional engine must not displace the default: an
	// empty runs config still selects spektacular. (Whether the spektacular
	// builder itself is linked is asserted where both packages are linked,
	// in cmd/hive's wire tests.)
	if got := (config.RunsConfig{}).EngineOrDefault(); got != config.DefaultRunsEngine {
		t.Fatalf("default engine = %q, want %q", got, config.DefaultRunsEngine)
	}
}
