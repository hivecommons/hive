package config

import "strings"

// The values of decisions.worker_verdict (hivecommons/hive#28659).
const (
	// WorkerVerdictLegacy: the worker lanes answer from the admission ladder
	// alone, as they do today. The default, and the roll back.
	WorkerVerdictLegacy = "legacy"
	// WorkerVerdictReport: the lanes keep the ladder's answer and log, on
	// every pass, each item the one verdict would offer differently, so the
	// offered sets of the old and the new answer can be compared before the
	// switch.
	WorkerVerdictReport = "report"
	// WorkerVerdictEvaluate: whether an item is offered to a contributor, and
	// to whom, comes from the one verdict (stageengine.Evaluate): an item the
	// verdict hands to nobody, or to another worker (a workflow's own agent
	// profile, the reviewer, the closer), is withheld.
	WorkerVerdictEvaluate = "evaluate"
)

// WorkerVerdictMode is the effective decisions.worker_verdict. Unset or
// unknown keeps the legacy answer, so a bad value cannot turn the verdict on
// by accident.
func (c DecisionsConfig) WorkerVerdictMode() string {
	switch mode := strings.ToLower(strings.TrimSpace(c.WorkerVerdict)); mode {
	case WorkerVerdictReport, WorkerVerdictEvaluate:
		return mode
	}
	return WorkerVerdictLegacy
}
