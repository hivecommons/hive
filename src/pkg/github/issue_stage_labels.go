package github

// Issue stage labels (hivecommons/hive#12436, Part 2 of #12429). PR1 gave
// every pull request a `stage/NNN-*` label computed by the automerge lanes;
// this file does the same for issues from what the enumeration cycle already
// decided about each one — no extra GitHub reads:
//
//   - still in the actionable set            → stage/010-actionable, or
//     stage/015-triage-needed when it awaits a person's first look: an
//     untrusted author's issue carrying the reporter-trust awaiting label
//     (needs-triage), or one in the #9665 gate's reporter_triage bucket
//     (issueUntriaged). Owner decision (hivecommons/hive#13298): triage-
//     needed is not a stage for hive agents and not for trusted humans, so
//     issues this hive's own accounts file, and issues from authors the
//     reporter-trust predicate trusts, stay 010 even when a triage bot (Prow's needs-triage) labels
//     every new issue (issue_author_trust.go). An unknown author is not
//     trusted: the label holds its issue at 015. 015 is a tracking state,
//     not a gate: the gate withholds the issue; the scanner claims from
//     015 exactly as from 010 once it lets go.
//   - withheld by a live issue claim or by the in-progress sweep (a live
//     kind=agent start mark)                 → stage/020-claimed, or
//     stage/030-pr-in-progress only when the claim carries PR evidence
//     (pr_started= on the marker: the holder's `hive-open-pr --issues`
//     request named the issue, or its start marker named a branch / PR).
//     The label promises a PR; a bare agent claim — a `hive-open-issue
//     claim` with nothing pushed — never wears it (hivecommons/hive#13069)
//   - withheld because an open PR covers it  → stage/040-covered-by-pr; the
//     covering PR's own stage (read from the shared stage store the
//     automerge sweep fills) is narrated in the reason, never written as
//     a second label — 050+ are PR-only stages (hivecommons/hive#12451)
//   - parked on a person: carrying stage/045-needs-decision itself (the
//     single decision park signal, hivecommons/hive#12683 — an agent, the
//     relay or a person put it there and it stays until a maintainer un-parks),
//     needs-human, needs-spec, or a retired spelling (the pre-045
//     stage/085-needs-decision, needs-decision, needs-direction)
//     → stage/045-needs-decision, the ISSUE parking stage; the label that
//     parked it is the reason. Owner decision: issues park at 045 and
//     stage/085-needs-decision is PR-only — the issue reconciler can no
//     longer emit 085, and an issue found wearing it is re-staged to 045
//     (Plan removes the stale stage label in the same write).
//   - carrying hive/likely-done (merged PR, awaiting confirmation), or
//     filtered out of the pipeline by any other exempt label → no stage.
//
// The reconciler plans against the labels the list payload already carries
// and writes only the difference, so an unchanged issue costs nothing; when
// a write is due it goes through stagelabels.Enforce, which re-reads the
// issue so exactly one stage label survives (hivecommons/hive#12512). It
// also strips the retired `claimed`, `hive/in-progress` and `🐝 covered by
// PR` labels: one cycle after upgrade every open issue carries its stage
// label instead. The retired `needs-decision` / `needs-direction` park
// labels come off the same way once 045 is on (legacy_decision_labels.go),
// and their definitions are deleted once nothing open carries them. Health (`stage/stalled`) is tracked for the issue's own
// stages (010–030); a covered issue (040) leaves health to the PR, where the
// reason is legible. For those issue stages the dwell is still measured
// from stage entry: the issue list payload carries no comment count or
// activity timestamp the hive did not bump itself (hivecommons/hive#12491),
// so the PR engine's no-activity clock (Store.NoteActivity, require_quiet)
// does not apply here.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/prstatus"
	"github.com/hivecommons/hive/pkg/spekmarker"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// IssueStagePolicy is the live `governor.labels.stage` policy as the issue
// reconciler needs it.
type IssueStagePolicy struct {
	Enabled bool
	// CoveredKeepOpen keeps an open issue at stage/040-covered-by-pr after
	// every covering PR merged, instead of restaging it per its remaining
	// ask (governor.labels.stage.covered_keep_open,
	// hivecommons/hive#25910). Default false: the restage runs.
	CoveredKeepOpen bool
	// Dwell overrides the stage table's expected dwell per stage slug.
	Dwell map[string]time.Duration
	// AgentNames are this hive's agent names. A `hive/claimed-by-<agent>`
	// label naming one of them is removed once the issue carries no live
	// claim (removeLapsedClaimedByLabels); any other claimed-by label —
	// the generic human one, a retired per-login one, another hive's
	// agent — is never touched by that sweep.
	AgentNames []string
	// ParentAutoClose returns the decomposed-parent auto-close policy for a
	// repo (config.ParentAutoCloseOn / Off / EpicsToo, repos.<repo>.
	// parent_autoclose, hivecommons/hive#18869). Nil means the default.
	ParentAutoClose func(repo string) string
}

// SetIssueStageLabels installs the live policy resolver. Nil disables.
func (c *Client) SetIssueStageLabels(fn func() IssueStagePolicy) {
	if c == nil {
		return
	}
	c.issueStage = fn
}

func (c *Client) issueStagePolicy() IssueStagePolicy {
	if c == nil || c.issueStage == nil {
		return IssueStagePolicy{}
	}
	return c.issueStage()
}

// IssueStageResult counts what one reconcile pass did.
type IssueStageResult struct {
	Items    int
	Writes   int
	Comments int
	// NoPRParked counts stalled 010 issues the hive had answered without a
	// PR, parked for the owner (issue_no_pr_park.go).
	NoPRParked int
	// PRBodiesEdited counts Hive-authored PR bodies amended with a closing
	// trailer so GitHub can show the issue↔PR link for default-branch work.
	PRBodiesEdited int
	// MergedPRIssuesClosed counts open issues closed because their claiming
	// Hive PR already merged and the claim was a full-fix claim.
	MergedPRIssuesClosed int
	// Healed counts issues found carrying more than one stage label.
	Healed int
	// ClaimedByHealed counts backend-named and retired per-login
	// `hive/claimed-by-*` labels rewritten to the holder's label (see
	// healBackendClaimedByLabels).
	ClaimedByHealed int
	// ClaimedByLapsed counts this hive's agent and contributor
	// labels removed from issues with no live claim (see
	// removeLapsedClaimedByLabels).
	ClaimedByLapsed int
	// LegacyDecisionMigrated counts issues whose retired needs-decision /
	// needs-direction label came off after stage/045 was confirmed on them;
	// NeedsDecisionRestaged counts issues moved from the pre-045
	// stage/085-needs-decision to stage/045-needs-decision;
	// LegacyDecisionDefinitionsDeleted counts repo label definitions removed
	// (hivecommons/hive#12683).
	LegacyDecisionMigrated           int
	NeedsDecisionRestaged            int
	LegacyDecisionDefinitionsDeleted int
	// ParentsClosed counts decomposed parents closed because every tracked
	// child was closed; ParentsAwaitingChildren counts parents with an open
	// child that were therefore exempt from stage/stalled
	// (hivecommons/hive#12857).
	ParentsClosed           int
	ParentsAwaitingChildren int
	// TrackersClosed counts tracker/umbrella issues closed because every
	// issue and PR they reference is finished (trackers_too,
	// hivecommons/hive#19071).
	TrackersClosed int
	// VerifiedClosed counts issues closed because the scanner's
	// verification marker said complete and every guard held
	// (closeVerifiedComplete).
	VerifiedClosed int
	// ClaimStageFallbacks counts issues whose claim-derived stage came from a
	// claim the LIVE ledger no longer holds, so the reconciler re-derived
	// 010-actionable instead of letting a stale stage/020-claimed stand
	// (fallBackStaleClaimStage).
	ClaimStageFallbacks int
	// CoversRestaged counts issues whose stale claimed_by_pr cover was
	// released because every covering PR ended (merged or closed unmerged)
	// and none is open, so the stage was re-derived from the remaining ask
	// instead of parking at 040 forever (releaseEndedCoverStage,
	// hivecommons/hive#25910).
	CoversRestaged int
	// StageBackfilled counts writes that gave an open issue its first stage
	// label — an issue the pass had left stageless (held, blocked, a
	// standing tracker, work decided for a person, or sidelined by the
	// issue filter) now derives stage/005-excluded, and an unstaged
	// actionable issue derives 010/018 as it always did. One count per
	// issue, on the write that lands the label; the steady state adds
	// nothing, so the counter is the backfill's own progress meter.
	StageBackfilled int
}

