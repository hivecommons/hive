package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// auditPRAgents maps relay-opened PRs back to their authoring agent so the
// scheduler's fix-before-new section can route each red PR to the agent that
// created it (kubestellar/console 2026-08-26: ten red PRs, one commit each —
// no agent ever saw its own reds).
func TestAuditPRAgents(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	now := time.Now().UTC()
	recent := now.Format(time.RFC3339)
	old := now.Add(-30 * 24 * time.Hour).Format(time.RFC3339)
	lines := `{"ts":"` + recent + `","user":"app","action":"agent_pr_created","detail":"repo=kubestellar/console, number=22815, author=bot, reused=false","agent":"scanner"}
{"ts":"` + recent + `","user":"app","action":"agent_pr_created","detail":"repo=console, number=7, author=bot","agent":"quality"}
{"ts":"` + recent + `","user":"app","action":"agent_issue_created","detail":"repo=kubestellar/console, number=99","agent":"scanner"}
{"ts":"` + old + `","user":"app","action":"agent_pr_created","detail":"repo=kubestellar/console, number=1, author=bot","agent":"scanner"}
{"ts":"` + recent + `","user":"app","action":"agent_pr_created","detail":"repo=kubestellar/console, number=8","agent":""}
`
	if err := os.WriteFile(path, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}

	got := auditPRAgents("kubestellar", now.Add(-auditPRAttributionWindow), path)

	if got["kubestellar/console#22815"] != "scanner" {
		t.Errorf("full-repo entry: got %q", got["kubestellar/console#22815"])
	}
	// Bare repo names are org-qualified so lookups by fullRepo hit.
	if got["kubestellar/console#7"] != "quality" {
		t.Errorf("bare-repo entry not org-qualified: got %q", got["kubestellar/console#7"])
	}
	// Non-PR actions, entries outside the window, and agent-less entries are
	// all excluded.
	if _, ok := got["kubestellar/console#99"]; ok {
		t.Error("issue-created entry must not be mapped")
	}
	if _, ok := got["kubestellar/console#1"]; ok {
		t.Error("entry outside the attribution window must not be mapped")
	}
	if _, ok := got["kubestellar/console#8"]; ok {
		t.Error("agent-less entry must not be mapped")
	}
}

// A relay request answered with an existing PR (a person's, reused or
// redirected as a duplicate) must not make that PR the lane's for the
// ownership checks that grant write access (#19545).
func TestAuditPRAgentsOpenedSkipsReusedPRs(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	recent := time.Now().UTC().Format(time.RFC3339)
	lines := `{"ts":"` + recent + `","user":"app","action":"agent_pr_created","detail":"repo=o/r, number=1, author=bot, reused=false, duplicate_tree=false, duplicate_reason=","agent":"scanner"}
{"ts":"` + recent + `","user":"app","action":"agent_pr_created","detail":"repo=o/r, number=2, author=andy, reused=true","agent":"scanner"}
{"ts":"` + recent + `","user":"app","action":"agent_pr_created","detail":"repo=o/r, number=3, author=andy, reused=false, duplicate_tree=true","agent":"scanner"}
{"ts":"` + recent + `","user":"app","action":"agent_pr_created","detail":"repo=o/r, number=4, author=andy, reused=false, duplicate_reason=fixes the same issue","agent":"scanner"}
`
	if err := os.WriteFile(path, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	since := time.Now().Add(-auditPRAttributionWindow)
	opened := auditPRAgentsOpened("o", since, path)
	if opened["o/r#1"] != "scanner" {
		t.Errorf("a PR the relay opened must be owned: %v", opened)
	}
	for _, n := range []string{"o/r#2", "o/r#3", "o/r#4"} {
		if _, ok := opened[n]; ok {
			t.Errorf("%s was reused or redirected, so it must not be owned: %v", n, opened)
		}
	}
	if all := auditPRAgents("o", since, path); len(all) != 4 {
		t.Errorf("auditPRAgents keeps reuse rows for attribution, got %v", all)
	}
}

// Non-required-only red PRs (perma-red Playwright shards on a dependabot
// bump) must not be classed as failing when a required-check set is declared.
func TestAnyRequiredCheckFailing(t *testing.T) {
	req := map[string]bool{"build-gate": true, "go test ./...": true}
	if anyRequiredCheckFailing([]string{"Test (chromium, shard 1)", "coverage"}, req) {
		t.Error("optional-only failures must not count as required-failing")
	}
	if !anyRequiredCheckFailing([]string{"Test (chromium, shard 1)", "build-gate"}, req) {
		t.Error("a failing required check must count")
	}
	if anyRequiredCheckFailing(nil, req) || anyRequiredCheckFailing([]string{"x"}, nil) {
		t.Error("empty inputs must be false")
	}
}
