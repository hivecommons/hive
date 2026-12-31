package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux/sandbox"
	"github.com/hivecommons/hive/pkg/atomicfile"
	"github.com/hivecommons/hive/pkg/cistatus"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/intent"
	"github.com/hivecommons/hive/pkg/rebasemerge"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/review/pipeline"
	"github.com/hivecommons/hive/pkg/scheduler"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func trustedAuthorPolicyFunc(cfg *config.Config) func() automerge.TrustedAuthorPolicy {
	return func() automerge.TrustedAuthorPolicy {
		if cfg == nil {
			return automerge.TrustedAuthorPolicy{}
		}
		p := cfg.AutoMerge.TrustedAuthors
		excludeLabels := p.ExcludeLabelSet()
		return automerge.TrustedAuthorPolicy{
			Enabled:                 p.Enabled,
			Repos:                   p.RepoSet(),
			RequireRole:             p.EffectiveRequireRole(),
			RequireGitHubPermission: p.EffectiveRequireGitHubPermission(),
			ExcludeLabels:           excludeLabels,
			HoldLabel:               p.HoldLabel(),
		}
	}
}

// mergeLaneTakesAuthorFunc answers, for the dashboard's your-turn decision,
// whether a Hive merge lane admits PRs by an author, through the same author
// gates and policies the merge sweeps are built with. Nil without a client.
func mergeLaneTakesAuthorFunc(cfg *config.Config, ghClient *github.Client) func(repo, author string) bool {
	if cfg == nil || ghClient == nil {
		return nil
	}
	engine := automerge.New(ghClient, automerge.Options{
		TrustedAuthorizer:     automerge.NewTrustedAuthorizer(cfg),
		TrustedAuthorPolicy:   trustedAuthorPolicyFunc(cfg),
		ContributorLanePolicy: contributorLanePolicyFunc(cfg),
		TrustedBotAuthors:     func() map[string]bool { return cfg.AutoMerge.TrustedBotAuthorSet() },
	})
	return engine.MergeLaneTakesAuthor
}

// mergeLaneTrustsAuthorFunc answers, for the Activity monitor, whether a merge
// lane trusts an author in a repository, through the lanes' own gates and
// policies. The client is read on every call, since the App key can replace it;
// the write permission comes from what the hive already read.
func mergeLaneTrustsAuthorFunc(cfg *config.Config, client func() *github.Client) func(repo, author string) bool {
	var mu sync.Mutex
	var engine *automerge.Engine
	var builtFor *github.Client
	return func(repo, author string) bool {
		gh := client()
		if cfg == nil || gh == nil {
			return false
		}
		mu.Lock()
		if builtFor != gh {
			engine, builtFor = automerge.New(gh, automerge.Options{
				TrustedAuthorizer:       automerge.NewTrustedAuthorizer(cfg),
				TrustedAuthorPolicy:     trustedAuthorPolicyFunc(cfg),
				ContributorLanePolicy:   contributorLanePolicyFunc(cfg),
				ContributorRegistryTier: contributorRegistryTierFunc(),
				TrustedBotAuthors:       func() map[string]bool { return cfg.AutoMerge.TrustedBotAuthorSet() },
			}), gh
		}
		e := engine
		mu.Unlock()
		return e.MergeLaneTrustsAuthor(repo, author, gh.KnownReviewRepoWriter)
	}
}

// trustedBotReviewAdvisoryFunc answers, for the dashboard's your-turn
// decision, whether the merge sweeps treat the review verdict as advisory for
// a PR's author (trusted-bot lane with trusted_bot_skip_review on). Nil
// without a client.
func trustedBotReviewAdvisoryFunc(cfg *config.Config, ghClient *github.Client) func(repo, author string) bool {
	if cfg == nil || ghClient == nil {
		return nil
	}
	engine := automerge.New(ghClient, automerge.Options{
		TrustedBotAuthors:    func() map[string]bool { return cfg.AutoMerge.TrustedBotAuthorSet() },
		TrustedBotSkipReview: func() bool { return cfg.AutoMerge.TrustedBotSkipsReview() },
	})
	return func(_, author string) bool { return engine.TrustedBotReviewAdvisory(author) }
}

// contributorLanePolicyFunc reads auto_merge.contributor_lane.* through cfg
// on every call so a config reload takes effect without a restart.
func contributorLanePolicyFunc(cfg *config.Config) func() automerge.ContributorLanePolicy {
	return func() automerge.ContributorLanePolicy {
		if cfg == nil {
			return automerge.ContributorLanePolicy{}
		}
		p := cfg.AutoMerge.ContributorLane
		tier := cfg.AutoMerge.ContributorTier
		return automerge.ContributorLanePolicy{
			Enabled:                            p.IsEnabled(),
			HiveID:                             cfg.HiveID,
			Soak:                               time.Duration(p.EffectiveSoakMinutes()) * time.Minute,
			RequireReviewerVerdict:             p.EffectiveRequireReviewerVerdict(),
			TrustedApprovalSatisfies:           cfg.Review.TrustedApprovalSatisfies,
			Repos:                              p.RepoSet(),
			ExcludeLabels:                      p.ExcludeLabelSet(),
			RequireTiers:                       p.RequireTierSet(),
			RegistryTiersSufficient:            p.EffectiveRegistryTiersSufficient(),
			AutoPromoteAfterMergedPR:           tier.EffectiveAutoPromoteAfterMerged(),
			AutoPromotionScope:                 p.EffectiveAutoPromotionScope(),
			ApproveHeldRunsForRegistryTrusted:  p.EffectiveApproveHeldRunsForRegistryTrusted(),
			OwnerApprovalReleasesWorkflowFence: p.EffectiveOwnerApprovalReleasesWorkflowFence(),
			WorkflowFenceScope:                 p.EffectiveWorkflowFenceScope(),
			WorkflowFenceScopeForRepo:          repoWorkflowFenceScopeFunc(cfg),
		}
	}
}

// repoWorkflowFenceScopeFunc resolves the contributor lane's workflow fence
// scope for one "owner/repo": its project.repo_policies[].workflow_fence_scope
// override, else the hive-wide auto_merge.contributor_lane.workflow_fence_scope.
func repoWorkflowFenceScopeFunc(cfg *config.Config) func(repo string) string {
	return func(repo string) string {
		scope, _ := cfg.RepoWorkflowFenceScope(repo)
		return scope
	}
}

// forkPRAutomationPolicyFunc reads auto_merge.fork_prs live and applies the
// process-wide HIVE_FORK_PR_AUTOMATION=0 kill switch.
func forkPRAutomationPolicyFunc(cfg *config.Config) func() automerge.ForkPRAutomationPolicy {
	return func() automerge.ForkPRAutomationPolicy {
		if cfg == nil || envDisabled(os.Getenv("HIVE_FORK_PR_AUTOMATION")) {
			return automerge.ForkPRAutomationPolicy{}
		}
		p := cfg.AutoMerge.ForkPRs
		return automerge.ForkPRAutomationPolicy{
			OKToTestEnabled: p.OKToTest.IsEnabled(),
			OKToTestMinAge:  p.OKToTest.EffectiveMinAge(),
			OKToTestRepos:   p.OKToTest.RepoSet(),
			OKToTestAppOwn:  p.OKToTest.AppOwnEnabled(),
		}
	}
}

// envDisabled reports whether v spells an explicit off switch.
func envDisabled(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "0", "false", "off", "no", "disabled":
		return true
	}
	return false
}

// stageLabelPolicyFunc reads governor.labels.stage live so a config reload
// turns the stage reconciler on/off and re-times dwell without a restart.
func stageLabelPolicyFunc(cfg *config.Config) func() automerge.StageLabelPolicy {
	return func() automerge.StageLabelPolicy {
		if cfg == nil {
			return automerge.StageLabelPolicy{}
		}
		stage := cfg.Governor.Labels.Stage
		return automerge.StageLabelPolicy{
			Enabled:                   stage.IsEnabled(),
			Dwell:                     stage.DwellOverrides(),
			StalledRequireQuiet:       stage.Stalled.IsRequireQuiet(),
			ContributorNudge:          stage.ContributorNudge.IsEnabled(),
			NudgeWithholdWhenAdopting: true,
			RenudgeInterval:           nudgeRepeatAfter(cfg),
			CIFailureCooldown:         stage.ContributorNudge.EffectiveCIFailureCooldown(),
			AbandonAfter:              stage.EffectiveAbandonAfter(),
			AbandonAfterTrusted:       stage.EffectiveAbandonAfterTrusted(),
			AbandonClose:              cfg.AbandonCloseAllowed,
			PersonAfter:               stage.Adoption.EffectivePersonAfter(),
			PersonGrace:               stage.Adoption.EffectivePersonGrace(),
			PersonTakeover:            cfg.PersonTakeoverAllowed,
			Adoption:                  stage.Adoption.IsEnabled(),
			GraceOnline:               stage.EffectiveContributorGraceOnline(),
			GraceOffline:              stage.EffectiveContributorGraceOffline(),
			AdoptAfterOffline:         stage.Adoption.EffectiveAfterOffline(),
			AdoptAfterUnregistered:    stage.Adoption.EffectiveAfterUnregistered(),
			AdoptOfflineGrace:         stage.Adoption.EffectiveOfflineGrace(),
			DraftTakeover:             cfg.HubView().DraftTakeoverEnabled(),
			AdoptInPlace:              stage.Adoption.InPlaceEnabled(),
			AdoptionStrictAttribution: stage.Adoption.StrictAttributionEnabled(),
			AdoptionAutoMerge:         stage.Adoption.AutoMergeEnabled(),
			AdoptionMaintainerPolicy:  stage.Adoption.EffectiveMaintainerPolicy(),
			AdoptAskWait:              stage.Adoption.EffectiveAskWait(),
			AdoptSupersedeCloseFirst:  stage.Adoption.Supersede.CloseFirstEnabled(),
			AdoptCloseSuperseded:      stage.Adoption.EffectiveCloseSuperseded(),
			HiveID:                    cfg.HiveID,
			AuthorKindLabels:          cfg.Governor.Labels.Author.Names(),
			RelayKnown:                contributorRelayKnown,
			OwnerAuthor:               dashboardOwnerLogin(cfg),
			HiveAuthor:                hiveIdentity(cfg).Matches,
			SharedCIIncident:          stageSharedCIIncident,
			BaseBranchRed:             stageBaseBranchRed,
			BaseRedRemembered:         stageBaseRedRemembered,
			BaseRedRememberedReady:    stageBaseRedRememberedReady,
			ForkGuard:                 stageForkGuard,
			HeldWorkflowRuns:          stageHeldWorkflowRuns,
			TransientCITriaged:        stageTransientCITriaged,
			DCORequired:               stage.DCO.RequiredFor,
			SquashOnly:                cfg.AutoMerge.SquashOnlyFor,
			QuietNotifications:        cfg.GitHub.Notifications.Quiet(),
		}
	}
}

// dashboardOwnerLogin answers StageLabelPolicy.OwnerAuthor from
// dashboard.authorized_users: an owner's PR is a person's, never adopted
// (hivecommons/hive#15202). A login the hub's list dropped within
// ownerGraceWindow still counts (hivecommons/hive#25018), so one short
// heartbeat cannot hand a person's PR to the hive.
func dashboardOwnerLogin(cfg *config.Config) func(login string) bool {
	return func(login string) bool {
		login = strings.TrimSpace(strings.TrimPrefix(login, "@"))
		if login == "" || cfg == nil {
			return false
		}
		for _, entry := range cfg.Dashboard.AuthorizedUsers {
			if name, _ := dashboard.AuthorizedUserEntry(entry); strings.EqualFold(name, login) {
				return true
			}
		}
		return hiveOwnerGrace.recent(login, ownerGraceClock())
	}
}

// reviewRepoWriterReader reads whether a login can write to a repository
// (github.Client.ReviewRepoWriter). known is false when the read failed or
// the repository is not on GitHub.
type reviewRepoWriterReader interface {
	ReviewRepoWriter(ctx context.Context, repo, login string) (writer, known bool)
}

// reviewDecidersFor reports whether author can make a HUMAN DECISION NEEDED
// call on a PR in repo, and the GitHub logins (author excluded) that can: the
// people the line is addressed to when the author cannot
// (hivecommons/hive#22567). A decider holds at least the merger role in
// dashboard.authorized_users AND write, maintain or admin on repo
// (hivecommons/hive#22716): dashboard access alone is not a role in the
// project, and a hub-managed hive's owners include people who cannot merge,
// close or label there. A login whose permission is unknown — no reader, a
// failed read, a repository on another forge — is left out, so the line falls
// back to naming no one rather than @-mentioning a non-maintainer.
// Non-GitHub identities are skipped because they cannot be @-mentioned.
func reviewDecidersFor(ctx context.Context, cfg *config.Config, perms reviewRepoWriterReader, repo, author string) (bool, []string) {
	if cfg == nil {
		return false, nil
	}
	canWrite := func(login string) bool {
		if perms == nil || strings.TrimSpace(repo) == "" {
			return false
		}
		writer, known := perms.ReviewRepoWriter(ctx, repo, login)
		return known && writer
	}
	author = strings.TrimSpace(strings.TrimPrefix(author, "@"))
	authorCanDecide := automerge.NewMergerAuthorizer(cfg)(author) && canWrite(author)
	var deciders []string
	for _, entry := range cfg.Dashboard.AuthorizedUsers {
		name, _ := dashboard.AuthorizedUserEntry(entry)
		login := strings.TrimPrefix(strings.TrimSpace(name), "github:")
		if login == "" || strings.Contains(login, ":") || config.IdentityMatchKey(login) == config.IdentityMatchKey(author) {
			continue
		}
		if role, ok := cfg.Dashboard.AuthorizedRole(login); ok && config.RoleAtLeast(role, config.RoleMerger) && canWrite(login) {
			deciders = append(deciders, login)
		}
	}
	return authorCanDecide, deciders
}

// contributorRelayKnown answers authorkind's weakest author/clanker signal:
// the login has a contributor profile on this hive, i.e. runs a relay that
// targets it. It only decides a PR whose body carries no hive marker.
func contributorRelayKnown(login string) bool {
	_, ok := dashboard.ContributorTrustTierByLogin(login)
	return ok
}

// contributorRelayVerified answers the PR decision paths' registry read
// (github.Client.SetRelayVerifiedFunc): the login has a contributor profile
// that has proven it owns the login (GitHubVerifiedAt, set only by
// reissue-token's GitHub-token validation) and is not revoked. A
// self-asserted registration alone never qualifies — POST
// /api/contribute/register takes any username — so a person's pull request
// never takes a direction on an impostor profile's say-so.
func contributorRelayVerified(login string) bool {
	tier, verified, ok := dashboard.ContributorTierAndVerifiedByLogin(login)
	return ok && verified && !strings.EqualFold(strings.TrimSpace(tier), dashboard.ContributorTierRevoked)
}

// contributorRegistryTierFunc answers the contributor-lane registry
// admission path from the contributor registry on the hive's PVC
// (dashboard.ContributorTrustTierByLogin), so an operator-granted trusted
// tier admits a contributor's PR without a linked issue or claim marker.
func contributorRegistryTierFunc() automerge.ContributorRegistryTierFunc {
	return dashboard.ContributorTrustTierByLogin
}

// contributorLaneReviewerConfigured reports whether any enabled
// agent is a reviewer under the dispatcher's own rule (review.ReviewCapable).
// With no reviewer the contributor-lane tier skips (contributor-lane:
// no-reviewer, #12041): nobody can produce a verdict, so those PRs wait for a
// human instead of merging unreviewed.
func contributorLaneReviewerConfigured(cfg *config.Config) bool {
	configured, _ := contributorLaneReviewerAvailability(cfg)
	return configured
}

