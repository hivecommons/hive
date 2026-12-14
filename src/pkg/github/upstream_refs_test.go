package github

import (
	"reflect"
	"testing"
)

func TestUpstreamRefsFromText(t *testing.T) {
	body := `This ports tuna-os/escape-hatch#206 (GHSA-mc24-57rv-x778).
Upstream commit: 0123456789abcdef0123456789abcdef01234567.
The follow-up is https://github.com/tuna-os/escape-hatch/pull/207 for context.
Fixes #532.`
	want := []string{
		"0123456789abcdef0123456789abcdef01234567",
		"GHSA-MC24-57RV-X778",
		"tuna-os/escape-hatch#206",
		"tuna-os/escape-hatch#207",
	}
	if got := upstreamRefsFromText(body); !reflect.DeepEqual(got, want) {
		t.Fatalf("upstreamRefsFromText() = %q, want %q", got, want)
	}
}

func TestUpstreamRefsFromTextSkipsFencedExamples(t *testing.T) {
	body := "Ports GHSA-aaaa-bbbb-cccc.\n\n```text\nExample: GHSA-dddd-eeee-ffff\nCommit 1111111111111111111111111111111111111111\n```\n"
	want := []string{"GHSA-AAAA-BBBB-CCCC"}
	if got := upstreamRefsFromText(body); !reflect.DeepEqual(got, want) {
		t.Fatalf("fenced examples must not count as upstream refs: got %q, want %q", got, want)
	}
}

func TestUpstreamRefsFromTextIgnoresShortHexAndBareIssueRefs(t *testing.T) {
	body := "backport of deadbeef and abc1234, closes #42 and Fixes #99"
	if got := upstreamRefsFromText(body); len(got) != 0 {
		t.Fatalf("short hex and bare issue refs must not cluster as upstream refs, got %q", got)
	}
}

func TestUpstreamRefsFromTextDedupesCaseAndRepeats(t *testing.T) {
	body := "GHSA-mc24-57rv-x778 and GHSA-MC24-57RV-X778, see tuna-os/escape-hatch#206 and Tuna-OS/Escape-Hatch#206"
	want := []string{"GHSA-MC24-57RV-X778", "tuna-os/escape-hatch#206"}
	if got := upstreamRefsFromText(body); !reflect.DeepEqual(got, want) {
		t.Fatalf("case/repeat dedupe = %q, want %q", got, want)
	}
}
