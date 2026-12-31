package scheduler

import (
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// A forward-merge sync branch is never handed to the fix lane (#29094), on
// any of the three delivery paths: the shared CI_FAILING queue, the
// FIX-BEFORE-NEW block, and the webhook CI-failure kick. The shapes pinned
// here are the ones github.IsForwardMergeHead recognises: a plain
// sync/v6-to-v7 head (the #29091 incident carried a dated variant), a
// push-broker-namespaced agent head, and a topup/ head — plus a non-versioned
// sync/x-to-y branch, which is NOT a forward-merge head and must stay listed.
func TestBuildCIFailingListSkipsForwardMergeSyncBranch(t *testing.T) {
	cfg := &config.Config{Project: config.ProjectConfig{Org: "test-org", Repos: []string{"test-org/console"}}}
	s := New(cfg, slog.Default())
	path := overrideCIFailingPath(t)
	data := `{"ci_failing":[` +
		`{"number":91,"repo":"test-org/console","title":"sync","author":"maint","head_sha":"aaaa","head_ref":"sync/v6-to-v7-2026-12-31c","failing_checks":["dco"],"reachable_action":"push"},` +
		`{"number":93,"repo":"test-org/console","title":"namespaced","author":"hivecommons-hive[bot]","head_sha":"aaab","head_ref":"scanner/sync-v5-to-v6-9919","failing_checks":["dco"],"reachable_action":"push"},` +
		`{"number":94,"repo":"test-org/console","title":"topup","author":"maint","head_sha":"aaac","head_ref":"topup/v6-into-v7-20261231","failing_checks":["dco"],"reachable_action":"push"},` +
		`{"number":95,"repo":"test-org/console","title":"plain","author":"maint","head_sha":"aaad","head_ref":"sync/x-to-y","failing_checks":["lint"],"reachable_action":"push"},` +
		`{"number":92,"repo":"test-org/console","title":"open","author":"maint","head_sha":"cafe","head_ref":"fix/x","failing_checks":["lint"],"reachable_action":"push"}]}`
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	out := s.buildCIFailingListForAgent("scanner", nil)
	for _, skipped := range []string{"#91 ", "#93 ", "#94 "} {
		if strings.Contains(out, skipped) {
			t.Fatalf("forward-merge sync branch listed in the fix queue:\n%s", out)
		}
	}
	for _, listed := range []string{"#92 ", "#95 "} {
		if !strings.Contains(out, listed) {
			t.Fatalf("ordinary red PR missing:\n%s", out)
		}
	}
}

// The FIX-BEFORE-NEW block is the queue that delivered the #29094 incident:
// a held, person-authored sync PR rides ci-failing.json and an unattributed
// row defaults to scanner, so without this skip the overlay hands it to the
// fix lane with repair instructions (#29094).
func TestFormatRedPRFixDataSkipsForwardMergeSyncBranch(t *testing.T) {
	data := `{"ci_failing":[` +
		`{"number":91,"repo":"test-org/console","title":"Forward-merge v6 into v7","author":"maint","head_sha":"aaaa","head_ref":"sync/v6-to-v7-2026-12-31c","held":true,"person_authored":true,"failing_checks":["dco"],"reachable_action":"push"},` +
		`{"number":93,"repo":"test-org/console","title":"namespaced","agent":"scanner","head_sha":"aaab","head_ref":"scanner/sync-v5-to-v6-9919","failing_checks":["dco"],"reachable_action":"push"},` +
		`{"number":94,"repo":"test-org/console","title":"topup","agent":"scanner","head_sha":"aaac","head_ref":"topup/v6-into-v7-20261231","failing_checks":["dco"],"reachable_action":"push"},` +
		`{"number":92,"repo":"test-org/console","title":"open","agent":"scanner","head_sha":"cafe","head_ref":"fix/x","failing_checks":["lint"],"reachable_action":"push"}]}`
	out := formatRedPRFixData([]byte(data), "scanner")
	for _, skipped := range []string{"#91 ", "#93 ", "#94 "} {
		if strings.Contains(out, skipped) {
			t.Fatalf("forward-merge sync branch listed in FIX-BEFORE-NEW:\n%s", out)
		}
	}
	if !strings.Contains(out, "#92 ") {
		t.Fatalf("ordinary red PR missing from FIX-BEFORE-NEW:\n%s", out)
	}
}

// A webhook signal for a PR the file does not know yet becomes its own row;
// that row keeps the signal's head ref, so a sync-branch signal is skipped
// there too, not only for rows ci-failing.json wrote.
func TestFormatRedPRFixDataSkipsForwardMergeSyncBranchSignal(t *testing.T) {
	sig := github.CIFailureSignal{Repo: "test-org/console", Number: 91, HeadSHA: "aaaa", HeadRef: "sync/v6-to-v7-2026-12-31c", Check: "dco", Title: "Forward-merge v6 into v7", Agent: "scanner"}
	out := formatRedPRFixDataWithSignals(nil, "scanner", []github.CIFailureSignal{sig})
	if strings.Contains(out, "#91 ") {
		t.Fatalf("webhook signal for a sync branch listed in FIX-BEFORE-NEW:\n%s", out)
	}
	if out != "" {
		t.Fatalf("a sync-branch-only backlog must render no section, got:\n%s", out)
	}
}

// The webhook CI-failure kick names the PR in its header, so a sync branch
// must be refused before the header is built even when the agent has other
// red PRs to repair (#29094).
func TestCIFailureKickMessageSkipsForwardMergeSyncBranch(t *testing.T) {
	t.Cleanup(github.ResetCIFailureSignalsForTest(nil))
	cfg := &config.Config{
		Project: config.ProjectConfig{Org: "test-org", Repos: []string{"test-org/console"}},
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{
				"scanner": {Mode: "ISSUES_AND_PRS"},
			},
		},
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	s := New(cfg, logger)
	path := overrideCIFailingPath(t)
	data := `{"ci_failing":[{"number":92,"repo":"test-org/console","title":"open","agent":"scanner","head_sha":"cafe","head_ref":"fix/x","failing_checks":["lint"],"reachable_action":"push"}]}`
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, headRef := range []string{"sync/v6-to-v7-2026-12-31c", "scanner/sync-v5-to-v6-9919", "topup/v6-into-v7-20261231"} {
		sig := github.CIFailureSignal{Repo: "test-org/console", Number: 91, HeadSHA: "aaaa", HeadRef: headRef, Check: "dco", Title: "Forward-merge v6 into v7", Agent: "scanner"}
		if got := s.CIFailureKickMessage("scanner", sig); got != "" {
			t.Fatalf("kick for forward-merge head %q must be empty, got:\n%s", headRef, got)
		}
	}
	// An ordinary head ref still kicks, header and section both present.
	sig := github.CIFailureSignal{Repo: "test-org/console", Number: 92, HeadSHA: "cafe", HeadRef: "fix/x", Check: "lint", Title: "open", Agent: "scanner"}
	got := s.CIFailureKickMessage("scanner", sig)
	for _, want := range []string{"CI failed on test-org/console#92 (lint)", "FIX-BEFORE-NEW", "#92 test-org/console"} {
		if !strings.Contains(got, want) {
			t.Errorf("ordinary kick missing %q:\n%s", want, got)
		}
	}
}

// 'hold' keeps the fix lane off a person's pull request on any branch, not
// only a sync branch (#29094): a held, person-authored row with a red DCO
// check is never listed, while the hive's own held PR is still routed back
// for repair (#7438).
func TestFormatRedPRFixDataSkipsHeldPersonAuthoredPR(t *testing.T) {
	data := `{"ci_failing":[` +
		`{"number":96,"repo":"test-org/console","title":"person held","author":"maint","head_sha":"aaae","head_ref":"fix/dco","held":true,"person_authored":true,"failing_checks":["dco"],"reachable_action":"push"},` +
		`{"number":97,"repo":"test-org/console","title":"hive held","agent":"scanner","app_authored":true,"head_sha":"aaaf","head_ref":"fix/y","held":true,"failing_checks":["lint"],"reachable_action":"push"}]}`
	out := formatRedPRFixData([]byte(data), "scanner")
	if strings.Contains(out, "#96 ") {
		t.Fatalf("held person-authored PR listed in FIX-BEFORE-NEW:\n%s", out)
	}
	if !strings.Contains(out, "#97 ") || !strings.Contains(out, heldRedPRNote) {
		t.Fatalf("the hive's own held red PR must stay listed with the held note (#7438):\n%s", out)
	}
}

// A signal merging into a file row that predates head_ref must carry its
// head branch onto that row: the forward-merge filter reads the merged row,
// and an empty head_ref there would let a sync branch through (#29094) — the
// same carry-forward the signal store keeps.
func TestFormatRedPRFixDataSignalCarriesHeadRefOntoKnownRow(t *testing.T) {
	data := `{"ci_failing":[{"number":91,"repo":"test-org/console","title":"Forward-merge v6 into v7","agent":"scanner","head_sha":"aaaa","failing_checks":["lint"],"reachable_action":"push"}]}`
	sig := github.CIFailureSignal{Repo: "test-org/console", Number: 91, HeadSHA: "aaaa", HeadRef: "sync/v6-to-v7-2026-12-31c", Check: "dco", Title: "Forward-merge v6 into v7", Agent: "scanner"}
	out := formatRedPRFixDataWithSignals([]byte(data), "scanner", []github.CIFailureSignal{sig})
	if strings.Contains(out, "#91 ") {
		t.Fatalf("a sync branch whose file row lacks head_ref is listed in FIX-BEFORE-NEW:\n%s", out)
	}
	if out != "" {
		t.Fatalf("a sync-branch-only backlog must render no section, got:\n%s", out)
	}
}
