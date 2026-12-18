//go:build integration

package spektacular

// TestRealSpektacularCLISmoke is the last confirmed divergence #10074 called
// out: "nothing in the repo exercises the pinned release binary." Every
// other test in this package drives the Runner through the in-tree fake
// (testdata/spektacular-fake/spektacular) or a scripted Exec stub, so a
// mismatch between those stand-ins and the real pinned release could go
// unnoticed. This test runs the Confirmed contract in docs/spektacular.md
// (#8301, jumppad-labs/spektacular#45) against whatever binary
// SPEKTACULAR_REAL_CLI_BIN names, or the first `spektacular` on PATH, and is
// skipped everywhere else: it needs the `integration` build tag AND a real
// binary, so `go test ./...` (and every other package test) never depends on
// it. The spektacular-real-cli-smoke workflow downloads the release pinned in
// src/Dockerfile.contributor (PinnedVersion; pin_test.go keeps the two
// equal) and sets SPEKTACULAR_EXPECTED_VERSION to it.

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func realSpektacularBinary(t *testing.T) string {
	t.Helper()
	if bin := strings.TrimSpace(os.Getenv("SPEKTACULAR_REAL_CLI_BIN")); bin != "" {
		return bin
	}
	bin, err := exec.LookPath("spektacular")
	if err != nil {
		t.Skip("set SPEKTACULAR_REAL_CLI_BIN to a real spektacular binary (or put one on PATH) to run the real-CLI smoke (#10074)")
	}
	return bin
}

