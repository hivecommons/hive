package conformance

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/workflowmodel/hivedefault"
)

// The scenario table's last two rows (hivecommons/hive#28679), the ones the
// earlier scenario pull requests (#29196, #29250) left for the evaluator
// (#28656, merged as stageengine.Evaluate): a workflow that asks for no
// approvals and automatic merge at L5, and one scenario off GitHub. Evaluate
// takes the ACMM level and the opener as its Cap, so both rows now have a
// function to call; each scenario's transcript records the level and the
// opener in its header, as the issue asks of every scenario transcript.

// verdictLine renders a verdict as a transcript line: the row's stage, fact
// and why, the hold, the ask, readiness and the next action. It names no
// workflow state, so the line of one workflow compares with another's —
// what is left is what the level and the opener decide.
func verdictLine(v stageengine.Verdict) string {
	ask, hold := "none", "none"
	if v.Ask != nil {
		ask = fmt.Sprintf("%s: %s", v.Ask.Kind, v.Ask.Question)
	}
	if v.Hold != nil {
		hold = fmt.Sprintf("%s: %s", v.Hold.By, v.Hold.Reason)
	}
	next := string(v.Next.Kind)
	if v.Next.WaitFor != "" {
		next += " (" + v.Next.WaitFor + ")"
	}
	if v.Next.Reason != "" {
		next += ": " + v.Next.Reason
	}
	return fmt.Sprintf("%s/%s (%s) | hold %s | ask %s | ready %t | next %s", v.Row.Stage, v.Row.Fact, v.Row.Why, hold, ask, v.Ready, next)
}

// stepIndex finds a step by name, so the assertions below do not depend on
// the script's order.
func stepIndex(t *testing.T, script []step, name string) int {
	t.Helper()
	for i, s := range script {
		if s.name == name {
			return i
		}
	}
	t.Fatalf("no step %q in the script", name)
	return 0
}

// workflowAskingNothingModel is the table's "workflow that asks for no
// approvals and automatic merge": hive-default's model with every gate,
// every gate reference and every agent grant removed, so nothing in it asks
// anyone to approve or decide anything and no human stands in its merge
// path. What a workflow cannot ask for — the repository's automatic-merge
// switch, which the compiler itself says follows the hive-wide settings and
// not the model — is the scenario's cap input instead: the workflow runs
// where automatic merge is on.
func workflowAskingNothingModel() *workflowmodel.Model {
	m := hivedefault.Model()
	m.Metadata.Name = "no-approvals-automatic-merge"
	m.Spec.Meta.Version = "1"
	m.Spec.Meta.Provenance = workflowmodel.ProvenanceLocal
	m.Spec.Meta.Description = "hive-default asking nothing: no gate, no approval, automatic merge"
	m.Spec.Gates = nil
	m.Spec.Agents = nil
	for i := range m.Spec.Transitions {
		m.Spec.Transitions[i].GateRef = ""
	}
	return m
}

// hiveAuthor is the author facts of a pull request the hive's own agent
// opener opened.
func hiveAuthor(opener string) stageengine.AuthorFacts {
	return stageengine.AuthorFacts{Login: opener, Kind: authorkind.Hive, SelfAuthored: true, Role: stagelabels.RoleTrusted}
}

// evaluatePRAt evaluates p's verdict on f under the level, the opener and
// the repository's automatic-merge switch the scenario names.
func evaluatePRAt(p *workflowmodel.Profile, f stageengine.Facts, hiveLevel int, opener string, autoMerge bool) stageengine.Verdict {
	ef, cap := stageengine.EvalFactsFromEngine(f, hiveLevel, nil)
	cap.Opener.Agent = opener
	cap.RepoAutoMergeKnown, cap.RepoAutoMerge = true, autoMerge
	return stageengine.Evaluate(p, ef, cap)
}

// finishedPRFacts is the finished agent pull request: checks green, review
// approved, no conflicts.
func finishedPRFacts(opener string) stageengine.Facts {
	f := stageengine.Facts{
		Ref:    stageengine.Ref{Owner: testOwner, Repo: testRepo, Number: prNo, Kind: stagelabels.PRItem},
		Open:   true,
		Author: hiveAuthor(opener),
		PR:     &stageengine.PRFacts{HeadSHA: "head", Checks: stageengine.ParseChecks("green")},
	}
	f.PR.Review.State = stageengine.ParseReview("approved")
	f.PR.Lanes = []stageengine.LaneFact{stageengine.SimulatedLane(f)}
	return f
}

