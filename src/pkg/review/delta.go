package review

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Delta re-review (hivecommons/hive: reviewer-cost analysis, Oct 13-27 2026).
//
// A re-review is a review of a PR the hive has already judged at an earlier
// head SHA. Across three hosted hives re-reviews were 28% of attributed
// reviewer spend, and 53% on the busiest one, because each one re-read the
// whole PR: the diff against the base, the touched files, their callers.
// Almost all of that was already read and judged at the previous head. The
// delta mode hands the reviewer its previous verdict and asks it to read the
// diff between the two heads instead, re-checking what it flagged before;
// a delta that is empty (a force-push with the same tree) skips the model
// call and re-stamps the previous verdict onto the new head, and so does a
// trivial delta under a previous approve. A changes_requested or
// requires_human is never carried across a real change: the change is often
// the author's fix, and a fix lives in whatever file it needs to, not only
// in the file a finding was anchored on.

// DefaultDeltaTrivialLines and DefaultDeltaMaxAge mirror the config defaults
// (config.DefaultReviewDeltaTrivialLines, config.DefaultReviewDeltaMaxAge) for
// callers that build DispatchOptions without a config.
const (
	DefaultDeltaTrivialLines = 20
	DefaultDeltaMaxAge       = 72 * time.Hour
)

// DeltaFile is one file in the compare between the reviewed head and the
// current head.
type DeltaFile struct {
	Path      string `json:"path"`
	Additions int    `json:"additions,omitempty"`
	Deletions int    `json:"deletions,omitempty"`
	// PreviousPath is the file's path before the delta for a rename or a
	// copy, "" otherwise. A rename is a change to BOTH paths: a .go file
	// renamed into docs/ still changed Go code, so the docs-only proof has
	// to read the old path too.
	PreviousPath string `json:"previous_path,omitempty"`
}

// DeltaDiff is the compare between a PR's previously reviewed head and its
// current head, fetched by the caller (pkg/github ReviewDeltaDiff) for a PR
// the planner may delta-review. The planner never calls GitHub itself.
type DeltaDiff struct {
	// PreviousHead is the base of the compare: the head the prior verdict
	// stands against. It must match the prior aggregate the planner found,
	// or the diff is ignored.
	PreviousHead string
	// Known is true when the compare succeeded and the file list is
	// complete. Unknown means no trivial skip: the reviewer still gets the
	// delta instruction, since that needs no file list.
	Known bool
	Files []DeltaFile
	// BaseSync is true when every commit on the first-parent path from the
	// new head back to the reviewed head is a merge of
	// the base branch into the PR that GitHub made for the hive App
	// (update-branch for review.contributor_prs.base_sync,
	// auto_merge.require_current_base and the hold guard's mergeability upkeep;
	// the merges API for merge-forward), proven by pkg/github ReviewDeltaDiff
	// from the compare's commits (projectbluefin/fsdk-containers#482). When it is true
	// PRFiles and BaseFiles are complete lists; when it is false both are nil.
	BaseSync bool
	// PRFiles are the PR's own changed paths at the current head (the base
	// branch's merge base with the head, three-dot, like the PR's Files tab).
	PRFiles []string
	// BaseFiles are the paths the base branch changed between the reviewed
	// head's merge base and the base commit the sync merged in.
	BaseFiles []string
	// MergeOwnFilesKnown is set when the compare is not a proven base-sync
	// (BaseSync false) but holds a merge commit, whoever pushed it (a person,
	// an agent or a relay merging the base), and the PR's own changed paths
	// were read into MergeOwnFiles: three-dot from the base, like the PR's
	// Files tab (hivecommons/hive#25781, hivecommons/hive#28244). It only
	// scopes the delta prompt (scopeDeltaMergedBaseContent); it never carries
	// a verdict.
	MergeOwnFilesKnown bool
	MergeOwnFiles      []string
	// MergeDroppedFiles are the paths in the PR's diff at the previous head
	// that are not in it now, set with MergeOwnFiles. They stay in review
	// scope.
	MergeDroppedFiles []string
	// SamePRPatch is set when the PR's own three-dot diff against its base is
	// identical at the reviewed head and the current head (same paths, same
	// status, same hunks modulo moved line numbers) while the base moved
	// underneath: a rebase, or a re-push, that leaves the effective change
	// unchanged. BaseDeltaFiles names the paths the base changed between the
	// two merge-bases; the value is only set when none of them is a dependency,
	// Docker, deploy or CI path (SamePRPatch is false otherwise). This is the
	// diff-based carry of hivecommons/hive#25873: a verdict on that change
	// answers the new head, whatever commit topology moved it there.
	SamePRPatch bool
	// BaseDeltaFiles are the base's own changed paths between the reviewed
	// head's merge-base and the current head's, recorded with SamePRPatch so
	// the carry note can say what moved under the PR.
	BaseDeltaFiles []string
}

// ChangedLines is the delta size the trivial threshold is judged against.
func (d DeltaDiff) ChangedLines() int {
	n := 0
	for _, f := range d.Files {
		n += f.Additions + f.Deletions
	}
	return n
}

// Identical reports an empty known delta: the new head's tree matches the
// reviewed head's (a rebase or an amended message).
func (d DeltaDiff) Identical() bool {
	return d.Known && len(d.Files) == 0
}

// BaseSyncOnly reports a known base-sync delta that brought in nothing but
// the base's own changes, none of them in a file the PR changes:
//
//   - the delta's files are exactly the files the base changed (BaseFiles), so
//     no base change was dropped and nothing beyond the base was added; and
//   - no delta file is one of the PR's own files (PRFiles), so each delta file
//     now holds the base's content, and no PR file moved.
//
// Together these mean every file at the new head is either byte-for-byte the
// reviewed head's or the base's, which is what a clean merge of a base that
// touched none of the PR's files produces. GitHub's update-branch and merges
// API refuse a conflicting merge, so a hive base-sync never carries a conflict
// resolution, and a merge whose result differs from that (a hand-resolved or
// fabricated tree) fails one of the two checks unless all it did was take
// the base's version of a file both sides changed: the same result as a PR
// whose change already landed on the base, which is base code, reviewed and
// merged there.
func (d DeltaDiff) BaseSyncOnly() bool {
	if !d.Known || !d.BaseSync || len(d.Files) == 0 {
		return false
	}
	delta := map[string]bool{}
	for _, f := range d.Files {
		delta[strings.TrimSpace(f.Path)] = true
	}
	base := map[string]bool{}
	for _, p := range d.BaseFiles {
		base[strings.TrimSpace(p)] = true
	}
	if len(base) != len(delta) {
		return false
	}
	for p := range delta {
		if !base[p] {
			return false
		}
	}
	for _, p := range d.PRFiles {
		if delta[strings.TrimSpace(p)] {
			return false
		}
	}
	return true
}