// A pause temporarily prevents dispatch; it does not remove a reviewer or
// invalidate a verdict it already recorded.
func contributorLaneReviewerAvailability(cfg *config.Config) (configured, available bool) {
	if cfg == nil {
		return false, false
	}
	allowed := review.ReviewerAgentSet(cfg.Review.ReviewerAgents)
	for name, ac := range cfg.EnabledAgents() {
		if ac.OnDemand {
			continue
		}
		if review.ReviewCapable(review.CapabilityFromConfig(name, ac), allowed) {
			configured = true
			available = available || !ac.Paused
		}
	}
	return configured, available
}

// contributorLaneReviewDispatched reports whether the review planner asks
// reviewers for new heads at all. It mirrors planReviewDispatchWith's
// answeredOnly rule: with review.require_approval or review.fan_out off the
// planner hands out only maintainer-answered fix work, never a review.
func contributorLaneReviewDispatched(cfg *config.Config) bool {
	return cfg != nil && cfg.Review.ReviewDispatchEnabled()
}

// contributorLaneVerdictFunc answers the contributor-lane reviewer gate from
// the same durable review-verdicts.json the merge-eligibility gate reads
// (review.Artifact.HasAggregateApproval). An unreadable artifact with a
// reviewer configured fails closed: Configured=true, Approved=false. A head
// with no aggregate on a hive that never dispatches the review swarm is
// marked ReviewOff: no verdict is on its way, and the lane says so
// (contributor-lane:review-off) instead of waiting at no-verdict forever.
func contributorLaneVerdictFunc(cfg *config.Config, logger *slog.Logger) automerge.ContributorLaneVerdictFunc {
	return func(repo string, number int, headSHA string) automerge.ContributorLaneVerdict {
		configured, available := contributorLaneReviewerAvailability(cfg)
		if !configured {
			return automerge.ContributorLaneVerdict{}
		}
		reviewOff := !contributorLaneReviewDispatched(cfg)
		artifact, err := review.LoadArtifact("")
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				// Nothing was ever reviewed: no verdict for this head either.
				return withVerifiedReviewBundle(cfg, repo, number, headSHA, automerge.ContributorLaneVerdict{Configured: true, ReviewOff: reviewOff, ReviewPaused: !available})
			}
			if logger != nil {
				logger.Warn("contributor-lane verdict gate: review-verdicts.json unavailable; failing closed", "error", err)
			}
			return withVerifiedReviewBundle(cfg, repo, number, headSHA, automerge.ContributorLaneVerdict{Configured: true, ReviewPaused: !available})
		}
		approved := artifact.HasAggregateApproval(repo, number, headSHA)
		v := contributorLaneVerdictFromArtifact(artifact, repo, number, headSHA, approved)
		v.ReviewOff = reviewOff && !approved && strings.TrimSpace(v.Verdict) == ""
		v.ReviewPaused = !available
		return withVerifiedReviewBundle(cfg, repo, number, headSHA, v)
	}
}

// reviewVerdictHoldFunc answers the self-merge sweep's review verdict gate
// (#12374) from review-verdicts.json, whatever review.require_approval says.
// A missing artifact means nothing was ever reviewed and holds nothing; an
// unreadable one fails closed, because it may be hiding a requires_human
// verdict.
func reviewVerdictHoldFunc(logger *slog.Logger) automerge.ReviewVerdictHoldFunc {
	return func(repo string, number int) automerge.ReviewVerdictHold {
		artifact, err := review.LoadArtifact("")
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return automerge.ReviewVerdictHold{}
			}
			if logger != nil {
				logger.Warn("review verdict gate: review-verdicts.json unreadable; failing closed", "repo", repo, "pr", number, "error", err)
			}
			return automerge.ReviewVerdictHold{Held: true, Verdict: string(review.VerdictRequiresHuman)}
		}
		hold, ok := artifact.VerdictHoldFor(repo, number)
		if !ok {
			return automerge.ReviewVerdictHold{}
		}
		return automerge.ReviewVerdictHold{Held: true, Verdict: string(hold.Verdict), HeadSHA: hold.HeadSHA, RecordedAt: hold.RecordedAt, Verdicts: hold.Verdicts}
	}
}

// reviewHoldReleaseRecorder keeps the person's release the sweep's review
// verdict gate found, so /api/review/pipeline and the dashboard's your-turn
// decision stop holding a PR the sweep treats as released (#12962). A failed
// write only leaves the board holding the PR; the merge is unaffected.
func reviewHoldReleaseRecorder(logger *slog.Logger) automerge.ReviewHoldReleaseFunc {
	return func(repo string, number int, release github.ReviewHoldRelease) {
		if err := github.RecordReviewHoldRelease("", repo, number, release); err != nil && logger != nil {
			logger.Warn("review verdict gate: recording a person's release failed", "repo", repo, "pr", number, "error", err)
		}
	}
}

// prDecisionAskedFunc answers the un-park sweep's PRDecisionAsked from the
// review-verdicts.json the contributor-lane gate and the Decide card read:
// the newest verdict recorded for the PR, as contributorLaneVerdictFromArtifact
// builds it for its head, asks a person to decide when the stage engine
// would park that head for it (stageengine.VerdictNeedsHuman) or the Decide
// card shows its requires_human hold (pipeline.RequiresHuman). It was asked
// when that verdict was first recorded (Aggregate.FirstRecorded). The artifact
// is read once per sweep pass, not once per PR. A missing or unreadable
// artifact asks nothing, so PRs are admitted by their stage label alone, as
// before. nil with no reviewer configured: no verdict is ever recorded.
func prDecisionAskedFunc(cfg *config.Config, logger *slog.Logger) func(repo string, number int) (string, time.Time, bool) {
	if !contributorLaneReviewerConfigured(cfg) {
		return nil
	}
	load := sync.OnceValues(func() (review.Artifact, error) {
		artifact, err := review.LoadArtifact("")
		if err != nil && !errors.Is(err, os.ErrNotExist) && logger != nil {
			logger.Warn("issue un-park sweep: review-verdicts.json unreadable; PRs take /hive decision by stage label only this pass", "error", err)
		}
		return artifact, err
	})
	return func(repo string, number int) (string, time.Time, bool) {
		artifact, err := load()
		if err != nil {
			return "", time.Time{}, false
		}
		var newest review.Aggregate
		found := false
		for _, item := range artifact.Items {
			item = item.Normalize()
			if item.Number != number || !strings.EqualFold(strings.TrimSpace(item.Repo), strings.TrimSpace(repo)) {
				continue
			}
			if !found || item.RecordedAt.After(newest.RecordedAt) {
				newest, found = item, true
			}
		}
		head := strings.TrimSpace(newest.HeadSHA)
		if !found || head == "" {
			return "", time.Time{}, false
		}
		v := contributorLaneVerdictFromArtifact(artifact, repo, number, head, artifact.HasAggregateApproval(repo, number, head))
		if v.Approved || !(stageengine.VerdictNeedsHuman(prstage.Detail{Verdict: v, VerdictKnown: true}) || pipeline.RequiresHuman(&newest)) {
			return "", time.Time{}, false
		}
		return head, newest.FirstRecorded(), true
	}
}

// contributorNudgeFindingLimit caps the findings a contributor nudge lists
// on a changes_requested; the rest are counted in one line. The reviewer
// summaries it lists instead, when the verdict has no finding, share the cap.
const contributorNudgeFindingLimit = 5

func contributorLaneVerdictFromArtifact(artifact review.Artifact, repo string, number int, headSHA string, approved bool) automerge.ContributorLaneVerdict {
	var match review.Aggregate
	var ok bool
	for _, item := range artifact.Items {
		item = item.Normalize()
		if item.Number == number && strings.EqualFold(strings.TrimSpace(item.Repo), strings.TrimSpace(repo)) && review.SameHeadSHA(item.HeadSHA, headSHA) {
			if !ok || item.RecordedAt.After(match.RecordedAt) {
				match = item
				ok = true
			}
		}
	}
	if ok {
		return automerge.ContributorLaneVerdict{
			Configured:         true,
			Approved:           approved && match.MergeEligible && match.Verdict == review.VerdictApprove,
			ReviewAskedAt:      headReviewAskedAt(match, approved),
			Verdict:            string(match.Verdict),
			DecisionRequested:  match.DecisionRequested,
			DecisionQuestion:   match.DecisionQuestion,
			DecisionFinding:    match.DecisionFinding,
			RedundantOf:        match.RedundantOf,
			HumanSummaries:     append([]string(nil), match.HumanSummaries...),
			FindingAsks:        match.FindingAsks(contributorNudgeFindingLimit),
			SummaryAsks:        match.BlockSummaryAsks(contributorNudgeFindingLimit),
			HiveAuthoredKnown:  match.HiveAuthoredKnown,
			HiveAuthored:       match.HiveAuthored,
			FixCycleCapReached: review.FixCycleCapReached(match),
		}
	}
	return automerge.ContributorLaneVerdict{Configured: true, Approved: approved}
}

// headReviewAskedAt is the earliest time one of the reviews behind match,
// the newest verdict for a head, was asked for (its report's DispatchedAt),
// when match is an approving, merge-eligible verdict: every review behind
// the approve was asked for at or after it, so each reviewer read the pull
// request no earlier. Zero otherwise, and zero unless every perspective the
// verdict holds has a report for the head and every report has a dispatch
// time: an advisory review, or a report the relay does not treat as a
// dispatch's own answer, has none, and with one missing the earliest known
// time could be later than the true earliest. A verdict re-stamped from an
// earlier head with no review session holds no report and has none. It is
// not when a report was received, and not RecordedAt or FirstRecordedAt: a
// review takes minutes, so a reply written while it ran is older than the
// report's arrival although the reviewer never saw it.
func headReviewAskedAt(match review.Aggregate, approved bool) time.Time {
	if !approved || !match.MergeEligible || match.Verdict != review.VerdictApprove || len(match.Perspectives) == 0 {
		return time.Time{}
	}
	reported := map[review.Perspective]bool{}
	var first time.Time
	for _, r := range match.ReportReceipts {
		if r.DispatchedAt.IsZero() {
			return time.Time{}
		}
		reported[r.Perspective] = true
		if first.IsZero() || r.DispatchedAt.Before(first) {
			first = r.DispatchedAt
		}
	}
	for p := range match.Perspectives {
		if !reported[p] {
			return time.Time{}
		}
	}
	return first
}

func sentinelTrustedAuthorFunc(cfg *config.Config, ghClient *github.Client) func(repo, login string) github.SentinelAuthorTrust {
	return func(repo, login string) github.SentinelAuthorTrust {
		login = strings.TrimSpace(login)
		if cfg == nil || login == "" {
			return github.SentinelAuthorTrust{}
		}
		if ghClient != nil && strings.EqualFold(login, ghClient.AppBotLogin()) {
			return github.SentinelAuthorTrust{Trusted: true, Reason: "hive agent"}
		}
		if cfg.AutoMerge.TrustedBotAuthorSet()[strings.ToLower(login)] {
			return github.SentinelAuthorTrust{Trusted: true, Reason: "allow-listed bot"}
		}
		if decision := automerge.NewTrustedAuthorizer(cfg)(login, config.RoleOwner); decision.Allowed {
			return github.SentinelAuthorTrust{Trusted: true, Reason: "owner"}
		}
		policy := trustedAuthorPolicyFunc(cfg)()
		repoAllowed := len(policy.Repos) == 0 || policy.Repos[strings.ToLower(strings.TrimSpace(repo))]
		if policy.Enabled && repoAllowed {
			if decision := automerge.NewTrustedAuthorizer(cfg)(login, policy.RequireRole); decision.Allowed {
				return github.SentinelAuthorTrust{Trusted: true, Reason: "trusted author"}
			}
		}
		return github.SentinelAuthorTrust{}
	}
}

// mergeEligiblePath is a var (not a const) only so tests can point
// mergeTargetEligible at a temp file; production never reassigns it.
var mergeEligiblePath = scheduler.MergeEligiblePath

// acmmHoldGatedMinLevel / acmmHoldGatedMaxLevel bracket the ACMM levels whose
// merge policy is "hold-gated" — every agent-opened PR gets the ready-for-review
// gate label (the literal "hold" before hivecommons/hive#18468) and
// no agent merges (see src/pkg/config/packs/level-{3,4,5}.yaml). L1/L2 are
// "manual" (agents open no PRs) and L6 is "auto-merge on green CI, no hold
// label", so both fall outside this range. Used by the F6 hold-label decider.
const (
	acmmHoldGatedMinLevel = 3
	acmmHoldGatedMaxLevel = 5
)

// shouldHoldAgentPR decides whether a freshly opened agent PR must carry the
// ready-for-review gate label. The general ACMM hold gate applies to every role at L3-L5.
// Outreach adds one level-independent reason: a PR that targets a repository
// OTHER than the ones the outreach agent is working on behalf of (ownsRepo
// false) is public speech into somebody else's project and stays
// human-reviewed even at L6. An outreach PR into the agent's own repo —
// README, ADOPTERS.md, docs, keyword tweaks in a hive-managed repo — is an
// ordinary hive PR and flows through normal review and auto-merge (operator
// decision, 2026-10-16). A nil ownsRepo fails closed to "cross-repo", so a
// wiring mistake can only hold too much, never too little.
//
// The red-team lane (hivecommons/hive#17420) adds a second level-independent
// reason: its PRs change the ioscan red-team corpus and the published block
// rate, and the lane's whole output is adversarial text. Its policy promises
// "hold at every ACMM level, including L6"; alwaysHold is the server-side
// enforcement of that promise, keyed on the authenticated agent's role/base
// name from config, so a prompt that forgets the label cannot open an
// auto-merge path. A nil alwaysHold simply adds no reason.
func shouldHoldAgentPR(agentName, repo string, level int, ownsRepo func(agent, repo string) bool, alwaysHold func(agent string) bool) bool {
	if alwaysHold != nil && alwaysHold(agentName) {
		return true
	}
	if isOutreachAgent(agentName) {
		if ownsRepo == nil || !ownsRepo(agentName, repo) {
			return true
		}
	}
	return level >= acmmHoldGatedMinLevel && level <= acmmHoldGatedMaxLevel
}

func isOutreachAgent(agentName string) bool {
	return strings.EqualFold(strings.TrimSpace(agentName), "outreach")
}

// mergeableJSONUnknown is the explicit wire value for "mergeability was never
// determined". It is spelled out rather than left as "" so a consumer reading
// merge-eligible.json cannot mistake an unpopulated field for a definitive
// "no" — the failure mode that made every PR read as unmergeable.
const mergeableJSONUnknown = "unknown"

