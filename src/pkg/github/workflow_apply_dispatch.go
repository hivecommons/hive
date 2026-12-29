package github

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/effects"
)

// Workflow-applier lane, hive side (hivecommons/hive#22004, #22018). The
// hive's App token cannot push under .github/workflows/, so when a maintainer
// approves a parked issue that carries a workflow diff, the hive hands the
// diff to the applier workflow installed in the target repo (#22017) with one
// repository_dispatch. The App needs no new permission: the dispatch call is
// the only write. Under Option C (#22015) the applier is the validation
// layer, not the pusher: a dispatched run verifies the diff (scope guard,
// sha256, the attested approval from #22272, git apply --check) and records
// the validated diff as a run artifact plus job summary for a maintainer to
// push. The applier never pushes and never opens a PR: its ephemeral token
// cannot be granted the Workflows permission, and the App does not hold it
// either.
const (
	// WorkflowApplyEventType is the repository_dispatch event type the
	// applier workflow listens for; the payload contract is fixed in #22017.
	WorkflowApplyEventType = "hive.workflow-apply.v1"
	// workflowApplyEffectKind journals each dispatch like the integration
	// preparation effect, keyed per approval.
	workflowApplyEffectKind = "workflow_apply_dispatch"
	// workflowApplyMaxDiffBytes is the same request cap
	// DispatchIntegrationPreparation applies.
	workflowApplyMaxDiffBytes = 32 << 10
	// workflowApplierPath is where #22017 installs the applier. A repo
	// without it gets no dispatch.
	workflowApplierPath = ".github/workflows/hive-workflow-applier.yml"
	// workflowApplierCanonicalOwner/Repo hold the canonical applier at
	// workflowApplierPath on their default branch. An installed copy whose
	// blob differs gets no dispatch (#22744): its approval checks may predate
	// a fix, so drift is refused visibly rather than left running.
	workflowApplierCanonicalOwner = "hivecommons"
	workflowApplierCanonicalRepo  = "hive"
	// workflowApplyScope is the only tree a dispatched diff may touch.
	workflowApplyScope = ".github/workflows/"
	// workflowApplyMarkerPrefix marks the hive's one reply per approval, so a
	// repeat sweep never dispatches or refuses the same approval twice.
	workflowApplyMarkerPrefix = "<!-- hive:workflow-apply "
)

// WorkflowApplyRequest is one approved workflow diff bound for the applier.
type WorkflowApplyRequest struct {
	// Repo is the target owner/name the applier runs in.
	Repo string
	// Issue and IssueRepo name the approved issue.
	Issue     int
	IssueRepo string
	// CommentURL is the comment (or issue) the diff was posted in.
	CommentURL string
	// Approver is the login whose approval was accepted.
	Approver string
	// Diff is the normalised diff; DiffSHA256 its digest.
	Diff       string
	DiffSHA256 string
	// Key identifies the approval; one dispatch per key.
	Key string
}

var (
	workflowDiffGitHeader  = regexp.MustCompile(`^diff --git a/(.*) b/(.*)$`)
	workflowDiffFileHeader = regexp.MustCompile(`^(?:---|\+\+\+) (?:a/|b/)?([^\t]*)`)
	workflowDiffRename     = regexp.MustCompile(`^(?:rename|copy) (?:from|to) (.*)$`)
	workflowDiffBinary     = regexp.MustCompile(`^(?:GIT binary patch|Binary files )`)
	workflowDiffLinkMode   = regexp.MustCompile(`^(?:new file mode|new mode|old mode|deleted file mode) (?:120000|160000)\b`)
	workflowApplyTarget    = regexp.MustCompile(`(?im)^\s*Target:\s*` + "`?" + `([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)` + "`?" + `\s*$`)
)

// normalizeWorkflowDiff is the #22017 normalisation: CRLF to LF, trailing
// newlines stripped, exactly one newline appended.
func normalizeWorkflowDiff(diff string) string {
	diff = strings.ReplaceAll(diff, "\r\n", "\n")
	diff = strings.TrimRight(diff, "\n")
	if diff == "" {
		return ""
	}
	return diff + "\n"
}

// workflowDiffSHA256 is the digest the applier recomputes before applying.
func workflowDiffSHA256(normalized string) string {
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:])
}

// lastWorkflowDiffBlock returns the last complete fenced `diff` block in a
// markdown body, normalised, or "".
func lastWorkflowDiffBlock(body string) string {
	blocks := workflowDiffBlocks(body)
	if len(blocks) == 0 {
		return ""
	}
	return blocks[len(blocks)-1]
}