// DeltaContext is what a delta re-review kick carries about the previous
// verdict. It goes into the prompt, so it holds only what the planner wrote
// or the reviewer itself reported before: never the PR author's text.
type DeltaContext struct {
	PreviousHead       string
	PreviousVerdict    Verdict
	PreviousRecordedAt time.Time
	// PreviousPerspectives is the per-perspective verdict at the previous
	// head, so a reviewer covering several perspectives knows which ones
	// withheld approval.
	PreviousPerspectives map[Perspective]Verdict
	// PreviousFindings are the findings recorded at the previous head, which
	// the reviewer must re-check at the new head.
	PreviousFindings []PerspectiveFinding
	// Files are the paths the delta touches when the compare is known;
	// empty when it is not, and the reviewer reads the diff itself.
	Files []string
	// ChangedLines is the known delta size, 0 when unknown.
	ChangedLines int
	DiffKnown    bool
	// BaseSync is set when the planner carries an approve across a hive
	// base-sync (DeltaDiff.BaseSyncOnly) rather than a trivial delta.
	BaseSync bool
	// BaseDiffEmpty is set when the PR itself has no diff against its base
	// (hivecommons/hive#15499); the delta is trivial whatever the compare
	// from the previous head shows.
	BaseDiffEmpty bool `json:"base_diff_empty,omitempty"`
	// DocsOnly is set when the known delta touches documentation and
	// changelog files only: the prompt points the reviewer at the
	// perspectives such a change can move (DeltaDocsOnlyFocusPerspectives).
	DocsOnly bool `json:"docs_only,omitempty"`
	// Carried are the perspectives a scoped delta carry keeps from the
	// previous head (deltaModeScopedCarry) instead of reviewing again: the
	// delta provably touches nothing they judge. The others are reviewed.
	Carried []Perspective `json:"carried,omitempty"`
	// BaseMerge lists the paths the base branch changed when the compare
	// from the previous head holds the hive's own merge of the base
	// (DeltaDiff.BaseSync) at a head the planner did not re-stamp. A delta
	// review keeps those paths out of Files: they are the base's changes,
	// reviewed and merged there, not this PR's, and reading them as the
	// PR's change parks a PR for its owner over a commit the hive pushed
	// (hivecommons/hive#23185).
	BaseMerge []string `json:"base_merge,omitempty"`
	// BaseContent lists delta files that are in the PR's own diff against its
	// base neither now nor at the previous head (DeltaDiff.MergeOwnFiles,
	// MergeDroppedFiles): at the new head they hold the base's content,
	// brought in by a merge that is not a proven base-sync. They are
	// kept out of Files and named in the prompt as the base's
	// (hivecommons/hive#25781).
	BaseContent []string `json:"base_content,omitempty"`
	// DroppedFiles lists delta files kept in Files although the PR's diff no
	// longer holds them (DeltaDiff.MergeDroppedFiles), set with BaseContent
	// so the prompt can name them.
	DroppedFiles []string `json:"dropped_files,omitempty"`
	// SamePatch is set when the head was re-stamped because its three-dot
	// diff against the base is identical to the reviewed head's
	// (DeltaDiff.SamePRPatch): a rebase or re-push that moved the head without
	// changing the PR's effective change. No reviewer read the new head.
	SamePatch bool `json:"same_patch,omitempty"`
	// BaseDelta lists the base's own changed paths that moved under the PR
	// while its diff stayed identical (DeltaDiff.BaseDeltaFiles).
	BaseDelta []string `json:"base_delta,omitempty"`
}

// DeltaDocsOnlyFocusPerspectives are the perspectives a docs-only delta can
// change: whether the docs are current, and whether the PR still does what
// it says. The others re-check only that the delta touches no code, so a
// docs-only answer to review feedback costs one short delta read, not a
// fresh review of the PR.
var DeltaDocsOnlyFocusPerspectives = []Perspective{PerspectiveDocsCurrency, PerspectiveIntentAlignment}

// DeltaCodeCarryPerspectives are the perspectives a docs-only delta provably
// cannot move: they judge the PR's code, and the known compare shows the delta
// touches no code at all. Their previous verdict stands on the new head, while
// the perspectives a docs change can move (DeltaDocsOnlyFocusPerspectives) are
// reviewed. Nothing else is carried: an opt-in perspective (plan_match,
// final_review) or one this hive names itself makes the head a full review.
var DeltaCodeCarryPerspectives = []Perspective{PerspectiveCorrectness, PerspectiveSecurity, PerspectiveStyle}

// deltaScopedCarry reports whether a known docs-only delta may be reviewed
// for only DeltaDocsOnlyFocusPerspectives, with DeltaCodeCarryPerspectives
// carried from prior. Every condition is a proof obligation:
//
//   - prior is a merge-eligible approve, so each carried perspective approved
//     the whole PR at the previous head (an approve is only recorded with full
//     required coverage);
//   - the compare is known and every file it lists is documentation, a
//     changelog fragment or a docs directory (deltaDocsOnly), so no carried
//     perspective's subject (code, its security and its style) changed;
//   - no delta file holds a finding a carried perspective raised, since a
//     change in a file that was flagged has to be read again even when the
//     file looks like a doc;
//   - the perspective set is exactly a subset of the two carry groups, and
//     every code perspective is in it, so a hive with plan_match, final_review
//     or a perspective of its own is never scoped: the mapping from those to
//     the delta is not established, and the fallback is a full review.
//
// Otherwise the caller reviews in full. The returned carried list is empty
// when the head cannot be scoped.
func deltaScopedCarry(prior Aggregate, diff DeltaDiff, ctx DeltaContext, opts DispatchOptions) []Perspective {
	if prior.Verdict != VerdictApprove || !prior.MergeEligible || !ctx.DiffKnown || !ctx.DocsOnly {
		return nil
	}
	carrySet := map[Perspective]bool{}
	for _, p := range DeltaCodeCarryPerspectives {
		carrySet[p] = true
	}
	focusSet := map[Perspective]bool{}
	for _, p := range DeltaDocsOnlyFocusPerspectives {
		focusSet[p] = true
	}
	covered := map[Perspective]bool{}
	focusCovered := map[Perspective]bool{}
	for _, p := range opts.Perspectives.List() {
		switch {
		case carrySet[p]:
			covered[p] = true
		case focusSet[p]:
			focusCovered[p] = true
		default:
			// A perspective outside both groups: its reading of a docs
			// delta is not established, so review the head in full.
			return nil
		}
	}
	// Both focus perspectives must be reviewed: a set that carries the code
	// perspectives but not the ones a docs change moves would settle a docs
	// delta nobody read. A hive that selects only one of them reviews the
	// head in full.
	for _, p := range DeltaDocsOnlyFocusPerspectives {
		if !focusCovered[p] {
			return nil
		}
	}
	var carried []Perspective
	for _, p := range DeltaCodeCarryPerspectives {
		if !covered[p] {
			// The hive does not review this perspective at all: nothing to
			// carry.
			continue
		}
		if prior.Perspectives[p] != VerdictApprove {
			return nil
		}
		carried = append(carried, p)
	}
	if len(carried) == 0 {
		return nil
	}
	flagged := map[string]bool{}
	for _, f := range prior.Findings {
		if p := strings.TrimSpace(f.Finding.File); p != "" {
			flagged[p] = true
		}
	}
	for _, f := range diff.Files {
		if flagged[strings.TrimSpace(f.Path)] || flagged[strings.TrimSpace(f.PreviousPath)] {
			return nil
		}
	}
	return carried
}

