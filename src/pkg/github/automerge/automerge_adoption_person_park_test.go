package automerge

// The park labels a person applied and the adoption decision
// (hivecommons/hive#27407, owner decision 2026-12-28): `needs-human` and a
// `do-not-merge/*` label block a timed adoption when a person applied them,
// and do not when the hive or a bot did — the hive parks pull requests with
// `needs-human` itself (an owner's adoption request on such a parked PR
// must still work), and prow mirrors the draft bit on
// `do-not-merge/work-in-progress`.

import (
	"reflect"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/delegatedecision"
)

// seedIssueEvents replaces the issue events the API serves for n.
func seedIssueEvents(api *stageAPI, n int, events ...map[string]any) {
	api.mu.Lock()
	defer api.mu.Unlock()
	if api.issueEvents == nil {
		api.issueEvents = map[int][]map[string]any{}
	}
	api.issueEvents[n] = events
}

// personParkCandidates lists the person's park labels and nothing else: the
// draft mirror is a bot's, and `hold` is adoptionBlocked's business.
func TestPersonParkCandidates(t *testing.T) {
	got := personParkCandidates([]string{"size/L", "needs-human", "do-not-merge", "do-not-merge/hold", "do-not-merge/blocked", "do-not-merge/work-in-progress", "hold", " NEEDS-HUMAN "})
	want := []string{"needs-human", "do-not-merge", "do-not-merge/hold", "do-not-merge/blocked", "NEEDS-HUMAN"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("personParkCandidates = %v, want %v", got, want)
	}
}

// A `needs-human` label a person applied blocks the timed adoption for as
// long as it is on; the same due head is adopted once the label comes off.
func TestPersonAppliedParkLabelBlocksTimedAdoption(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, adoptPolicy())
	defer done()
	h.adopt.allowMaintainerEdits(7, true)
	seedIssueEvents(h.api, 7, labelEventFor("needs-human", "labeled", "zoe", "2026-10-16T11:00:00Z"))
	key := stageKey("acme", "widget", 7)
	h.observe(adoptPR(7, "aaa"), "check-failing:unit")
	h.clock.advance(2 * time.Hour)
	h.observe(adoptPR(7, "aaa", maintainerLabels072, "role/contributor", "author/clanker", "needs-human"), "check-failing:unit")
	if rec, _ := h.e.stageStoreOrShared().Get(key); rec.AdoptedHead != "" {
		t.Fatalf("adopted over a person's needs-human: %+v", rec)
	}
	h.clock.advance(time.Minute)
	h.observe(adoptPR(7, "aaa", maintainerLabels072, "role/contributor", "author/clanker"), "check-failing:unit")
	if rec, _ := h.e.stageStoreOrShared().Get(key); rec.AdoptedHead != "aaa" {
		t.Fatalf("not adopted once the person's label came off: %+v", rec)
	}
}

// A park label the hive or a bot applied does not block: the hive parks
// pull requests with `needs-human` itself, a person's label the hive took
// off and re-applied is the hive's, and the draft mirror is never a
// person's park. Each case adopts on the owner's request, which must
// keep working on a PR the hive itself parked.
func TestHiveOrBotAppliedParkLabelDoesNotBlock(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events []map[string]any
		labels []string
	}{
		{
			name:   "the hive applied needs-human",
			events: []map[string]any{labelEventFor("needs-human", "labeled", testHiveAppBotLogin, "2026-10-16T11:00:00Z")},
			labels: []string{"needs-human"},
		},
		{
			name:   "a bot applied needs-human",
			events: []map[string]any{labelEventFor("needs-human", "labeled", "renovate[bot]", "2026-10-16T11:00:00Z")},
			labels: []string{"needs-human"},
		},
		{
			name:   "the hive took the label off and re-applied it",
			events: []map[string]any{labelEventFor("needs-human", "labeled", "zoe", "2026-10-16T11:00:00Z"), labelEventFor("needs-human", "unlabeled", testHiveAppBotLogin, "2026-10-16T11:30:00Z"), labelEventFor("needs-human", "labeled", testHiveAppBotLogin, "2026-10-16T12:00:00Z")},
			labels: []string{"needs-human"},
		},
		{
			name:   "a person applied the draft mirror",
			events: []map[string]any{labelEventFor("do-not-merge/work-in-progress", "labeled", "zoe", "2026-10-16T11:00:00Z")},
			labels: []string{"do-not-merge/work-in-progress"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, adoptPolicy())
			defer done()
			h.adopt.allowMaintainerEdits(7, true)
			seedIssueEvents(h.api, 7, tc.events...)
			h.observe(adoptPR(7, "aaa"), "check-failing:unit")
			h.clock.advance(2 * time.Hour)
			labels := append([]string{maintainerLabels072, "role/contributor", "author/clanker", delegatedecision.LabelAdoptSupersede}, tc.labels...)
			h.observe(adoptPR(7, "aaa", labels...), "check-failing:unit")
			rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7))
			if rec.AdoptedHead != "aaa" {
				t.Fatalf("not adopted over a park label nobody person-applied: %+v", rec)
			}
		})
	}
}

// A park label whose authorship cannot be read defers the adoption (nothing
// is recorded), and the read recovering tells the person's label from no
// label at all.
func TestPersonParkLabelUnreadableDefers(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, adoptPolicy())
	defer done()
	h.adopt.allowMaintainerEdits(7, true)
	seedIssueEvents(h.api, 7, labelEventFor("needs-human", "labeled", "zoe", "2026-10-16T11:00:00Z"))
	key := stageKey("acme", "widget", 7)
	h.observe(adoptPR(7, "aaa"), "check-failing:unit")
	h.clock.advance(2 * time.Hour)
	h.adopt.failIssueEvents = true
	h.observe(adoptPR(7, "aaa", maintainerLabels072, "role/contributor", "author/clanker", "needs-human"), "check-failing:unit")
	if rec, _ := h.e.stageStoreOrShared().Get(key); rec.AdoptedHead != "" {
		t.Fatalf("adopted past an unreadable park label: %+v", rec)
	}
	// The read recovers: the person's label now blocks instead of deferring.
	h.adopt.failIssueEvents = false
	h.clock.advance(time.Minute)
	h.observe(adoptPR(7, "aaa", maintainerLabels072, "role/contributor", "author/clanker", "needs-human"), "check-failing:unit")
	if rec, _ := h.e.stageStoreOrShared().Get(key); rec.AdoptedHead != "" {
		t.Fatalf("adopted over a person's needs-human after the read recovered: %+v", rec)
	}
	h.clock.advance(time.Minute)
	h.observe(adoptPR(7, "aaa", maintainerLabels072, "role/contributor", "author/clanker"), "check-failing:unit")
	if rec, _ := h.e.stageStoreOrShared().Get(key); rec.AdoptedHead != "aaa" {
		t.Fatalf("not adopted once the person's label came off: %+v", rec)
	}
}
