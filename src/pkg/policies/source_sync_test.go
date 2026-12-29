package policies

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// policySourceDir is the human-editable mirror of the embedded templates,
// relative to this package. Operators deploy straight from it: hive-quickstart
// sets policies.path to src/policies/, so these files are read from disk at
// runtime, while DefaultPolicies below is the compiled-in fallback used when no
// policies directory resolves.
const policySourceDir = "../../policies"

// knownDivergentPolicies lists the templates whose two copies are NOT yet
// byte-identical, with the reason each is still outstanding.
//
// The exceptions are now none: all seven previously-divergent templates were
// reconciled by semantic union (every distinct guardrail from both copies was
// preserved), so the map is intentionally empty. The mechanism is kept in place
// — an empty allowlist still enforces that any NEW divergence must be a
// deliberate, reviewed exception rather than silent drift.
//
// Every entry is a deliberate, reviewed exception — not a licence to drift. The
// two copies hold COMPLEMENTARY guardrails that a directional copy would
// silently delete (see TestPolicyGuardrailsPresent for the specific rules being
// protected), so reconciling them is a semantic merge that needs a maintainer's
// judgement about agent behaviour, not a mechanical sync.
//
// This map may only ever shrink. Adding a name to it re-opens the exact hole
// this test exists to close, so a new entry needs the same scrutiny as deleting
// the test.
var knownDivergentPolicies = map[string]string{}

func readPolicyPair(t *testing.T, name string) (source, embedded string, ok bool) {
	t.Helper()
	srcBytes, err := os.ReadFile(filepath.Join(policySourceDir, name))
	if err != nil {
		t.Errorf("read policy source %s: %v", name, err)
		return "", "", false
	}
	embedBytes, err := DefaultPolicies.ReadFile("defaults/" + name)
	if err != nil {
		t.Errorf("read embedded policy %s: %v", name, err)
		return "", "", false
	}
	return string(srcBytes), string(embedBytes), true
}

func TestQualityMergedHistoryPreservesWorkDiscoveryBoundary(t *testing.T) {
	for _, policyName := range []string{
		"quality.md",
		"quality-advisory.md",
		"quality-full.md",
		"quality-measured.md",
		"quality-holdgated.md",
	} {
		t.Run(policyName, func(t *testing.T) {
			source, embedded, ok := readPolicyPair(t, policyName)
			if !ok {
				return
			}
			for name, policy := range map[string]string{"source": source, "embedded": embedded} {
				t.Run(name, func(t *testing.T) {
					for _, required := range []string{
						"Do not run `gh pr list`, `gh issue list`, or `gh search` to discover work.",
						"A keyword lookup for an existing issue or PR, open or closed, before you file one (`gh search issues --repo <owner/repo> \"<key terms>\"`",
						"is not work discovery and is allowed unless your policy forbids `gh search`; a search without key terms is still discovery.",
						"`gh pr view <n>` on supplied PR numbers",
						"`gh issue view <n> --comments` only on supplied GitHub issue numbers",
						"For merged PR history only, `gh pr list --state merged` (no `--search` or `-S`)",
						"only when the wrapper permits it for your tier",
						"this does not authorize open-work discovery",
						"If refused, do not retry or bypass the restriction.",
					} {
						if !strings.Contains(policy, required) {
							t.Errorf("quality policy is missing work-discovery guardrail %q", required)
						}
					}
					if strings.Contains(policy, "these are blocked by the hive proxy for agents and only waste a turn") {
						t.Error("quality policy still claims every list/search read is blocked")
					}
				})
			}
		})
	}
}