// scopedCarryAggregate is the record a scoped delta carry writes for the new
// head: the carried perspectives' approve verdicts under the new head, the
// focus perspectives still owed, and the delta that says why. It is incomplete
// on purpose: the aggregate becomes approve only once the focus perspectives
// report, and Collect folds the carried verdicts in at that point
// (foldScopedDeltaCarry).
func scopedCarryAggregate(prior Aggregate, pr PullRequest, ctx DeltaContext, carried []Perspective, now time.Time) Aggregate {
	agg := prior
	agg.RequestedChanges = nil
	agg.HeadSHA = pr.HeadSHA
	agg.BodyDigest = pr.BodyDigest
	agg.RecordedAt = now
	agg.ReportReceipts = nil
	agg.Verdict = VerdictIncomplete
	agg.RequiresHuman = false
	agg.DecisionRequested = false
	agg.DecisionQuestion = ""
	agg.DecisionFinding = ""
	// Not merge-eligible while incomplete: the perspectives the delta moved
	// are still owed. The carried aggregate's own eligibility is recorded in
	// Delta so the collect can restore it once they report.
	agg.MergeEligible = false
	agg.Perspectives = map[Perspective]Verdict{}
	for _, p := range carried {
		agg.Perspectives[p] = VerdictApprove
	}
	agg.Owed = append([]Perspective(nil), DeltaDocsOnlyFocusPerspectives...)
	note := fmt.Sprintf("scoped delta carry from %s: the %d file(s) changed are documentation only (%d line(s)), so the code perspectives stand and %s are reviewed",
		shortSHA(ctx.PreviousHead), len(ctx.Files), ctx.ChangedLines, joinPerspectives(DeltaDocsOnlyFocusPerspectives))
	agg.Delta = &DeltaReviewInfo{
		PreviousHead:             ctx.PreviousHead,
		ChangedLines:             ctx.ChangedLines,
		Note:                     note,
		CarriedPerspectives:      append([]Perspective(nil), carried...),
		OwedPerspectives:         append([]Perspective(nil), DeltaDocsOnlyFocusPerspectives...),
		CarriedFromMergeEligible: prior.MergeEligible,
	}
	agg.Reasons = append(append([]string(nil), prior.Reasons...), "delta re-review: "+note)
	return agg
}

// Path signals for a docs-only delta: a documentation extension, wherever the
// file sits, and neither in a directory whose markdown is instruction text or
// repository configuration nor named as an agent-instruction or governance
// file.
var (
	deltaDocsExtensions = []string{".md", ".mdx", ".rst", ".adoc"}
	// deltaNonDocDirs are directories whose .md files are not documentation
	// of the change. src/policies is agent instruction text that the hive
	// deploys and obeys, including the reviewer policy itself, so a change
	// there is security-relevant by definition and can never be called
	// docs-only. .github is repository configuration: issue and PR templates,
	// CODEOWNERS, workflow-adjacent instructions. A change to either has to be
	// reviewed by the code perspectives.
	//
	// knowledge, .knowledge and .claude hold text the hive injects into agent
	// kicks (docs/knowledge and src/docs/knowledge by scope, .knowledge as
	// the bead-synth store) or that an agent CLI loads as its own settings
	// and instructions, so they are instruction text too.
	deltaNonDocDirs = []string{"policies", ".github", "knowledge", ".knowledge", ".claude"}
	// deltaNonDocNames are file names, matched at any depth and in any case,
	// that carry a documentation extension but are agent instructions or
	// governance rather than documentation. AGENTS.md, CLAUDE.md and their
	// peers are injected into every agent kick and override hive defaults
	// for the directory they sit in; SECURITY.md, GOVERNANCE.md, OWNERS.md,
	// MAINTAINERS.md and CODEOWNERS.md are trust surfaces the reviewer policy
	// routes to a human (src/policies/reviewer-queue.md, "Always route, never
	// approve"). A change to any of them must be re-judged by the security
	// perspective, never carried past it.
	deltaNonDocNames = []string{
		"agents.md", "claude.md", "claude.local.md", "gemini.md", "copilot-instructions.md",
		"security.md", "governance.md", "owners.md", "maintainers.md", "codeowners.md",
	}
)

// deltaDocsOnly reports a non-empty file list in which every path is
// documentation or a changelog fragment, and no rename moved a non-document
// into or out of one.
func deltaDocsOnly(files []DeltaFile) bool {
	if len(files) == 0 {
		return false
	}
	for _, f := range files {
		if !deltaDocsPath(f.Path) {
			return false
		}
		// A rename changed both paths: a .go file renamed into docs/ changed
		// Go code, and a doc renamed into src/ is source now.
		if prev := strings.TrimSpace(f.PreviousPath); prev != "" && !deltaDocsPath(prev) {
			return false
		}
	}
	return true
}

func deltaDocsPath(path string) bool {
	p := strings.ToLower(strings.TrimSpace(path))
	if p == "" {
		return false
	}
	segments := strings.Split(p, "/")
	for _, dir := range segments[:len(segments)-1] {
		for _, excluded := range deltaNonDocDirs {
			if dir == excluded {
				return false
			}
		}
	}
	// The extension is what makes a file documentation, whether or not it
	// sits in a docs directory: `docs/readme/render-charts.mjs` and
	// `docs/bootstrap.sh.example` are programs and configuration living in a
	// docs tree, not documentation. Requiring it means a docs directory adds
	// nothing by itself, which is the safe direction.
	base := segments[len(segments)-1]
	for _, name := range deltaNonDocNames {
		if base == name {
			return false
		}
	}
	for _, ext := range deltaDocsExtensions {
		if strings.HasSuffix(base, ext) {
			return true
		}
	}
	return false
}