// workflowDiffBlocks returns every complete, non-empty fenced `diff` block in
// a markdown body, normalised, in order.
func workflowDiffBlocks(body string) []string {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	var blocks []string
	for i := 0; i < len(lines); i++ {
		open := strings.TrimSpace(lines[i])
		fence := workflowFenceRun(open)
		if fence == "" || !strings.EqualFold(strings.TrimSpace(open[len(fence):]), "diff") {
			continue
		}
		var block []string
		closed := false
		for j := i + 1; j < len(lines); j++ {
			line := strings.TrimSpace(lines[j])
			if strings.HasPrefix(line, fence) && strings.Trim(line, fence[:1]) == "" {
				closed, i = true, j
				break
			}
			block = append(block, lines[j])
		}
		if !closed {
			break
		}
		if d := normalizeWorkflowDiff(strings.Join(block, "\n")); d != "" {
			blocks = append(blocks, d)
		}
	}
	return blocks
}

// workflowFenceRun returns the opening run of three or more backticks or
// tildes on a trimmed line, or "".
func workflowFenceRun(line string) string {
	if len(line) < 3 || (line[0] != '`' && line[0] != '~') {
		return ""
	}
	n := 0
	for n < len(line) && line[n] == line[0] {
		n++
	}
	if n < 3 {
		return ""
	}
	return line[:n]
}