// unreviewedPRFacts is the same pull request before any review: checks
// green, no verdict yet. This is the point where a workflow asking for no
// approvals would like to skip review altogether.
func unreviewedPRFacts(opener string) stageengine.Facts {
	f := stageengine.Facts{
		Ref:    stageengine.Ref{Owner: testOwner, Repo: testRepo, Number: prNo, Kind: stagelabels.PRItem},
		Open:   true,
		Author: hiveAuthor(opener),
		PR:     &stageengine.PRFacts{HeadSHA: "head", Checks: stageengine.ParseChecks("green")},
	}
	f.PR.Lanes = []stageengine.LaneFact{stageengine.SimulatedLane(f)}
	return f
}

// playEvaluated runs script under the evaluator instead of the engine:
// each step's facts are adapted (EvalFactsFromEngine) and evaluated under
// the level, the opener and the repository's automatic-merge switch. It
// returns one transcript line per step and the verdicts they summarise.
func playEvaluated(t *testing.T, p *workflowmodel.Profile, script []step, hiveLevel int, opener string, autoMerge bool) ([]string, []stageengine.Verdict) {
	t.Helper()
	f := stageengine.Facts{
		Ref:    stageengine.Ref{Owner: testOwner, Repo: testRepo, Number: prNo, Kind: stagelabels.PRItem},
		Open:   true,
		Author: hiveAuthor(opener),
	}
	f.PR = &stageengine.PRFacts{HeadSHA: "head"}
	var lines []string
	var verdicts []stageengine.Verdict
	for _, s := range script {
		if s.set != nil {
			s.set(&f)
		}
		lane := stageengine.SimulatedLane(f)
		if s.lane != "" {
			lane.Reason = s.lane
		}
		f.PR.Lanes = []stageengine.LaneFact{lane}
		v := evaluatePRAt(p, f, hiveLevel, opener, autoMerge)
		verdicts = append(verdicts, v)
		lines = append(lines, fmt.Sprintf("%-26s %s", s.name, verdictLine(v)))
	}
	return lines, verdicts
}