// DeltaReviewInfo is recorded on an aggregate produced by a delta re-review,
// so the cost dashboard and the verdict reader can tell a delta from a full
// review and find the head it was judged against.
type DeltaReviewInfo struct {
	PreviousHead string `json:"previous_head"`
	// Trivial is true when no model call was made: the previous verdict was
	// re-stamped onto the new head because the delta was empty, the PR has
	// no diff against its base, or (previous approve only) the delta was
	// under review.delta_trivial_lines in files the previous verdict passed.
	// Nothing is published for the new head; the verdict, findings and
	// perspectives are the previous head's.
	Trivial bool `json:"trivial,omitempty"`
	// BaseSync is true when the re-stamp crossed a hive merge of the base
	// into the PR whose changes miss every PR file (projectbluefin/fsdk-containers#482),
	// at any delta size.
	BaseSync bool `json:"base_sync,omitempty"`
	// SamePatch is true when the re-stamp crossed a head move that left the
	// PR's three-dot diff against its base identical (a rebase or a re-push):
	// the verdict answers the same effective change, so it was carried rather
	// than re-earned. No reviewer read the new head (hivecommons/hive#25873).
	SamePatch bool `json:"same_patch,omitempty"`
	// BaseDelta names the base's own changed paths between the two
	// merge-bases for a SamePatch carry, so a reader sees what moved under
	// the PR while its change did not.
	BaseDelta []string `json:"base_delta,omitempty"`
	// CarriedAt is when this verdict was carried onto the head; the
	// aggregate's RecordedAt is the same instant. Named here so a reader of
	// the carry record does not have to infer it. omitzero, not omitempty:
	// omitempty never drops a zero time.Time, so it would write
	// 0001-01-01T00:00:00Z into every record the field does not apply to
	// (the clean-base-merge carry, every ordinary re-stamp).
	CarriedAt time.Time `json:"carried_at,omitzero"`
	// PreviousRecordedAt is when the source verdict was recorded at
	// PreviousHead, so the board and any person can see how old the judgement
	// being carried is. omitzero for the same reason as CarriedAt.
	PreviousRecordedAt time.Time `json:"previous_recorded_at,omitzero"`
	// NotePosted is true when the PR note a SamePatch carry owes
	// (CarriedReviewNotice) was posted on the PR. Recording writes the
	// aggregate before the note is posted, so the flag starts false and is
	// set by a second record only after the post succeeded: a reader (the
	// stage tracker) must never be told a note is on the PR when posting
	// failed.
	NotePosted bool `json:"note_posted,omitempty"`
	// CleanBaseMerge is true when the re-stamp crossed one or more clean
	// merges of the base branch into the PR: the only commits between the two
	// heads are merge commits whose base side is not a PR commit, and the PR's
	// patch against its merge-base is unchanged (patch-id compared, the same
	// test ReviewHoldSince applies to a hold). The verdict was carried, not
	// re-earned; no reviewer read the new head.
	CleanBaseMerge bool   `json:"clean_base_merge,omitempty"`
	ChangedLines   int    `json:"changed_lines,omitempty"`
	Note           string `json:"note,omitempty"`
	// CarriedPerspectives are the perspectives a scoped delta carry kept
	// from the previous head without a session: the delta touched only
	// files those perspectives provably cannot judge (deltaScopedCarry).
	// Every other perspective of the set is reviewed on the new head, so
	// the record says exactly which counts were carried and why. A head
	// with no CarriedPerspectives is an ordinary re-stamp (Trivial) or an
	// ordinary review.
	CarriedPerspectives []Perspective `json:"carried_perspectives,omitempty"`
	// OwedPerspectives are the perspectives the carry did NOT take: the ones
	// the delta moves, which must report on the new head before the carried
	// verdicts may be folded in. Recorded here because the aggregate's own
	// Owed is unioned forward and cannot say which reports are still
	// missing from the fresh collect.
	OwedPerspectives []Perspective `json:"owed_perspectives,omitempty"`
	// CarriedFromMergeEligible records that the aggregate this carry was
	// taken from was a merge-eligible approve. The carry aggregate itself is
	// incomplete and therefore not merge-eligible until the perspectives the
	// delta moved report; this is the fact the collect uses to settle the
	// head once they do (foldScopedDeltaCarry).
	CarriedFromMergeEligible bool `json:"carried_from_merge_eligible,omitempty"`
}

// DeltaRestamp is a verdict the planner carried from a previous head onto the
// current head without a review session. The caller records it in the
// verdict artifact (RecordDeltaRestamps); the planner itself only plans.
type DeltaRestamp struct {
	Repo         string
	Number       int
	HeadSHA      string
	PreviousHead string
	Aggregate    Aggregate
}

// deltaMode is the planner's decision for one PR head.
type deltaMode int

const (
	deltaModeFull deltaMode = iota
	deltaModeDelta
	deltaModeTrivial
	// deltaModeScopedCarry reviews only the perspectives a delta can move
	// and carries the ones it provably cannot (deltaScopedCarry).
	deltaModeScopedCarry
)

// PriorAggregateFor returns the most recently recorded aggregate for this PR
// at a head OTHER than currentHead: the verdict a delta re-review is judged
// against. ok is false when the PR has never been reviewed at another head
// within the artifact's retention.
func (a Artifact) PriorAggregateFor(repo string, number int, currentHead string) (Aggregate, bool) {
	wantRepo := strings.TrimSpace(repo)
	var match Aggregate
	var ok bool
	for _, item := range a.Items {
		if item.Number != number || strings.TrimSpace(item.Repo) != wantRepo {
			continue
		}
		if strings.TrimSpace(item.HeadSHA) == "" || SameHeadSHA(item.HeadSHA, currentHead) {
			continue
		}
		if !ok || item.RecordedAt.After(match.RecordedAt) {
			match = item.Normalize()
			ok = true
		}
	}
	return match, ok
}

func (o DispatchOptions) effectiveDeltaTrivialLines() int {
	if o.DeltaTrivialLines < 0 {
		return 0
	}
	if o.DeltaTrivialLines == 0 {
		return DefaultDeltaTrivialLines
	}
	return o.DeltaTrivialLines
}

func (o DispatchOptions) effectiveDeltaMaxAge() time.Duration {
	if o.DeltaMaxAge <= 0 {
		return DefaultDeltaMaxAge
	}
	return o.DeltaMaxAge
}

