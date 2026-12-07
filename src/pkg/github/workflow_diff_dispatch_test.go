package github

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const testWorkflowDiff = "diff --git a/.github/workflows/ci.yml b/.github/workflows/ci.yml\n" +
	"--- a/.github/workflows/ci.yml\n" +
	"+++ b/.github/workflows/ci.yml\n" +
	"@@ -1,1 +1,1 @@\n" +
	"-name: CI\n" +
	"+name: Build\n"

func fencedDiff(diff string) string {
	return "Proposed change:\n\n```diff\n" + diff + "```\n"
}

func workflowDiffIssue(number int, diff string, comments ...unparkWireComment) unparkWireIssue {
	issue := parkedIssue(number, comments...)
	issue.Body += "\n" + fencedDiff(diff)
	return issue
}

func newWorkflowDiffClient(t *testing.T, issues []unparkWireIssue) (*Client, *unparkServer) {
	t.Helper()
	server, rec := newUnparkServer(t, "org", "repo", issues, map[string]string{"maintainer": "write"})
	rec.postAuthor = "hive[bot]"
	c := newTestClient(t, server, "org", []string{"repo"})
	c.SetHiveIdentity(HiveIdentity{AppLogin: "hive[bot]"})
	return c, rec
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

func TestWorkflowDiffSHA256NormalisesTrailingNewlines(t *testing.T) {
	want := sha256.Sum256([]byte("abc\n"))
	for _, in := range []string{"abc", "abc\n", "abc\n\n\n", "abc\r\n"} {
		if got := workflowDiffSHA256(in); got != hex.EncodeToString(want[:]) {
			t.Fatalf("sha of %q = %s, want sha256(\"abc\\n\")", in, got)
		}
	}
}

func TestLastFencedDiffTakesTheLastClosedBlock(t *testing.T) {
	text := "```diff\nfirst\n```\nprose\n````diff\nsecond\n```\nstill second\n````\n```diff\nunclosed\n"
	got, ok := lastFencedDiff(text)
	if !ok || got != "second\n```\nstill second" {
		t.Fatalf("lastFencedDiff = %q, %v", got, ok)
	}
	if _, ok := lastFencedDiff("```yaml\nname: x\n```\n"); ok {
		t.Fatal("a non-diff fence must not count")
	}
}

func TestWorkflowDiffRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, diff, want string
	}{
		{"in scope", testWorkflowDiff, ""},
		{"outside workflows", strings.ReplaceAll(testWorkflowDiff, ".github/workflows/ci.yml", "src/main.go"), "`src/main.go`"},
		{"dot-dot", strings.ReplaceAll(testWorkflowDiff, "ci.yml", "../../etc/x"), "contains `..`"},
		{"second file outside", testWorkflowDiff + "diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n", "`README.md`"},
		{"rename out", "diff --git a/.github/workflows/a.yml b/.github/workflows/a.yml\nrename from .github/workflows/a.yml\nrename to scripts/a.yml\n", "`scripts/a.yml`"},
		{"binary", "diff --git a/.github/workflows/x b/.github/workflows/x\nGIT binary patch\nliteral 1\n", "binary patch"},
		{"symlink", "diff --git a/.github/workflows/l b/.github/workflows/l\nnew file mode 120000\n", "symlink or submodule"},
		{"submodule index", "diff --git a/.github/workflows/m b/.github/workflows/m\nindex 1234567..89abcde 160000\n", "symlink or submodule"},
		{"no paths", "@@ -1 +1 @@\n-a\n+b\n", "no file paths"},
		{"oversize", testWorkflowDiff + strings.Repeat("+x\n", workflowApplyMaxDiffBytes/3+1), "byte cap"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := strings.Join(workflowDiffRefusals(tc.diff), "\n")
			if tc.want == "" && got != "" {
				t.Fatalf("in-scope diff refused: %s", got)
			}
			if tc.want != "" && !strings.Contains(got, tc.want) {
				t.Fatalf("refusals %q do not mention %q", got, tc.want)
			}
		})
	}
}

func TestSweepApproveDispatchesWorkflowDiffOnce(t *testing.T) {
	issues := []unparkWireIssue{workflowDiffIssue(7, testWorkflowDiff, humanComment(11, "maintainer", "/hive approve"))}
	c, rec := newWorkflowDiffClient(t, issues)

	for pass := 0; pass < 2; pass++ {
		if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
			t.Fatalf("sweep %d: %v", pass, err)
		}
	}
	if len(rec.dispatches) != 1 {
		t.Fatalf("want exactly one dispatch across two passes, got %d", len(rec.dispatches))
	}
	var body struct {
		EventType string               `json:"event_type"`
		Payload   WorkflowApplyPayload `json:"client_payload"`
	}
	if err := json.Unmarshal([]byte(rec.dispatches[0]), &body); err != nil {
		t.Fatalf("decode dispatch: %v", err)
	}
	p := body.Payload
	if body.EventType != workflowApplyEventType || p.Issue != 7 || p.IssueRepo != "org/repo" || p.Approver != "maintainer" ||
		p.Diff != testWorkflowDiff || p.DiffSHA256 != workflowDiffSHA256(testWorkflowDiff) {
		t.Fatalf("dispatch does not match the #22017 contract: %s", rec.dispatches[0])
	}
	replies := workflowApplyReplies(rec.posted[7])
	if len(replies) != 1 || !strings.Contains(replies[0], "Sent the workflow diff approved by @maintainer") ||
		!strings.Contains(replies[0], "/org/repo/actions/workflows/"+workflowApplyWorkflowFile) {
		t.Fatalf("want one dispatch reply linking the applier runs, got %v", replies)
	}
}

