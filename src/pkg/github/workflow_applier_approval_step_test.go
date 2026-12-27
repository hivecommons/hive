package github

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/internal/testutil"
)

// The "Verify the approval" step of .github/workflows/hive-workflow-applier.yml
// is the only authorization check between a repository_dispatch payload and a
// workflow diff marked ready for a maintainer to push: it re-checks the
// attested approval (#22272) against GitHub before anything is handed off. No
// Go gate reaches inline workflow scripts, so until #27131 nothing executed
// this copy of the step at all — the accepted gate proposal made this
// repository own the behaviour test for it.
//
// applierApprovalStepScript extracts the script from the shipped YAML and the
// tests below run it exactly as the workflow does, with a fake gh on PATH
// serving the source issue, its comments and the approver's collaborator
// permission, all in the API's real response shapes. The cases port the
// extract-and-run suite the docs repository carries for its copy of the step.

const applierApprovalWorkflowPath = "../../../.github/workflows/hive-workflow-applier.yml"

// applierApprovalStepScript returns the run: script of the "Verify the
// approval" step as the workflow ships it. The block is cut on the YAML block
// scalar's own indentation rule — content lines keep at least the first
// content line's indent, and any dedent to the run: key's level or below ends
// it — so blank lines inside the script survive and a reformat of the workflow
// cannot silently truncate what is tested. The anchors fail loudly when the
// step stops carrying the checks this suite covers.
func applierApprovalStepScript(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(applierApprovalWorkflowPath)
	if err != nil {
		testutil.SkipfUnlessRequired(t, "workflow not readable from this package: %v", err)
	}
	lines := strings.Split(string(data), "\n")
	stepIdx := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "- name: Verify the approval" {
			stepIdx = i
			break
		}
	}
	if stepIdx < 0 {
		t.Fatal("hive-workflow-applier.yml has no 'Verify the approval' step; this suite would cover nothing")
	}
	runIdx, runIndent := -1, -1
	for i := stepIdx + 1; i < len(lines) && !strings.HasPrefix(lines[i], "      - "); i++ {
		if strings.TrimSpace(lines[i]) == "run: |" {
			runIdx, runIndent = i, len(lines[i])-len(strings.TrimLeft(lines[i], " "))
			break
		}
	}
	if runIdx < 0 {
		t.Fatal("'Verify the approval' step has no run: block")
	}
	var script []string
	contentIndent := -1
	for i := runIdx + 1; i < len(lines); i++ {
		line := lines[i]
		if strings.TrimSpace(line) == "" {
			script = append(script, "")
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if indent <= runIndent || (contentIndent >= 0 && indent < contentIndent) {
			break
		}
		if contentIndent < 0 {
			contentIndent = indent
		}
		script = append(script, line[contentIndent:])
	}
	for len(script) > 0 && strings.TrimSpace(script[len(script)-1]) == "" {
		script = script[:len(script)-1]
	}
	text := strings.Join(script, "\n")
	for _, anchor := range []string{
		"issue_repo must be in the hivecommons org",
		"diff_sha256 does not match the last diff block in comment_url",
		"collaborators/",
		"no /hive approve by",
	} {
		if !strings.Contains(text, anchor) {
			t.Fatalf("extracted 'Verify the approval' script no longer contains %q; the step or this extractor drifted", anchor)
		}
	}
	return text
}

const (
	applierApprovalIssueRepo = "hivecommons/hive"
	applierApprovalIssue     = "42"
	// applierApprovalRunRepo is GITHUB_REPOSITORY: the repository the applier
	// workflow runs in, and the one on which the approver must hold maintain
	// or admin.
	applierApprovalRunRepo = "hivecommons/hive"
	// applierApprovalSourceURL names comment 1001 on the source issue; the
	// default fixtures make that comment carry the diff and a maintainer
	// approve it an hour later.
	applierApprovalSourceURL     = "https://github.com/hivecommons/hive/issues/42#issuecomment-1001"
	applierApprovalDiffPostedAt  = "2026-12-01T00:00:00Z"
	applierApprovalApprovedAt    = "2026-12-01T01:00:00Z"
	applierApprovalNoApprovalMsg = "no /hive approve by maintainer on the issue after the diff was posted or last edited"
)

