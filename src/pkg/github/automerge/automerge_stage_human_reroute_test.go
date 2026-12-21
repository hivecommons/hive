package automerge

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The 085 route names a spent reroute only when the dispatch state records
// attempts the reroute policy dispatched (FixDispatchStatus.Rerouted), never
// from the attempt count past the cap: a direction or regression grant, or a
// hive with the reroute disabled, also goes past the cap without a reroute.
func TestWithRerouteSpentNamesOnlyRecordedReroutes(t *testing.T) {
	base := stagelabels.Route{Reasons: []string{"fixer gave up"}}
	for _, n := range []int{0, -1} {
		if got := withRerouteSpent(base, n); len(got.Reasons) != 1 {
			t.Fatalf("rerouted=%d added a reason: %q", n, got.Reasons)
		}
	}
	one := withRerouteSpent(base, 1)
	if len(one.Reasons) != 2 || !strings.Contains(one.Reasons[1], "spent 1 extra attempt past") {
		t.Fatalf("one reroute: %q", one.Reasons)
	}
	two := withRerouteSpent(base, 2)
	if len(two.Reasons) != 2 || !strings.Contains(two.Reasons[1], "spent 2 extra attempts past") {
		t.Fatalf("two reroutes: %q", two.Reasons)
	}
}
