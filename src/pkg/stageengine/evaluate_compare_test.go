package stageengine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

const evaluateDiffReportPath = "testdata/evaluate_differences.txt"

// loadStageGoldens reads every stage-golden fixture file into one case list
// (the same corpus TestStageGoldens replays), for Evaluate to be compared
// against today's derivation.
func loadStageGoldens(t *testing.T) []stageGoldenCase {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(stageGoldenDir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatalf("no fixtures under %s", stageGoldenDir)
	}
	var all []stageGoldenCase
	for _, path := range files {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var cases []stageGoldenCase
		if err := json.Unmarshal(raw, &cases); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		all = append(all, cases...)
	}
	return all
}

// TestEvaluateCompareWithToday runs Evaluate over the engine's PR fact corpus
// (testdata/stage_goldens/*.json), the issue fact corpus, scripted scenarios,
// and the known live disagreements from #28656, compares its answers against
// today's functions, and records every difference in
// testdata/evaluate_differences.txt (with level-only differences listed apart).
func TestEvaluateCompareWithToday(t *testing.T) {
	b := evalTestBundle(t)

	var levelOnly []string
	var disagreements []string

	// 1. PR fact corpus (testdata/stage_goldens/*.json).
	fixtures := loadStageGoldens(t)
	sort.Slice(fixtures, func(i, j int) bool { return fixtures[i].Name < fixtures[j].Name })

	prEngine := DeriveFromModel(b, stagelabels.PRItem)
	for _, fx := range fixtures {
		want, facts := runStageGoldenWithFacts(fx.Input)
		if want.Skipped {
			continue
		}
		todayDec := prEngine.Derive(facts)
		ef, cap6 := EvalFactsFromEngine(facts, 6, nil)
		ev := Evaluate(b, ef, cap6)

		todayStage := todayDec.Stage
		evalStage := ev.Stage.Stage
		if todayStage != evalStage {
			disagreements = append(disagreements, fmt.Sprintf("[stage_golden:%s] stage: today=%s (%s) vs evaluate=%s (%s)",
				fx.Name, todayStage, todayDec.Reason, evalStage, ev.Row.Why))
		}
	}

	// 2. Issue fact corpus.
	issueEngine := DeriveFromModel(b, stagelabels.IssueItem)
	pr99 := &Ref{Owner: "acme", Repo: "widgets", Number: 99, Kind: stagelabels.PRItem}
	issueCases := []struct {
		name string
		f    Facts
	}{
		{"actionable", derivedIssueFacts(nil)},
		{"triage-needed", derivedIssueFacts(func(f *Facts) {
			f.Issue.Bucket = BucketReporterTriage
			f.Issue.TriageAwaiting = "reporter-trust gate"
		})},
		{"claimed", derivedIssueFacts(func(f *Facts) {
			f.Issue.Bucket = BucketClaimed
			f.Issue.Claim = &ClaimFact{Holder: "worker", Kind: claims.KindAgent}
		})},
		{"pr-in-progress", derivedIssueFacts(func(f *Facts) {
			f.Issue.Bucket = BucketClaimed
			f.Issue.Claim = &ClaimFact{Holder: "worker", Kind: claims.KindAgent, PRStarted: true}
		})},
		{"covered-by-pr", derivedIssueFacts(func(f *Facts) {
			f.Issue.Bucket = BucketCoveredByPR
			f.Issue.CoveringPR = pr99
			f.Issue.CoveringPRStage = stagelabels.MergeQueue
		})},
		{"needs-decision", derivedIssueFacts(func(f *Facts) {
			f.Park.NeedsHuman = true
		})},
		{"hold-outranks-park", derivedIssueFacts(func(f *Facts) {
			f.Issue.HoldLabel = "hold"
			f.Park.NeedsHuman = true
		})},
	}
	for _, ic := range issueCases {
		todayDec := issueEngine.Derive(ic.f)
		ef, cap6 := EvalFactsFromEngine(ic.f, 6, nil)
		ev := Evaluate(b, ef, cap6)
		if todayDec.Stage != ev.Stage.Stage {
			disagreements = append(disagreements, fmt.Sprintf("[issue:%s] stage: today=%s vs evaluate=%s", ic.name, todayDec.Stage, ev.Stage.Stage))
		}
	}

	// 3. Known live disagreements from #28656 / #28638.
	// 3a. "It is ready" while the label writer / repo policy refuses (e.g. soak or human-merge-path).
	{
		ef := EvalFacts{
			Kind: stagelabels.PRItem,
			Open: true,
			PR: &EvalPRFacts{
				Checks:      ChecksPassed,
				Approved:    TriYes,
				Conflicting: TriNo,
				Mergeable:   TriYes,
				MergeKind:   askpolicy.MergeKindHumanMergePath,
			},
		}
		ev := Evaluate(b, ef, Cap{Level: 6, Opener: Opener{Class: OpenerHive, Trusted: true}})
		// askpolicy.NextStep without MergeKind says StepMerge / ready.
		ns := askpolicy.NextStep(askpolicy.Facts{
			Kind: askpolicy.KindPR, Author: askpolicy.TrustHive, CI: askpolicy.CIGreen, ReviewFinished: true,
		}, nil)
		if ns.Kind == askpolicy.StepMerge && ev.Next.Kind != ActionMerge {
			disagreements = append(disagreements, fmt.Sprintf("[known:ready-vs-writer-refuses] askpolicy.NextStep=%s vs evaluate.Next=%s (%s)",
				ns.Kind, ev.Next.Kind, ev.Row.Why))
		}
	}

	// 3b. "Merge train slot" with trains off: base-refresh without trains enabled.
	{
		ef := EvalFacts{
			Kind: stagelabels.PRItem,
			Open: true,
			PR: &EvalPRFacts{
				Checks:             ChecksPassed,
				Approved:           TriYes,
				Conflicting:        TriNo,
				BehindBase:         TriYes,
				Mergeable:          TriYes,
				BaseRefresh:        true,
				BaseRefreshReason:  "base-refresh:queued",
				MergeTrainsEnabled: false,
			},
		}
		ev := Evaluate(b, ef, Cap{Level: 6, Opener: Opener{Class: OpenerHive, Trusted: true}})
		if !strings.Contains(ev.Row.Why, "merge train") {
			disagreements = append(disagreements, fmt.Sprintf("[known:merge-train-with-trains-off] legacy row says 'Waits for merge train slot' vs evaluate=%s (%s)",
				ev.Stage.Stage, ev.Row.Why))
		}
	}

	// 3c. Approval recorded while row keeps asking (stale park label).
	{
		ef := EvalFacts{
			Kind:   stagelabels.PRItem,
			Open:   true,
			Labels: []string{"needs-human"}, // stale label on row
			PR: &EvalPRFacts{
				Checks:        ChecksPassed,
				Approved:      TriYes,
				HumanApproved: true,
				HumanApprover: "maintainer",
				Conflicting:   TriNo,
				Mergeable:     TriYes,
			},
		}
		ev := Evaluate(b, ef, Cap{Level: 6, Opener: Opener{Class: OpenerPerson, Trusted: true}})
		askHeld := askpolicy.Decide(askpolicy.Facts{
			Kind: askpolicy.KindPR, Held: true, Author: askpolicy.TrustTrusted, CI: askpolicy.CIGreen, ReviewFinished: true, OwnerApproved: true,
		})
		if askHeld == nil && ev.Ask == nil && ev.Next.Kind == ActionMerge {
			disagreements = append(disagreements, "[known:approval-recorded-stale-park] legacy row keeps asking on stale park label vs evaluate clears ask and proceeds to merge")
		}
	}

	// 3d. Two gates parking one PR (sentinel + review verdict).
	{
		ef := EvalFacts{
			Kind:                         stagelabels.PRItem,
			Open:                         true,
			SentinelFlag:                 true,
			SecurityReviewRequiresPerson: true,
			PR: &EvalPRFacts{
				Checks:      ChecksPassed,
				Approved:    TriYes,
				Conflicting: TriNo,
				Mergeable:   TriYes,
			},
		}
		ev := Evaluate(b, ef, Cap{Level: 6, Opener: Opener{Class: OpenerHive, Trusted: true}})
		if ev.Hold != nil && ev.Ask != nil {
			disagreements = append(disagreements, fmt.Sprintf("[known:two-gates-one-pr] legacy splits verdict gate and sentinel gate vs evaluate produces one unified verdict (%s)",
				ev.Ask.Question))
		}
	}

	// 4. Level-only differences (listed apart from the others per #28656).
	for lvl := 1; lvl <= 5; lvl++ {
		ef := EvalFacts{
			Kind: stagelabels.PRItem,
			Open: true,
			PR: &EvalPRFacts{
				Checks:      ChecksPassed,
				Approved:    TriYes,
				Conflicting: TriNo,
				Mergeable:   TriYes,
			},
		}
		ev := Evaluate(b, ef, Cap{Level: lvl, Opener: Opener{Class: OpenerHive, Agent: "scanner", Trusted: true}})
		// Engine today has no level input, so at L6 it says 080-awaiting-merge-admission.
		evL6 := Evaluate(b, ef, Cap{Level: 6, Opener: Opener{Class: OpenerHive, Agent: "scanner", Trusted: true}})
		if ev.Stage.Stage != evL6.Stage.Stage || ev.Next.Kind != evL6.Next.Kind {
			levelOnly = append(levelOnly, fmt.Sprintf("[level:L%d] today-engine-no-level=%s/%s vs evaluate=%s/%s (%s)",
				lvl, evL6.Stage.Stage, evL6.Next.Kind, ev.Stage.Stage, ev.Next.Kind, ev.Row.Why))
		}
	}

	var buf strings.Builder
	buf.WriteString("# Evaluate vs Today Differences (#28656)\n\n")
	buf.WriteString("## Level-only differences (right answer: the repository's own ACMM level)\n\n")
	for _, l := range levelOnly {
		buf.WriteString("- " + l + "\n")
	}
	buf.WriteString("\n## Other disagreements\n\n")
	for _, d := range disagreements {
		buf.WriteString("- " + d + "\n")
	}
	got := buf.String()

	if os.Getenv("HIVE_UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(evaluateDiffReportPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(evaluateDiffReportPath, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}

	wantBytes, err := os.ReadFile(evaluateDiffReportPath)
	if err != nil {
		t.Fatalf("read %s: %v (run with HIVE_UPDATE_GOLDEN=1 to generate)", evaluateDiffReportPath, err)
	}
	if string(wantBytes) != got {
		t.Fatalf("difference report %s drifted; re-run with HIVE_UPDATE_GOLDEN=1 and review.\n--- got ---\n%s", evaluateDiffReportPath, got)
	}
}
