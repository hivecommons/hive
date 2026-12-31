package dashboard

import (
	"os/exec"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// An end-user customer's issue sorts ahead of ordinary work in the same
// stage and attention tier, while age-first still decides among end-user
// issues and among everything else. The attention tier and the sunk tier
// keep their precedence: needs-human, hold and blocked rows are untouched.
func TestStageTrackerEndUserSortsAhead(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	since := func(d time.Duration) *time.Time { ts := base.Add(-d); return &ts }
	items := []StageTrackerItem{
		{Repo: "a/b", Number: 1, Kind: "issue", Stage: 10, StageSince: since(9 * 24 * time.Hour)},                                // oldest ordinary
		{Repo: "a/b", Number: 2, Kind: "issue", Stage: 10, StageSince: since(time.Hour), EndUserIssue: true},                     // end user, young
		{Repo: "a/b", Number: 3, Kind: "issue", Stage: 10, StageSince: since(2 * time.Hour)},                                     // ordinary, young
		{Repo: "a/b", Number: 4, Kind: "issue", Stage: 10, StageSince: since(3 * time.Hour), EndUserIssue: true},                 // end user, older than #2
		{Repo: "a/b", Number: 5, Kind: "issue", Stage: 10, StageSince: since(30 * 24 * time.Hour), Modifiers: []string{modHold}}, // hold still sinks
	}
	sort.SliceStable(items, stageTrackerLess(items))
	got := make([]int, 0, len(items))
	for _, it := range items {
		got = append(got, it.Number)
	}
	want := []int{4, 2, 1, 3, 5}
	if !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

// The contribute queue reads the flag the enumeration stamped; an older
// snapshot without it offers the issue as ordinary work.
func TestIssueEndUserFromMap(t *testing.T) {
	cases := []struct {
		name string
		in   map[string]any
		want bool
	}{
		{"stamped", map[string]any{"end_user": true}, true},
		{"false", map[string]any{"end_user": false}, false},
		{"absent", map[string]any{"title": "x"}, false},
		{"not a bool", map[string]any{"end_user": "true"}, false},
		{"nil map", nil, false},
	}
	for _, tc := range cases {
		if got := issueEndUserFromMap(tc.in); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The row carries the mark, its accessible name, and the words (never
// colour alone); a PR, an unflagged row or an end-user row with no author
// produces nothing extra.
func TestStageTrackerEndUserChip(t *testing.T) {
	html := indexHTML(t)
	chips := jsFunc(t, html, "stageTrackerChipsHtml")
	if !strings.Contains(chips, "stageTrackerEndUserChipHtml(item)") {
		t.Fatalf("the row's chip cluster must render the end-user mark:\n%s", chips)
	}
	phone := jsFunc(t, html, "stageTrackerPhoneRowHtml")
	if !strings.Contains(phone, "stageTrackerEndUserChipHtml(item)") {
		t.Fatalf("the phone card must render the end-user mark:\n%s", phone)
	}
	if !strings.Contains(html, `.ham-badge.ham-badge-customer, .ham-badge.ham-badge-priority {`) {
		t.Fatal("the end-user chip has no style rule")
	}
	if !strings.Contains(html, `.ham-phone-state .ham-badge-customer, .ham-phone-state .ham-badge-priority {`) {
		t.Fatal("the phone card's end-user chip has no phone-scale rule")
	}

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — the end-user chip was NOT executed by this run")
	}
	script := strings.Join([]string{
		"const assert = require('assert');",
		jsFunc(t, html, "esc"),
		jsFunc(t, html, "stageTrackerEndUserChipHtml"),
	}, "\n") + `
const marked = stageTrackerEndUserChipHtml({ kind: 'issue', number: 7, author: 'ada', end_user_issue: true });
assert.ok(marked.startsWith('<span class="ham-badge ham-badge-customer"'), marked);
assert.ok(marked.includes('aria-label="Filed by an end-user customer (@ada)'), marked);
assert.ok(marked.includes('title="Filed by an end-user customer (@ada)'), marked);
assert.ok(/>end user</.test(marked), marked);
// Not an issue (a PR never carries the mark).
assert.strictEqual(stageTrackerEndUserChipHtml({ kind: 'pr', author: 'ada', end_user_issue: true }), '');
// The flag absent or false: an unknown author claims nothing.
assert.strictEqual(stageTrackerEndUserChipHtml({ kind: 'issue', author: 'stranger' }), '');
assert.strictEqual(stageTrackerEndUserChipHtml({ kind: 'issue', author: 'ada', end_user_issue: false }), '');
assert.strictEqual(stageTrackerEndUserChipHtml(null), '');
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node failed: %v\n%s", err, out)
	}
}
