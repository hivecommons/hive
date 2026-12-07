package github

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/effects"
)

// Workflow-diff dispatch (hivecommons/hive#22018, parent #22004): when a
// maintainer's `/hive approve` (comment or dashboard) is accepted on an issue
// that carries a fenced ```diff block, the hive sends repository_dispatch
// `hive.workflow-apply.v1` to the target repo, where the applier workflow
// (#22017) re-checks the diff, applies it on a branch and opens a PR. The
// hive never writes under .github/workflows/ itself, so no `workflows`
// permission is involved; the dispatch needs only `contents: write`.

const (
	workflowApplyEventType  = "hive.workflow-apply.v1"
	workflowApplyEffectKind = "workflow_apply_dispatch"
	// workflowApplyMaxDiffBytes is the same cap DispatchIntegrationPreparation
	// puts on its request.
	workflowApplyMaxDiffBytes = 32 << 10
	workflowApplyScopePrefix  = ".github/workflows/"
	workflowApplyWorkflowFile = "hive-workflow-applier.yml"
	// workflowApplyMarkerPrefix marks the hive's one reply per approval, so a
	// later pass never dispatches the same approval twice.
	workflowApplyMarkerPrefix = "<!-- hive:workflow-apply approval="
)

var (
	workflowApplyTargetLine = regexp.MustCompile(`(?mi)^\s*Target:\s*` + "`?" + `([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)` + "`?" + `\s*$`)
	workflowApplyFenceOpen  = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})\\s*diff\\s*$")
	workflowApplyGitHeader  = regexp.MustCompile(`^diff --git a/(.*) b/(.*)$`)
	workflowApplyLinkMode   = regexp.MustCompile(`^(new file mode|new mode|old mode|deleted file mode) (120000|160000)\s*$`)
	workflowApplyIndexMode  = regexp.MustCompile(`^index [0-9a-f]+\.\.[0-9a-f]+ (120000|160000)\s*$`)
)

// workflowDiff is the diff an approval refers to and where it was posted.
type workflowDiff struct {
	Text      string
	SourceURL string
}

// workflowDiffSHA256 is the digest the applier recomputes: the diff with
// trailing newlines stripped and exactly one newline appended.
func workflowDiffSHA256(diff string) string {
	sum := sha256.Sum256([]byte(normalizeWorkflowDiff(diff)))
	return hex.EncodeToString(sum[:])
}

func normalizeWorkflowDiff(diff string) string {
	diff = strings.ReplaceAll(diff, "\r\n", "\n")
	return strings.TrimRight(diff, "\n") + "\n"
}

// lastFencedDiff returns the content of the last closed ```diff block in text.
func lastFencedDiff(text string) (string, bool) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	found, last := false, ""
	for i := 0; i < len(lines); i++ {
		m := workflowApplyFenceOpen.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		fence := m[1]
		for j := i + 1; j < len(lines); j++ {
			closing := strings.TrimSpace(lines[j])
			if len(closing) >= len(fence) && strings.Trim(closing, fence[:1]) == "" {
				if body := strings.Join(lines[i+1:j], "\n"); strings.TrimSpace(body) != "" {
					found, last = true, body
				}
				i = j
				break
			}
		}
	}
	return last, found
}

// findApprovedWorkflowDiff returns the most recent diff posted before the
// approval: comments before approval (all of them when approval is nil, the
// dashboard case), then the issue body. Only the hive's own accounts and the
// approver count as authors, so a diff slipped in by someone else just before
// the approval is never what the approver is taken to have approved.
func (c *Client) findApprovedWorkflowDiff(issue *gh.Issue, comments []*gh.IssueComment, approval *gh.IssueComment, approver string) (workflowDiff, bool) {
	trusted := func(user *gh.User) bool {
		login := safeGetLogin(user)
		return (login != "" && strings.EqualFold(login, approver)) || c.isHiveAccount(user)
	}
	end := len(comments)
	if approval != nil {
		end = 0
		for i, cm := range comments {
			if cm == nil {
				continue
			}
			if cm.GetID() == approval.GetID() || !cm.GetCreatedAt().Time.Before(approval.GetCreatedAt().Time) {
				break
			}
			end = i + 1
		}
	}
	for i := end - 1; i >= 0; i-- {
		cm := comments[i]
		if cm == nil || !trusted(cm.GetUser()) {
			continue
		}
		if diff, ok := lastFencedDiff(cm.GetBody()); ok {
			return workflowDiff{Text: diff, SourceURL: cm.GetHTMLURL()}, true
		}
	}
	if issue != nil && trusted(issue.GetUser()) {
		if diff, ok := lastFencedDiff(issue.GetBody()); ok {
			return workflowDiff{Text: diff, SourceURL: issue.GetHTMLURL()}, true
		}
	}
	return workflowDiff{}, false
}

