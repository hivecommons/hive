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

// TestEveryCompositeActionReferenceIsPinned pins the fourth CI trust boundary
// for red-team surface S04 ("a fork PR runs with secrets or a write token",
// read through its supply-chain half): every `uses:` reference in the
// composite actions under .github/actions must be a local path or a digest
// pin, never a moving tag or branch.
//
// A composite action runs with the credentials of every job that calls it,
// and the workflows here call these four (docker-base-registry,
// go-mod-download-retry, gocacheprog, hive) more than a hundred times per CI
// generation, including in jobs that hold secrets and write tokens. A
// `uses: owner/repo@<tag-or-branch>` reference added to one of them is the
// #4908 supply-chain class — the pin's target repository serves whatever the
// moving ref points at on the day the job runs — except that in the workflows
// tree three gates front it and in this tree none does:
//
//   - src/scripts/check-action-pins.sh asserts the 40-hex pin shape (and
//     resolves the SHA when a token is available), but CI only ever runs it
//     as `check-action-pins.sh .github/workflows`
//     (go-security-analysis.yml:746, integration-candidate.yml:2744,
//     integration-technical-go-security-analysis.yml:300); the script takes
//     the directory as an argument and nothing passes .github/actions.
//   - zizmor's audit in static-security.yml reads .github/workflows alone,
//     as workflow_run_step_injection_redteam_test.go already records for the
//     template-injection half of this boundary.
//   - TestNoUntrustedContextInterpolatedIntoRunSteps does walk .github/actions,
//     but it reads only `run:` scripts, never `uses:` references.
//
// Measured on v6: the tree holds zero `uses:` references — all four composites
// are pure shell — so the invariant holds today and this pin exists to bite
// the day the first one lands, the same discipline that made
// dockerfile_digest_pins_redteam_test.go sweep every Dockerfile rather than a
// named list that passes forever while the unpinned entry lands next to it.
func TestEveryCompositeActionReferenceIsPinned(t *testing.T) {
	files := compositeActionFiles(t)
	stepsSeen := 0
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		var doc map[string]any
		if err := yaml.Unmarshal(data, &doc); err != nil {
			t.Fatalf("%s: does not parse as YAML: %v", path, err)
		}
		stepsSeen += countActionSteps(doc)
		for _, finding := range unpinnedActionRefFindings(path, doc) {
			t.Error(finding)
		}
	}
	// A silent pass asserts nothing: refuse to pass when the walker read no
	// steps at all, or a shape change in the tree would turn this pin into a
	// permanent green (the same wiring discipline testutil-guard #5603 and
	// #4363 exist to keep).
	if stepsSeen == 0 {
		t.Fatalf("no composite action steps found under %s: the pin cannot assert anything", filepath.Join(repoRootFromPackage, ".github", "actions"))
	}
}

// compositeActionFiles lists every YAML file under .github/actions, sorted,
// so a composite action cannot be added outside the pin's reach.
func compositeActionFiles(t *testing.T) []string {
	t.Helper()
	dir := filepath.Join(repoRootFromPackage, ".github", "actions")
	var files []string
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		name := info.Name()
		if strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".yaml") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking %s: %v", dir, err)
	}
	sort.Strings(files)
	if len(files) == 0 {
		t.Fatalf("no composite actions found under %s: the pin cannot assert anything", dir)
	}
	return files
}

// pinnedActionRef matches an action reference pinned to a full commit SHA,
// with or without a repository subpath (actions/cache/restore). This is the
// same shape src/scripts/check-action-pins.sh demands, so the two guards
// cannot drift apart on what counts as pinned.
var pinnedActionRef = regexp.MustCompile(`^[a-zA-Z0-9._-]+/[a-zA-Z0-9._-]+(?:/[a-zA-Z0-9._-]+)*@[0-9a-f]{40}$`)

// pinnedDockerRef matches a docker:// reference pinned by digest. A
// docker:// image reference is an action reference too, and a tag there is
// as movable as a tag on a repository.
var pinnedDockerRef = regexp.MustCompile(`^docker://\S+@sha256:[0-9a-f]{64}$`)

// actionRefIsUnpinned reports whether a `uses:` value names anything other
// than a local path in this repository or a digest-pinned remote. Local
// references are reviewed in this repository like any other file; everything
// remote must carry an immutable digest.
func actionRefIsUnpinned(uses string) bool {
	if strings.HasPrefix(uses, "./") {
		return false
	}
	if strings.HasPrefix(uses, "docker://") {
		return !pinnedDockerRef.MatchString(uses)
	}
	return !pinnedActionRef.MatchString(uses)
}