// TestNoApprovalsAutomaticMergeWorkflowAtL5 runs the table's row "Workflow
// that asks for no approvals and automatic merge | L5 | as every other
// workflow at L5". The verdict comes from the evaluator, whose Cap carries
// the level and the opener; the workflow's own asks must not move it.
func TestNoApprovalsAutomaticMergeWorkflowAtL5(t *testing.T) {
	base, _, err := workflowmodel.Compile(hivedefault.Model())
	if err != nil {
		t.Fatal(err)
	}
	nothing, _, err := workflowmodel.Compile(workflowAskingNothingModel())
	if err != nil {
		t.Fatal(err)
	}

	// The asking-nothing workflow's transcript, the level and the opener in
	// its header, with the repository's automatic merge switched on.
	lines, verdicts := playEvaluated(t, nothing, prScript, 5, "quality", true)
	scenarioTranscript := append([]string{
		"# workflow that asks for no approvals and automatic merge",
		"level L5 in force (hive L5), repository automatic merge on",
		"opener quality (hive agent)",
		"",
	}, lines...)
	assertNoGitHubOnlyTokens(t, "asking-nothing transcript", strings.Join(scenarioTranscript, "\n"))

	// As every other workflow at L5: the verdicts are hive-default's at
	// every step of the script, on everything the level and the opener
	// decide. The workflow's asks — here, having none — change nothing.
	_, baseVerdicts := playEvaluated(t, base, prScript, 5, "quality", true)
	for i := range prScript {
		if got, want := verdictLine(verdicts[i]), verdictLine(baseVerdicts[i]); got != want {
			t.Errorf("step %q: the asking-nothing workflow's verdict moved from hive-default's:\n got %s\nwant %s", prScript[i].name, got, want)
		}
	}

	// The finished pull request: held for review, a person merges it, and
	// the row says why.
	finished := stepIndex(t, prScript, "conflict solved")
	v := verdicts[finished]
	if v.Stage.Abstain || v.Stage.Stage != stagelabels.ReadyForHumanMerge {
		t.Errorf("finished pull request: stage = %s (abstain %t), want %s", v.Stage.Stage, v.Stage.Abstain, stagelabels.ReadyForHumanMerge)
	}
	if v.Hold == nil || v.Hold.By != "cap" || v.Hold.Reason != askpolicy.ReasonPersonMerges {
		t.Errorf("finished pull request: hold = %+v, want cap: %s", v.Hold, askpolicy.ReasonPersonMerges)
	}
	if v.Ask == nil || v.Ask.Kind != askpolicy.AskPRHiveMayNotMerge || v.Ask.Question != askpolicy.ReasonPersonMerges {
		t.Errorf("finished pull request: ask = %+v, want %s: %s", v.Ask, askpolicy.AskPRHiveMayNotMerge, askpolicy.ReasonPersonMerges)
	}
	if !v.Ready || v.Next.Kind != stageengine.ActionAsk {
		t.Errorf("finished pull request: ready = %t, next = %s, want ready and an ask", v.Ready, v.Next.Kind)
	}

	// The same workflow at L6 with automatic merge on is merged by the
	// hive: the L5 verdict above is the level's, not an inert cap.
	_, six := playEvaluated(t, nothing, prScript, 6, "quality", true)
	v6 := six[finished]
	if v6.Next.Kind != stageengine.ActionMerge || v6.Stage.Stage != stagelabels.AwaitingMergeAdmission {
		t.Errorf("finished pull request at L6: next = %s, stage = %s, want merge at %s", v6.Next.Kind, v6.Stage.Stage, stagelabels.AwaitingMergeAdmission)
	}
	if verdictLine(v6) == verdictLine(v) {
		t.Error("the L6 verdict equals the L5 one, so the scenario cannot tell the levels apart")
	}

	// Every other workflow at L5 answers the same on the two points where a
	// workflow's own asks could matter: the finished pull request, and the
	// unreviewed one a no-approvals ask would like to merge as is.
	for key, m := range registered(t) {
		p, _, err := workflowmodel.Compile(m)
		if err != nil {
			t.Fatal(err)
		}
		if got := verdictLine(evaluatePRAt(p, finishedPRFacts("quality"), 5, "quality", true)); got != verdictLine(v) {
			t.Errorf("%s at L5, finished: verdict moved from the asking-nothing workflow's:\n got %s\nwant %s", key, got, verdictLine(v))
		}
		unreviewed := evaluatePRAt(p, unreviewedPRFacts("quality"), 5, "quality", true)
		if unreviewed.Ready || unreviewed.Ask != nil || unreviewed.Stage.Stage != stagelabels.ReviewPending || unreviewed.Next.Kind != stageengine.ActionHandToWorker {
			t.Errorf("%s at L5, unreviewed: verdict = %s, want %s awaiting review with no ask", key, verdictLine(unreviewed), stagelabels.ReviewPending)
		}
	}
}

