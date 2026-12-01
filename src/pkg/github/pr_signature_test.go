package github

import (
	"context"
	"strings"
	"testing"

	cruxconfig "github.com/hivecommons/hive/crux/config"
)

// The hive, not the agent's prompt, keeps exactly one current signature as
// the last non-blank line of every PR body it writes. Danathar/appbox#121 and
// Danathar/exult#492 lost the line to an agent's body rewrite and kept a
// legacy "Filed by … agent" footer; Danathar/zfs-kinoite-complex#556 kept the
// agent's own line above a "Generated with" footer.

const prSignatureGenerated = "🤖 Generated with [Claude Code](https://claude.com/claude-code)"

func prSignatureMeta(agent string) InvocationMeta {
	return InvocationMeta{Agent: agent, Backend: "claude", Model: "claude-sonnet-5-5", Tool: "claude", ToolVersion: "2.1.333"}
}

// assertPRSignatureLast fails unless body has exactly one line opening with
// either trailer prefix and that line, equal to want, is the last non-blank.
func assertPRSignatureLast(t *testing.T, body, want string) {
	t.Helper()
	var sigs []string
	last := ""
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		last = trimmed
		if _, ok := HasAttributionTrailerPrefix(trimmed); ok {
			sigs = append(sigs, trimmed)
		}
	}
	if len(sigs) != 1 {
		t.Fatalf("body has %d signature lines %q, want exactly 1:\n%s", len(sigs), sigs, body)
	}
	if last != want {
		t.Fatalf("last non-blank line = %q, want the signature %q:\n%s", last, want, body)
	}
}

func TestEnsurePRSignatureEveryRole(t *testing.T) {
	for _, role := range cruxconfig.KnownOriginLanes {
		meta := prSignatureMeta(role)
		want := meta.Trailer()
		stale := "-- hive: agent=" + role + " backend=codex model=gpt-6-astra"
		bodies := map[string]string{
			"plain, no signature":       "Fixes the flake.\n\nCloses #12\n",
			"backend footer":            "Fixes the flake.\n\nCloses #12\n\n" + prSignatureGenerated + "\n",
			"signature then footer":     "Fixes the flake.\n\nCloses #554\n\n\u2014 hive: agent=" + role + " backend=claude model=claude-sonnet-5-5\n\n" + prSignatureGenerated + "\n",
			"legacy Filed-by footer":    "Fixes the flake.\n\nCloses #12\n\n---\n*Filed by " + role + " agent (ACMM L4/L6 - full mode)*\n",
			"Filed-by then footer":      "Fixes the flake.\n\n---\n*Filed by " + role + " agent (ACMM L6 - full mode)*\n\n" + prSignatureGenerated + "\n",
			"stale signature":           "Fixes the flake.\n\n" + stale + "\n",
			"duplicate signatures":      "Fixes the flake.\n\n" + want + "\n\n" + want + "\n",
			"stale and current":         stale + "\n\nFixes the flake.\n\n" + want + "\n",
			"marker and closing below":  "Fixes the flake.\n\n" + want + "\n\nCloses #7\n<!-- hive:issue-link-fixed -->\n",
			"empty body":                "",
			"signature-only body, CRLF": stale + "\r\n",
		}
		for name, body := range bodies {
			t.Run(role+"/"+name, func(t *testing.T) {
				got := EnsurePRSignature(body, meta)
				assertPRSignatureLast(t, got, want)
				if again := EnsurePRSignature(got, meta); again != got {
					t.Fatalf("not idempotent:\nonce  %q\ntwice %q", got, again)
				}
				for _, keep := range []string{"Closes #12", "Closes #554", "Closes #7", "<!-- hive:issue-link-fixed -->", "Fixes the flake."} {
					if strings.Contains(body, keep) && !strings.Contains(got, keep) {
						t.Fatalf("lost %q:\n%s", keep, got)
					}
				}
				if strings.Contains(got, "Filed by") {
					t.Fatalf("legacy footer kept:\n%s", got)
				}
			})
		}
	}
}

