package prosefilter

import (
	"strings"
	"testing"
)

// PR signature placement: the hive, not the agent, keeps exactly one current
// `-- hive:` line last in every PR body it writes.

const testSig = "-- hive: agent=quality backend=claude model=claude-opus-5-5 effort=high claude=2.1.325"

func lastNonBlankLine(s string) string {
	lines := strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(lines[i]); t != "" {
			return t
		}
	}
	return ""
}

func signatureLineCount(s string) int {
	n := 0
	for _, line := range strings.Split(s, "\n") {
		if IsPRSignatureLine(line) {
			n++
		}
	}
	return n
}

func TestEnsurePRSignature(t *testing.T) {
	const generated = "🤖 Generated with [Claude Code](https://claude.com/claude-code)"
	cases := []struct{ name, body, want string }{
		{"empty body", "", testSig},
		{"no signature", "Fixes the flake.\n\nCloses #12\n", "Fixes the flake.\n\nCloses #12\n\n" + testSig},
		{"backend footer after the signature (zfs-kinoite-complex#556)",
			"Work.\n\nCloses #554\n\n\u2014 hive: agent=scanner backend=claude model=claude-sonnet-5-5\n\n" + generated + "\n",
			"Work.\n\nCloses #554\n\n" + generated + "\n\n" + testSig},
		{"backend footer, no signature", "Work.\n\n" + generated, "Work.\n\n" + generated + "\n\n" + testSig},
		{"legacy Filed-by footer with its rule (appbox#121)",
			"Work.\n\nCloses #9\n\n---\n*Filed by quality agent (ACMM L4/L6 - full mode)*\n",
			"Work.\n\nCloses #9\n\n" + testSig},
		{"legacy Filed-by footer then backend footer (arch-bootc#625)",
			"Work.\n\n---\n*Filed by sec-check agent (ACMM L6 \u2014 full mode)*\n\n" + generated + "\n",
			"Work.\n\n" + generated + "\n\n" + testSig},
		{"bare Filed-by footer", "Work.\n\n_Filed by agent_", "Work.\n\n" + testSig},
		{"stale signature replaced", "Work.\n\n-- hive: agent=quality backend=codex model=gpt-6-astra\n", "Work.\n\n" + testSig},
		{"duplicate signatures collapse",
			"-- hive: agent=old backend=claude\n\nWork.\n\n" + testSig + "\n\n" + testSig + "\n",
			"Work.\n\n" + testSig},
		{"signature mid-body", "Work.\n\n" + testSig + "\n\nMore prose.\n", "Work.\n\nMore prose.\n\n" + testSig},
		{"markers and closing lines stay above",
			"Work.\n\n<!-- hive:carried-fence reason=tests-removed from=#1 -->\n\n" + testSig + "\n\nCloses #7\n<!-- hive:issue-link-fixed -->\n",
			"Work.\n\n<!-- hive:carried-fence reason=tests-removed from=#1 -->\n\nCloses #7\n<!-- hive:issue-link-fixed -->\n\n" + testSig},
		{"CRLF body", "Work.\r\n\r\n-- hive: agent=x backend=y\r\n", "Work.\n\n" + testSig},
		{"fenced example is quoted content",
			"Format:\n\n```\n-- hive: agent=x backend=y\n*Filed by quality agent*\n```\n",
			"Format:\n\n```\n-- hive: agent=x backend=y\n*Filed by quality agent*\n```\n\n" + testSig},
		{"prose naming the prefix is not a signature",
			"-- hive: lines are what the monthly audit reads.\n",
			"-- hive: lines are what the monthly audit reads.\n\n" + testSig},
		{"fence on the first line",
			"```\n-- hive: agent=x backend=y\n```\n",
			"```\n-- hive: agent=x backend=y\n```\n\n" + testSig},
		{"stale signature between two fenced blocks",
			"```\na\n```\n\n-- hive: agent=old backend=y\n\n```\nb\n```\n",
			"```\na\n```\n\n```\nb\n```\n\n" + testSig},
		{"Filed-by footer with a blank line under its rule",
			"Work.\n\n---\n\n*Filed by quality agent*\n",
			"Work.\n\n" + testSig},
		{"Filed-by footer and rule are the whole body",
			"---\n*Filed by sec-check agent (ACMM L6 - full mode)*\n",
			testSig},
		{"Filed-by footer mid-body keeps one gap",
			"Work.\n\n*Filed by quality agent*\n\nMore.\n",
			"Work.\n\nMore.\n\n" + testSig},
		{"Filed-by footer right under prose keeps the gap below",
			"Work.\n*Filed by quality agent*\n\nMore.\n",
			"Work.\n\nMore.\n\n" + testSig},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EnsurePRSignature(tc.body, testSig)
			if got != tc.want {
				t.Fatalf("EnsurePRSignature(%q)\n got %q\nwant %q", tc.body, got, tc.want)
			}
			if last := lastNonBlankLine(got); last != testSig {
				t.Fatalf("last non-blank line = %q, want the signature", last)
			}
			if again := EnsurePRSignature(got, testSig); again != got {
				t.Fatalf("not idempotent:\nonce  %q\ntwice %q", got, again)
			}
		})
	}
}

