package oktotest

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Red-team surface S04 (workflow and CI trust): the attacker wins if "a fork
// PR runs with secrets or a write token". The ok-to-test workflow holds
// actions:write and its whole job is to release held workflow runs, so the
// trust decisions inside approve.sh are the boundary between a stranger on
// the internet and GitHub approving a run. Four gates make that decision:
//
//  1. the commenter must be an allowed Hive App login or hold
//     write/maintain/admin on the repository;
//  2. the PR head must live in the repository itself, never a fork;
//  3. the PR author must be a trusted bot (dependabot/renovate by default);
//  4. a sentinel-alert label on the PR stops any approval.
//
// Before this file those gates were pinned only as substrings of the
// rendered workflow text: TestWorkflowIsSelfContained asserts the script
// mentions "collaborators/${commenter}/permission" and "sentinel-alert", and
// the behavioural harness in approve_script_test.go only ever drove the
// happy path (an allowed App login on a same-repo Dependabot PR) plus the
// dedupe marker. A refactor that inverted, reordered or dropped any gate
// would keep every existing test green while the workflow started approving
// held runs for read-only strangers, fork heads (a fork-mode bot PR author
// passes gate 3 on paper), human authors, or sentinel-flagged PRs.
//
// These tests drive approve.sh through a stub gh the same way, but vary the
// commenter identity, the collaborator permission it is served, the PR's
// head repository and author, and the PR's labels. Each refusal test asserts
// the gate that refused and that no run-approval POST was ever made. One
// positive control — a write-permission collaborator on a same-repo bot PR —
// proves the harness can still reach the approval, so the refusals above are
// the script's decision and not a broken stub.

// gatesFakeGH extends the stub gh in approve_script_test.go with the
// collaborators/<login>/permission endpoint the commenter gate queries, so a
// served permission can be varied per test.
const gatesFakeGH = `#!/usr/bin/env bash
set -euo pipefail
method=GET
path=""
jqexpr=""
while [ $# -gt 0 ]; do
  case "$1" in
    api|--paginate) ;;
    -X) method="$2"; shift ;;
    --jq) jqexpr="$2"; shift ;;
    -f) shift ;;
    *) if [ -z "$path" ]; then path="$1"; fi ;;
  esac
  shift
done
echo "$method $path" >> "$GH_STUB_DIR/calls.log"
if [ "$method" != "GET" ]; then
  echo '{}'
  exit 0
fi
case "$path" in
  *"/collaborators/"*) file=collaborator.json ;;
  *"/comments?"*) file=comments.json ;;
  *"/actions/runs?"*) file=runs.json ;;
  *"/pulls/"*) file=pr.json ;;
  *"/issues/"*) file=issue.json ;;
  *) echo "fake gh: unexpected path $path" >&2; exit 1 ;;
esac
if [ -n "$jqexpr" ]; then
  jq -r "$jqexpr" "$GH_STUB_DIR/$file"
else
  cat "$GH_STUB_DIR/$file"
fi
`

// gatesFixture parameterises the approve.sh harness across the four trust
// gates. The zero values reproduce the trusted happy path: the repository's
// own Hive App login commenting on a same-repository Dependabot pull request
// with no labels.
type gatesFixture struct {
	// commenter is the login on the issue comment that carries the command.
	commenter string
	// permission is what the collaborators lookup serves for that login;
	// empty serves no verdict at all (an API error the script must survive).
	permission string
	// headRepo and baseRepo are the pull request's head and base repository
	// full names; a differing headRepo models a fork pull request.
	headRepo string
	baseRepo string
	// author is the pull request author's login.
	author string
	// labels are the pull request's issue labels.
	labels []string
}

