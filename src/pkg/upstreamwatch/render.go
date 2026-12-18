package upstreamwatch

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/issueshape"
)

const (
	// titlePrefix starts every filed issue title.
	titlePrefix = "upstream: "
	// markerPrefix opens the hidden dedupe marker embedded in every filed
	// issue body. The second dedupe guard searches the fork for it.
	markerPrefix = "<!-- upstream-ref: "
	markerSuffix = " -->"
	// maxRenderedFiles bounds the affected-files list; the rest are counted.
	maxRenderedFiles = 30
	// maxSummaryRunes bounds the upstream summary copied into the body.
	maxSummaryRunes = 1500
	// maxRenderedCommits bounds a release's commit list; the rest are counted.
	maxRenderedCommits = 100
	// maxRenderedCommitFiles bounds the files named per commits-source commit.
	maxRenderedCommitFiles = 8
)

// Issue is one fork issue the watch files.
type Issue struct {
	Title  string
	Body   string
	Labels []string
}

// MarkerRef returns the upstream-qualified reference the hidden marker
// carries: "owner/repo#123" for a PR and "owner/repo@<tag>" for a release.
func MarkerRef(upstream string, item Item) string {
	if item.Kind == KindRelease {
		return upstream + "@" + strings.TrimPrefix(item.Ref, "release:")
	}
	return upstream + "#" + strings.TrimPrefix(item.Ref, "upstream#")
}

// Marker returns the hidden HTML comment that identifies the upstream item an
// issue was filed for, e.g. "<!-- upstream-ref: owner/repo#123 -->".
func Marker(upstream string, item Item) string {
	return markerPrefix + MarkerRef(upstream, item) + markerSuffix
}

// BranchMarkerRef returns the upstream-qualified branch reference the rolling
// sync issue's hidden marker carries: "owner/repo@<branch>".
func BranchMarkerRef(upstream, branch string) string {
	return strings.TrimSpace(upstream) + "@" + strings.TrimSpace(branch)
}

// BranchMarker returns the hidden comment identifying the watched branch:
// "<!-- upstream-ref: owner/repo@<branch> -->". It uses the same marker shape
// as a PR or release, so the kick offers the existing sync hint.
func BranchMarker(upstream, branch string) string {
	return markerPrefix + BranchMarkerRef(upstream, branch) + markerSuffix
}

// CommitSyncIssueTitle is the title every version of one branch's rolling
// sync issue carries: "upstream: sync owner/repo@branch".
func CommitSyncIssueTitle(upstream, branch string) string {
	return issueshape.AgentIssueTitle(config.OriginSourceGovernor, titlePrefix+"sync "+BranchMarkerRef(upstream, branch))
}

// RenderCommitSyncIssue renders the first version of one branch's rolling
// sync issue: the watched branch, the range of new commits, every commit with
// its touched files, and the hidden marker. label is applied as the only
// label. Later runs append to this issue with AppendCommitSection.
func RenderCommitSyncIssue(upstream, branch string, commits []BranchCommit, label string) Issue {
	ref := BranchMarkerRef(upstream, branch)
	var b strings.Builder
	fmt.Fprintf(&b, "The upstream watch found new commits on **%s** that are not in this fork.\n\n", ref)
	fmt.Fprintf(&b, "**Upstream branch:** %s (https://github.com/%s/tree/%s)\n", ref, strings.TrimSpace(upstream), branch)
	renderCommitRange(&b, commits)
	renderCommitList(&b, commits)
	b.WriteString("\nPort the whole range by merging the upstream branch into this fork: title the PR `")
	fmt.Fprintf(&b, "chore: sync upstream %s", ref)
	b.WriteString("`, label it `upstream-sync` so hive lands it as a merge commit, not a squash, and close this issue when that PR merges.\n")
	b.WriteString("\n")
	b.WriteString(BranchMarker(upstream, branch))
	b.WriteString("\n")
	var labels []string
	if l := strings.TrimSpace(label); l != "" {
		labels = []string{l}
	}
	labels = config.WithOriginLabel(labels, config.OriginSourceGovernor)
	return Issue{Title: CommitSyncIssueTitle(upstream, branch), Body: b.String(), Labels: labels}
}

// RenderCommitSection renders the appendix a later run adds to a rolling sync
// issue for the commits it has not listed before.
func RenderCommitSection(upstream, branch string, commits []BranchCommit) string {
	if len(commits) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "### New upstream commits on %s\n\n", BranchMarkerRef(upstream, branch))
	renderCommitRange(&b, commits)
	renderCommitList(&b, commits)
	return strings.TrimSpace(b.String())
}

// AppendCommitSection inserts section before the issue's hidden marker, so
// the marker stays the last line a consumer can find. A body without a marker
// gets the section appended.
func AppendCommitSection(body, section string) string {
	section = strings.TrimSpace(section)
	if section == "" {
		return body
	}
	if i := strings.LastIndex(body, markerPrefix); i >= 0 {
		return strings.TrimRight(body[:i], "\n") + "\n\n" + section + "\n\n" + body[i:]
	}
	return strings.TrimRight(body, "\n") + "\n\n" + section + "\n"
}

// renderCommitRange writes the oldest..newest short SHA and date range.
func renderCommitRange(b *strings.Builder, commits []BranchCommit) {
	if len(commits) == 0 {
		return
	}
	oldest, newest := commits[0], commits[len(commits)-1]
	b.WriteString("**Range:** ")
	fmt.Fprintf(b, "`%s`..`%s`", shortSHA(oldest.SHA), shortSHA(newest.SHA))
	if !oldest.Timestamp.IsZero() || !newest.Timestamp.IsZero() {
		fmt.Fprintf(b, " (%s – %s)", commitDay(oldest.Timestamp), commitDay(newest.Timestamp))
	}
	b.WriteString("\n")
}