// issueStageRESTCaller tags the writes for /api/gh-rate-limits.
const issueStageRESTCaller = "hive:issue_stage_labels"

// Work-detail buckets the reconciler maps (see appendRepoWorkIssueDetail).
const (
	workBucketClaimed     = "claimed"
	workBucketClaimedByPR = "claimed_by_pr"
	workBucketFiltered    = "filtered"
	// workBucketReporterTriage is a human-filed issue the #9665 reporter-
	// trust gate holds until a maintainer adds the triage label
	// (stageengine.BucketReporterTriage).
	workBucketReporterTriage = string(stageengine.BucketReporterTriage)
	// reporterTriageAwaitingReason is the work-detail note on an issue in
	// that bucket, from the full pass and the webhook re-read alike.
	reporterTriageAwaitingReason = "Awaiting maintainer triage label"
)

// Triage evidence for stage/015-triage-needed (stagelabels.TriageNeeded):
// the reporter-trust gate's awaiting label (`reporter_trust.awaiting_label`).
var triageAwaitingLabel = config.DefaultReporterTrustAwaitingLabel

// IssueStageInput is the one shape both actionable items and work-detail
// rows reduce to before classification.
type IssueStageInput struct {
	Repo   string
	Number int
	Labels []string
	// Title is the issue title; the only derivation that reads it is the
	// RFC-title discussion signal ("[RFC]" / "RFC:" opener stages an
	// unlabelled RFC 018, hivecommons/hive#18141).
	Title string
	// Body is the issue body when enumerated; used to parse a referenced
	// GitHub Actions run URL without an extra issue read (hivecommons/hive#23245).
	Body   string
	Bucket string // "" for an issue still in the actionable set
	Reason string // the bucket's reason; for "filtered", the label that parked it
	// BlockedUnread mirrors RepoWorkIssue.BlockedUnread: the blocked reason is
	// the bare label only because the pass could not read the issue's
	// comments, so the record keeps the reason it held
	// (keepRecordedBlockedReason).
	BlockedUnread bool
	ClaimKind     string
	ClaimedBy     string
	// ClaimAdvisory mirrors Issue.ClaimAdvisory: set when the live claim does
	// not withhold the issue, so it must not stage it 020 either
	// (hivecommons/hive#25661).
	ClaimAdvisory string
	// PRStarted is the live claim's PR evidence (Issue.ClaimPRStarted /
	// stageengine.ClaimFact.PRStarted): the only thing that stages a
	// claimed issue 030-pr-in-progress rather than 020-claimed.
	PRStarted bool
	Claim     *IssueClaimContext
	// Children is set on a decomposed parent (hivecommons/hive#12857).
	Children *IssueChildren
	// DelegatesWork mirrors the watcher's unchecked issue-task predicate.
	// Unlike Children, it includes body-only delegation without ledger entries.
	DelegatesWork bool
	// RemainderCovered says the workable remainder is empty: every item the
	// issue tracks is delivered by an open or merged PR. The stage engine
	// rests such an issue at 040-covered-by-pr instead of 010-actionable
	// (hivecommons/hive#22571); withTrackerRemainderCovered sets it from the
	// tracker evidence for an issue that would otherwise derive an
	// unclaimed stage.
	RemainderCovered bool
	// DirectionAt is the enumeration's Issue.UnparkDecisionAt: when the
	// owner direction standing on the issue was recorded, zero when it
	// carries none (and on held and work-detail rows, which do not read
	// it). StandingDirection is the sweep's verdict on it
	// (withStandingDirection): the direction is on record and no pull
	// request opened after it has covered the issue, so the stage engine
	// stages the issue as work past the covered-remainder and likely-done
	// rests (stageengine.IssueFacts.StandingDirection,
	// hivecommons/hive#25980).
	//
	// DirectionRead is Issue.UnparkDecisionRead: the enumeration
	// established DirectionAt this cycle. False on a row that did not read
	// it (held and work-detail rows) and when the comment read was over
	// budget or failed; the sweep then keeps the direction already on the
	// stage record rather than booking "none".
	DirectionAt       time.Time
	DirectionRead     bool
	StandingDirection bool
	// TrackerSignal is set when the issue announces itself as a tracker or
	// umbrella (label, title, task list or close_when checklist), the only
	// issues the trackers_too auto-close policy reads (hivecommons/hive#19071).
	TrackerSignal bool
	// SpekUmbrella is set when the body carries the Spek publish marker with
	// no `task=`: the issue is a Spek-published RFC (spektacular#114), an
	// umbrella like `epic`, so a claim on it is never staged.
	SpekUmbrella bool
	// BundleDirective is the body's maintainer bundle directive
	// (ParseBundleDirective). Carried on work-detail rows, which have no
	// body, so closeDecomposedParent sees a consolidated root on either row
	// shape (hivecommons/hive#24210).
	BundleDirective string
	// Held is set for an issue the enumeration put in the Hold list
	// (Client.isHeld: the hive's hold-label matcher, including the
	// configured hive-pause/<id> label). IssueStageFor also reads the
	// labels directly so a caller without the enumeration context agrees
	// (hivecommons/hive#13012).
	Held bool
	// AuthorKind is who filed the issue, as the enumeration judged it
	// (issueAuthorKind: Human, Hive, or Unknown when no login was seen).
	// Carried through to the stage engine's AuthorFacts; the 010/015
	// derivation reads AuthorTrusted, not this.
	AuthorKind authorkind.Kind
	// AuthorTrusted is the enumeration's Issue.AuthorTrusted
	// (issueAuthorTrusted): filed by one of this hive's own accounts, or by
	// an author the reporter-trust predicate trusts. A trusted author's issue carrying the
	// reporter-trust awaiting label derives 010, not 015 (issueUntriaged).
	// False for an unknown author.
	AuthorTrusted bool
	// UpdatedAt and Assignees are the enumeration's Issue fields of the same
	// name (zero for a held item): the claim read keys its comment cache on
	// UpdatedAt and infers an assignee claim from Assignees.
	UpdatedAt time.Time
	Assignees []string
	// Author and AuthorIsHuman are the enumeration's Issue fields of the
	// same name (empty for a held item and for a work-detail row). The no-PR
	// park hands them to the write-back gate, which needs the author to tell
	// the hive's own issue from someone else's.
	Author        string
	AuthorIsHuman bool
}

// issueUntriaged reports whether an actionable issue derives
// 015-triage-needed instead of 010: an untrusted author's issue carries the
// reporter-trust awaiting label, or the issue sits in the gate's
// reporter_triage bucket (only untrusted reporters land there). The label
// counts only when the author is not trusted: issues this hive's own
// accounts file and issues from trusted reporters are 010 (owner decision,
// hivecommons/hive#13298), even when a triage bot such as Prow puts the
// label on every new issue. An unknown author is not trusted, so the label
// still holds that issue.
func issueUntriaged(in IssueStageInput) (untriaged bool, why string) {
	if !in.AuthorTrusted && issueHasLabel(in.Labels, triageAwaitingLabel) {
		return true, "carries " + triageAwaitingLabel
	}
	if in.Bucket == workBucketReporterTriage {
		return true, "reporter-trust gate: awaiting the triage label"
	}
	return false, ""
}

// triageClearAllowed is the one decision on whether the hive may take the
// reporter-trust awaiting label off an issue whose stage settled triage
// (hivecommons/hive#18387). The hive removes it at most once per issue: a
// repository's own triage tooling (Prow's require-matching-label, another
// bot, a person) may own the same label and re-add it seconds later, and
// removing it again on every pass only feeds a remove / re-add loop. So:
// label absent → nothing to remove; already yielded → leave it; removed
// once and back now → yield (yieldNow) and leave it; otherwise → remove.
func triageClearAllowed(rec stagelabels.Record, labels []string) (remove, yieldNow bool) {
	switch {
	case !issueHasLabel(labels, triageAwaitingLabel), rec.TriageClearYielded:
		return false, false
	case !rec.TriageClearedAt.IsZero():
		return false, true
	}
	return true, false
}

