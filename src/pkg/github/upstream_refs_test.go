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
	if got := upstreamRefsFromText(body, "hivecommons/hive"); !reflect.DeepEqual(got, want) {
		t.Fatalf("upstreamRefsFromText() = %q, want %q", got, want)
	}
}

func TestUpstreamRefsFromTextSkipsFencedExamples(t *testing.T) {
	body := "Ports GHSA-aaaa-bbbb-cccc.\n\n```text\nExample: GHSA-dddd-eeee-ffff\nCommit 1111111111111111111111111111111111111111\n```\n"
	want := []string{"GHSA-AAAA-BBBB-CCCC"}
	if got := upstreamRefsFromText(body, "hivecommons/hive"); !reflect.DeepEqual(got, want) {
		t.Fatalf("fenced examples must not count as upstream refs: got %q, want %q", got, want)
	}
}

func TestUpstreamRefsFromTextIgnoresShortHexAndBareIssueRefs(t *testing.T) {
	body := "backport of deadbeef and abc1234, closes #42 and Fixes #99"
	if got := upstreamRefsFromText(body, "hivecommons/hive"); len(got) != 0 {
		t.Fatalf("short hex and bare issue refs must not cluster as upstream refs, got %q", got)
	}
}

func TestUpstreamRefsFromTextDedupesCaseAndRepeats(t *testing.T) {
	body := "GHSA-mc24-57rv-x778 and GHSA-MC24-57RV-X778, see tuna-os/escape-hatch#206 and Tuna-OS/Escape-Hatch#206"
	want := []string{"GHSA-MC24-57RV-X778", "tuna-os/escape-hatch#206"}
	if got := upstreamRefsFromText(body, "hivecommons/hive"); !reflect.DeepEqual(got, want) {
		t.Fatalf("case/repeat dedupe = %q, want %q", got, want)
	}
}

// Same-repo refs are sibling/stacked links, not upstream ports: two PRs that
// both cite a prior PR in the swept repo must not cluster on it. This covers
// the owner/repo#N form, the /pull/N URL form, case folding, and a
// self-reference to the PR's own number (own repo is hivecommons/hive#1234).
// An external repo reference is kept even when its number matches ownNumber.
func TestUpstreamRefsFromTextDropsSameRepoRefs(t *testing.T) {
	body := "Stacked on hivecommons/hive#1234, Refs HiveCommons/Hive#900, see https://github.com/hivecommons/hive/pull/1234 and https://github.com/HiveCommons/Hive/pull/900. Ports tuna-os/escape-hatch#206 and tuna-os/escape-hatch#1234."
	want := []string{"tuna-os/escape-hatch#1234", "tuna-os/escape-hatch#206"}
	if got := upstreamRefsFromText(body, "hivecommons/hive"); !reflect.DeepEqual(got, want) {
		t.Fatalf("same-repo refs must be dropped, external refs kept: got %q, want %q", got, want)
	}
}

// A bare ownRepo (repo name without owner, as repo config may list) must
// still drop same-repo refs, while an external repo with the same PR number
// is kept. With no ownRepo to compare against, nothing is dropped: a PR
// number alone never identifies a same-repo reference.
func TestUpstreamRefsFromTextBareAndEmptyOwnRepo(t *testing.T) {
	body := "Stacked on hivecommons/hive#1234. Ports tuna-os/escape-hatch#1234."
	wantBare := []string{"tuna-os/escape-hatch#1234"}
	if got := upstreamRefsFromText(body, "hive"); !reflect.DeepEqual(got, wantBare) {
		t.Fatalf("bare ownRepo must drop same-repo refs: got %q, want %q", got, wantBare)
	}
	wantEmpty := []string{"hivecommons/hive#1234", "tuna-os/escape-hatch#1234"}
	if got := upstreamRefsFromText(body, ""); !reflect.DeepEqual(got, wantEmpty) {
		t.Fatalf("empty ownRepo must keep all refs: got %q, want %q", got, wantEmpty)
	}
}
