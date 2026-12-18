package github

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

const githubCompareFileLimit = 300

// prRequestMaxScanFiles bounds how many compare files are paged through. The
// compare API stops listing files at 3000; past that the list is incomplete.
const prRequestMaxScanFiles = 3000

// prRequestMaxBaseDriftCommits caps how far a candidate head may sit BEHIND
// its PR base at open time. A working branch cut from the base's own tip is
// behind by however many commits landed since the cut — minutes to hours on
// this path, tens at the outside. A branch cut from a DIFFERENT branch (the
// repository default instead of the PR target, hivecommons/hive#6807) is
// behind by the full divergence between the two lines — observed at 546
// commits, producing 170+-file unmergeable PRs whose diff is mostly the
// target branch's own work rendered as deletions. Opening such a PR silently
// is strictly worse than failing the request: nobody can review it, and
// merging it would revert the target. The limit converts that mistake into a
// loud agent-side rejection with the re-cut instructions in the error.
const prRequestMaxBaseDriftCommits = 100

// prBaseDriftError is a permanent policy mismatch, like
// prContentMetadataError: no change to the request metadata can make a
// wrongly-cut branch mergeable — only re-cutting the branch can.
type prBaseDriftError struct {
	base     string
	head     string
	behindBy int
}

func (e *prBaseDriftError) Error() string {
	return fmt.Sprintf(
		"head %q is %d commits behind base %q (limit %d) — the working branch appears to be cut from a different branch than the PR target; re-create it from the target tip ('git fetch origin %s && git checkout -b <branch> origin/%s'), re-apply your commits, and push again",
		e.head, e.behindBy, e.base, prRequestMaxBaseDriftCommits, e.base, e.base)
}

func prBaseDriftReason(err error) (string, bool) {
	var driftErr *prBaseDriftError
	if !errors.As(err, &driftErr) {
		return "", false
	}
	return driftErr.Error(), true
}

