package runtime

import (
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/config"
)

// ErrBackendUnavailable is returned by New for a backend that is not
// registered, or that registered without declaring the requirements it meets.
// New never falls back to the crux backend: an operator who asked for another
// platform must not silently get a different one.
var ErrBackendUnavailable = errors.New("crux runtime backend not available")

// BackendFactory builds a crux.Runtime for a non-crux backend.
type BackendFactory func(cfg config.RuntimeConfig, logger *slog.Logger) (crux.Runtime, error)

// BackendSpec registers an alternate backend.
type BackendSpec struct {
	// Factory builds the runtime.
	Factory BackendFactory
	// Requirements names the contract requirements (for example "R1") the
	// backend claims to meet. A backend that declares none is refused.
	Requirements []string
}

var (
	backendMu sync.RWMutex
	backends  = map[string]BackendSpec{}
)

// RegisterBackend makes an alternate backend selectable through
// RuntimeConfig.Backend. It panics on a duplicate, an empty or reserved name,
// a nil factory or an empty requirement set, since all are programming errors
// found at init.
func RegisterBackend(name string, spec BackendSpec) {
	backendMu.Lock()
	defer backendMu.Unlock()
	switch {
	case name == "" || name == config.BackendCrux:
		panic(fmt.Sprintf("runtime: invalid backend name %q", name))
	case spec.Factory == nil:
		panic("runtime: backend " + name + " has no factory")
	case len(spec.Requirements) == 0:
		panic("runtime: backend " + name + " declares no requirements")
	}
	if _, dup := backends[name]; dup {
		panic("runtime: backend " + name + " registered twice")
	}
	backends[name] = spec
}

// Backends lists the registered alternate backends, sorted.
func Backends() []string {
	backendMu.RLock()
	defer backendMu.RUnlock()
	out := make([]string, 0, len(backends))
	for n := range backends {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func newAlternateBackend(cfg config.RuntimeConfig, o options) (crux.Runtime, error) {
	backendMu.RLock()
	spec, ok := backends[cfg.Backend]
	backendMu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %q (registered: %v)", ErrBackendUnavailable, cfg.Backend, Backends())
	}
	if o.sharedPool != nil {
		return nil, fmt.Errorf("shared session pool is not supported by backend %q", cfg.Backend)
	}
	return spec.Factory(cfg, o.logger)
}
