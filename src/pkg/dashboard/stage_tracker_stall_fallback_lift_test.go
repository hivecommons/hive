package dashboard

import (
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

const (
	lift305Head = "c5f6931935918268de971a156e16b29a67a8df90"
	lift305App  = "danathar-atomic-hive[bot]"
)

var lift305StallAt = time.Date(2026, 12, 21, 12, 31, 23, 0, time.UTC)

// lift305Row is Danathar/dns-failover#305 at 14:03Z on 2026-12-21: parked
// at 085 by the stall fallback's needs-human, cleared by the adjudicator
// (reviewer-passed), every required check green on the current head.
func lift305Row() (StageTrackerItem, stagelabels.Record) {
	it := StageTrackerItem{
		Kind: "pr", Repo: "Danathar/dns-failover", Number: 305, Head: lift305Head,
		Reason:     "label:needs-human",
		Labels:     []string{"needs-human", "reviewer-passed", "stage/085-needs-decision", "role/trusted", "author/hive", "dco"},
		CIActivity: &StageTrackerActivity{Head: lift305Head, State: "passing"},
	}
	rec := stagelabels.Record{
		StallReason: "ci-in-flight:Agent tooling",
		StallHead:   "4faba313105892878a367774c27b9bea04b222ea",
		StallCycles: 2,
		StallAction: stagelabels.StallActionNeedsHuman,
		StallAt:     lift305StallAt,
	}
	return it, rec
}

func TestStallFallbackLiftCandidateDNSFailover305(t *testing.T) {
	it, rec := lift305Row()
	if !stallFallbackLiftCandidate(it, rec) {
		t.Fatalf("stallFallbackLiftCandidate(dns-failover#305 after the adjudicator's pass) = false, want true")
	}
}

func TestStallFallbackLiftCandidateRefusals(t *testing.T) {
	cases := []struct {
		name   string
		change func(*StageTrackerItem, *stagelabels.Record)
	}{
		{"needs-human not placed by the stall fallback", func(it *StageTrackerItem, rec *stagelabels.Record) { rec.StallAction = "" }},
		{"no adjudicator pass yet", func(it *StageTrackerItem, rec *stagelabels.Record) {
			it.Labels = []string{"needs-human", "stage/085-needs-decision"}
		}},
		{"adjudicator handed it off", func(it *StageTrackerItem, rec *stagelabels.Record) {
			it.Labels = append(it.Labels, "reviewer-handoff")
		}},
		{"adjudicator recommended close", func(it *StageTrackerItem, rec *stagelabels.Record) {
			it.Labels = append(it.Labels, "reviewer-recommend-close")
		}},
		{"parked at 085 for another reason", func(it *StageTrackerItem, rec *stagelabels.Record) { it.Reason = "sentinel-decision" }},
		{"on hold", func(it *StageTrackerItem, rec *stagelabels.Record) { it.OnHold = true }},
		{"required checks not green", func(it *StageTrackerItem, rec *stagelabels.Record) { it.CIActivity.State = "failing" }},
		{"CI read for an older head", func(it *StageTrackerItem, rec *stagelabels.Record) {
			it.CIActivity.Head = "4faba313105892878a367774c27b9bea04b222ea"
		}},
		{"no needs-human left", func(it *StageTrackerItem, rec *stagelabels.Record) {
			it.Labels = []string{"reviewer-passed", "stage/070-fixing"}
		}},
	}
	for _, c := range cases {
		it, rec := lift305Row()
		ci := *it.CIActivity
		it.CIActivity = &ci
		c.change(&it, &rec)
		if stallFallbackLiftCandidate(it, rec) {
			t.Errorf("%s: stallFallbackLiftCandidate = true, want false", c.name)
		}
	}
}

func TestAdjudicatorClearedHead(t *testing.T) {
	after := lift305StallAt.Add(9 * time.Minute)
	deEscalate := ghpkg.AdjudicationReview{Author: lift305App, CommitID: lift305Head, Body: "Reviewer adjudication: DE-ESCALATE - evidence: the only blocker was environmental.", SubmittedAt: after}
	if !adjudicatorClearedHead([]ghpkg.AdjudicationReview{deEscalate}, lift305App, lift305Head, lift305StallAt) {
		t.Fatalf("DE-ESCALATE on the head after the fallback: adjudicatorClearedHead = false, want true")
	}
	repair := deEscalate
	repair.Body = "Reviewer adjudication: REPAIR — evidence: x"
	if !adjudicatorClearedHead([]ghpkg.AdjudicationReview{repair}, lift305App, lift305Head, lift305StallAt) {
		t.Errorf("REPAIR on the head after the fallback: adjudicatorClearedHead = false, want true")
	}
	refusals := map[string]ghpkg.AdjudicationReview{
		"hand-off":         {Author: lift305App, CommitID: lift305Head, Body: "**Next step for a maintainer:** x\n\nReviewer adjudication: HAND-OFF", SubmittedAt: after},
		"another author":   {Author: "someone", CommitID: lift305Head, Body: deEscalate.Body, SubmittedAt: after},
		"an older head":    {Author: lift305App, CommitID: "4faba313105892878a367774c27b9bea04b222ea", Body: deEscalate.Body, SubmittedAt: after},
		"before the stall": {Author: lift305App, CommitID: lift305Head, Body: deEscalate.Body, SubmittedAt: lift305StallAt.Add(-time.Minute)},
	}
	for name, r := range refusals {
		if adjudicatorClearedHead([]ghpkg.AdjudicationReview{r}, lift305App, lift305Head, lift305StallAt) {
			t.Errorf("%s: adjudicatorClearedHead = true, want false", name)
		}
	}
}

func TestNeedsHumanRelabeledByOther(t *testing.T) {
	since := lift305StallAt
	// The fallback's own label may land at or before StallAt in GitHub's
	// clock and be dropped from the events; a person's relabel is still seen.
	person := []ghpkg.IssueEvent{{Event: "labeled", Label: "needs-human", At: since.Add(time.Second), Actor: "maintainer"}}
	if !needsHumanRelabeledByOther(person, lift305App) {
		t.Fatalf("a person labeled needs-human: needsHumanRelabeledByOther = false, want true")
	}
	noActor := []ghpkg.IssueEvent{{Event: "labeled", Label: "needs-human", At: since.Add(time.Second)}}
	if !needsHumanRelabeledByOther(noActor, lift305App) {
		t.Errorf("labeled by an unnamed actor: needsHumanRelabeledByOther = false, want true")
	}
	quiet := []ghpkg.IssueEvent{
		{Event: "labeled", Label: "needs-human", At: since.Add(10 * time.Minute), Actor: "danathar-atomic-hive", ActorIsBot: true}, // the fallback's own label
		{Event: "labeled", Label: "reviewer-passed", At: since.Add(time.Hour), Actor: "maintainer"},
		{Event: "unlabeled", Label: "needs-human", At: since.Add(2 * time.Hour), Actor: "maintainer"},
	}
	if needsHumanRelabeledByOther(quiet, lift305App) {
		t.Errorf("only the app's own label and other events: needsHumanRelabeledByOther = true, want false")
	}
}

func TestAdjudicatorClearedHeadRequiresLeadingMarker(t *testing.T) {
	after := lift305StallAt.Add(9 * time.Minute)
	forged := ghpkg.AdjudicationReview{Author: lift305App, CommitID: lift305Head, SubmittedAt: after,
		Body: "External verdict: looks fine.\n\n> Reviewer adjudication: DE-ESCALATE - quoted"}
	if adjudicatorClearedHead([]ghpkg.AdjudicationReview{forged}, lift305App, lift305Head, lift305StallAt) {
		t.Errorf("marker quoted mid-body: adjudicatorClearedHead = true, want false")
	}
	lead := forged
	lead.Body = "\n  reviewer adjudication: de-escalate - evidence: x\n"
	if !adjudicatorClearedHead([]ghpkg.AdjudicationReview{lead}, lift305App, lift305Head, lift305StallAt) {
		t.Errorf("marker on the first line: adjudicatorClearedHead = false, want true")
	}
}

func TestAdjudicatorClearedHead(t *testing.T) {
	after := lift305StallAt.Add(9 * time.Minute)
	deEscalate := ghpkg.AdjudicationReview{Author: lift305App, CommitID: lift305Head, Body: "Reviewer adjudication: DE-ESCALATE - evidence: the only blocker was environmental.", SubmittedAt: after}
	if !adjudicatorClearedHead([]ghpkg.AdjudicationReview{deEscalate}, lift305App, lift305Head, lift305StallAt) {
		t.Fatalf("DE-ESCALATE on the head after the fallback: adjudicatorClearedHead = false, want true")
	}
	repair := deEscalate
	repair.Body = "Reviewer adjudication: REPAIR — evidence: x"
	if !adjudicatorClearedHead([]ghpkg.AdjudicationReview{repair}, lift305App, lift305Head, lift305StallAt) {
		t.Errorf("REPAIR on the head after the fallback: adjudicatorClearedHead = false, want true")
	}
	refusals := map[string]ghpkg.AdjudicationReview{
		"hand-off":         {Author: lift305App, CommitID: lift305Head, Body: "**Next step for a maintainer:** x\n\nReviewer adjudication: HAND-OFF", SubmittedAt: after},
		"another author":   {Author: "someone", CommitID: lift305Head, Body: deEscalate.Body, SubmittedAt: after},
		"an older head":    {Author: lift305App, CommitID: "4faba313105892878a367774c27b9bea04b222ea", Body: deEscalate.Body, SubmittedAt: after},
		"before the stall": {Author: lift305App, CommitID: lift305Head, Body: deEscalate.Body, SubmittedAt: lift305StallAt.Add(-time.Minute)},
	}
	for name, r := range refusals {
		if adjudicatorClearedHead([]ghpkg.AdjudicationReview{r}, lift305App, lift305Head, lift305StallAt) {
			t.Errorf("%s: adjudicatorClearedHead = true, want false", name)
		}
	}
}

func TestNeedsHumanRelabeledSince(t *testing.T) {
	since := lift305StallAt
	relabeled := []ghpkg.IssueEvent{
		{Event: "labeled", Label: "needs-human", At: since.Add(time.Second)},
		{Event: "labeled", Label: "needs-human", At: since.Add(time.Hour)},
	}
	if !needsHumanRelabeledSince(relabeled, since) {
		t.Fatalf("needs-human labeled again after the fallback: needsHumanRelabeledSince = false, want true")
	}
	quiet := []ghpkg.IssueEvent{
		{Event: "labeled", Label: "needs-human", At: lift305StallAt.Add(10 * time.Minute)}, // fallback's own label, lagging clock
		{Event: "labeled", Label: "reviewer-passed", At: since.Add(time.Hour)},
		{Event: "unlabeled", Label: "needs-human", At: since.Add(2 * time.Hour)},
	}
	if needsHumanRelabeledSince(quiet, since) {
		t.Errorf("only the fallback's own label and other events: needsHumanRelabeledSince = true, want false")
	}
}