// applierApprovalDiff is the workflow diff the default source comment carries.
const applierApprovalDiff = "--- a/.github/workflows/x.yml\n+++ b/.github/workflows/x.yml\n@@ -1 +1 @@\n-a\n+b"

// applierApprovalComment is one comment on the source issue; empty fields take
// the suite default of a human Maintainer approving an hour after the diff.
type applierApprovalComment struct {
	login     string
	userType  string
	createdAt string
	body      string
}

// applierApprovalCase is one run of the step. Empty fields take the defaults
// that make the step succeed, so a case states only its delta.
type applierApprovalCase struct {
	sourceBody    string                   // default: one fenced applierApprovalDiff block
	sourceURL     string                   // html_url of the fetched source
	sourceCreated string                   // created_at of the fetched source
	edited        string                   // lastEditedAt of the source; "" is never edited
	comments      []applierApprovalComment // default: one approving maintainer
	permission    string                   // approver's role on the run repo; default "maintain"
	env           map[string]string        // overrides for the step's APPLY_* environment
}

// applierApprovalRun is what one run of the step produced.
type applierApprovalRun struct {
	exitCode int
	output   string // stdout and stderr
	calls    string // every argument line the fake gh received
}

type applierApprovalUser struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

type applierApprovalSource struct {
	HTMLURL   string `json:"html_url"`
	NodeID    string `json:"node_id"`
	CreatedAt string `json:"created_at"`
	Body      string `json:"body"`
}

type applierApprovalIssueComment struct {
	HTMLURL   string              `json:"html_url"`
	User      applierApprovalUser `json:"user"`
	CreatedAt string              `json:"created_at"`
	Body      string              `json:"body"`
}

// applierApprovalFakeGH serves the five gh calls the step makes, recording
// each argument line to $FAKE/calls. PERMISSION and EDITED arrive through the
// environment, standing in for what the step's own --jq filters would leave
// of real output: the role name, and lastEditedAt or "".
const applierApprovalFakeGH = `#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE/calls"
case "$*" in
  *collaborators*) printf '%s\n' "$PERMISSION" ;;
  *graphql*) printf '%s\n' "$EDITED" ;;
  *"/issues/comments/"*) cat "$FAKE/source.json" ;;
  *"/comments?per_page"*) cat "$FAKE/comments.json" ;;
  *"/issues/"*) cat "$FAKE/source.json" ;;
  *) echo "unexpected gh call: $*" >&2; exit 99 ;;
esac
`

// applierApprovalSHA is the digest of a diff block as the step normalises it:
// trailing newlines stripped, then exactly one at the end.
func applierApprovalSHA(diff string) string {
	sum := sha256.Sum256([]byte(diff + "\n"))
	return hex.EncodeToString(sum[:])
}

// applierApprovalFence wraps body in a fenced block the way a comment carries
// a diff.
func applierApprovalFence(body, openFence, closeFence string) string {
	return openFence + "\n" + body + "\n" + closeFence
}