// mergeTargetEligible reports whether (repo, number) currently appears in the
// governor's merge-eligible.json AT the expected head SHA. It reads the file
// FRESH on every call (never caches) because eligibility is recomputed each
// governor cycle — a stale cache could authorize a PR that has since fallen out
// of the list. On any read/parse error it returns false (FAIL CLOSED): if we
// cannot prove the target is eligible, we must not authorize the merge.
//
// M4 (CWE-367, TOCTOU): the governor records the head SHA it observed when it
// deemed the PR eligible (eligiblePR.HeadSHA). A branch can move between that
// review and the merge relay firing, so matching (repo, number) alone would let
// a moved head merge at a commit the governor never vetted. We therefore also
// require the entry's stored head_sha to equal expectSHA. A mismatch — or a
// stored SHA that is empty (governor could not observe it) — fails closed; the
// relay's SHA pin then fails the merge cleanly if a stale request slips through.
//
// merge-eligible.json stores repos as "owner/repo"; a MergeRequest.Repo may be
// bare ("repo") or fully qualified ("owner/repo"). We match on the bare repo
// name (the segment after the last "/") plus the number, so both request forms
// resolve to the same eligible entry without depending on the org prefix.
func mergeTargetEligible(repo string, number int, expectSHA string) bool {
	data, err := os.ReadFile(mergeEligiblePath)
	if err != nil {
		return false // fail closed: no list ⇒ nothing is eligible
	}
	var payload struct {
		Items []struct {
			Number  int    `json:"number"`
			Repo    string `json:"repo"`
			HeadSHA string `json:"head_sha"`
		} `json:"merge_eligible"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return false // fail closed: unparseable list ⇒ deny
	}
	want := bareRepoName(repo)
	wantSHA := strings.TrimSpace(expectSHA)
	for _, it := range payload.Items {
		if it.Number == number && bareRepoName(it.Repo) == want {
			// M4: bind authorization to the governor-observed head. An empty
			// stored SHA cannot be proven to match, so it fails closed rather
			// than authorizing an unpinned head.
			return strings.TrimSpace(it.HeadSHA) != "" && strings.TrimSpace(it.HeadSHA) == wantSHA
		}
	}
	return false
}

// bareRepoName returns the repo segment after the last "/", so "owner/repo" and
// "repo" compare equal. Used to match a MergeRequest.Repo against the
// "owner/repo" entries in merge-eligible.json regardless of prefix.
func bareRepoName(repo string) string {
	if i := strings.LastIndex(repo, "/"); i >= 0 {
		return repo[i+1:]
	}
	return repo
}

// bindMergeAuthz wraps the manager's agent/UID/CanMerge authorizer with the
// F4 target-binding checks (CWE-863). The inner authz owns the "may this agent
// merge at all" decision; this wrapper owns "is THIS specific target one the
// governor deemed eligible, at a pinned SHA". Both must pass before MergePR is
// reached. Ordering: run the agent/UID/CanMerge check first (cheapest, and it
// gives the clearest denial reason), then the SHA + eligible-list binding.
func bindMergeAuthz(inner func(agent string, fileUID int, repo string) error) github.MergeRequestAuthorizer {
	return func(agent string, fileUID int, repo string, number int, expectSHA string) error {
		if err := inner(agent, fileUID, repo); err != nil {
			return err
		}
		// (a) Require a pinned head SHA. An empty expectSHA means "merge whatever
		// HEAD is now", which is the TOCTOU hole: a PR that was eligible when the
		// governor last looked could have had a malicious commit pushed since.
		// MergePR passes expectSHA as the required head SHA, so a moved head fails
		// cleanly — but only if we insist it is set.
		if strings.TrimSpace(expectSHA) == "" {
			return fmt.Errorf("merge target %s#%d has no expected head SHA — refusing to merge an unpinned head (TOCTOU guard)", repo, number)
		}
		// (b) Require the target to be in the governor's current merge-eligible
		// list AT the expected head SHA. This binds authorization to a PR the
		// hive actually deemed landable this cycle, at the exact commit it
		// reviewed, so an injected agent cannot request landing an arbitrary
		// reachable PR (e.g. its own) whose required checks happen to pass, nor
		// land an eligible PR at a head that moved after review (M4, CWE-367).
		// Read fresh + fail closed (see mergeTargetEligible).
		if !mergeTargetEligible(repo, number, expectSHA) {
			return fmt.Errorf("merge target %s#%d is not in the current merge-eligible list at head %s — only governor-approved PRs may be landed via the merge relay, and only at the reviewed head SHA", repo, number, expectSHA)
		}
		return nil
	}
}

// relayLanePolicyGate builds the merge-request relay's lane-policy gate on
// the client the relays run on: an auto-merge engine over the same Options
// (and therefore the same live contributor-lane policy, registry lookup and
// reviewer verdicts) the sweep uses, asked RelayMergeRefusal per request.
// Observed live on hivecommons/docs#401: without it, a scanner's merge
// request landed an untrusted-tier contributor's PR that the contributor
// lane would have refused on tier and soak alone.
func relayLanePolicyGate(opts automerge.Options) func(*github.Client) github.MergeRequestPolicyGate {
	return func(c *github.Client) github.MergeRequestPolicyGate {
		if c == nil {
			return nil
		}
		return automerge.New(c, opts).RelayMergeRefusal
	}
}

// relayNativeQueueOptedIn builds the merge relay's native-queue opt-in check:
// the auto-merge engine's NativeQueueOptedIn over the same options (and so the
// same live auto_merge.native_merge_queue policy) the lanes use.
func relayNativeQueueOptedIn(opts automerge.Options) func(*github.Client) func(repo, base string) bool {
	return func(c *github.Client) func(repo, base string) bool {
		if c == nil {
			return nil
		}
		return automerge.New(c, opts).NativeQueueOptedIn
	}
}

// relayTrainAdmission builds the approvals' question to the merge engine, "put
// this pull request in line for a merge train", over the same options (and so
// the same live auto_merge.train_pull_request policy) the lanes use.
func relayTrainAdmission(opts automerge.Options) func(*github.Client) func(ctx context.Context, repo string, number int) bool {
	return func(c *github.Client) func(ctx context.Context, repo string, number int) bool {
		if c == nil {
			return nil
		}
		return automerge.New(c, opts).AdmitApprovedToTrain
	}
}

// relayMergeTrainLandGate builds the merge train's last tested-tree check for
// the client the relays run on (hivecommons/hive#26341): the auto-merge
// engine's MergeTrainLastCheck and MergeTrainLanded over the same options
// (and so the same live auto_merge.merge_train.stack policy, and the same
// shared preparation store) the lanes use, so a relayed merge and the
// dashboard's merge-now on this client are held to the invariant the sweep's
// executeMergeEffect enforces, and a merge that passes it is recorded as the
// stack's own.
func relayMergeTrainLandGate(opts automerge.Options) func(*github.Client) (github.MergeTrainLastCheckFunc, github.MergeTrainLandedFunc) {
	return func(c *github.Client) (github.MergeTrainLastCheckFunc, github.MergeTrainLandedFunc) {
		if c == nil {
			return nil, nil
		}
		engine := automerge.New(c, opts)
		return engine.MergeTrainLastCheck, engine.MergeTrainLanded
	}
}

var (
	mergeEligibleLaneGateMu sync.RWMutex
	mergeEligibleLaneGate   github.MergeRequestPolicyGate
)

// setMergeEligibleLaneGate installs the lane-policy gate the merge relay
// uses so the merge-eligible classifier asks the same question.
func setMergeEligibleLaneGate(g github.MergeRequestPolicyGate) {
	mergeEligibleLaneGateMu.Lock()
	mergeEligibleLaneGate = g
	mergeEligibleLaneGateMu.Unlock()
}

// relayLaneRefusal returns the contributor-lane refusal the merge relay would
// give for pr, or "" when the relay would let it through. A PR the relay
// refuses must not be listed merge-eligible: hive-merge on it is a wasted
// attempt every kick, and the contributor lane merges it itself when ready.
// It reuses the relay's gate (automerge.Engine.RelayMergeRefusal) rather than
// restating the rule. The gate itself owns author exemptions: hive attribution
// describes provenance, not contributor trust, and for the hive's own and
// trusted authors' PRs it runs the linked-issue and decision gates, so a PR
// held by either is not listed. An unreadable gate leaves the
// PR listed — the relay still re-checks it at merge time.
//
// The gate's deadline is derived from the caller's ctx, not from
// context.Background(): a hive that has been told to shut down must stop
// asking GitHub about PRs it will never act on (hivecommons/hive#24638). A
// ctx that is already done returns "" without calling the gate; the caller
// abandons the pass in that case.
func relayLaneRefusal(ctx context.Context, pr github.PullRequest, fullRepo string, logger *slog.Logger) string {
	mergeEligibleLaneGateMu.RLock()
	gate := mergeEligibleLaneGate
	mergeEligibleLaneGateMu.RUnlock()
	if gate == nil {
		return ""
	}
	if ctx.Err() != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	refusal, err := gate(ctx, fullRepo, pr.Number, pr.HeadSHA)
	var hold *github.TrainHoldError
	if errors.As(err, &hold) {
		// Ready, and only waiting for the open merge train: it stays listed,
		// and the relay keeps a request for it queued until the train is done.
		return ""
	}
	if err != nil {
		logger.Warn("merge-eligible lane gate could not evaluate PR; leaving it listed", "repo", fullRepo, "number", pr.Number, "error", err)
		return ""
	}
	if refusal != "" {
		logger.Info("excluding PR from merge-eligible: contributor lane refuses the merge relay", "repo", fullRepo, "number", pr.Number, "refusal", refusal)
	}
	return refusal
}

// relayRefusalNeedsMaintainer reports trust admission failures using the
// stage engine's existing classification. Soak, head age and pending review
// are temporary gates, not requests for a maintainer merge.
func relayRefusalNeedsMaintainer(refusal string) bool {
	reason, ok := relayRefusalReason(refusal)
	return ok && prstage.HumanMergeReason(reason) == prstage.HumanMergeReasonUntrustedAuthor
}

// relayRefusalReason is the lane's skip reason inside a relay refusal (the
// text after the prefix and the author, before the detail in parentheses),
// and false when refusal is not a relay refusal.
func relayRefusalReason(refusal string) (string, bool) {
	if !strings.HasPrefix(refusal, automerge.RelayMergeRefusalPrefix) {
		return "", false
	}
	_, reason, ok := strings.Cut(refusal, ": ")
	if !ok {
		return "", false
	}
	reason, _, _ = strings.Cut(reason, " (")
	return strings.TrimSpace(reason), true
}

// ciReportingStallFor reads the CI evaluation's recorded stall; a test
// replaces it.
var ciReportingStallFor = github.CIReportingStallFor

// relayRefusalCIReportingStall is the structured stall behind a relay
// refusal whose lane reason is the hive's own ci-reporting-stalled reason
// (anchored at the start of the lane reason relayRefusalReason splits
// off the refusal), read from the observation the CI evaluation recorded for this
// PR's exact head (github.CIReportingStallFor). The reason text is only the
// trigger, never the data: a lane reason such as "check-failing:<name>"
// carries a contributor-chosen check name and is not the stall. Display only
// (MergeVerdict.CIReportingStall).
func relayRefusalCIReportingStall(refusal, fullRepo string, pr github.PullRequest) *github.CIReportingObservation {
	if strings.TrimSpace(pr.HeadSHA) == "" {
		return nil
	}
	reason, ok := relayRefusalReason(refusal)
	if !ok || !strings.HasPrefix(reason, github.CIReportingStalledPrefix) {
		return nil
	}
	observation, ok := ciReportingStallFor(fullRepo, pr.Number, pr.HeadSHA)
	if !ok || observation.State != "stalled" || !strings.EqualFold(observation.HeadSHA, pr.HeadSHA) {
		return nil
	}
	return &observation
}

// eligibleCIReportingStall is the recorded stall behind a verdict whose CI
// still reads pending: the hive's own PRs take at most a
// current-base relay refusal, never a CI-reporting one, so
// relayRefusalCIReportingStall never sees theirs, and the merge step waits on
// the check all the same. Display only (MergeVerdict.CIReportingStall).
func eligibleCIReportingStall(fullRepo string, pr github.PullRequest) *github.CIReportingObservation {
	if pr.CIStatus != "pending" || strings.TrimSpace(pr.HeadSHA) == "" {
		return nil
	}
	observation, ok := ciReportingStallFor(fullRepo, pr.Number, pr.HeadSHA)
	if !ok || observation.State != "stalled" || !strings.EqualFold(observation.HeadSHA, pr.HeadSHA) {
		return nil
	}
	return &observation
}

// relayRefusalNoLaneMerges reports a relay refusal no Hive lane will ever
// clear on its own: one that needs a maintainer (relayRefusalNeedsMaintainer),
// the lane switched off (automerge.RelayLaneReasonDisabled) or scoped to
// other repos (automerge.RelayLaneReasonRepoNotAllowed), or a diff fence the
// lane never lifts by itself: a change to workflow files
// (prstage.ContributorLaneReasonWorkflowPath, released only by a person's
// approval of the head or merged by a person) or one that removes tests
// (prstage.ContributorLaneReasonTestsRemoved, which no approval overrides).
// Left out, a stage 090 PR fenced that way reached no one and fell through to
// the Overview card's "No rule matched". A soak, a head too new or a pending
// verdict clears by itself, so it is not one.
func relayRefusalNoLaneMerges(refusal string) bool {
	if relayRefusalNeedsMaintainer(refusal) {
		return true
	}
	reason, ok := relayRefusalReason(refusal)
	if !ok {
		return false
	}
	switch reason {
	case automerge.RelayLaneReasonDisabled, automerge.RelayLaneReasonRepoNotAllowed,
		prstage.ContributorLaneReasonWorkflowPath, prstage.ContributorLaneReasonTestsRemoved:
		return true
	}
	return false
}

// relayRefusalVerdict is the merge verdict of a PR that passed every merge
// gate but whose merge relay the contributor-lane gate refuses. It is
// outstanding with the refusal as its reason. A refusal no Hive lane will
// clear (relayRefusalNoLaneMerges: a trust or admission reason, the lane off
// or scoped to other repos, or a workflow-file or tests-removed fence) is
// also a hand merge in a repo whose
// auto-merge is on: only a person can land that PR, and without HandMerge it
// reached no one (a trust refusal is listed under needs_maintainer_merge for
// the scheduler, which the dashboard does not read). In a repo whose
// auto-merge is off the verdict is left to handMergeVerdict, which marks
// every outstanding verdict there and names the switch, so that result is
// unchanged. A temporary refusal (a soak, a head too new, a pending verdict)
// is never a hand merge here: the lane merges the PR itself once it clears.
// HandMerge is display only; the bucket and needs_maintainer_merge are
// decided by the caller as before.
func relayRefusalVerdict(refusal string, repoAutoMergeOff bool) github.MergeVerdict {
	v := github.MergeVerdict{State: github.MergeVerdictOutstanding, Reason: refusal}
	if repoAutoMergeOff || !relayRefusalNoLaneMerges(refusal) {
		return v
	}
	v.HandMerge = true
	v.Reason = strings.TrimSpace(refusal) + "; " + relayRefusalHandMergeReason
	return v
}

// relayRefusalHandMergeReason is the tail relayRefusalVerdict adds to a
// relay refusal no Hive lane will clear.
const relayRefusalHandMergeReason = "no Hive lane merges this PR, so a person merges it"

// mergeableJSON renders a tri-state mergeability verdict for the
// merge-eligible.json marker, mapping the unknown zero value to an explicit
// "unknown" rather than an empty string.
func mergeableJSON(m github.Mergeable) string {
	if m == github.MergeableUnknown {
		return mergeableJSONUnknown
	}
	return string(m)
}

// anyRequiredCheckFailing reports whether any of a PR's failing check names
// is in the operator-declared required set.
func anyRequiredCheckFailing(failing []string, required map[string]bool) bool {
	for _, name := range failing {
		if required[name] {
			return true
		}
	}
	return false
}

// mergeBucket is where the merge-eligible classifier files a PR: the
// merge-eligible.json list, the ci-failing.json list, or neither.
type mergeBucket int

const (
	mergeBucketSkip mergeBucket = iota
	mergeBucketFailing
	mergeBucketEligible
	mergeBucketConflict
)

// mergeGates bundles the per-tick inputs the classifier applies beyond the
// PR itself: the intent and review artifacts and the operator's
// required-check set.
type mergeGates struct {
	enforceIntent         bool
	intentVerdicts        map[string]intent.Verdict
	requireReviewApproval bool
	shadowReview          bool
	reviewArtifact        review.Artifact
	reviewLoaded          bool
	// trustedApprovalMerger is set only while review.trusted_approval_satisfies
	// is on (trustedApprovalSatisfiesMerger): a trusted merger's APPROVED
	// review on the head then stands in for a missing or incomplete swarm
	// verdict (trustedApprovalStandsIn, hivecommons/hive#24888). nil keeps
	// the review gate as it was.
	trustedApprovalMerger automerge.MergerAuthorizer
	requiredChecks        map[string]bool
	// adopted marks a contributor PR the hive adopted in place (stage 074):
	// the hive's fix lane owns its branch, so merge-only blocks such as the
	// sentinel alert do not keep its red CI or conflict from the fixer.
	adopted bool
	// repoAutoMergeOff is config.RepoAutoMergeEnabled(repo) == false: every
	// Hive merge sweep skips the repo ("repo-auto-merge-disabled"), so a PR
	// that passes every other gate is still not one the sweep would merge.
	repoAutoMergeOff bool
	// mergeQueueRequired is set when a sweep's merge into this PR's base was
	// refused because the base only accepts merges through GitHub's merge
	// queue (hiveMergeQueueBases). Hive merges over REST and cannot
	// enqueue, so no sweep will merge the PR.
	mergeQueueRequired bool
	// humanMergeRule is the live auto_merge.human_merge_title_prefixes /
	// human_merge_labels rule (humanMergeRuleFor). Every Hive merge lane
	// refuses a PR it matches with human-merge-required, so the classifier
	// applies it too (humanMergeRuleReason). The zero value is the default
	// rule, and the human-merge-path label counts whatever the rule lists.
	humanMergeRule prstage.HumanMergeRule
	// offGitHub marks a PR on a repo that lives on a non-GitHub forge
	// (GitLab, Gitea, Forgejo). The forge enumeration reads CI and
	// mergeability only on Forgejo (hivecommons/hive#20364), so an empty
	// CIStatus means "never read", not "nothing to wait on"
	// (hivecommons/hive#20360).
	offGitHub bool
}

// classifyMergeEligibility is THE merge-eligibility rule: the one place that
// decides whether a PR goes to merge-eligible.json (the sweep would merge it
// now), ci-failing.json (its author has CI to fix), or neither. It returns
// the bucket and, for the dashboard, the same decision as a MergeVerdict with
// the reason spelled out (hivecommons/hive#7478): the pill is painted from
// this verdict, so green on the card means exactly what the sweep means by
// eligible, and never the looser "GitHub says mergeable".
//
// intentReason is non-empty only when the intent gate excluded the PR; the
// caller logs it (the log line carries the verdict tier, which this function
// does not need).
func classifyMergeEligibility(pr github.PullRequest, held bool, fullRepo string, g mergeGates) (bucket mergeBucket, verdict github.MergeVerdict, intentReason string) {
	// Whether the review returned this head for changes is a fact about the
	// head, not about which gate failed first: a red check, an intent
	// refusal or an unverified CI run can stop a returned head before the
	// review gate does, and that head must not become a hand merge either.
	// Every return below keeps its own bucket and reason; only the flag is
	// added.
	changesRequested := reviewChangesRequestedHead(g, fullRepo, pr)
	defer func() {
		if changesRequested {
			verdict.ReviewChangesRequested = true
		}
	}()
	// blockedOrOutstanding is the verdict for a PR the sweep will not take
	// for a reason of its own: the state still depends on what GitHub says,
	// because a conflicting PR is blocked whatever else is outstanding, and
	// one whose mergeability was never fetched is unknown, not amber. The
	// sweep's reason is kept in every state (hivecommons/hive#7515): on a
	// protected branch a red required check or a missing review is exactly
	// what makes GitHub say "blocked", so dropping it for the bare enum sent
	// the operator to GitHub to learn what this function already knew.
	blockedOrOutstanding := func(reason string) github.MergeVerdict {
		switch pr.Mergeable {
		case github.MergeableNo:
			return github.MergeVerdict{State: github.MergeVerdictBlocked, Reason: notMergeableReason(pr, reason)}
		case github.MergeableUnknown:
			return github.MergeVerdict{State: github.MergeVerdictUnknown, Reason: mergeabilityUnknownReason + "; " + reason}
		}
		return github.MergeVerdict{State: github.MergeVerdictOutstanding, Reason: reason}
	}

	if pr.Draft {
		return mergeBucketSkip, github.MergeVerdict{State: github.MergeVerdictBlocked, Reason: "draft — mark ready for review to enter the sweep"}, ""
	}
	// needs-rebase is prow's conflict marker, not a hold: it must reach the
	// conflict bucket below so the fix lane rebases the PR. Skipping on it
	// here left every conflicting PR prow had labelled (including adopted
	// contributor PRs) out of ci-failing.json for good.
	// The sentinel alert is likewise a MERGE block, not a repair block, on
	// a PR the hive adopted in place (stage 074): the hive owns that branch
	// now, so a red or conflicted adopted PR still reaches its fixer below
	// and only the merge stays with a maintainer. Skipping on it here left
	// hivecommons/hive#13252 (adopted, sentinel-alert, red tests) out of
	// ci-failing.json for hours with nobody kicked to fix it.
	sentinelMergeBlock := false
	if reason := automergeBlockLabelReason(pr.Labels, hiveAuthoredPR(pr)); reason != "" && reason != blockLabelNeedsRebase {
		if !(g.adopted && reason == blockLabelSentinel) {
			return mergeBucketSkip, blockedOrOutstanding(reason), ""
		}
		sentinelMergeBlock = true
	}
	// intent.Verdict.BlocksMerge is the one shared refusal predicate; the
	// App self-merge sweep gates on the same function (#6258).
	if v, ok := g.intentVerdicts[fmt.Sprintf("%s/%d", fullRepo, pr.Number)]; ok && v.BlocksMerge(g.enforceIntent) {
		reason := v.BlockReason()
		return mergeBucketSkip, blockedOrOutstanding("intent verification: " + reason), reason
	}

	if pr.CIStatus == "failure" {
		// A PR red ONLY on non-required checks (perma-red Playwright
		// shards, coverage) that GitHub itself reports mergeable is NOT a
		// failing PR — it is merge-eligible, mirroring the
		// pending-but-mergeable rule below. Without this, every dependabot
		// PR on a repo with permanently-red optional checks classified as
		// "failure", landed in ci-failing.json where no sweep or agent
		// would ever merge it, and accumulated indefinitely (observed on
		// kubestellar/console 2026-08-28: 16 dependabot PRs, oldest 11
		// days). Gated on an operator-declared required-check set: with no
		// set configured we cannot distinguish required from optional and
		// keep the old fail-closed behavior. The merge step re-enforces
		// branch protection, so this cannot merge anything GitHub blocks.
		onlyOptionalRed := len(g.requiredChecks) > 0 &&
			!anyRequiredCheckFailing(pr.FailingChecks, g.requiredChecks) &&
			pr.Mergeable == github.MergeableYes
		if !onlyOptionalRed {
			reason := "CI failing"
			if len(pr.FailingChecks) > 0 {
				reason += ": " + strings.Join(pr.FailingChecks, ", ")
			}

			if len(g.requiredChecks) == 0 && pr.Mergeable == github.MergeableYes {
				// GitHub calls it mergeable (unstable): nothing REQUIRED is
				// red. The sweep still refuses it because, with no
				// required-check set declared, it cannot tell optional from
				// required. Say so — this is the shape #7478 was filed on.
				reason += " (GitHub reports it mergeable; declare auto_merge.required_checks for the sweep to treat non-required checks as optional)"
			}
			return mergeBucketFailing, blockedOrOutstanding(reason), ""
		}
	}

	// The hold check sits AFTER the red classification on purpose
	// (hivecommons/hive#7438): a held PR must never become merge-eligible,
	// but a held RED PR is still its author's to repair. When this skip ran
	// first, a level-held agent PR with a failing check vanished from
	// ci-failing.json, its author never got a fix-before-new block for it,
	// and it sat red and held until a human did the agent's repair.
	if held {
		return mergeBucketSkip, blockedOrOutstanding("label:hold"), ""
	}
	// The conflict classification sits BEFORE the needs-decision park for
	// the same reason the red one sits before the hold (hivecommons/hive
	// #14822 sat 14h at stage/085 behind v5 with nothing rebasing it): a
	// parked CONFLICTING PR is still its fixer's to rebase, so the person
	// deciding on it decides on a branch that can merge. The park still
	// keeps it out of merge-eligible — the conflict bucket never merges.
	if conflictMergeState(pr) {
		return mergeBucketConflict, github.MergeVerdict{State: github.MergeVerdictBlocked, Reason: notMergeableReason(pr, "")}, ""
	}
	// A PR parked on a person (stage/085-needs-decision, the issue-side
	// stage/045 spelling a hook may have left on it, or needs-human) is a
	// human's to release, so it is never merge-eligible — the relay must
	// not land it however green it is. needs-human parks it just the same
	// (hivecommons/hive#27116): every merge lane's label gate refuses it
	// and only a person lifts it, so listing it eligible only invited the
	// relay to land it on an agent's request. Like the hold it sits after
	// the red and conflict classifications: a parked RED PR is still its
	// author's to repair.
	if parked := github.PersonParkLabel(pr.Labels); parked != "" {
		return mergeBucketSkip, blockedOrOutstanding("label:" + parked + " — parked on a person, who lifts the label or merges by hand"), ""
	}
	if sentinelMergeBlock {
		return mergeBucketSkip, blockedOrOutstanding(blockLabelSentinel), ""
	}

	// A PR whose CI is still "pending" is nonetheless merge-eligible when
	// GitHub itself reports it as mergeable (mergeStateStatus=unstable):
	// that state means every REQUIRED check has passed and only
	// non-required checks remain outstanding. Those non-required checks —
	// a cancelled Mobile Browser Tests, a still-running coverage-report,
	// perpetually-pending tide — can never complete on their own, so
	// waiting for CIStatus=="success" (all checks done) leaves cleanly
	// mergeable PRs frozen out of the sweep indefinitely (observed
	// 2026-08-04: three green console PRs stuck for hours). The merge step
	// re-enforces branch protection, so trusting the mergeable verdict here
	// cannot merge anything GitHub would actually block.
	if pr.CIStatus == "pending" && pr.Mergeable == github.MergeableYes && pr.CIRealCheckRunsKnown && pr.CIRealCheckRuns == 0 {
		return mergeBucketSkip, blockedOrOutstanding("CI unverified — only metadata checks reported"), ""
	}
	if pr.CIStatus == "pending" && pr.Mergeable != github.MergeableYes && len(g.requiredChecks) == 0 {
		// Genuinely not ready: a required check is still running (or
		// mergeability is unknown/no). Leave it out of both buckets, as
		// before — it neither merges nor gets a fix dispatched.
		return mergeBucketSkip, blockedOrOutstanding("CI pending"), ""
	}

	// The review gate runs BEFORE the GitHub-says-no return below so that a
	// PR GitHub calls "blocked" for want of a review carries that reason
	// (hivecommons/hive#7515). Both paths file a MergeableNo PR in the skip
	// bucket, so the order changes only the verdict's wording.
	if g.requireReviewApproval {
		if !g.reviewLoaded {
			return mergeBucketSkip, blockedOrOutstanding("review approval required, but review-verdicts.json is unavailable"), ""
		}
		_, standsIn := trustedApprovalStandsIn(g.reviewArtifact, fullRepo, pr, g.trustedApprovalMerger)
		if !standsIn && !g.reviewArtifact.HasAggregateApproval(fullRepo, pr.Number, pr.HeadSHA) {
			// A head the hive's review returned for changes is not
			// "awaiting" anything from the review, and its reason says so
			// (the flag is set for it above, whatever gate fails first).
			// requires_human and reject keep the awaiting wording: they
			// reach a person through the review's own hold, and once a
			// person releases that hold (which this classifier cannot see)
			// the hand merge is the right ask. So do a head with no verdict
			// yet and an incomplete aggregate.
			if changesRequested {
				return mergeBucketSkip, blockedOrOutstanding(reviewChangesRequestedReason), ""
			}
			return mergeBucketSkip, blockedOrOutstanding("awaiting review approval"), ""
		}
	}
	// This includes a code-owner review a ruleset or classic protection
	// requires while GitHub reports reviewDecision null (#12953): without it
	// such a "blocked" PR with green required checks fell through to the
	// eligible bucket and the serialized lane held it at the front until the
	// front timeout.
	if rule, blocks := pr.HumanReviewBlocksMerge(); blocks {
		return mergeBucketSkip, blockedOrOutstanding(rule), ""
	}
	if pr.Protection != nil && pr.Protection.RequiredChecksKnown {
		if len(pr.Protection.FailingRequiredChecks) > 0 {
			return mergeBucketFailing, blockedOrOutstanding("required-check-failing:" + pr.Protection.FailingRequiredChecks[0]), ""
		}
		if len(pr.Protection.MissingRequiredChecks) > 0 {
			missing := pr.Protection.MissingRequiredChecks[0]
			// cistatus.RequiredCheckMissingReason refines to the
			// -unpublished form when the drift guard proved the context
			// unsatisfiable for this repository.
			return mergeBucketSkip, blockedOrOutstanding(cistatus.RequiredCheckMissingReason(fullRepo, missing)), ""
		}
	}

	if pr.Mergeable == github.MergeableNo && conflictMergeState(pr) {
		// A conflicting PR cannot merge no matter how green its checks
		// are. Listing it as merge-eligible left the eligible count stuck
		// at N forever while nothing could actually merge (console
		// #23002/#23003, 2026-08-31: the only two build-gate-green PRs
		// were DIRTY go.mod dependabot bumps). Conflicts are the
		// rebase/needs-human path's job, not the sweep's — keep them out
		// of the eligible bucket. No sweep gate explains this one: for
		// "blocked" that means a branch-protection rule we do not read yet
		// (a review GitHub requires, a required check that never reported);
		// notMergeableReason says so rather than the bare enum.
		return mergeBucketSkip, github.MergeVerdict{State: github.MergeVerdictBlocked, Reason: notMergeableReason(pr, "")}, ""
	}

	// A forge PR whose CI was never read fails closed (hivecommons/hive
	// #20360). The forge enumeration leaves CIStatus and Mergeable at their
	// zero values, so without this a red, conflicting Forgejo PR fell
	// through every check above and was painted eligible. The forge's own
	// sweep reads the live status itself; this verdict only says the hive
	// does not know. The gate is scoped to off-GitHub repos, so a GitHub PR
	// keeps its behaviour whatever its CIStatus.
	if g.offGitHub && pr.CIStatus == "" {
		return mergeBucketSkip, github.MergeVerdict{State: github.MergeVerdictUnknown, Reason: forgeCIUnreadReason}, ""
	}
	// A forge PR whose CI was read is eligible only when it is what the
	// Forgejo sweep merges: a green combined status and no conflict
	// (hivecommons/hive#20364). The GitHub rules above trust MergeableYes to
	// mean the required checks passed, but Forgejo's mergeable says only that
	// the branch has no conflicts, so a pending or optionally-red forge PR
	// that GitHub's rules would let through stops here.
	if g.offGitHub && (pr.CIStatus != "success" || pr.Mergeable != github.MergeableYes) {
		reason := "CI " + pr.CIStatus
		if pr.CIStatus == "failure" && len(pr.FailingChecks) > 0 {
			reason = "CI failing: " + strings.Join(pr.FailingChecks, ", ")
		}
		return mergeBucketSkip, blockedOrOutstanding(reason + " — the forge sweep merges only on a green combined status"), ""
	}

	// Eligible. The reason names what GitHub still shows outstanding that
	// the sweep chooses to ignore, so a green pill beside a red optional
	// check does not read as "all green".
	reason := "the sweep would merge this now"
	switch {
	case pr.CIStatus == "failure":
		reason += " — only non-required checks are red (" + strings.Join(pr.FailingChecks, ", ") + ")"
	case pr.CIStatus == "pending":
		reason += " — non-required checks still pending (GitHub: " + pr.MergeableState + ")"
	case pr.MergeableState == "unstable":
		reason += " — non-required checks outstanding (GitHub: unstable)"
	case pr.MergeableState == "blocked":
		reason += " — required checks are green; ignoring non-required GitHub blockers (GitHub: blocked)"
	case pr.Mergeable == github.MergeableUnknown:
		reason += " — mergeability not yet fetched; the sweep re-checks it at merge time"
	}
	if humanReason := humanMergeRuleReason(g.humanMergeRule, pr.Title, pr.Labels); humanReason != "" {
		// Every per-PR gate passed, but the PR wears a human-merge label
		// (needs-owner-merge, which the human-merge-path rule adds) or a
		// breaking-change title, and every Hive merge lane skips it with
		// human-merge-required on every pass. The relay's lane gate lets a
		// trusted bot's and the App's own PRs through without asking that
		// rule, so without this a trusted bot's PR at stage 090 read
		// "eligible: the sweep would merge this now" and the dashboard
		// filed it under "Will merge on its own". Like the merge-queue
		// case below it leaves the eligible bucket: nothing that reads
		// merge-eligible.json may land it either.
		return mergeBucketSkip, github.MergeVerdict{
			State:     github.MergeVerdictOutstanding,
			Reason:    humanReason,
			HandMerge: true,
		}, ""
	}
	if g.repoAutoMergeOff {
		// Every per-PR gate passed, but every merge sweep skips this repo.
		// The PR stays in the eligible bucket — merge-eligible.json is the
		// list the merge-request relay and the lanes' kick messages read,
		// and both apply the same repo switch themselves — while the
		// verdict says what the sweep will actually do: nothing. Green
		// here would tell the operator "it merges on its own" about a PR
		// only a person can land (#7478's contract).
		return mergeBucketEligible, github.MergeVerdict{
			State:     github.MergeVerdictOutstanding,
			Reason:    repoAutoMergeOffReason,
			HandMerge: true,
		}, ""
	}
	if g.mergeQueueRequired {
		// Every per-PR gate passed, but the sweep skips this PR with
		// merge-queue-required on every pass. Unlike the repo switch above,
		// nothing that reads merge-eligible.json can land it either (the
		// relay merges over REST too), so it leaves the eligible bucket.
		return mergeBucketSkip, github.MergeVerdict{
			State:     github.MergeVerdictOutstanding,
			Reason:    mergeQueueRequiredReason(pr.BaseRef),
			HandMerge: true,
		}, ""
	}
	return mergeBucketEligible, github.MergeVerdict{State: github.MergeVerdictEligible, Reason: reason}, ""
}

// handMergeVerdict marks an outstanding, unknown or blocked-on-pending-CI
// verdict in a repo whose auto-merge switch is off as a hand merge too, its
// reason naming both what the sweep still wants and that a person merges it.
// Outstanding means GitHub would take the merge and only Hive's own gates
// (a contributor-lane refusal, a red check nobody declared required, a soak)
// hold it, and no Hive sweep ever merges in that repo. Without this only a PR
// that passed every gate carried HandMerge, so those PRs fell out of the
// your-turn inbox with no reason (projectbluefin/documentation#1668,
// projectbluefin/actions#697). A blocked verdict (GitHub itself refuses: a
// conflict, a failing required check) is still the author's CI work — except
// one blocked only because CI is pending.
//
// An unknown verdict (GitHub's mergeability, or a forge's CI, not read yet)
// is a hand merge there too: no Hive sweep merges in that repo whatever
// GitHub would say, so a read that failed (a secondary rate limit, a
// restart's cold cache) must not take the PR out of the inbox until the next
// pass reads it (hivecommons/hive#22405). Once read, a PR GitHub blocks is
// blocked again and goes back to its author.
//
// A blocked verdict GitHub refuses for pending CI is a hand merge there too:
// the only thing outstanding is the check run, which a person cannot fix
// either, and a repo whose auto-merge is off gets no sweep pass once those
// checks report. Without this, a restart's cold cache turned every 090 PR in
// such a repo into No rule matched (hivecommons/hive#22582). A conflict or a
// known-red required check stays blocked and unflagged, as the author's.
//
// A head the hive's own review returned for changes (ReviewChangesRequested,
// whichever gate stopped it) is not a hand merge either: the review asked for
// a new head, so the dashboard must not ask a person to merge this one. A
// head the review has not judged yet still is one, and so is a
// requires_human or reject head: the review's own hold brings it to a person
// first, and after a person releases that hold the hand merge is the ask.
func handMergeVerdict(v github.MergeVerdict, repoAutoMergeOff bool) github.MergeVerdict {
	if !repoAutoMergeOff || v.HandMerge || v.ReviewChangesRequested {
		return v
	}
	if v.State != github.MergeVerdictOutstanding && v.State != github.MergeVerdictUnknown && !v.BlockedOnPendingCI() {
		return v
	}
	v.HandMerge = true
	if r := strings.TrimSpace(v.Reason); r != "" {
		v.Reason = r + "; " + repoAutoMergeOffReason
	} else {
		v.Reason = repoAutoMergeOffReason
	}
	return v
}

// repoAutoMergeOffReason is the verdict reason for a PR that passes every
// gate in a repo whose auto-merge switch is off.
const repoAutoMergeOffReason = "auto-merge is off for this repo (its auto-merge setting, or the repo's level in force is below ACMM L6) — a person merges it"

// reviewChangesRequestedReason is the review gate's verdict reason for a head
// reviewChangesRequestedHead reports.
const reviewChangesRequestedReason = "the hive's review did not approve this head (changes requested)"

// reviewChangesRequestedHead reports whether the newest review aggregate for
// pr's current head (the one HasAggregateApproval reads) is changes_requested
// and does not also hold the head for a person (RequiresHuman, the flag
// pipeline.RequiresHuman reads): the review returned the head to its author.
// It reads the artifact only where the review gate does, with
// review.require_approval on and review-verdicts.json loaded.
func reviewChangesRequestedHead(g mergeGates, fullRepo string, pr github.PullRequest) bool {
	if !g.requireReviewApproval || !g.reviewLoaded || strings.TrimSpace(pr.HeadSHA) == "" {
		return false
	}
	agg, ok := g.reviewArtifact.AggregateFor(fullRepo, pr.Number, pr.HeadSHA)
	return ok && agg.Verdict == review.VerdictChangesRequested && !agg.RequiresHuman
}

// trustedApprovalSatisfiesMerger is the authorizer the review gate and the
// review planner use for review.trusted_approval_satisfies
// (hivecommons/hive#24888): automerge.NewMergerAuthorizer while the setting is on, nil
// (the setting's off state) otherwise. The setting is read on every call so
// a config reload applies on the next tick.
func trustedApprovalSatisfiesMerger(cfg *config.Config) automerge.MergerAuthorizer {
	if cfg == nil || !cfg.Review.TrustedApprovalSatisfies {
		return nil
	}
	return automerge.NewMergerAuthorizer(cfg)
}

// trustedApprovalStandsIn reports the trusted merger whose APPROVED review
// on pr's current head stands in for the swarm verdict under
// review.trusted_approval_satisfies (hivecommons/hive#24888). It reads the
// newest trusted human review the PR enumeration already gathered
// (ProtectionFacts.LatestHumanReview*), so it costs no API call: a later
// change request from any trusted person replaces that review and stops the
// approval counting. It stands in only where the swarm has written no
// verdict for the head or an incomplete one; a changes_requested, reject or
// requires_human aggregate on the head still decides. The author's own
// approval never counts. trusted nil (the setting off) stands in for nothing.
func trustedApprovalStandsIn(artifact review.Artifact, fullRepo string, pr github.PullRequest, trusted automerge.MergerAuthorizer) (string, bool) {
	head := strings.TrimSpace(pr.HeadSHA)
	if trusted == nil || head == "" || pr.Protection == nil {
		return "", false
	}
	p := pr.Protection
	if p.LatestHumanReviewState != github.ReviewDecisionApproved || !review.SameHeadSHA(p.LatestHumanReviewCommit, head) {
		return "", false
	}
	by := strings.TrimSpace(p.LatestHumanReviewBy)
	if by == "" || strings.EqualFold(by, strings.TrimSpace(pr.Author)) || !trusted(by) {
		return "", false
	}
	if agg, ok := artifact.AggregateFor(fullRepo, pr.Number, head); ok {
		switch agg.Verdict {
		case review.VerdictChangesRequested, review.VerdictReject, review.VerdictRequiresHuman:
			return "", false
		}
		if agg.RequiresHuman || agg.DecisionRequested {
			return "", false
		}
	}
	return by, true
}

// hiveMergeQueueBases is the one merge-queue base memory the sweep engines
// write and the classifier reads (automerge.MergeQueueBases).
var hiveMergeQueueBases = automerge.NewMergeQueueBases()

// mergeQueueRequiredReason is the verdict reason for a PR that passes every
// gate but targets a base the sweep found to accept merges only through
// GitHub's merge queue.
func mergeQueueRequiredReason(base string) string {
	branch := "the base branch"
	if b := strings.TrimSpace(base); b != "" {
		branch = b
	}
	return "merge-queue-required: " + branch + " only accepts merges through GitHub's merge queue, and Hive merges over REST and cannot enqueue — a person merges it through the merge queue, or the queue rule is removed"
}

// humanMergeRuleReason is the verdict reason for a PR the human-merge rule
// keeps for a person (the lanes' human-merge-required skip), or "" when the
// rule lets it through. rule's title prefixes and labels apply as every lane
// applies them (prstage.HumanMergeRule.RequiresHumanMerge, nil lists meaning
// the defaults), and the human-merge-path label counts even when an operator's
// human_merge_labels leaves it out, as in the serialized lane
// (mergelane.HumanMergeWithRule): the path rule puts it on and refuses the PR
// again on every pass. Where an operator dropped that label from
// human_merge_labels, the Engine lanes go by the file check alone, so a hand-
// set label on a PR touching no listed path may still be merged by a sweep
// while this reads as a hand merge: the safe direction. Only a title match is called a breaking change; a label
// is named as a label (prstage.HumanMergeLabelOnly).
func humanMergeRuleReason(rule prstage.HumanMergeRule, title string, labels []string) string {
	ok, sub := rule.RequiresHumanMerge(title, labels)
	if ok && sub == "title" {
		return humanMergeRequiredBreakingReason
	}
	label, isLabel := strings.CutPrefix(sub, "label:")
	if !ok || !isLabel || label == "" {
		if !hasLabel(labels, github.HumanMergePathLabel) {
			return ""
		}
		label = github.HumanMergePathLabel
	}
	return prstage.AutoMergeReasonHumanMergeRequired + ": the " + label + " label keeps this PR for a person; no Hive lane merges it, so a person merges it"
}

// humanMergeRequiredBreakingReason is humanMergeRuleReason's reason for a PR
// whose title opens with a breaking-change prefix.
const humanMergeRequiredBreakingReason = prstage.AutoMergeReasonHumanMergeRequired + ": the title marks a breaking change; no Hive lane merges it, so a person merges it"

// needsDecisionParkLabel returns the needs-decision parking stage label a PR
// carries (PR stage 085 or the issue-side 045 spelling), lower-cased, or "".
// Unlike github.PersonParkLabel it does not count `needs-human`: its callers
// ask whether a person's DECISION is pending (the un-park sweep's routing,
// the escalation row's AwaitingDecision), not whether the PR is parked off
// the merge paths.
func needsDecisionParkLabel(labels []string) string {
	for _, label := range labels {
		lower := strings.ToLower(strings.TrimSpace(label))
		if lower == strings.ToLower(github.PRNeedsDecisionStageLabel) || lower == strings.ToLower(github.NeedsDecisionStageLabel) {
			return lower
		}
	}
	return ""
}

// sentinelOnlyHold reports whether the only hold labels among labels are
// the sentinel alert label: removing it leaves nothing the client's hold
// gate (githubHoldLabelsFor) would hold on.
func sentinelOnlyHold(labels []string, cfg *config.Config) bool {
	sentinel := map[string]bool{"sentinel-alert": true}
	var extra []string
	if cfg != nil {
		sentinel[strings.ToLower(strings.TrimSpace(cfg.Sentinel.LabelOrDefault()))] = true
		for _, label := range githubHoldLabelsFor(cfg) {
			if !sentinel[strings.ToLower(strings.TrimSpace(label))] {
				extra = append(extra, label)
			}
		}
	}
	rest := make([]string, 0, len(labels))
	for _, label := range labels {
		if !sentinel[strings.ToLower(strings.TrimSpace(label))] {
			rest = append(rest, label)
		}
	}
	if len(rest) == len(labels) {
		return false
	}
	return !github.HasHoldLabelWith(rest, extra)
}

// blockLabelNeedsRebase is the automergeBlockLabelReason result for prow's
// needs-rebase label; the classifier routes it to the conflict bucket.
const blockLabelNeedsRebase = "label:needs-rebase"

// blockLabelSentinel is the automergeBlockLabelReason result for the
// sentinel-alert label on a PR the hive did not author; on an adopted PR
// the classifier treats it as a merge block only (see classifyMergeEligibility).
const blockLabelSentinel = "sentinel"

func automergeBlockLabelReason(labels []string, trusted bool) string {
	for _, label := range labels {
		trimmed := strings.TrimSpace(label)
		lower := strings.ToLower(trimmed)
		switch {
		case lower == "sentinel-alert":
			if !trusted {
				return blockLabelSentinel
			}
		case lower == "needs-rebase":
			return blockLabelNeedsRebase
		case lower == "do-not-merge" || strings.HasPrefix(lower, "do-not-merge/"):
			return "label:" + lower
		case lower == "hold" || strings.Contains(lower, "hold"):
			return "label:hold"
		case github.IsHiveGateLabel(trimmed):
			// The hive's own gate labels (ready-for-review, decision-needed;
			// hivecommons/hive#18468) block exactly like `hold`, so they
			// report the same reason the lanes and stage engine key on.
			return "label:hold"
		}
	}
	// Last, as in the lanes' labelBlockReason: a PR held on its Depends-on
	// targets (or a person's `blocked`) is never merge-eligible.
	for _, label := range labels {
		if strings.EqualFold(strings.TrimSpace(label), github.BlockedLabel) {
			return "label:" + github.BlockedLabel
		}
	}
	return ""
}

// mergeabilityUnknownReason is the verdict prefix for a PR whose
// mergeability GitHub has not computed yet (or the fetch failed); the
// classifier appends the sweep's own reason after it.
// forgeCIUnreadReason is the verdict reason for a PR on a non-GitHub forge
// whose CI status the hive has not read (hivecommons/hive#20360).
const forgeCIUnreadReason = "CI unknown: the hive has not read CI or mergeability from this forge; the forge sweep checks both at merge time"

const mergeabilityUnknownReason = "mergeability not yet computed by GitHub — re-checked next tick"

// notMergeableReason explains, in words an operator can act on, why GitHub
// reports a PR as not mergeable — what to do, not the API enum
// (hivecommons/hive#7515). sweepReason is the gate the sweep itself failed
// the PR on, or "" when every sweep gate passed:
//
//   - "blocked" folds every unsatisfied branch-protection rule into one
//     word. When the sweep has a reason it is almost always the rule
//     ("blocked — CI failing: build"); when GitHub's own facts name a
//     different rule (a review decision, a required check that never
//     reported) that rule is named too; with neither, say that a rule we
//     cannot read is unsatisfied rather than nothing at all.
//   - "dirty" and "behind" name the base branch and the fix (rebase /
//     update); a sweep reason is appended, since it still stands once the
//     branch is fixed.
//   - Any other state falls back to naming it.
func notMergeableReason(pr github.PullRequest, sweepReason string) string {
	base, from := pr.BaseRef, "the base branch"
	if base == "" {
		base, from = "the base branch", "it"
	}
	var msg string
	switch pr.MergeableState {
	case "blocked":
		// The branch-protection rule GitHub is hiding behind the word
		// "blocked", when the sweep collected enough to name it
		// (hivecommons/hive#7515 step 2). The wording itself lives in
		// github.PullRequest.BranchProtectionBlockReason — one place, under
		// test — not in this switch and not in the dashboard's JS.
		rule, ruleKnown := pr.BranchProtectionBlockReason()
		switch {
		case sweepReason == "" && ruleKnown:
			return "blocked — " + rule
		case sweepReason == "":
			return "blocked — all sweep gates pass; a branch-protection rule is unsatisfied"
		case ruleKnown && !strings.Contains(sweepReason, rule):
			// Both are true and neither subsumes the other: the sweep's own
			// gate is what it will act on, and GitHub's rule is what the
			// operator must also clear.
			return "blocked — " + sweepReason + "; GitHub also requires: " + rule
		}
		return "blocked — " + sweepReason
	case "dirty":
		msg = "has merge conflicts with " + base + " — needs a rebase"
	case "behind":
		msg = "behind " + base + " — needs an update from " + from
	case "":
		msg = "not mergeable on GitHub"
	default:
		msg = "not mergeable on GitHub (" + pr.MergeableState + ")"
	}
	if sweepReason != "" {
		msg += "; also " + sweepReason
	}
	return msg
}

// adoptedInPlace reports whether the stage store holds a live in-place
// adoption (stage 074) for the PR: the hive's fix lane owns its branch.
func adoptedInPlace(fullRepo string, number int) bool {
	rec, ok := stagelabels.Shared().Get(stagelabels.Key(fullRepo, number))
	return ok && rec.AdoptedInPlace()
}

func hiveAuthoredPR(pr github.PullRequest) bool {
	if pr.AppAuthored || pr.HiveAttributed || strings.TrimSpace(pr.HiveAgent) != "" {
		return true
	}
	author := strings.ToLower(strings.TrimSpace(pr.Author))
	return strings.HasPrefix(author, "app/")
}

// hiveBotAuthoredPR reports whether the PR's GitHub author is one of this
// hive's own identities: the App bot (pr.AppAuthored), project.ai_author, the
// effective AI author, or a github.additional_bot_logins entry. Any other bot
// account does not count — unlike isHiveAgentAuthor, which treats every
// non-dependency [bot] as ours to break fix loops on — so a
// github-actions[bot] workflow PR is not the reviewer lane's to adjudicate
// unless the operator lists that login (hivecommons/hive#23127).
func hiveBotAuthoredPR(cfg *config.Config, pr github.PullRequest) bool {
	if pr.AppAuthored {
		return true
	}
	author := canonicalAuthorLogin(pr.Author)
	if author == "" || cfg == nil {
		return false
	}
	own := append([]string{cfg.GitHub.BotLogin(), cfg.Project.AIAuthor, cfg.EffectiveAIAuthor()}, cfg.GitHub.AdditionalBotLogins...)
	for _, login := range own {
		if canonicalAuthorLogin(login) == author {
			return true
		}
	}
	return false
}

// canonicalAuthorLogin folds the spellings one account has across GitHub
// surfaces ("app/<slug>" in gh output, "<slug>[bot]" in REST) into the REST
// form, lowercased. The [bot] suffix is kept: a person whose login equals an
// App's slug is a different account.
func canonicalAuthorLogin(login string) string {
	login = strings.ToLower(strings.TrimSpace(login))
	slug, app := strings.CutPrefix(login, "app/")
	if !app || slug == "" || strings.HasSuffix(slug, "[bot]") {
		return slug
	}
	return slug + "[bot]"
}

// rebaseAttempts is the conflict loop-guard ledger; tests swap it.
var rebaseAttempts = rebasemerge.SharedAttempts

// rebaseAttemptNow is the clock for the rebase episode; tests swap it.
var rebaseAttemptNow = time.Now

// rebaseAttemptTimeout is how long one fixer rebase attempt may wait for a
// push before it counts as failed
// (governor.labels.stage.adoption.rebase_attempt_timeout, default 15m).
func rebaseAttemptTimeout(cfg *config.Config) time.Duration {
	if cfg == nil {
		return config.DefaultAdoptRebaseAttemptTimeout
	}
	return cfg.Governor.Labels.Stage.Adoption.EffectiveRebaseAttemptTimeout()
}

// mergeTrainRebaseRequester is the RequestedBy the merge train writes on a
// rebase episode it opens for a member it could not update-branch
// (hivecommons/hive#15117 → #15104).
const mergeTrainRebaseRequester = "merge-train"

// trustedAuthorRebasePR: a PR by a trusted author (auto_merge.trusted_authors
// would merge it unattended) whose head the hive can push to. Its rebase is
// the hive's: the trusted-author lane never rebases, and the author is a
// person who opened it through the hive and expects the hive to carry it.
// A dependency bot's branch never is: the bot resolves its own conflicts,
// and a fixer push would stop it rebasing the branch for good
// (github.DependencyBotBranch).
func trustedAuthorRebasePR(cfg *config.Config, fullRepo string, pr github.PullRequest) bool {
	if cfg == nil || github.ReachableAction(pr) != github.ReachableActionPush || github.DependencyBotBranch(pr.HeadRef, pr.Author) {
		return false
	}
	policy := trustedAuthorPolicyFunc(cfg)()
	if !policy.Enabled {
		return false
	}
	if len(policy.Repos) > 0 && !policy.Repos[strings.ToLower(strings.TrimSpace(fullRepo))] {
		return false
	}
	for _, l := range pr.Labels {
		if policy.ExcludeLabels[strings.ToLower(strings.TrimSpace(l))] {
			return false
		}
	}
	return automerge.NewTrustedAuthorizer(cfg)(pr.Author, policy.RequireRole).Allowed
}

func conflictMergeState(pr github.PullRequest) bool {
	if hasLabel(pr.Labels, "needs-rebase") {
		return true
	}
	state := strings.ToLower(strings.TrimSpace(pr.MergeableState))
	return state == "dirty" || state == "conflicting"
}

// mergeTrainHandoutPolicy is the live auto_merge.pr_overlap hand-out mode
// (hivecommons/hive#26263): the same resolved policy the dashboard's lanes
// and relay read (#26363). A nil config, like the dashboard's nil lane
// config, keeps it off.
func mergeTrainHandoutPolicy(cfg *config.Config) github.MergeTrainHandoutPolicy {
	if cfg == nil {
		return github.MergeTrainHandoutPolicy{}
	}
	p := cfg.AutoMerge.PROverlap
	return github.MergeTrainHandoutPolicy{
		Enabled:          p.OutsideTrainsFirstEnabled(),
		OutsideThreshold: p.EffectiveOutsideTrainsThreshold(),
		MaxWait:          p.EffectiveTrainMemberMaxWait(),
	}
}

// waitingTrainMemberRebase reports whether repo#number is a merge-train
// member whose rebase the hand-out rule withholds from the fixer
// (hivecommons/hive#26263): seated behind a front (queued-behind, or
// admitted to join at the back) and not the front itself. The rule is
// github.DecideMergeTrainHandout (#26363), the one the lanes and the relay
// follow, read here from the stage record's seat rather than the tracker's
// facts: a waiting member's base rework is the train's, which rebases the
// member when it reaches the front, so an independent dispatch would only
// go stale on the next sibling merge. A seat that waited past
// auto_merge.pr_overlap.train_member_max_wait_minutes is released, and a
// pull request no train seats (an ejection, a dissolved train) is the
// fixer's exactly as today.
func waitingTrainMemberRebase(cfg *config.Config, store *stagelabels.Store, repo string, number int, now time.Time) bool {
	if store == nil {
		return false
	}
	rec, ok := store.Get(stagelabels.Key(repo, number))
	if !ok {
		return false
	}
	mt, seated := prstage.ParseMergeTrain(rec.Reason)
	if !seated {
		return false
	}
	switch mt.State {
	case prstage.MergeTrainStateQueuedBehind, prstage.MergeTrainStateAdmitted:
	default:
		return false
	}
	// BaseOnly is true because this is the conflict bucket: a pull request
	// with a failing check of its own classifies into the failing bucket
	// before the conflict one (classifyMergeEligibility), so a member that
	// reaches this gate has no failing check of its own.
	d := github.DecideMergeTrainHandout(github.MergeTrainHandoutFacts{
		InTrain:      true,
		Front:        mt.Position == 1,
		Position:     mt.Position,
		Size:         mt.Size,
		BaseOnly:     true,
		WaitingSince: rec.EnteredAt,
	}, mergeTrainHandoutPolicy(cfg), now)
	return d.Withhold || d.NoRebase
}

func prFixAgent(pr github.PullRequest, audited string) string {
	if agent := strings.TrimSpace(audited); agent != "" {
		return agent
	}
	if agent := strings.TrimSpace(pr.HiveAgent); agent != "" {
		return agent
	}
	for _, label := range pr.Labels {
		if agent, ok := strings.CutPrefix(strings.TrimSpace(label), "agent/"); ok && agent != "" {
			return agent
		}
	}
	if head := strings.TrimSpace(pr.HeadRef); head != "" {
		// A sandboxed kick's work branch is hive/<agent>/<stamp>: its
		// first segment names no agent (hivecommons/hive#18575).
		if agent, ok := sandbox.WorkBranchAgentSlug(head); ok {
			return agent
		}
		if agent, _, ok := strings.Cut(head, "/"); ok && agent != "" {
			return agent
		}
	}
	return ""
}

func routeConflictFixAgent(agent string, cfg *config.Config) (string, string) {
	routed, from := routeConflictFixAgentLane(agent, cfg)
	return routePushCapableRepair(routed, from, cfg)
}

func routeConflictFixAgentLane(agent string, cfg *config.Config) (string, string) {
	owner := strings.TrimSpace(agent)
	if owner == "" {
		return github.FallbackFixAgent, ""
	}
	if strings.EqualFold(owner, github.FallbackFixAgent) || cfg == nil {
		return owner, ""
	}
	base := cfg.BaseAgentName(owner)
	ac, ok := cfg.Agents[base]
	if !ok || ac.Paused || !cfg.HasAnyCadence(base) || allConfiguredCadencesPaused(cfg, base) {
		return github.FallbackFixAgent, owner
	}
	return owner, ""
}

// markAdoptedFixerQueued records that an adopted PR sits in the fixer queue
// so the 074 dwell can wait for a fixer that has not reached it
// (hivecommons/hive#15036). An unavailable fixer is not recorded: its rows
// must still escalate at the dwell.
func markAdoptedFixerQueued(repo string, number int, head, agent string, cfg *config.Config) {
	if head == "" || !fixerAvailable(agent, cfg) {
		return
	}
	stagelabels.Shared().MarkFixerQueued(stagelabels.Key(repo, number), head)
}

func fixerAvailable(agent string, cfg *config.Config) bool {
	if cfg == nil {
		return true
	}
	base := cfg.BaseAgentName(agent)
	ac, ok := cfg.Agents[base]
	return ok && !ac.Paused && cfg.HasAnyCadence(base) && !allConfiguredCadencesPaused(cfg, base)
}

// noPusherConflictLog dedupes the no-push-capable base-repair warning per PR
// head, so a conflict that persists does not warn on every sweep.
var noPusherConflictLog = &onceSet{seen: map[string]bool{}}

// onceSet reports the first sighting of a key. It is bounded: past
// onceSetMax keys it starts over, which at worst repeats a warning.
type onceSet struct {
	mu   sync.Mutex
	seen map[string]bool
}

const onceSetMax = 4096

func (o *onceSet) first(key string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.seen[key] {
		return false
	}
	if len(o.seen) >= onceSetMax {
		o.seen = map[string]bool{}
	}
	o.seen[key] = true
	return true
}

// routePushCapableRepair moves a PR-branch repair (base repair or a red PR's
// fix) off an agent whose mode cannot push to the branch, onto the first
// push-capable fixer (hivecommons/hive#20677). from is the lane the row was
// already rerouted from, if any. When nobody can push the repair it returns
// "" and the lane it would have gone to: the caller leaves the row to a
// person (the escalation sweep labels a red one) rather than listing it for
// an agent whose push would be refused.
func routePushCapableRepair(agent, from string, cfg *config.Config) (string, string) {
	if cfg == nil || !cfg.AgentPushBlocked(agent) {
		return agent, from
	}
	if from == "" {
		from = agent
	}
	return resolvePushCapableRedPRFixer(cfg, agent), from
}

func allConfiguredCadencesPaused(cfg *config.Config, agent string) bool {
	if cfg == nil {
		return false
	}
	seen := false
	base := cfg.BaseAgentName(agent)
	for _, mode := range cfg.Governor.Modes {
		cad, ok := mode.Cadences[agent]
		if !ok && base != agent {
			cad, ok = mode.Cadences[base]
		}
		if !ok {
			continue
		}
		seen = true
		if !cad.IsPaused() {
			return false
		}
	}
	return seen
}

func hasLabel(labels []string, want string) bool {
	for _, label := range labels {
		if strings.EqualFold(strings.TrimSpace(label), want) {
			return true
		}
	}
	return false
}

// writeMergeEligible classifies every open PR and rewrites merge-eligible.json
// and ci-failing.json. When ctx is done before the pass finishes (SIGTERM
// during a rolling upgrade), it stops evaluating PRs and writes neither file:
// a half-evaluated verdict set must not replace the last complete one, nor
// overwrite the file the replacement process already wrote
// (hivecommons/hive#24638). The verdicts gathered so far are still returned.
func writeMergeEligible(ctx context.Context, actionable *github.ActionableResult, hold github.HoldResult, org string, escalatedPRs map[string]bool, enforceIntent bool, intentVerdicts map[string]intent.Verdict, requireReviewApproval bool, requiredChecks map[string]bool, holdDriftPRs map[string]bool, cfg *config.Config, logger *slog.Logger) map[string]github.MergeVerdict {
	// holdDriftPRs ("repo/number", same keying as holdSet) are PRs whose hold
	// just lifted on a branch that MOVED while hold-gated (#5589). They are
	// treated exactly like held PRs — invisible to both the eligible and the
	// ci-failing buckets — because neither the merge sweep nor a fix agent
	// should touch a branch whose unreviewed drift is awaiting a human.
	verdicts := make(map[string]github.MergeVerdict)
	holdSet := make(map[string]bool)
	for _, h := range hold.Items {
		key := fmt.Sprintf("%s/%d", h.Repo, h.Number)
		holdSet[key] = true
	}
	for key := range holdDriftPRs {
		holdSet[key] = true
	}
	for key := range holdDriftPRs {
		holdSet[key] = true
	}

	type eligiblePR struct {
		Number int      `json:"number"`
		Repo   string   `json:"repo"`
		Title  string   `json:"title"`
		Author string   `json:"author"`
		Labels []string `json:"labels,omitempty"`
		// CreatedAt is the PR's forge creation time — the reviewer lane's
		// ordering key (#5617 item 4); see failingPR.CreatedAt.
		CreatedAt time.Time `json:"created_at"`
		// Mergeable is a tri-state string ("yes"/"no"/"unknown"), not a bool.
		// A bool here defaulted to false for every PR, because the value was
		// read from a list endpoint that never returns it.
		Mergeable string `json:"mergeable"`
		DCO       string `json:"dco"`
		// HeadSHA is the governor-observed head commit at the moment eligibility
		// was decided. mergeTargetEligible compares the relay's expected SHA
		// against this value (M4, CWE-367): a branch that moved after review
		// no longer matches and fails closed.
		HeadSHA string `json:"head_sha,omitempty"`
	}

	type failingPR struct {
		Number  int    `json:"number"`
		Repo    string `json:"repo"`
		Title   string `json:"title"`
		Author  string `json:"author"`
		HeadSHA string `json:"head_sha,omitempty"`
		// FailingChecks + Excerpt carry the raw CI evidence into the kick
		// work list so fix agents see the actual error, not just "red".
		FailingChecks []string `json:"failing_checks,omitempty"`
		Excerpt       string   `json:"excerpt,omitempty"`
		// Escalated marks PRs past the fix-loop breaker threshold: kick
		// builders list them separately and agents must NOT dispatch more
		// fix work for them.
		Escalated bool `json:"escalated,omitempty"`
		// Agent is the hive agent whose relay request opened this PR (from the
		// audit trail's agent_pr_created entries). The scheduler's
		// fix-before-new section routes each red PR back to its author; empty
		// means unattributed (kick builders default it to scanner).
		Agent string `json:"agent,omitempty"`
		// Labels carries the PR's current labels into the kick builders. The
		// reviewer lane (#5480) reads them to exclude PRs already carrying
		// reviewer-passed — a PR that re-escalates after a reviewer pass
		// belongs to a true human, never to another automated pass.
		Labels []string `json:"labels,omitempty"`
		// CreatedAt is the PR's forge creation time — the reviewer lane's
		// ordering key (#5617 item 4). Its work list is capped at a few PRs
		// per kick and documented "oldest first", but until this field the
		// rows carried no age signal at all and were ordered by (repo name, PR
		// number). Numbers are monotonic only WITHIN a repo, so that proxy
		// sorted by repo NAME first and could starve an old escalated PR in a
		// late-alphabet repo behind newer ones, on every kick, forever.
		CreatedAt time.Time `json:"created_at"`
		// HeadRef / HeadRepo / FromFork say where the red branch actually
		// lives (hivecommons/hive#7386). The hive's App token pushes only to
		// the base repository, so a fork PR is comment-only for every agent:
		// ReachableAction spells that out ("push" | "comment-only") so no
		// kick consumer has to discover it with a failed push — the failure
		// mode that burned a scanner session and left a stray branch on the
		// base repo under the fork's head-ref name.
		HeadRef         string `json:"head_ref,omitempty"`
		HeadRepo        string `json:"head_repo,omitempty"`
		FromFork        bool   `json:"from_fork,omitempty"`
		ReachableAction string `json:"reachable_action"`
		// Held marks a PR carrying a hold label (the ACMM level gate's, or a
		// human's). The hold is a MERGE checkpoint, not a repair checkpoint
		// (hivecommons/hive#7438): a held red PR is still its author's to fix,
		// so it is listed here with the flag rather than dropped — the owning
		// agent's fix-before-new block says "fix CI, do not remove the hold".
		Held bool `json:"held,omitempty"`
		// MergeableState carries GitHub's raw mergeable_state into
		// ci-failing.json. For conflict rows this is the work item: a green but
		// dirty hive PR still needs a base merge/rebase before its owner can do
		// new work.
		MergeableState string `json:"mergeable_state,omitempty"`
		// Conflict marks hive-authored PRs listed for merge-conflict repair even
		// when CI is green, skipped or pending.
		Conflict bool `json:"conflict,omitempty"`
		// ReroutedFrom records the paused or unavailable lane whose conflicted PR
		// was assigned to the fallback fixer instead.
		ReroutedFrom string `json:"rerouted_from,omitempty"`
		// Adopted marks a contributor PR the hive adopted in place (stage
		// 074, hivecommons/hive#12436): its fix lane owns the PR's own
		// branch now, so the row is filed like a hive-authored PR — conflict
		// rows included — and the kick says push to THAT branch (GitHub's
		// maintainer_can_modify or a same-repo head made it reachable).
		Adopted bool `json:"adopted,omitempty"`
		// SentinelAlert marks an adopted row that still carries the
		// sentinel-alert label: the fixer repairs CI or rebases but must
		// leave the label alone — a maintainer clears the alert before the
		// merge. Only adopted rows reach the buckets with it set.
		SentinelAlert bool `json:"sentinel_alert,omitempty"`
		// RebaseAttempt / RebaseAttemptsMax are the conflict loop guard
		// (hivecommons/hive#15103): attempt n of max for this conflict
		// episode, where each fixer head still dirty is the next attempt.
		// BaseRef names the branch to rebase onto. TrustedAuthor marks a
		// trusted author's PR (not hive-authored, not adopted) the hive
		// rebases on the author's behalf.
		RebaseAttempt     int    `json:"rebase_attempt,omitempty"`
		RebaseAttemptsMax int    `json:"rebase_attempts_max,omitempty"`
		BaseRef           string `json:"base_ref,omitempty"`
		TrustedAuthor     bool   `json:"trusted_author,omitempty"`
		// PersonAuthored marks a PR whose GitHub author is a person: not
		// hive-authored, not adopted, not a bot account. The squash lands
		// every commit under that person, so the kick tells the fixer not
		// to push its own commits there (hivecommons/hive#19110, #19102,
		// #19063; the attribution check counts no Co-authored-by).
		PersonAuthored bool `json:"person_authored,omitempty"`
		// HiveBotAuthored marks a PR authored by one of this hive's own
		// identities (hiveBotAuthoredPR). The reviewer lane lists only rows
		// that carry it: its contract tells the adjudicator to skip every PR
		// this hive's bot did not author, so offering one — a
		// github-actions[bot] bump PR the escalation sweep tracks as a bot
		// PR — only buys a kick that ends in a skip (hivecommons/hive#23127).
		HiveBotAuthored bool `json:"hive_bot_authored,omitempty"`
		// DeferredIncident is the open [shared-ci] incident issue this red
		// PR was already deferred to (github.PullRequest.SharedCIIncident,
		// hivecommons/hive#10528); only red PRs carry one. It applies to a
		// red PR that is also conflicted: it cannot go green before the
		// incident closes, so a rebase now is wasted work, and it returns
		// with its conflict instructions once the incident is closed. Kick
		// builders list such a row as deferred, with no repair instructions.
		DeferredIncident int `json:"deferred_incident,omitempty"`
		// DeferredExternal marks a red PR whose every failing check run an agent
		// already triaged, at this head, as failing upstream too
		// (github.PullRequest.ExternalCIDeferred, hivecommons/hive#11609).
		// Set on failing rows only: a conflict is this repository's to fix.
		// Kick builders list such a row as deferred, with no repair
		// instructions, until the head moves, another check fails or the
		// check fails again in a new run.
		DeferredExternal bool `json:"deferred_external,omitempty"`
		// BaseRedChecks names the failing checks that are also red on the
		// base branch tip (github.PullRequest.BaseRedChecks); BaseRed is
		// set when they are ALL of the failing checks. Kick builders list
		// such a row as held for the base branch, with no repair
		// instructions: nothing the fixer pushes can turn it green.
		BaseRedChecks []string `json:"base_red_checks,omitempty"`
		BaseRed       bool     `json:"base_red,omitempty"`
		// Mergeable and CIStatus are set on the escalated rows only
		// (hivecommons/hive#9477): an escalated PR that is conflicted, green
		// or pending has no failing check to explain it, so the reviewer lane
		// needs GitHub's own verdict to pick REPAIR vs DE-ESCALATE.
		Mergeable string `json:"mergeable,omitempty"`
		CIStatus  string `json:"ci_status,omitempty"`
		// AppAuthored, HeadPushedAt and Issues are the busy-branch evidence
		// (hivecommons/hive#18488): a repair queue must not send an agent to
		// push onto a branch that is not the hive App's own while another
		// worker is on it. See pkg/scheduler/busy_branch.go.
		AppAuthored  bool       `json:"app_authored,omitempty"`
		HeadPushedAt *time.Time `json:"head_pushed_at,omitempty"`
		Issues       []int      `json:"issues,omitempty"`
	}

	prAgents := auditPRAgents(org, time.Now().Add(-auditPRAttributionWindow), "")

	type maintainerMergePR struct {
		Number  int    `json:"number"`
		Repo    string `json:"repo"`
		Title   string `json:"title"`
		HeadSHA string `json:"head_sha,omitempty"`
		Reason  string `json:"reason"`
	}
	var eligible []eligiblePR
	var needsMaintainer []maintainerMergePR
	var failing []failingPR
	// escalated holds the escalated (needs-human) hive PRs that did NOT land
	// in the failing bucket — conflicted, green or pending ones
	// (hivecommons/hive#9477). ci_failing alone dropped them, and with them
	// every chance of the reviewer lane adjudicating them: CI does not even
	// run on a conflicted PR, so it is never red.
	var escalated []failingPR
	var reviewArtifact review.Artifact
	reviewLoaded := false
	if requireReviewApproval || (cfg != nil && cfg.Review.Shadow) {
		var err error
		reviewArtifact, err = review.LoadArtifact("")
		if err != nil {
			if requireReviewApproval {
				logger.Warn("review approval required but review-verdicts.json is unavailable; merge eligibility will fail closed", "error", err)
			} else {
				logger.Warn("review.shadow is on but review-verdicts.json is unavailable; shadow will record would_have_held=true, merges are not affected", "error", err)
			}
		} else {
			reviewLoaded = true
		}
	}
	// Two populations, one classifier (hivecommons/hive#7438). PRs.Items are
	// the merge candidates. PRs.Held are PRs the hold gate removed from Items
	// — they can never become merge-eligible, but a RED one still has to reach
	// its authoring agent, otherwise it deadlocks: it stays red, so it stays
	// held, so nothing ever repairs it.
	type prCandidate struct {
		pr   github.PullRequest
		held bool
	}
	candidates := make([]prCandidate, 0, len(actionable.PRs.Items)+len(actionable.PRs.Held))
	for _, pr := range actionable.PRs.Items {
		candidates = append(candidates, prCandidate{pr: pr})
	}
	for _, pr := range actionable.PRs.Held {
		candidates = append(candidates, prCandidate{pr: pr, held: true})
	}

	gates := mergeGates{
		enforceIntent:         enforceIntent,
		intentVerdicts:        intentVerdicts,
		requireReviewApproval: requireReviewApproval,
		shadowReview:          cfg != nil && cfg.Review.Shadow && !requireReviewApproval,
		reviewArtifact:        reviewArtifact,
		reviewLoaded:          reviewLoaded,
		trustedApprovalMerger: trustedApprovalSatisfiesMerger(cfg),
		requiredChecks:        requiredChecks,
		humanMergeRule:        humanMergeRuleFor(cfg),
	}
	seen := make(map[string]bool, len(candidates))
	openPRs := make(map[string]bool, len(candidates))
	for _, cand := range candidates {
		if ctx.Err() != nil {
			logger.Info("merge-eligible pass abandoned: context done; leaving merge-eligible.json and ci-failing.json unchanged", "evaluated", len(seen), "candidates", len(candidates), "error", ctx.Err())
			return verdicts
		}
		pr := cand.pr
		key := fmt.Sprintf("%s/%d", pr.Repo, pr.Number)
		if seen[key] {
			continue
		}
		seen[key] = true
		// The hold can arrive either as membership in PRs.Held or as a row in
		// the hold snapshot; both mean the same thing here.
		held := cand.held || holdSet[key]
		fullRepo := fullRepoName(pr.Repo, org)
		openPRs[stagelabels.Key(fullRepo, pr.Number)] = true
		prGates := gates
		if cfg != nil {
			if set, ok := cfg.AutoMerge.RequiredCheckSetForRepo(fullRepo); ok {
				prGates.requiredChecks = set
			} else {
				prGates.requiredChecks = nil
			}
			prGates.repoAutoMergeOff = !cfg.RepoAutoMergeEnabled(fullRepo)
		}
		prGates.mergeQueueRequired = hiveMergeQueueBases.Required(fullRepo, pr.BaseRef, time.Now())

		adopted := adoptedInPlace(fullRepo, pr.Number)
		// An operator's "Rebase, then merge as maintainer" makes the rebase
		// the hive's whoever authored the PR: route it like an in-place
		// adoption so the fixer gets a push instruction (a fork that
		// allows maintainer edits is push-reachable; the dashboard refuses
		// to arm one that is not).
		rebaseMergeArmed := rebasemerge.Shared().Armed(fullRepo, pr.Number)
		if rebaseMergeArmed && !adopted {
			adopted = true
			logger.Info("rebase-then-merge armed; routing PR to fixer", "repo", fullRepo, "number", pr.Number, "mergeable_state", pr.MergeableState)
		}
		prGates.adopted = adopted
		// The client's hold gate counts the sentinel alert label as a hold,
		// so a sentinel-flagged PR arrives here held. On an adopted PR the
		// alert is a merge block only (classifyMergeEligibility keeps it
		// out of merge-eligible): a hold that is nothing but the alert must
		// not stop the conflict classification, or an adopted dirty PR is
		// never routed for its rebase while 074 says the hive is rebasing
		// it (hivecommons/hive#22779). A real hold label, or a hold drift,
		// still holds. Only a conflicting PR is released: the conflict
		// bucket never merges, whereas a clean PR could fall through to
		// merge-eligible when the alert block is skipped (trusted author,
		// renamed sentinel label), so it stays held.
		if held && adopted && conflictMergeState(pr) && !holdDriftPRs[key] && sentinelOnlyHold(pr.Labels, cfg) {
			held = false
		}
		prGates.offGitHub = cfg != nil && !cfg.RepoOnGitHub(pr.Repo)
		bucket, verdict, intentReason := classifyMergeEligibility(pr, held, fullRepo, prGates)
		if bucket == mergeBucketEligible {
			if refusal := relayLaneRefusal(ctx, pr, fullRepo, logger); refusal != "" {
				bucket = mergeBucketSkip
				verdict = relayRefusalVerdict(refusal, prGates.repoAutoMergeOff)
				verdict.CIReportingStall = relayRefusalCIReportingStall(refusal, fullRepo, pr)
				if relayRefusalNeedsMaintainer(refusal) {
					needsMaintainer = append(needsMaintainer, maintainerMergePR{
						Number: pr.Number, Repo: fullRepo, Title: pr.Title, HeadSHA: pr.HeadSHA, Reason: refusal,
					})
				}
			}
		}
		// Not only an eligible verdict: any non-conflict verdict whose CI
		// reads pending — including a CI-pending verdict with no required
		// checks declared, or a relay refusal such as "behind" whose own
		// reason is not ci-reporting-stalled — waits on the stalled check
		// all the same (hivecommons/hive#29015).
		if verdict.CIReportingStall == nil && bucket != mergeBucketConflict {
			verdict.CIReportingStall = eligibleCIReportingStall(fullRepo, pr)
		}
		verdict = handMergeVerdict(verdict, prGates.repoAutoMergeOff)
		verdicts[github.MergeVerdictKey(pr)] = verdict
		if pr.IsTrainBranchPR(cfg != nil && isHiveAgentAuthor(cfg, pr.Author)) {
			// The merge engine lands or splits its own train; neither work
			// list offers it to a lane. A person's pull request on a
			// borrowed train branch name is an ordinary one and stays in
			// (hivecommons/hive#28351).
			continue
		}
		if intentReason != "" {
			iv := intentVerdicts[fmt.Sprintf("%s/%d", fullRepo, pr.Number)]
			logger.Info("excluding PR from merge-eligible due to intent verification", "repo", fullRepo, "number", pr.Number, "tier", iv.Tier, "reason", intentReason)
		}
		if bucket == mergeBucketEligible {
			now := time.Now()
			if prGates.requireReviewApproval && !prGates.reviewArtifact.HasAggregateApproval(fullRepo, pr.Number, pr.HeadSHA) {
				if approver, ok := trustedApprovalStandsIn(prGates.reviewArtifact, fullRepo, pr, prGates.trustedApprovalMerger); ok {
					logger.Info("review gate satisfied by a trusted approval on the head (review.trusted_approval_satisfies)", "repo", fullRepo, "number", pr.Number, "head", pr.HeadSHA, "approver", approver)
				}
			}
			recordReviewShadow(cfg, logger, pr, fullRepo, prGates, now)
			recordIntentShadow(cfg, logger, enforceIntent, intentVerdicts, pr, fullRepo, now)
		}
		row := failingPR{
			Adopted:         adopted,
			SentinelAlert:   adopted && hasLabel(pr.Labels, "sentinel-alert"),
			Number:          pr.Number,
			Repo:            fullRepo,
			Title:           pr.Title,
			Author:          pr.Author,
			HeadSHA:         pr.HeadSHA,
			FailingChecks:   pr.FailingChecks,
			Excerpt:         pr.CIFailureExcerpt,
			Escalated:       escalatedPRs[escalation.Key(fullRepo, pr.Number)],
			Agent:           prAgents[fmt.Sprintf("%s#%d", fullRepo, pr.Number)],
			Labels:          pr.Labels,
			CreatedAt:       pr.CreatedAt,
			HeadRef:         pr.HeadRef,
			HeadRepo:        pr.HeadRepo,
			FromFork:        pr.FromFork,
			ReachableAction: github.ReachableAction(pr),
			Held:            held,
			BaseRedChecks:   pr.BaseRedChecks,
			BaseRed:         pr.AllFailuresBaseRed(),
			AppAuthored:     scheduler.PRAppAuthored(pr),
			PersonAuthored:  !adopted && !hiveAuthoredPR(pr) && !pr.AuthorNonHuman,
			HiveBotAuthored: hiveBotAuthoredPR(cfg, pr),
			HeadPushedAt:    scheduler.PRHeadPushedAt(pr),
			Issues:          scheduler.PRIssueNumbers(pr),
		}
		if adopted {
			row.ReachableAction = github.ReachableActionPush
		}
		if bucket != mergeBucketConflict {
			// Not conflicting any more: the rebase episode is over.
			rebaseAttempts().Clear(fullRepo, pr.Number)
		}
		if bucket != mergeBucketFailing && row.Escalated && !holdDriftPRs[key] {
			row.Mergeable = mergeableJSON(pr.Mergeable)
			row.CIStatus = pr.CIStatus
			escalated = append(escalated, row)
		}
		switch bucket {
		case mergeBucketSkip:
			continue
		case mergeBucketConflict:
			// Whose rebase is it? The hive's own PR, an adopted one, or —
			// hivecommons/hive#15103 — a trusted author's (the operator's
			// own identity opening PRs through session agents): the
			// trusted-author lane skips those on label:needs-rebase and
			// nothing else ever rebased them. Any PR the hive can push to
			// and would merge unattended is the hive's to keep mergeable.
			trustedRebase := !hiveAuthoredPR(pr) && !adopted && trustedAuthorRebasePR(cfg, fullRepo, pr)
			// An operator's approve / merge-now from the dashboard on a
			// conflicting PR asks for the rebase outright (the episode
			// carries RequestedBy); that admits any PR the hive can push,
			// except a dependency bot's branch, as in trustedAuthorRebasePR:
			// the bot rebases it itself. An operator who wants the hive to
			// rebase one anyway arms rebase-then-merge, which adopts it above.
			requested := false
			if prior, ok := rebaseAttempts().Get(fullRepo, pr.Number); ok && prior.RequestedBy != "" && github.ReachableAction(pr) == github.ReachableActionPush && !github.DependencyBotBranch(pr.HeadRef, pr.Author) {
				requested = !hiveAuthoredPR(pr) && !adopted && !trustedRebase
			}
			if !hiveAuthoredPR(pr) && !adopted && !trustedRebase && !requested {
				continue
			}
			// A merge-train member waiting its turn is not the fixer's to
			// rebase (hivecommons/hive#26263): its base rework is the
			// train's, which rebases the member when it reaches the front,
			// so an independent dispatch would only go stale on the next
			// sibling merge. The rule is github.DecideMergeTrainHandout
			// (#26363), read from the stage record's seat. A rebase the
			// train itself requested through the shared attempts ledger
			// (RequestedBy "merge-train", e.g. a sibling right after a
			// front merged) or an operator's still dispatches, for every
			// authorship class: the `requested` flag above is structurally
			// false for hive-authored and adopted PRs, so this gate reads
			// the ledger, not the flag.
			//
			// The seat is read from the live stage store, after whichever
			// stage pass wrote it last. A parked sibling's lane reason is the
			// seat itself (mergeTrainSkip re-stamps it every sweep), so the
			// store carries it between passes. A member GitHub reports dirty
			// stays seated only when the train asked for its rebase, which
			// the ledger leg dispatches; any other dirty PR leaves the train
			// and the pass records "conflicting", so this gate finds no seat
			// and the fixer rebases it as before. Reading a record whose seat
			// was replaced can only fall back to today's dispatch, never
			// withhold a rebase the train did not own.
			ledgerRequested := false
			if prior, ok := rebaseAttempts().Get(fullRepo, pr.Number); ok && prior.RequestedBy != "" {
				ledgerRequested = github.ReachableAction(pr) == github.ReachableActionPush && !github.DependencyBotBranch(pr.HeadRef, pr.Author)
			}
			if !ledgerRequested && waitingTrainMemberRebase(cfg, stagelabels.Shared(), fullRepo, pr.Number, rebaseAttemptNow()) {
				if noPusherConflictLog.first(fmt.Sprintf("train-withhold:%s#%d@%s", fullRepo, pr.Number, pr.HeadSHA)) {
					logger.Info("conflict is a waiting merge-train member's base; the train rebases it when it reaches the front",
						"repo", fullRepo, "number", pr.Number, "head", pr.HeadSHA, "mergeable_state", pr.MergeableState)
				}
				continue
			}
			// Loop guard: attempt n of MaxRebaseAttempts per conflict
			// episode; a fixer's pushed head that is still dirty is the
			// next attempt, and past the cap the hive stops re-kicking.
			// A fixer-owned attempt (adopted, trusted-author, requested)
			// that saw no push within its deadline is the next attempt too
			// (hivecommons/hive#16023): a fixer that was handed the work
			// must not hold the episode at attempt 1 forever. The deadline
			// runs from the kick that carried the attempt to the fixer
			// (recordRebaseAttemptDeliveries), so an attempt still waiting
			// for the fixer's next kick is not failed at that deadline (a
			// backstop in Expire ends one no kick ever carries).
			fixerRebase := adopted || trustedRebase || requested
			rebaseNow := rebaseAttemptNow()
			attempt := rebaseAttempts().Observe(fullRepo, pr.Number, pr.HeadSHA, rebaseNow)
			var timedOut *rebasemerge.Attempt
			if fixerRebase {
				prev := attempt
				if next, ok := rebaseAttempts().Expire(fullRepo, pr.Number, rebaseAttemptTimeout(cfg), rebaseNow); ok {
					timedOut, attempt = &prev, next
				}
			}
			row.RebaseAttempt = attempt.Count()
			row.RebaseAttemptsMax = rebasemerge.MaxRebaseAttempts
			row.BaseRef = pr.BaseRef
			row.TrustedAuthor = trustedRebase
			if attempt.Exhausted() {
				args := []any{"repo", fullRepo, "number", pr.Number, "head", pr.HeadSHA, "attempts", attempt.Count() - 1, "max", rebasemerge.MaxRebaseAttempts, "timed_out", attempt.Stalled, "mergeable_state", pr.MergeableState}
				if timedOut != nil {
					args = append(args, "waited_for", timedOut.Fixer, "waited", timedOut.Waiting(rebaseNow).Round(time.Second).String())
				}
				logger.Warn("rebase attempts exhausted; leaving the conflict to a person", args...)
				continue
			}
			agent := prFixAgent(pr, prAgents[fmt.Sprintf("%s#%d", fullRepo, pr.Number)])
			if adopted || trustedRebase || requested {
				// A contributor's (or the owner's) branch name is not a
				// lane; the fallback fixer owns adopted, trusted-author
				// and operator-requested rebases.
				agent = ""
			}
			reroutedFrom := ""
			agent, reroutedFrom = routeConflictFixAgent(agent, cfg)
			if agent == "" {
				// No agent of this hive can push the base repair (#20677):
				// list it for nobody rather than for an agent whose push
				// would be refused. Logged once per head, not every sweep.
				if noPusherConflictLog.first(fmt.Sprintf("%s#%d@%s", fullRepo, pr.Number, pr.HeadSHA)) {
					logger.Warn("no push-capable agent for base repair; leaving the conflict to a person",
						"repo", fullRepo, "number", pr.Number, "head", pr.HeadSHA, "owner", reroutedFrom)
				}
				continue
			}
			row.Agent = agent
			row.MergeableState = pr.MergeableState
			row.Conflict = true
			row.ReroutedFrom = reroutedFrom
			row.DeferredIncident = pr.SharedCIIncident
			if adopted {
				markAdoptedFixerQueued(fullRepo, pr.Number, pr.HeadSHA, agent, cfg)
			}
			if trustedRebase || requested {
				row.ReachableAction = github.ReachableActionPush
			}
			if fixerRebase {
				// The row stays listed every sweep (the fixer's kick overlay
				// reads it), but each attempt is routed and announced once.
				// Routing sends nothing: the attempt's deadline clock starts
				// when a kick carrying the row is delivered.
				if _, first := rebaseAttempts().Dispatch(fullRepo, pr.Number, agent, rebaseNow); first {
					args := []any{"repo", fullRepo, "number", pr.Number, "work", "rebase", "adopted", adopted, "trusted_author", trustedRebase, "requested_by", attempt.RequestedBy, "attempt", attempt.Count(), "max", rebasemerge.MaxRebaseAttempts, "mergeable_state", pr.MergeableState, "fixer", agent, "sentinel_alert", row.SentinelAlert}
					if timedOut != nil {
						args = append(args, "previous_attempt_timed_out", true, "waited_for", timedOut.Fixer, "waited", timedOut.Waiting(rebaseNow).Round(time.Second).String())
					}
					logger.Info("PR routed to fixer for rebase", args...)
				}
			}
			failing = append(failing, row)
			continue
		case mergeBucketFailing:
			if adopted {
				// Parked at 085 on this head: the hive already told a person
				// it has nothing to push, so the fixer is not kicked to
				// re-triage the same red on every sweep.
				if reason, parked := adoptedFixCIParked(fullRepo, pr.Number, pr.HeadSHA); parked {
					if adoptedFixCIRoutes.first(fullRepo, pr.Number, parkedEpisode(pr.HeadSHA, reason)) {
						logger.Info("adopted PR parked at needs-decision; fix-ci not routed", "repo", fullRepo, "number", pr.Number, "head", pr.HeadSHA, "reason", reason, "failing_checks", pr.FailingChecks)
					}
					continue
				}
			}
			agent := prFixAgent(pr, prAgents[fmt.Sprintf("%s#%d", fullRepo, pr.Number)])
			reroutedFrom := ""
			if adopted {
				agent, reroutedFrom = routeConflictFixAgent("", cfg)
				if agent == "" {
					// Nobody can push the adopted PR's fix: an empty agent
					// would default to the scanner in the overlay (#20677).
					row.Escalated = true
				}
			} else if pushAgent, from := routePushCapableRepair(redPRFixOwner(agent), "", cfg); pushAgent != redPRFixOwner(agent) {
				// The owner (or the scanner an unattributed row defaults
				// to) cannot push the fix: hand the row to a push-capable
				// fixer, or to nobody when there is none, in which case the
				// escalation sweep labels the PR for a person (#20677).
				agent, reroutedFrom = pushAgent, from
				if agent == "" {
					row.Escalated = true
				}
			}
			row.Agent = agent
			row.MergeableState = pr.MergeableState
			row.Conflict = false
			row.ReroutedFrom = reroutedFrom
			row.DeferredIncident = pr.SharedCIIncident
			row.DeferredExternal = pr.ExternalCIDeferred
			if adopted {
				// The row stays listed (and queued for the 074 dwell) every
				// sweep, but each red episode, its head plus failing checks,
				// is routed and announced once.
				markAdoptedFixerQueued(fullRepo, pr.Number, pr.HeadSHA, agent, cfg)
				if adoptedFixCIRoutes.first(fullRepo, pr.Number, fixCIEpisode(pr.HeadSHA, pr.FailingChecks)) {
					logger.Info("adopted PR routed to fixer", "repo", fullRepo, "number", pr.Number, "work", "fix-ci", "head", pr.HeadSHA, "failing_checks", pr.FailingChecks, "fixer", agent, "sentinel_alert", row.SentinelAlert)
				}
			}
			failing = append(failing, row)
			continue
		}

		// hive's own `dco` / `no-dco` first, Prow's legacy pair as fallback
		// during the migration (hivecommons/hive#12542).
		dco := stagelabels.DCOFromLabels(pr.Labels).String()
		eligible = append(eligible, eligiblePR{
			Number:    pr.Number,
			Repo:      fullRepo,
			Title:     pr.Title,
			Author:    pr.Author,
			Labels:    pr.Labels,
			CreatedAt: pr.CreatedAt,
			Mergeable: mergeableJSON(pr.Mergeable),
			DCO:       dco,
			HeadSHA:   pr.HeadSHA,
		})
	}

	if ctx.Err() != nil {
		// The last PR's lane gate may have been cut short by the
		// cancellation; its verdict is not trustworthy enough to publish, and a
		// partial openPRs set must not prune the adopted fix-ci routes.
		logger.Info("merge-eligible pass abandoned: context done; leaving merge-eligible.json and ci-failing.json unchanged", "evaluated", len(seen), "candidates", len(candidates), "error", ctx.Err())
		return verdicts
	}

	if len(openPRs) > 0 {
		// An empty pass is more likely a failed read than every PR closing.
		adoptedFixCIRoutes.retain(openPRs)
	}

	_ = os.MkdirAll("/var/run/hive-metrics", 0o755)

	payload := map[string]any{
		"generated_at":           time.Now().UTC().Format(time.RFC3339),
		"merge_eligible":         eligible,
		"needs_maintainer_merge": needsMaintainer,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		logger.Warn("failed to marshal merge-eligible", "error", err)
		return verdicts
	}
	atomicWrite(mergeEligiblePath, data)
	logger.Info("merge-eligible.json updated", "eligible", len(eligible), "ci_failing", len(failing), "total_prs", len(actionable.PRs.Items))

	failPayload := map[string]any{
		"generated_at": time.Now().UTC().Format(time.RFC3339),
		"ci_failing":   failing,
		"escalated":    escalated,
	}
	failData, err := json.Marshal(failPayload)
	if err != nil {
		logger.Warn("failed to marshal ci-failing", "error", err)
		return verdicts
	}
	if err := atomicfile.WriteFile(ciFailingPath, failData, 0o644); err != nil {
		// The kick builders and the adjudication lane read this file; without
		// it they see no work, so a failed write must not be silent
		// (hivecommons/hive#26530).
		logger.Error("failed to write ci-failing work file", "path", ciFailingPath, "error", err)
	}
	return verdicts
}

// normalizedAutoMergeLabel resolves the configured queue label, falling back
// to the shared default when the value is blank. Client.SetAutoMergeLabel
// ignores blank input (keeping whatever was set before) and
// Client.AutoMergeLabel falls back on read, but the cmd layer normalizes
// eagerly too so a partially-populated config can never propagate an unnamed
// label to a fresh client.
func normalizedAutoMergeLabel(label string) string {
	if label = strings.TrimSpace(label); label != "" {
		return label
	}
	return github.AutoMergeQueuedLabel
}

// nudgeRepeatAfter is the delay before the one contributor re-nudge:
// governor.labels.stage.contributor_nudge.renudge_interval when set,
// otherwise auto_merge.nudge_repeat_after (default 72h,
// hivecommons/hive#17067).
func nudgeRepeatAfter(cfg *config.Config) time.Duration {
	if d := cfg.Governor.Labels.Stage.ContributorNudge.EffectiveRenudgeInterval(); d > 0 {
		return d
	}
	return cfg.AutoMerge.EffectiveNudgeRepeatAfter()
}

// withVerifiedReviewBundle attaches the head's verified review evidence
// bundle reading to v: the head it covers, whether every configured
// perspective posted for it, and its own aggregate verdict. The stage engine
// uses it to advance a complete changes_requested review to the fixing stage
// even while review-verdicts.json's aggregate still reads as awaiting
// (hivecommons/hive#25460). A missing key, bundle or verification leaves the
// fields empty, so every other route is unchanged.
func withVerifiedReviewBundle(cfg *config.Config, repo string, number int, headSHA string, v automerge.ContributorLaneVerdict) automerge.ContributorLaneVerdict {
	if cfg == nil || strings.TrimSpace(headSHA) == "" {
		return v
	}
	verifier, err := github.NewReviewEvidenceVerifier(cfg.Evidence.SigningKeyPath())
	if err != nil {
		// No key means no bundle can be verified: keep today's routing.
		return v
	}
	state := github.VerifiedReviewBundleState(repo, number, headSHA, verifier)
	v.VerifiedBundleHead, v.VerifiedBundleComplete, v.VerifiedBundleVerdict = state.Head, state.Complete, state.Verdict
	return v
}