// workflowDiffPaths returns each path the diff's headers name, once, in order.
func workflowDiffPaths(diff string) []string {
	seen := map[string]bool{}
	var paths []string
	addPath := func(p string) {
		if !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	for _, line := range strings.Split(diff, "\n") {
		if m := workflowDiffGitHeader.FindStringSubmatch(line); m != nil {
			addPath(m[1])
			addPath(m[2])
		}
		if m := workflowDiffFileHeader.FindStringSubmatch(line); m != nil && m[1] != "/dev/null" {
			addPath(m[1])
		}
		if m := workflowDiffRename.FindStringSubmatch(line); m != nil {
			addPath(m[1])
		}
	}
	return paths
}

// workflowDiffNamesWorkflow reports whether any path in the diff mentions
// .github/workflows/, in scope or not.
func workflowDiffNamesWorkflow(diff string) bool {
	for _, p := range workflowDiffPaths(diff) {
		if strings.Contains(strings.ToLower(p), workflowApplyScope) {
			return true
		}
	}
	return false
}

// workflowDiffPathsUnclear reports whether where the diff lands cannot be
// told: it names no readable path, or one with `..`.
func workflowDiffPathsUnclear(diff string) bool {
	paths := workflowDiffPaths(diff)
	for _, p := range paths {
		if strings.Contains(p, "..") {
			return true
		}
	}
	return len(paths) == 0
}

// workflowDiffScopeRefusals is the hive's half of the #22004 scope guard,
// mirroring the applier's: every path the diff names must sit under
// .github/workflows/ without `..`, and binary patches and symlink or
// submodule modes are refused. It returns one reason per refusal; none means
// the diff is in scope.
func workflowDiffScopeRefusals(diff string) []string {
	var refusals []string
	paths := workflowDiffPaths(diff)
	binary, linkMode := false, false
	for _, line := range strings.Split(diff, "\n") {
		switch {
		case workflowDiffBinary.MatchString(line):
			binary = true
		case workflowDiffLinkMode.MatchString(line):
			linkMode = true
		}
	}
	if binary {
		refusals = append(refusals, "binary patches are refused")
	}
	if linkMode {
		refusals = append(refusals, "symlink or submodule changes (mode 120000/160000) are refused")
	}
	if len(paths) == 0 {
		refusals = append(refusals, "no file paths found in the diff")
	}
	for _, p := range paths {
		switch {
		case strings.Contains(p, ".."):
			refusals = append(refusals, fmt.Sprintf("path with `..`: `%s`", p))
		case !strings.HasPrefix(p, workflowApplyScope):
			refusals = append(refusals, fmt.Sprintf("path outside `%s`: `%s`", workflowApplyScope, p))
		}
	}
	return refusals
}

// DispatchWorkflowApply sends one repository_dispatch of
// WorkflowApplyEventType to the target repo, journaled per approval so a
// replay is idempotent. The dispatch triggers validation, not application
// (#22015): the applier's run validates the diff and hands it to a maintainer
// as a run artifact plus summary; it never pushes. It re-runs the scope guard
// first: nothing out of scope leaves the hive whatever the caller checked.
// A 4xx is NotApplied; any other failure is ambiguous and is not retried
// blindly.
func (c *Client) DispatchWorkflowApply(ctx context.Context, req WorkflowApplyRequest) (effects.Result, error) {
	if c == nil || c.client == nil {
		return effects.Result{}, ErrNoGitHubClient
	}
	if !strings.Contains(req.Repo, "/") || !strings.Contains(req.IssueRepo, "/") || req.Issue < 1 ||
		strings.TrimSpace(req.Approver) == "" || strings.TrimSpace(req.Key) == "" {
		return effects.Result{}, fmt.Errorf("workflow apply request incomplete")
	}
	if req.Diff == "" || len(req.Diff) > workflowApplyMaxDiffBytes || normalizeWorkflowDiff(req.Diff) != req.Diff ||
		workflowDiffSHA256(req.Diff) != req.DiffSHA256 {
		return effects.Result{}, fmt.Errorf("workflow apply diff empty, over %d bytes, or digest mismatch", workflowApplyMaxDiffBytes)
	}
	if refusals := workflowDiffScopeRefusals(req.Diff); len(refusals) > 0 {
		return effects.Result{}, fmt.Errorf("workflow apply diff out of scope: %s", strings.Join(refusals, "; "))
	}
	claim := effects.Claim{
		Repo: req.Repo, Kind: workflowApplyEffectKind,
		Target: fmt.Sprintf("%s#%d/%s", req.IssueRepo, req.Issue, req.Key),
		Inputs: map[string]string{"diff_sha256": req.DiffSHA256, "approver": req.Approver, "comment_url": req.CommentURL},
	}
	return effects.Execute(ctx, c.mutationBoundary(), claim, func(ctx context.Context) (effects.Result, error) {
		body := map[string]any{"event_type": WorkflowApplyEventType, "client_payload": map[string]any{
			"issue": req.Issue, "issue_repo": req.IssueRepo, "comment_url": req.CommentURL,
			"approver": req.Approver, "diff": req.Diff, "diff_sha256": req.DiffSHA256,
		}}
		rpc, err := c.client.NewRequest(http.MethodPost, "repos/"+req.Repo+"/dispatches", body)
		if err != nil {
			return effects.Result{}, effects.NotApplied(err)
		}
		response, err := c.client.Do(ctx, rpc, nil)
		if err != nil {
			if response != nil {
				switch response.StatusCode {
				case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusUnprocessableEntity:
					return effects.Result{}, effects.NotApplied(err)
				}
			}
			return effects.Result{}, err
		}
		if response == nil || response.StatusCode != http.StatusNoContent {
			return effects.Result{}, fmt.Errorf("workflow apply dispatch outcome ambiguous; no blind retry")
		}
		return effects.Result{Provenance: "repository-dispatch-accepted/" + req.DiffSHA256}, nil
	})
}

// isWorkflowApplyApproval reports whether an accepted command approves the
// issue's recommendation, which is what releases a posted workflow diff.
func isWorkflowApplyApproval(command unparkCommand) bool {
	return command.Kind == unparkCommandApprove || (command.Kind == unparkCommandDecision && command.Approval())
}

// workflowApplySource is where the approved diff was posted.
type workflowApplySource struct {
	diff   string
	body   string
	url    string
	id     int64
	author *gh.User
}

// latestWorkflowDiff finds the most recent fenced diff in the issue body or
// a comment posted before the approval (at; zero means no bound), skipping
// the hive's own workflow-apply replies. It reports false when the approval
// is not about workflows: no diff names .github/workflows/ and the latest one
// is clear about which other files it changes (hivecommons/hive#28249).
func latestWorkflowDiff(issue *gh.Issue, comments []*gh.IssueComment, approvalID int64, at time.Time) (workflowApplySource, bool) {
	var src workflowApplySource
	found, namesWorkflow := false, false
	consider := func(next workflowApplySource) {
		if d := lastWorkflowDiffBlock(next.body); d != "" {
			next.diff = d
			src, found = next, true
		}
		namesWorkflow = namesWorkflow || slices.ContainsFunc(workflowDiffBlocks(next.body), workflowDiffNamesWorkflow)
	}
	consider(workflowApplySource{body: issue.GetBody(), url: issue.GetHTMLURL(), author: issue.GetUser()})
	for _, cm := range comments {
		if cm == nil || cm.GetID() == approvalID || strings.Contains(cm.GetBody(), workflowApplyMarkerPrefix) {
			continue
		}
		if !at.IsZero() && cm.GetCreatedAt().Time.After(at) {
			continue
		}
		consider(workflowApplySource{body: cm.GetBody(), url: cm.GetHTMLURL(), id: cm.GetID(), author: cm.GetUser()})
	}
	return src, found && (namesWorkflow || workflowDiffPathsUnclear(src.diff))
}

// workflowApplyAnswered reports whether the hive already answered this
// approval key, read back from its own marked replies only.
func (c *Client) workflowApplyAnswered(comments []*gh.IssueComment, key string) bool {
	marker := workflowApplyMarkerPrefix + key + " -->"
	for _, cm := range comments {
		if cm != nil && strings.Contains(cm.GetBody(), marker) && c.markerAuthorTrusted(cm.GetUser()) {
			return true
		}
	}
	return false
}

// isManagedRepo reports whether owner/name is one of the hive's repos.
func (c *Client) isManagedRepo(full string) bool {
	for _, r := range c.getRepos() {
		o, n := c.splitRepo(r)
		if strings.EqualFold(o+"/"+n, full) {
			return true
		}
	}
	return false
}

// dispatchApprovedWorkflowDiff runs after a maintainer's approval of a parked
// issue is accepted and before the park labels come off. An issue without a
// workflow diff (see latestWorkflowDiff) is untouched. Otherwise the hive
// answers the approval exactly once, marked by key: a refusal listing why, a
// note that no applier is installed or that the installed one is not the
// canonical blob, or the dispatch itself with its audit line and reply.
// approval is the approving comment, nil for a dashboard approval. An error
// means nothing was answered and the caller should retry on a later pass.
func (c *Client) dispatchApprovedWorkflowDiff(ctx context.Context, owner, repo string, issue *gh.Issue, comments []*gh.IssueComment, approval *gh.IssueComment, approver string) error {
	var at time.Time
	var approvalID int64
	if approval != nil {
		at, approvalID = approval.GetCreatedAt().Time, approval.GetID()
	}
	src, ok := latestWorkflowDiff(issue, comments, approvalID, at)
	if !ok {
		return nil
	}
	sum := workflowDiffSHA256(src.diff)
	key := fmt.Sprintf("diff-%d-%s", src.id, sum[:16])
	if approval != nil {
		key = fmt.Sprintf("comment-%d", approvalID)
	}
	if c.workflowApplyAnswered(comments, key) {
		return nil
	}
	number := issue.GetNumber()
	issueRepo := owner + "/" + repo
	target := issueRepo
	if m := workflowApplyTarget.FindStringSubmatch(src.body); m != nil {
		target = m[1]
	}

	var refusals []string
	if !c.isHiveAccount(src.author) {
		trusted, err := c.commenterMayUnpark(ctx, owner, repo, safeGetLogin(src.author), false)
		if err != nil {
			return err
		}
		if !trusted {
			refusals = append(refusals, fmt.Sprintf("the diff was posted by @%s, who has no write access here", safeGetLogin(src.author)))
		}
	}
	if !c.isManagedRepo(target) {
		refusals = append(refusals, fmt.Sprintf("target `%s` is not a repository this hive manages", target))
	}
	if len(src.diff) > workflowApplyMaxDiffBytes {
		refusals = append(refusals, fmt.Sprintf("the diff is %d bytes, over the %d byte cap", len(src.diff), workflowApplyMaxDiffBytes))
	} else {
		refusals = append(refusals, workflowDiffScopeRefusals(src.diff)...)
	}
	if len(refusals) > 0 {
		if c.logger != nil {
			c.logger.Warn("workflow diff refused by scope guard; not dispatched",
				"repo", issueRepo, "issue", number, "approver", approver, "target", target, "diff_sha256", sum, "refusals", strings.Join(refusals, "; "))
		}
		return c.postWorkflowApplyReply(ctx, owner, repo, number, key, renderWorkflowApplyRefusal(approver, src.url, refusals))
	}

	tOwner, tName := c.splitRepo(target)
	installed, _, resp, err := c.client.Repositories.GetContents(ctx, tOwner, tName, workflowApplierPath, nil)
	if err != nil {
		if resp == nil || resp.StatusCode != http.StatusNotFound {
			return fmt.Errorf("checking for the workflow applier in %s: %w", target, err)
		}
		if c.logger != nil {
			c.logger.Warn("workflow diff approved but no applier installed; not dispatched",
				"repo", issueRepo, "issue", number, "approver", approver, "target", target, "diff_sha256", sum)
		}
		return c.postWorkflowApplyReply(ctx, owner, repo, number, key, fmt.Sprintf(
			"Workflow diff not dispatched: `%s` is not installed in `%s` (hivecommons/hive#22017). Approved by @%s; diff sha256 `%s`.",
			workflowApplierPath, target, approver, sum))
	}
	// The canonical repo's own default-branch copy is the canonical file, so
	// only other targets need the second lookup.
	if !strings.EqualFold(target, workflowApplierCanonicalOwner+"/"+workflowApplierCanonicalRepo) {
		canonical, _, _, err := c.client.Repositories.GetContents(ctx, workflowApplierCanonicalOwner, workflowApplierCanonicalRepo, workflowApplierPath, nil)
		if err != nil {
			return fmt.Errorf("reading the canonical workflow applier: %w", err)
		}
		if canonical.GetSHA() == "" {
			return fmt.Errorf("canonical workflow applier %s/%s:%s has no blob sha", workflowApplierCanonicalOwner, workflowApplierCanonicalRepo, workflowApplierPath)
		}
		if got, want := installed.GetSHA(), canonical.GetSHA(); got != want {
			if c.logger != nil {
				c.logger.Warn("workflow diff approved but installed applier differs from canonical; not dispatched",
					"repo", issueRepo, "issue", number, "approver", approver, "target", target, "diff_sha256", sum,
					"installed_blob", got, "canonical_blob", want)
			}
			return c.postWorkflowApplyReply(ctx, owner, repo, number, key, fmt.Sprintf(
				"Workflow diff not dispatched: the applier in `%s` is blob `%s`, canonical is `%s` (`%s` on %s/%s's default branch); update it first (hivecommons/hive#22744). Approved by @%s; diff sha256 `%s`.",
				target, got, want, workflowApplierPath, workflowApplierCanonicalOwner, workflowApplierCanonicalRepo, approver, sum))
		}
	}

	_, err = c.DispatchWorkflowApply(ctx, WorkflowApplyRequest{
		Repo: target, Issue: number, IssueRepo: issueRepo, CommentURL: src.url,
		Approver: approver, Diff: src.diff, DiffSHA256: sum, Key: key,
	})
	status := "dispatched"
	if err != nil {
		status = "failed"
	}
	if c.logger != nil {
		c.logger.Info("workflow diff dispatch to applier",
			"repo", issueRepo, "issue", number, "approver", approver, "target", target, "diff_sha256", sum, "status", status, "error", err)
	}
	if err != nil {
		// Not retried: a refused or ambiguous dispatch is reported once and
		// left to the maintainer, never replayed blind.
		return c.postWorkflowApplyReply(ctx, owner, repo, number, key, fmt.Sprintf(
			"Workflow diff dispatch to `%s` failed: %v. Approved by @%s; diff sha256 `%s`. Check the Actions runs at https://github.com/%s/actions before applying it by hand.",
			target, err, approver, sum, target))
	}
	return c.postWorkflowApplyReply(ctx, owner, repo, number, key, fmt.Sprintf(
		"Workflow diff dispatched to the applier in `%s` (`%s`). Approved by @%s; source %s; diff sha256 `%s`. The applier validates the diff and never pushes (Option C, hivecommons/hive#22015): a green run uploads the validated diff as its `validated-diff` artifact and summary for a maintainer to push. Runs: https://github.com/%s/actions/workflows/%s",
		target, WorkflowApplyEventType, approver, src.url, sum, target, workflowApplierPath[strings.LastIndex(workflowApplierPath, "/")+1:]))
}

func renderWorkflowApplyRefusal(approver, sourceURL string, refusals []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Workflow diff refused, nothing dispatched. The approval by @%s stands, but the applier only takes diffs confined to `%s`", approver, workflowApplyScope)
	if sourceURL != "" {
		fmt.Fprintf(&b, " (diff: %s)", sourceURL)
	}
	b.WriteString(":\n")
	for _, r := range refusals {
		b.WriteString("\n- " + r)
	}
	return b.String()
}

func (c *Client) postWorkflowApplyReply(ctx context.Context, owner, repo string, number int, key, body string) error {
	marked := workflowApplyMarkerPrefix + key + " -->\n" + body
	created, _, err := c.client.Issues.CreateComment(ctx, owner, repo, number, &gh.IssueComment{Body: gh.Ptr(marked)}) // writeback:solicited reply to a maintainer's /hive approve on this issue
	if err != nil {
		return fmt.Errorf("replying to workflow diff approval on %s/%s#%d: %w", owner, repo, number, err)
	}
	c.learnSelfLogin(created)
	return nil
}