// settleTriageClear applies triageClearAllowed to key's stage record: on a
// fresh yield it marks the record (persisted with the store, so the yield
// survives a restart) and logs it once. remove says whether the stage
// write may take the label off; yielded is what
// IssueFacts.TriageClearYielded carries to the deriver. The issue sweep
// and the FactSink's enrichment both call it, so the two paths cannot
// disagree.
func settleTriageClear(store *stagelabels.Store, key, repo string, number int, labels []string, logger *slog.Logger) (remove, yielded bool) {
	if store == nil {
		return issueHasLabel(labels, triageAwaitingLabel), false
	}
	rec, _ := store.Get(key)
	remove, yieldNow := triageClearAllowed(rec, labels)
	if yieldNow && store.MarkTriageClearYielded(key) && logger != nil {
		logger.Info("issue stage labels: "+triageAwaitingLabel+" came back after the hive removed it; leaving it on this issue", "repo", repo, "issue", number, "label", triageAwaitingLabel)
	}
	return remove, rec.TriageClearYielded || yieldNow
}

// openPRLabelClearAllowed is the once-per-issue rule for taking a stale
// `has-open-pr` off, the same shape as triageClearAllowed: already yielded
// → leave it; removed once and back now (still no linking PR) → yield and
// leave it; otherwise → remove. ResetOpenPRLabelClear starts it over when a
// linking PR is seen beside the label again.
func openPRLabelClearAllowed(rec stagelabels.Record) (remove, yieldNow bool) {
	switch {
	case rec.OpenPRLabelClearYielded:
		return false, false
	case !rec.OpenPRLabelClearedAt.IsZero():
		return false, true
	}
	return true, false
}

// settleOpenPRLabelClear decides whether the issue sweep takes
// `has-open-pr` off an open issue, returning the label to clear ("" to
// keep it). The open-PR guard adds the label and nothing else touched it,
// so after the linking PR merged or closed the issue kept claiming an open
// PR (projectbluefin/bluefin-bling#82, projectbluefin/common#1656). It asks
// the guard's own evidence, OpenPRLinkingIssue, and removes the label only
// on a positive answer: the listing succeeded and no open PR links the
// issue. A failed listing keeps it, and with the guard off
// (scanner.skip_issues_with_open_pr: false) the label is left alone.
func (c *Client) settleOpenPRLabelClear(ctx context.Context, store *stagelabels.Store, key string, in IssueStageInput, logger *slog.Logger) string {
	if store == nil || !issueHasLabel(in.Labels, HasOpenPRLabel) || !c.SkipIssuesWithOpenPR() {
		return ""
	}
	_, linked, err := c.OpenPRLinkingIssue(ctx, in.Repo, in.Number)
	if err != nil {
		return ""
	}
	if linked {
		store.ResetOpenPRLabelClear(key)
		return ""
	}
	rec, _ := store.Get(key)
	remove, yieldNow := openPRLabelClearAllowed(rec)
	if yieldNow && store.MarkOpenPRLabelClearYielded(key) && logger != nil {
		logger.Info("issue stage labels: "+HasOpenPRLabel+" came back after the hive removed it and no open PR links the issue; leaving it on this issue", "repo", in.Repo, "issue", in.Number, "label", HasOpenPRLabel)
	}
	if !remove {
		return ""
	}
	return HasOpenPRLabel
}

// IssueStageFor classifies one enumerated issue: it resolves the hive's
// label families into stageengine.Facts (issueFactsFrom) and asks the
// engine (stageengine.DeriveIssue) for the stage. covered reports whether
// an open PR the lanes have staged covers it (health then belongs to the
// PR, whose stage the reason names). prStage resolves the covering PR's
// current stage from the shared store. A decomposed parent's reason
// carries the "waiting on N open child issue(s)" suffix.
func IssueStageFor(in IssueStageInput, prStage func(repo string, number int) stagelabels.Stage) (stage stagelabels.Stage, covered bool, reason string) {
	d := issueStageDecision(in, prStage)
	return d.Stage, d.Covered, d.Reason
}

// issueStageDecision is IssueStageFor with the whole Decision: the sweep
// also needs Progress, which tells the store that a 040 → 010 fall came
// from the covering PR merging (hive/partially-addressed) rather than
// closing unmerged.
func issueStageDecision(in IssueStageInput, prStage func(repo string, number int) stagelabels.Stage) stageengine.Decision {
	return stageengine.DeriveIssue(issueFactsFrom(in, prStage))
}

// issueHoldLabel returns the hold-class label that pauses the issue, or "".
// The enumeration's verdict (in.Held, Client.isHeld with the configured
// hive-pause/<id> label) is authoritative; the label scan covers the
// static hold family — HoldLabels (hold, on-hold, hold/review) as
// HasHoldLabel reads them and prow's do-not-merge(/*) — so a direct
// caller agrees with the dashboard's hold modifier. hive-pause/<id> is
// only a hold for the hive it names, so it is read from in.Held alone.
func issueHoldLabel(in IssueStageInput) string {
	for _, l := range in.Labels {
		lower := strings.ToLower(strings.TrimSpace(l))
		if IsDoNotMergeLabel(lower) || HasHoldLabel([]string{l}) {
			return lower
		}
	}
	if in.Held {
		for _, l := range in.Labels {
			if lower := strings.ToLower(strings.TrimSpace(l)); strings.HasPrefix(lower, "hive-pause/") {
				return lower
			}
		}
		return "hold"
	}
	return ""
}

func issueHeldByNeedsHuman(in IssueStageInput) bool {
	return hasIssueNeedsHumanLabel(in.Labels) ||
		in.Bucket == workBucketFiltered && strings.EqualFold(strings.TrimSpace(in.Reason), issueNeedsHumanLabel)
}

// parkedOnPersonLabel returns the escalation label that parks the issue on
// a person, or "". A parked issue is hard-suppressed at enumeration (bucket
// "filtered", reason = the configured label's canonical name), so the label
// is read from the labels the issue carries and, for an operator-renamed
// label, from the bucket reason. hivecommons/hive#12481 carried
// needs-direction and stage/030-pr-in-progress together for five hours: the
// reconciler cleared the stage to none, which read as "actionable" to a
// person while the hive had in fact handed it to one.
// possiblyExistsParked reports the prior-art gate's park: the 017 label on
// the issue, or an enumeration that filtered the issue for it.
func possiblyExistsParked(in IssueStageInput) bool {
	if issueHasLabel(in.Labels, PossiblyExistsStageLabel) {
		return true
	}
	return in.Bucket == workBucketFiltered && strings.EqualFold(strings.TrimSpace(in.Reason), PossiblyExistsStageLabel)
}

func parkedOnPersonLabel(in IssueStageInput) string {
	if label := hardSuppressIssueLabel(in.Labels); label != "" {
		return label
	}
	if in.Bucket == workBucketFiltered && hardSuppressIssueLabel([]string{in.Reason}) != "" {
		return in.Reason
	}
	return ""
}

// discussionLabels are the labels that mark an issue whose remaining
// content is a discussion — a proposal, a design question or an
// architecture RFC — rather than agent work. An open issue wearing one
// with no live claim derives stage/018-open-for-discussion instead of
// 010/015 (hivecommons/hive#17150, hivecommons/hive#18141). Most specific
// first: the reason names the first match. They are NOT claim-gate labels:
// admission lets anyone claim such an issue, and the claim stages 020/030.
var discussionLabels = []string{"proposal", "kind/design", "architecture discussion"}

// rfcTitleDiscussionReason is the IssueFacts.DiscussionLabel value for an
// issue whose title, not its labels, marks it as an RFC
// (hivecommons/hive#18141): the 018 reason reads
// "open for discussion: rfc title".
const rfcTitleDiscussionReason = "rfc title"

// rfcTitlePrefixes are the title openers (after any leading emoji,
// case-insensitive) that mark an issue as an RFC before any label lands.
var rfcTitlePrefixes = []string{"[rfc]", "rfc:"}

// issueDiscussionLabel returns the first discussionLabels entry labels
// carry (case-insensitive, as the issue spells it), or "".
func issueDiscussionLabel(labels []string) string {
	for _, want := range discussionLabels {
		for _, l := range labels {
			name := strings.TrimSpace(l)
			if strings.EqualFold(name, want) {
				return name
			}
		}
	}
	return ""
}

