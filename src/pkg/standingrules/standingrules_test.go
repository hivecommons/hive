package standingrules

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The tests are hermetic: an in-memory store (path "") or a temp file, a
// fixed clock the test moves by hand, and no hive imports.

var (
	day0 = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	// workflowFacts is the issue's own example: a re-run workflow caller.
	workflowFacts = Facts{
		Repo:          "hivecommons/hive",
		Files:         []string{".github/workflows/ci.yml"},
		Shape:         "workflow-files",
		AuthorTrusted: true,
	}
)

// decide records n same-way decisions on the kind, one every second day from
// day0, so ten of them span 18 days and clear the 14-day bound.
func decide(t *testing.T, st *Store, f Facts, action string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if err := st.Record(Decision{
			Facts: f, Number: 100 + i, Action: action, Actor: "owner", ActorTrusted: true,
			At: day0.Add(time.Duration(i) * 48 * time.Hour),
		}); err != nil {
			t.Fatalf("record decision %d: %v", i, err)
		}
	}
}

func TestBoundsNeedTenDecisions(t *testing.T) {
	st := New("")
	decide(t, st, workflowFacts, "allow-ci", 9)
	if got := st.Candidates(day0.Add(30 * 24 * time.Hour)); len(got) != 0 {
		t.Fatalf("9 decisions proposed %d rules; the bound is 10", len(got))
	}
	// The tenth decision, on a new item at the every-second-day cadence:
	// the latest decision on a ref counts once, so re-deciding one of the
	// nine would leave the kind at nine deciding items.
	if err := st.Record(Decision{Facts: workflowFacts, Number: 109, Action: "allow-ci", Actor: "owner", ActorTrusted: true, At: day0.Add(9 * 48 * time.Hour)}); err != nil {
		t.Fatalf("record the tenth decision: %v", err)
	}
	if got := st.Candidates(day0.Add(30 * 24 * time.Hour)); len(got) != 1 {
		t.Fatalf("10 decisions proposed %d rules, want 1", len(got))
	}
}

func TestBoundsNeedFourteenDays(t *testing.T) {
	st := New("")
	// Ten decisions inside one week: a busy afternoon teaches nothing.
	for i := 0; i < 10; i++ {
		if err := st.Record(Decision{Facts: workflowFacts, Number: 200 + i, Action: "allow-ci", Actor: "owner", ActorTrusted: true, At: day0.Add(time.Duration(i) * 12 * time.Hour)}); err != nil {
			t.Fatalf("record: %v", err)
		}
	}
	if got := st.Candidates(day0.Add(30 * 24 * time.Hour)); len(got) != 0 {
		t.Fatalf("decisions spanning 4.5 days proposed %d rules; the bound is 14 days", len(got))
	}
	if err := st.Record(Decision{Facts: workflowFacts, Number: 210, Action: "allow-ci", Actor: "owner", ActorTrusted: true, At: day0.Add(15 * 24 * time.Hour)}); err != nil {
		t.Fatalf("record: %v", err)
	}
	if got := st.Candidates(day0.Add(30 * 24 * time.Hour)); len(got) != 1 {
		t.Fatalf("decisions spanning 15 days proposed %d rules, want 1", len(got))
	}
}

func TestBoundsNeedAllDecisionsOfTheKindTheSame(t *testing.T) {
	st := New("")
	decide(t, st, workflowFacts, "approve", 10)
	// One dissenting decision on an eleventh item of the same kind: "all the
	// same" is per kind, not per action, so "you approved 10 of 10" may not
	// hide the close-wontfix behind a count on the approves alone.
	if err := st.Record(Decision{Facts: workflowFacts, Number: 999, Action: "close-wontfix", Actor: "owner", ActorTrusted: true, At: day0.Add(20 * 24 * time.Hour)}); err != nil {
		t.Fatalf("record dissent: %v", err)
	}
	if got := st.Candidates(day0.Add(30 * 24 * time.Hour)); len(got) != 0 {
		t.Fatalf("a kind with one dissenting decision proposed %d rules; all the same is per kind", len(got))
	}
	// The dissent reversed: the latest decision on the ref is the person's
	// answer, so the kind is uniform again and counts every deciding item.
	if err := st.Record(Decision{Facts: workflowFacts, Number: 999, Action: "approve", Actor: "owner", ActorTrusted: true, At: day0.Add(21 * 24 * time.Hour)}); err != nil {
		t.Fatalf("record reversal: %v", err)
	}
	candidates := st.Candidates(day0.Add(30 * 24 * time.Hour))
	if len(candidates) != 1 || candidates[0].Action != "approve" || candidates[0].Evidence.Count != 11 {
		t.Fatalf("a uniform kind of eleven deciding items should count 11 of 11, got %+v", candidates)
	}
}

