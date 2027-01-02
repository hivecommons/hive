package workflowmodel

import (
	"fmt"
	"sort"
	"strings"
)

// This file holds the role policies a workflow names for its agents
// (hivecommons/hive#28663): which prompt template each agent runs with on
// the workflow's repositories. A workflow that names none keeps the hive's
// own choice (the ACMM pack's kick_template, an operator's setting, or the
// convention), so hive-default's file and every workflow that leaves the
// section out are unchanged, and each agent falls back to the hive's
// setting when a bundle leaves it out.
//
// A workflow that names a policy the hive does not have must not run: the
// engine stops the repository rather than let the agent run without its
// rules (CompileRolePolicies is the check the binding resolution runs).

// RolePolicySpec names the role policy each agent runs with.
// Zero on a workflow that declares none, so the hash of an existing model
// does not change.
type RolePolicySpec struct {
	// Policies maps an agent name to the policy it runs with: a template
	// name such as "scanner-holdgated.md", resolved by the hive's own
	// lookup (the writable override directory, the cloned policy
	// repository, a local directory, then the embedded defaults).
	Policies map[string]string `json:"policies,omitempty"`
}

// CompileRolePolicies checks the shape of a RolePolicySpec: non-empty
// agent names and policy names that name a Markdown template. A policy
// name is resolved by joining it into filesystem paths (the hive's own
// template lookup), so it must be a plain file name: any directory
// separator, parent traversal or surrounding whitespace — anything the
// lookup would join but never resolve, stopping the workflow's
// repositories at binding time — is refused here rather than read from
// outside the policy roots or left to fail later. The name is checked as
// written, so what compiles is what resolves. It returns every problem it
// finds, so an editor can show them at once.
func CompileRolePolicies(rs RolePolicySpec) []string {
	if len(rs.Policies) == 0 {
		return nil
	}
	var errs []string
	for agent, name := range rs.Policies {
		if strings.TrimSpace(agent) == "" {
			errs = append(errs, "spec.rolePolicies.policies has an empty agent name")
			continue
		}
		if strings.TrimSpace(name) == "" {
			errs = append(errs, fmt.Sprintf("spec.rolePolicies.policies.%s has an empty policy name", agent))
			continue
		}
		if name != strings.TrimSpace(name) || strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
			errs = append(errs, fmt.Sprintf("spec.rolePolicies.policies.%s names %q, which is not a plain policy template file name", agent, name))
			continue
		}
		if !strings.HasSuffix(name, ".md") {
			errs = append(errs, fmt.Sprintf("spec.rolePolicies.policies.%s names %q, which is not a .md policy template", agent, name))
		}
	}
	return errs
}

// CheckRolePolicies reports whether every policy a workflow names is one
// the hive has. has answers for one policy name whether the hive's lookup
// resolves it. The error names the first missing policy; the caller stops
// the workflow's repositories with it (a role policy that goes missing
// must not let an agent run without its rules). An empty map names none
// and always passes.
func CheckRolePolicies(policies map[string]string, has func(name string) bool) error {
	if len(policies) == 0 || has == nil {
		return nil
	}
	agents := make([]string, 0, len(policies))
	for agent := range policies {
		agents = append(agents, agent)
	}
	sort.Strings(agents)
	for _, agent := range agents {
		name := policies[agent]
		if strings.TrimSpace(name) == "" {
			continue // CompileRolePolicies refuses the shape
		}
		if !has(name) {
			return fmt.Errorf("spec.rolePolicies.policies.%s names %q, which the hive does not have", agent, name)
		}
	}
	return nil
}

// RolePolicyFor returns the policy the workflow names for agent, and
// whether it names one. The hive's own choice applies when it does not.
// A named policy never gives the agent more than its mode at the
// repository's ACMM level: the write-mode seams around the prompt hold
// whatever the template says.
func (p *Profile) RolePolicyFor(agentName string) (string, bool) {
	if p == nil || p.RolePolicies == nil {
		return "", false
	}
	name, ok := p.RolePolicies[agentName]
	if !ok || strings.TrimSpace(name) == "" {
		return "", false
	}
	return name, true
}

// DeclaresRolePolicies reports whether the workflow names any role policy.
func (p *Profile) DeclaresRolePolicies() bool {
	return p != nil && len(p.RolePolicies) > 0
}
