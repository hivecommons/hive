package autobalance

import (
	"testing"

	"github.com/hivecommons/hive/pkg/adjudication"
)

// When a recommendation stands, and what an approval the facts refuse becomes,
// is pkg/adjudication's rule (Record.Stands, Record.Refuse) and is tested
// there; the board settles the record before the row carries it.

func TestMayApproveTogether(t *testing.T) {
	row := TurnRow{Type: adjudication.TypeChange, Revision: "r1", Recommendation: &Recommendation{Recommendation: adjudication.Approve, Revision: "r1"}}
	if !row.MayApproveTogether(true) {
		t.Fatal("a recommended change is refused")
	}
	if row.MayApproveTogether(false) {
		t.Error("approving means something else on this row")
	}
	for name, change := range map[string]func(*TurnRow){
		"an issue":         func(r *TurnRow) { r.Type = adjudication.TypeIssue },
		"another revision": func(r *TurnRow) { r.Revision = "r2" },
		"no revision": func(r *TurnRow) {
			r.Revision = ""
			r.Recommendation = &Recommendation{Recommendation: adjudication.Approve}
		},
		"no recommendation": func(r *TurnRow) { r.Recommendation = nil },
		"needs the owner": func(r *TurnRow) {
			r.Recommendation = &Recommendation{Recommendation: adjudication.NeedsOwner, Revision: "r1"}
		},
		"shadow mode": func(r *TurnRow) {
			r.Recommendation = &Recommendation{Recommendation: adjudication.Approve, Revision: "r1", Shadow: true}
		},
		"closing": func(r *TurnRow) {
			r.Recommendation = &Recommendation{Recommendation: adjudication.Close, Revision: "r1"}
		},
	} {
		r := row
		change(&r)
		if r.MayApproveTogether(true) {
			t.Errorf("%s may be approved together with others", name)
		}
	}
}
