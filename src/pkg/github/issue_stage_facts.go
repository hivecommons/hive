package github

// Stage-engine issue facts (ADR-0025, plan PR-F). issueFactsFrom turns the
// enumeration cycle's IssueStageInput into stageengine.Facts, resolving the
// hive's configurable label families (hold, blocked, park, umbrella,
// reporter-trust) on the way; the stage itself is derived by
// stageengine.DeriveIssue. IssueStageFor is the shim the sweep and the
// golden corpus (issue_stage_goldens) call.

import (
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/authorkind"
	itemblocker "github.com/hivecommons/hive/pkg/blocker"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/spekmarker"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// issueFactsFrom builds the engine's Facts from one enumerated issue.
// prStage resolves the covering PR's stage from the shared store (nil =
// unknown), exactly as SyncIssueStageLabels passes it to IssueStageFor.
func issueFactsFrom(in IssueStageInput, prStage func(repo string, number int) stagelabels.Stage) stageengine.Facts {
	owner, repo, _ := strings.Cut(strings.TrimSpace(in.Repo), "/")
	return issueFactsForRef(in, stageengine.Ref{Owner: owner, Repo: repo, Number: in.Number, Kind: stagelabels.IssueItem}, prStage)
}

func issueFactsForRef(in IssueStageInput, ref stageengine.Ref, prStage func(repo string, number int) stagelabels.Stage) stageengine.Facts {
	// An open pull request claims the issue — closing keyword or non-closing
	// reference, hive-authored or not — and that fact owns the stage whatever
	// bucket the row arrived on. It is the same fact the scanner lane refuses
	// an offer under (open_pr_claim), so a row staged 010 while its PR is open
	// is work the board advertises and no scanner can take
	// (hivecommons/pluk#601, #611). A parked row keeps its filtered bucket,
	// and a row the enumeration bucketed for its own reason (closes on next
	// run, a pending release step) keeps that bucket too: the stage follows
	// those before the bucket is read.
	coveredByOpenPR := claimStagesCovered(in.Claim)
	// A row the enumeration already bucketed claimed_by_pr keeps it; a row in
	// a bucket a cover settles is moved onto it.
	stageAsCovered := coveredByOpenPR && (in.Bucket == workBucketClaimedByPR || coverSettlesBucket(in.Bucket))
	// A never-merge PR (draft or marker) is not a cover (hivecommons/hive#25907),
	// so it must not overwrite a live claim's bucket: the row keeps 020/030
	// and the engine only reroutes rows that would otherwise derive 040.
	neverMergeOverLiveClaim := in.Claim != nil && in.Claim.NeverMerges &&
		(in.Bucket == workBucketClaimed || in.Bucket == string(stageengine.BucketInProgress) || (in.Bucket == "" && in.ClaimedBy != ""))
	if coveredByOpenPR && coverSettlesBucket(in.Bucket) && !neverMergeOverLiveClaim {
		in.Bucket = workBucketClaimedByPR
	}
	// A live human or agent claim (from marker or assignee) moves the issue
	// from actionable to claimed. The bucket is empty ("") for actionable
	// issues; only override when it has not been set to something else
	// (reporter_triage, filtered, etc.).
	if in.ClaimedBy != "" && in.Bucket == "" && in.ClaimAdvisory == "" {
		in.Bucket = workBucketClaimed
	}
	f := stageengine.Facts{
		Ref:    ref,
		Labels: append([]string(nil), in.Labels...),
		Title:  in.Title,
		Open:   true,
		Author: stageengine.AuthorFacts{Kind: in.AuthorKind},
		Issue: &stageengine.IssueFacts{
			Bucket:            issueBucketFrom(in.Bucket),
			FilteredReason:    in.Reason,
			AuthorTrusted:     in.AuthorTrusted,
			RemainderCovered:  in.RemainderCovered,
			StandingDirection: in.StandingDirection,
		},
	}
	resolveIssueLabelFacts(in, &f)
	if in.Children != nil && in.Children.Total > 0 {
		f.Issue.OpenChildren = in.Children.Open()
	}
	if in.Claim != nil || in.ClaimKind != "" || in.ClaimedBy != "" || in.PRStarted {
		c := &stageengine.ClaimFact{Holder: in.ClaimedBy, Kind: claims.Kind(in.ClaimKind), PRStarted: in.PRStarted}
		if in.Claim != nil {
			c.PRRepo, c.PRNumber = in.Claim.PRRepo, in.Claim.PRNumber
			// A non-closing "Refs #N" claim stages 040 but never "covers".
			c.Partial = in.Claim.Reference && !in.Claim.Closing
		}
		f.Issue.Claim = c
	}
	if stageAsCovered {
		prRepo := in.Claim.PRRepo
		if prRepo == "" {
			prRepo = in.Repo
		}
		prOwner, prName, _ := strings.Cut(strings.TrimSpace(prRepo), "/")
		f.Issue.CoveringPR = &stageengine.Ref{Source: ref.Source, Owner: prOwner, Repo: prName, Number: in.Claim.PRNumber, Kind: stagelabels.PRItem}
		// A draft or never-merge PR is named exactly so the engine can
		// refuse it as a cover (hivecommons/hive#25907): the issue derives
		// its unclaimed stage under it.
		f.Issue.CoveringPRNeverMerges = in.Claim.NeverMerges
		// The Store read is only spent when the deriver can reach 040: a
		// done, held, blocked or parked issue never consults the PR
		// (the goldens pin that the lookup does not happen).
		parked := f.Issue.LikelyDone || f.Issue.HoldLabel != "" || f.Issue.BlockedReason != "" || f.Park.NeedsHuman || f.Park.PossiblyExists || f.Park.DecisionLabel != ""
		if prStage != nil && !parked {
			f.Issue.CoveringPRStage = prStage(prRepo, in.Claim.PRNumber)
		}
	}
	return f
}

// claimStagesCovered reports whether the claim a stage row carries is the
// open-covering-PR fact that stages an issue 040-covered-by-pr. It is the
// stage side of IssueClaim.OpenPRClaim — the same claims the contribute
// admission ladder refuses (issueClaimedByOpenPR) — narrowed by the two
// decisions that deliberately release the issue back to the actionable set:
// the red+stale claim release (#16522) and a claim voided by a person
// reopening the issue after its PR merged.
func claimStagesCovered(c *IssueClaimContext) bool {
	if c == nil || c.PRNumber <= 0 || c.MergedPR {
		return false
	}
	switch c.Decision {
	case ClaimDecisionReleasedRedStalePR, ClaimDecisionReopenedAfterMerge:
		return false
	}
	return true
}

// coverSettlesBucket reports whether an open covering PR settles the stage a
// row would otherwise derive from bucket: the unclaimed buckets, a live claim
// and an in-progress start mark. A parked row (bucket "filtered") and any
// other bucket the enumeration records for its own reason (closes-on-next-run,
// a pending release step, a standing tracker) are left to their own rules.
// The sweep (withLedgerCover) and the fact builder (issueFactsForRef) read the
// same set, so a row's stage cannot depend on which of them saw the claim
// first.
func coverSettlesBucket(bucket string) bool {
	switch bucket {
	case "", string(stageengine.BucketActionable), workBucketClaimed, string(stageengine.BucketInProgress), workBucketReporterTriage:
		return true
	}
	return false
}

// ForgeIssueStageFacts translates the forge enumeration's issue buckets
// without invoking the GitHub sweep's ancillary comment, link or close paths.
func ForgeIssueStageFacts(in IssueStageInput, ref stageengine.Ref, store *stagelabels.Store, dwell map[string]time.Duration, now time.Time) stageengine.Facts {
	f := issueFactsForRef(in, ref, nil)
	f.ObservedAt = now
	d := stageengine.DeriveIssue(f)
	rec, _ := store.Get(ref.Key())
	if rec.Stage == d.Stage && !d.Covered && f.Issue.OpenChildren == 0 {
		f.Issue.Stalled = stagelabels.Stalled(rec, dwell, now)
	}
	if d.Stage.SettlesTriage() {
		_, backAfterRemoval := triageClearAllowed(rec, in.Labels)
		f.Issue.TriageClearYielded = rec.TriageClearYielded || backAfterRemoval
	}
	return f
}

// issueBucketFrom maps the enumeration bucket ("" = actionable) to the
// engine's; an unknown bucket is carried as-is.
func issueBucketFrom(bucket string) stageengine.IssueBucket {
	if bucket == "" {
		return stageengine.BucketActionable
	}
	return stageengine.IssueBucket(bucket)
}

// resolveIssueLabelFacts fills the label-family verdicts the engine's
// deriver reads (IssueFacts.HoldLabel, BlockedReason, UmbrellaLabel,
// DiscussionLabel, TriageAwaiting, LikelyDone and the ParkFacts) from the
// labels and bucket in carries, using the hive's configured label
// vocabulary (hold labels, never-claim labels, hard-suppress park labels,
// the reporter-trust awaiting label). It is the one place that vocabulary
// meets the engine.
func resolveIssueLabelFacts(in IssueStageInput, f *stageengine.Facts) {
	f.Park.Holds = stagelabels.Holds(in.Labels)
	f.Park.NeedsHuman = f.Park.NeedsHuman || issueHeldByNeedsHuman(in)
	// A Parked fact's label parks the issue at 045 only when it is in the
	// hard-suppress park vocabulary, the same test a worn label passes. An
	// operator-renamed decision label is applied by the caller and parks
	// through the issue filter; the engine writes no stage for it (#12329).
	if f.Park.DecisionLabel != "" && hardSuppressIssueLabel([]string{f.Park.DecisionLabel}) == "" {
		f.Park.DecisionLabel = ""
	}
	if f.Park.DecisionLabel == "" {
		f.Park.DecisionLabel = parkedOnPersonLabel(in)
	}
	f.Park.PossiblyExists = f.Park.PossiblyExists || possiblyExistsParked(in)
	is := f.Issue
	is.LikelyDone = issueHasLabel(in.Labels, LikelyDoneLabel)
	is.HoldLabel = issueHoldLabel(in)
	is.NeedsHumanLabel = issueNeedsHumanLabel
	is.Blocker, is.BlockerShort = "", ""
	// The blocker ledger is populated from GitHub and has no forge key.
	if f.Ref.IsDefaultSource() {
		if b, ok := issueBlockerLookup(in.Repo, in.Number); ok {
			is.Blocker, is.BlockerShort = string(b.Kind), b.Kind.Short()
		}
	}
	is.ApprovedDirectionLabel = ""
	if issueHasLabel(in.Labels, HumanAckLabel) {
		is.ApprovedDirectionLabel = HumanAckLabel
	}
	is.UmbrellaLabel = issueUmbrellaLabel(in.Labels, in.SpekUmbrella)
	is.DiscussionLabel = issueDiscussionSignal(in.Labels, in.Title)
	is.BlockedReason = ""
	if hasBlockedLabel(in.Labels) {
		is.BlockedReason = blockedStageReason(in)
	}
	is.TriageAwaiting = ""
	if untriaged, why := issueUntriaged(in); untriaged {
		is.TriageAwaiting = why
	}
	is.TriageAwaitingLabel = ""
	if issueHasLabel(in.Labels, triageAwaitingLabel) {
		is.TriageAwaitingLabel = triageAwaitingLabel
	}
	// A dedupe/hive advisory is a standing tracker, not work, by its label
	// alone: the enumeration sets BucketHiveAdvisory, and the deriver agrees
	// here so an out-of-cycle fact (a claim, a re-park) never stages it 010
	// or, worse, 045 from a needs-human a triage bot added.
	if issueHasLabel(in.Labels, dedupeAdvisoryLabelName) || issueHasLabel(in.Labels, advisoryLabelName) {
		is.Bucket = stageengine.BucketHiveAdvisory
	}
	is.OperationalAlert = isOperationalAlertIssue(in.Title, in.Labels)
	if is.OperationalAlert {
		// An operations-family infrastructure alert is worked at 010, never
		// parked on a person: clearing the park facts keeps a needs-human /
		// needs-decision label added later from deriving 045, and a filtered
		// park bucket is lifted back to actionable for the same reason.
		f.Park.NeedsHuman = false
		f.Park.DecisionLabel = ""
		is.NeedsHumanLabel = ""
		if is.Bucket == stageengine.BucketFiltered && hardSuppressIssueLabel([]string{in.Reason}) != "" &&
			!strings.EqualFold(strings.TrimSpace(in.Reason), PossiblyExistsStageLabel) {
			is.Bucket = stageengine.BucketActionable
		}
	}
}

// issueBlockerLookup reads the structured blocker recorded on an issue
// (pkg/blocker's shared ledger: an agent's `<!-- hive:blocker -->` marker
// or the prose it inferred from). Tests swap it.
var issueBlockerLookup = func(repo string, number int) (itemblocker.Blocker, bool) {
	return itemblocker.Shared().Blocking(repo, number)
}

// issueInputFrom rebuilds the label/bucket view of an out-of-cycle Facts
// (a FactSink submission enriched with a fresh read) so the same label
// resolution applies to it as to an enumerated issue. An un-park fact is
// resolved without the park labels it lifts (unparkDerivationLabels).
func issueInputFrom(f stageengine.Facts) IssueStageInput {
	in := IssueStageInput{Repo: f.Ref.FullRepo(), Number: f.Ref.Number, Labels: unparkDerivationLabels(f), Title: f.Title, AuthorKind: f.Author.Kind}
	if f.Issue != nil {
		if f.Issue.Bucket != stageengine.BucketActionable {
			in.Bucket = string(f.Issue.Bucket)
		}
		in.Reason = f.Issue.FilteredReason
		in.AuthorTrusted = f.Issue.AuthorTrusted
	}
	return in
}

// issueAuthorKind is the stage input's author kind from the enumeration's
// verdict (Client.isHumanAuthor): Human when it said so, Hive — the App
// bot, a `[bot]` login or a hive identity — when it did not. The verdict
// is a tri-state like isKnownNonHumanAuthor: a row with no author login
// at all ("we could not tell") is Unknown, never "a bot filed it".
func issueAuthorKind(issue Issue) authorkind.Kind {
	switch {
	case issue.AuthorIsHuman:
		return authorkind.Human
	case strings.TrimSpace(issue.Author) == "":
		return authorkind.Unknown
	default:
		return authorkind.Hive
	}
}

// forgeIssueLabels returns the labels GitHub actually returned for the
// issue. annotateIssueWithClaim adds stage/040-covered-by-pr to the
// in-memory copy of an issue an open PR covers; planning against that
// copy made Plan see the stage as already present, so the sweep that owns
// the write never wrote it — hivecommons/hive#13221 lost its 040 to a
// claim release and no cycle restored it (hivecommons/hive#13316).
func forgeIssueLabels(labels []string, claim *IssueClaimContext) []string {
	if claim == nil || !claim.CoveredLabelSynthesized {
		return labels
	}
	return removeIssueLabel(slices.Clone(labels), CoveredByPRLabel)
}

// issueStageInputFrom is the stage input for one actionable issue.
func issueStageInputFrom(issue Issue) IssueStageInput {
	return IssueStageInput{Repo: issue.Repo, Number: issue.Number, Labels: forgeIssueLabels(issue.Labels, issue.ClaimContext), Title: issue.Title, Body: issue.Body, ClaimKind: issue.ClaimKind, ClaimedBy: issue.ClaimedBy, ClaimAdvisory: issue.ClaimAdvisory, PRStarted: issue.ClaimPRStarted, Claim: issue.ClaimContext, Children: issue.Children, AuthorKind: issueAuthorKind(issue), AuthorTrusted: issue.AuthorTrusted, DelegatesWork: hasUnfinishedDelegatedWork(issue.Body), TrackerSignal: trackerSignal(issue.Title, issue.Labels, issue.Body), SpekUmbrella: spekmarker.IsUmbrella(issue.Body), BundleDirective: ParseBundleDirective(issue.Body), UpdatedAt: issue.UpdatedAt, Assignees: issue.Assignees, Author: issue.Author, AuthorIsHuman: issue.AuthorIsHuman, DirectionAt: issue.UnparkDecisionAt, DirectionRead: issue.UnparkDecisionRead}
}

// IssueStageInputs flattens an enumeration result into one row per open
// issue the cycle saw, actionable items first, then every work-detail row.
func IssueStageInputs(result *ActionableResult) []IssueStageInput {
	if result == nil {
		return nil
	}
	var out []IssueStageInput
	for _, issue := range result.Issues.Items {
		// A Jira or Linear item has no GitHub issue (Number 0): there is no
		// label to write, and every such item would collapse onto "repo#0".
		if issue.Number <= 0 {
			continue
		}
		out = append(out, issueStageInputFrom(issue))
	}
	// Held issues leave the pipeline at enumeration (Hold list, no
	// work-detail row). They still have to be walked so a stage label
	// written before the hold — #9846 wore stage/045-needs-decision beside
	// `hold` — comes off and the store record is forgotten
	// (hivecommons/hive#13012).
	for _, held := range result.Hold.Items {
		if held.Number <= 0 || !strings.EqualFold(held.Type, "issue") {
			continue
		}
		out = append(out, IssueStageInput{Repo: held.Repo, Number: held.Number, Labels: held.Labels, Held: true})
	}
	repos := make([]string, 0, len(result.WorkDetailsByRepo))
	for repo := range result.WorkDetailsByRepo {
		repos = append(repos, repo)
	}
	sort.Strings(repos)
	for _, repo := range repos {
		for _, row := range result.WorkDetailsByRepo[repo].Issues {
			if row.Number <= 0 {
				continue
			}
			out = append(out, IssueStageInput{Repo: row.Repo, Number: row.Number, Labels: forgeIssueLabels(row.Labels, row.ClaimContext), Title: row.Title, Bucket: row.Bucket, Reason: row.Reason, BlockedUnread: row.BlockedUnread, ClaimKind: row.ClaimKind, ClaimedBy: row.ClaimedBy, PRStarted: row.ClaimPRStarted, Claim: row.ClaimContext, Children: row.Children, AuthorTrusted: row.AuthorTrusted, SpekUmbrella: row.SpekUmbrella, BundleDirective: row.BundleDirective, UpdatedAt: row.UpdatedAt, Assignees: row.Assignees})
		}
	}
	return out
}

// issueDeriver resolves the hive's label vocabulary over the Facts' labels
// and hands the resolved Facts to the engine's deriver (stageengine
// .DeriveIssue). It is the issue Deriver the Client's FactSink and cmd/hive
// use, so an out-of-cycle fact (claim release, un-park, PR close) derives
// exactly as the enumeration sweep would.
type issueDeriver struct{}

// IssueDeriver returns the label-resolving issue Deriver.
func IssueDeriver() stageengine.Deriver { return issueDeriver{} }

// Kind implements stageengine.Deriver.
func (issueDeriver) Kind() stagelabels.Item { return stagelabels.IssueItem }

// Derive implements stageengine.Deriver.
func (issueDeriver) Derive(f stageengine.Facts) stageengine.Decision {
	if f.Ref.IsDefaultSource() && f.Ref.Kind == stagelabels.IssueItem && f.Issue != nil {
		issue := *f.Issue
		f.Issue = &issue
		resolveIssueLabelFacts(issueInputFrom(f), &f)
	}
	return stageengine.DeriveIssue(f)
}
