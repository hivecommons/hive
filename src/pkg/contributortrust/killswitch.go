package contributortrust

import (
	"sort"
	"strings"
	"sync"
	"time"
)

// Switch is one kill-switch entry: an agent, a repository, or an agent in a
// repository that an operator stopped.
type Switch struct {
	// Agent is the sponsor/agent identity, or "" for every agent.
	Agent string `json:"agent,omitempty"`
	// Repo is the owner/repo, or "" for every repository.
	Repo string `json:"repo,omitempty"`
	// Reason is the operator's note, shown to the agent on refusal.
	Reason string `json:"reason"`
	// By is who threw the switch.
	By string `json:"by"`
	// At is when.
	At time.Time `json:"at"`
}

// Scope renders the switch's scope for logs: "agent", "repo",
// "agent@repo" or "all".
func (s Switch) Scope() string {
	switch {
	case s.Agent != "" && s.Repo != "":
		return s.Agent + "@" + s.Repo
	case s.Agent != "":
		return s.Agent
	case s.Repo != "":
		return s.Repo
	}
	return "all"
}

// KillSwitch stops external agents without touching their enrollment. A
// stopped agent (or every agent in a stopped repository) is refused every
// mutating tool except release_task and report_blocked, and told why; reads
// keep working so the agent can see the stop. Switches are matched exactly
// and case-insensitively; a switch with both fields empty stops the whole
// endpoint.
//
// The switch set lives in memory; a restart would otherwise lift every
// switch. The server persists it through OnChange, which receives the full
// set after every Stop and Resume, and reloads it with Restore at start-up
// (the same shape the Audit Sink uses for the log).
type KillSwitch struct {
	// OnChange, when set, is called with Snapshot() after every change.
	OnChange func([]Switch)

	mu       sync.RWMutex
	switches map[string]Switch
}

// NewKillSwitch returns an empty kill switch.
func NewKillSwitch() *KillSwitch {
	return &KillSwitch{switches: map[string]Switch{}}
}

// Restore replaces the switch set with switches, as persisted by OnChange.
// It does not call OnChange.
func (k *KillSwitch) Restore(switches []Switch) {
	k.mu.Lock()
	k.switches = make(map[string]Switch, len(switches))
	for _, s := range switches {
		k.switches[switchKey(s.Agent, s.Repo)] = s
	}
	k.mu.Unlock()
}

// Snapshot is List under another name for persistence callers.
func (k *KillSwitch) Snapshot() []Switch { return k.List() }

func (k *KillSwitch) changed() {
	if k.OnChange != nil {
		k.OnChange(k.List())
	}
}

func switchKey(agent, repo string) string {
	return strings.ToLower(strings.TrimSpace(agent)) + "\x00" + strings.ToLower(strings.TrimSpace(repo))
}

// Stop throws a switch for agent and/or repo. Both empty stops everything.
// A second Stop for the same scope replaces the first.
func (k *KillSwitch) Stop(agent, repo, reason, by string, now time.Time) Switch {
	s := Switch{Agent: strings.TrimSpace(agent), Repo: strings.TrimSpace(repo), Reason: strings.TrimSpace(reason), By: by, At: now}
	k.mu.Lock()
	k.switches[switchKey(agent, repo)] = s
	k.mu.Unlock()
	k.changed()
	return s
}

// Resume lifts the switch for exactly that scope; it reports whether one
// was set. Lifting a repository switch does not lift agent switches inside
// it, so an operator can never widen access by mistake.
func (k *KillSwitch) Resume(agent, repo string) bool {
	k.mu.Lock()
	key := switchKey(agent, repo)
	_, ok := k.switches[key]
	delete(k.switches, key)
	k.mu.Unlock()
	if ok {
		k.changed()
	}
	return ok
}

// Stopped reports whether agent working in repo is stopped, and by which
// switch. The most specific switch wins the explanation: agent@repo, then
// agent, then repo, then all.
func (k *KillSwitch) Stopped(agent, repo string) (Switch, bool) {
	k.mu.RLock()
	defer k.mu.RUnlock()
	for _, key := range []string{
		switchKey(agent, repo),
		switchKey(agent, ""),
		switchKey("", repo),
		switchKey("", ""),
	} {
		if s, ok := k.switches[key]; ok {
			return s, true
		}
	}
	return Switch{}, false
}

// List returns every active switch, most recent first.
func (k *KillSwitch) List() []Switch {
	k.mu.RLock()
	out := make([]Switch, 0, len(k.switches))
	for _, s := range k.switches {
		out = append(out, s)
	}
	k.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.After(out[j].At)
		}
		return out[i].Scope() < out[j].Scope()
	})
	return out
}
