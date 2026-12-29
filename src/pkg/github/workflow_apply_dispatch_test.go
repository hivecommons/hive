package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// workflowApplyFront fronts an unparkServer with the endpoints the
// workflow-applier lane adds: the applier file lookup in the target and in
// the canonical repo, and the dispatch.
type workflowApplyFront struct {
	mu         sync.Mutex
	dispatches []map[string]any
	noApplier  bool
	// installedSHA and canonicalSHA are the blob SHAs of the target's and the
	// canonical applier; empty means they match.
	installedSHA, canonicalSHA string
}

func newWorkflowApplyServer(t *testing.T, issues []unparkWireIssue, permissions map[string]string) (*httptest.Server, *unparkServer, *workflowApplyFront) {
	t.Helper()
	inner, rec := newUnparkServer(t, "org", "repo", issues, permissions)
	rec.postAuthor = "hive-bot"
	target, err := url.Parse(inner.URL)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	front := &workflowApplyFront{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/org/repo/dispatches" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			front.mu.Lock()
			front.dispatches = append(front.dispatches, body)
			front.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case strings.HasPrefix(r.URL.Path, "/repos/org/repo/contents/") && r.Method == http.MethodGet:
			if front.noApplier || !strings.HasSuffix(r.URL.Path, workflowApplierPath) {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			sha := front.installedSHA
			if sha == "" {
				sha = "canonical-blob"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"type": "file", "name": "hive-workflow-applier.yml", "path": workflowApplierPath, "sha": sha})
		case r.URL.Path == "/repos/"+workflowApplierCanonicalOwner+"/"+workflowApplierCanonicalRepo+"/contents/"+workflowApplierPath && r.Method == http.MethodGet:
			sha := front.canonicalSHA
			if sha == "" {
				sha = "canonical-blob"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"type": "file", "name": "hive-workflow-applier.yml", "path": workflowApplierPath, "sha": sha})
		default:
			proxy.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server, rec, front
}

const inScopeWorkflowDiff = "diff --git a/.github/workflows/release.yml b/.github/workflows/release.yml\n" +
	"--- a/.github/workflows/release.yml\n" +
	"+++ b/.github/workflows/release.yml\n" +
	"@@ -1 +1 @@\n" +
	"-        run: gh release create \"$TAG\"\n" +
	"+        run: gh release create \"$TAG\" --generate-notes\n"

func workflowDiffComment(id int64, login, diff string) unparkWireComment {
	return humanComment(id, login, "Proposed fix:\n\n```diff\n"+diff+"```\n")
}

func workflowApplyReplies(posted []string) []string {
	var out []string
	for _, body := range posted {
		if strings.Contains(body, workflowApplyMarkerPrefix) {
			out = append(out, body)
		}
	}
	return out
}

func TestWorkflowApplyApprovedDiffDispatchesExactlyOnce(t *testing.T) {
	issues := []unparkWireIssue{parkedIssue(7,
		workflowDiffComment(20, "maintainer", inScopeWorkflowDiff),
		humanComment(21, "maintainer", "/hive approve"))}
	server, rec, front := newWorkflowApplyServer(t, issues, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.Unparked) != 1 {
		t.Fatalf("expected issue 7 un-parked, got %+v", result.Unparked)
	}
	if len(front.dispatches) != 1 {
		t.Fatalf("expected exactly one dispatch, got %d", len(front.dispatches))
	}
	got := front.dispatches[0]
	if got["event_type"] != WorkflowApplyEventType {
		t.Fatalf("event_type = %v", got["event_type"])
	}
	payload, _ := got["client_payload"].(map[string]any)
	if payload["issue"] != float64(7) || payload["issue_repo"] != "org/repo" || payload["approver"] != "maintainer" ||
		payload["comment_url"] != "https://example.test/c/20" || payload["diff"] != inScopeWorkflowDiff ||
		payload["diff_sha256"] != workflowDiffSHA256(inScopeWorkflowDiff) {
		t.Fatalf("payload does not match the #22017 contract: %+v", payload)
	}
	if len(payload) != 6 {
		t.Fatalf("payload carries extra keys: %+v", payload)
	}
	replies := workflowApplyReplies(rec.posted[7])
	if len(replies) != 1 || !strings.Contains(replies[0], "dispatched to the applier") || !strings.Contains(replies[0], "@maintainer") {
		t.Fatalf("expected one audit reply, got %v", replies)
	}

	// A repeat sweep does not dispatch again.
	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	// Nor does a replay of the same approval: the marked reply is the record.
	comments, err := c.listIssueComments(context.Background(), "org", "repo", 7)
	if err != nil {
		t.Fatalf("comments: %v", err)
	}
	var approval *gh.IssueComment
	for _, cm := range comments {
		if cm.GetID() == 21 {
			approval = cm
		}
	}
	issue, _, err := c.client.Issues.Get(context.Background(), "org", "repo", 7)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if err := c.dispatchApprovedWorkflowDiff(context.Background(), "org", "repo", issue, comments, approval, "maintainer"); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if len(front.dispatches) != 1 {
		t.Fatalf("repeat sweep and replay must not dispatch again, got %d", len(front.dispatches))
	}
	if n := len(workflowApplyReplies(rec.posted[7])); n != 1 {
		t.Fatalf("expected still one audit reply, got %d", n)
	}
}