// issueDiscussionSignal is what IssueFacts.DiscussionLabel carries: the
// discussion label the issue wears, or rfcTitleDiscussionReason when it
// wears none but its title opens with an RFC marker, or "". An issue that
// carries `approved-direction` has a recorded owner decision and is past
// discussion, so it carries no signal whatever its labels or title say: an
// approved RFC epic in rollout keeps the stage the doc gives it (010 for a
// decomposed parent waiting on children) instead of being forced back to
// 018 on every sweep.
func issueDiscussionSignal(labels []string, title string) string {
	if issueHasLabel(labels, HumanAckLabel) {
		return ""
	}
	if label := issueDiscussionLabel(labels); label != "" {
		return label
	}
	if isRFCTitle(title) {
		return rfcTitleDiscussionReason
	}
	return ""
}

// isRFCTitle reports whether title opens with "[RFC]" or "RFC:"
// (case-insensitive) once any leading emoji, punctuation or whitespace is
// skipped, so "📝 [RFC] v6 ..." and "RFC: ..." both count. A leading filer
// tag such as "[dashboard] " (the origin CreateIssue prefixes) is skipped
// too, so an RFC published from the dashboard still reads as one
// (hivecommons/hive#23558).
func isRFCTitle(title string) bool {
	trim := func(s string) string {
		return strings.TrimLeftFunc(s, func(r rune) bool {
			return r != '[' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
		})
	}
	rest := strings.ToLower(trim(title))
	if tagged, ok := stripFilerTag(rest); ok {
		rest = trim(tagged)
	}
	for _, p := range rfcTitlePrefixes {
		if strings.HasPrefix(rest, p) {
			return true
		}
	}
	return false
}

// stripFilerTag returns s without one leading filer tag: a bracketed
// identifier (letters, digits, '-', '_', '.', '/') followed by a space, as
// in "[dashboard] RFC: ...". "[rfc] " is the RFC marker itself, never a
// filer tag, so it is left in place.
func stripFilerTag(s string) (string, bool) {
	if !strings.HasPrefix(s, "[") {
		return s, false
	}
	end := strings.IndexByte(s, ']')
	if end <= 1 || !strings.HasPrefix(s[end+1:], " ") {
		return s, false
	}
	tag := s[1:end]
	if strings.EqualFold(tag, "rfc") {
		return s, false
	}
	for _, r := range tag {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_' && r != '.' && r != '/' {
			return s, false
		}
	}
	return s[end+1:], true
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

// SyncIssueStageLabels reconciles the stage labels on every open issue the
// enumeration cycle saw. It runs after the claim guards and the in-progress
// sweep so the buckets are final. store may be nil (the shared store is
// used). Best-effort: a failed write is logged and retried next cycle.
func SyncIssueStageLabels(ctx context.Context, client *Client, result *ActionableResult, store *stagelabels.Store, now time.Time, logger *slog.Logger) IssueStageResult {
	return SyncIssueStageLabelsWith(ctx, client, result, store, now, logger, nil)
}

// issueStagePending is one issue the sweep derived a stage for, waiting on
// the reconciler's write before its post-write work (legacy park-label
// migration, reconcile log, regression note) runs.
type issueStagePending struct {
	in      IssueStageInput
	key     string
	want    stagelabels.Desired
	tr      stagelabels.Transition
	covered bool
	reason  string
	facts   stageengine.Facts
}