// workflowDiffRefusals runs the hive-side scope guard and returns why the diff
// is refused, one entry per refused path or property; nil means in scope. The
// applier runs the same guard again before `git apply --check`.
func workflowDiffRefusals(diff string) []string {
	var refused []string
	if n := len(diff); n > workflowApplyMaxDiffBytes {
		return []string{fmt.Sprintf("diff is %d bytes, over the %d-byte cap", n, workflowApplyMaxDiffBytes)}
	}
	paths := map[string]bool{}
	var order []string
	add := func(p string) {
		if !paths[p] {
			paths[p] = true
			order = append(order, p)
		}
	}
	for _, line := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "GIT binary patch"), strings.HasPrefix(line, "Binary files "):
			refused = append(refused, "binary patch: "+line)
		case workflowApplyLinkMode.MatchString(line), workflowApplyIndexMode.MatchString(line):
			refused = append(refused, "symlink or submodule mode: "+line)
		}
		if m := workflowApplyGitHeader.FindStringSubmatch(line); m != nil {
			add(m[1])
			add(m[2])
			continue
		}
		if strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ ") {
			p := line[4:]
			if tab := strings.IndexByte(p, '\t'); tab >= 0 {
				p = p[:tab]
			}
			if p == "/dev/null" {
				continue
			}
			p = strings.TrimPrefix(strings.TrimPrefix(p, "a/"), "b/")
			add(p)
			continue
		}
		for _, prefix := range []string{"rename from ", "rename to ", "copy from ", "copy to "} {
			if strings.HasPrefix(line, prefix) {
				add(strings.TrimPrefix(line, prefix))
			}
		}
	}
	if len(order) == 0 {
		refused = append(refused, "no file paths found in the diff")
	}
	for _, p := range order {
		switch {
		case strings.Contains(p, ".."):
			refused = append(refused, "`"+p+"` (contains `..`)")
		case !strings.HasPrefix(p, workflowApplyScopePrefix) || len(p) == len(workflowApplyScopePrefix):
			refused = append(refused, "`"+p+"` (outside `"+workflowApplyScopePrefix+"`)")
		}
	}
	return refused
}

// workflowApplyTarget is the repo the diff applies to: the issue's own repo,
// or one the issue names with a `Target: owner/name` line, which must be a
// repo this hive manages.
func (c *Client) workflowApplyTarget(issueRepo, body string) (string, bool) {
	m := workflowApplyTargetLine.FindStringSubmatch(body)
	if m == nil {
		return issueRepo, true
	}
	want := strings.ToLower(m[1])
	if want == strings.ToLower(issueRepo) {
		return issueRepo, true
	}
	for _, repo := range c.Repositories() {
		owner, name := c.splitRepo(repo)
		if strings.ToLower(owner+"/"+name) == want {
			return owner + "/" + name, true
		}
	}
	return m[1], false
}

func workflowApplyAlreadyHandled(c *Client, comments []*gh.IssueComment, approvalID int64, sha string) bool {
	key := fmt.Sprintf("%s%d sha=%s", workflowApplyMarkerPrefix, approvalID, sha)
	byApproval := fmt.Sprintf("%s%d ", workflowApplyMarkerPrefix, approvalID)
	for _, cm := range comments {
		if cm == nil || !c.markerAuthorTrusted(cm.GetUser()) {
			continue
		}
		body := cm.GetBody()
		// A comment approval is answered once whatever the diff; a dashboard
		// approval (id 0) has no comment of its own, so it keys on the diff.
		if (approvalID > 0 && strings.Contains(body, byApproval)) || strings.Contains(body, key) {
			return true
		}
	}
	return false
}

