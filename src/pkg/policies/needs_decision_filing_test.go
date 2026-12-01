package policies

import (
	"bytes"
	"io/fs"
	"path"
	"strings"
	"testing"
)

// Every shipped policy that files issues must tell the agent to park an issue
// that asks the maintainer to choose, using the relay's --needs-decision flag
// rather than naming the label (hivecommons/hive#11215). The wording is the
// same in every lane so no lane's parking depends on its own phrasing.
func TestIssueFilingPoliciesParkDecisionIssues(t *testing.T) {
	t.Parallel()

	rule := []byte("**Park an issue that needs the maintainer's call.** If the issue body asks the\n" +
		"maintainer to choose between options, or to approve before work can start, add\n" +
		"`--needs-decision` to the issue-create command below")

	entries, err := fs.ReadDir(DefaultPolicies, "defaults")
	if err != nil {
		t.Fatalf("read embedded defaults: %v", err)
	}
	checked := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		data, err := DefaultPolicies.ReadFile(path.Join("defaults", e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		// `hive-open-issue comment` only posts a note on an existing item;
		// it files nothing, so it does not make a policy issue-filing.
		filing := bytes.ReplaceAll(data, []byte("hive-open-issue comment"), nil)
		if !bytes.Contains(filing, []byte("\ngh issue create")) && !bytes.Contains(filing, []byte("hive-open-issue")) {
			continue
		}
		checked++
		if !bytes.Contains(data, rule) {
			t.Errorf("%s files issues but lacks the --needs-decision parking rule", e.Name())
		}
	}
	if checked == 0 {
		t.Fatal("no issue-filing policies found; the guard would pass vacuously")
	}
}

// Every lane policy that can comment through the relay must tell the agent
// to park an existing issue whose remaining step is owner-only, with the
// command that actually works: the label relay refuses needs-human and
// needs-decision from agents (hivecommons/hive#12329).
func TestLanePoliciesParkOwnerOnlyHandOffs(t *testing.T) {
	t.Parallel()

	rule := []byte("**Park an existing issue when only the owner can finish it.**")
	command := []byte("`hive-open-issue comment --repo <owner/repo> <number> --body-file <file> --needs-decision`")
	releaseCommand := []byte("`--step-kind release --release-tag <tag> --release-target <full-commit-sha>`")
	// A command handed to the owner must work outside a clone of the repo:
	// `gh workflow run release.yml --ref main` without -R fails anywhere
	// else (Danathar/goodreads-mcp#443).
	repoFlag := []byte("`gh` command `-R <owner/repo>`")
	beadRepoFlag := []byte("(each `gh` command with `-R <owner/repo>`)")

	entries, err := fs.ReadDir(DefaultPolicies, "defaults")
	if err != nil {
		t.Fatalf("read embedded defaults: %v", err)
	}
	checked := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		data, err := DefaultPolicies.ReadFile(path.Join("defaults", e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		escalates := bytes.Contains(data, []byte("needs-direction"))
		// `hive-open-issue comment` only posts a note on an existing item
		// (the non-GitHub forge note, #20232); it parks nothing, so it does
		// not make a lane one that must carry the park rule.
		parks := bytes.ReplaceAll(data, []byte("hive-open-issue comment"), nil)
		if !bytes.Contains(parks, []byte("hive-open-issue")) {
			if !escalates && !strings.HasPrefix(e.Name(), "scanner") {
				continue
			}
			checked++
			// Lanes that cannot comment record the step in the bead instead.
			if !bytes.Contains(data, []byte("**Owner-only steps.**")) {
				t.Errorf("%s has no owner-only rule", e.Name())
			} else if !bytes.Contains(data, beadRepoFlag) {
				t.Errorf("%s does not ask for -R <owner/repo> on the owner's gh commands", e.Name())
			}
			continue
		}
		if strings.HasPrefix(e.Name(), "dedupe") {
			continue
		}
		checked++
		if bytes.Contains(data, []byte("label the item and post one maintainer question")) {
			t.Errorf("%s tells the agent to label the item for needs-direction without the relay flag", e.Name())
		}
		if !bytes.Contains(data, rule) || !bytes.Contains(data, command) || !bytes.Contains(data, releaseCommand) {
			t.Errorf("%s lacks the owner-only park rule naming %s and the typed release flags %s", e.Name(), command, releaseCommand)
		}
		if !bytes.Contains(data, repoFlag) {
			t.Errorf("%s does not ask for -R <owner/repo> on the owner's gh commands", e.Name())
		}
	}
	if checked == 0 {
		t.Fatal("no lane policies found; the guard would pass vacuously")
	}
}

// Every lane rule that parks work at stage/045-needs-decision must ask for the
// options in the shape the "What to reply" notice reads and for one named
// recommendation, so the owner can accept it with `/hive approve`. A 045 ask
// with options but no recommendation left Danathar/goodreads-mcp#432 with a
// governance A/B/C and nothing to accept.
func TestNeedsDecisionAsksNameARecommendation(t *testing.T) {
	t.Parallel()

	options := []byte("post one maintainer question with options A/B/C, one per line as `Option A: …`")
	recommend := []byte("`Recommended: <letter>, because <reason>`")
	ownerConfirms := []byte("`Recommended (owner confirms): <letter>, because <reason>`")

	entries, err := fs.ReadDir(DefaultPolicies, "defaults")
	if err != nil {
		t.Fatalf("read embedded defaults: %v", err)
	}
	checked := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		data, err := DefaultPolicies.ReadFile(path.Join("defaults", e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		for _, line := range bytes.Split(data, []byte("\n")) {
			if !bytes.HasPrefix(line, []byte("- `stage/045-needs-decision`:")) {
				continue
			}
			checked++
			for _, want := range [][]byte{options, recommend, ownerConfirms} {
				if !bytes.Contains(line, want) {
					t.Errorf("%s: the 045 rule lacks %s", e.Name(), want)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no 045 rules found; the guard would pass vacuously")
	}
}

// A park whose only question another parked issue already asks must link it
// instead of asking twice: Danathar/tududi#512 (a release tag riding on #511's
// change) parked "Answer on #511" and counted as a second owner ask. Every
// lane's 045 rule names the flag that links it.
func TestNeedsDecisionDeferringParkLinksBlockedBy(t *testing.T) {
	t.Parallel()

	want := []byte("add `--blocked-by <N>`, so it waits on #N's answer instead of counting as a second ask")
	entries, err := fs.ReadDir(DefaultPolicies, "defaults")
	if err != nil {
		t.Fatalf("read embedded defaults: %v", err)
	}
	checked := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		data, err := DefaultPolicies.ReadFile(path.Join("defaults", e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		for _, line := range bytes.Split(data, []byte("\n")) {
			if !bytes.HasPrefix(line, []byte("- `stage/045-needs-decision`:")) {
				continue
			}
			checked++
			if !bytes.Contains(line, want) {
				t.Errorf("%s: the 045 rule does not tell a deferring park to link its blocker", e.Name())
			}
		}
	}
	if checked == 0 {
		t.Fatal("no 045 rules found; the guard would pass vacuously")
	}
}

// A park that recommends changing a repo's merge policy must first read the
// effective value and its change history from the kick: Danathar/goodreads-mcp#488
// parked a recommendation to re-add paths the owner had removed on purpose a
// week earlier, on the scanner's own unverified inference. Every lane's 045
// rule points at the kick's MERGE POLICY section and prefers aligning docs or
// audit over undoing a deliberate owner change.
func TestNeedsDecisionMergePolicyRecommendationChecksHistory(t *testing.T) {
	t.Parallel()

	want := []byte("Before recommending a merge-policy change (`human_merge_paths`, `human_merge_pin_only`, `required_checks`), read the kick's MERGE POLICY section")
	deliberate := []byte("treat it as deliberate and recommend bringing the repo's docs, CI or audit in line instead of undoing it")
	unverified := []byte("do not recommend changing it on inference")
	entries, err := fs.ReadDir(DefaultPolicies, "defaults")
	if err != nil {
		t.Fatalf("read embedded defaults: %v", err)
	}
	checked := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		data, err := DefaultPolicies.ReadFile(path.Join("defaults", e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		for _, line := range bytes.Split(data, []byte("\n")) {
			if !bytes.HasPrefix(line, []byte("- `stage/045-needs-decision`:")) {
				continue
			}
			checked++
			for _, w := range [][]byte{want, deliberate, unverified} {
				if !bytes.Contains(line, w) {
					t.Errorf("%s: the 045 rule lacks %s", e.Name(), w)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no 045 rules found; the guard would pass vacuously")
	}
}