// renderCommitList writes every commit with its subject and touched files.
func renderCommitList(b *strings.Builder, commits []BranchCommit) {
	if len(commits) == 0 {
		return
	}
	fmt.Fprintf(b, "\n### Commits to sync (%d)\n\n", len(commits))
	for i, c := range commits {
		if i >= maxRenderedCommits {
			fmt.Fprintf(b, "- ... and %d more\n", len(commits)-i)
			break
		}
		fmt.Fprintf(b, "- `%s` %s", shortSHA(c.SHA), c.Subject)
		if len(c.Files) > 0 {
			b.WriteString(" — ")
			for j, f := range c.Files {
				if j >= maxRenderedCommitFiles {
					fmt.Fprintf(b, ", and %d more", len(c.Files)-j)
					break
				}
				if j > 0 {
					b.WriteString(", ")
				}
				fmt.Fprintf(b, "`%s`", f)
			}
		}
		b.WriteString("\n")
	}
}

func commitDay(t time.Time) string {
	if t.IsZero() {
		return "unknown"
	}
	return t.UTC().Format(time.DateOnly)
}

// RenderIssue renders the fork issue for one applicable upstream item. The
// title is "upstream: " plus the upstream title; the body carries the
// upstream link, a summary, the class, the affected files, the difficulty
// estimate and the hidden marker. label is applied as the only label.
func RenderIssue(upstream string, item Item, j Judgement, label string) Issue {
	title := strings.TrimSpace(item.Title)
	if title == "" {
		title = item.Ref
	}
	var b strings.Builder
	kind := "pull request"
	if item.Kind == KindRelease {
		kind = "release"
	}
	fmt.Fprintf(&b, "The upstream watch found an upstream %s that may need porting to this fork.\n\n", kind)
	fmt.Fprintf(&b, "**Upstream:** %s (%s)\n", MarkerRef(upstream, item), item.HTMLURL)
	fmt.Fprintf(&b, "**Class:** %s\n", j.Class)
	fmt.Fprintf(&b, "**Port difficulty:** %s", j.Difficulty)
	if item.Kind == KindPR {
		fmt.Fprintf(&b, " (%d files, +%d/-%d lines)", len(item.Files), item.Additions, item.Deletions)
	}
	b.WriteString("\n")
	if summary := summarize(item.Body); summary != "" {
		b.WriteString("\n### Summary\n\n")
		b.WriteString(summary)
		b.WriteString("\n")
	}
	files := j.Present
	if len(files) == 0 {
		files = item.Files
	}
	if len(files) > 0 {
		fmt.Fprintf(&b, "\n### Affected files (%d)\n\n", len(files))
		for i, f := range files {
			if i >= maxRenderedFiles {
				fmt.Fprintf(&b, "- ... and %d more\n", len(files)-i)
				break
			}
			fmt.Fprintf(&b, "- `%s`\n", f)
		}
	}
	renderReleaseCommits(&b, item)
	b.WriteString("\nPort the change if it still applies. To dismiss it, run `hive-open-issue close --repo <owner/repo> <issue-number> --state-reason not_planned` against this issue; a dismissed upstream change is never filed again.\n")
	b.WriteString("\n")
	b.WriteString(Marker(upstream, item))
	b.WriteString("\n")
	var labels []string
	if l := strings.TrimSpace(label); l != "" {
		labels = []string{l}
	}
	// The watch files on the governor's behalf; origin/governor is its
	// provenance label (the forge auto-creates unknown labels on create).
	labels = config.WithOriginLabel(labels, config.OriginSourceGovernor)
	return Issue{Title: issueshape.AgentIssueTitle(config.OriginSourceGovernor, titlePrefix+title), Body: b.String(), Labels: labels}
}

// summarize trims the upstream body to a bounded summary.
func summarize(body string) string {
	body = strings.TrimSpace(body)
	r := []rune(body)
	if len(r) <= maxSummaryRunes {
		return body
	}
	return strings.TrimSpace(string(r[:maxSummaryRunes])) + "\n\n_(truncated)_"
}

// renderReleaseCommits lists a release's commits still to port and says how
// many were left out because the fork itself sent them upstream
// (hivecommons/hive#22490). It writes nothing when the commit list is
// unknown.
func renderReleaseCommits(b *strings.Builder, item Item) {
	if item.Kind != KindRelease || (item.Commits == nil && item.ForkOriginCommits == 0) {
		return
	}
	fmt.Fprintf(b, "\n### Commits to port (%d)\n\n", len(item.Commits))
	b.WriteString("Break this release down from this list only: it is every upstream commit since the previous release, less the ones this fork already has.\n\n")
	for i, c := range item.Commits {
		if i >= maxRenderedCommits {
			fmt.Fprintf(b, "- ... and %d more\n", len(item.Commits)-i)
			break
		}
		sha := shortSHA(c.SHA)
		if c.Subject != "" {
			fmt.Fprintf(b, "- `%s` %s\n", sha, c.Subject)
		} else {
			fmt.Fprintf(b, "- `%s`\n", sha)
		}
	}
	if item.ForkOriginCommits > 0 {
		fmt.Fprintf(b, "\n%d %s left out as fork-origin: %s upstream pull request came from this fork, which already has the change.\n",
			item.ForkOriginCommits, plural(item.ForkOriginCommits, "commit was", "commits were"), plural(item.ForkOriginCommits, "its", "their"))
	} else {
		b.WriteString("\nNo commits were left out as fork-origin.\n")
	}
	if item.CommitsTruncated {
		fmt.Fprintf(b, "\nThe release has more than %d commits; only the first %d were read and checked.\n", maxReleaseCommits, maxReleaseCommits)
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