// runApplierApprovalStep runs the extracted script once against fixtures for
// the case, in a scratch directory that doubles as RUNNER_TEMP and as the
// fake gh's $FAKE root.
func runApplierApprovalStep(t *testing.T, c applierApprovalCase) applierApprovalRun {
	t.Helper()
	script := applierApprovalStepScript(t)
	for _, tool := range []string{"bash", "jq", "python3"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not available: %v", tool, err)
		}
	}

	dir := t.TempDir()
	if c.sourceURL == "" {
		c.sourceURL = applierApprovalSourceURL
	}
	if c.sourceCreated == "" {
		c.sourceCreated = applierApprovalDiffPostedAt
	}
	if c.sourceBody == "" {
		c.sourceBody = "Proposed change:\n\n" + applierApprovalFence(applierApprovalDiff, "```diff", "```") + "\n"
	}
	if c.permission == "" {
		c.permission = "maintain"
	}
	comments := c.comments
	if comments == nil {
		comments = []applierApprovalComment{{body: "/hive approve"}}
	}
	wire := make([]applierApprovalIssueComment, len(comments))
	for i, cm := range comments {
		login, userType, createdAt := cm.login, cm.userType, cm.createdAt
		if login == "" {
			login = "Maintainer"
		}
		if userType == "" {
			userType = "User"
		}
		if createdAt == "" {
			createdAt = applierApprovalApprovedAt
		}
		wire[i] = applierApprovalIssueComment{
			HTMLURL:   fmt.Sprintf("https://github.com/%s/issues/%s#issuecomment-%d", applierApprovalIssueRepo, applierApprovalIssue, 2000+i),
			User:      applierApprovalUser{Login: login, Type: userType},
			CreatedAt: createdAt,
			Body:      cm.body,
		}
	}
	writeJSON := func(name string, v any) {
		t.Helper()
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeJSON("source.json", applierApprovalSource{
		HTMLURL:   c.sourceURL,
		NodeID:    "IC_kwSource",
		CreatedAt: c.sourceCreated,
		Body:      c.sourceBody,
	})
	// gh api --paginate --slurp wraps each page in an outer array.
	writeJSON("comments.json", [][]applierApprovalIssueComment{wire})
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(applierApprovalFakeGH), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "calls"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	env := map[string]string{
		"PATH":              dir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"FAKE":              dir,
		"RUNNER_TEMP":       dir,
		"GITHUB_REPOSITORY": applierApprovalRunRepo,
		"PERMISSION":        c.permission,
		"EDITED":            c.edited,
		"APPLY_ISSUE":       applierApprovalIssue,
		"APPLY_ISSUE_REPO":  applierApprovalIssueRepo,
		// The env's comment_url stays the constant unless a case overrides
		// it, so a case can point the fetched source's html_url elsewhere
		// and test the mismatch refusal.
		"APPLY_COMMENT_URL": applierApprovalSourceURL,
		"APPLY_APPROVER":    "maintainer",
		"APPLY_DIFF_SHA256": applierApprovalSHA(applierApprovalDiff),
	}
	for k, v := range c.env {
		env[k] = v
	}
	flat := make([]string, 0, len(env))
	for k, v := range env {
		flat = append(flat, k+"="+v)
	}

	cmd := exec.Command("bash", "-c", script)
	cmd.Dir = dir
	cmd.Env = flat
	out, err := cmd.CombinedOutput()
	run := applierApprovalRun{output: string(out)}
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("run the step: %v\n%s", err, out)
		}
		run.exitCode = exitErr.ExitCode()
	}
	if calls, err := os.ReadFile(filepath.Join(dir, "calls")); err == nil {
		run.calls = string(calls)
	}
	return run
}

func TestWorkflowApplierVerifyApprovalAcceptsMaintainerApproval(t *testing.T) {
	run := runApplierApprovalStep(t, applierApprovalCase{})
	if run.exitCode != 0 {
		t.Fatalf("exit %d, want 0:\n%s", run.exitCode, run.output)
	}
	if want := "Verified approval: https://github.com/hivecommons/hive/issues/42#issuecomment-2000"; !strings.Contains(run.output, want) {
		t.Errorf("output does not contain %q:\n%s", want, run.output)
	}
}

func TestWorkflowApplierVerifyApprovalAcceptsApprovalCommandVariants(t *testing.T) {
	for _, body := range []string{
		"/hive decision approve",
		"/hive decision LGTM",
		"/hive decision yes",
		"/HIVE Approve now",
	} {
		t.Run(body, func(t *testing.T) {
			run := runApplierApprovalStep(t, applierApprovalCase{comments: []applierApprovalComment{{body: body}}})
			if run.exitCode != 0 {
				t.Fatalf("exit %d, want 0:\n%s", run.exitCode, run.output)
			}
		})
	}
}

