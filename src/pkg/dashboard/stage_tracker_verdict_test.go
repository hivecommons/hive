package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// boardVerdictConfig is a configuration whose board reads the one verdict.
func boardVerdictConfig(level int) *config.Config {
	cfg := &config.Config{}
	cfg.Decisions.BoardVerdict = config.BoardVerdictEvaluate
	cfg.ACMMLevel = &level
	return cfg
}

// TestBoardVerdictLegacyDefaultChangesNothing: the default answer is the
// legacy one — no verdict is computed, no row field moves.
func TestBoardVerdictLegacyDefaultChangesNothing(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: &config.Config{}}
	it := askedIssueRow(simpleStageOpen, func(it *StageTrackerItem) { it.triageWaiting = true })
	why, approve, asked := it.Simple.Why, it.Simple.Approve, it.Simple.NeedsDecision
	resp := &StageTrackerResponse{Items: []StageTrackerItem{it}}
	stageTrackerVerdictPass(s, resp)
	row := resp.Items[0].Simple
	if row.Verdict != nil {
		t.Fatalf("a legacy board computed a verdict: %+v", row.Verdict)
	}
	if row.Why != why || row.Approve != approve || row.NeedsDecision != asked {
		t.Fatalf("the legacy answer moved the row: why %q (was %q), approve %q (was %q), asks %v (was %v)",
			row.Why, why, row.Approve, approve, row.NeedsDecision, asked)
	}
}

// TestBoardVerdictEvaluateAnswersTriageRow: the verdict owns the ask, the
// buttons and the words — a triage row asks the evaluator's triage question
// with the evaluator's buttons.
func TestBoardVerdictEvaluateAnswersTriageRow(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: boardVerdictConfig(6)}
	it := StageTrackerItem{Kind: "issue", Repo: "acme/repo", Number: 5,
		Stage: stagelabels.TriageNeeded.Number(), triageWaiting: true,
		Simple: &StageTrackerSimple{Stage: simpleStageOpen}}
	resp := &StageTrackerResponse{Items: []StageTrackerItem{it}}
	stageTrackerVerdictPass(s, resp)
	row := resp.Items[0].Simple
	if row.Verdict == nil || row.Verdict.Ask == nil || row.Verdict.Ask.Kind != string(askpolicy.AskIssueTriage) {
		t.Fatalf("triage verdict = %+v", row.Verdict)
	}
	if !row.NeedsDecision || row.Approve != decisionActionAcceptTriage {
		t.Fatalf("the row did not take the verdict's ask: %+v", *row)
	}
	if row.Surface == nil || len(row.Surface.Buttons) != 2 ||
		row.Surface.Buttons[0].Verb != askpolicy.VerbApprove || row.Surface.Buttons[1].Verb != askpolicy.VerbClose {
		t.Fatalf("the row did not take the verdict's buttons: %+v", row.Surface)
	}
	if row.Why != askpolicy.ReasonTriage {
		t.Fatalf("the row's words = %q, want the evaluator's triage question", row.Why)
	}
	if row.Outcome == nil || row.Outcome.State != string(askpolicy.StateAsks) || row.Outcome.Ask != string(askpolicy.AskIssueTriage) {
		t.Fatalf("the row's outcome = %+v, want it to agree with the verdict", row.Outcome)
	}
}

// TestBoardVerdictNamesRepositoryACMMCap: a row whose verdict the ACMM cap
// changed says so (#28678): the ask names the level in force for the
// repository, where the verdict's own words stay generic.
func TestBoardVerdictNamesRepositoryACMMCap(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: boardVerdictConfig(5)}
	resp := &StageTrackerResponse{Items: []StageTrackerItem{readyPRRow(nil)}}
	stageTrackerVerdictPass(s, resp)
	row := resp.Items[0].Simple
	if row.Verdict == nil || row.Verdict.Ask == nil || row.Verdict.Ask.Kind != string(askpolicy.AskPRHiveMayNotMerge) {
		t.Fatalf("cap verdict = %+v", row.Verdict)
	}
	if want := askpolicy.ReasonPersonMergesAtLevel(5); row.Why != want {
		t.Fatalf("the cap ask = %q, want %q", row.Why, want)
	}
	if !row.Ready || row.Stage != simpleStageMerge {
		t.Fatalf("a capped ready row = stage %q ready %v", row.Stage, row.Ready)
	}
}

