package github

import (
	"reflect"
	"testing"
)

func priorityItemsAllOn() PriorityItemPolicy {
	return PriorityItemPolicy{Enabled: true, Stars: true, EndUserIssues: true, Labels: []string{"priority/high", " Priority/Critical-Urgent "}, OrdinaryAfter: 3}
}

func TestPriorityItemsKeyIsLowerCasedRepoAndNumber(t *testing.T) {
	if got := PriorityItemKey(" MyOrg/Repo ", 7); got != "myorg/repo#7" {
		t.Fatalf("Key = %q, want myorg/repo#7", got)
	}
}

func TestPriorityItemsReasonsNamesEverySignalInOrder(t *testing.T) {
	c := NewPriorityItemClassifier(priorityItemsAllOn(), []string{"MyOrg/Repo#7", "  ", "other/repo#7"})
	got := c.Reasons(7, []string{"kind/bug", "PRIORITY/HIGH"}, true, "repo", "myorg/repo")
	want := []string{PriorityReasonStarred, PriorityReasonEndUser, PriorityReasonHighPriority}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Reasons = %v, want %v", got, want)
	}
	if got := c.Reasons(8, []string{"kind/bug"}, false, "myorg/repo"); got != nil {
		t.Fatalf("an unstarred, unlabelled, non-end-user item must have no reason, got %v", got)
	}
	// A star is per item: the same number in another repository is not starred.
	if got := c.Reasons(7, nil, false, "third/repo"); got != nil {
		t.Fatalf("a star on another repository must not count, got %v", got)
	}
	// The label configured with spaces and capitals still matches.
	if got := c.Reasons(9, []string{"priority/critical-urgent"}, false, "myorg/repo"); !reflect.DeepEqual(got, []string{PriorityReasonHighPriority}) {
		t.Fatalf("label reason = %v", got)
	}
}

func TestPriorityItemsReasonsHonoursEachSwitch(t *testing.T) {
	stars := []string{"myorg/repo#7"}
	labels := []string{"priority/high"}

	off := priorityItemsAllOn()
	off.Enabled = false
	if c := NewPriorityItemClassifier(off, stars); c.Active() || c.Reasons(7, labels, true, "myorg/repo") != nil {
		t.Fatalf("a disabled policy must mark nothing")
	}
	noStars := priorityItemsAllOn()
	noStars.Stars = false
	if got := NewPriorityItemClassifier(noStars, stars).Reasons(7, nil, false, "myorg/repo"); got != nil {
		t.Fatalf("stars off: got %v", got)
	}
	noEndUser := priorityItemsAllOn()
	noEndUser.EndUserIssues = false
	if got := NewPriorityItemClassifier(noEndUser, nil).Reasons(7, nil, true, "myorg/repo"); got != nil {
		t.Fatalf("end-user issues off: got %v", got)
	}
	noLabels := priorityItemsAllOn()
	noLabels.Labels = nil
	if got := NewPriorityItemClassifier(noLabels, nil).Reasons(7, labels, false, "myorg/repo"); got != nil {
		t.Fatalf("no labels configured: got %v", got)
	}
}

func TestPriorityItemsNilClassifierMarksNothing(t *testing.T) {
	var c *PriorityItemClassifier
	if c.Active() || c.OrdinaryAfter() != 0 || c.Reasons(1, []string{"priority/high"}, true, "a/b") != nil {
		t.Fatalf("a nil classifier must answer no")
	}
	if got := NewPriorityItemClassifier(priorityItemsAllOn(), nil).OrdinaryAfter(); got != 3 {
		t.Fatalf("OrdinaryAfter = %d, want 3", got)
	}
}

func arrangeRunes(in string, after int) string {
	out := ArrangePriorityItems([]rune(in), func(r rune) bool { return r >= 'A' && r <= 'Z' }, after)
	return string(out)
}

func TestPriorityItemsArrangePutsPriorityFirstAndKeepsBothOrders(t *testing.T) {
	// Upper case is priority, lower case ordinary.
	cases := []struct {
		in    string
		after int
		want  string
	}{
		{"aBcD", 0, "BDac"},           // strict: every priority item first
		{"aBcD", -1, "BDac"},          // a negative guard is strict too
		{"abAcBCdDE", 3, "ABCaDEbcd"}, // one ordinary item after each run of 3
		{"aAbBcC", 1, "AaBbCc"},       // guard of 1 alternates
		{"abABCDEFG", 3, "ABCaDEFbG"}, // the guard keeps firing down the list
		{"ABC", 3, "ABC"},             // nothing ordinary: unchanged
		{"abc", 3, "abc"},             // nothing priority: unchanged
		{"", 3, ""},
		{"aAB", 3, "ABa"}, // a run shorter than the guard: ordinary items follow
	}
	for _, tc := range cases {
		if got := arrangeRunes(tc.in, tc.after); got != tc.want {
			t.Errorf("ArrangePriorityItems(%q, %d) = %q, want %q", tc.in, tc.after, got, tc.want)
		}
	}
}

// The starvation bound the docs state: ordinary item k (1-based) sits no
// later than position k*(after+1), however many items are starred.
func TestPriorityItemsArrangeBoundsHowLongAnOrdinaryItemWaits(t *testing.T) {
	const after = 3
	items := make([]int, 0, 510)
	for i := 0; i < 500; i++ {
		items = append(items, 1) // priority
	}
	for i := 0; i < 10; i++ {
		items = append(items, 0) // ordinary
	}
	out := ArrangePriorityItems(items, func(v int) bool { return v == 1 }, after)
	if len(out) != len(items) {
		t.Fatalf("Arrange changed the item count: %d -> %d", len(items), len(out))
	}
	seen := 0
	for pos, v := range out {
		if v != 0 {
			continue
		}
		seen++
		if limit := seen * (after + 1); pos+1 > limit {
			t.Fatalf("ordinary item %d sits at position %d, past its bound %d", seen, pos+1, limit)
		}
	}
	if seen != 10 {
		t.Fatalf("ordinary items in the result = %d, want 10", seen)
	}
}
