package dashboard

import (
	"strings"
	"testing"
)

// hivecommons/hive#27424: when the pills beside a contributor's name wrap to a
// second line, the lines need a gap and must start at the same left edge. The
// name row owns the spacing; a margin on a pill would indent a wrapped one.
func TestContributorCardPillsWrapWithGap(t *testing.T) {
	body := renderContributePage(t)
	want := `.clanker-user{display:flex;flex-wrap:wrap;align-items:center;gap:var(--sp-2) var(--sp-3);`
	if !strings.Contains(body, want) {
		t.Errorf("contributor card name row has no gap between wrapped pills: missing %q", want)
	}
	for _, selector := range []string{".clanker-status{", ".tier-badge.tier-inline{"} {
		_, rest, found := strings.Cut(body, "\n"+selector)
		if !found {
			t.Fatalf("contribute page has no %q rule", selector)
		}
		rule, _, _ := strings.Cut(rest, "}")
		if strings.Contains(rule, "margin-left") {
			t.Errorf("%q sets margin-left, which indents a wrapped pill", selector)
		}
	}
}
