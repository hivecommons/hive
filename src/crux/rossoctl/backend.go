package rossoctl

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/agentmode"
	"github.com/hivecommons/hive/crux/config"
	cruxruntime "github.com/hivecommons/hive/crux/runtime"
)

// BackendName is the value of CRUX_BACKEND that selects this backend.
const BackendName = "rossoctl"

// Environment variables NewFromEnv reads. The token is a moca API token; the
// adapter never hands it to an agent.
const (
	HarnessURLEnv = "HIVE_MOCA_HARNESS_URL"
	ControlURLEnv = "HIVE_MOCA_CONTROL_URL"
	TokenEnv      = "HIVE_MOCA_API_TOKEN" // #nosec G101 -- the name of an environment variable, not a credential
)

// ErrNotConfigured means a moca URL or token is missing.
var ErrNotConfigured = errors.New("rossoctl backend needs " + HarnessURLEnv + ", " + ControlURLEnv + " and " + TokenEnv)

// Requirements are the contract requirements the backend claims, proven so far
// only against a fake moca server, not a live one. R1 holds because every kick
// opens a new moca session; R11 because a second kick to a busy agent is
// refused; R13 and R14 because definitions and modes are kept and enforced
// here, not by moca.
var Requirements = []string{"R1", "R11", "R13", "R14"}

// Endpoints are explicit moca endpoints and token, as resolved by the host
// from hive.yaml (rossoctl.*) instead of the HIVE_MOCA_* variables.
type Endpoints struct {
	Control, Harness, Token string
}

// Register makes the backend selectable, configured from the HIVE_MOCA_*
// variables. Nothing registers it by default; call it once, since
// RegisterBackend panics on a duplicate.
func Register() {
	register(func() (*Backend, error) { return NewBackendFromEnv(nil) })
}

// RegisterWith is Register with explicit endpoints.
func RegisterWith(ep Endpoints) {
	register(func() (*Backend, error) { return NewBackend(ep.Control, ep.Harness, ep.Token) })
}

func register(build func() (*Backend, error)) {
	cruxruntime.RegisterBackend(BackendName, cruxruntime.BackendSpec{
		Requirements: Requirements,
		Factory: func(_ config.RuntimeConfig, _ *slog.Logger) (crux.Runtime, error) {
			return build()
		},
	})
}

// absent embeds a nil crux.Runtime one level below Runtime, so only methods
// the pilot does not implement fall through to it. They panic if called,
// which the conformance suite reports as a gap.
type absent struct{ crux.Runtime }

// Backend adapts the moca pilot Runtime to the full crux.Runtime, so Hive can
// select it. The pilot supplies Lifecycle, Observer and Kicker; Backend adds
// declarative definitions and the permission gates, which this side enforces
// from the agent's mode rather than leaving to moca.
type Backend struct {
	absent
	*Runtime

	defsMu sync.Mutex
	defs   map[string]config.AgentConfig
}

var _ crux.Runtime = (*Backend)(nil)

// NewBackend builds a Backend with no agents; AddAgent defines them.
func NewBackend(control, harness, token string) (*Backend, error) {
	if strings.TrimSpace(control) == "" || strings.TrimSpace(harness) == "" || strings.TrimSpace(token) == "" {
		return nil, ErrNotConfigured
	}
	rt, err := New(control, harness, token)
	if err != nil {
		return nil, err
	}
	return &Backend{Runtime: rt, defs: map[string]config.AgentConfig{}}, nil
}

// NewBackendFromEnv builds a Backend from the HIVE_MOCA_* variables.
func NewBackendFromEnv(getenv func(string) string) (*Backend, error) {
	if getenv == nil {
		getenv = osGetenv
	}
	return NewBackend(getenv(ControlURLEnv), getenv(HarnessURLEnv), getenv(TokenEnv))
}

// AddAgent defines an agent, stopped until Start. An existing name is kept.
func (b *Backend) AddAgent(name string, cfg config.AgentConfig) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.agents[name]; ok || name == "" {
		return
	}
	b.agents[name] = &agent{state: crux.StateStopped}
	b.defsMu.Lock()
	b.defs[name] = cfg
	b.defsMu.Unlock()
}

// RemoveAgent forgets an agent and cancels a kick it is running.
func (b *Backend) RemoveAgent(name string) {
	b.mu.Lock()
	a := b.agents[name]
	delete(b.agents, name)
	b.mu.Unlock()
	b.defsMu.Lock()
	delete(b.defs, name)
	b.defsMu.Unlock()
	if a != nil && a.active != nil {
		a.active.cancel()
	}
}

func (b *Backend) config(name string) (config.AgentConfig, bool) {
	b.defsMu.Lock()
	defer b.defsMu.Unlock()
	cfg, ok := b.defs[name]
	return cfg, ok
}

func (b *Backend) withConfig(name string, p *crux.Process) *crux.Process {
	if p != nil {
		p.Config, _ = b.config(name)
	}
	return p
}

func (b *Backend) GetStatus(name string) (*crux.Process, error) {
	p, err := b.Runtime.GetStatus(name)
	return b.withConfig(name, p), err
}

func (b *Backend) GetStatusFast(name string) (*crux.Process, error) { return b.GetStatus(name) }

func (b *Backend) AllStatuses() map[string]*crux.Process {
	all := b.Runtime.AllStatuses()
	for name, p := range all {
		b.withConfig(name, p)
	}
	return all
}

// AgentCapabilities derives what the agent may do from its configured mode.
func (b *Backend) AgentCapabilities(name string) (issue, pr, merge, ok bool) {
	mode, found := b.mode(name)
	if !found {
		return false, false, false, false
	}
	return mode.CanCreateIssues(), mode.CanPush(), mode.CanMerge(), true
}

func (b *Backend) mode(name string) (agentmode.AgentMode, bool) {
	cfg, ok := b.config(name)
	if !ok {
		return 0, false
	}
	mode, _ := agentmode.ParseAgentMode(cfg.Mode)
	return mode, true
}

func (b *Backend) authorize(name string, allowed func(agentmode.AgentMode) bool, what string) error {
	mode, ok := b.mode(name)
	if !ok {
		return fmt.Errorf("agent %s not found", name)
	}
	if !allowed(mode) {
		return fmt.Errorf("agent %s may not %s in mode %s", name, what, mode)
	}
	return nil
}

func (b *Backend) AuthorizeIssueOpen(name string, _ int, _ string) error {
	return b.authorize(name, agentmode.AgentMode.CanCreateIssues, "open an issue")
}

func (b *Backend) AuthorizePROpen(name string, _ int) error {
	return b.authorize(name, agentmode.AgentMode.CanPush, "open a pull request")
}

func (b *Backend) AuthorizePushBranch(name string, _ int) error {
	return b.authorize(name, agentmode.AgentMode.CanPush, "push a branch")
}

func (b *Backend) AuthorizeMerge(name string, _ int, _ string) error {
	return b.authorize(name, agentmode.AgentMode.CanMerge, "merge")
}

func (b *Backend) EffectiveBackend(name string) (string, bool) {
	cfg, ok := b.config(name)
	return cfg.Backend, ok
}

func (b *Backend) InvocationMetadata(name string) (backend, model, effort string, ok bool) {
	cfg, ok := b.config(name)
	return cfg.Backend, cfg.Model, cfg.ReasoningEffort, ok
}
