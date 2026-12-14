package config

// ConsolidatorConfig configures the consolidator's inbound half: the
// recognition of consolidation a REPOSITORY MAINTAINER created as a stack
// PR carrying several open constituent PRs (hivecommons/hive#22620,
// pkg/github/workbundle_stack.go). The outbound half - dispatch-time work
// bundling of the issues the hive itself decomposed
// (pkg/scheduler/workbundle.go, hivecommons/hive#22364) - needs no
// settings; this block is the inbound mirror beside it.
type ConsolidatorConfig struct {
	// StackPRs gates stack-carried PR recognition: detecting, per
	// repository enumeration, which open PRs an open stack PR carries (the
	// stack head's SHA containment of the constituent head, plus the
	// Carries:/Stack: body conventions and the DependsOn reverse
	// direction), and exposing the predicate the governor's skip rules and
	// the runner-shutdown CI re-run read. Default on: the recognition is
	// read-only and bounded.
	StackPRs StackPRsConfig `yaml:"stack_prs,omitempty" json:"stack_prs,omitempty"`
}

// StackPRsConfig is the stack-carried recognition switch.
type StackPRsConfig struct {
	// Enabled turns the recognition on or off. The pointer keeps an
	// explicit false distinguishable from absent; absent means on.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
}

// IsEnabled reports whether stack-carried recognition is on. Unset means
// on, the same default-on idiom SharedCIRerunConfig uses.
func (c StackPRsConfig) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// ConsolidatorStackPRsEnabled is the live predicate the GitHub client
// reads each enumeration (Client.SetStackCarriedConfig). Nil-safe: a
// config that says nothing recognizes carried PRs.
func (c *Config) ConsolidatorStackPRsEnabled() bool {
	if c == nil {
		return true
	}
	return c.Consolidator.StackPRs.IsEnabled()
}