// TestBoardVerdictUntrustedOpenerAsk: a ready pull request by an untrusted
// opener at L6 asks exactly the evaluator's untrusted-author question, with
// the evaluator's buttons.
func TestBoardVerdictUntrustedOpenerAsk(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: boardVerdictConfig(6)}
	resp := &StageTrackerResponse{Items: []StageTrackerItem{
		readyPRRow(func(it *StageTrackerItem) { it.hiveAuthored, it.AuthorKind = false, "human" }),
	}}
	stageTrackerVerdictPass(s, resp)
	row := resp.Items[0].Simple
	if row.Verdict == nil || row.Verdict.Ask == nil || row.Verdict.Ask.Kind != string(askpolicy.AskPRUntrustedAuthor) {
		t.Fatalf("untrusted verdict = %+v", row.Verdict)
	}
	if !row.NeedsDecision || row.Why != askpolicy.ReasonUntrusted || !row.Ready {
		t.Fatalf("the row did not take the verdict's ask: %+v", *row)
	}
	if row.Surface == nil || len(row.Surface.Buttons) != 2 ||
		row.Surface.Buttons[0].Verb != askpolicy.VerbApprove || row.Surface.Buttons[1].Verb != askpolicy.VerbDelegate {
		t.Fatalf("the row did not take the verdict's buttons: %+v", row.Surface)
	}
}

// TestBoardVerdictHeldRowKeepsItsColumn: a held row keeps the column the
// build put it in and carries the verdict's hold marker and reason.
func TestBoardVerdictHeldRowKeepsItsColumn(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: boardVerdictConfig(6)}
	it := StageTrackerItem{Kind: "issue", Repo: "acme/repo", Number: 9,
		Labels: []string{"hold"}, Hold: &StageTrackerHold{By: "person", Reason: "waiting for the owner"},
		Simple: &StageTrackerSimple{Stage: simpleStageClaimed}}
	resp := &StageTrackerResponse{Items: []StageTrackerItem{it}}
	stageTrackerVerdictPass(s, resp)
	row := resp.Items[0].Simple
	if row.Verdict == nil || row.Verdict.Hold == nil || row.Verdict.Hold.By != "person" {
		t.Fatalf("hold verdict = %+v", row.Verdict)
	}
	if row.Stage != simpleStageClaimed {
		t.Fatalf("a held row moved columns: %q", row.Stage)
	}
	if row.Marker != simpleMarkerHold || row.Why != "held: waiting for the owner" {
		t.Fatalf("the row did not take the verdict's hold: marker %q why %q", row.Marker, row.Why)
	}
	if row.NeedsDecision {
		t.Fatalf("a held row asks nobody: %+v", *row)
	}
}

// TestBoardVerdictAutomaticRow: a row the verdict does not ask about says
// what the hive is doing next and offers no lead button.
func TestBoardVerdictAutomaticRow(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: boardVerdictConfig(6)}
	resp := &StageTrackerResponse{Items: []StageTrackerItem{readyPRRow(nil)}}
	stageTrackerVerdictPass(s, resp)
	row := resp.Items[0].Simple
	if row.Verdict == nil || row.Verdict.Ask != nil {
		t.Fatalf("automatic verdict = %+v", row.Verdict)
	}
	if row.Verdict.Next.Kind != "merge" || !row.Verdict.Ready {
		t.Fatalf("an L6 ready hive pull request = %+v, want the merge step", row.Verdict.Next)
	}
	if row.NeedsDecision || row.Approve != "" {
		t.Fatalf("an automatic row offers no decision: %+v", *row)
	}
	if row.Outcome == nil || row.Outcome.State != string(askpolicy.StateMoving) {
		t.Fatalf("the row's outcome = %+v, want moving", row.Outcome)
	}
}

// TestApproveRefusalReadsTheVerdict: the decision endpoint reads the same
// verdict the page renders — an approval of an item the verdict does not ask
// about is refused with the verdict's reason; one it asks about is not.
func TestApproveRefusalReadsTheVerdict(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: boardVerdictConfig(6)}
	asking := readyPRRow(func(it *StageTrackerItem) {
		it.hiveAuthored, it.AuthorKind, it.Number = false, "human", 8
	})
	items := []StageTrackerItem{readyPRRow(nil), asking}
	stageTrackerVerdictPass(s, &StageTrackerResponse{Items: items})
	s.stageTrackerCacheMu.Lock()
	s.stageTrackerCache.items = items
	s.stageTrackerCacheMu.Unlock()

	if why, refused := s.approveRefusal("acme/repo", 5, "pr"); !refused {
		t.Fatalf("an approval of a row the verdict does not ask about was not refused")
	} else if !strings.Contains(why, "ready to merge") {
		t.Fatalf("the refusal = %q, want the verdict's reason", why)
	}
	if _, refused := s.approveRefusal("acme/repo", 8, "pr"); refused {
		t.Fatalf("an approval of a row the verdict asks about was refused")
	}
	if _, refused := s.delegatedDecideRefusal("acme/repo", 8, "pr"); refused {
		t.Fatalf("\"Let hive decide\" was refused on a row the verdict asks about")
	}
	if why, refused := s.delegatedDecideRefusal("acme/repo", 5, "pr"); !refused || !strings.Contains(why, "ready to merge") {
		t.Fatalf("\"Let hive decide\" on an automatic row = (%q, %v), want the verdict's reason", why, refused)
	}
}

