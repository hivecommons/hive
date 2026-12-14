package automerge

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// forkAuthorAwayWith decides whether a fork PR the hive declined to adopt
// goes to a person before the 072 dwell (hivecommons/hive#23077): only an
// author whose relay is offline (or who has none here) past the adoption
// clock. An online relay, or no presence source, keeps the dwell.
func TestForkAuthorAwayWith(t *testing.T) {
	p := adoptPolicy()
	nudged := time.Date(2026, 12, 10, 21, 43, 0, 0, time.UTC)
	rec := stagelabels.Record{NudgeHead: "aaa", NudgeCount: 1, FirstNudgeAt: nudged, ForkRehomeRefusedHead: "aaa"}
	offline := ContributorPresence{Registered: true, Online: false, LastSeen: nudged.Add(-4 * time.Hour)}
	online := ContributorPresence{Registered: true, Online: true, LastSeen: nudged}
	late := nudged.Add(16 * time.Hour)
	for _, tc := range []struct {
		name        string
		head        string
		presence    ContributorPresence
		hasPresence bool
		now         time.Time
		want        bool
	}{
		{"offline past the clock", "aaa", offline, true, late, true},
		{"unregistered past the clock", "aaa", ContributorPresence{}, true, nudged.Add(72 * time.Hour), true},
		{"offline inside the clock", "aaa", offline, true, nudged.Add(time.Minute), false},
		{"online relay keeps the dwell", "aaa", online, true, late, false},
		{"no presence source keeps the dwell", "aaa", offline, false, late, false},
		{"another head", "bbb", offline, true, late, false},
	} {
		if got := forkAuthorAwayWith(rec, tc.head, p, tc.now, tc.presence, tc.hasPresence); got != tc.want {
			t.Errorf("%s: away = %t, want %t", tc.name, got, tc.want)
		}
	}
}

// The question note names both answers and how to give each on GitHub.
func TestForkRerouteQuestion(t *testing.T) {
	q := ForkRerouteQuestion("@mallory")
	for _, s := range []string{
		"**Question (maintainer):**",
		"leave it with @mallory?",
		"`/hive decision reroute`",
		"`/hive decision reroute @login`",
		"`" + stagelabels.ReturnedToContributor.Label() + "`",
		"`hold`",
	} {
		if !strings.Contains(q, s) {
			t.Errorf("question missing %q:\n%s", s, q)
		}
	}
	if strings.Contains(q, "@@") {
		t.Errorf("doubled @:\n%s", q)
	}
}