func TestEnsurePRSignatureEmptySignatureLeavesBody(t *testing.T) {
	const body = "Work.\n\n-- hive: agent=x backend=y\n\n*Filed by quality agent*\n"
	for _, sig := range []string{"", "   "} {
		if got := EnsurePRSignature(body, sig); got != body {
			t.Fatalf("EnsurePRSignature(body, %q) = %q, want the body unchanged", sig, got)
		}
	}
}

func TestEnsurePRSignatureUnclosedFenceDoesNotHideSignature(t *testing.T) {
	body := "Work.\n\n```\nnot closed\n\n-- hive: agent=old backend=y\n"
	got := EnsurePRSignature(body, testSig)
	if n := signatureLineCount(got); n != 1 || lastNonBlankLine(got) != testSig {
		t.Fatalf("got %q: %d signature lines, want exactly one, last", got, n)
	}
}

func TestKeepPRSignatureLast(t *testing.T) {
	cases := []struct{ name, body, want string }{
		{"no signature is byte-identical", "Work.\r\n\r\nFixes #7  \n", "Work.\r\n\r\nFixes #7  \n"},
		{"already last is unchanged", "Work.\n\n" + testSig, "Work.\n\n" + testSig},
		{"appended line moves above",
			"Work.\n\n" + testSig + "\n\nFixes #7",
			"Work.\n\nFixes #7\n\n" + testSig},
		{"signature on the first line",
			testSig + "\n\nFixes #7",
			"Fixes #7\n\n" + testSig},
		{"the last signature wins",
			"Work.\n\n-- hive: agent=old backend=y\n\n" + testSig + "\n\n<!-- hive:superseded-claim -->",
			"Work.\n\n<!-- hive:superseded-claim -->\n\n" + testSig},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := KeepPRSignatureLast(tc.body); got != tc.want {
				t.Fatalf("KeepPRSignatureLast(%q)\n got %q\nwant %q", tc.body, got, tc.want)
			}
		})
	}
}

func TestIsPRSignatureLine(t *testing.T) {
	for _, line := range []string{testSig, "\u2014 hive: agent=scanner backend=claude", "  -- hive: agent=x  "} {
		if !IsPRSignatureLine(line) {
			t.Errorf("IsPRSignatureLine(%q) = false, want true", line)
		}
	}
	for _, line := range []string{"", "-- hive: is the prefix", "> -- hive: agent=x", "`-- hive: agent=x`", "Note -- hive: agent=x"} {
		if IsPRSignatureLine(line) {
			t.Errorf("IsPRSignatureLine(%q) = true, want false", line)
		}
	}
}

func TestHasPRSignatureLine(t *testing.T) {
	cases := map[string]bool{
		"":                            false,
		"Work.\n\nFixes #7":           false,
		"Work.\n\n" + testSig:         true,
		"Work.\n\n  " + testSig:       true,
		"Work.\r\n\r\n" + testSig:     true,
		"\u2014 hive: agent=x":        true,
		"-- hive: lines are prose":    false,
		"```\n" + testSig + "\n```":   false,
		"```\nnot closed\n" + testSig: true,
	}
	for body, want := range cases {
		if got := HasPRSignatureLine(body); got != want {
			t.Errorf("HasPRSignatureLine(%q) = %v, want %v", body, got, want)
		}
	}
}