func TestEvidenceOnlyFromTrustedPeopleOnTrustedUnexcludedItems(t *testing.T) {
	cases := []struct {
		name string
		fix  func(*Decision)
	}{
		{"untrusted person", func(d *Decision) { d.ActorTrusted = false }},
		{"untrusted author", func(d *Decision) { d.Facts.AuthorTrusted = false }},
		{"sentinel item", func(d *Decision) { d.Excluded.Sentinel = true }},
		{"protected path", func(d *Decision) { d.Excluded.ProtectedPath = true }},
		{"red-team item", func(d *Decision) { d.Excluded.RedTeam = true }},
		{"adopters file", func(d *Decision) { d.Excluded.Adopters = true }},
		{"level-capped", func(d *Decision) { d.Excluded.LevelCapped = true }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := New("")
			// One clean decision, then nine of the case under test, so the
			// count alone would pass every other bound.
			if err := st.Record(Decision{Facts: workflowFacts, Number: 300, Action: "approve", Actor: "owner", ActorTrusted: true, At: day0}); err != nil {
				t.Fatalf("record clean: %v", err)
			}
			for i := 0; i < 9; i++ {
				d := Decision{Facts: workflowFacts, Number: 301 + i, Action: "approve", Actor: "owner", ActorTrusted: true, At: day0.Add(time.Duration(i+2) * 24 * time.Hour)}
				tc.fix(&d)
				if err := st.Record(d); err != nil {
					t.Fatalf("record: %v", err)
				}
			}
			if got := st.Candidates(day0.Add(30 * 24 * time.Hour)); len(got) != 0 {
				t.Fatalf("a kind taught by %s proposed a rule; only a trusted person's decision on a trusted, unexcluded item teaches", tc.name)
			}
		})
	}
}

func TestTakenBackDecisionNeverCounts(t *testing.T) {
	st := New("")
	decide(t, st, workflowFacts, "allow-ci", 10)
	if err := st.Record(Decision{Facts: workflowFacts, Number: 100, Action: "allow-ci", Actor: "owner", ActorTrusted: true, At: day0.Add(20 * 24 * time.Hour), TakenBack: true}); err != nil {
		t.Fatalf("record reversal: %v", err)
	}
	if got := st.Candidates(day0.Add(30 * 24 * time.Hour)); len(got) != 0 {
		t.Fatalf("a kind with a taken-back decision proposed %d rules; none taken back is a bound", len(got))
	}
}

func TestProposeCreatesAtMostOneRulePerWeek(t *testing.T) {
	st := New("")
	decide(t, st, workflowFacts, "allow-ci", 12)
	other := workflowFacts
	other.Files = []string{"src/main.go"}
	other.Shape = "plain"
	for i := 0; i < 15; i++ {
		if err := st.Record(Decision{Facts: other, Number: 400 + i, Action: "approve", Actor: "owner", ActorTrusted: true, At: day0.Add(time.Duration(i) * 24 * time.Hour)}); err != nil {
			t.Fatalf("record: %v", err)
		}
	}
	now := day0.Add(30 * 24 * time.Hour)
	first, err := st.Propose(now)
	if err != nil || first == nil {
		t.Fatalf("first propose: %v, %v", first, err)
	}
	// The strongest case (15 decisions) wins the week's one proposal.
	if first.Action != "approve" {
		t.Fatalf("the week's proposal is %q; the strongest case is the approve kind", first.Action)
	}
	second, err := st.Propose(now.Add(24 * time.Hour))
	if err != nil {
		t.Fatalf("second propose: %v", err)
	}
	if second != nil {
		t.Fatalf("a second proposal came 1 day after the first; the cap is one a week")
	}
	third, err := st.Propose(now.Add(8 * 24 * time.Hour))
	if err != nil {
		t.Fatalf("third propose: %v", err)
	}
	if third == nil || third.Action != "allow-ci" {
		t.Fatalf("after the cooldown the waiting kind was not proposed: %v", third)
	}
}