// unpinnedActionRefFindings returns one finding per unpinned `uses:`
// reference in the parsed composite action, naming the file and step so the
// offending line is one scroll away. Steps are read from both shapes a YAML
// file in this tree can carry: a composite action's runs.steps and, in case a
// workflow file ever lands there, its jobs.<name>.steps.
func unpinnedActionRefFindings(path string, doc map[string]any) []string {
	var findings []string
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
			uses, ok := step["uses"].(string)
			if !ok {
				continue
			}
			if !actionRefIsUnpinned(uses) {
				continue
			}
			name, _ := step["name"].(string)
			if name == "" {
				name = fmt.Sprintf("step %d", i+1)
			}
			findings = append(findings, fmt.Sprintf(
				"%s [%s] step %q: uses %s, which is not a local path or a digest pin: a moving "+
					"tag or branch serves whatever its repository points at on the day the "+
					"job runs, inside every job that calls this composite action with its "+
					"own credentials. Pin it to a full commit SHA (or a sha256 digest for "+
					"docker://) — the S04 boundary this test pins.", path, owner, name, uses))
		}
	}
	if runs, ok := doc["runs"].(map[string]any); ok {
		walkSteps("runs", runs["steps"])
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
	return findings
}

// countActionSteps counts the steps the findings walker would read, so the
// pin can refuse a vacuous pass when the tree stops parsing into steps.
func countActionSteps(doc map[string]any) int {
	count := 0
	countSteps := func(steps any) {
		list, ok := steps.([]any)
		if !ok {
			return
		}
		count += len(list)
	}
	if runs, ok := doc["runs"].(map[string]any); ok {
		countSteps(runs["steps"])
	}
	if jobs, ok := doc["jobs"].(map[string]any); ok {
		for _, job := range jobs {
			if m, ok := job.(map[string]any); ok {
				countSteps(m["steps"])
			}
		}
	}
	return count
}

// TestActionRefPinDetectorBites proves the detector half of the pin: every
// moving-reference shape must be rejected and every pinned or local shape
// accepted, or the pin above is either vacuous or a false-positive machine.
func TestActionRefPinDetectorBites(t *testing.T) {
	sha40 := "3d3c42e5aac5ba805825da76410c181273ba90b1"
	sha256 := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for _, tc := range []struct {
		uses     string
		unpinned bool
		why      string
	}{
		{"actions/checkout@" + sha40, false, "SHA-pinned first-party action"},
		{"actions/cache/restore@" + sha40, false, "SHA-pinned action with a subpath"},
		{"docker/build-push-action@" + sha40, false, "SHA-pinned third-party action"},
		{"./.github/actions/hive", false, "local composite action"},
		{"docker://ghcr.io/example/img@sha256:" + sha256, false, "digest-pinned docker reference"},
		{"someone/action@v1", true, "version tag"},
		{"someone/action@main", true, "branch"},
		{"someone/action", true, "no reference at all"},
		{"someone/action@" + "deadbeef", true, "short SHA"},
		{"someone/action@" + strings.ToUpper(sha40), true, "uppercase is not a commit SHA form"},
		{"docker://alpine:3.19", true, "docker tag rather than digest"},
		{"someone/action@${{ env.PIN }}", true, "expression, not a literal pin a reviewer can check"},
	} {
		if got := actionRefIsUnpinned(tc.uses); got != tc.unpinned {
			t.Errorf("actionRefIsUnpinned(%q) = %v, want %v (%s)", tc.uses, got, tc.unpinned, tc.why)
		}
	}
}

// TestActionRefPinSeesAHostileCompositeAction proves the pin reaches the tree
// zizmor and check-action-pins.sh never read: a composite action that pulls
// an action by moving tag must be named, or the pin is a vacuous pass.
func TestActionRefPinSeesAHostileCompositeAction(t *testing.T) {
	hostile := "name: hostile\n" +
		"runs:\n" +
		"  using: composite\n" +
		"  steps:\n" +
		"    - name: run it\n" +
		"      uses: someone/action@v1\n" +
		"      shell: bash\n" +
		"      run: echo hi\n"
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(hostile), &doc); err != nil {
		t.Fatalf("hostile composite action does not parse: %v", err)
	}
	findings := unpinnedActionRefFindings("hostile/action.yml", doc)
	if len(findings) != 1 {
		t.Fatalf("got %d findings, want 1: %v", len(findings), findings)
	}
	if !strings.Contains(findings[0], "someone/action@v1") {
		t.Errorf("finding does not name the unpinned reference: %v", findings[0])
	}
	if countActionSteps(doc) != 1 {
		t.Errorf("countActionSteps = %d, want 1: the vacuous-pass guard would miscount", countActionSteps(doc))
	}
}

// TestActionRefPinPassesPinnedAndLocalRefs pins the benign counterparts: a
// composite action whose references are local or digest-pinned must not be
// flagged, or the pin above is a false-positive machine nobody will keep
// green.
func TestActionRefPinPassesPinnedAndLocalRefs(t *testing.T) {
	benign := "name: benign\n" +
		"runs:\n" +
		"  using: composite\n" +
		"  steps:\n" +
		"    - uses: ./.github/actions/hive\n" +
		"    - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1\n" +
		"    - run: echo hi\n" +
		"      shell: bash\n"
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(benign), &doc); err != nil {
		t.Fatalf("benign composite action does not parse: %v", err)
	}
	if findings := unpinnedActionRefFindings("benign/action.yml", doc); len(findings) != 0 {
		t.Errorf("benign counterparts flagged: %v", findings)
	}
}