// planDelta decides whether this head is reviewed in full, as a delta against
// the prior verdict, or re-stamped without a session. The rules:
//
//   - delta_rereview off, no prior verdict at another head, or a prior verdict
//     that is incomplete or reject: full review. A first review has nothing
//     to diff against; a reject judged the whole approach, not lines.
//   - a prior verdict that a review head left unanswered (a settled-missing
//     head with no report of its own, UnansweredMissingHeads): full review.
//     That head judged nothing at the prior head.
//   - a delta is asked only of a perspective that reported at the prior
//     head (DeltaContext.covers): a perspective absent there is reviewed in
//     full. A perspective can be asked and never report while the others
//     settle the head (a changes_requested or a hold needs no full
//     coverage), and a delta would ask it only about the change since a
//     head it never read. A split kick decides this per perspective; a
//     combined kick is one prompt, so it is a full review when any of its
//     perspectives is absent (deltaFor).
//   - a prior verdict without a report from every perspective it was owed by
//     name (priorOwed: its recorded Owed, else the delivered kicks for that
//     head) or short of the coverage the current settings ask of a head is
//     never re-stamped (priorCovered): it gets the delta review above.
//   - a prior in which a perspective never read the PR (a requires_human
//     that only says a rate limit or a missing token kept it from reading;
//     PriorAnchorsDelta, priorLeftPerspectiveUnread): full review and no
//     re-stamp. That perspective is still in the prior's Perspectives, so
//     covers would ask it for a delta; it judged nothing, so there is
//     nothing to diff against.
//   - a prior changes_requested with findings older than delta_max_age:
//     full review. The flagged code has had time to move on and the
//     reviewer's record of it is stale.
//   - otherwise delta. With a known compare that is empty the prior verdict
//     is re-stamped instead of asked again. A prior approve is also
//     re-stamped across a delta under delta_trivial_lines that touches no
//     file the prior verdict flagged. A prior changes_requested or
//     requires_human is not (deltaTrivial): the delta is usually the
//     author's answer to it, and the file a fix touches is often not the
//     file the finding was anchored on (a finding on a workflow that asks
//     for a config file's line references to change is fixed in the config
//     file). Carrying it would hand the old verdict to the new head with no
//     session and nothing published for that head, and return the PR to
//     its author with nothing new to fix.
//   - a changes_requested with nothing the author can read (no in-scope
//     finding, reviewer summary or question; deltaCarryReadable) is never
//     re-stamped, not even across an identical tree or an empty base diff:
//     a re-stamp publishes nothing, so the PR would go back to its author
//     with no ask. It gets a delta review instead.
//   - a prior approve across a hive base-sync that brought in only base
//     changes outside the PR's files (DeltaDiff.BaseSyncOnly) is re-stamped
//     at any delta size (projectbluefin/fsdk-containers#482). The hive's own update-branch
//     used to drop an approved PR back to review-gate:no-review-bundle, and
//     then pay a model to "delta review" base code that was reviewed and
//     merged upstream. CI still re-runs on the merge head (the point of
//     auto_merge.require_current_base, hivecommons/hive#13634), so only the
//     review verdict is carried. Only approve: a changes_requested or
//     requires_human verdict keeps its delta review, so a base-sync never
//     settles what a reviewer or a person still has open. A negative
//     delta_trivial_lines, which opts out of re-stamps, opts out of this too.
//   - a delta review the compare reaches through the hive's own merge of the
//     base (DeltaDiff.BaseSync) is scoped to the PR's own change: the base's
//     files are named as the base's and kept out of the delta, so the reviewer
//     never charges the PR for a merge the hive pushed itself
//     (hivecommons/hive#23185, scopeDeltaBaseMerge).
func planDelta(pr PullRequest, artifact Artifact, state DispatchState, opts DispatchOptions, now time.Time) (deltaMode, *DeltaContext, Aggregate) {
	if !opts.DeltaRereview {
		return deltaModeFull, nil, Aggregate{}
	}
	prior, ok := artifact.PriorAggregateFor(pr.Repo, pr.Number, pr.HeadSHA)
	if !ok {
		return deltaModeFull, nil, Aggregate{}
	}
	if !PriorAnchorsDelta(prior) {
		return deltaModeFull, nil, Aggregate{}
	}
	if prior.Verdict == VerdictChangesRequested && len(prior.Findings) > 0 && !prior.RecordedAt.IsZero() && now.Sub(prior.RecordedAt) > opts.effectiveDeltaMaxAge() {
		return deltaModeFull, nil, Aggregate{}
	}
	ctx := &DeltaContext{
		PreviousHead:         prior.HeadSHA,
		PreviousVerdict:      prior.Verdict,
		PreviousRecordedAt:   prior.RecordedAt,
		PreviousPerspectives: prior.Perspectives,
		PreviousFindings:     prior.Findings,
	}
	// A prior verdict that lacks a report from a perspective it was owed
	// (one asked on that head that never reported before the others
	// settled it) is never re-stamped: that would carry a verdict the
	// perspective had no part in. The perspectives that did report get a
	// delta; the absent ones are reviewed in full (deltaFor).
	carry := deltaCarryReadable(prior) && priorCovered(prior, pr, state, opts)
	if pr.BaseDiffEmpty && carry {
		// The PR has no diff against its base: the new head only absorbed
		// base commits (a merge-from-base shows them in the compare from
		// the previous head, so the delta looks non-trivial). Nothing new
		// to read; the prior verdict stands (hivecommons/hive#15499).
		ctx.DiffKnown = true
		ctx.BaseDiffEmpty = true
		return deltaModeTrivial, ctx, prior
	}
	diff := pr.DeltaDiff
	if diff == nil || !diff.Known || !SameHeadSHA(diff.PreviousHead, prior.HeadSHA) {
		return deltaModeDelta, ctx, prior
	}
	ctx.DiffKnown = true
	// The head moved by a rebase or re-push that left the PR's own three-dot
	// diff against the base identical: the effective change is the one the
	// prior verdict judged, so carry it even though the compare from the
	// previous head is large (a rebase rewrites every commit). The verdict is
	// copied unchanged - a changes_requested stays changes_requested - so a
	// re-push can never turn a negative into an approval. This is checked
	// before the delta's file list, which describes the rewritten commits,
	// not the PR's change.
	if carry && diff.SamePRPatch {
		ctx.SamePatch = true
		ctx.BaseDelta = append([]string(nil), diff.BaseDeltaFiles...)
		return deltaModeTrivial, ctx, prior
	}
	ctx.ChangedLines = diff.ChangedLines()
	for _, f := range diff.Files {
		ctx.Files = append(ctx.Files, f.Path)
	}
	sort.Strings(ctx.Files)
	ctx.DocsOnly = deltaDocsOnly(diff.Files)
	if carry && prior.Verdict == VerdictApprove && opts.DeltaTrivialLines >= 0 && diff.BaseSyncOnly() {
		ctx.BaseSync = true
		return deltaModeTrivial, ctx, prior
	}
	if carry && deltaTrivial(*diff, prior, opts.effectiveDeltaTrivialLines()) {
		return deltaModeTrivial, ctx, prior
	}
	scopeDeltaBaseMerge(ctx, *diff)
	scopeDeltaMergedBaseContent(ctx, *diff)
	if carry {
		// A delta too large to carry whole (or one the trivial rule keeps
		// out) may still be scoped when it provably touches no code: only
		// the perspectives a docs change moves are reviewed, and the code
		// perspectives are carried. Any doubt falls back to the full
		// review below.
		if carried := deltaScopedCarry(prior, *diff, *ctx, opts); len(carried) > 0 {
			ctx.Carried = carried
			return deltaModeScopedCarry, ctx, prior
		}
	}
	return deltaModeDelta, ctx, prior
}

// scopeDeltaBaseMerge takes the base's own changes out of a delta review's
// scope when the compare holds the hive's own merge of the base branch
// (DeltaDiff.BaseSync). The compare from the previous head to the new head
// then lists the base's files; asking a reviewer to judge them as the PR's
// change charges the PR with a merge the hive pushed itself, and a Tier 1 or
// Tier 2 policy change already reviewed and merged on the base arrived at the
// security perspective as this PR's own and parked the PR for its owner
// (Danathar/openaudible-autoupdate#284, hivecommons/hive#23185). A file the
// PR changes too stays in scope: it holds the PR's own hunks beside the
// base's, and only the base's lines in it are the base's.
func scopeDeltaBaseMerge(ctx *DeltaContext, diff DeltaDiff) {
	if !diff.BaseSync {
		return
	}
	base := map[string]bool{}
	for _, p := range diff.BaseFiles {
		if p = strings.TrimSpace(p); p != "" {
			base[p] = true
			ctx.BaseMerge = append(ctx.BaseMerge, p)
		}
	}
	sort.Strings(ctx.BaseMerge)
	prFiles := map[string]bool{}
	for _, p := range diff.PRFiles {
		prFiles[strings.TrimSpace(p)] = true
	}
	kept := make([]DeltaFile, 0, len(diff.Files))
	ctx.Files = nil
	ctx.ChangedLines = 0
	for _, f := range diff.Files {
		p := strings.TrimSpace(f.Path)
		if base[p] && !prFiles[p] {
			continue
		}
		kept = append(kept, f)
		ctx.Files = append(ctx.Files, p)
		ctx.ChangedLines += f.Additions + f.Deletions
	}
	sort.Strings(ctx.Files)
	ctx.DocsOnly = deltaDocsOnly(kept)
}

