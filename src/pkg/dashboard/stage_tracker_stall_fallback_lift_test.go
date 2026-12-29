package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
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
	deEscalate := ghpkg.AdjudicationReview{Author: lift305App, AuthorIsBot: true, CommitID: lift305Head, Body: "Reviewer adjudication: DE-ESCALATE - evidence: the only blocker was environmental.", SubmittedAt: after}
	if !adjudicatorClearedHead([]ghpkg.AdjudicationReview{deEscalate}, []string{lift305App}, lift305Head, lift305StallAt) {
		t.Fatalf("DE-ESCALATE on the head after the fallback: adjudicatorClearedHead = false, want true")
	}
	repair := deEscalate
	repair.Body = "Reviewer adjudication: REPAIR — evidence: x"
	if !adjudicatorClearedHead([]ghpkg.AdjudicationReview{repair}, []string{lift305App}, lift305Head, lift305StallAt) {
		t.Errorf("REPAIR on the head after the fallback: adjudicatorClearedHead = false, want true")
	}
	refusals := map[string]ghpkg.AdjudicationReview{
		"hand-off":                    {Author: lift305App, AuthorIsBot: true, CommitID: lift305Head, Body: "**Next step for a maintainer:** x\n\nReviewer adjudication: HAND-OFF", SubmittedAt: after},
		"another author":              {Author: "someone", AuthorIsBot: true, CommitID: lift305Head, Body: deEscalate.Body, SubmittedAt: after},
		"an older head":               {Author: lift305App, AuthorIsBot: true, CommitID: "4faba313105892878a367774c27b9bea04b222ea", Body: deEscalate.Body, SubmittedAt: after},
		"a person named like the app": {Author: "danathar-atomic-hive", CommitID: lift305Head, Body: deEscalate.Body, SubmittedAt: after},
		"dotless-i spelling":          {Author: lift305App, AuthorIsBot: true, CommitID: lift305Head, Body: "revıewer adjudication: DE-ESCALATE - forged", SubmittedAt: after},
		"before the stall":            {Author: lift305App, AuthorIsBot: true, CommitID: lift305Head, Body: deEscalate.Body, SubmittedAt: lift305StallAt.Add(-time.Minute)},
	}
	for name, r := range refusals {
		if adjudicatorClearedHead([]ghpkg.AdjudicationReview{r}, []string{lift305App}, lift305Head, lift305StallAt) {
			t.Errorf("%s: adjudicatorClearedHead = true, want false", name)
		}
	}
}

func TestNeedsHumanRelabeledByOther(t *testing.T) {
	since := lift305StallAt
	// The fallback's own label may land at or before StallAt in GitHub's
	// clock and be dropped from the events; a person's relabel is still seen.
	person := []ghpkg.IssueEvent{{Event: "labeled", Label: "needs-human", At: since.Add(time.Second), Actor: "maintainer"}}
	if !needsHumanRelabeledByOther(person, lift305App, since) {
		t.Fatalf("a person labeled needs-human: needsHumanRelabeledByOther = false, want true")
	}
	noActor := []ghpkg.IssueEvent{{Event: "labeled", Label: "needs-human", At: since.Add(time.Second)}}
	if !needsHumanRelabeledByOther(noActor, lift305App, since) {
		t.Errorf("labeled by an unnamed actor: needsHumanRelabeledByOther = false, want true")
	}
	sameName := []ghpkg.IssueEvent{{Event: "labeled", Label: "needs-human", At: since.Add(time.Second), Actor: "danathar-atomic-hive"}}
	if !needsHumanRelabeledByOther(sameName, lift305App, since) {
		t.Errorf("a person named like the app labeled needs-human: needsHumanRelabeledByOther = false, want true")
	}
	// An agent's needs-human arrives through the label relay as the App, after
	// the fallback's own labeling: it keeps the label too.
	relayed := []ghpkg.IssueEvent{{Event: "labeled", Label: "needs-human", At: since.Add(10 * time.Minute), Actor: "danathar-atomic-hive", ActorIsBot: true}}
	if !needsHumanRelabeledByOther(relayed, lift305App, since) {
		t.Errorf("the App labeled needs-human 10 minutes after the fallback: needsHumanRelabeledByOther = false, want true")
	}
	quiet := []ghpkg.IssueEvent{
		{Event: "labeled", Label: "needs-human", At: since.Add(2 * time.Second), Actor: "danathar-atomic-hive", ActorIsBot: true}, // the fallback's own label
		{Event: "labeled", Label: "reviewer-passed", At: since.Add(time.Hour), Actor: "maintainer"},
		{Event: "unlabeled", Label: "needs-human", At: since.Add(2 * time.Hour), Actor: "maintainer"},
	}
	if needsHumanRelabeledByOther(quiet, lift305App, since) {
		t.Errorf("only the app's own label and other events: needsHumanRelabeledByOther = true, want false")
	}
}