func TestDeclinedKindStaysOutSixtyDays(t *testing.T) {
	st := New("")
	decide(t, st, workflowFacts, "allow-ci", 10)
	now := day0.Add(30 * 24 * time.Hour)
	r, err := st.Propose(now)
	if err != nil || r == nil {
		t.Fatalf("propose: %v, %v", r, err)
	}
	if _, err := st.Decline(r.ID, "owner", now.Add(time.Hour)); err != nil {
		t.Fatalf("decline: %v", err)
	}
	if again, err := st.Propose(now.Add(30 * 24 * time.Hour)); err != nil || again != nil {
		t.Fatalf("a declined kind was re-proposed after 30 days: %v, %v", again, err)
	}
	again, err := st.Propose(now.Add(61 * 24 * time.Hour))
	if err != nil {
		t.Fatalf("re-propose: %v", err)
	}
	if again == nil || again.ID != r.ID {
		t.Fatalf("after 60 days the kind was not re-proposed under its id: %v", again)
	}
}

func TestAcceptMatchAndRemove(t *testing.T) {
	st := New("")
	decide(t, st, workflowFacts, "allow-ci", 10)
	now := day0.Add(30 * 24 * time.Hour)
	r, err := st.Propose(now)
	if err != nil || r == nil {
		t.Fatalf("propose: %v, %v", r, err)
	}
	// Before acceptance there is no match: the hive never adopts a rule.
	if _, ok := st.Match(workflowFacts, Exclusions{}); ok {
		t.Fatalf("a proposed rule matched; only an accepted rule answers")
	}
	if _, err := st.Accept(r.ID, "owner", now.Add(time.Hour)); err != nil {
		t.Fatalf("accept: %v", err)
	}
	got, ok := st.Match(workflowFacts, Exclusions{})
	if !ok || got.Action != "allow-ci" {
		t.Fatalf("an accepted rule did not answer its exact kind: %v, %v", got, ok)
	}
	// The match is exact: another file, shape or repository is another kind.
	for _, other := range []Facts{
		{Repo: workflowFacts.Repo, Files: []string{"src/main.go"}, Shape: workflowFacts.Shape, AuthorTrusted: true},
		{Repo: workflowFacts.Repo, Files: workflowFacts.Files, Shape: "plain", AuthorTrusted: true},
		{Repo: "other/repo", Files: workflowFacts.Files, Shape: workflowFacts.Shape, AuthorTrusted: true},
		{Repo: workflowFacts.Repo, Files: workflowFacts.Files, Shape: workflowFacts.Shape},
	} {
		if _, ok := st.Match(other, Exclusions{}); ok {
			t.Fatalf("the rule matched a different kind (%+v); the match is exact", other)
		}
	}
	// A rule never covers what always needs the owner.
	for _, ex := range []Exclusions{
		{Sentinel: true}, {ProtectedPath: true}, {RedTeam: true}, {Adopters: true}, {LevelCapped: true},
	} {
		if _, ok := st.Match(workflowFacts, ex); ok {
			t.Fatalf("the rule matched an item with exclusions %+v", ex)
		}
	}
	if _, err := st.Remove(r.ID, "owner", now.Add(2*time.Hour)); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, ok := st.Match(workflowFacts, Exclusions{}); ok {
		t.Fatalf("a removed rule still matched; removal is one click and takes effect at once")
	}
}