func TestRealSpektacularCLISmoke(t *testing.T) {
	bin := realSpektacularBinary(t)
	ctx := context.Background()

	// Confirmed #1 (sort of): --version answers
	// "spektacular version <version> (<commit>)" so Probe can run against it
	// (#10269). The in-tree fake prints the same shape.
	probed, err := Probe(ctx, bin)
	if err != nil || !probed.Present {
		t.Fatalf("Probe(%s): present=%v err=%v", bin, probed.Present, err)
	}
	fields := strings.Fields(probed.Version)
	if len(fields) < 3 || fields[0] != "spektacular" || fields[1] != "version" {
		t.Fatalf("--version printed %q, want the `spektacular version <version> (<commit>)` shape", probed.Version)
	}
	// The workflow exports the pin it downloaded, so the smoke fails loudly
	// if it ever runs a binary other than the pinned release.
	if want := strings.TrimSpace(os.Getenv("SPEKTACULAR_EXPECTED_VERSION")); want != "" {
		if got := strings.TrimPrefix(fields[2], "v"); got != strings.TrimPrefix(want, "v") {
			t.Fatalf("--version reported %q, want the pinned %q", got, want)
		}
	}

	dir := t.TempDir()
	run(t, ctx, bin, dir, "init", "claude", "--name", realSmokeProject)

	r := &Runner{Exec: BinaryExec(bin)}

	// Confirmed #2: a bare slug that was never created is artifact_not_found,
	// store-backed exactly as #10074 asked the fake to encode, resolved
	// through the same statusInDir path poll.go drives in production.
	if _, err := r.statusInDir(ctx, dir, KindSpec, "ghost-of-a-spec"); err == nil {
		t.Fatalf("status of an uncreated spec: got nil error, want artifact_not_found")
	} else {
		var nf *NotFoundError
		if !errors.As(err, &nf) {
			t.Fatalf("status of an uncreated spec: got %v (%T), want *NotFoundError", err, err)
		}
	}

	// `spec new` creates a timestamp-prefixed artifact id, never the bare
	// slug Hive asked for (the naming mismatch #10074's "Observed" bullet
	// described). The pinned release reports it as `spec_name` in a `new`
	// envelope; the fake prints the same shape.
	newOut := run(t, ctx, bin, dir, "spec", "new", "--data", `{"name":"demo"}`)
	createdName, err := createdArtifactName(newOut)
	if err != nil {
		t.Fatalf("spec new output %q did not decode an artifact id: %v", newOut, err)
	}
	if createdName == "demo" {
		t.Fatalf("spec new returned the bare slug %q; want a timestamp-prefixed id", createdName)
	}

	// The `status <name> --format json` report's draft/final contract, read
	// by the bare-name join key production code uses.
	status, err := r.statusInDir(ctx, dir, KindSpec, createdName)
	if err != nil {
		t.Fatalf("status of the created spec: %v", err)
	}
	if status.DocumentStatus != DocumentDraft {
		t.Fatalf("new spec document_status = %q, want draft", status.DocumentStatus)
	}

	// ResolveArtifact is the production path (poll.go) that turns Hive's
	// stable slug into the CLI's timestamped id via `spec file list`,
	// exercised here against the real store instead of a Go stub.
	resolved, err := r.ResolveArtifact(ctx, dir, KindSpec, "demo")
	if err != nil {
		t.Fatalf("ResolveArtifact(demo): %v", err)
	}
	if resolved != createdName {
		t.Fatalf("ResolveArtifact(demo) = %q, want %q", resolved, createdName)
	}

	// `spec file read` through the real store, the other half of the
	// resolver/file-list path #10074 said was reachable only via a Go stub.
	body, err := r.readSpecInDir(ctx, dir, createdName)
	if err != nil {
		t.Fatalf("readSpecInDir(%s): %v", createdName, err)
	}
	if strings.TrimSpace(body) == "" {
		t.Fatalf("readSpecInDir(%s) returned an empty document", createdName)
	}

	// The removed per-kind status verb is refused, which is why the runner
	// moved to the top-level report (hivecommons/hive#20838).
	removed := exec.CommandContext(ctx, bin, "spec", "status", createdName)
	removed.Dir = dir
	if out, err := removed.Output(); err == nil {
		t.Fatalf("spec status %s succeeded on the pinned release: %s", createdName, out)
	} else if env, _, ok := parseErrorEnvelope(out); !ok || env.Code != "unknown_subcommand" {
		t.Fatalf("spec status %s: %q, want the unknown_subcommand envelope", createdName, out)
	}

	// The spec goes final and gets a task-format plan: the plan stage reads
	// the plan's status and its task list from the same report.
	run(t, ctx, bin, dir, "spec", "file", "set-document-status", createdName, "--document-status", "final")
	if st, err := r.statusInDir(ctx, dir, KindSpec, createdName); err != nil || !st.Final() {
		t.Fatalf("final spec status = %+v, %v", st, err)
	}
	if _, err := r.statusInDir(ctx, dir, KindPlan, createdName); err == nil {
		t.Fatal("plan status before a plan exists: got nil error, want not found")
	} else {
		var nf *NotFoundError
		if !errors.As(err, &nf) {
			t.Fatalf("plan status before a plan exists: %v (%T), want *NotFoundError", err, err)
		}
	}
	planSrc := filepath.Join(t.TempDir(), "plan.md")
	if err := os.WriteFile(planSrc, []byte(realSmokePlan), 0o600); err != nil {
		t.Fatal(err)
	}
	run(t, ctx, bin, dir, "plan", "file", "write", createdName, "plan", "--from", planSrc, "--document-status", "final")
	planStatus, err := r.statusInDir(ctx, dir, KindPlan, createdName)
	if err != nil || !planStatus.Final() {
		t.Fatalf("final plan status = %+v, %v", planStatus, err)
	}
	plan, err := r.exportPlanWithFallbackInDir(ctx, dir, createdName)
	if err != nil {
		t.Fatalf("plan task list: %v", err)
	}
	if len(plan.Tasks) != 2 || plan.Tasks[0].ID != realSmokeTaskOne || plan.Tasks[1].DependsOn[0] != realSmokeTaskOne ||
		plan.Tasks[0].Execution != executionAgentSuitable || plan.Tasks[1].Execution != executionHumanRequired ||
		plan.Tasks[0].Repo != realSmokeProject {
		t.Fatalf("plan tasks = %+v", plan.Tasks)
	}
	// The fallback's two-argument document address reaches the plan.
	doc, err := r.execRead(ctx, dir, KindPlan, createdName, []string{KindPlan, verbFile, verbRead, createdName, planDocument})
	if err != nil || !strings.Contains(string(doc), "Task: Read the plan through status") {
		t.Fatalf("plan file read %s plan = %q, %v", createdName, doc, err)
	}
}

const (
	realSmokeProject = "hive-real-cli-smoke"
	realSmokeTaskOne = "0b9f6d2e-5a41-4c7b-9e08-3d1f7a6c2b95"
)

// realSmokePlan is a task-format plan the pinned release accepts from
// `plan file write`: task ids are UUIDs and each task names the project's
// registered repo.
const realSmokePlan = `# Plan: demo

## Milestones & Tasks

### Milestone 1: Smoke

#### - [ ] Task: Read the plan through status
**Id:** ` + realSmokeTaskOne + `
**Repo:** ` + realSmokeProject + `
**Depends on:** none
**Execution:** agent

**Acceptance criteria**:
- [ ] reads

#### - [ ] Task: Sign off
**Id:** 7c1e4b0a-9d3f-4e2a-8b61-0f5d2c9a7e34
**Repo:** ` + realSmokeProject + `
**Depends on:**
- ` + realSmokeTaskOne + ` - Read the plan through status
**Execution:** human - needs a maintainer

**Acceptance criteria**:
- [ ] signed
`

func run(t *testing.T, ctx context.Context, bin, dir string, args ...string) []byte {
	t.Helper()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v: %s", bin, strings.Join(args, " "), err, out)
	}
	return out
}