func TestWorkflowApplierVerifyApprovalRefusesNonApprovalCommands(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"a quoted command", "> /hive approve"},
		{"a command after the first line", "looks fine\n/hive approve"},
		{"a longer word", "/hive approved"},
		{"decision with other text", "/hive decision yes but later"},
		{"no command", "lgtm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := runApplierApprovalStep(t, applierApprovalCase{comments: []applierApprovalComment{{body: tc.body}}})
			if run.exitCode == 0 {
				t.Fatalf("exit 0, want failure:\n%s", run.output)
			}
			if !strings.Contains(run.output, applierApprovalNoApprovalMsg) {
				t.Errorf("output does not contain %q:\n%s", applierApprovalNoApprovalMsg, run.output)
			}
		})
	}
}

func TestWorkflowApplierVerifyApprovalRefusesApprovalBySomeoneElse(t *testing.T) {
	run := runApplierApprovalStep(t, applierApprovalCase{
		comments: []applierApprovalComment{{login: "someone-else", body: "/hive approve"}},
	})
	if run.exitCode == 0 {
		t.Fatalf("exit 0, want failure:\n%s", run.output)
	}
	if !strings.Contains(run.output, applierApprovalNoApprovalMsg) {
		t.Errorf("output does not contain %q:\n%s", applierApprovalNoApprovalMsg, run.output)
	}
}

func TestWorkflowApplierVerifyApprovalRefusesBotWithApproverLogin(t *testing.T) {
	run := runApplierApprovalStep(t, applierApprovalCase{
		comments: []applierApprovalComment{{userType: "Bot", body: "/hive approve"}},
	})
	if run.exitCode == 0 {
		t.Fatalf("exit 0, want failure:\n%s", run.output)
	}
}

func TestWorkflowApplierVerifyApprovalRefusesApprovalPostedBeforeDiff(t *testing.T) {
	run := runApplierApprovalStep(t, applierApprovalCase{
		comments: []applierApprovalComment{{createdAt: "2026-11-30T23:59:59Z", body: "/hive approve"}},
	})
	if run.exitCode == 0 {
		t.Fatalf("exit 0, want failure:\n%s", run.output)
	}
}

func TestWorkflowApplierVerifyApprovalRefusesApprovalOlderThanLastEdit(t *testing.T) {
	run := runApplierApprovalStep(t, applierApprovalCase{edited: "2026-12-01T02:00:00Z"})
	if run.exitCode == 0 {
		t.Fatalf("exit 0, want failure:\n%s", run.output)
	}
	if !strings.Contains(run.output, applierApprovalNoApprovalMsg) {
		t.Errorf("output does not contain %q:\n%s", applierApprovalNoApprovalMsg, run.output)
	}
}

func TestWorkflowApplierVerifyApprovalRefusesApprovalInSameSecondAsLastEdit(t *testing.T) {
	// lastEditedAt only moves when the body is edited, but an approval from
	// the same second cannot be ordered after that edit, so it is refused.
	run := runApplierApprovalStep(t, applierApprovalCase{edited: applierApprovalApprovedAt})
	if run.exitCode == 0 {
		t.Fatalf("exit 0, want failure:\n%s", run.output)
	}
}

func TestWorkflowApplierVerifyApprovalAcceptsLaterApprovalAfterEdit(t *testing.T) {
	run := runApplierApprovalStep(t, applierApprovalCase{
		edited: "2026-12-01T02:00:00Z",
		comments: []applierApprovalComment{
			{createdAt: applierApprovalApprovedAt, body: "/hive approve"},
			{createdAt: "2026-12-01T03:00:00Z", body: "/hive approve"},
		},
	})
	if run.exitCode != 0 {
		t.Fatalf("exit %d, want 0:\n%s", run.exitCode, run.output)
	}
	if !strings.Contains(run.output, "#issuecomment-2001") {
		t.Errorf("output does not name the later approval:\n%s", run.output)
	}
}