var compareHunkRE = regexp.MustCompile(`^@@ -(?:\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

// prContentMetadataError is a permanent policy mismatch: changing the request
// metadata cannot make the candidate branch safe, but changing the branch can.
// Forge/API errors remain ordinary errors so the watcher retries them.
type prContentMetadataError struct {
	file string
	line int
	kind string
}

func (e *prContentMetadataError) Error() string {
	return fmt.Sprintf("internal %s metadata in %s:%d; attribution and run metadata belong in the PR body or commit trailer, not committed files", e.kind, e.file, e.line)
}

func prContentMetadataReason(err error) (string, bool) {
	var metadataErr *prContentMetadataError
	if !errors.As(err, &metadataErr) {
		return "", false
	}
	return metadataErr.Error(), true
}

// validatePRRequestContent checks only lines added by the candidate branch.
// Existing repository prose and deleted metadata do not block a cleanup PR,
// and neither does an edit of a line that already carried the same marker
// (see addedInternalMetadata).
func (c *Client) validatePRRequestContent(ctx context.Context, req PRRequest) error {
	if c == nil || c.client == nil {
		return ErrNoGitHubClient
	}

	owner, repo := c.splitRepo(strings.TrimSpace(req.Repo))
	base := strings.TrimSpace(req.Base)
	if base == "" {
		resolved, err := c.DefaultBranch(ctx, owner, repo)
		if err != nil {
			return fmt.Errorf("validating PR content metadata: %w", err)
		}
		base = resolved
	}
	head := strings.TrimSpace(req.Head)
	// Unlike two distinct branches with no current diff, a branch compared
	// with itself cannot become a valid PR even if the ref moves.
	if branch := strings.TrimPrefix(head, "refs/heads/"); branch == strings.TrimPrefix(base, "refs/heads/") {
		return &prSameBranchError{branch: branch}
	}
	comparison, resp, err := c.client.Repositories.CompareCommits(ctx, owner, repo, base, head,
		&gh.ListOptions{PerPage: githubCompareFileLimit})
	if err != nil {
		// #5343: a 404 here means the head ref is not on the remote, which on
		// this path almost always means the agent's PUSH failed to
		// authenticate. Report that cause instead of the downstream symptom —
		// the raw error sends an operator to investigate branch creation.
		return fmt.Errorf("validating PR content metadata: %w",
			c.diagnoseCompareFailure(ctx, owner, repo, base, head, err))
	}
	if comparison == nil {
		return fmt.Errorf("validating PR content metadata in %s/%s diff %s...%s: GitHub returned an empty comparison", owner, repo, base, head)
	}
	// Base-drift gate (hivecommons/hive#6807), checked BEFORE paging the
	// file list: a branch cut from the wrong line usually also has a huge
	// diff, and this is a permanent rejection with the actual cause.
	if behind := comparison.GetBehindBy(); behind > prRequestMaxBaseDriftCommits {
		return &prBaseDriftError{base: base, head: head, behindBy: behind}
	}
	// The compare endpoint pages its files array (300 per page, commits only on
	// page 1). Page through it so large diffs, such as a forward-merge, are
	// fully scanned. Past prRequestMaxScanFiles the list is incomplete on
	// GitHub's side, so the scan is skipped with a warning rather than failing:
	// a hard error here can never succeed on retry and would block the PR.
	files := comparison.Files
	for resp.NextPage != 0 && len(files) < prRequestMaxScanFiles {
		next, r, err := c.client.Repositories.CompareCommits(ctx, owner, repo, base, head,
			&gh.ListOptions{PerPage: githubCompareFileLimit, Page: resp.NextPage})
		if err != nil {
			return fmt.Errorf("validating PR content metadata: %w", err)
		}
		if next == nil || len(next.Files) == 0 {
			break
		}
		files = append(files, next.Files...)
		resp = r
	}
	if len(files) >= prRequestMaxScanFiles && resp.NextPage != 0 {
		c.logger.Warn("skipping PR content metadata scan: diff exceeds compare file listing ceiling",
			"repo", owner+"/"+repo, "base", base, "head", head, "files", len(files))
		return nil
	}
	for _, file := range files {
		if file == nil || file.GetPatch() == "" {
			continue
		}
		line, kind, found := addedInternalMetadata(file.GetPatch())
		if found {
			return &prContentMetadataError{file: file.GetFilename(), line: line, kind: kind}
		}
	}
	return nil
}

// attributionMarker classifies one patch line body (without its +/- prefix).
// It returns the marker kind and a normalized key identifying the marker, or
// an empty kind when the line carries none. Marker strings are assembled from
// fragments so this detector's own source is not itself a match.
func attributionMarker(body string) (kind, key string) {
	filedPrefix := strings.ToLower("Filed" + " by ")
	agentSuffix := " agent (acmm"
	hivePrefix := strings.ToLower("hive" + ":")

	lower := strings.ToLower(strings.TrimSpace(body))
	if filed := strings.Index(lower, filedPrefix); filed >= 0 {
		rest := lower[filed+len(filedPrefix):]
		if agent := strings.Index(rest, agentSuffix); agent >= 0 {
			return "agent attribution", rest[:agent+len(agentSuffix)]
		}
	}
	trimmed := strings.TrimSpace(strings.TrimLeft(lower, "—-"))
	// Only the run footer's shape counts: "hive:" followed by its first
	// key=value field (agent=…, backend=…). A bare "hive:" prefix is ordinary
	// code or config in managed repositories: a JS/TS object key
	// (`hive: { ...shared },`) or a YAML map (`hive:`) (hivecommons/hive#23347).
	if rest, ok := strings.CutPrefix(trimmed, hivePrefix); ok && hiveFooterFieldRE.MatchString(rest) {
		return "hive run", hivePrefix
	}
	return "", ""
}

// hiveFooterFieldRE matches the first key=value field of the run footer, as it
// follows the footer's "hive:" lead.
var hiveFooterFieldRE = regexp.MustCompile(`^\s+[a-z][a-z0-9_]*=\S`)

// addedInternalMetadata scans a unified patch and returns the new-file line of
// the first leaked attribution marker. A marker on an added line is tolerated
// when the same marker (kind and key) is also on a removed line of the same
// patch: that is an edit of a line that already carried the marker on the
// base (e.g. a forward-merge carrying a wording change), not a new leak. A
// marker that is only added is still reported.
func addedInternalMetadata(patch string) (line int, kind string, found bool) {
	removed := map[string]bool{}
	inHunk := false
	for _, text := range strings.Split(patch, "\n") {
		if compareHunkRE.MatchString(text) {
			inHunk = true
			continue
		}
		if !inHunk || text == "" || text[0] != '-' || strings.HasPrefix(text, "---") {
			continue
		}
		if k, key := attributionMarker(text[1:]); k != "" {
			removed[k+"\x00"+key] = true
		}
	}

	newLine := 0
	inHunk = false
	scanner := bufio.NewScanner(strings.NewReader(patch))
	for scanner.Scan() {
		text := scanner.Text()
		if match := compareHunkRE.FindStringSubmatch(text); match != nil {
			newLine, _ = strconv.Atoi(match[1])
			inHunk = true
			continue
		}
		if !inHunk || text == "" {
			continue
		}
		switch text[0] {
		case '+':
			if strings.HasPrefix(text, "+++") {
				continue
			}
			if k, key := attributionMarker(text[1:]); k != "" && !removed[k+"\x00"+key] {
				return newLine, k, true
			}
			newLine++
		case '-':
			// Removed lines do not exist in the candidate tree.
		case ' ':
			newLine++
		case '\\':
			// "No newline at end of file" marker.
		}
	}
	return 0, "", false
}