func TestWorkflowApplyUnapprovedIssueDoesNotDispatch(t *testing.T) {
	issues := []unparkWireIssue{parkedIssue(8,
		workflowDiffComment(20, "maintainer", inScopeWorkflowDiff),
		humanComment(21, "maintainer", "/hive decision use option B instead"))}
	server, rec, front := newWorkflowApplyServer(t, issues, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})

	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(front.dispatches) != 0 {
		t.Fatalf("a non-approval decision must not dispatch, got %d", len(front.dispatches))
	}
	if replies := workflowApplyReplies(rec.posted[8]); len(replies) != 0 {
		t.Fatalf("expected no workflow-apply reply, got %v", replies)
	}
}

func TestWorkflowApplyOutOfScopeDiffIsRefused(t *testing.T) {
	diff := inScopeWorkflowDiff +
		"diff --git a/src/main.go b/src/main.go\n--- a/src/main.go\n+++ b/src/main.go\n@@ -1 +1 @@\n-a\n+b\n"
	issues := []unparkWireIssue{parkedIssue(9,
		workflowDiffComment(20, "maintainer", diff),
		humanComment(21, "maintainer", "/hive approve"))}
	server, rec, front := newWorkflowApplyServer(t, issues, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(front.dispatches) != 0 {
		t.Fatalf("out-of-scope diff must not dispatch, got %d", len(front.dispatches))
	}
	replies := workflowApplyReplies(rec.posted[9])
	if len(replies) != 1 || !strings.Contains(replies[0], "refused") || !strings.Contains(replies[0], "`src/main.go`") {
		t.Fatalf("expected one refusal naming src/main.go, got %v", replies)
	}
	if len(result.Unparked) != 1 {
		t.Fatalf("the approval itself still stands, got %+v", result.Unparked)
	}
	// The sender re-checks scope and size, whatever its caller checked.
	normalized := normalizeWorkflowDiff(diff)
	big := normalizeWorkflowDiff(inScopeWorkflowDiff + "+" + strings.Repeat("x", workflowApplyMaxDiffBytes))
	for _, d := range []string{normalized, big} {
		_, err := c.DispatchWorkflowApply(context.Background(), WorkflowApplyRequest{
			Repo: "org/repo", Issue: 9, IssueRepo: "org/repo", Approver: "maintainer", Key: "comment-21",
			Diff: d, DiffSHA256: workflowDiffSHA256(d),
		})
		if err == nil {
			t.Fatalf("DispatchWorkflowApply must refuse an out-of-scope or oversized diff")
		}
	}
	if len(front.dispatches) != 0 {
		t.Fatalf("refused requests must not dispatch, got %d", len(front.dispatches))
	}
}

func TestWorkflowApplyOrdinaryCodeDiff(t *testing.T) {
	code := "diff --git a/src/main.go b/src/main.go\n--- a/src/main.go\n+++ b/src/main.go\n@@ -1 +1 @@\n-a\n+b\n"
	issues := []unparkWireIssue{
		parkedIssue(14,
			workflowDiffComment(20, "maintainer", code),
			humanComment(21, "maintainer", "/hive approve")),
		// A later code diff must not silence the refusal for a workflow diff
		// that will not be dispatched, nor get the earlier one dispatched.
		parkedIssue(15,
			workflowDiffComment(30, "maintainer", inScopeWorkflowDiff),
			workflowDiffComment(31, "maintainer", code),
			humanComment(32, "maintainer", "/hive approve")),
	}
	server, rec, front := newWorkflowApplyServer(t, issues, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.Unparked) != 2 {
		t.Fatalf("both approvals still apply, got %+v", result.Unparked)
	}
	if len(front.dispatches) != 0 {
		t.Fatalf("expected no dispatch, got %d", len(front.dispatches))
	}
	if replies := workflowApplyReplies(rec.posted[14]); len(replies) != 0 {
		t.Fatalf("an ordinary code diff gets no workflow-apply reply, got %v", replies)
	}
	if replies := workflowApplyReplies(rec.posted[15]); len(replies) != 1 || !strings.Contains(replies[0], "`src/main.go`") {
		t.Fatalf("expected one refusal naming src/main.go, got %v", replies)
	}
}

func TestWorkflowApplyWithoutDiffOrApplierDoesNotDispatch(t *testing.T) {
	issues := []unparkWireIssue{
		parkedIssue(10, humanComment(21, "maintainer", "/hive approve")),
		parkedIssue(11, workflowDiffComment(30, "maintainer", inScopeWorkflowDiff), humanComment(31, "maintainer", "/hive approve")),
	}
	server, rec, front := newWorkflowApplyServer(t, issues, map[string]string{"maintainer": "write"})
	front.noApplier = true
	c := newTestClient(t, server, "org", []string{"repo"})

	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(front.dispatches) != 0 {
		t.Fatalf("expected no dispatch, got %d", len(front.dispatches))
	}
	if replies := workflowApplyReplies(rec.posted[10]); len(replies) != 0 {
		t.Fatalf("an issue without a diff is unaffected, got %v", replies)
	}
	if replies := workflowApplyReplies(rec.posted[11]); len(replies) != 1 || !strings.Contains(replies[0], "not installed") {
		t.Fatalf("expected one not-installed reply, got %v", replies)
	}
}

func TestWorkflowApplyDriftedApplierIsNotDispatched(t *testing.T) {
	issues := []unparkWireIssue{parkedIssue(13,
		workflowDiffComment(40, "maintainer", inScopeWorkflowDiff),
		humanComment(41, "maintainer", "/hive approve"))}
	server, rec, front := newWorkflowApplyServer(t, issues, map[string]string{"maintainer": "write"})
	front.installedSHA, front.canonicalSHA = "20dd9b6", "4f1a2c3"
	c := newTestClient(t, server, "org", []string{"repo"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.Unparked) != 1 {
		t.Fatalf("the approval still un-parks issue 13, got %+v", result.Unparked)
	}
	if len(front.dispatches) != 0 {
		t.Fatalf("a drifted applier must not be dispatched to, got %d", len(front.dispatches))
	}
	replies := workflowApplyReplies(rec.posted[13])
	if len(replies) != 1 || !strings.Contains(replies[0], "the applier in `org/repo` is blob `20dd9b6`, canonical is `4f1a2c3`") ||
		!strings.Contains(replies[0], "update it first") {
		t.Fatalf("expected one drift reply naming both blobs, got %v", replies)
	}

	// The drift reply is the record: a repeat sweep neither dispatches nor
	// replies again.
	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if len(front.dispatches) != 0 || len(workflowApplyReplies(rec.posted[13])) != 1 {
		t.Fatalf("repeat sweep must stay quiet, got %d dispatches, replies %v", len(front.dispatches), workflowApplyReplies(rec.posted[13]))
	}
}

func TestWorkflowApplyDashboardApprovalDispatches(t *testing.T) {
	issues := []unparkWireIssue{parkedIssue(12, workflowDiffComment(20, "maintainer", inScopeWorkflowDiff))}
	server, _, front := newWorkflowApplyServer(t, issues, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})

	if _, err := c.RecordOperatorIssueDecision(context.Background(), "org/repo", 12, "maintainer", ""); err != nil {
		t.Fatalf("decision: %v", err)
	}
	if len(front.dispatches) != 1 {
		t.Fatalf("dashboard approval should dispatch once, got %d", len(front.dispatches))
	}
}

func TestWorkflowDiffScopeRefusals(t *testing.T) {
	cases := map[string]string{
		"dot-dot": "diff --git a/.github/workflows/../../x b/.github/workflows/../../x\n",
		"binary":  "diff --git a/.github/workflows/a.yml b/.github/workflows/a.yml\nGIT binary patch\n",
		"symlink": "diff --git a/.github/workflows/a.yml b/.github/workflows/a.yml\nnew file mode 120000\n",
		"module":  "diff --git a/.github/workflows/a b/.github/workflows/a\nnew file mode 160000\n",
		"rename":  "diff --git a/.github/workflows/a.yml b/.github/workflows/a.yml\nrename from .github/workflows/a.yml\nrename to scripts/a.yml\n",
		"no-path": "@@ -1 +1 @@\n-a\n+b\n",
	}
	for name, diff := range cases {
		if got := workflowDiffScopeRefusals(diff); len(got) == 0 {
			t.Errorf("%s: expected a refusal", name)
		}
	}
	if got := workflowDiffScopeRefusals(inScopeWorkflowDiff); len(got) != 0 {
		t.Fatalf("in-scope diff refused: %v", got)
	}
}

func TestLastWorkflowDiffBlockNormalises(t *testing.T) {
	body := "intro\r\n```diff\r\n-a\r\n+b\r\n\r\n```\r\nlater\n~~~diff\n-c\n+d\n~~~\n"
	if got := lastWorkflowDiffBlock(body); got != "-c\n+d\n" {
		t.Fatalf("last block = %q", got)
	}
	if got := lastWorkflowDiffBlock("```diff\n-a\n"); got != "" {
		t.Fatalf("unterminated block must be ignored, got %q", got)
	}
}