// scopeDeltaMergedBaseContent keeps the base's files out of a delta review
// whose compare holds a merge that is not a proven base-sync
// (DeltaDiff.MergeOwnFilesKnown). A delta file that is in the PR's own diff
// against its base neither now nor at the previous head holds the base's
// content, so it is not the PR's change (hivecommons/hive#25781,
// hivecommons/hive#28244). Files and ChangedLines shrink to the PR's own
// files; DocsOnly is left as the whole compare set it, so this never widens a
// carry.
func scopeDeltaMergedBaseContent(ctx *DeltaContext, diff DeltaDiff) {
	if diff.BaseSync || !diff.MergeOwnFilesKnown {
		return
	}
	set := func(paths []string) map[string]bool {
		m := map[string]bool{}
		for _, p := range paths {
			if p = strings.TrimSpace(p); p != "" {
				m[p] = true
			}
		}
		return m
	}
	own, dropped := set(diff.MergeOwnFiles), set(diff.MergeDroppedFiles)
	var base, files, gone []string
	lines := 0
	for _, f := range diff.Files {
		p := strings.TrimSpace(f.Path)
		prev := strings.TrimSpace(f.PreviousPath)
		switch {
		case own[p] || own[prev]:
		case dropped[p] || dropped[prev]:
			gone = append(gone, p)
		default:
			base = append(base, p)
			continue
		}
		files = append(files, p)
		lines += f.Additions + f.Deletions
	}
	if len(base) == 0 {
		return
	}
	sort.Strings(base)
	sort.Strings(files)
	sort.Strings(gone)
	ctx.BaseContent = base
	ctx.DroppedFiles = gone
	ctx.Files = files
	ctx.ChangedLines = lines
}

// priorLeftPerspectiveUnread reports whether a perspective of prior never
// read the PR: it held requires_human, its summary only says it could not
// read the change because of a rate limit or an unusable gh
// (UnreadableReviewReason), and it raised no in-scope finding. Such a prior
// is no anchor for a delta re-review, whatever the aggregate verdict, and is
// never re-stamped: a delta reads only the compare from that head, and that
// perspective never reviewed what came before it.
//
// The relay records no such report and the collect sets aside the ones on
// disk, so a stored aggregate that rests on them alone is withdrawn
// (verdictRestsOnUnreadable). This is for the ones that remain: a stored
// verdict whose report files are gone (one file per perspective, replaced by
// the next head's report and pruned on the artifact's horizon), or one
// another perspective's real report also backs. It reads the summaries the
// aggregate kept, so it does not need the files. A decision question does
// not make the perspective read: the cost of a wrong call here is one full
// review instead of a delta.
func priorLeftPerspectiveUnread(prior Aggregate) bool {
	if len(prior.HumanSummaries) == 0 {
		return false
	}
	judged := map[Perspective]bool{}
	for _, f := range prior.Findings {
		if InScopeFinding(f.Finding) {
			judged[f.Perspective] = true
		}
	}
	for _, line := range prior.HumanSummaries {
		name, summary, ok := strings.Cut(line, " requires human: ")
		if !ok {
			continue
		}
		p := Perspective(strings.TrimSpace(name))
		if judged[p] {
			continue
		}
		r := PerspectiveReport{Perspective: p, Verdict: VerdictRequiresHuman}
		r.Summary = summary
		if _, unread := UnreadableReviewReason(r); unread {
			return true
		}
	}
	return false
}

// deltaTrivial reports whether the delta can carry the prior verdict without
// a review: an empty delta always can. A non-empty delta can only carry an
// approve, and only under threshold with none of its files holding a prior
// finding, since a change in a file the reviewer flagged may be the fix (or
// not) and has to be read. A changes_requested or requires_human is never
// carried across a real change: the author's fix may sit in any file, not
// just the one a finding was anchored on, and a carried verdict publishes
// nothing for the new head.
func deltaTrivial(diff DeltaDiff, prior Aggregate, threshold int) bool {
	if !diff.Known {
		return false
	}
	if diff.Identical() {
		return true
	}
	if prior.Verdict == VerdictChangesRequested || prior.Verdict == VerdictRequiresHuman {
		return false
	}
	if threshold <= 0 || diff.ChangedLines() >= threshold {
		return false
	}
	flagged := map[string]bool{}
	for _, f := range prior.Findings {
		if p := strings.TrimSpace(f.Finding.File); p != "" {
			flagged[p] = true
		}
	}
	for _, f := range diff.Files {
		if flagged[strings.TrimSpace(f.Path)] {
			return false
		}
	}
	return true
}

// deltaCarryReadable reports whether prior may be carried onto a new head
// without a session at all. Anything but a changes_requested may. A
// changes_requested returns the PR to its author, and a re-stamp publishes
// nothing for the new head, so it is carried only when it holds an ask the
// author can read (aggregateHasReadableAsk); otherwise the head is reviewed.
func deltaCarryReadable(prior Aggregate) bool {
	if prior.Verdict != VerdictChangesRequested {
		return true
	}
	return aggregateHasReadableAsk(prior)
}

