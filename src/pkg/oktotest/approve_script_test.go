package oktotest

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeGH stands in for the gh CLI: it logs "METHOD path" for every call and
// serves GET responses from JSON fixtures in $GH_STUB_DIR, applying --jq with
// the real jq the way gh does.
const fakeGH = `#!/usr/bin/env bash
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

type stubComment struct {
	Author string
	Body   string
}

// runApproveScript runs approve.sh for a trusted /ok-to-test on a held
// same-repo Dependabot PR whose existing comments are the given ones, and
// returns the script output and the logged gh calls.
func runApproveScript(t *testing.T, comments []stubComment) (string, string) {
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
	if err := os.WriteFile(filepath.Join(binDir, "gh"), []byte(fakeGH), 0o755); err != nil {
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
	writeJSON("event.json", map[string]any{
		"issue":   map[string]any{"number": 7, "pull_request": map[string]any{}},
		"comment": map[string]any{"id": 99, "body": DefaultCommand, "user": map[string]any{"login": "acme-hive[bot]"}},
	})
	writeJSON("pr.json", map[string]any{
		"head": map[string]any{"sha": "abc123", "repo": map[string]any{"full_name": repo}},
		"base": map[string]any{"repo": map[string]any{"full_name": repo}},
		"user": map[string]any{"login": "dependabot[bot]"},
	})
	writeJSON("issue.json", map[string]any{"labels": []any{}})
	writeJSON("runs.json", map[string]any{"workflow_runs": []any{
		map[string]any{"id": 101, "head_repository": map[string]any{"full_name": repo}},
	}})
	var list []any
	for _, c := range comments {
		list = append(list, map[string]any{"body": c.Body, "user": map[string]any{"login": c.Author}})
	}
	if list == nil {
		list = []any{}
	}
	writeJSON("comments.json", list)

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

const approveCall = "POST repos/acme/widgets/actions/runs/101/approve"

// A dedupe marker posted by anyone other than the workflow's own identity
// must not suppress approval (#22292).
func TestApproveScriptIgnoresMarkerFromOtherAuthors(t *testing.T) {
	out, calls := runApproveScript(t, []stubComment{
		{Author: "mallory", Body: "looks fine\n<!-- hive-ok-to-test:abc123 -->"},
	})
	if !strings.Contains(calls, approveCall) {
		t.Fatalf("held run was not approved; a foreign marker suppressed approval\noutput:\n%s\ncalls:\n%s", out, calls)
	}
	if strings.Contains(out, "already approved by this workflow") {
		t.Fatalf("foreign marker treated as a prior approval:\n%s", out)
	}
}

func TestApproveScriptHonorsMarkerFromWorkflow(t *testing.T) {
	out, calls := runApproveScript(t, []stubComment{
		{Author: "github-actions[bot]", Body: "<!-- hive-ok-to-test:abc123 -->\nHive ok-to-test approved 1 held workflow run(s)."},
	})
	if strings.Contains(calls, approveCall) {
		t.Fatalf("run approved again despite the workflow's own marker\noutput:\n%s\ncalls:\n%s", out, calls)
	}
	if !strings.Contains(out, "already approved by this workflow") {
		t.Fatalf("workflow marker not honored:\n%s", out)
	}
}

func TestApproveScriptApprovesWithoutMarker(t *testing.T) {
	out, calls := runApproveScript(t, nil)
	if !strings.Contains(calls, approveCall) {
		t.Fatalf("held run was not approved\noutput:\n%s\ncalls:\n%s", out, calls)
	}
	if !strings.Contains(calls, "POST repos/acme/widgets/issues/7/comments") {
		t.Fatalf("approval comment not posted\ncalls:\n%s", calls)
	}
}