// SyncIssueStageLabelsWith is SyncIssueStageLabels with the stage engine's
// options chosen by the caller (ADR-0025). Nil engine is the default:
// shadow mode with this sweep's derivation as the legacy comparator, so
// the labels written are exactly what the sweep derived. Every stage write
// goes through client.StageReconciler → StageWriter; nothing here names a
// label to the forge.
func SyncIssueStageLabelsWith(ctx context.Context, client *Client, result *ActionableResult, store *stagelabels.Store, now time.Time, logger *slog.Logger, engine *stageengine.Options) IssueStageResult {
	var res IssueStageResult
	if client == nil || result == nil {
		return res
	}
	// Expiry of the best-effort sweep budget is not an item write failure.
	// Report it once, without feeding a warning per unattempted issue into
	// the repeated-error self-reporter. The next enumeration retries it.
	var batchErr error
	defer func() {
		err := ctx.Err()
		if err == nil && (errors.Is(batchErr, context.DeadlineExceeded) || errors.Is(batchErr, context.Canceled)) {
			err = batchErr
		}
		if err != nil && logger != nil {
			logger.Debug("issue stage labels: sweep interrupted; retrying next cycle", "error", err)
		}
	}()
	policy := client.issueStagePolicy()
	if !policy.Enabled {
		return res
	}
	if store == nil {
		store = stagelabels.Shared()
	}
	// Persist observations even when the sweep expires before reconciliation
	// or legacy cleanup. Saving local state does not need the sweep context.
	defer func() {
		if err := store.Save(); err != nil && logger != nil {
			logger.Warn("issue stage labels: persisting state failed", "error", err)
		}
	}()
	reconciler := client.StageReconciler(store, engine, logger)
	ctx = WithRESTCaller(ctx, issueStageRESTCaller)
	// The closes this pass may perform (decomposed parent, merged full-fix
	// PR) are irreversible; bound them to a fresh, non-stale view of the
	// issue (decision_freshness.go).
	ctx = WithIrreversibleGuard(ctx, client.SnapshotFreshnessGuard(result, func() time.Time { return now }))
	prStage := func(repo string, number int) stagelabels.Stage {
		owner, name := client.splitRepo(repo)
		rec, ok := store.Get(stagelabels.Key(owner+"/"+name, number))
		if !ok {
			return stagelabels.None
		}
		return rec.Stage
	}
	seen := map[string]bool{}
	legacyCarriers := map[string]int{}
	reposSeen := map[string]bool{}
	marks := newRemainderMarks(result)
	var pending []issueStagePending
	linkPaused := false
	linkPauseReason := ""
	linkSkipped := 0
	defer func() {
		if linkPaused && logger != nil {
			logger.Info("issue stage labels: PR issue-link safeguard paused for this sweep; retrying next sweep", "reason", linkPauseReason, "skipped_pairs", linkSkipped)
		}
	}()
	for _, in := range IssueStageInputs(result) {
		if ctx.Err() != nil {
			return res
		}
		owner, name := client.splitRepo(in.Repo)
		key := stagelabels.Key(owner+"/"+name, in.Number)
		if seen[key] {
			continue
		}
		seen[key] = true
		res.Items++
		reposSeen[in.Repo] = true
		if hasLegacyDecisionLabel(in.Labels) {
			legacyCarriers[in.Repo]++
		}
		// The owner direction on the issue, and whether a pull request
		// opened after it has covered the issue, are settled first: the
		// tracker close and the stage derivation below both read the
		// verdict (hivecommons/hive#25980).
		in = withStandingDirection(in, store, key, logger)
		res.ClaimedByHealed += healBackendClaimedByLabels(ctx, client, in, logger)
		if reconcileDoneVerdictLabels(ctx, client, in, logger) {
			res.Writes++
		} else if reconcileAlreadyDoneCheckFailure(ctx, client, in, logger) {
			res.Writes++
			res.Comments++
			in.Labels = removeIssueLabel(removeIssueLabel(in.Labels, client.configuredAlreadyDoneLabel()), AlreadyDoneLabel)
			in.Labels = removeIssueLabel(in.Labels, LikelyDoneLabel)
		}
		res.ClaimedByLapsed += removeLapsedClaimedByLabels(ctx, client, in, policy.AgentNames, now, logger)
		if client.reconcileExpiredContributorClaim(ctx, in, now, logger) {
			res.ClaimedByLapsed++
			in.Labels = removeIssueLabel(in.Labels, claimedByHumanLabel)
		}
		// The claim LABEL is derived state, not a fact: when the ledger holds
		// no claim, a lingering hive/claimed-by-human is debris from a claim
		// that ended and comes off now rather than withholding the issue from
		// every queue until a human notices (hivecommons/hive#24141, #24407).
		if client.reconcileStaleHumanClaimLabel(ctx, in, now, logger) {
			res.ClaimedByLapsed++
			in.Labels = removeIssueLabel(in.Labels, claimedByHumanLabel)
		}
		// Taking the label off by hand releases the person's claim it stood
		// for (hivecommons/hive#25982); the release hook re-derives the stage.
		client.reconcileRemovedHumanClaimLabel(ctx, in, now, logger)
		// A decomposed parent is waiting on its children, not on itself
		// (hivecommons/hive#12857): all closed → close it; any open → it
		// keeps its stage but is never marked stalled.
		awaitingChildren := false
		// Tick the parent's checklist box for each child that closed as
		// completed (hivecommons/hive#23562), before a possible close.
		if in.Children != nil && in.Children.Completed > 0 && client.tickParentChecklist(ctx, in, key, logger) {
			res.Writes++
		}
		if in.Children != nil && in.Children.Total > 0 {
			if in.Children.AllClosed() && client.closeDecomposedParent(ctx, in, store, key, logger) {
				res.ParentsClosed++
				res.Writes++
				res.Comments++
				continue
			}
			awaitingChildren = true
			res.ParentsAwaitingChildren++
		} else if in.Children == nil && !in.StandingDirection && client.closeDoneTracker(ctx, in, store, key, now, logger) {
			res.TrackersClosed++
			res.Writes++
			res.Comments++
			continue
		}
		if !awaitingChildren && client.closeVerifiedComplete(ctx, in, store, key, now, logger) {
			res.VerifiedClosed++
			res.Writes++
			res.Comments++
			continue
		}
		// A tracker whose every item is delivered rests at 040 rather than
		// falling back to 010 when its referencing PRs merge
		// (hivecommons/hive#22571). Learned before the merged-PR handling
		// so its "back to the actionable lane" note is suppressed for an
		// issue that is not going back there, and marked back onto the
		// payload so the good-first-issue sweep never advertises it.
		in = client.withTrackerRemainderCovered(ctx, in, key, now, logger)
		if in.RemainderCovered {
			marks.mark(in)
			in.RemainderCovered = !partialRemainderIsWork(in.Title, in.Labels, in.Body, in.Children)
		}
		if closed, commented := handleMergedPRIssueStage(ctx, client, in, logger); closed {
			res.MergedPRIssuesClosed++
			res.Writes++
			if commented {
				res.Comments++
			}
			store.Forget(key)
			continue
		} else if commented {
			res.Comments++
		}
		if in.Claim != nil && in.Claim.MergedPR {
			in.Bucket = ""
			in.ClaimKind = ""
			in.ClaimedBy = ""
			in.PRStarted = false
		}
		if fellBack := client.fallBackStaleClaimStage(&in, now, logger); fellBack {
			res.ClaimStageFallbacks++
		}
		in = client.withLedgerCover(in)
		if client.releaseEndedCoverStage(&in, policy, logger) {
			res.CoversRestaged++
		}
		d := issueStageDecision(in, prStage)
		stage, covered, reason := d.Stage, d.Covered, d.Reason
		var want stagelabels.Desired
		var tr stagelabels.Transition
		var triageYielded bool
		var staleOpenPR string
		if stage == stagelabels.None {
			store.ForgetStage(key)
		} else {
			// A parent held for its open sub-issues leaves its merged PR's
			// stage because the PR merged, not because work was lost: the
			// fall is progress, so no regression is booked or narrated.
			// A pass that could not read what a blocked issue waits for
			// keeps the reason the record held: overwriting it with the
			// bare label made the row ask "Blocked, and nobody recorded
			// why" for a wait GitHub was merely not asked about
			// (hivecommons/hive#27631, #29179).
			reason = keepRecordedBlockedReason(store, key, reason, in.BlockedUnread)
			tr = store.ObserveProgress(key, stage, reason, d.Progress || mergedPRHeldParentFallIsProgress(in, stage) || mergedPRUntickedFallIsProgress(in, stage))
			noteIssueCoveringPR(client, store, key, in, stage)
			rec, _ := store.Get(key)
			want = stagelabels.Desired{Stage: stage}
			if !covered && !awaitingChildren {
				want.Stalled = stagelabels.Stalled(rec, policy.Dwell, now)
			}
			// The hive answered a stalled 010 issue without a PR and left it
			// there: park it for the owner (issue_no_pr_park.go). Parked, it
			// skips the 010 write below, which would undo the park.
			if stage == stagelabels.Actionable && want.Stalled && !covered && noPRParkCandidate(in) {
				parked, err := client.parkUnansweredNoPRIssue(ctx, in, rec, now)
				if err != nil && logger != nil {
					logger.Warn("issue stage labels: parking an issue the hive answered without a PR failed", "repo", in.Repo, "issue", in.Number, "error", err)
				}
				if parked {
					res.NoPRParked++
					res.Writes++
					continue
				}
			}
			// A claimed / covered issue still wearing the reporter-trust
			// awaiting label is stale (015 is not a gate): the engine's
			// Decision.Clear takes it off in the stage write, and the
			// pre-plan here must see the same write as due so an issue
			// whose stage label is already right is still reconciled
			// (hivecommons/hive#14586). Only once per issue, though: a
			// label that came back after that removal belongs to another
			// writer and stays (hivecommons/hive#18387). The yield is only
			// judged at a stage that settles triage: at 010/015 (say,
			// after a claim release) the label is legitimately back, and
			// a sticky yield must not be booked from that read.
			triageYielded = rec.TriageClearYielded
			if stage.SettlesTriage() {
				clearTriage, yielded := settleTriageClear(store, key, in.Repo, in.Number, in.Labels, logger)
				triageYielded = yielded
				if clearTriage {
					want.Clear = []string{triageAwaitingLabel}
				}
			}
			// A `has-open-pr` whose linking PR is gone comes off in the same
			// write; Decision.Clear carries it through StaleOpenPRLabel.
			if staleOpenPR = client.settleOpenPRLabelClear(ctx, store, key, in, logger); staleOpenPR != "" {
				want.Clear = append(want.Clear, staleOpenPR)
			}
		}
		// The PR-link safeguard edits a hive PR body or posts an issue
		// stage-entry comment. An issue the reporter-trust gate holds gets
		// neither: its covering PR is only stage evidence (withLedgerCover),
		// and the hive writes nothing on an untrusted reporter's held issue
		// beyond its stage label. Neither does an issue resting at 040 on
		// its covered remainder: no single PR covers it, so the link note
		// would name a cover that is not one (hivecommons/hive#22571).
		if (stage == stagelabels.PRInProgress || stage == stagelabels.CoveredByPR) && in.Bucket != workBucketReporterTriage && !in.RemainderCovered {
			var edited, commented bool
			if linkPaused {
				linkSkipped++
			} else {
				var pauseReason string
				edited, commented, linkPaused, pauseReason = ensureIssueStagePRLink(ctx, client, in, store, key, logger)
				if linkPaused {
					linkPauseReason = pauseReason
				}
			}
			if edited {
				res.PRBodiesEdited++
				res.Writes++
			}
			if commented {
				res.Comments++
			}
		}
		add, remove := stagelabels.Plan(in.Labels, want)
		if len(add)+len(remove) == 0 {
			// Stage already right; a retired park label left beside 045
			// still has to come off (hivecommons/hive#12683).
			if n := removeLegacyDecisionLabels(ctx, client, in, in.Labels, logger); n > 0 {
				res.LegacyDecisionMigrated += n
				legacyCarriers[in.Repo]--
			}
			continue
		}
		if repoKey := strings.ToLower(owner + "/" + name); client.stageArchived.has(repoKey) || client.stageLabelForbidden.has(repoKey) {
			continue
		}
		if err := client.ensureStageLabelFamily(ctx, in.Repo); err != nil {
			if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
				return res
			}
			if logger != nil {
				if client.stageArchived.has(strings.ToLower(owner + "/" + name)) {
					logger.Warn("issue stage labels: repository is archived and read-only, skipping it until restart; remove it from the configured repos", "repo", in.Repo, "error", err)
				} else if client.stageLabelForbidden.has(strings.ToLower(owner + "/" + name)) {
					logger.Warn("issue stage labels: GitHub App cannot write labels in this repository, skipping it until restart; grant the App Issues write access or remove the repo from the configured repos", "repo", in.Repo, "error", err)
				} else {
					logger.Warn("issue stage labels: provisioning failed", "repo", in.Repo, "error", err)
				}
			}
			continue
		}
		facts := issueFactsFrom(in, prStage)
		facts.Ref.Owner, facts.Ref.Repo = owner, name
		facts.ObservedAt = now
		facts.Issue.Stalled = want.Stalled
		facts.Issue.TriageClearYielded = triageYielded
		facts.Issue.StaleOpenPRLabel = staleOpenPR
		pending = append(pending, issueStagePending{in: in, key: key, want: want, tr: tr, covered: covered, reason: reason, facts: facts})
	}
	// The write: one ReconcileBatch for the pass. The reconciler re-reads
	// each issue before writing so a stage a claim hook placed since the
	// list payload was fetched is replaced, not joined
	// (hivecommons/hive#12512), heals duplicates, and IssueItem clamps the
	// stage to the issue stages (hivecommons/hive#12451). The one stage it
	// does not replace is a stage/045-needs-decision placed since the
	// payload was fetched: that park is kept and the write is dropped
	// (Outcome.ParkKept, hivecommons/hive#26577).
	facts := make([]stageengine.Facts, 0, len(pending))
	for _, p := range pending {
		facts = append(facts, p.facts)
	}
	var transitions []stageengine.Transition
	if len(facts) > 0 {
		transitions, batchErr = reconciler.ReconcileBatch(ctx, facts)
	}
	for i, p := range pending {
		// ReconcileBatch stops on cancellation and returns only attempted
		// items. Never invent write failures for its unattempted tail.
		if i >= len(transitions) {
			break
		}
		in, key, want, tr, covered, reason := p.in, p.key, p.want, p.tr, p.covered, p.reason
		out, err := transitions[i].Outcome, transitions[i].Err
		interrupted := errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
		// A live-context request timeout still needs one visible diagnostic;
		// stopping the batch below prevents per-item warning fan-out.
		if err != nil && (!interrupted || ctx.Err() == nil) && logger != nil {
			logger.Warn("issue stage labels: write failed", "repo", in.Repo, "issue", in.Number, "stage", want.Stage.String(), "error", err)
		}
		res.Writes += len(out.Removed)
		if len(out.Added) > 0 {
			res.Writes++
		}
		if out.Healed {
			res.Healed++
		}
		// A write that gave a stageless issue its first stage label is the
		// backfill the operator can watch drain: one count and one log line
		// per issue, naming what the pass corrected and why. Held, blocked,
		// tracker and sidelined issues land on 005-excluded; an unstaged
		// actionable or discussion issue lands on 010/018 as it always did.
		if err == nil && len(out.Added) > 0 && len(stagelabels.StageLabels(in.Labels)) == 0 {
			res.StageBackfilled++
			if logger != nil {
				logger.Info("issue stage labels: backfilled a stage onto an issue the pass had left stageless",
					"repo", in.Repo, "issue", in.Number, "stage", want.Stage.String(), "reason", reason)
			}
		}
		if out.Stage == stagelabels.IssueNeedsDecision && slices.Contains(out.Removed, legacyIssueNeedsDecisionStageLabel) {
			res.NeedsDecisionRestaged++
		}
		// Keep partial write counts, but stop on pacer fail-fast as well as
		// actual sweep expiry; follow-up writes need the same budget.
		if interrupted {
			return res
		}
		if ctx.Err() != nil {
			continue
		}
		if err == nil && out.Stage == stagelabels.IssueNeedsDecision {
			// 045 is on the issue (written or confirmed); the retired park
			// label that used to carry the meaning can go.
			if n := removeLegacyDecisionLabels(ctx, client, in, append(append([]string(nil), in.Labels...), out.Added...), logger); n > 0 {
				res.LegacyDecisionMigrated += n
				legacyCarriers[in.Repo]--
			}
		}
		if err == nil && out.Changed() {
			// This pass owns the item's stage for the rest of the cycle: an
			// out-of-cycle fact derived from the snapshot we just overtook
			// must not write it back (stage_revision.go, #25097).
			client.noteStageRevision(client.IssueStageRef(in.Repo, in.Number), out.Stage, now)
		}
		if logger != nil && (out.Changed() || err != nil) {
			logger.Info("issue stage labels reconciled", "repo", in.Repo, "issue", in.Number, "stage", out.Stage.String(), "added", out.Added, "removed", out.Removed, "healed", out.Healed, "clamped", out.Clamped, "wanted", out.Wanted.String(), "reason", reason, "bucket", in.Bucket)
		}
		if logger != nil && err == nil && out.ParkKept {
			// The issue was parked on a person after this pass read it:
			// nothing was written, and the next pass derives from the park
			// label (hivecommons/hive#26577).
			logger.Info("issue stage labels: kept a decision park placed after this pass read the issue", "repo", in.Repo, "issue", in.Number, "stage", out.Stage.String(), "wanted", out.Wanted.String(), "reason", reason, "bucket", in.Bucket)
		}
		// A regression between the issue's OWN stages (a claim or kick that
		// lapsed without a PR) is the hive's failure and gets the one-line
		// note; a covering PR's own falls are narrated on the PR.
		if tr.Regressed && !covered && tr.Prev.Before(stagelabels.CoveredByPR) {
			if rec, ok := store.Get(key); ok && !rec.RegressionCommented {
				note := stagelabels.RegressionComment(tr.Prev, tr.Next, reason)
				if _, err := client.PostIssueNote(ctx, in.Repo, in.Number, prstatus.KeyStageRegressed, note, func(ctx context.Context) error {
					return client.CreateIssueComment(ctx, in.Repo, in.Number, note)
				}); err != nil {
					if logger != nil {
						logger.Warn("issue stage labels: regression comment failed", "repo", in.Repo, "issue", in.Number, "error", err)
					}
				} else {
					store.MarkRegressionCommented(key)
					res.Comments++
				}
			}
		}
	}
	if ctx.Err() != nil {
		return res
	}
	for repo := range reposSeen {
		if legacyCarriers[repo] <= 0 {
			res.LegacyDecisionDefinitionsDeleted += client.retireLegacyDecisionLabelDefinitions(ctx, repo, logger)
		}
	}
	return res
}