// dispatchApprovedWorkflowDiff is the hook an accepted approval reaches. It
// does nothing for an issue without a workflow diff. Every failure is logged
// and reported on the issue; none undoes the approval already recorded.
// approval is the approving comment, nil for a dashboard approval.
func (c *Client) dispatchApprovedWorkflowDiff(ctx context.Context, owner, repo string, issue *gh.Issue, comments []*gh.IssueComment, approval *gh.IssueComment, approver string) {
	if c == nil || c.client == nil || issue == nil {
		return
	}
	number := issue.GetNumber()
	issueRepo := owner + "/" + repo
	if comments == nil {
		listed, err := c.listIssueComments(ctx, owner, repo, number)
		if err != nil {
			c.logWorkflowApply("workflow diff check skipped", issueRepo, number, approver, "", "", err)
			return
		}
		comments = listed
	}
	found, ok := c.findApprovedWorkflowDiff(issue, comments, approval, approver)
	if !ok {
		return
	}
	diff := normalizeWorkflowDiff(found.Text)
	sha := workflowDiffSHA256(diff)
	var approvalID int64
	commentURL := found.SourceURL
	if approval != nil {
		approvalID = approval.GetID()
	}
	if workflowApplyAlreadyHandled(c, comments, approvalID, sha) {
		return
	}
	marker := fmt.Sprintf("%s%d sha=%s -->\n", workflowApplyMarkerPrefix, approvalID, sha)
	target, managed := c.workflowApplyTarget(issueRepo, issue.GetBody())
	refused := workflowDiffRefusals(diff)
	if !managed {
		refused = append(refused, "target repository `"+target+"` is not managed by this hive")
	}
	if len(refused) > 0 {
		c.logWorkflowApply("workflow diff refused by scope guard", issueRepo, number, approver, target, sha, nil, "refused", strings.Join(refused, "; "))
		c.replyWorkflowApply(ctx, owner, repo, number, marker+"The approved workflow diff was **not** sent to the applier: the scope guard refused it. The applier only takes diffs that touch `"+
			workflowApplyScopePrefix+"`, with no `..` paths, no binary patches, no symlink or submodule modes, and at most 32 KiB.\n\nRefused:\n- "+strings.Join(refused, "\n- "))
		return
	}
	_, err := c.DispatchWorkflowApply(ctx, target, WorkflowApplyPayload{
		Issue: number, IssueRepo: issueRepo, CommentURL: commentURL, Approver: approver, Diff: diff, DiffSHA256: sha,
	}, approvalID)
	status := "dispatched"
	if err != nil {
		status = "failed"
	}
	c.logWorkflowApply("workflow diff dispatch", issueRepo, number, approver, target, sha, err, "status", status)
	if err != nil {
		c.replyWorkflowApply(ctx, owner, repo, number, fmt.Sprintf("%sThe approved workflow diff (sha256 `%s`) could not be sent to the applier in `%s`: %v\n\nNothing was applied; a maintainer can apply the diff by hand.", marker, sha, target, err))
		return
	}
	c.replyWorkflowApply(ctx, owner, repo, number, fmt.Sprintf("%sSent the workflow diff approved by @%s (sha256 `%s`) to the applier in `%s`. It re-checks the diff and opens a pull request; it never merges. Runs: https://github.com/%s/actions/workflows/%s",
		marker, approver, sha, target, target, workflowApplyWorkflowFile))
}

func (c *Client) replyWorkflowApply(ctx context.Context, owner, repo string, number int, body string) {
	created, _, err := c.client.Issues.CreateComment(ctx, owner, repo, number, &gh.IssueComment{Body: gh.Ptr(body)})
	if err != nil {
		c.logWorkflowApply("workflow diff reply failed", owner+"/"+repo, number, "", "", "", err)
		return
	}
	c.learnSelfLogin(created)
}

