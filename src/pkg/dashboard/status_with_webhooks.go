package dashboard

import (
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/hub/spoke"
)

// frontendGovernorWithHold attaches the live reduced Drain mode (producer hold)
// summary to GET /api/status's governor object at serve time (#23234), matching
// how handleStatusSummary attaches live boost and producer_hold state without
// exposing owner-only metadata.
type frontendGovernorWithHold struct {
	FrontendGovernor
	ProducerHold *producerHoldStatus `json:"producer_hold,omitempty"`
}

// statusWithWebhooks adds the live webhook health block (#11177) and the
// governor loop's pacing (evalMode, lastWakeReason) to the cached status
// payload at serve time, so neither is a whole eval cycle stale.
type statusWithWebhooks struct {
	statusWithWriteback
	Governor frontendGovernorWithHold `json:"governor"`
	Webhooks github.WebhookHealth     `json:"webhooks"`
	// CIFailureSignals is the webhook CI-failure signal store: retained
	// signals, the last one, webhook-triggered kicks and unmatched heads.
	CIFailureSignals github.CIFailureSignalsStatus `json:"ci_failure_signals"`
	// WorkflowApprovals counts the hive's approvals of GitHub-gated
	// workflow runs (hivecommons/hive#16603).
	WorkflowApprovals github.WorkflowApprovalsStatus `json:"workflow_approvals"`
	// CodeScanning is the code scanning sweep's per-repo picture: open
	// alerts by severity, how many hive issues track, the Security-tab
	// link, and a notice for a repo whose alerts the App cannot read.
	// Absent while the sweep is off everywhere.
	CodeScanning *github.CodeScanningStatusBlock `json:"code_scanning,omitempty"`
	// Benchmarks is this hive's leaderboard hash and last publish to
	// hivecommons/benchmarks (hivecommons/hive#17694).
	Benchmarks *BenchmarksStatus `json:"benchmarks,omitempty"`
	*EvalLoopStatus
	// MatrixEnabled reports whether the Matrix block is active (enabled with
	// at least one repo, see config.MatrixConfig.Active) so the header shows
	// the Code activity entry only where /api/matrix/lines will serve it.
	MatrixEnabled bool `json:"matrixEnabled"`
	// UpgradeProgress is the spoke's view of the scheduled-upgrade state
	// machine (scheduled / draining / pulling / … / missed) with the drain
	// countdown, derived at serve time (#14856). Absent on a hive the hub
	// does not manage and that has no upgrade in flight.
	UpgradeProgress *spoke.UpgradeProgress `json:"upgradeProgress,omitempty"`
	// Hotspots is the merge-hotspot advisor's one-line summary: files hit by
	// concurrent PRs in the window, how many warrant a split, how many have
	// a modularize issue filed. Absent when the advisor is not wired.
	Hotspots *HotspotStatus `json:"hotspots,omitempty"`
	// MergeTrains counts, per repository, the pull requests in and outside
	// merge trains and how the hand-out treats the members
	// (merge_train_handout.go, hivecommons/hive#26263).
	MergeTrains *MergeTrainStatus `json:"merge_trains,omitempty"`
	// Config reports boot-time findings about the loaded config itself:
	// config.gate_regressions is the safety gates a previous runtime
	// overlay carried that this boot dropped (#16438).
	Config *ConfigHealthStatus `json:"config,omitempty"`
	// ReviewQuestionsAutodecided1h counts the reviewer questions the hive
	// decided itself in the last hour instead of parking the PR at 085
	// (review_question_autodecide.go, governor.review.auto_decide_questions).
	ReviewQuestionsAutodecided1h int `json:"review_questions_autodecided_1h"`
	// DataJanitor is the /data janitor's last run, the current /data size
	// and file count, and the size guard (hivecommons/hive#20927). Absent
	// when the janitor is not wired.
	DataJanitor any `json:"data_janitor,omitempty"`
	// Consolidator is the durable count of every consolidator mechanism:
	// work bundling decisions, stack-carried recognitions and issue folds
	// (hivecommons/hive#25157). Absent without an audit log.
	Consolidator *ConsolidatorStatus `json:"consolidator,omitempty"`
}