// staleClaimStageReportMax bounds the once-per-issue reconciler report. Past
// it the ledger is dropped wholesale, like the hive's other bounded caches: a
// re-report after the drop costs one log line.
const staleClaimStageReportMax = 4096

// staleClaimStageReports is the once-per-issue report ledger for
// fallBackStaleClaimStage, so a claim stage that stays stale logs once, not on
// every enumeration cycle.
var staleClaimStageReports = struct {
	mu       sync.Mutex
	reported map[string]bool
}{}

// resetStaleClaimStageReports clears the once-per-issue ledger; tests call it
// so each case starts from "never reported".
func resetStaleClaimStageReports() {
	staleClaimStageReports.mu.Lock()
	defer staleClaimStageReports.mu.Unlock()
	staleClaimStageReports.reported = nil
}

func reportStaleClaimStage(logger *slog.Logger, repo string, number int, claimedBy string) {
	key := strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number)
	staleClaimStageReports.mu.Lock()
	if staleClaimStageReports.reported == nil || len(staleClaimStageReports.reported) >= staleClaimStageReportMax {
		staleClaimStageReports.reported = map[string]bool{}
	}
	first := !staleClaimStageReports.reported[key]
	staleClaimStageReports.reported[key] = true
	staleClaimStageReports.mu.Unlock()
	if !first || logger == nil {
		return
	}
	logger.Info("issue stage labels: claim-derived stage has no live claim in the ledger; re-deriving 010-actionable",
		"repo", repo, "issue", number, "claim_holder", claimedBy)
}

// fallBackStaleClaimStage keeps stage/020-claimed tied to the LIVE claim
// ledger. An issue's claim state is read from the forge (a marker comment or
// an assignee), and the assignee inference runs for a TTL measured from the
// issue's updated_at — which the hive's own stage-label write bumps. An
// issue whose claim had already vanished therefore re-inferred a claim from
// its lingering assignee every time the stage label settled, flipping
// 010 → 020 → 010 about once an hour with no PR and no ledger entry
// (hivecommons/hive#25178, #25179, #25180).
//
// So the claim stage is never honoured on the forge's word alone: when the
// hive has a claim ledger (GET /api/claims), a 020 derivation needs a live
// claim there too, otherwise the item is re-derived 010-actionable in this
// cycle. The fall-back is idempotent — the next cycle derives the same 010
// from the same ledger and plans no write — and it never touches an issue at
// 020 whose claim the ledger does hold. It is skipped entirely when no ledger
// is installed (claims off), where "no live claim" cannot be known.
func (c *Client) fallBackStaleClaimStage(in *IssueStageInput, now time.Time, logger *slog.Logger) bool {
	if c == nil || in == nil || in.ClaimedBy == "" {
		return false
	}
	// Only a plain claim row: a claim carrying PR evidence derives 030 and a
	// PR-covering claim derives 040, both of which the PR lanes own.
	if in.PRStarted || in.Claim != nil {
		return false
	}
	if in.Bucket != "" && in.Bucket != workBucketClaimed {
		return false
	}
	live, installed := c.HasLiveIssueClaim(in.Repo, in.Number, now)
	if !installed || live {
		return false
	}
	claimedBy := in.ClaimedBy
	in.Bucket = ""
	in.ClaimedBy = ""
	in.ClaimKind = ""
	in.PRStarted = false
	reportStaleClaimStage(logger, in.Repo, in.Number, claimedBy)
	return true
}

