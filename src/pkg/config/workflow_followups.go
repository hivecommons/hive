package config

// FollowUpActionsEnabled is the effective hive-wide
// workflow.follow_up_actions switch (default true).
func (c WorkflowConfig) FollowUpActionsEnabled() bool {
	return c.FollowUpActions == nil || *c.FollowUpActions
}

// FollowUpActionsEnabledFor applies one workflow's rollback switch before
// falling back to the hive-wide value.
func (c WorkflowConfig) FollowUpActionsEnabledFor(workflow string) bool {
	if o := c.override(workflow); o.FollowUpActions != nil {
		return *o.FollowUpActions
	}
	return c.FollowUpActionsEnabled()
}