// aggregateHasReadableAsk reports whether an aggregate holds something its
// PR's author can read and act on: an in-scope finding, a reviewer summary
// handed to a person, or a decision question.
func aggregateHasReadableAsk(a Aggregate) bool {
	for _, f := range a.Findings {
		if InScopeFinding(f.Finding) && (strings.TrimSpace(f.Finding.Title) != "" || strings.TrimSpace(f.Finding.Summary) != "" || strings.TrimSpace(f.Finding.File) != "") {
			return true
		}
	}
	if strings.TrimSpace(a.DecisionQuestion) != "" {
		return true
	}
	for _, s := range a.HumanSummaries {
		if strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}

// CarriedWithoutReading reports a verdict a delta re-stamp carried onto this
// head that the planner no longer carries: a changes_requested or
// requires_human carried across a real change (an earlier planner re-stamped
// one across a small delta in files no finding was anchored on, which left
// the author's fix unread and the PR returned with nothing new to fix), or a
// changes_requested carried with nothing the author can read. LoadArtifact
// drops these, so every reader (the review planner, the stage lanes, the
// dashboard) sees the head as not yet judged and the planner reviews it.
// An identical-tree, empty-base-diff, base-sync or same-patch re-stamp is
// kept: each proves the PR's effective change did not move.
func (a Aggregate) CarriedWithoutReading() bool {
	d := a.Delta
	if d == nil || !d.Trivial || d.BaseSync || d.SamePatch {
		return false
	}
	switch a.Verdict {
	case VerdictChangesRequested, VerdictRequiresHuman:
	default:
		return false
	}
	return d.ChangedLines > 0 || !deltaCarryReadable(a)
}

// dropCarriedWithoutReading removes the aggregates CarriedWithoutReading
// reports, keeping the order of the rest.
func dropCarriedWithoutReading(items []Aggregate) []Aggregate {
	kept := items[:0]
	for _, item := range items {
		if item.CarriedWithoutReading() {
			continue
		}
		kept = append(kept, item)
	}
	return kept
}

// restampAggregate copies the prior verdict onto the new head. The verdict,
// perspectives, findings and confidence are the prior's; the head, body
// digest and timestamp are the new head's; Delta says why.
func restampAggregate(prior Aggregate, pr PullRequest, ctx DeltaContext, now time.Time) Aggregate {
	agg := prior
	agg.RequestedChanges = nil
	agg.HeadSHA = pr.HeadSHA
	agg.BodyDigest = pr.BodyDigest
	agg.RecordedAt = now
	agg.ReportReceipts = nil
	note := fmt.Sprintf("re-stamped from %s: delta touches %d file(s), %d line(s), none previously flagged", shortSHA(ctx.PreviousHead), len(ctx.Files), ctx.ChangedLines)
	switch {
	case ctx.SamePatch:
		note = fmt.Sprintf("carried from %s: the PR's three-dot diff against its base is identical at both heads, so this verdict answers the same change; no reviewer read %s", shortSHA(ctx.PreviousHead), shortSHA(pr.HeadSHA))
		if len(ctx.BaseDelta) > 0 {
			note += fmt.Sprintf(" (the base moved under the PR: %d file(s) changed, none a dependency, Docker, deploy or CI path)", len(ctx.BaseDelta))
		}
	case ctx.BaseSync:
		note = fmt.Sprintf("re-stamped from %s: hive base-sync; the base's changes (%d file(s), %d line(s)) are disjoint from the PR's files", shortSHA(ctx.PreviousHead), len(ctx.Files), ctx.ChangedLines)
	case ctx.DiffKnown && len(ctx.Files) == 0:
		note = fmt.Sprintf("re-stamped from %s: identical tree", shortSHA(ctx.PreviousHead))
	}
	if ctx.BaseDiffEmpty {
		note = fmt.Sprintf("re-stamped from %s: PR has no diff against its base", shortSHA(ctx.PreviousHead))
	}
	agg.Delta = &DeltaReviewInfo{
		PreviousHead:       ctx.PreviousHead,
		Trivial:            true,
		BaseSync:           ctx.BaseSync,
		SamePatch:          ctx.SamePatch,
		BaseDelta:          append([]string(nil), ctx.BaseDelta...),
		CarriedAt:          now,
		PreviousRecordedAt: prior.RecordedAt,
		ChangedLines:       ctx.ChangedLines,
		Note:               note,
	}
	agg.Reasons = append(append([]string(nil), prior.Reasons...), "delta re-review: "+note)
	return agg
}

func shortSHA(sha string) string {
	sha = strings.TrimSpace(sha)
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// CarriedReviewNotice is the PR comment posted when a verdict is carried onto
// a new head because the PR's three-dot diff against its base did not change
// (DeltaReviewInfo.SamePatch). The carry is a decision about the new head made
// without a review session, so it is posted rather than kept silent: a reader
// must be able to see that the verdict was carried, which head it came from
// and when it was recorded. ok is false for every other re-stamp, so the
// caller posts nothing for an ordinary trivial delta.
func CarriedReviewNotice(r DeltaRestamp) (string, bool) {
	d := r.Aggregate.Delta
	if d == nil || !d.Trivial || !d.SamePatch {
		return "", false
	}
	fromHead := strings.TrimSpace(r.PreviousHead)
	if fromHead == "" {
		fromHead = strings.TrimSpace(d.PreviousHead)
	}
	toHead := strings.TrimSpace(r.HeadSHA)
	verdict := strings.TrimSpace(string(r.Aggregate.Verdict))
	var b strings.Builder
	fmt.Fprintf(&b, "<!-- hive:review-carried same-patch head=%s from=%s -->\n", toHead, fromHead)
	fmt.Fprintf(&b, "The review verdict `%s` recorded on `%s` was carried to this head (`%s`).\n\n", verdict, shortSHA(fromHead), shortSHA(toHead))
	b.WriteString("This PR's changes against its base are identical at both heads: only the base moved (`rebase` or re-push), so the earlier review still answers this exact change. No reviewer read this head.\n")
	if len(d.BaseDelta) > 0 {
		paths := append([]string(nil), d.BaseDelta...)
		sort.Strings(paths)
		fmt.Fprintf(&b, "\nThe base changed %d file(s) under the PR, none of them a dependency, Docker, deploy or CI path: %s.\n", len(paths), strings.Join(paths, ", "))
	}
	if !d.PreviousRecordedAt.IsZero() {
		fmt.Fprintf(&b, "\nThe source verdict was recorded %s; it was carried %s.\n", d.PreviousRecordedAt.UTC().Format("2006-01-02 15:04 UTC"), d.CarriedAt.UTC().Format("2006-01-02 15:04 UTC"))
	}
	return b.String(), true
}

// deltaSection is the prompt block for a delta re-review. It names the
// previous head and verdict, lists the previous findings for re-checking,
// and scopes the reading to the diff between the two heads.
func deltaSection(pr PullRequest, ctx *DeltaContext) string {
	if ctx == nil || strings.TrimSpace(ctx.PreviousHead) == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nDELTA RE-REVIEW. ")
	fmt.Fprintf(&b, "You (the hive) already reviewed this PR at head %s", ctx.PreviousHead)
	if !ctx.PreviousRecordedAt.IsZero() {
		fmt.Fprintf(&b, " on %s", ctx.PreviousRecordedAt.UTC().Format("2006-01-02 15:04 UTC"))
	}
	fmt.Fprintf(&b, "; the verdict was %s", ctx.PreviousVerdict)
	if len(ctx.PreviousPerspectives) > 0 {
		names := make([]string, 0, len(ctx.PreviousPerspectives))
		for p := range ctx.PreviousPerspectives {
			names = append(names, string(p))
		}
		sort.Strings(names)
		parts := make([]string, 0, len(names))
		for _, n := range names {
			parts = append(parts, fmt.Sprintf("%s=%s", n, ctx.PreviousPerspectives[Perspective(n)]))
		}
		fmt.Fprintf(&b, " (%s)", strings.Join(parts, ", "))
	}
	b.WriteString(".\n")
	if len(ctx.BaseMerge) > 0 {
		// The hive merged the base in: the compare lists the base's files
		// beside the PR's. Charge the PR only its own change
		// (hivecommons/hive#23185).
		fmt.Fprintf(&b, "The hive itself merged the base branch into this PR at head %s. The compare from the previous head therefore lists %d file(s) the base changed: %s. Those are the base's own changes, reviewed and merged on the base, and they are NOT this PR's change. Do not review them here, and do not raise a finding against this PR for anything the base brought in: a merge the hive pushed is never the author's change, and a base risk or policy decision already merged there needs no owner decision on this PR.\n", shortSHA(pr.HeadSHA), len(ctx.BaseMerge), strings.Join(ctx.BaseMerge, ", "))
		if len(ctx.Files) == 0 {
			b.WriteString("The PR's own change since the previous head is empty: the merge only took the base's commits. Re-check the previous findings below against the PR's diff at the new head; the base merge by itself never changes the verdict for the PR's own change.\n")
		} else {
			fmt.Fprintf(&b, "The PR's own delta is %d changed line(s) across %d file(s): %s. Where the base changed one of those files too, the base's lines in it are the base's; judge only the PR's own hunks.\n", ctx.ChangedLines, len(ctx.Files), strings.Join(ctx.Files, ", "))
			b.WriteString("Read the PR's own hunks in those files and enough of their surroundings to judge them.\n")
		}
		fmt.Fprintf(&b, "To re-check the previous findings, the compare is: gh api repos/%s/compare/%s...%s -H 'Accept: application/vnd.github.diff'\n", pr.Repo, ctx.PreviousHead, pr.HeadSHA)
	} else {
		if len(ctx.BaseContent) > 0 {
			// A merge that is not a proven base-sync: charge the PR only its
			// own diff (hivecommons/hive#25781).
			fmt.Fprintf(&b, "The compare from the previous head holds a merge of the base branch, so it lists %d file(s) that are not in this PR's diff against its base: %s. At head %s those files hold the base branch's content, not this PR's change. Do not review them, and do not raise a finding against this PR for anything in them. In the PR's own files, judge only the hunks that are in the PR's own diff (gh pr diff %d -R %s); lines the merge brought from the base are the base's.\n", len(ctx.BaseContent), strings.Join(ctx.BaseContent, ", "), shortSHA(pr.HeadSHA), pr.Number, pr.Repo)
		}
		if len(ctx.DroppedFiles) > 0 {
			fmt.Fprintf(&b, "This PR changed %d file(s) at the previous head that its diff no longer holds: %s. That is part of what changed: judge whether the PR still holds without those changes.\n", len(ctx.DroppedFiles), strings.Join(ctx.DroppedFiles, ", "))
		}
		if len(ctx.BaseContent) > 0 && len(ctx.Files) == 0 {
			b.WriteString("The PR's own change since the previous head is empty: every file in the compare holds the base's content. Re-check the previous findings below against the PR's diff at the new head; the base merge by itself never changes the verdict for the PR's own change.\n")
			fmt.Fprintf(&b, "To re-check the previous findings, the compare is: gh api repos/%s/compare/%s...%s -H 'Accept: application/vnd.github.diff'\n", pr.Repo, ctx.PreviousHead, pr.HeadSHA)
		} else {
			b.WriteString("Review ONLY what changed since that head, not the whole PR again:\n")
			fmt.Fprintf(&b, "  gh api repos/%s/compare/%s...%s --jq '.files[] | \"\\(.status) \\(.filename) +\\(.additions) -\\(.deletions)\"'\n", pr.Repo, ctx.PreviousHead, pr.HeadSHA)
			fmt.Fprintf(&b, "  gh api repos/%s/compare/%s...%s -H 'Accept: application/vnd.github.diff'\n", pr.Repo, ctx.PreviousHead, pr.HeadSHA)
			if ctx.DiffKnown {
				fmt.Fprintf(&b, "The delta is %d changed line(s) across %d file(s)", ctx.ChangedLines, len(ctx.Files))
				if len(ctx.Files) > 0 {
					fmt.Fprintf(&b, ": %s", strings.Join(ctx.Files, ", "))
				}
				b.WriteString(".\n")
			}
			b.WriteString("Read the new code in those hunks and enough of their surroundings to judge them. Code outside the delta was judged at the previous head and stands unless the delta changes what it does.\n")
		}
	}
	if ctx.DocsOnly {
		focus := make([]string, 0, len(DeltaDocsOnlyFocusPerspectives))
		for _, p := range DeltaDocsOnlyFocusPerspectives {
			focus = append(focus, string(p))
		}
		fmt.Fprintf(&b, "The delta touches documentation and changelog files only. Judge it for %s; for any other perspective confirm the delta changes no code and re-check that perspective's previous findings against the new text, without re-reading the rest of the PR.\n", strings.Join(focus, " and "))
	}
	if len(ctx.PreviousFindings) > 0 {
		b.WriteString("Re-check each finding from the previous review at the new head and say whether it is fixed, still present, or no longer applies:\n")
		for _, f := range ctx.PreviousFindings {
			loc := strings.TrimSpace(f.Finding.File)
			if loc != "" && f.Finding.Line > 0 {
				loc = fmt.Sprintf("%s:%d", loc, f.Finding.Line)
			}
			title := strings.TrimSpace(f.Finding.Title)
			if title == "" {
				title = strings.TrimSpace(f.Finding.Summary)
			}
			if loc == "" && title == "" {
				continue
			}
			fmt.Fprintf(&b, "  - [%s] %s %s\n", f.Perspective, loc, title)
		}
	} else {
		b.WriteString("The previous review recorded no findings, so there is nothing to re-check beyond the delta itself.\n")
	}
	b.WriteString("Your verdict is for the WHOLE PR at the new head: a previous finding that is still present keeps its verdict; a clean delta on a previously approved PR is approve. Record it with the usual head_sha above.\n")
	b.WriteString("Say fixed / still present / no longer applies in your summary. Do not list a still-present out-of-scope finding again under findings: it is already in the backlog, and a re-report (\"Previous … still present\") is discarded, not filed. Cite its backlog issue with `<!-- hive-refers-to: #N -->` if you need to point at it. Only in-scope findings that still bear on the verdict, and genuinely new findings in the delta, go under findings.\n")
	return b.String()
}

// RecordDeltaRestamps writes the planner's re-stamped verdicts into the
// durable artifact at path ("" for the default), so the next cycle, the merge
// gate and the dashboard see the new head as judged. An existing entry for the
// same head and body digest is replaced; nothing else in the artifact moves.
func RecordDeltaRestamps(path string, restamps []DeltaRestamp, now time.Time) (int, error) {
	if len(restamps) == 0 {
		return 0, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	artifactMergeMu.Lock()
	defer artifactMergeMu.Unlock()
	target := path
	if target == "" {
		target = VerdictsPath()
	}
	artifact, err := LoadArtifact(path)
	if err != nil {
		artifact = Artifact{}
	}
	written := 0
	for _, r := range restamps {
		agg := r.Aggregate
		if agg.RecordedAt.IsZero() {
			agg.RecordedAt = now
		}
		key := reviewKey(agg.Repo, agg.Number, agg.HeadSHA, agg.BodyDigest)
		replaced := false
		for i, item := range artifact.Items {
			if reviewKey(item.Repo, item.Number, item.HeadSHA, item.BodyDigest) == key {
				if item.RecordedAt.After(agg.RecordedAt) {
					replaced = true
					break
				}
				artifact.Items[i] = agg
				replaced = true
				written++
				break
			}
		}
		if !replaced {
			artifact.Items = append(artifact.Items, agg)
			written++
		}
	}
	if written == 0 {
		return 0, nil
	}
	if artifact.GeneratedAt.Before(now) {
		artifact.GeneratedAt = now
	}
	if err := WriteArtifact(target, artifact); err != nil {
		return 0, err
	}
	return written, nil
}