// noteIssueCoveringPR mirrors stageengine's covering-PR note for the
// sweep's own Observe (which runs whether or not a label write follows):
// the ledger's claiming PR while the issue is at 040, nothing otherwise.
func noteIssueCoveringPR(client *Client, store *stagelabels.Store, key string, in IssueStageInput, stage stagelabels.Stage) {
	// A 040 that rests on the tracker's items names no single covering PR,
	// and the merged claim's PR must not be remembered as one.
	if stage != stagelabels.CoveredByPR || in.RemainderCovered {
		store.SetCoveringPR(key, "")
		return
	}
	if in.Claim == nil || in.Claim.PRNumber <= 0 {
		return
	}
	prRepo := in.Claim.PRRepo
	if prRepo == "" {
		prRepo = in.Repo
	}
	owner, name := client.splitRepo(prRepo)
	store.SetCoveringPR(key, stagelabels.Key(owner+"/"+name, in.Claim.PRNumber))
}

// withLedgerCover gives a row the claim ledger's open covering PR, so the
// issue derives 040 under it exactly as the claim-ledger backfill
// (BackfillCoveredByLedger) and the out-of-cycle facts (enrichCoveringPR) do.
// Every row the sweep sees without a claim of its own is asked, for each
// bucket a cover settles (coverSettlesBucket): the duplicate-PR guard only
// annotates the issues on its actionable list, so a row that reaches the
// sweep any other way — the reporter-trust gate lists an issue before the
// guard buckets it claimed_by_pr, and a work-detail row is rebuilt from the
// bucket alone — carried no claim and fell back to its bucket's stage. That
// is how an issue stayed at 015 (a flip on every pass with the backfill's
// 040) and, worse, at stage/010-actionable while the scanner lane refused the
// same issue under open_pr_claim: the board advertised work no scanner could
// take (hivecommons/pluk#601, #611).
//
// The predicate is the lane's own (IssueClaim.OpenPRClaim), not the narrower
// CoversOpenIssue: admission refuses a hive-authored non-closing reference
// claim the agent-side duplicate guard deliberately keeps visible, so the
// stage must read the reference as a cover too (040 with the partial reason).
// A never-merge claim is attached the same way and the engine refuses it as
// a cover (hivecommons/hive#25907): the issue derives its unclaimed stage
// with the PR named in the reason, so the row stays workable.
// A row that already carries a claim is left alone — that claim's decision
// (a red+stale release, a reopen) is the guard's answer for this cycle — and
// a row in any other bucket keeps it (coverSettlesBucket). The row's bucket
// is not overwritten here: the gate still keeps the issue off every agent
// queue, and the sweep's PR-link safeguard skips it, so the cover adds no
// hive write beyond the stage label.
func (c *Client) withLedgerCover(in IssueStageInput) IssueStageInput {
	if c == nil || in.Claim != nil || !coverSettlesBucket(in.Bucket) {
		return in
	}
	claim, ok := c.ledgerClaim(c.IssueStageRef(in.Repo, in.Number))
	if !ok || !claim.OpenPRClaim() {
		return in
	}
	// The ledger may hold the PR's repo by its short name; qualify it with
	// the hive's org so the stage facts and the covering-PR note name the
	// same owner/repo#N (a bare "widgets" would read as owner "widgets").
	if pr := strings.TrimSpace(claim.PRRepo); pr != "" && !strings.Contains(pr, "/") {
		owner, name := c.splitRepo(pr)
		claim.PRRepo = owner + "/" + name
	}
	in.Claim = claimContext(claim, ClaimDecisionCoveredByOpenPR)
	return in
}

const mergedPRPartialStageMarker = "<!-- hive:issue-stage-merged-partial"

// mergedPRClosedStageMarker prefixes the one comment the issue-stage lane
// posts before closing an issue whose merged Hive PR was the full fix. The
// lane checks for it before commenting again, so a close that fails after the
// comment landed is retried without a second comment.
const mergedPRClosedStageMarker = "<!-- hive:closed-by-merged-pr"

// mergedPRClosedStageMarkerFor is the full marker for pr.
func mergedPRClosedStageMarkerFor(pr int) string {
	return fmt.Sprintf("%s pr=%d -->", mergedPRClosedStageMarker, pr)
}

func handleMergedPRIssueStage(ctx context.Context, client *Client, in IssueStageInput, logger *slog.Logger) (closed, commented bool) {
	if client == nil || client.client == nil || in.Claim == nil || !in.Claim.MergedPR || in.Claim.PRNumber <= 0 {
		return false, false
	}
	if in.Claim.ExternalAuthor {
		return false, false
	}
	if in.Claim.Reference {
		if in.RemainderCovered {
			// The merged Refs PR delivered every item this tracker lists:
			// the issue rests at 040 (hivecommons/hive#22571), so the note
			// below would say it is going back to the actionable lane when
			// it is not.
			return false, false
		}
		if !issueHasLabel(in.Labels, stagelabels.PRInProgress.Label()) && !issueHasLabel(in.Labels, stagelabels.CoveredByPR.Label()) {
			return false, false
		}
		marker := fmt.Sprintf("%s pr=%d -->", mergedPRPartialStageMarker, in.Claim.PRNumber)
		if ok, err := client.IssueCommentsContain(ctx, in.Repo, in.Number, marker); err == nil && ok {
			return false, false
		} else if err != nil && logger != nil {
			logger.Warn("issue stage labels: could not check merged partial PR stage comment; posting a fresh note", "repo", in.Repo, "issue", in.Number, "pr", in.Claim.PRNumber, "error", err)
		}
		url := strings.TrimSpace(in.Claim.PRURL)
		if url == "" {
			url = fmt.Sprintf("#%d", in.Claim.PRNumber)
		}
		body := fmt.Sprintf("%s\nPR #%d has merged: %s\n\nHive is moving this issue back to the actionable lane because the PR used a non-closing reference (`Refs` / `Part of`) and therefore landed partial work without closing the issue.", marker, in.Claim.PRNumber, url)
		if _, err := client.PostIssueNote(ctx, in.Repo, in.Number, prstatus.KeyIssuePartial(in.Claim.PRNumber), body, func(ctx context.Context) error {
			return client.CreateIssueComment(ctx, in.Repo, in.Number, body)
		}); err != nil {
			if logger != nil {
				logger.Warn("issue stage labels: merged partial PR comment failed", "repo", in.Repo, "issue", in.Number, "pr", in.Claim.PRNumber, "error", err)
			}
			return false, false
		}
		return false, true
	}
	if !in.Claim.Closing {
		return false, false
	}
	// A parent with an open sub-issue, or an issue with unticked task-list
	// boxes, is not fixed by the PR that merged: no "Fixed by" note and no close.
	if mergedPRIssueStageHeldForOpenChildren(client, in, logger) || mergedPRIssueStageHeldForUntickedBoxes(client, in, logger) {
		return false, false
	}
	marker := mergedPRClosedStageMarkerFor(in.Claim.PRNumber)
	// Close-on-merge's own "Fixed by #N" (CloseOnMergeMarker) counts as the
	// closing comment too: one per issue, never both (hivecommons/hive#15727
	// vs #15843).
	alreadyCommented, err := client.issueCommentsContainAny(ctx, in.Repo, in.Number, marker, CloseOnMergeMarker)
	if err != nil && logger != nil {
		logger.Warn("issue stage labels: could not check merged full-fix PR close comment; posting a fresh note", "repo", in.Repo, "issue", in.Number, "pr", in.Claim.PRNumber, "error", err)
	}
	if alreadyCommented {
		client.noteCommentSuppressed()
	} else {
		body := fmt.Sprintf("%s\nFixed by #%d (merged). Closing because Hive's PR claim metadata says this PR was the full fix.", marker, in.Claim.PRNumber)
		if strings.TrimSpace(in.Claim.PRURL) != "" {
			body = fmt.Sprintf("%s\nFixed by #%d (%s, merged). Closing because Hive's PR claim metadata says this PR was the full fix.", marker, in.Claim.PRNumber, in.Claim.PRURL)
		}
		if _, err := client.PostIssueNote(ctx, in.Repo, in.Number, prstatus.KeyIssueClose, body, func(ctx context.Context) error {
			return client.CreateIssueComment(ctx, in.Repo, in.Number, body)
		}); err != nil {
			if logger != nil {
				logger.Warn("issue stage labels: merged full-fix PR close comment failed", "repo", in.Repo, "issue", in.Number, "pr", in.Claim.PRNumber, "error", err)
			}
			return false, false
		}
		commented = true
	}
	if err := client.CloseIssue(ctx, in.Repo, in.Number, IssueCloseOptions{OverrideReason: fmt.Sprintf("merged Hive-authored PR #%d is the full fix", in.Claim.PRNumber), SuppressOverrideComment: true, StateReason: IssueStateReasonCompleted}); err != nil {
		if errors.Is(err, ErrItemNotOpen) {
			// The confirming re-read found the issue already closed — most
			// often GitHub's own closing keyword beat this sweep to it. The
			// close this lane wanted has happened; report it as done so the
			// sweep stops retrying and warning every pass
			// (hivecommons/hive#19369).
			if logger != nil {
				logger.Debug("issue stage labels: merged full-fix PR issue already closed", "repo", in.Repo, "issue", in.Number, "pr", in.Claim.PRNumber)
			}
			return true, commented
		}
		if errors.Is(err, ErrSnapshotStaleForDecision) {
			// The guard deferred the close because this repo's share of the
			// sweep's snapshot is last-good data served after a GitHub
			// refusal: refusing to act on it is the guard working as
			// designed, not a fault, and the stale repo is already logged at
			// WARN once per pass where it is produced. Repeating it here at
			// WARN on every pass the snapshot stayed stale filed this as an
			// unclassified_error_repeated self-report (hivecommons/hive#24062).
			// The next sweep retries once the snapshot is fresh.
			if logger != nil {
				logger.Debug("issue stage labels: merged full-fix PR issue close deferred (stale snapshot)", "repo", in.Repo, "issue", in.Number, "pr", in.Claim.PRNumber, "error", err)
			}
			return false, commented
		}
		if logger != nil {
			logger.Warn("issue stage labels: merged full-fix PR issue close failed", "repo", in.Repo, "issue", in.Number, "pr", in.Claim.PRNumber, "error", err)
		}
		return false, commented
	}
	return true, commented
}