func TestAcceptedRuleStopsAtFirstDifferingDecision(t *testing.T) {
	st := New("")
	decide(t, st, workflowFacts, "allow-ci", 10)
	now := day0.Add(30 * 24 * time.Hour)
	r, err := st.Propose(now)
	if err != nil || r == nil {
		t.Fatalf("propose: %v, %v", r, err)
	}
	if _, err := st.Accept(r.ID, "owner", now); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := st.Record(Decision{Facts: workflowFacts, Number: 500, Action: "close-wontfix", Actor: "owner", ActorTrusted: true, At: now.Add(time.Hour)}); err != nil {
		t.Fatalf("record differing: %v", err)
	}
	if _, ok := st.Match(workflowFacts, Exclusions{}); ok {
		t.Fatalf("the rule still matched after a differing decision; an accepted rule stops at the first decision that differs")
	}
	rules, _ := st.List()
	if len(rules) != 1 || rules[0].State != StateStopped || rules[0].StoppedRef != "hivecommons/hive#500" {
		t.Fatalf("the stopped rule does not name the decision that stopped it: %+v", rules)
	}
	// The stopped kind stays out for the suppression window, past the
	// proposal cooldown.
	if again, err := st.Propose(now.Add(8 * 24 * time.Hour)); err != nil || again != nil {
		t.Fatalf("a stopped kind was re-proposed after the cooldown: %v, %v", again, err)
	}
}

// A non-owner writer's differing decision, or one on an excluded item, still
// stops an accepted rule and suppresses the kind: stopping is fail-safe, and
// only teaching is limited to trusted actors.
func TestUntrustedOrExcludedDifferingDecisionStopsAcceptedRule(t *testing.T) {
	for name, d := range map[string]Decision{
		"untrusted actor": {Actor: "writer", ActorTrusted: false},
		"excluded item":   {Actor: "owner", ActorTrusted: true, Excluded: Exclusions{ProtectedPath: true}},
	} {
		st := New("")
		decide(t, st, workflowFacts, "allow-ci", 10)
		now := day0.Add(30 * 24 * time.Hour)
		r, err := st.Propose(now)
		if err != nil || r == nil {
			t.Fatalf("%s: propose: %v, %v", name, r, err)
		}
		if _, err := st.Accept(r.ID, "owner", now); err != nil {
			t.Fatalf("%s: accept: %v", name, err)
		}
		d.Facts, d.Number, d.Action, d.At = workflowFacts, 600, "close-wontfix", now.Add(time.Hour)
		if err := st.Record(d); err != nil {
			t.Fatalf("%s: record: %v", name, err)
		}
		if _, ok := st.Match(workflowFacts, Exclusions{}); ok {
			t.Fatalf("%s: the rule still matched after a differing decision", name)
		}
		if again, err := st.Propose(now.Add(8 * 24 * time.Hour)); err != nil || again != nil {
			t.Fatalf("%s: the stopped kind was re-proposed inside the suppression window: %v, %v", name, again, err)
		}
	}
}

func TestTakenBackDecisionStopsAcceptedRule(t *testing.T) {
	st := New("")
	decide(t, st, workflowFacts, "allow-ci", 10)
	now := day0.Add(30 * 24 * time.Hour)
	r, err := st.Propose(now)
	if err != nil || r == nil {
		t.Fatalf("propose: %v, %v", r, err)
	}
	if _, err := st.Accept(r.ID, "owner", now); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := st.Record(Decision{Facts: workflowFacts, Number: 100, Action: "allow-ci", Actor: "owner", ActorTrusted: true, At: now.Add(time.Hour), TakenBack: true}); err != nil {
		t.Fatalf("record reversal: %v", err)
	}
	if _, ok := st.Match(workflowFacts, Exclusions{}); ok {
		t.Fatalf("the rule still matched after the owner took a decision of its kind back")
	}
}

func TestSameItemDecidedTwiceCountsOnce(t *testing.T) {
	st := New("")
	// Twenty decisions on one item, one a day for twenty days: still one
	// deciding item, so nothing can be proposed from it. Re-deciding an
	// item is not evidence, and it cannot teach a rule by repetition.
	for i := 0; i < 20; i++ {
		if err := st.Record(Decision{Facts: workflowFacts, Number: 100, Action: "allow-ci", Actor: "owner", ActorTrusted: true, At: day0.Add(time.Duration(i) * 24 * time.Hour)}); err != nil {
			t.Fatalf("record: %v", err)
		}
	}
	if got := st.Candidates(day0.Add(30 * 24 * time.Hour)); len(got) != 0 {
		t.Fatalf("decisions on one item proposed %d rules; the latest decision on a ref counts once", len(got))
	}
	// Item #109 flips from close-wontfix to allow-ci: the person's latest
	// answer is the one that counts, so the kind stays uniform.
	decide(t, st, workflowFacts, "allow-ci", 9)
	for _, action := range []string{"close-wontfix", "allow-ci"} {
		if err := st.Record(Decision{Facts: workflowFacts, Number: 109, Action: action, Actor: "owner", ActorTrusted: true, At: day0.Add(20 * 24 * time.Hour)}); err != nil {
			t.Fatalf("record: %v", err)
		}
	}
	candidates := st.Candidates(day0.Add(30 * 24 * time.Hour))
	if len(candidates) != 1 || candidates[0].Action != "allow-ci" || candidates[0].Evidence.Count != 10 {
		t.Fatalf("ten deciding items should make one uniform kind, got %+v", candidates)
	}
}

func TestStorePersistsAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "standing-rules.json")
	st := New(path)
	decide(t, st, workflowFacts, "allow-ci", 10)
	now := day0.Add(30 * 24 * time.Hour)
	r, err := st.Propose(now)
	if err != nil || r == nil {
		t.Fatalf("propose: %v, %v", r, err)
	}
	if _, err := st.Accept(r.ID, "owner", now); err != nil {
		t.Fatalf("accept: %v", err)
	}
	restarted := New(path)
	got, ok := restarted.Match(workflowFacts, Exclusions{})
	if !ok || got.ID != r.ID {
		t.Fatalf("the accepted rule did not survive a restart: %v, %v", got, ok)
	}
	if _, decisions := restarted.List(); decisions != 10 {
		t.Fatalf("the decision log did not survive a restart: %d decisions", decisions)
	}
	// A damaged file is not a crash: the store starts empty, like the other
	// ledgers.
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatalf("damage the store: %v", err)
	}
	if _, ok := New(path).Match(workflowFacts, Exclusions{}); ok {
		t.Fatalf("a damaged store matched a rule")
	}
}

func TestOwnerCallsRefuseWrongState(t *testing.T) {
	st := New("")
	decide(t, st, workflowFacts, "allow-ci", 10)
	now := day0.Add(30 * 24 * time.Hour)
	if _, err := st.Accept("sr-none", "owner", now); err != ErrUnknownRule {
		t.Fatalf("accepting an unknown rule: %v", err)
	}
	r, err := st.Propose(now)
	if err != nil || r == nil {
		t.Fatalf("propose: %v, %v", r, err)
	}
	if _, err := st.Remove(r.ID, "owner", now); err != ErrWrongState {
		t.Fatalf("removing a proposed rule: %v", err)
	}
	if _, err := st.Accept(r.ID, "owner", now); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if _, err := st.Accept(r.ID, "owner", now); err != ErrWrongState {
		t.Fatalf("accepting an accepted rule: %v", err)
	}
	if _, err := st.Decline(r.ID, "owner", now); err != ErrWrongState {
		t.Fatalf("declining an accepted rule: %v", err)
	}
}

func TestRecordRefusesIncompleteDecision(t *testing.T) {
	st := New("")
	if err := st.Record(Decision{Number: 1, Action: "approve", At: day0}); err == nil {
		t.Fatalf("a decision without a repository was recorded")
	}
	if err := st.Record(Decision{Facts: Facts{Repo: "a/b"}, Action: "approve", At: day0}); err == nil {
		t.Fatalf("a decision without a number was recorded")
	}
}

func TestDamagedStoreIsSetAsideNotReset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sr.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := New(path)
	if st.Notice() == "" {
		t.Fatal("a damaged store produced no notice")
	}
	decide(t, st, workflowFacts, "allow-ci", 1)
	got, err := os.ReadFile(path + ".corrupt")
	if err != nil || string(got) != "{not json" {
		t.Fatalf("the damaged file was not kept: %q %v", got, err)
	}
	if _, n := st.List(); n != 1 {
		t.Fatalf("decisions = %d, want 1 after starting empty", n)
	}
}

func TestUnreadableStoreIsNeverOverwritten(t *testing.T) {
	// A directory at the path reads with an error that is not "not exist".
	path := filepath.Join(t.TempDir(), "sr.json")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	st := New(path)
	if err := st.Record(Decision{Facts: workflowFacts, Number: 1, Action: "approve", At: day0}); err == nil {
		t.Fatal("persist overwrote a store it could not read")
	}
}
