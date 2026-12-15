package main

import (
	"errors"
	"fmt"
	"strings"
	"sync"

	cruxconfig "github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/rossoctl"

	"github.com/hivecommons/hive/pkg/config"
)

// rossoctlDecision is what the boot sequence does about the opt-in Rossoctl
// backend (docs/design/rossoctl-backends.md): nothing (zero value), or select
// the backend and register it with the resolved endpoints.
type rossoctlDecision struct {
	Backend   string
	Endpoints rossoctl.Endpoints
}

// Register reports whether the backend must be registered before the runtime
// is built.
func (d rossoctlDecision) Register() bool { return d.Backend == rossoctl.BackendName }

// decideRossoctl is pure. Precedence: rossoctl.enabled in hive.yaml is the
// switch. When false the hive is untouched (CRUX_BACKEND is passed through as
// before and, with nothing registered, rossoctl via env alone fails closed in
// crux/runtime.New). When true, CRUX_BACKEND must be empty or "rossoctl"; any
// other value is a conflict, and a missing endpoint or token is an error.
// It never downgrades to crux.
func decideRossoctl(cfg config.RossoctlConfig, envBackend string, getenv func(string) string) (rossoctlDecision, error) {
	if !cfg.Enabled {
		return rossoctlDecision{}, nil
	}
	if b := strings.TrimSpace(envBackend); b != "" && b != rossoctl.BackendName {
		return rossoctlDecision{}, fmt.Errorf("rossoctl.enabled is true but %s=%q: unset it or set it to %q", cruxconfig.BackendEnvVar, b, rossoctl.BackendName)
	}
	if err := cfg.Validate(); err != nil {
		return rossoctlDecision{}, err
	}
	tokenEnv := cfg.ResolvedTokenEnv()
	token := strings.TrimSpace(getenv(tokenEnv))
	if token == "" {
		return rossoctlDecision{}, errors.New("rossoctl.enabled is true but the moca API token is empty: set environment variable " + tokenEnv)
	}
	return rossoctlDecision{
		Backend: rossoctl.BackendName,
		Endpoints: rossoctl.Endpoints{
			Control: strings.TrimSpace(cfg.ControlURL),
			Harness: strings.TrimSpace(cfg.HarnessURL),
			Token:   token,
		},
	}, nil
}

var registerRossoctlOnce sync.Once

// registerRossoctl registers the backend; RegisterBackend panics on a
// duplicate, so a repeated boot in one process registers only once.
func registerRossoctl(ep rossoctl.Endpoints) {
	registerRossoctlOnce.Do(func() { rossoctl.RegisterWith(ep) })
}
