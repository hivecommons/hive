package advisory

import (
	"strings"
	"testing"
	"time"
)

// buildFooterDigest is a minimal one-finding digest, enough to exercise both
// the findings branch and the empty branch of FormatDigestMarkdown.
func buildFooterDigest() *Digest {
	return &Digest{
		GeneratedAt: time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC),
		Mode:        "busy",
		ByAgent: map[string][]Finding{
			"scanner": {{Agent: "scanner", Severity: "high", Type: "security", Title: "a finding"}},
		},
		TotalCount: 1,
	}
}

// TestFormatDigestMarkdownBuildFooter asserts the advisory comment names the
// Hive release, commit, producing role and instruction set (#21202).
func TestFormatDigestMarkdownBuildFooter(t *testing.T) {
	md := FormatDigestMarkdown(buildFooterDigest(), DigestOptions{
		Org:         "acme",
		PrimaryRepo: "widgets",
		Build: BuildInfo{
			Version: "5.2.3",
			Commit:  "abc1234",
			Role:    "governor",
		},
		Instructions: InstructionsInfo{
			Name:      "scanner-automerge.md, reviewer-queue.md",
			Hash:      "1a2b3c4d5e6f7890",
			ACMMLevel: 2,
		},
	})

	for _, want := range []string{
		"Hive `5.2.3`",
		"commit `abc1234`",
		"role `governor`",
		"instructions `scanner-automerge.md, reviewer-queue.md`",
		// The hash is shortened to buildFooterHashLen.
		"sha256 `1a2b3c4d5e6f`",
		"ACMM L2",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("digest footer is missing %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "1a2b3c4d5e6f7890") {
		t.Error("instructions hash was not shortened for the compact footer")
	}
}

// TestFormatDigestMarkdownBuildFooterEmptyBranch covers the zero-findings
// freshness digest: the footer must be stamped there too.
func TestFormatDigestMarkdownBuildFooterEmptyBranch(t *testing.T) {
	md := FormatDigestMarkdown(&Digest{GeneratedAt: time.Now(), Mode: "idle"}, DigestOptions{
		ShowEmpty:    true,
		Build:        BuildInfo{Version: "5.2.3", Commit: "abc1234", Role: "governor"},
		Instructions: InstructionsInfo{Name: "scanner-automerge.md", Hash: "deadbeefcafe", ACMMLevel: 1},
	})
	if !strings.Contains(md, "Hive `5.2.3`") || !strings.Contains(md, "instructions `scanner-automerge.md`") {
		t.Errorf("empty digest is missing the build footer:\n%s", md)
	}
}

// TestFormatDigestMarkdownBuildFooterUnknownIsExplicit asserts that a dev or
// otherwise unstamped build renders `unknown` rather than silently omitting a
// field, and that the dev fallback version passes through verbatim (#21202).
func TestFormatDigestMarkdownBuildFooterUnknownIsExplicit(t *testing.T) {
	md := FormatDigestMarkdown(buildFooterDigest(), DigestOptions{})
	for _, want := range []string{"Hive `unknown`", "commit `unknown`", "role `unknown`", "instructions `unknown`"} {
		if !strings.Contains(md, want) {
			t.Errorf("footer is missing explicit %q for an unstamped build:\n%s", want, md)
		}
	}

	dev := FormatDigestMarkdown(buildFooterDigest(), DigestOptions{
		Build: BuildInfo{Version: "0.0.0-dev", Commit: "unknown", Role: "governor"},
	})
	if !strings.Contains(dev, "Hive `0.0.0-dev`") {
		t.Errorf("dev build version was not rendered explicitly:\n%s", dev)
	}
}

// TestFormatDigestMarkdownBuildFooterRegenerateNoDuplicate asserts a regenerated
// comment carries exactly one footer: the digest body is replaced wholesale on
// each cycle, never appended to. Rendering the same options twice must produce
// byte-identical output with one occurrence of every footer field.
func TestFormatDigestMarkdownBuildFooterRegenerateNoDuplicate(t *testing.T) {
	opts := DigestOptions{
		Build:        BuildInfo{Version: "5.2.3", Commit: "abc1234", Role: "governor"},
		Instructions: InstructionsInfo{Name: "scanner-automerge.md", Hash: "deadbeefcafe", ACMMLevel: 2},
	}
	first := FormatDigestMarkdown(buildFooterDigest(), opts)
	second := FormatDigestMarkdown(buildFooterDigest(), opts)
	if first != second {
		t.Fatal("re-rendering an unchanged digest produced a different body")
	}
	for _, field := range []string{"Hive `5.2.3`", "role `governor`", "instructions `scanner-automerge.md`"} {
		if n := strings.Count(second, field); n != 1 {
			t.Errorf("footer field %q appears %d times after regeneration, want 1", field, n)
		}
	}
}

// TestFormatDigestMarkdownBuildFooterNoInternalIdentifiers guards the public
// comment against leaking internal identifiers: the footer must carry only the
// values the caller supplied, never an agent name or hostname-like token.
func TestFormatDigestMarkdownBuildFooterNoInternalIdentifiers(t *testing.T) {
	const agentName = "hive-hub-internal-cluster-agent"
	md := FormatDigestMarkdown(buildFooterDigest(), DigestOptions{
		Build:        BuildInfo{Version: "5.2.3", Commit: "abc1234", Role: "governor"},
		Instructions: InstructionsInfo{Name: "scanner-automerge.md", Hash: "deadbeefcafe", ACMMLevel: 2},
	})
	if strings.Contains(md, agentName) {
		t.Errorf("digest leaks an internal agent identifier:\n%s", md)
	}
	for _, internal := range []string{"cluster.local", ".internal", "hive-hub."} {
		if strings.Contains(md, internal) {
			t.Errorf("digest footer leaks internal token %q:\n%s", internal, md)
		}
	}
}
