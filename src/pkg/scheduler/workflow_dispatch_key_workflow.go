package scheduler

import "strings"

// WorkflowDispatchKeyWorkflow is the workflow name a WorkflowDispatchKey
// names, or "" for a key written before the key named it.
func WorkflowDispatchKeyWorkflow(key string) string {
	parts := strings.Split(key, "|")
	if len(parts) < 4 {
		return ""
	}
	return parts[1]
}