func policyTemplateNames(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(policySourceDir)
	if err != nil {
		t.Fatalf("read policy source dir %s: %v", policySourceDir, err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") || e.Name() == "README.md" {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

// TestEmbeddedDefaultsMatchPolicySource is the drift guard.
//
// The go:embed directive cannot reach outside its own package directory and refuses to follow
// symlinks ("cannot embed irregular file"), so the templates must physically
// exist twice. Nothing in the build enforces that the two copies agree, and
// historically they did not: ${GH_AUTH} reached src/policies in May 2026 but
// only partially reached the embedded tree, leaving 13 templates shipping
// without GitHub auth instructions and 14 without knowledge priming for months.
//
// That matters because the embedded copy is a FALLBACK, and "fallback" is only
// a meaningful word if it behaves the same. When the copies diverge, whether an
// agent receives a given instruction depends on which resolution path its
// deployment happened to take — an invisible behavioural fork that only shows
// up as two hives handling the same issue differently.
func TestEmbeddedDefaultsMatchPolicySource(t *testing.T) {
	names := policyTemplateNames(t)
	if len(names) == 0 {
		t.Fatalf("no policy templates found in %s", policySourceDir)
	}

	seen := make(map[string]bool, len(names))
	for _, name := range names {
		seen[name] = true
		source, embedded, ok := readPolicyPair(t, name)
		if !ok {
			continue
		}
		reason, exempt := knownDivergentPolicies[name]
		switch {
		case source == embedded && exempt:
			// Reconciled since the exemption was recorded: drop the entry so the
			// allowlist keeps shrinking and cannot quietly become permanent.
			t.Errorf("%s is now identical in both trees — remove it from knownDivergentPolicies (recorded reason: %s)", name, reason)
		case source != embedded && !exempt:
			t.Errorf("%s differs between src/policies and the embedded defaults.\n"+
				"Both copies ship: src/policies is read from disk by policies.path deployments, the embedded copy is the no-config fallback.\n"+
				"Apply the change to BOTH, or record a reviewed exception in knownDivergentPolicies with the reason.", name)
		}
	}

	// An entry naming a template that no longer exists is stale bookkeeping that
	// would mask a future divergence under the same filename.
	for name, reason := range knownDivergentPolicies {
		if !seen[name] {
			t.Errorf("knownDivergentPolicies names %s, which is not a policy template (reason: %s)", name, reason)
		}
	}
}

// TestEmbeddedDefaultsCoverPolicySource pins the file SETS together. Byte
// equality above says nothing about a template that exists in only one tree: a
// new role added to src/policies alone would ship with no embedded fallback and
// silently fall back to nothing.
func TestEmbeddedDefaultsCoverPolicySource(t *testing.T) {
	for _, name := range policyTemplateNames(t) {
		if _, err := DefaultPolicies.ReadFile("defaults/" + name); err != nil {
			t.Errorf("%s exists in src/policies but has no embedded counterpart: %v", name, err)
		}
	}

	entries, err := DefaultPolicies.ReadDir("defaults")
	if err != nil {
		t.Fatalf("read embedded defaults dir: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		if _, err := os.Stat(filepath.Join(policySourceDir, e.Name())); err != nil {
			t.Errorf("%s is embedded but absent from src/policies: %v", e.Name(), err)
		}
	}
}

// TestPolicyGuardrailsPresent pins individual safety rules to the tree that
// currently carries them.
//
// This exists because byte-equality alone is not enough. Reconciling the
// remaining divergent files by copying one tree over the other passes every
// other test in this package while silently deleting real safeguards — verified
// by doing exactly that: a wholesale src->embed copy removed the
// rejected_duplicate guard from both embedded templates and dropped a
// hive-open-pr reference, and the suite stayed green.
//
// Each entry names a rule whose loss changes agent behaviour in production.
func TestPolicyGuardrailsPresent(t *testing.T) {
	cases := []struct {
		name     string
		file     string
		fragment string
		why      string
	}{
		{
			name:     "scanner-issues keeps the rejected-duplicate guard",
			file:     "scanner-issues.md",
			fragment: "rejected_duplicate",
			why:      "stops agents re-filing findings a maintainer already closed as not-planned or duplicate",
		},
		{
			name:     "scanner-holdgated keeps the rejected-duplicate guard",
			file:     "scanner-holdgated.md",
			fragment: "rejected_duplicate",
			why:      "stops agents re-filing findings a maintainer already closed as not-planned or duplicate",
		},
		{
			name:     "scanner-automerge requires hive-open-pr",
			file:     "scanner-automerge.md",
			fragment: "hive-open-pr",
			why:      "PRs must be opened by the App via hive-open-pr, not raw gh or the GitHub MCP create_pull_request",
		},
		{
			name:     "ci-maintainer treats blocked pull_request_target runs as neutral",
			file:     "ci-maintainer.md",
			fragment: "Blocked `pull_request_target` runs are neutral",
			why:      "GitHub blocks the event by default from 2026-12-02; without this the agent files CI-broken issues and workflow-edit PRs for every blocked run",
		},
		{
			name:     "ci-maintainer-full treats blocked pull_request_target runs as neutral",
			file:     "ci-maintainer-full.md",
			fragment: "Blocked `pull_request_target` runs are neutral",
			why:      "GitHub blocks the event by default from 2026-12-02; without this the agent files CI-broken issues and workflow-edit PRs for every blocked run",
		},
		{
			name:     "ci-maintainer-holdgated treats blocked pull_request_target runs as neutral",
			file:     "ci-maintainer-holdgated.md",
			fragment: "Blocked `pull_request_target` runs are neutral",
			why:      "GitHub blocks the event by default from 2026-12-02; without this the agent files CI-broken issues and workflow-edit PRs for every blocked run",
		},
		{
			name:     "ci-maintainer-advisory treats blocked pull_request_target runs as neutral",
			file:     "ci-maintainer-advisory.md",
			fragment: "Blocked `pull_request_target` runs are neutral",
			why:      "GitHub blocks the event by default from 2026-12-02; without this the agent files CI-broken issues and workflow-edit PRs for every blocked run",
		},
		{
			name:     "brainstorm-advisory forbids setup",
			file:     "brainstorm-advisory.md",
			fragment: "DO NOT clone repos",
			why:      "the advisory brainstorm agent must not clone or run init commands",
		},
		{
			name:     "scanner closes a verified cross-repo issue itself",
			file:     "scanner.md",
			fragment: "## Closing an Issue You Verified Complete",
			why:      "stops the crux#175 loop of 'verified complete, closing left to a maintainer' when the fix landed in a source repo and synced",
		},
		{
			name:     "telemetry closes a verified cross-repo finding itself",
			file:     "telemetry-full.md",
			fragment: "## Closing a Finding You Verified Complete",
			why:      "stops the crux#175 loop when a telemetry finding's fix landed in the source repository",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			embedded, err := DefaultPolicies.ReadFile("defaults/" + tc.file)
			if err != nil {
				t.Fatalf("read embedded %s: %v", tc.file, err)
			}
			source, err := os.ReadFile(filepath.Join(policySourceDir, tc.file))
			if err != nil {
				t.Fatalf("read source %s: %v", tc.file, err)
			}
			if !strings.Contains(string(embedded), tc.fragment) && !strings.Contains(string(source), tc.fragment) {
				t.Errorf("guardrail %q is gone from BOTH copies of %s — %s", tc.fragment, tc.file, tc.why)
			}
		})
	}
}

func TestEscalationPolicyPresent(t *testing.T) {
	names := []string{
		"architect-full.md",
		"architect-holdgated.md",
		"ci-maintainer-advisory.md",
		"ci-maintainer-full.md",
		"ci-maintainer-holdgated.md",
		"ci-maintainer.md",
		"guide-full.md",
		"guide-holdgated.md",
		"guide-issues.md",
		"guide.md",
		"scanner-advisory.md",
		"scanner-automerge.md",
		"scanner-full.md",
		"scanner-holdgated.md",
		"scanner-issues.md",
		"scanner.md",
		"sec-check-full.md",
		"sec-check-holdgated.md",
		"strategist-full.md",
		"strategist-holdgated.md",
	}
	required := []string{
		"## Escalate Instead of Stalling",
		"ADR-0019",
		"`stage/045-needs-decision`",
		"`needs-spec`",
		"`needs-signal`",
		"`meta-issue`",
		"one escalation per item per 24h",
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			source, embedded, ok := readPolicyPair(t, name)
			if !ok {
				return
			}
			for _, fragment := range required {
				if !strings.Contains(source, fragment) {
					t.Errorf("source policy %s is missing escalation fragment %q", name, fragment)
				}
				if !strings.Contains(embedded, fragment) {
					t.Errorf("embedded policy %s is missing escalation fragment %q", name, fragment)
				}
			}
		})
	}
}

