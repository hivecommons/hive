package config

import (
	"fmt"
	"strings"
)

// WorkflowBinding assigns a stored workflow model (name@version) to a
// repository (hivecommons/hive#17620). Repositories without a binding keep
// the built-in hive-default behaviour unchanged.
type WorkflowBinding struct {
	Repo    string `yaml:"repo" json:"repo"`
	Name    string `yaml:"name" json:"name"`
	Version string `yaml:"version" json:"version"`
}

// Key returns the name@version identity of the bound model.
func (b WorkflowBinding) Key() string { return b.Name + "@" + b.Version }

// WorkflowBindingFor returns the binding covering repo, if any. repo may be
// bare or org-qualified.
func (c *Config) WorkflowBindingFor(repo string) (WorkflowBinding, bool) {
	if c == nil {
		return WorkflowBinding{}, false
	}
	key := repoPauseKey(c.Project.Org, repo)
	if key == "" {
		return WorkflowBinding{}, false
	}
	repoPauseMu.RLock()
	defer repoPauseMu.RUnlock()
	for _, b := range c.Project.WorkflowBindings {
		if repoPauseKey(c.Project.Org, b.Repo) == key {
			return b, true
		}
	}
	return WorkflowBinding{}, false
}

// SetWorkflowBinding binds repo to name@version, replacing any existing
// binding for the repo. An empty name removes the binding. It reports whether
// the config changed.
func (c *Config) SetWorkflowBinding(repo, name, version string) (bool, error) {
	if c == nil {
		return false, fmt.Errorf("nil config")
	}
	repo = strings.TrimSpace(repo)
	key := repoPauseKey(c.Project.Org, repo)
	if key == "" {
		return false, fmt.Errorf("workflow binding: empty repo")
	}
	name, version = strings.TrimSpace(name), strings.TrimSpace(version)
	if name != "" && version == "" {
		return false, fmt.Errorf("workflow binding: %s has no version", name)
	}
	repoPauseMu.Lock()
	defer repoPauseMu.Unlock()
	kept := c.Project.WorkflowBindings[:0:0]
	changed := false
	for _, b := range c.Project.WorkflowBindings {
		if repoPauseKey(c.Project.Org, b.Repo) == key {
			changed = changed || name == "" || b.Name != name || b.Version != version
			continue
		}
		kept = append(kept, b)
	}
	if name != "" {
		if len(kept) == len(c.Project.WorkflowBindings) {
			changed = true
		}
		kept = append(kept, WorkflowBinding{Repo: repo, Name: name, Version: version})
	}
	if changed {
		c.Project.WorkflowBindings = kept
	}
	// Binding a repository turns its workflow on (hivecommons/hive#28680).
	// A hive with no value writes true now, so the next load does not
	// mistake this binding for one made while the switch was off and pin
	// the emergency stop. An explicit false stays: it is the stop.
	if name != "" && c.Workflow.Enabled == nil {
		on := true
		c.Workflow.Enabled = &on
		changed = true
	}
	return changed, nil
}

// PinWorkflowEnabled keeps a hive that has bindings while workflow.enabled
// is missing exactly as it ran before hivecommons/hive#28680: a missing key
// then meant off, so it is pinned to an explicit false, the emergency stop,
// and the Workflows page shows the stop on. The next save writes it. A hive
// that sets workflow.unbound_path false with no value is pinned the same
// way, since that also only ran with the switch on. It reports whether it
// pinned. Bindings made on the dashboard write true (SetWorkflowBinding),
// so they never reach here with no value.
func (c *Config) PinWorkflowEnabled() bool {
	if c == nil || c.Workflow.Enabled != nil {
		return false
	}
	if len(c.Project.WorkflowBindings) == 0 && c.Workflow.UnboundPathEnabled() {
		return false
	}
	off := false
	c.Workflow.Enabled = &off
	return true
}

// validateWorkflowBindings refuses only what cannot be attributed to one
// repository: a binding with no repo, and a repo bound twice. A binding whose
// name or version is missing does not fail the config (a reload was refused
// and a restart did not start, for every repository, before
// hivecommons/hive#28666): it is an unusable binding, and the stage engine
// treats its repository exactly as one bound to a workflow that is missing or
// does not compile (hivecommons/hive#28652), while every other repository
// carries on.
func validateWorkflowBindings(bs []WorkflowBinding) error {
	seen := map[string]bool{}
	for i, b := range bs {
		if strings.TrimSpace(b.Repo) == "" {
			return fmt.Errorf("project.workflow_bindings[%d]: repo is required", i)
		}
		k := strings.ToLower(b.Repo)
		if seen[k] {
			return fmt.Errorf("project.workflow_bindings: %s bound twice", b.Repo)
		}
		seen[k] = true
	}
	return nil
}
