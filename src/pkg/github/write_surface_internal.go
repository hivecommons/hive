package github

// Audit actions for the hive's own GitHub writes (#9587 phase 2).
//
// These writes have no agent request behind them: the hive performs them on
// its own schedule with the App token, so they are not subject to the lane
// allowlist. Phase 1 listed them in docs/github-write-surface.md as
// unaudited. Each is now recorded through recordWriteAudit, like the relay
// writes, with typed repo/target fields and redacted detail, under the
// governor system agent. An entry is written only when the write landed: a
// skipped, unchanged or failed write produced nothing on GitHub.
const (
	// AuditActionSignedCommitReauthored is recorded when the signed-commit
	// reconciler re-authors a hive PR's unsigned tail as one GitHub-signed
	// commit and moves the branch to it (pr_signed_reconcile.go).
	AuditActionSignedCommitReauthored = "signed_commit_reauthored"
	// AuditActionSignedCommitSkipNoted is recorded when the reconciler posts
	// its one-per-PR "cannot sign this branch" comment.
	AuditActionSignedCommitSkipNoted = "signed_commit_skip_noted"
	// AuditActionReviewBacklogIssueFiled is recorded for each backlog issue
	// filed (or reused and linked) from an out-of-scope review finding
	// (review_backlog.go). Target is the backlog issue; pr= names the PR.
	AuditActionReviewBacklogIssueFiled = "review_backlog_issue_filed"
	// AuditActionReviewBacklogSummaryPosted is recorded when the one summary
	// comment listing the filed backlog issues lands on the reviewed PR.
	AuditActionReviewBacklogSummaryPosted = "review_backlog_summary_posted"
	// AuditActionReviewBacklogBatchRouted is recorded once per backlog
	// filing pass that filed or updated at least one item, in any
	// destination (GitHub issue, Projects, Linear, Jira). Target is the PR.
	AuditActionReviewBacklogBatchRouted = "review_backlog_batch_routed"
	// AuditActionReviewBacklogIssueClosed is recorded when the block sweep
	// closes a backlog issue as completed because its source PR merged and
	// the finding's file or symbol is gone from the base
	// (review_backlog_selfcheck.go). Target is the backlog issue.
	AuditActionReviewBacklogIssueClosed = "review_backlog_issue_closed"
	// AuditActionHiveLabelApplied is recorded when the hive applies an
	// existing repo label to a PR: the human-decision label and the review
	// priority labels (human_decision_label.go).
	AuditActionHiveLabelApplied = "hive_label_applied"
	// AuditActionRecommendationsPosted is recorded when the recommendations
	// issue is opened or its body rewritten (recommendations.go). An
	// unchanged body is not rewritten and not audited.
	AuditActionRecommendationsPosted = "recommendations_posted"
	// AuditActionFleetReportPosted is recorded when a fleet report issue is
	// opened, or an existing one gets a new comment (fleet_report.go).
	AuditActionFleetReportPosted = "fleet_report_posted"
	// AuditActionFleetReportRecovered is recorded when a recovery comment
	// lands on a fleet report issue (and the issue is closed, when the hive
	// opened it).
	AuditActionFleetReportRecovered = "fleet_report_recovered"
	// AuditActionHoldMigrationLabelAdded is recorded for each item the
	// one-time hold-label migration puts under the new hold label
	// (hive_hold_migration.go).
	AuditActionHoldMigrationLabelAdded = "hold_migration_label_added"
	// AuditActionOriginLabelMigrated is recorded for each open item the
	// one-time provenance-label reconciler moves from a retired name
	// (from-review, origin/review, origin/reviewer) to agent/reviewer
	// (origin_labels.go).
	AuditActionOriginLabelMigrated = "origin_label_migrated"
	// AuditActionHiveIDLabelRetired is recorded for each open item the
	// boot-time self-heal sweep strips the retired hive/<hive-id> provenance
	// label from (hive_id_label_retire.go, hivecommons/hive#12539).
	AuditActionHiveIDLabelRetired = "hive_id_label_retired"
	// AuditActionClaimedByLabelMigrated is recorded for each open item the
	// one-shot sweep moves from the retired per-login
	// `hive/claimed-by-<login>` to the generic `hive/claimed-by-human`
	// (claimed_by_human_migration.go).
	AuditActionClaimedByLabelMigrated = "claimed_by_label_migrated"
	// AuditActionReporterTrustWaitNoticed is recorded when the core poller
	// posts the one-shot reporter-trust wait explanation comment.
	AuditActionReporterTrustWaitNoticed = "reporter_trust_wait_noticed"
	// AuditActionReporterTrustWaitCleared is recorded when the core poller
	// removes a needs-triage label that its wait marker proves Hive added.
	AuditActionReporterTrustWaitCleared = "reporter_trust_wait_cleared"
	// AuditActionReferenceRepoReadOnlyNoticed is recorded when boot or a
	// config reload posts the one-shot notice that derived reference repos
	// are served read-only (reference_repo_request.go, hivecommons/hive#18158).
	AuditActionReferenceRepoReadOnlyNoticed = "reference_repos_read_only_noticed"
	// AuditActionClankerRequestedParked is recorded when the
	// clanker-requested policy parks a PR (label plus one notice). The
	// pre-existing hive_label_applied reason=clanker_requested row is kept
	// for compatibility (hivecommons/hive#23935).
	AuditActionClankerRequestedParked = "clanker_requested_parked"
	// AuditActionClankerRequestedClosed is recorded when the policy closes
	// a PR from an author not approved for that repository.
	AuditActionClankerRequestedClosed = "clanker_requested_closed"
	// AuditActionClankerRequestedReclosed is recorded when the policy
	// silently re-closes a PR its author reopened.
	AuditActionClankerRequestedReclosed = "clanker_requested_reclosed"
	// AuditActionClankerRequestedWouldClose is recorded, once per PR, when
	// report mode records a PR that close would have closed.
	AuditActionClankerRequestedWouldClose = "clanker_requested_would_close"
	// AuditActionClankerRequestedReleased is recorded when the policy
	// removes its own label from a PR a person released.
	AuditActionClankerRequestedReleased = "clanker_requested_released"
	// AuditActionClankerRequestedSafetyDeferred is recorded when the hourly
	// safety limit turned a close into a park.
	AuditActionClankerRequestedSafetyDeferred = "clanker_requested_safety_deferred"
	// AuditActionClankerRequestedSkipped is recorded when the policy could
	// not decide on a PR because its approval check did not complete, at
	// most once an hour per PR.
	AuditActionClankerRequestedSkipped = "clanker_requested_skipped"
	// AuditActionClankerRequestedBacklogRun is recorded once per operator-run
	// backlog close, naming the operator and the PRs it closed.
	AuditActionClankerRequestedBacklogRun = "clanker_requested_backlog_run"
)

