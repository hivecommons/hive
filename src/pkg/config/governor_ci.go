package config

// GovernorCIConfig is governor.ci: approval of workflow runs GitHub holds
// behind its "approve and run workflows" gate (hivecommons/hive#16603).
// Approval starts CI only; every review, hold and merge gate still applies.
type GovernorCIConfig struct {
	// AutoApproveWorkflows (default true) lets the hive approve gated runs
	// on trusted PR heads; false leaves the gate to a person.
	AutoApproveWorkflows *bool `yaml:"auto_approve_workflows,omitempty" json:"auto_approve_workflows,omitempty"`
	// AutoApproveWorkflowActors are the PR authors / triggering actors
	// trusted besides the hive's App and heads a person admitted from the
	// dashboard (stage-record admission, head-bound). Unset means
	// DefaultAutoApproveWorkflowActors; an explicit [] trusts neither.
	AutoApproveWorkflowActors *[]string `yaml:"auto_approve_workflow_actors,omitempty" json:"auto_approve_workflow_actors,omitempty"`
	// RerunQueueLimit is how many queued workflow runs a repository may
	// have before the hive's own CI re-runs (transient triage, shared-CI
	// recovery) back off for that pass (hivecommons/hive#22615): a re-run
	// that only joins a saturated runner queue delays the PRs that gate
	// something. Nil means DefaultRerunQueueLimit; 0 turns the check off.
	RerunQueueLimit *int `yaml:"rerun_queue_limit,omitempty" json:"rerun_queue_limit,omitempty"`
}

// DefaultRerunQueueLimit is governor.ci.rerun_queue_limit when unset.
const DefaultRerunQueueLimit = 20

// RerunQueueLimitEffective is the effective rerun_queue_limit; 0 means the
// back-off is off.
func (c GovernorCIConfig) RerunQueueLimitEffective() int {
	if c.RerunQueueLimit == nil {
		return DefaultRerunQueueLimit
	}
	if *c.RerunQueueLimit < 0 {
		return 0
	}
	return *c.RerunQueueLimit
}

// DefaultAutoApproveWorkflowActors is governor.ci.auto_approve_workflow_actors
// when unset.
var DefaultAutoApproveWorkflowActors = []string{"dependabot[bot]", "renovate[bot]"}

// AutoApproveWorkflowsEnabled is the effective auto_approve_workflows.
func (c GovernorCIConfig) AutoApproveWorkflowsEnabled() bool {
	return c.AutoApproveWorkflows == nil || *c.AutoApproveWorkflows
}

// WorkflowApprovalActors is the effective auto_approve_workflow_actors.
func (c GovernorCIConfig) WorkflowApprovalActors() []string {
	if c.AutoApproveWorkflowActors == nil {
		return append([]string(nil), DefaultAutoApproveWorkflowActors...)
	}
	return *c.AutoApproveWorkflowActors
}