func ensureIssueStagePRLink(ctx context.Context, client *Client, in IssueStageInput, store *stagelabels.Store, key string, logger *slog.Logger) (edited, commented, paused bool, pauseReason string) {
	if client == nil || client.client == nil || in.Claim == nil || in.Claim.PRNumber <= 0 {
		return false, false, false, ""
	}
	// Older tests and payloads may carry only a PR number. Real claim rows
	// include URL/repo/grade metadata; require at least one such field before
	// spending a PR lookup.
	if in.Claim.PRURL == "" && in.Claim.PRRepo == "" && in.Claim.PRAuthor == "" && !in.Claim.Closing && !in.Claim.Reference {
		return false, false, false, ""
	}
	claim := in.Claim
	if claim.Reference && (in.DelegatesWork || in.Children != nil && in.Children.Open() > 0 || issueHasLabel(in.Labels, PartiallyAddressedLabel)) {
		// Coverage is display-only for a delegating tracker (#13747).
		// Keep its non-closing scope, without mutating the shared claim.
		copy := *claim
		copy.KeepReference = true
		claim = &copy
	}
	link, err := client.EnsureIssueStagePRLink(ctx, in.Repo, in.Number, claim)
	if err != nil {
		if isSearchRateLimit(err) {
			// The client short-circuits locally while limited; every
			// further pair would fail identically. Stop for this sweep.
			return false, false, true, "GitHub search rate limit"
		}
		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) {
			// DNS failure affects all GitHub lookups, not just this pair.
			return false, false, true, "DNS lookup failure"
		}
		if logger != nil {
			logger.Warn("issue stage labels: PR issue-link safeguard failed", "repo", in.Repo, "issue", in.Number, "pr", in.Claim.PRNumber, "error", err)
		}
		return false, false, false, ""
	}
	if link.EditedBody {
		if logger != nil {
			logger.Info("issue stage labels: appended closing keyword to Hive-authored PR body for GitHub issue link", "repo", in.Repo, "issue", in.Number, "pr", in.Claim.PRNumber, "base", link.Base)
		}
		return true, false, false, ""
	}
	if strings.TrimSpace(link.StageComment) == "" {
		return false, false, false, ""
	}
	rec, ok := store.Get(key)
	if !ok || rec.EntryCommented {
		return false, false, false, ""
	}
	if _, err := client.PostInformationalIssueNote(ctx, in.Repo, in.Number, prstatus.KeyIssuePRLink, link.StageComment, func(ctx context.Context) error {
		return client.CreateIssueComment(ctx, in.Repo, in.Number, link.StageComment)
	}); err != nil {
		owner, name := client.splitRepo(in.Repo)
		if client.noteArchivedWrite(strings.ToLower(owner+"/"+name), err) {
			if logger != nil {
				logger.Debug("issue stage labels: repository is archived and read-only, skipping PR link stage comment", "repo", in.Repo, "issue", in.Number)
			}
			return false, false, false, ""
		}
		if logger != nil {
			logger.Warn("issue stage labels: PR link stage comment failed", "repo", in.Repo, "issue", in.Number, "pr", in.Claim.PRNumber, "error", err)
		}
		return false, false, false, ""
	}
	store.MarkEntryCommented(key, "")
	return false, true, false, ""
}

// ensureStageLabelFamily provisions (or recolours) the stage/author label
// family in a repo once per process: one list call, then one create or
// patch per label that is missing or whose colour drifted.
func (c *Client) ensureStageLabelFamily(ctx context.Context, repo string) error {
	if c == nil || c.client == nil {
		return ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	key := strings.ToLower(owner + "/" + name)
	if c.stageFamily.has(key) {
		return nil
	}
	existing := map[string]*gh.Label{}
	opts := &gh.ListOptions{PerPage: 100}
	for {
		labels, resp, err := c.client.Issues.ListLabels(ctx, owner, name, opts)
		if err != nil {
			return err
		}
		for _, l := range labels {
			if l != nil {
				existing[strings.ToLower(l.GetName())] = l
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	for _, def := range stagelabels.AllLabelDefs() {
		cur, ok := existing[strings.ToLower(def.Name)]
		switch {
		case !ok:
			_, _, err := c.client.Issues.CreateLabel(ctx, owner, name, &gh.Label{Name: gh.Ptr(def.Name), Color: gh.Ptr(def.Color), Description: gh.Ptr(clampLabelDescription(def.Description))})
			if err != nil && !githubStatusError(err, http.StatusUnprocessableEntity) {
				c.noteArchivedLabelRefusal(key, err)
				return err
			}
		case !strings.EqualFold(cur.GetColor(), def.Color):
			if _, _, err := c.client.Issues.EditLabel(ctx, owner, name, cur.GetName(), &gh.Label{Name: gh.Ptr(def.Name), Color: gh.Ptr(def.Color), Description: gh.Ptr(clampLabelDescription(def.Description))}); err != nil {
				c.noteArchivedLabelRefusal(key, err)
				return err
			}
		}
	}
	c.stageFamily.mark(key)
	c.coveredByPRLabel.mark(key)
	return nil
}

// noteArchivedLabelRefusal memoises the repo when GitHub refused a label
// create or edit because the repository is archived and read-only
// (hivecommons/hive#14026), so later sweeps skip it instead of retrying.
func (c *Client) noteArchivedLabelRefusal(key string, err error) {
	if c.noteArchivedWrite(key, err) {
		return
	}
	if githubStatusError(err, http.StatusForbidden) && strings.Contains(strings.ToLower(err.Error()), "resource not accessible by integration") {
		c.stageLabelForbidden.mark(key)
	}
}

// noteArchivedWrite memoises the repo when err is GitHub's 403 refusal of a
// write to an archived, read-only repository and reports whether it was one
// (hivecommons/hive#14177, #14213).
func (c *Client) noteArchivedWrite(key string, err error) bool {
	var refusal *gh.ErrorResponse
	if errors.As(err, &refusal) && refusal.Response != nil && refusal.Response.StatusCode == http.StatusForbidden &&
		strings.Contains(strings.ToLower(refusal.Message), "repository was archived") {
		c.stageArchived.mark(key)
		return true
	}
	return false
}