func TestEnsurePRSignatureEmptyMetaLeavesBody(t *testing.T) {
	const body = "Work.\n\n*Filed by quality agent*\n"
	if got := EnsurePRSignature(body, InvocationMeta{}); got != body {
		t.Fatalf("EnsurePRSignature with no metadata = %q, want the body unchanged", got)
	}
}

// Write point: a PR the hive opens for an agent (hive-open-pr).
func TestPRRequestWatcher_SignatureLastOnCreate(t *testing.T) {
	srv := &selfAuthServer{issues: map[int]*selfAuthIssue{581: {Author: "hanthor"}}}
	c := testClient(t, srv.start(t).URL)
	c.SetAppBotLogin("kubestellar-hive[bot]")
	c.prHoldLabel = func(agent, repo string) bool { return false }
	c.SetAttributionResolver(prSignatureMeta)

	dir := t.TempDir()
	prRequestDirForTest = dir
	t.Cleanup(func() { prRequestDirForTest = "" })
	body := "Closes #581\n\n-- hive: agent=quality backend=codex model=gpt-6-astra\n\n---\n*Filed by quality agent (ACMM L4/L6 - full mode)*\n\n" + prSignatureGenerated + "\n"
	if _, err := WritePRRequest(dir, PRRequest{Repo: "o/r", Head: "fix", Base: "main", Title: "fix", Body: body, Agent: "quality"}); err != nil {
		t.Fatalf("WritePRRequest: %v", err)
	}
	c.ProcessPRRequestsOnce(context.Background())

	bodies := srv.postedPRBodies()
	if len(bodies) != 1 {
		t.Fatalf("posted %d PRs, want 1", len(bodies))
	}
	want := prSignatureMeta("quality")
	want.RequestedBy = "hanthor"
	assertPRSignatureLast(t, bodies[0], want.Trailer())
	if !strings.Contains(bodies[0], "Closes #581") {
		t.Fatalf("closing line lost:\n%s", bodies[0])
	}
}

// Write point: a PR a sandbox kick opens.
func TestCreateAgentPRSignatureLast(t *testing.T) {
	c := &Client{org: "o"}
	c.SetAttributionResolver(prSignatureMeta)
	var sent string
	create := func(_ context.Context, repo, head, base, title, body string) (CreatePRResult, error) {
		sent = body
		return CreatePRResult{Number: 42, URL: "https://github.com/o/r/pull/42", Author: "hive-app[bot]"}, nil
	}
	body := "Bumps torch.\n\n\u2014 hive: agent=dep-bump backend=codex\n\n" + prSignatureGenerated
	if _, err := c.createAgentPR(context.Background(), "dep-bump", "o/r", "h", "main", "Bump torch", body, create); err != nil {
		t.Fatalf("createAgentPR: %v", err)
	}
	assertPRSignatureLast(t, sent, prSignatureMeta("dep-bump").Trailer())
}

// Write point: an agent's edit_pr body rewrite. A carried-fence marker the
// hive re-adds lands above the signature, and a title-only edit sends no body.
func TestIssueRequestWatcher_EditPRSignatureLast(t *testing.T) {
	const marker = "<!-- hive:carried-fence reason=tests-removed from=#123 -->"
	current := "Supersedes #123.\n\n" + marker + "\n\n-- hive: agent=quality backend=claude model=claude-opus-5-5\n"
	var patches []editPRPatch
	srv := newEditPRMockServerWithBody(t, editPRTestBot, "Bot", false, current, &patches)
	defer srv.Close()
	c := editPRTestClient(t, srv.URL)
	c.SetAttributionResolver(prSignatureMeta)
	dir := withIssueDir(t)

	if _, err := WriteIssueRequest(dir, IssueRequest{
		Kind: "edit_pr", Repo: "o/r", Number: 5, Agent: "quality",
		Body: "Refreshed.\n\n-- hive: agent=quality backend=codex model=gpt-6-astra\n\n---\n*Filed by quality agent (ACMM L4/L6 - full mode)*\n\n" + prSignatureGenerated + "\n",
	}); err != nil {
		t.Fatal(err)
	}
	c.ProcessIssueRequestsOnce(context.Background())
	if len(patches) != 1 || patches[0].Body == nil {
		t.Fatalf("PATCH calls = %+v, want one with a body", patches)
	}
	got := *patches[0].Body
	assertPRSignatureLast(t, got, prSignatureMeta("quality").Trailer())
	if !strings.Contains(got, marker) || !strings.Contains(got, "Refreshed.") {
		t.Fatalf("body lost the marker or the text:\n%s", got)
	}

	if _, err := WriteIssueRequest(dir, IssueRequest{Kind: "edit_pr", Repo: "o/r", Number: 5, Agent: "quality", Title: "New title"}); err != nil {
		t.Fatal(err)
	}
	c.ProcessIssueRequestsOnce(context.Background())
	if len(patches) != 2 || patches[1].Body != nil {
		t.Fatalf("a title-only edit must send no body; PATCH calls = %+v", patches)
	}
}