// logWorkflowApply writes the lane-log audit line: approver, issue, target
// repo, diff sha256 and the outcome.
func (c *Client) logWorkflowApply(msg, issueRepo string, number int, approver, target, sha string, err error, extra ...any) {
	if c.logger == nil {
		return
	}
	args := append([]any{"repo", issueRepo, "issue", number, "approver", approver, "target", target, "diff_sha256", sha}, extra...)
	if err != nil {
		c.logger.Warn(msg, append(args, "error", err)...)
		return
	}
	c.logger.Info(msg, args...)
}

// WorkflowApplyPayload is the client_payload contract of
// `hive.workflow-apply.v1`, fixed in hivecommons/hive#22017.
type WorkflowApplyPayload struct {
	Issue      int    `json:"issue"`
	IssueRepo  string `json:"issue_repo"`
	CommentURL string `json:"comment_url"`
	Approver   string `json:"approver"`
	Diff       string `json:"diff"`
	DiffSHA256 string `json:"diff_sha256"`
}

// DispatchWorkflowApply sends `hive.workflow-apply.v1` to target through the
// mutation boundary, journaled per issue and approval like the integration
// preparation dispatch. A 4xx is NotApplied; a 204 acknowledges transport
// only, not that the target repo has the applier installed.
func (c *Client) DispatchWorkflowApply(ctx context.Context, target string, payload WorkflowApplyPayload, approvalID int64) (effects.Result, error) {
	if c == nil || c.client == nil {
		return effects.Result{}, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(target)
	if err := validateRepoRef(owner, name); err != nil {
		return effects.Result{}, fmt.Errorf("DispatchWorkflowApply: %w", err)
	}
	if payload.Diff == "" || len(payload.Diff) > workflowApplyMaxDiffBytes || payload.DiffSHA256 != workflowDiffSHA256(payload.Diff) || payload.Approver == "" || payload.Issue < 1 {
		return effects.Result{}, fmt.Errorf("DispatchWorkflowApply: payload incomplete or digest mismatch")
	}
	claim := effects.Claim{
		Repo: owner + "/" + name, Kind: workflowApplyEffectKind,
		Target: payload.IssueRepo + "#" + strconv.Itoa(payload.Issue) + "/" + strconv.FormatInt(approvalID, 10),
		Actor:  payload.Approver,
		Inputs: map[string]string{"diff_sha256": payload.DiffSHA256, "comment_url": payload.CommentURL},
	}
	return effects.Execute(ctx, c.mutationBoundary(), claim, func(ctx context.Context) (effects.Result, error) {
		body := map[string]any{"event_type": workflowApplyEventType, "client_payload": payload}
		rpc, err := c.client.NewRequest(http.MethodPost, "repos/"+owner+"/"+name+"/dispatches", body)
		if err != nil {
			return effects.Result{}, effects.NotApplied(err)
		}
		response, err := c.client.Do(ctx, rpc, nil)
		if err != nil {
			if response != nil && response.StatusCode >= 400 && response.StatusCode < 500 {
				return effects.Result{}, effects.NotApplied(err)
			}
			return effects.Result{}, err
		}
		if response == nil || response.StatusCode != http.StatusNoContent {
			return effects.Result{}, fmt.Errorf("workflow-apply dispatch outcome ambiguous")
		}
		return effects.Result{Provenance: "repository-dispatch-accepted/" + payload.DiffSHA256}, nil
	})
}

// onIssueApprovalAccepted runs after an un-park was accepted and answered.
// Only an approval reaches the workflow-diff dispatch: `/hive approve`, or a
// `/hive decision` whose text is an approval word. comments may be nil.
func (c *Client) onIssueApprovalAccepted(ctx context.Context, owner, repo string, issue *gh.Issue, comments []*gh.IssueComment, approval *gh.IssueComment, command unparkCommand, approver string) {
	if command.Kind != unparkCommandApprove && !(command.Kind == unparkCommandDecision && command.Approval()) {
		return
	}
	c.dispatchApprovedWorkflowDiff(ctx, owner, repo, issue, comments, approval, approver)
}