func TestWorkflowApplierVerifyApprovalRefusesDigestMismatch(t *testing.T) {
	run := runApplierApprovalStep(t, applierApprovalCase{
		env: map[string]string{"APPLY_DIFF_SHA256": applierApprovalSHA(applierApprovalDiff + "\n+c")},
	})
	if run.exitCode == 0 {
		t.Fatalf("exit 0, want failure:\n%s", run.output)
	}
	if !strings.Contains(run.output, "diff_sha256 does not match the last diff block in comment_url") {
		t.Errorf("output does not name the digest mismatch:\n%s", run.output)
	}
}

func TestWorkflowApplierVerifyApprovalHashesLastClosedDiffBlock(t *testing.T) {
	later := "--- a/y\n+++ b/y"
	sourceBody := strings.Join([]string{
		applierApprovalFence(applierApprovalDiff, "```diff", "```"),
		applierApprovalFence("ignored", "```yaml", "```"),
		applierApprovalFence(later, "~~~~ diff", "~~~~"),
		"```diff\nan unclosed block is not a diff",
	}, "\n\n")
	if run := runApplierApprovalStep(t, applierApprovalCase{sourceBody: sourceBody}); run.exitCode == 0 {
		t.Fatalf("digest of the first block accepted, want the last closed diff block to win:\n%s", run.output)
	}
	run := runApplierApprovalStep(t, applierApprovalCase{
		sourceBody: sourceBody,
		env:        map[string]string{"APPLY_DIFF_SHA256": applierApprovalSHA(later)},
	})
	if run.exitCode != 0 {
		t.Fatalf("exit %d, want 0:\n%s", run.exitCode, run.output)
	}
}

func TestWorkflowApplierVerifyApprovalNormalisesCRLF(t *testing.T) {
	sourceBody := strings.ReplaceAll(
		applierApprovalFence(applierApprovalDiff, "```diff", "```"), "\n", "\r\n")
	run := runApplierApprovalStep(t, applierApprovalCase{sourceBody: sourceBody})
	if run.exitCode != 0 {
		t.Fatalf("exit %d, want 0:\n%s", run.exitCode, run.output)
	}
}

func TestWorkflowApplierVerifyApprovalRefusesFetchedCommentMismatch(t *testing.T) {
	run := runApplierApprovalStep(t, applierApprovalCase{
		sourceURL: "https://github.com/hivecommons/hive/issues/42#issuecomment-9999",
	})
	if run.exitCode == 0 {
		t.Fatalf("exit 0, want failure:\n%s", run.output)
	}
	if !strings.Contains(run.output, "comment_url is not a comment on the source issue") {
		t.Errorf("output does not name the fetched-comment mismatch:\n%s", run.output)
	}
}

func TestWorkflowApplierVerifyApprovalRefusesWeakApproverPermission(t *testing.T) {
	for _, permission := range []string{"write", "triage", "read", "none"} {
		t.Run(permission, func(t *testing.T) {
			run := runApplierApprovalStep(t, applierApprovalCase{permission: permission})
			if run.exitCode == 0 {
				t.Fatalf("exit 0, want failure:\n%s", run.output)
			}
			if want := "maintainer has '" + permission + "' on " + applierApprovalRunRepo; !strings.Contains(run.output, want) {
				t.Errorf("output does not contain %q:\n%s", want, run.output)
			}
		})
	}
}

func TestWorkflowApplierVerifyApprovalAcceptsAdminPermission(t *testing.T) {
	run := runApplierApprovalStep(t, applierApprovalCase{permission: "admin"})
	if run.exitCode != 0 {
		t.Fatalf("exit %d, want 0:\n%s", run.exitCode, run.output)
	}
}