// Hive-internal edits that append a line (Fixes #N, a supersession note)
// keep the PR's own signature last; a body without one is left as it was.
func TestKeepPRSignatureLast(t *testing.T) {
	sig := prSignatureMeta("scanner").Trailer()
	if got := KeepPRSignatureLast("Work.\n\n" + sig + "\n\nFixes #7"); got != "Work.\n\nFixes #7\n\n"+sig {
		t.Fatalf("KeepPRSignatureLast = %q", got)
	}
	if got := KeepPRSignatureLast("Work.\n\nFixes #7"); got != "Work.\n\nFixes #7" {
		t.Fatalf("a body with no signature changed: %q", got)
	}
}

// ReconcilePRAttribution decides "already signed" by the rule
// EnsurePRSignature removes by: a prose line that merely starts with the
// prefix is not a signature, so the PR is still signed.
func TestReconcilePRAttribution_ProsePrefixLineIsNotASignature(t *testing.T) {
	const prose = "-- hive: lines are what the audit reads"
	var edited string
	var editCount int
	srv := reconcilePRMock(t, "Fixes #10\n\n"+prose+"\n", &edited, &editCount)
	defer srv.Close()
	c := testClient(t, srv.URL)
	c.SetAttributionHooks(AttributionHooks{TrailerEnabled: func() bool { return true }})
	meta := prSignatureMeta("quality")
	if err := c.ReconcilePRAttribution(context.Background(), "https://github.com/o/r/pull/12", meta); err != nil {
		t.Fatalf("ReconcilePRAttribution: %v", err)
	}
	if editCount != 1 {
		t.Fatalf("edit calls = %d, want 1: a body with only a prose prefix line is unsigned", editCount)
	}
	lines := strings.Split(strings.TrimRight(edited, "\n"), "\n")
	if last := lines[len(lines)-1]; last != meta.Trailer() {
		t.Fatalf("last line = %q, want %q\n%s", last, meta.Trailer(), edited)
	}
	if !strings.Contains(edited, "Fixes #10\n\n"+prose+"\n") {
		t.Fatalf("prose line not kept above the signature:\n%s", edited)
	}
}

// A contributor's own signature is kept even when it is indented: it is a
// signature by the rule EnsurePRSignature removes by.
func TestReconcilePRAttribution_KeepsIndentedContributorSignature(t *testing.T) {
	const own = "-- hive: agent=contrib backend=claude model=claude-opus-5-5"
	var edited string
	var editCount int
	initial := "Fixes #10\n\n  " + own + "\n"
	srv := reconcilePRMock(t, initial, &edited, &editCount)
	defer srv.Close()
	c := testClient(t, srv.URL)
	c.SetAttributionHooks(AttributionHooks{TrailerEnabled: func() bool { return true }})
	if err := c.ReconcilePRAttribution(context.Background(), "https://github.com/o/r/pull/12", prSignatureMeta("quality")); err != nil {
		t.Fatalf("ReconcilePRAttribution: %v", err)
	}
	final := initial
	if editCount > 0 {
		final = edited
	}
	if strings.Contains(final, "agent=quality") {
		t.Fatalf("contributor's signature replaced by the hub's:\n%s", final)
	}
	assertPRSignatureLast(t, final, own)
}