func TestPRCapablePolicyDefaultsIncludePRTitleGuidance(t *testing.T) {
	guidance := "it is not used for PRs"
	prCapable := []string{
		"architect-full.md",
		"architect-holdgated.md",
		"ci-maintainer-full.md",
		"ci-maintainer-holdgated.md",
		"ci-maintainer.md",
		"guide-full.md",
		"guide-holdgated.md",
		"guide.md",
		"operations-full.md",
		"operations-holdgated.md",
		"outreach-full.md",
		"quality-full.md",
		"quality-holdgated.md",
		"quality.md",
		"scanner-automerge.md",
		"scanner-full.md",
		"scanner-holdgated.md",
		"scanner.md",
		"sec-check-full.md",
		"sec-check-holdgated.md",
		"strategist-full.md",
		"strategist-holdgated.md",
		"telemetry-full.md",
		"telemetry-holdgated.md",
	}
	for _, name := range prCapable {
		t.Run(name, func(t *testing.T) {
			source, embedded, ok := readPolicyPair(t, name)
			if !ok {
				return
			}
			if !strings.Contains(source, guidance) {
				t.Errorf("source policy %s is missing PR title guidance", name)
			}
			if !strings.Contains(embedded, guidance) {
				t.Errorf("embedded policy %s is missing PR title guidance", name)
			}
		})
	}

	for _, name := range []string{"quality-measured.md", "scanner-advisory.md", "scanner-issues.md", "guide-advisory.md", "guide-issues.md", "operations-advisory.md", "telemetry-advisory.md", "supervisor-advisory.md", "supervisor-nogithub.md"} {
		t.Run("non-pr/"+name, func(t *testing.T) {
			source, embedded, ok := readPolicyPair(t, name)
			if !ok {
				return
			}
			if strings.Contains(source, guidance) || strings.Contains(embedded, guidance) {
				t.Errorf("non-PR policy %s should not carry PR title guidance", name)
			}
		})
	}
}

// TestPromptVariableParityForSyncedTemplates pins the specific regression that
// motivated this file: a template carrying ${GH_AUTH} or ${KNOWLEDGE} in one
// tree but not the other. The scheduler builds one variable map per kick for
// every agent (pkg/scheduler/templates.go), so these substitute in any
// template — a missing occurrence is a silently weaker prompt, not an error.
func TestPromptVariableParityForSyncedTemplates(t *testing.T) {
	for _, name := range policyTemplateNames(t) {
		source, embedded, ok := readPolicyPair(t, name)
		if !ok {
			continue
		}
		for _, v := range []string{"${GH_AUTH}", "${KNOWLEDGE}"} {
			if strings.Contains(source, v) != strings.Contains(embedded, v) {
				t.Errorf("%s: %s present in only one copy (source=%t embedded=%t)",
					name, v, strings.Contains(source, v), strings.Contains(embedded, v))
			}
		}
	}
}
