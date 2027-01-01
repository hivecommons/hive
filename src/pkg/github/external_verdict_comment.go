package github

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/modelfamily"
	"github.com/hivecommons/hive/pkg/review"
)

// Per-perspective delivery of external review verdicts: composing the ONE
// comment-only review a head is owed, recording that it was posted, and
// recovering it when the post failed after its verdicts were recorded.
//
// The suppression itself (post_comment:false) and the delivery contract live
// in external_verdict.go; these helpers only decide what the one comment says
// and whether it still needs posting.

// externalVerdictReporters is the distinct reporters that submitted these
// reports, in report order, ignoring an empty ReporterAgent (a report written
// before the relay stamped one).
func externalVerdictReporters(reports []review.PerspectiveReport) []string {
	seen := make(map[string]bool, len(reports))
	out := make([]string, 0, len(reports))
	for _, report := range reports {
		name := strings.TrimSpace(report.ReporterAgent)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// externalVerdictReporterList renders each perspective with the reporter that
// submitted it, for an aggregated comment whose reports came from more than
// one login.
func externalVerdictReporterList(reports []review.PerspectiveReport) string {
	parts := make([]string, 0, len(reports))
	for _, report := range reports {
		who := strings.TrimSpace(report.ReporterAgent)
		if who == "" {
			who = "an unnamed reviewer"
		}
		parts = append(parts, "`"+string(report.Perspective)+"` by "+who)
	}
	return strings.Join(parts, ", ")
}

// externalVerdictHeadReports reads back the verdict reports on file for one PR
// head, one per perspective, in the hive's configured perspective order. A
// suppressed per-perspective submission records exactly the file a resident
// verdict writes, so after the last perspective arrives this read sees the
// whole set and the aggregated comment can carry every judgement, like the
// single comment a combined submission posts. Perspectives recorded before
// the hive's set changed are kept and sorted after the configured ones, so the
// body is stable and no report is silently dropped.
func externalVerdictHeadReports(repo string, number int, head string, order []review.Perspective) []review.PerspectiveReport {
	return verdictReportsOnFile("", repo, number, head, order)
}

// verdictReportsOnFile is externalVerdictHeadReports for the report
// directory dir ("" is the hive's own).
func verdictReportsOnFile(dir, repo string, number int, head string, order []review.Perspective) []review.PerspectiveReport {
	dir = review.ReportDir(dir)
	latest := map[review.Perspective]review.PerspectiveReport{}
	arrived := map[review.Perspective]time.Time{}
	for _, name := range externalVerdictReportFiles(dir, repo, number) {
		prior, at, ok := review.ReadReportFile(filepath.Join(dir, name))
		if !ok || !review.SameHeadSHA(prior.HeadSHA, head) {
			continue
		}
		if when, seen := arrived[prior.Perspective]; seen && when.After(at) {
			continue
		}
		latest[prior.Perspective] = prior
		arrived[prior.Perspective] = at
	}
	return externalVerdictOrderReports(latest, order)
}

// externalVerdictCoverageComplete reports whether every perspective the head
// is owed has a report on file. A head is owed the hive's configured
// perspective set, unless the dispatch state shows the planner asked for a
// smaller set on it (review.max_perspectives_per_pr), in which case it is owed
// exactly what was asked. An empty owed set is never complete: with nothing to
// compare against, a suppression must not post.
func externalVerdictCoverageComplete(reports []review.PerspectiveReport, owed []review.Perspective) bool {
	if len(owed) == 0 {
		return false
	}
	have := make(map[review.Perspective]bool, len(reports))
	for _, report := range reports {
		have[report.Perspective] = true
	}
	for _, p := range owed {
		if !have[p] {
			return false
		}
	}
	return true
}

// externalVerdictMergeReports combines the reports already on file for a head
// with the reports a submission is about to record, one per perspective (the
// incoming verdict wins for its own perspective), in the hive's configured
// perspective order. It lets a completing submission compose the aggregated
// body before its own file lands, so the plain "last one" call and the
// suppressed completer post the same comment.
func externalVerdictMergeReports(onFile, incoming []review.PerspectiveReport, order []review.Perspective) []review.PerspectiveReport {
	latest := make(map[review.Perspective]review.PerspectiveReport, len(onFile)+len(incoming))
	for _, report := range onFile {
		latest[report.Perspective] = report
	}
	for _, report := range incoming {
		latest[report.Perspective] = report
	}
	return externalVerdictOrderReports(latest, order)
}

// externalVerdictCommentReports is the perspective set a plain submission's
// comment describes. A submission that completes the head's coverage names
// every perspective on file plus its own, so the documented "last one plainly
// with --body-file" delivery posts the same aggregated footer the suppressed
// completer posts. Any other submission keeps its own reports, exactly as
// before.
func externalVerdictCommentReports(repo string, number int, head string, incoming []review.PerspectiveReport, owed, order []review.Perspective) []review.PerspectiveReport {
	merged := externalVerdictMergeReports(externalVerdictHeadReports(repo, number, head, order), incoming, order)
	// A submission that adds no perspective of its own keeps the historic
	// body: there is nothing to aggregate, and a single report must produce
	// the identical comment it always has.
	if len(merged) <= len(incoming) {
		return incoming
	}
	if !externalVerdictCoverageComplete(merged, owed) {
		return incoming
	}
	return merged
}

// externalVerdictCommentMarkerPath is where the hive records that the ONE
// comment-only review for a PR head has been posted. It sits beside the
// verdict reports but carries the ".posted" suffix, so review.Collect never
// reads it as a report.
func externalVerdictCommentMarkerPath(repo string, number int, head string) string {
	slug := verdictSlug(strings.ToLower(externalVerdictPRKey(repo, number) + "@" + strings.TrimSpace(head)))
	return filepath.Join(review.ReportDir(""), "external-review-comment-"+slug+".posted")
}

// externalVerdictCommentPosted reports whether the head's one comment-only
// review has already been posted, so a late completer does not post a second.
func externalVerdictCommentPosted(repo string, number int, head string) bool {
	if strings.TrimSpace(head) == "" {
		return false
	}
	_, err := os.Stat(externalVerdictCommentMarkerPath(repo, number, head))
	return err == nil
}

// recordExternalVerdictCommentPosted marks the head's one comment as posted.
// A write failure only risks a second comment from a later completer; it must
// never turn a posted review into a failed submission.
func recordExternalVerdictCommentPosted(repo string, number int, head string) {
	if strings.TrimSpace(head) == "" {
		return
	}
	_ = os.WriteFile(externalVerdictCommentMarkerPath(repo, number, head), []byte(head+"\n"), 0o644)
}

// recoverExternalVerdictComment posts the ONE aggregated comment a head is
// still owed after the verdicts that complete it were recorded but the post
// failed. It is reached from the duplicate guard, so re-submitting any
// recorded perspective recovers the comment instead of being refused and
// leaving the PR with none. Nothing new is recorded: the verdicts are already
// on file.
func (c *Client) recoverExternalVerdictComment(ctx context.Context, repo string, number int, head, login, bodyText string, submitted []review.PerspectiveReport) (ExternalVerdictResult, bool) {
	onFile := externalVerdictHeadReports(repo, number, head, c.perspectivesForRepo(repo).List())
	if !externalVerdictCoverageComplete(onFile, c.externalVerdictHeadOwed(repo, number, head)) {
		return ExternalVerdictResult{}, false
	}
	if externalVerdictCommentPosted(repo, number, head) {
		return ExternalVerdictResult{}, false
	}
	state := c.externalVerdictState()
	state.mu.RLock()
	post := state.post
	state.mu.RUnlock()
	if post == nil {
		post = c.postCommentOnlyReview
	}
	body := c.externalReviewBody(login, bodyText, onFile)
	if err := post(ctx, repo, number, &gh.PullRequestReviewRequest{
		Event: gh.Ptr("COMMENT"),
		Body:  gh.Ptr(body),
	}); err != nil {
		return ExternalVerdictResult{
			OK:              false,
			Status:          ExternalVerdictFailedPost,
			Reason:          "the recorded verdicts still owe their aggregated comment, which could not be posted; re-submit any recorded perspective, or check the hive log: " + err.Error(),
			Skipped:         externalVerdictPerspectives(submitted),
			HeadSHA:         head,
			CommentDeferred: true,
		}, true
	}
	recordExternalVerdictCommentPosted(repo, number, head)
	return ExternalVerdictResult{
		OK:            true,
		Status:        ExternalVerdictCommentRecovered,
		Skipped:       externalVerdictPerspectives(submitted),
		HeadSHA:       head,
		CommentPosted: true,
	}, true
}

// externalVerdictOrderReports emits the latest report per perspective in the
// configured perspective order, then any leftover perspectives sorted, so every
// aggregated body is ordered identically whichever path composed it.
func externalVerdictOrderReports(latest map[review.Perspective]review.PerspectiveReport, order []review.Perspective) []review.PerspectiveReport {
	out := make([]review.PerspectiveReport, 0, len(latest))
	for _, p := range order {
		if report, ok := latest[p]; ok {
			out = append(out, report)
			delete(latest, p)
		}
	}
	rest := make([]review.Perspective, 0, len(latest))
	for p := range latest {
		rest = append(rest, p)
	}
	sort.Slice(rest, func(i, j int) bool { return rest[i] < rest[j] })
	for _, p := range rest {
		out = append(out, latest[p])
	}
	return out
}

// The model behind an outside review (hivecommons/hive#29378). It is what the
// reviewer reports: shown and counted, never used to decide anything.

// externalReviewModelMaxLen bounds a recorded model name.
const externalReviewModelMaxLen = 128

// externalReviewModelPattern is a plain model id after modelfamily.Normalize:
// up to two provider prefixes, the id, an "@date" and a ":variant". The name is
// posted in public, so the shapes that carry private detail do not fit it: an
// ARN (an account number), a URL or host:port (an internal endpoint), an email
// address, a file path. A bare dotted host does fit: "us.anthropic.claude-x" is
// a real id of the same shape.
var externalReviewModelPattern = regexp.MustCompile(`^([a-z0-9][a-z0-9_-]*/){0,2}[a-z][a-z0-9._+-]*(@[0-9]+)?(:([0-9]{1,2}|[0-9._-]*[a-z][a-z0-9._-]*))?$`)

// externalReviewModel cleans a reported model name. A missing or malformed
// one is modelfamily.Unknown.
func externalReviewModel(reported string) string {
	model := modelfamily.Normalize(reported)
	if len(model) > externalReviewModelMaxLen || !externalReviewModelPattern.MatchString(model) {
		return modelfamily.Unknown
	}
	return model
}

// recordedReviewModel is the model recorded with an outside report: the one
// the hive itself knows the reviewer runs (a connected relay's), else the one
// the report names. It is never empty: every later fallback for an empty model
// names the hive's own reviewer.
func recordedReviewModel(known, reported string) string {
	if model := externalReviewModel(known); model != modelfamily.Unknown {
		return model
	}
	return externalReviewModel(reported)
}

// externalReviewModelNote is the footer sentence naming the model behind the
// reports, per perspective when they differ. It cleans each name again: an
// aggregated comment also covers reports this route did not write.
func externalReviewModelNote(reports []review.PerspectiveReport) string {
	named := make([]string, 0, len(reports))
	models := map[string]bool{}
	for _, report := range reports {
		model := externalReviewModel(report.ReviewModel)
		models[model] = true
		if model == modelfamily.Unknown {
			named = append(named, fmt.Sprintf("`%s` not reported", report.Perspective))
			continue
		}
		named = append(named, fmt.Sprintf("`%s` by `%s`", report.Perspective, model))
	}
	if len(models) > 1 {
		return " Review models, as reported: " + strings.Join(named, ", ") + "."
	}
	for model := range models {
		if model != modelfamily.Unknown {
			return fmt.Sprintf(" Review model, as reported: `%s`.", model)
		}
	}
	return " Review model: not reported."
}