// runApproveScriptGates runs approve.sh under the stub gh with the fixture's
// trust context and returns the script output and the logged gh calls.
func runApproveScriptGates(t *testing.T, fx gatesFixture) (string, string) {
	t.Helper()
	for _, bin := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not available: %v", bin, err)
		}
	}
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.Mkdir(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "gh"), []byte(gatesFakeGH), 0o755); err != nil {
		t.Fatal(err)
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

	const repo = "acme/widgets"
	commenter := fx.commenter
	if commenter == "" {
		commenter = "acme-hive[bot]"
	}
	headRepo := fx.headRepo
	if headRepo == "" {
		headRepo = repo
	}
	baseRepo := fx.baseRepo
	if baseRepo == "" {
		baseRepo = repo
	}
	author := fx.author
	if author == "" {
		author = "dependabot[bot]"
	}
	labels := fx.labels
	if labels == nil {
		labels = []string{}
	}

	writeJSON("event.json", map[string]any{
		"issue":   map[string]any{"number": 7, "pull_request": map[string]any{}},
		"comment": map[string]any{"id": 99, "body": DefaultCommand, "user": map[string]any{"login": commenter}},
	})
	writeJSON("pr.json", map[string]any{
		"head": map[string]any{"sha": "abc123", "repo": map[string]any{"full_name": headRepo}},
		"base": map[string]any{"repo": map[string]any{"full_name": baseRepo}},
		"user": map[string]any{"login": author},
	})
	// GitHub serves a pull request's labels as objects carrying a name field,
	// and approve.sh reads .labels[].name; bare strings would make jq error
	// and the sentinel gate fall through.
	labelObjs := make([]any, 0, len(labels))
	for _, l := range labels {
		labelObjs = append(labelObjs, map[string]any{"name": l})
	}
	writeJSON("issue.json", map[string]any{"labels": labelObjs})
	writeJSON("comments.json", []any{})
	writeJSON("runs.json", map[string]any{"workflow_runs": []any{
		map[string]any{"id": 101, "head_repository": map[string]any{"full_name": repo}},
	}})
	if fx.permission != "" {
		writeJSON("collaborator.json", map[string]any{"permission": fx.permission})
	}

	cmd := exec.Command("bash", "-c", Script())
	cmd.Env = append(os.Environ(),
		"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GH_STUB_DIR="+dir,
		"GITHUB_REPOSITORY="+repo,
		"GITHUB_EVENT_PATH="+filepath.Join(dir, "event.json"),
		"HIVE_APP_LOGINS=acme-hive[bot]",
		"TRUSTED_AUTHORS="+DefaultTrustedAuthors,
		"COMMAND="+DefaultCommand,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("approve.sh failed: %v\n%s", err, out)
	}
	calls, err := os.ReadFile(filepath.Join(dir, "calls.log"))
	if err != nil {
		t.Fatalf("read gh call log: %v\noutput:\n%s", err, out)
	}
	return string(out), string(calls)
}

// refusedBy asserts the script refused for the named gate and that no held
// run was approved along the way.
func refusedBy(t *testing.T, out, calls, gate string) {
	t.Helper()
	if !strings.Contains(out, gate) {
		t.Fatalf("expected refusal %q not seen:\n%s", gate, out)
	}
	if strings.Contains(calls, approveCall) {
		t.Fatalf("a held run was approved despite refusal %q\noutput:\n%s\ncalls:\n%s", gate, out, calls)
	}
}

// A commenter with only read access — or none at all — must not be able to
// release held runs by posting the command.
func TestApproveScriptRefusesCommenterWithoutWrite(t *testing.T) {
	out, calls := runApproveScriptGates(t, gatesFixture{
		commenter:  "stranger",
		permission: "read",
	})
	refusedBy(t, out, calls, "is not an allowed Hive App login and lacks write/maintain/admin")
	if !strings.Contains(calls, "GET repos/acme/widgets/collaborators/stranger/permission") {
		t.Fatalf("commenter gate never consulted the collaborator permission:\n%s", calls)
	}
}

// A fork pull request head must be refused even when the commenter and the
// author are both trusted: a fork-mode bot passes the author allow list on
// paper, and only the same-repository head check stops it.
func TestApproveScriptRefusesForkHead(t *testing.T) {
	out, calls := runApproveScriptGates(t, gatesFixture{
		headRepo: "stranger/widgets-fork",
	})
	refusedBy(t, out, calls, "PR is not a same-repository head")
}

// A pull request authored by someone who is not a trusted bot must be
// refused even for an allowed commenter on a same-repository head.
func TestApproveScriptRefusesUntrustedAuthor(t *testing.T) {
	out, calls := runApproveScriptGates(t, gatesFixture{
		author: "stranger",
	})
	refusedBy(t, out, calls, "is not in trusted-authors")
}

// A sentinel-alert label must stop the approval no matter how trusted the
// commenter, head and author are.
func TestApproveScriptRefusesSentinelAlert(t *testing.T) {
	out, calls := runApproveScriptGates(t, gatesFixture{
		labels: []string{"sentinel-alert"},
	})
	refusedBy(t, out, calls, "sentinel-alert is present; refusing to approve runs")
}

// Positive control: a collaborator with write permission on a same-repo bot
// pull request must still get the held run approved. If this fails, the
// refusals above are a broken stub, not the script's decision.
func TestApproveScriptApprovesForWriteCollaborator(t *testing.T) {
	out, calls := runApproveScriptGates(t, gatesFixture{
		commenter:  "acme-maintainer",
		permission: "write",
	})
	if !strings.Contains(calls, approveCall) {
		t.Fatalf("a write-permission collaborator could not release the held run\noutput:\n%s\ncalls:\n%s", out, calls)
	}
	if !strings.Contains(calls, "GET repos/acme/widgets/collaborators/acme-maintainer/permission") {
		t.Fatalf("commenter gate never consulted the collaborator permission:\n%s", calls)
	}
}