func TestWorkflowApplierVerifyApprovalRefusesIssueRepoOutsideOrg(t *testing.T) {
	run := runApplierApprovalStep(t, applierApprovalCase{
		env: map[string]string{
			"APPLY_ISSUE_REPO":  "evil/hive",
			"APPLY_COMMENT_URL": "https://github.com/evil/hive/issues/42",
		},
	})
	if run.exitCode == 0 {
		t.Fatalf("exit 0, want failure:\n%s", run.output)
	}
	if !strings.Contains(run.output, "issue_repo must be in the hivecommons org") {
		t.Errorf("output does not name the org guard:\n%s", run.output)
	}
	if run.calls != "" {
		t.Errorf("gh was called before the org guard:\n%s", run.calls)
	}
}

func TestWorkflowApplierVerifyApprovalRefusesForeignCommentURL(t *testing.T) {
	for _, tc := range []struct {
		name      string
		url       string
		issueRepo string
	}{
		{"another issue", "https://github.com/hivecommons/hive/issues/43#issuecomment-1001", ""},
		// The dot in the repo name is escaped in the step's URL regex, so
		// this look-alike repository must not match it.
		{"another repository", "https://github.com/hivecommons/hivexdocs/issues/42", "hivecommons/hive.docs"},
		{"a non-GitHub host", "https://example.com/hivecommons/hive/issues/42", ""},
		{"a trailing suffix", applierApprovalSourceURL + "/extra", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{"APPLY_COMMENT_URL": tc.url}
			if tc.issueRepo != "" {
				env["APPLY_ISSUE_REPO"] = tc.issueRepo
			}
			run := runApplierApprovalStep(t, applierApprovalCase{env: env})
			if run.exitCode == 0 {
				t.Fatalf("exit 0, want failure:\n%s", run.output)
			}
			if !strings.Contains(run.output, "comment_url must be") {
				t.Errorf("output does not name the comment_url guard:\n%s", run.output)
			}
			if run.calls != "" {
				t.Errorf("gh was called before the comment_url guard:\n%s", run.calls)
			}
		})
	}
}

func TestWorkflowApplierVerifyApprovalReadsIssueBodyForIssueURL(t *testing.T) {
	url := "https://github.com/hivecommons/hive/issues/" + applierApprovalIssue
	run := runApplierApprovalStep(t, applierApprovalCase{
		sourceURL: url,
		env:       map[string]string{"APPLY_COMMENT_URL": url},
	})
	if run.exitCode != 0 {
		t.Fatalf("exit %d, want 0:\n%s", run.exitCode, run.output)
	}
	if !strings.Contains(run.calls, "api repos/hivecommons/hive/issues/42\n") {
		t.Errorf("the issue itself was not fetched:\n%s", run.calls)
	}
	if strings.Contains(run.calls, "issues/comments/") {
		t.Errorf("a comment endpoint was used for an issue URL:\n%s", run.calls)
	}
}

func TestWorkflowApplierVerifyApprovalAcceptsPullRequestCommentURL(t *testing.T) {
	url := "https://github.com/hivecommons/hive/pull/" + applierApprovalIssue + "#issuecomment-1001"
	run := runApplierApprovalStep(t, applierApprovalCase{
		sourceURL: url,
		env:       map[string]string{"APPLY_COMMENT_URL": url},
	})
	if run.exitCode != 0 {
		t.Fatalf("exit %d, want 0:\n%s", run.exitCode, run.output)
	}
	if !strings.Contains(run.calls, "api repos/hivecommons/hive/issues/comments/1001\n") {
		t.Errorf("the named comment was not fetched:\n%s", run.calls)
	}
}

func TestWorkflowApplierVerifyApprovalFetchesNamedComment(t *testing.T) {
	run := runApplierApprovalStep(t, applierApprovalCase{})
	if !strings.Contains(run.calls, "api repos/hivecommons/hive/issues/comments/1001\n") {
		t.Errorf("the named comment was not fetched:\n%s", run.calls)
	}
}