// TestForgeNounWords: the page adds the forge's own noun where the verdict's
// forge-neutral words say "change request"; the neutral noun and an empty
// noun change nothing.
func TestForgeNounWords(t *testing.T) {
	const words = "a change request the label writer refuses"
	if got := forgeNounWords(words, "pull request"); got != "a pull request the label writer refuses" {
		t.Fatalf("github noun = %q", got)
	}
	if got := forgeNounWords(words, "merge request"); got != "a merge request the label writer refuses" {
		t.Fatalf("gitlab noun = %q", got)
	}
	if got := forgeNounWords(words, forge.NeutralChangeRequestNoun); got != words {
		t.Fatalf("the neutral noun rewrote the words: %q", got)
	}
	if got := forgeNounWords(words, ""); got != words {
		t.Fatalf("no noun rewrote the words: %q", got)
	}
}

// TestForgeChangeRequestNoun: each forge's own noun for a change request.
func TestForgeChangeRequestNoun(t *testing.T) {
	cases := map[forge.Kind]string{
		forge.KindGitHub:  "pull request",
		forge.KindGitLab:  "merge request",
		forge.KindGitea:   "pull request",
		forge.KindForgejo: "pull request",
		forge.Kind(""):    forge.NeutralChangeRequestNoun,
	}
	for kind, want := range cases {
		if got := kind.ChangeRequestNoun(); got != want {
			t.Fatalf("%s noun = %q, want %q", kind, got, want)
		}
	}
}

// TestBoardVerdictModeIsTheSetting: an unset or unknown value keeps the
// legacy answer; only `evaluate` turns the verdict on.
func TestBoardVerdictModeIsTheSetting(t *testing.T) {
	cases := map[string]string{
		"":         config.BoardVerdictLegacy,
		"legacy":   config.BoardVerdictLegacy,
		"evaluate": config.BoardVerdictEvaluate,
		"EVALUATE": config.BoardVerdictEvaluate,
		"nonsense": config.BoardVerdictLegacy,
	}
	for set, want := range cases {
		cfg := &config.Config{}
		cfg.Decisions.BoardVerdict = set
		if got := cfg.Decisions.BoardVerdictMode(); got != want {
			t.Fatalf("board_verdict %q = %q, want %q", set, got, want)
		}
	}
}

// TestApproveRefusalAbstainingVerdictFallsBack: a verdict in which the
// evaluator answered nothing is no answer — the approval is judged by the
// legacy row exactly as if the row carried no verdict, the way
// delegatedDecideRefusal already falls through.
func TestApproveRefusalAbstainingVerdictFallsBack(t *testing.T) {
	if !(&StageTrackerVerdict{AbstainReason: "no lane observed the PR"}).abstained() || (&StageTrackerVerdict{Stage: "090-ready"}).abstained() {
		t.Fatalf("abstained() does not read the blanked stage")
	}
	s := newTestServer()
	s.deps = &Dependencies{Config: boardVerdictConfig(6)}
	items := []StageTrackerItem{readyPRRow(nil)}
	stageTrackerVerdictPass(s, &StageTrackerResponse{Items: items})
	answer := func(v *StageTrackerVerdict) (string, bool) {
		row := items[0]
		simple := *row.Simple
		simple.Verdict = v
		row.Simple = &simple
		s.stageTrackerCacheMu.Lock()
		s.stageTrackerCache.items = []StageTrackerItem{row}
		s.stageTrackerCacheMu.Unlock()
		return s.approveRefusal("acme/repo", row.Number, "pr")
	}
	wantWhy, wantRefused := answer(nil)
	if why, refused := answer(&StageTrackerVerdict{AbstainReason: "no lane observed the PR"}); why != wantWhy || refused != wantRefused {
		t.Fatalf("abstaining verdict = (%q, %v), want the legacy answer (%q, %v)", why, refused, wantWhy, wantRefused)
	}
}

func TestBoardVerdictBlockedIssueKeepsItsColumn(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: boardVerdictConfig(6)}
	for _, tc := range []struct {
		stage  stagelabels.Stage
		column string
	}{
		{stagelabels.Excluded, simpleStageOpen},
		{stagelabels.Actionable, simpleStageActionable},
	} {
		t.Run(tc.column, func(t *testing.T) {
			const why = "Waiting for #10 to be done."
			resp := &StageTrackerResponse{Items: []StageTrackerItem{{
				Kind: "issue", Repo: "acme/repo", Number: 9, Stage: tc.stage.Number(),
				Simple: &StageTrackerSimple{Stage: tc.column, Marker: simpleMarkerBlocked, Blocked: true, Fact: simpleFactBlocked, Why: why},
			}}}
			stageTrackerVerdictPass(s, resp)
			row := resp.Items[0].Simple
			if row.Verdict == nil || row.Verdict.Next.WaitFor != "blocker" || row.Verdict.Next.Reason != why {
				t.Fatalf("verdict = %+v, want a wait for the blocker: %s", row.Verdict, why)
			}
			if row.Stage != tc.column || row.Marker != simpleMarkerBlocked || !row.Blocked || row.Fact != simpleFactBlocked || row.Why != why || row.NeedsDecision {
				t.Fatalf("row = %+v, want %s · blocked with its reason and no ask", *row, tc.column)
			}
		})
	}
}