func TestSweepApproveRefusesOutOfScopeWorkflowDiff(t *testing.T) {
	diff := testWorkflowDiff + "diff --git a/Makefile b/Makefile\n--- a/Makefile\n+++ b/Makefile\n@@ -1 +1 @@\n-a\n+b\n"
	issues := []unparkWireIssue{workflowDiffIssue(7, diff, humanComment(11, "maintainer", "/hive approve"))}
	c, rec := newWorkflowDiffClient(t, issues)

	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(rec.dispatches) != 0 {
		t.Fatalf("out-of-scope diff must not be dispatched, got %v", rec.dispatches)
	}
	replies := workflowApplyReplies(rec.posted[7])
	if len(replies) != 1 || !strings.Contains(replies[0], "`Makefile`") || !strings.Contains(replies[0], "not** sent") {
		t.Fatalf("want one refusal reply naming Makefile, got %v", replies)
	}
}

func TestSweepWithoutApprovalOrDiffDoesNotDispatch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		issue unparkWireIssue
	}{
		{"approve without diff", parkedIssue(7, humanComment(11, "maintainer", "/hive approve"))},
		{"non-approval decision", workflowDiffIssue(7, testWorkflowDiff, humanComment(11, "maintainer", "/hive decision B"))},
		{"diff from an untrusted commenter", parkedIssue(7,
			humanComment(10, "drive-by", fencedDiff(testWorkflowDiff)),
			humanComment(11, "maintainer", "/hive approve"))},
		{"diff posted after the approval", parkedIssue(7,
			humanComment(11, "maintainer", "/hive approve"),
			unparkWireComment{ID: 12, Body: fencedDiff(testWorkflowDiff), User: wireUser{Login: "maintainer"}, CreatedAt: unparkSoon(), UpdatedAt: unparkSoon()})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rec := newWorkflowDiffClient(t, []unparkWireIssue{tc.issue})
			if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
				t.Fatalf("sweep: %v", err)
			}
			if len(rec.dispatches) != 0 || len(workflowApplyReplies(rec.posted[7])) != 0 {
				t.Fatalf("want no dispatch and no applier reply, got %v / %v", rec.dispatches, rec.posted[7])
			}
		})
	}
}

func TestSweepApproveTakesTheApproversOwnLatestDiff(t *testing.T) {
	newer := strings.ReplaceAll(testWorkflowDiff, "Build", "Release")
	issues := []unparkWireIssue{workflowDiffIssue(7, testWorkflowDiff,
		humanComment(10, "maintainer", fencedDiff(newer)),
		humanComment(11, "maintainer", "/hive approve"))}
	c, rec := newWorkflowDiffClient(t, issues)

	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(rec.dispatches) != 1 || !strings.Contains(rec.dispatches[0], workflowDiffSHA256(newer)) ||
		!strings.Contains(rec.dispatches[0], "https://example.test/c/10") {
		t.Fatalf("want the newest diff and its comment URL dispatched, got %v", rec.dispatches)
	}
}

func TestRecordOperatorIssueDecisionApproveDispatchesWorkflowDiff(t *testing.T) {
	c, rec := newWorkflowDiffClient(t, []unparkWireIssue{workflowDiffIssue(7, testWorkflowDiff)})

	if _, err := c.RecordOperatorIssueDecision(context.Background(), "org/repo", 7, "maintainer", ""); err != nil {
		t.Fatalf("decision: %v", err)
	}
	if len(rec.dispatches) != 1 || !strings.Contains(rec.dispatches[0], `"approver":"maintainer"`) {
		t.Fatalf("dashboard approve must reach the same dispatch, got %v", rec.dispatches)
	}
}

func TestWorkflowDiffDispatchRefusedByGitHubIsReported(t *testing.T) {
	c, rec := newWorkflowDiffClient(t, []unparkWireIssue{workflowDiffIssue(7, testWorkflowDiff, humanComment(11, "maintainer", "/hive approve"))})
	rec.dispatchStatus = http.StatusForbidden

	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
		t.Fatalf("a refused dispatch must not fail the approval: %v", err)
	}
	replies := workflowApplyReplies(rec.posted[7])
	if len(rec.dispatches) != 1 || len(replies) != 1 || !strings.Contains(replies[0], "could not be sent") {
		t.Fatalf("want one attempt and one failure reply, got %d / %v", len(rec.dispatches), replies)
	}
}

func TestWorkflowApplyTargetMustBeManaged(t *testing.T) {
	c := NewClientForTest("http://example.invalid", "org", []string{"repo", "other/tools"}, nil)
	for _, tc := range []struct {
		body, want string
		ok         bool
	}{
		{"no target line", "org/repo", true},
		{"Target: other/tools", "other/tools", true},
		{"Target: `ORG/repo`", "org/repo", true},
		{"Target: evil/repo", "evil/repo", false},
	} {
		got, ok := c.workflowApplyTarget("org/repo", tc.body)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("target(%q) = %q, %v; want %q, %v", tc.body, got, ok, tc.want, tc.ok)
		}
	}
}