// TestOneScenarioOffGitHub runs the table's finished-agent-pull-request
// scenario against a fake adapter that is not GitHub: the hive is a token
// user, checks arrive as commit statuses, and there is no merge queue. The
// scenario runs for every shipped workflow, records the level and the
// opener in its transcript header, and expects the assumption-not-available
// warnings of #28760, by name, for every lineage assumption the fake forge
// does not report.
func TestOneScenarioOffGitHub(t *testing.T) {
	const tokenUser = "hive-token-user"
	fakeKind := forge.KindGitea

	for key, m := range registered(t) {
		t.Run(key, func(t *testing.T) {
			p, _, err := workflowmodel.Compile(m)
			if err != nil {
				t.Fatal(err)
			}
			lines := []string{
				"# finished agent pull request on a forge that is not GitHub",
				"the hive is a token user, checks arrive as commit statuses, there is no merge queue",
				"opener the hive (token user)",
			}

			// The fake forge's observations, and the same observations as
			// the GitHub adapter would report them.
			offGitHub := func(hive int, repo *int) (stageengine.EvalFacts, stageengine.Cap) {
				ef, cap := stageengine.EvalFactsFromNonGitHubAdapter(stageengine.NonGitHubForgeInput{
					TokenUser:      tokenUser,
					AuthorLogin:    tokenUser,
					AuthorTrusted:  true,
					Open:           true,
					CommitStatuses: []string{"success", "success"},
					Approved:       stageengine.TriYes,
					Conflicting:    stageengine.TriNo,
					Mergeable:      stageengine.TriYes,
					HiveLevel:      hive,
					RepoLevel:      repo,
				})
				cap.RepoAutoMergeKnown, cap.RepoAutoMerge = true, true
				return ef, cap
			}
			onGitHub := func(hive int) stageengine.Verdict {
				return evaluatePRAt(p, finishedPRFacts(tokenUser), hive, tokenUser, true)
			}

			// Every level: below L6 a person merges it, at L6 the hive
			// merges it — and never through a merge queue, because the
			// forge has none. The verdict is the GitHub adapter's each
			// time: the forge changes the facts' shape, not the verdict.
			for _, level := range []int{1, 2, 3, 4, 5, 6} {
				ef, cap := offGitHub(level, nil)
				v := stageengine.Evaluate(p, ef, cap)
				if gh := onGitHub(level); !reflect.DeepEqual(v, gh) {
					t.Errorf("L%d: the fake forge's verdict differs from the GitHub adapter's:\nfake forge: %s\nGitHub:     %s", level, verdictLine(v), verdictLine(gh))
				}
				if level < 6 {
					if v.Stage.Stage != stagelabels.ReadyForHumanMerge || v.Ask == nil || v.Ask.Kind != askpolicy.AskPRHiveMayNotMerge || v.Ask.Question != askpolicy.ReasonPersonMerges || !v.Ready {
						t.Errorf("L%d: verdict = %s, want held at %s with a person merging it", level, verdictLine(v), stagelabels.ReadyForHumanMerge)
					}
				} else {
					// The forge has no merge queue, so the verdict never
					// says merge queue: the hive merges it directly. The
					// stage a workflow maps merge admission to is its own
					// (not every workflow carries the engine's 080 state),
					// so the pin is the action, not the state's name.
					if v.Stage.Stage == stagelabels.MergeQueue {
						t.Errorf("L6: verdict = %s, want no merge queue on a forge that has none", verdictLine(v))
					}
					if v.Next.Kind != stageengine.ActionMerge || !v.Ready {
						t.Errorf("L6: verdict = %s, want the hive merging it", verdictLine(v))
					}
				}
				lines = append(lines, fmt.Sprintf("level L%d in force (hive L%d): %s", level, level, verdictLine(v)))
			}

			// The ceiling rows: a repository held below the hive's level is
			// decided at its own, and one set above it cannot exceed it —
			// the plain L5 verdict both times.
			held, raised := 5, 6
			plainEf, plainCap := offGitHub(5, nil)
			plain := stageengine.Evaluate(p, plainEf, plainCap)
			for _, c := range []struct {
				title string
				hive  int
				repo  *int
			}{
				{"L6 hive, repository held at L5", 6, &held},
				{"L5 hive, repository set to L6", 5, &raised},
			} {
				ef, cap := offGitHub(c.hive, c.repo)
				v := stageengine.Evaluate(p, ef, cap)
				if verdictLine(v) != verdictLine(plain) {
					t.Errorf("%s: verdict is not the plain L5 row's:\n got %s\nwant %s", c.title, verdictLine(v), verdictLine(plain))
				}
				lines = append(lines, fmt.Sprintf("%s: %s", c.title, verdictLine(v)))
			}

			// The warning half (#28760): binding the workflow on the fake
			// forge warns, by name, for every assumption the forge's
			// adapter does not report; a model without a lineage block says
			// so instead of staying silent. The line names the fact the
			// workflow leans on — the forge-neutral vocabulary the lineage
			// block shares with the forge adapters — not the assumption's
			// own id.
			if m.Metadata.Lineage == nil {
				lines = append(lines, "binding warns "+workflowmodel.CodeLineageMissing+": source and assumptions not recorded")
			} else {
				for _, a := range m.Metadata.Lineage.Assumptions {
					if forge.ReportsFact(fakeKind, forge.Fact(a.Fact)) {
						lines = append(lines, fmt.Sprintf("assumption holds on the fake forge: %s", a.Fact))
						continue
					}
					lines = append(lines, fmt.Sprintf("binding warns %s: assumes %s", workflowmodel.CodeAssumptionNotAvailable, a.Fact))
				}
			}
			assertNoGitHubOnlyTokens(t, "off-github scenario("+key+")", strings.Join(lines, "\n"))
		})
	}

	// hive-default leans on facts only the GitHub adapter reports, so the
	// scenario's warning expectation has something to expect: every one of
	// its assumptions warns on the fake forge, by name.
	lineage := hivedefault.Model().Metadata.Lineage
	if lineage == nil || len(lineage.Assumptions) == 0 {
		t.Fatal("hive-default names no lineage assumptions, so the off-GitHub scenario cannot expect the warnings by name")
	}
	for _, a := range lineage.Assumptions {
		if forge.ReportsFact(fakeKind, forge.Fact(a.Fact)) {
			t.Errorf("assumption %s: the fake forge (%s) reports %q, so the scenario cannot expect the warning by name", a.ID, fakeKind, a.Fact)
		}
	}
}
