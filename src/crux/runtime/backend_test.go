package runtime_test

import (
	"errors"
	"log/slog"
	"testing"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/config"
	cruxruntime "github.com/hivecommons/hive/crux/runtime"
)

func TestUnknownBackendFailsClosed(t *testing.T) {
	rt, err := cruxruntime.New(config.RuntimeConfig{Backend: "rossoctl"})
	if rt != nil || !errors.Is(err, cruxruntime.ErrBackendUnavailable) {
		t.Fatalf("unregistered backend must be refused, got rt=%v err=%v", rt, err)
	}
}

func TestBackendNameIsNormalised(t *testing.T) {
	cfg := config.RuntimeConfig{Backend: "  CRUX "}
	if err := cfg.Validate(); err != nil || cfg.Backend != config.BackendCrux {
		t.Fatalf("backend = %q err=%v", cfg.Backend, err)
	}
	empty := config.RuntimeConfig{}
	_ = empty.Validate()
	if empty.Backend != config.BackendCrux {
		t.Fatalf("empty backend = %q, want crux", empty.Backend)
	}
}

func TestRegisteredBackendIsSelected(t *testing.T) {
	var built bool
	cruxruntime.RegisterBackend("fake-backend", cruxruntime.BackendSpec{
		Requirements: []string{"R1"},
		Factory: func(config.RuntimeConfig, *slog.Logger) (crux.Runtime, error) {
			built = true
			return nil, nil
		},
	})
	if _, err := cruxruntime.New(config.RuntimeConfig{Backend: "fake-backend"}); err != nil || !built {
		t.Fatalf("registered backend not built: built=%v err=%v", built, err)
	}
}

func TestRegisterRejectsUndeclaredBackends(t *testing.T) {
	ok := func(config.RuntimeConfig, *slog.Logger) (crux.Runtime, error) { return nil, nil }
	for name, spec := range map[string]cruxruntime.BackendSpec{
		"no-reqs":    {Factory: ok},
		"no-factory": {Requirements: []string{"R1"}},
		"crux":       {Factory: ok, Requirements: []string{"R1"}},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: expected panic", name)
				}
			}()
			cruxruntime.RegisterBackend(name, spec)
		}()
	}
}