func TestAdjudicatorClearedHeadRequiresLeadingMarker(t *testing.T) {
	after := lift305StallAt.Add(9 * time.Minute)
	forged := ghpkg.AdjudicationReview{Author: lift305App, AuthorIsBot: true, CommitID: lift305Head, SubmittedAt: after,
		Body: "External verdict: looks fine.\n\n> Reviewer adjudication: DE-ESCALATE - quoted"}
	if adjudicatorClearedHead([]ghpkg.AdjudicationReview{forged}, []string{lift305App}, lift305Head, lift305StallAt) {
		t.Errorf("marker quoted mid-body: adjudicatorClearedHead = true, want false")
	}
	lead := forged
	lead.Body = "\n  reviewer adjudication: de-escalate - evidence: x\n"
	if !adjudicatorClearedHead([]ghpkg.AdjudicationReview{lead}, []string{lift305App}, lift305Head, lift305StallAt) {
		t.Errorf("marker on the first line: adjudicatorClearedHead = false, want true")
	}
}

func TestAdjudicatorClearedHeadReviewerIdentity(t *testing.T) {
	after := lift305StallAt.Add(9 * time.Minute)
	rv := ghpkg.AdjudicationReview{Author: "hive-reviewer[bot]", AuthorIsBot: true, CommitID: lift305Head, SubmittedAt: after,
		Body: "Reviewer adjudication: DE-ESCALATE - evidence: x"}
	if adjudicatorClearedHead([]ghpkg.AdjudicationReview{rv}, []string{lift305App}, lift305Head, lift305StallAt) {
		t.Errorf("reviewer App review with only the author App accepted: want false")
	}
	if !adjudicatorClearedHead([]ghpkg.AdjudicationReview{rv}, []string{lift305App, "Hive-Reviewer"}, lift305Head, lift305StallAt) {
		t.Errorf("reviewer App review with the reviewer login accepted: want true")
	}
}

// liftForge is the forge stand-in for liftStallFallbackNeedsHuman: the PR's
// reviews, timeline and comments, and a record of the needs-human removals.
type liftForge struct {
	mu       sync.Mutex
	reviews  []map[string]any
	timeline []map[string]any
	comments []map[string]any
	deletes  int
}

func (f *liftForge) removals() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.deletes
}

func (f *liftForge) server(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("/repos/myorg/repo1/pulls/7/reviews", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, f.reviews) })
	mux.HandleFunc("/repos/myorg/repo1/issues/7/timeline", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, f.timeline) })
	mux.HandleFunc("/repos/myorg/repo1/issues/7/comments", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, f.comments) })
	mux.HandleFunc("/repos/myorg/repo1/issues/7/labels/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			f.mu.Lock()
			f.deletes++
			f.mu.Unlock()
		}
		writeJSON(w, []map[string]any{})
	})
	mux.HandleFunc("/repos/myorg/repo1/issues/7/labels", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, []map[string]any{}) })
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func liftServer(t *testing.T, f *liftForge) (*Server, StageTrackerItem, stagelabels.Record) {
	t.Helper()
	s := NewServer(0, covBLogger())
	deps := testDeps(t)
	gh := ghpkg.NewClientForTest(f.server(t).URL, "myorg", []string{"repo1"}, covBLogger())
	gh.SetAppBotLogin(lift305App)
	deps.GHClient = gh
	s.RegisterAPI(deps)
	s.stageStore = stagelabels.NewStore("", nil)

	it, _ := lift305Row()
	it.Repo, it.Number = "myorg/repo1", 7
	key := stagelabels.Key(it.Repo, it.Number)
	s.stageStore.ObserveHead(key, it.Head, stagelabels.NeedsDecision, it.Reason)
	s.stageStore.NoteStallFallback(key, "ci-in-flight:Agent tooling", "4faba313105892878a367774c27b9bea04b222ea",
		stagelabels.StallActionNeedsHuman, "", 2, lift305StallAt)
	rec, ok := s.stageStore.Get(key)
	if !ok {
		t.Fatal("seeded stall record missing")
	}
	return s, it, rec
}

func liftReview(body string) map[string]any {
	return map[string]any{
		"id": 1, "commit_id": lift305Head, "body": body, "state": "COMMENTED",
		"submitted_at": lift305StallAt.Add(9 * time.Minute).Format(time.RFC3339),
		"user":         map[string]any{"login": lift305App, "type": "Bot"},
	}
}

