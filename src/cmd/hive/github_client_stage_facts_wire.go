package main

import (
	"github.com/hivecommons/hive/pkg/github"
)

// The stage-facts wiring of configureGitHubClient
// (github_client_config.go): the lookups and switches the out-of-cycle stage
// FactSink (pkg/github/stage_facts_sink.go) resolves per call. It lives in
// its own file only because github_client_config.go sits at its go-file-size
// ratchet cap; the wiring order inside configureGitHubClient is unchanged.

// applyGitHubClientStageFactsHooks installs the stage-facts lookups on
// client. Every entry here exists because the sink builds its own
// reconciler: without the install, an out-of-cycle fact (a claim, a start
// mark, a covering PR's webhook) would derive and write through different
// answers than the sweeps do.
//
// A free function taking b, not another boot method: this is code motion
// out of configureGitHubClient, not new behaviour, and the package-shape
// ratchet admits no further methods on the everything-type
// (hivecommons/hive#29366, package_shape_ratchet_test.go).
func applyGitHubClientStageFactsHooks(b *boot, client *github.Client) {
	// The bound workflow model lookup the stage engine derives through: the
	// in-progress sweep and the out-of-cycle stage facts must agree with the
	// sweeps on a model-bound repository (hivecommons/hive#18434,
	// stage_model_owned.go). StageReconciler also installs it, but only once
	// a sweep builds the reconciler for this client.
	client.SetStageWorkflowFor(stageEngineOptions(b.cfg, b.logger).WorkflowFor)
	// The per-workflow follow-up rollback switch (workflow.follow_up_actions,
	// hivecommons/hive#28727): the FactSink's reconciler runs compiled
	// bookkeeping actions too, so it must read the same switch the sweeps
	// read or a claim-hook write would keep running them after an operator
	// turned them off (the review of #29461). Installed here for the same
	// early-window reason as the model lookup above.
	client.SetFollowUpsEnabledFor(stageEngineOptions(b.cfg, b.logger).FollowUpsEnabledFor)
	// Duplicate-PR claim ledger fallback for the out-of-cycle stage facts:
	// a claim release on an issue whose covering PR the ledger already holds
	// re-derives 040, not 010 (stage_facts_sink.go, ledgerCoveringPR).
	client.SetPRClaimLookup(b.prClaimCoverLookup())
	// The same ledger's churn history, so the issue stage sweep recomputes
	// stage/040-covered-by-pr from the pull requests that are open now: an
	// issue whose covering PRs all merged is restaged per its remaining ask
	// instead of parking at 040 forever (hivecommons/hive#25910). The
	// ledger loads lazily, so it is resolved per call.
	client.SetIssueChurnLookup(func(repo string, number int) (github.IssueChurn, bool) {
		return getClaimLedger(b.logger).Churn(repo, number)
	})
}
