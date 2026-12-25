package prstage

import "strings"

// Reasons of the bounded CI re-run (auto_merge.ci_rerun,
// hivecommons/hive#26368, hivecommons/hive#26370).
const (
	// StageReasonCIRerunRunning: the hive re-ran the red runs on this head and
	// waits for them. CI is pending, nobody owes a push.
	StageReasonCIRerunRunning = "ci-rerun:running"
	// StageReasonCIRerunExhaustedPrefix: the hive re-ran the named runs as
	// often as auto_merge.ci_rerun.max_per_head allows and they are still not
	// green. A person looks at the run.
	StageReasonCIRerunExhaustedPrefix = "ci-rerun-exhausted:"
	// StageReasonCIRerunCancelledPrefix: only the named cancelled runs keep
	// this head from green. The hive re-runs a cancelled run only when GitHub
	// says an optional one hit a job's time limit after running it in full;
	// these were left for a person.
	StageReasonCIRerunCancelledPrefix = "ci-rerun-cancelled:"
	// UnauthorizedStepRerunCI: re-running a workflow needs `actions: write`,
	// which the hive's GitHub App does not have here.
	UnauthorizedStepRerunCI = "rerun-ci"
)

// UnfinishedRuns reads the workflow names out of a ci-failed-run reason when
// every run it names was cut off (cancelled, stale or timed out) and none failed.
func UnfinishedRuns(reason string) ([]string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(reason), CIAwarenessReasonFailedRun+":")
	if !ok {
		return nil, false
	}
	var names []string
	for _, part := range strings.Split(rest, ",") {
		// A workflow name may hold a comma or "="; the conclusion is what
		// follows the last "=".
		i := strings.LastIndex(part, "=")
		if i < 0 {
			continue
		}
		switch conclusion, _, _ := strings.Cut(strings.TrimSpace(part[i+1:]), " "); conclusion {
		case "cancelled", "timed_out", "stale":
			names = append(names, strings.TrimSpace(part[:i]))
		default:
			return nil, false
		}
	}
	return names, len(names) > 0
}
