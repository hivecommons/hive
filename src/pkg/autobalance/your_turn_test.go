package autobalance

import "testing"

func turnReady() TurnFacts { return TurnFacts{Revision: "r1", ReviewFinished: true, ChecksGreen: true} }

func TestSettle(t *testing.T) {
	for name, c := range map[string]struct {
		rec    string
		change func(*TurnFacts)
		want   string // "" is void
	}{
		"approve stands":                {RecommendApprove, func(*TurnFacts) {}, RecommendApprove},
		"a new revision voids it":       {RecommendApprove, func(f *TurnFacts) { f.Revision = "r2" }, ""},
		"a new revision voids any":      {RecommendHold, func(f *TurnFacts) { f.Revision = "r2" }, ""},
		"a review asks for changes":     {RecommendApprove, func(f *TurnFacts) { f.ChangeRequest = true }, RecommendOwner},
		"no finished review":            {RecommendApprove, func(f *TurnFacts) { f.ReviewFinished = false }, RecommendOwner},
		"an AI credit line in a commit": {RecommendApprove, func(f *TurnFacts) { f.AICredit = true }, RecommendOwner},
		"checks not passed":             {RecommendApprove, func(f *TurnFacts) { f.ChecksGreen = false }, RecommendOwner},
		"send back needs no facts":      {RecommendSendBack, func(f *TurnFacts) { *f = TurnFacts{Revision: "r1"} }, RecommendSendBack},
		"an unknown word is void":       {"merge", func(*TurnFacts) {}, ""},
	} {
		f := turnReady()
		c.change(&f)
		got, ok := SettleRecommendation(Recommendation{Recommendation: c.rec, Reason: "It is fine.", Revision: "r1"}, f)
		if ok != (c.want != "") || got.Recommendation != c.want {
			t.Errorf("%s: %+v, %v; want %q", name, got, ok, c.want)
		}
		if c.want == RecommendOwner && got.Reason == "It is fine." {
			t.Errorf("%s: the row still gives the adjudicator's reason to approve", name)
		}
	}
	if _, ok := SettleRecommendation(Recommendation{Recommendation: RecommendApprove}, TurnFacts{ReviewFinished: true, ChecksGreen: true}); ok {
		t.Error("an approval of an unknown revision stands")
	}
}

func TestMayApproveTogether(t *testing.T) {
	row := TurnRow{Type: TurnChange, Revision: "r1", Recommendation: &Recommendation{Recommendation: RecommendApprove, Revision: "r1"}}
	if !row.MayApproveTogether(true) {
		t.Fatal("a recommended change is refused")
	}
	if row.MayApproveTogether(false) {
		t.Error("approving means something else on this row")
	}
	for name, change := range map[string]func(*TurnRow){
		"an issue":         func(r *TurnRow) { r.Type = TurnIssue },
		"another revision": func(r *TurnRow) { r.Revision = "r2" },
		"no revision": func(r *TurnRow) {
			r.Revision = ""
			r.Recommendation = &Recommendation{Recommendation: RecommendApprove}
		},
		"no recommendation": func(r *TurnRow) { r.Recommendation = nil },
		"needs the owner":   func(r *TurnRow) { r.Recommendation = &Recommendation{Recommendation: RecommendOwner, Revision: "r1"} },
	} {
		r := row
		change(&r)
		if r.MayApproveTogether(true) {
			t.Errorf("%s may be approved together with others", name)
		}
	}
}
