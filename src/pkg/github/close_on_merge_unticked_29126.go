package github

import (
	"context"
	"fmt"
	"log/slog"
	"path"
	"regexp"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// This file holds the signals close-on-merge reads in the target issue's own
// body before it closes: the unticked task-list gate of
// hivecommons/hive#29126 (option B) and the cited-path helpers the coverage
// check and the task-list sweep share, moved here from close_on_merge.go so
// that file stays within its .go-file-size-ratchet baseline.

// closeOnMergeUntickedMarker prefixes the one comment close-on-merge leaves
// when it withholds a close over unticked task-list boxes, mirroring the
// taskListSweepMarker pattern: the marker lets the next pass edit its prior
// comment in place instead of stacking a fresh one per sweep. It must not
// contain CloseOnMergeMarker as a substring — closeOnMergeMarkers matches
// that marker issue-wide and would read this note as a completed close.
const closeOnMergeUntickedMarker = "<!-- hive:close-on-merge-unticked -->"

// closeOnMergeUntickedComment is the note posted on an issue whose own body
// still has unticked task-list boxes when a merged PR claims it: it names the
// PR, says how many boxes remain, and tells a person how to finish. The
// counts make the body change as boxes are ticked, so the in-place edit stays
// truthful without a second comment.
func closeOnMergeUntickedComment(prNumber, checked, unchecked int) string {
	return fmt.Sprintf("%s\nclose-on-merge: PR #%d merged and claims this issue, but its body still has %d unticked task-list box(es) (%d of %d ticked), so hive is leaving it open. Tick the boxes once the work is done and the close sweep will close it on a later pass, or close the issue by hand.",
		closeOnMergeUntickedMarker, prNumber, unchecked, checked, checked+unchecked)
}

// closeOnMergeUntickedNoteAllowed consults the write-back gate for the
// unticked-boxes note before any of its writes: the note is close-on-merge's
// write on an issue the hive did not open, so it asks with the same kind the
// close would (KindIssueClose) — wherever the policy admits the lane's close
// comment it admits the note that withholds one, and a refusal withholds
// both (the note is the close's stand-in; posting neither is the gate's
// answer, not a half state).
func (c *Client) closeOnMergeUntickedNoteAllowed(repo string, issue *gh.Issue) bool {
	author := safeGetLogin(issue.GetUser())
	item := writeback.Item{Number: issue.GetNumber(), Author: author, Labels: issueLabelNames(issue.Labels), CreatedAt: issue.GetCreatedAt().Time, HiveAuthored: c.IsHiveAuthorLogin(author)}
	return c.WritebackAllowed(repo, item, writeback.KindIssueClose, "unticked task-list boxes note").Allowed
}

// ensureCloseOnMergeUntickedNote posts desired's body as the issue's one
// unticked-boxes note, or edits the prior note in place, following
// ensureSweepComment's create-or-edit-or-noop pattern. Its writes are gated:
// closeOnMergeUntickedNoteAllowed was consulted before it runs.
func (c *Client) ensureCloseOnMergeUntickedNote(ctx context.Context, owner, repo string, number, prNumber, checked, unchecked int) error {
	desired := closeOnMergeUntickedComment(prNumber, checked, unchecked)
	comments, err := c.listIssueComments(ctx, owner, repo, number)
	if err != nil {
		return err
	}
	for _, cm := range comments {
		if cm == nil || !strings.Contains(cm.GetBody(), closeOnMergeUntickedMarker) {
			continue
		}
		if cm.GetBody() == desired {
			return nil
		}
		_, _, err := c.client.Issues.EditComment(ctx, owner, repo, cm.GetID(), &gh.IssueComment{Body: gh.Ptr(desired)}) // writeback:gated: closeOnMergeUntickedNoteAllowed consulted before the note is posted
		if err != nil {
			return fmt.Errorf("editing unticked-boxes note on %s/%s#%d: %w", owner, repo, number, err)
		}
		return nil
	}
	_, _, err = c.client.Issues.CreateComment(ctx, owner, repo, number, &gh.IssueComment{Body: gh.Ptr(desired)}) // writeback:gated: closeOnMergeUntickedNoteAllowed consulted before the note is posted
	if err != nil {
		return fmt.Errorf("creating unticked-boxes note on %s/%s#%d: %w", owner, repo, number, err)
	}
	return nil
}

// mergedPRUntickedHoldLogged remembers, per issue and PR, that the stage
// sweep already said at INFO that it is leaving an unticked-boxes issue open.
var mergedPRUntickedHoldLogged coveredByPRLabelState

// mergedPRIssueStageHeldForUntickedBoxes reports whether the issue stage
// sweep must leave the issue alone, with no "Fixed by" note and no close,
// because the issue body still has unticked task-list boxes.
func mergedPRIssueStageHeldForUntickedBoxes(client *Client, in IssueStageInput, logger *slog.Logger) bool {
	checked, unchecked := countTaskListBoxes(in.Body)
	if unchecked == 0 {
		return false
	}
	if logger == nil {
		return true
	}
	pr := 0
	if in.Claim != nil {
		pr = in.Claim.PRNumber
	}
	owner, name := "", in.Repo
	if client != nil {
		owner, name = client.splitRepo(in.Repo)
	}
	key := fmt.Sprintf("%s/%s#%d pr=%d", owner, name, in.Number, pr)
	const msg = "issue stage labels: merged PR names an issue with unticked task-list boxes; leaving it open and writing nothing"
	if mergedPRUntickedHoldLogged.has(key) {
		logger.Debug(msg, "repo", in.Repo, "issue", in.Number, "pr", pr, "checked", checked, "unchecked", unchecked)
		return true
	}
	mergedPRUntickedHoldLogged.mark(key)
	logger.Info(msg, "repo", in.Repo, "issue", in.Number, "pr", pr, "checked", checked, "unchecked", unchecked)
	return true
}

// mergedPRUntickedFallIsProgress reports whether the issue stage sweep is
// moving an issue with unticked task-list boxes to its unclaimed stage because
// the PR that claimed it with a closing keyword merged, so no regression is
// booked or narrated.
func mergedPRUntickedFallIsProgress(in IssueStageInput, stage stagelabels.Stage) bool {
	if stage != stagelabels.Actionable && stage != stagelabels.TriageNeeded && stage != stagelabels.OpenForDiscussion {
		return false
	}
	if in.Claim == nil || !in.Claim.MergedPR || !in.Claim.Closing {
		return false
	}
	_, unchecked := countTaskListBoxes(in.Body)
	return unchecked > 0
}

var citedPathTokenPattern = regexp.MustCompile("`([^`\n]+)`")

var citedPathExtensions = map[string]bool{
	"go": true, "mod": true, "sum": true, "md": true, "mdx": true, "yml": true, "yaml": true,
	"json": true, "js": true, "mjs": true, "cjs": true, "ts": true, "tsx": true, "jsx": true,
	"py": true, "sh": true, "bash": true, "toml": true, "txt": true, "rs": true, "java": true,
	"kt": true, "rb": true, "php": true, "c": true, "h": true, "cc": true, "cpp": true, "hpp": true,
	"cs": true, "swift": true, "css": true, "scss": true, "html": true, "sql": true, "proto": true,
	"tf": true, "xml": true, "ini": true, "cfg": true, "conf": true, "lock": true, "vue": true,
	"svelte": true, "tpl": true, "tmpl": true, "gradle": true, "ps1": true, "dockerfile": true,
}

var citedPathBasenames = map[string]bool{
	"Makefile": true, "Dockerfile": true, "Containerfile": true, "CODEOWNERS": true, "Gemfile": true,
}

// issueCitedPaths returns the backtick-quoted tokens in an issue body that
// look like repository file paths (a known file extension or basename, or a
// directory with a trailing slash), normalised and de-duplicated in order.
// Line suffixes such as `:48` or `#L48` are dropped.
func issueCitedPaths(body string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range citedPathTokenPattern.FindAllStringSubmatch(body, -1) {
		p, ok := normalizeCitedPath(m[1])
		if !ok || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

func normalizeCitedPath(tok string) (string, bool) {
	tok = strings.TrimSpace(tok)
	if tok == "" || strings.Contains(tok, "://") || strings.ContainsAny(tok, " \t()<>{}[]=$*?,;\"'|!") {
		return "", false
	}
	if i := strings.IndexAny(tok, ":#"); i >= 0 {
		tok = tok[:i]
	}
	tok = strings.TrimPrefix(tok, "./")
	tok = strings.TrimPrefix(tok, "/")
	if tok == "" || strings.HasPrefix(tok, "-") || strings.HasPrefix(tok, "@") || strings.Contains(tok, "..") {
		return "", false
	}
	if strings.HasSuffix(tok, "/") {
		return tok, len(tok) > 1
	}
	base := path.Base(tok)
	if citedPathBasenames[base] {
		return tok, true
	}
	ext := strings.TrimPrefix(path.Ext(base), ".")
	if ext == "" || !citedPathExtensions[strings.ToLower(ext)] {
		return "", false
	}
	return tok, true
}

// untouchedCitedPaths returns the cited paths no changed file matches. A
// cited directory matches any file under it; a cited path matches a changed
// file when either is a slash-bounded suffix of the other, so a bare basename
// or a path relative to a different root still counts.
func untouchedCitedPaths(cited, changed []string) []string {
	var out []string
	for _, p := range cited {
		if !citedPathTouched(p, changed) {
			out = append(out, p)
		}
	}
	return out
}

func citedPathTouched(cited string, changed []string) bool {
	for _, f := range changed {
		f = strings.TrimPrefix(strings.TrimSpace(f), "/")
		if f == "" {
			continue
		}
		if strings.HasSuffix(cited, "/") {
			if strings.HasPrefix(f, cited) || strings.Contains(f, "/"+cited) {
				return true
			}
			continue
		}
		if f == cited || strings.HasSuffix(f, "/"+cited) || strings.HasSuffix(cited, "/"+f) {
			return true
		}
	}
	return false
}