// Outcome values for the internal-writer audit entries' "outcome" pair.
const (
	auditOutcomeCreated   = "created"
	auditOutcomeUpdated   = "updated"
	auditOutcomeCommented = "commented"
)

// hiveWriteMeta is the invocation metadata for a hive-internal write: the
// governor system agent, the same name the auto-merge and advisory writes use.
func hiveWriteMeta() InvocationMeta {
	return InvocationMeta{Agent: AttributionAgentGovernor}
}

// InternalWriteAuditActions returns every hive-internal writer's audit action,
// in a stable order. The docs inventory is checked against it.
func InternalWriteAuditActions() []string {
	return []string{
		AuditActionSignedCommitReauthored,
		AuditActionSignedCommitSkipNoted,
		AuditActionReviewBacklogIssueFiled,
		AuditActionReviewBacklogSummaryPosted,
		AuditActionReviewBacklogBatchRouted,
		AuditActionReviewBacklogIssueClosed,
		AuditActionHiveLabelApplied,
		AuditActionRecommendationsPosted,
		AuditActionFleetReportPosted,
		AuditActionFleetReportRecovered,
		AuditActionHoldMigrationLabelAdded,
		AuditActionOriginLabelMigrated,
		AuditActionHiveIDLabelRetired,
		AuditActionReporterTrustWaitNoticed,
		AuditActionReporterTrustWaitCleared,
		AuditActionDependencyBotRebaseRequested,
		AuditActionReferenceRepoReadOnlyNoticed,
		AuditActionClankerRequestedParked,
		AuditActionClankerRequestedClosed,
		AuditActionClankerRequestedReclosed,
		AuditActionClankerRequestedWouldClose,
		AuditActionClankerRequestedReleased,
		AuditActionClankerRequestedSafetyDeferred,
		AuditActionClankerRequestedSkipped,
		AuditActionClankerRequestedBacklogRun,
		AuditActionGateProposalStaleNoted,
		AuditActionFiledForHelpCloseReleased,
	}
}
