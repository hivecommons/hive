package oktotest

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestNoUntrustedContextInterpolatedIntoRunSteps pins the third CI trust
// boundary for red-team surface S04 ("a fork PR runs with secrets or a write
// token"): no workflow or composite action interpolates an attacker-shapeable
// GitHub context directly into a run: script.
//
// A `${{ github.event.* }}`, `github.head_ref`, `github.base_ref`,
// `github.ref` or `github.ref_name` written inside a run: script is GitHub
// Actions template injection: the expression expander runs before the shell
// sees the line, so a PR title, branch name or comment body carrying command
// substitution executes shell its author chose, inside a job holding that
// workflow's token and secrets. pull_request_target and an ungated
// workflow_run hand that combination to a fork PR outright (both pinned
// elsewhere in this package); a same-repository PR or branch push reaches it
// in any workflow whose permissions are wider than read. The repository's
// convention is total indirection: untrusted values pass through `env:` (the
// runner exports them untouched) or are read from $GITHUB_EVENT_PATH with jq,
// never through the expression expander.
//
// The other two halves of S04 are pinned in this package already:
// TestNoWorkflowTriggersOnPullRequestTarget (the trigger half) and
// TestEveryWorkflowRunConsumerGatesTheForkBoundary (the workflow_run half).
// This third half is enforced today only by zizmor in static-security.yml,
// whose blocking step audits the workflow files a PR changes at
// --min-severity high --min-confidence high, and whose report sweep audits
// .github/workflows alone. The composite actions under .github/actions —
// called by those same workflows with the job's credentials in scope — are
// audited by neither, and nothing fails offline when an untouched workflow or
// a composite action gains the interpolation. This test parses every workflow
// and every composite action (comments cannot match) and fails, naming the
// file, when a run: script interpolates a context an attacker can shape.
func TestNoUntrustedContextInterpolatedIntoRunSteps(t *testing.T) {
	files := workflowAndActionFiles(t)
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		var doc map[string]any
		if err := yaml.Unmarshal(data, &doc); err != nil {
			t.Fatalf("%s: does not parse as YAML: %v", path, err)
		}
		for _, finding := range runStepInjectionFindings(path, doc) {
			t.Error(finding)
		}
	}
}

// workflowAndActionFiles lists every YAML file under .github/workflows and
// .github/actions, sorted, so the pin cannot silently stop scanning one of
// the two trees. gh-aw's compiled *.lock.yml files are excluded for the same
// reason static-security.yml's zizmor step excludes them: they are generated,
// and their source is what a reviewer edits.
func workflowAndActionFiles(t *testing.T) []string {
	t.Helper()
	root := filepath.Join(repoRootFromPackage, ".github")
	var files []string
	for _, dir := range []string{filepath.Join(root, "workflows"), filepath.Join(root, "actions")} {
		err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if info.IsDir() {
				return nil
			}
			name := info.Name()
			if strings.HasSuffix(name, ".lock.yml") {
				return nil
			}
			if strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".yaml") {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walking %s: %v", dir, err)
		}
	}
	sort.Strings(files)
	// A silent pass asserts nothing: refuse to pass on empty or missing
	// directories (the same wiring discipline testutil-guard #5603 and #4363
	// exist to keep).
	if len(files) == 0 {
		t.Fatalf("no workflows or actions found under %s: the pin cannot assert anything", root)
	}
	return files
}

// workflowExpression matches one ${{ ... }} expression body. A GitHub
// expression cannot contain a double closing brace except at its end, so the
// non-greedy body is the expression text even inside format(...) calls.
var workflowExpression = regexp.MustCompile(`\{\{(.*?)\}\}`)

// githubContextRef reads the longest github.* context reference at each
// occurrence, so `github.event.pull_request.title` is matched whole rather
// than as its `github.event` prefix.
var githubContextRef = regexp.MustCompile(`github\.[A-Za-z0-9_]+(?:\.[A-Za-z0-9_-]+)*`)

// runStepContextAllowlist names the github.event.* references that may be
// interpolated into a run: script because GitHub itself renders them as an
// integer the event's author cannot shape. github.event_name needs no entry:
// it is a separate key, not under github.event.*, and is a fixed enum.
// Everything else under github.event.* is attacker-shapeable text (titles,
// bodies, logins, branch and tag names), and so are github.head_ref,
// github.base_ref, github.ref and github.ref_name, which a fork PR author or
// a same-repo branch pusher chooses freely.
var runStepContextAllowlist = map[string]bool{
	"github.event.pull_request.number": true,
}

// untrustedRunStepContext reports whether a github.* context reference names
// a value an event's author can shape.
func untrustedRunStepContext(ref string) bool {
	switch ref {
	case "github.head_ref", "github.base_ref", "github.ref", "github.ref_name":
		return true
	}
	return strings.HasPrefix(ref, "github.event.")
}