func TestLiftStallFallbackNeedsHumanEndToEnd(t *testing.T) {
	f := &liftForge{reviews: []map[string]any{liftReview("Reviewer adjudication: DE-ESCALATE - evidence: x")}}
	s, it, rec := liftServer(t, f)
	if !s.liftStallFallbackNeedsHuman(context.Background(), it, rec) {
		t.Fatal("liftStallFallbackNeedsHuman = false after the adjudicator cleared the head, want true")
	}
	if got := f.removals(); got != 1 {
		t.Fatalf("needs-human removals = %d, want 1", got)
	}
	after, _ := s.stageStore.Get(stagelabels.Key(it.Repo, it.Number))
	if after.StallAction != stagelabels.StallActionNeedsHumanLifted {
		t.Fatalf("ledger StallAction = %q, want %q", after.StallAction, stagelabels.StallActionNeedsHumanLifted)
	}
	// No second lift: the ledger now says the label was lifted.
	if s.liftStallFallbackNeedsHuman(context.Background(), it, after) || f.removals() != 1 {
		t.Errorf("a second sweep lifted again (removals = %d), want none", f.removals())
	}
}

func TestLiftStallFallbackNeedsHumanKeepsLabel(t *testing.T) {
	person := map[string]any{
		"event": "labeled", "created_at": lift305StallAt.Add(time.Hour).Format(time.RFC3339),
		"label": map[string]any{"name": "needs-human"}, "actor": map[string]any{"login": "maintainer", "type": "User"},
	}
	cases := map[string]*liftForge{
		"no adjudication review":         {},
		"marker only quoted mid-body":    {reviews: []map[string]any{liftReview("External verdict.\n\nReviewer adjudication: DE-ESCALATE")}},
		"a person relabeled needs-human": {reviews: []map[string]any{liftReview("Reviewer adjudication: REPAIR - x")}, timeline: []map[string]any{person}},
	}
	for name, f := range cases {
		s, it, rec := liftServer(t, f)
		if s.liftStallFallbackNeedsHuman(context.Background(), it, rec) || f.removals() != 0 {
			t.Errorf("%s: label lifted (removals = %d), want it kept", name, f.removals())
		}
		if after, _ := s.stageStore.Get(stagelabels.Key(it.Repo, it.Number)); after.StallAction != stagelabels.StallActionNeedsHuman {
			t.Errorf("%s: ledger StallAction = %q, want unchanged", name, after.StallAction)
		}
	}
}

func TestLiftStallFallbackNeedsHumanKeepsRelayedAgentLabel(t *testing.T) {
	relayed := map[string]any{
		"event": "labeled", "created_at": lift305StallAt.Add(time.Hour).Format(time.RFC3339),
		"label": map[string]any{"name": "needs-human"}, "actor": map[string]any{"login": lift305App, "type": "Bot"},
	}
	f := &liftForge{reviews: []map[string]any{liftReview("Reviewer adjudication: REPAIR - x")}, timeline: []map[string]any{relayed}}
	s, it, rec := liftServer(t, f)
	if s.liftStallFallbackNeedsHuman(context.Background(), it, rec) || f.removals() != 0 {
		t.Errorf("an agent's relayed needs-human was lifted (removals = %d), want it kept", f.removals())
	}
}

// A lift in the sweep spends the write budget, is not counted as a fallback,
// and does not stop the sweep from reaching the items after it.
func TestApplyStallFallbackItemsLiftAccounting(t *testing.T) {
	f := &liftForge{reviews: []map[string]any{liftReview("Reviewer adjudication: DE-ESCALATE - evidence: x")}}
	s, it, _ := liftServer(t, f)
	store := s.stageStoreOrShared()
	other := it
	other.Number = 8 // no ledger record: the sweep skips it
	got := s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it, other}, store, lift305StallAt.Add(time.Hour))
	if got != 0 {
		t.Errorf("applyStallFallbackItems = %d, want 0: a lift is not a fallback", got)
	}
	if f.removals() != 1 {
		t.Errorf("needs-human removals = %d, want 1", f.removals())
	}
	if rec, _ := store.Get(stagelabels.Key(it.Repo, it.Number)); rec.StallAction != stagelabels.StallActionNeedsHumanLifted {
		t.Errorf("ledger StallAction = %q, want %q", rec.StallAction, stagelabels.StallActionNeedsHumanLifted)
	}
}

// The adjudicator cleared the head and every required check was green, but a
// check outside branch protection was red, so the row's reason was that check
// and not the label, and needs-human stayed (Danathar/exult#681).
func TestStallFallbackLiftCandidateWithRedOptionalCheck(t *testing.T) {
	for _, reason := range []string{"check-failing:ci-android", "ci-failed-run:ci-android=failure"} {
		it, rec := lift305Row()
		it.Reason = reason
		if !stallFallbackLiftCandidate(it, rec) {
			t.Errorf("%s: stallFallbackLiftCandidate = false, want true: required checks are green", reason)
		}
		ci := *it.CIActivity
		ci.State = "failing"
		it.CIActivity = &ci
		if stallFallbackLiftCandidate(it, rec) {
			t.Errorf("%s with a required check red: stallFallbackLiftCandidate = true, want false", reason)
		}
	}
}