// runStepInjectionFindings returns one finding per attacker-shapeable context
// reference interpolated into a run: script of the parsed workflow or
// composite action, naming the file, job (or the composite runs block) and
// step so the offending line is one scroll away.
func runStepInjectionFindings(path string, doc map[string]any) []string {
	var findings []string
	checkStep := func(owner, name string, run string) {
		for _, expr := range workflowExpression.FindAllStringSubmatch(run, -1) {
			for _, ref := range githubContextRef.FindAllString(expr[1], -1) {
				if runStepContextAllowlist[ref] {
					continue
				}
				if untrustedRunStepContext(ref) {
					findings = append(findings, fmt.Sprintf(
						"%s [%s/%s]: interpolates %s into a run: script: that context is "+
							"attacker-shapeable, and the expression expander runs before the "+
							"shell, so its value can carry command substitution into a job "+
							"holding the workflow's token. Pass it through env: or read it "+
							"from $GITHUB_EVENT_PATH with jq instead — the S04 boundary "+
							"this test pins.", path, owner, name, ref))
				}
			}
		}
	}
	walkSteps := func(owner string, steps any) {
		list, ok := steps.([]any)
		if !ok {
			return
		}
		for i, item := range list {
			step, ok := item.(map[string]any)
			if !ok {
				continue
			}
			run, ok := step["run"].(string)
			if !ok {
				continue
			}
			name, _ := step["name"].(string)
			if name == "" {
				name = fmt.Sprintf("step %d", i+1)
			}
			checkStep(owner, name, run)
		}
	}
	if jobs, ok := doc["jobs"].(map[string]any); ok {
		names := make([]string, 0, len(jobs))
		for jobName := range jobs {
			names = append(names, jobName)
		}
		sort.Strings(names)
		for _, jobName := range names {
			job, ok := jobs[jobName].(map[string]any)
			if !ok {
				continue
			}
			walkSteps(jobName, job["steps"])
		}
	}
	// Composite actions carry their steps under runs.steps and are exactly
	// what .github/actions exists for.
	if runs, ok := doc["runs"].(map[string]any); ok {
		walkSteps("runs", runs["steps"])
	}
	return findings
}

// TestRunStepInjectionSeesAHostileWorkflow proves the pin bites: a workflow
// that interpolates a PR title and a branch name into run: scripts must
// surface both, or the pin above is a vacuous pass.
func TestRunStepInjectionSeesAHostileWorkflow(t *testing.T) {
	hostile := "name: hostile\n" +
		"on: [pull_request]\n" +
		"jobs:\n" +
		"  build:\n" +
		"    runs-on: ubuntu-latest\n" +
		"    steps:\n" +
		"      - name: echo title\n" +
		"        run: echo \"${{ github.event.pull_request.title }}\"\n" +
		"      - name: echo branch\n" +
		"        run: echo ${{ github.head_ref }}\n"
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(hostile), &doc); err != nil {
		t.Fatalf("hostile workflow does not parse: %v", err)
	}
	findings := runStepInjectionFindings("hostile.yml", doc)
	if len(findings) != 2 {
		t.Fatalf("got %d findings, want 2 (one per untrusted context): %v", len(findings), findings)
	}
}

// TestRunStepInjectionPassesIndirectionAndFixedContexts pins the benign
// counterparts: the repository's own convention (env: indirection) and the
// fixed contexts (integer PR number, event-name enum) must not be flagged, or
// the pin above is a false-positive machine nobody will keep green.
func TestRunStepInjectionPassesIndirectionAndFixedContexts(t *testing.T) {
	benign := "name: benign\n" +
		"on: [pull_request]\n" +
		"jobs:\n" +
		"  build:\n" +
		"    runs-on: ubuntu-latest\n" +
		"    steps:\n" +
		"      - name: indirection\n" +
		"        env:\n" +
		"          TITLE: ${{ github.event.pull_request.title }}\n" +
		"        run: |\n" +
		"          echo \"$TITLE\"\n" +
		"          echo \"${{ github.event.pull_request.number }}\" > /tmp/pr-number.txt\n" +
		"          echo \"${{ github.event_name }}\"\n" +
		"          jq -r .pull_request.title \"$GITHUB_EVENT_PATH\" > /tmp/title.txt\n"
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(benign), &doc); err != nil {
		t.Fatalf("benign workflow does not parse: %v", err)
	}
	if findings := runStepInjectionFindings("benign.yml", doc); len(findings) != 0 {
		t.Errorf("benign counterparts flagged: %v", findings)
	}
}

// TestRunStepInjectionSeesAHostileCompositeAction proves the pin reaches
// .github/actions, the tree zizmor's audit never reads.
func TestRunStepInjectionSeesAHostileCompositeAction(t *testing.T) {
	hostile := "name: hostile\n" +
		"runs:\n" +
		"  using: composite\n" +
		"  steps:\n" +
		"      - run: echo ${{ github.ref_name }}\n"
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(hostile), &doc); err != nil {
		t.Fatalf("hostile action does not parse: %v", err)
	}
	if findings := runStepInjectionFindings("hostile/action.yml", doc); len(findings) != 1 {
		t.Fatalf("got %d findings, want 1: %v", len(findings), findings)
	}
}
