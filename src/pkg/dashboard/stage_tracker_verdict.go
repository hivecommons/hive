package dashboard

import (
	"slices"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/workflowmodel/hivedefault"
)

// The board and the decision endpoint read the one verdict
// (hivecommons/hive#28657). stageengine.Evaluate(bundle, facts, cap) answers,
// for one item, the stage, the ask and its buttons, the hold, readiness, the
// next action and the row's words; this file states a finished row's facts to
// it — the same discipline stageTrackerAskFacts keeps for the one rule: it
// reads what the build already settled and concludes nothing itself — and
// sets the row from its answer. The verdict is carried on the row
// (StageTrackerSimple.Verdict), so the decision endpoint reads the same one
// answer the page renders (api_repo_item_decide_delegated_one_rule.go).
//
// decisions.board_verdict picks the answer: `legacy` (the default) keeps what
// the row pipeline works out today and computes no verdict; `evaluate` is the
// new answer, and the setting is the roll back. The old answer's code stays
// until the new one has run on the owner's hive.
//
// The soak of 2027-01-01 set the line the verdict owns on the board: a row it
// does not ask about and does not hold keeps the presentation the row
// pipeline settled (the review track's progress above all — its perspective
// counts, its reviewing and passed states, its merge-admission captions),
// because that presentation is the row's own telemetry, read from the
// activities, and the issue is plain that nothing else may move. The verdict
// still rides on the row for the decision endpoint and answers readiness.
//
// The second soak of that day set three more lines. A row that speaks for
// its pull request — an issue's row carrying the pull request's ask and
// track — is that pull request's presentation on the issue's row and stands
// as built: the verdict for the issue would re-answer it from the issue's
// own facts and collapse the ask the row is showing. A row the verdict asks
// keeps the column the row pipeline's ask grammar settled (triage asks at
// Open, a held CI run at CI) and carries neither a park nor an answer the
// pipeline left on it: a pill beside a blocked marker or a stale answer asks
// two things at once. And a wait the hive itself chose — a freeze window, a
// shared CI incident — is motion with its reason, never a blocked marker:
// the deriver and the deferral lanes render both as waits in their own
// words, and the verdict does not collapse them either.

// StageTrackerVerdict is the one verdict of a row, as the page and the
// decision endpoint read it. Its words are the evaluator's forge-neutral
// ones; the row's own display words add the repository's forge noun.
type StageTrackerVerdict struct {
	// Stage is the verdict's stage as "NNN-slug"; AbstainReason says why
	// the evaluator answered nothing for the item.
	Stage         string                   `json:"stage"`
	AbstainReason string                   `json:"abstain_reason,omitempty"`
	Ask           *StageTrackerVerdictAsk  `json:"ask,omitempty"`
	Hold          *StageTrackerVerdictHold `json:"hold,omitempty"`
	Ready         bool                     `json:"ready,omitempty"`
	Next          StageTrackerVerdictNext  `json:"next"`
	Row           StageTrackerVerdictRow   `json:"row"`
}

// abstained reports a verdict in which the evaluator answered nothing for the
// item (stageTrackerVerdictWire blanks its stage): the row keeps the legacy
// answer, and so do the page and the decision endpoint.
func (v *StageTrackerVerdict) abstained() bool { return v == nil || v.Stage == "" }

// StageTrackerVerdictAsk is the person the verdict asks, and its buttons.
type StageTrackerVerdictAsk struct {
	Kind        string   `json:"kind"`
	Who         string   `json:"who"`
	Question    string   `json:"question"`
	Buttons     []string `json:"buttons,omitempty"`
	RunApproval bool     `json:"run_approval,omitempty"`
	Temporary   bool     `json:"temporary,omitempty"`
	MergeKind   string   `json:"merge_kind,omitempty"`
}

// StageTrackerVerdictHold is what holds the item, and why.
type StageTrackerVerdictHold struct {
	By     string `json:"by"`
	Reason string `json:"reason"`
	Label  string `json:"label,omitempty"`
}

// StageTrackerVerdictNext is the verdict's next action for the item.
type StageTrackerVerdictNext struct {
	Kind    string `json:"kind"`
	Worker  string `json:"worker,omitempty"`
	WaitFor string `json:"wait_for,omitempty"`
	Reason  string `json:"reason"`
}

// StageTrackerVerdictRow is the verdict's forge-neutral row words.
type StageTrackerVerdictRow struct {
	Stage string `json:"stage"`
	Fact  string `json:"fact"`
	Why   string `json:"why"`
}

// stageTrackerVerdictWire is the verdict as the row carries it.
func stageTrackerVerdictWire(v stageengine.Verdict) *StageTrackerVerdict {
	out := &StageTrackerVerdict{
		Stage:         v.Stage.Stage.String(),
		AbstainReason: v.Stage.AbstainReason,
		Ready:         v.Ready,
	}
	if v.Stage.Abstain {
		out.Stage = ""
	}
	if v.Ask != nil {
		out.Ask = &StageTrackerVerdictAsk{
			Kind: string(v.Ask.Kind), Who: v.Ask.Who, Question: v.Ask.Question,
			Buttons: append([]string{}, v.Ask.Buttons...), RunApproval: v.Ask.RunApproval,
			Temporary: v.Ask.Temporary, MergeKind: string(v.Ask.MergeKind),
		}
	}
	if v.Hold != nil {
		out.Hold = &StageTrackerVerdictHold{By: v.Hold.By, Reason: v.Hold.Reason, Label: v.Hold.Label}
	}
	out.Next = StageTrackerVerdictNext{
		Kind: string(v.Next.Kind), Worker: v.Next.Worker, WaitFor: v.Next.WaitFor, Reason: v.Next.Reason,
	}
	out.Row = StageTrackerVerdictRow{Stage: v.Row.Stage, Fact: v.Row.Fact, Why: v.Row.Why}
	return out
}

// stageTrackerVerdictPass runs after the one rule settled which rows ask: it
// states each finished row's facts to the one evaluator and, while
// decisions.board_verdict picks the new answer, sets the row's ask, buttons,
// hold, readiness and words from the verdict. With both settings legacy
// nothing is computed and no row changes, so the payload is byte-identical
// to the one the row pipeline built; with only decisions.worker_verdict set
// the verdict is computed for the lanes (#28659) and the row is still left
// as built.
func stageTrackerVerdictPass(s *Server, resp *StageTrackerResponse) {
	board := boardVerdictMode(s) == config.BoardVerdictEvaluate
	// The worker lanes read the same verdict (#28659); the row is left as
	// built unless the board reads it too.
	lanes := workerVerdictMode(s) != config.WorkerVerdictLegacy
	if !board && !lanes {
		return
	}
	cfg := trackerConfig(s)
	if cfg == nil {
		return
	}
	defaultProfile := hivedefault.Profile()
	byRepo := map[string]*workflowmodel.Profile{}
	for i := range resp.Items {
		it := &resp.Items[i]
		if it.Simple == nil || it.Simple.Checking || it.Simple.Unread || it.fromSavedBoard {
			// A row whose facts are past their limit, or that this process
			// has not read, offers nothing to press and is not re-answered
			// by facts that may be out of date.
			continue
		}
		if it.Kind != "pr" && it.Simple.PR != 0 && !it.Simple.Own {
			// A row that speaks for its pull request (stageTrackerRidePR,
			// hivecommons/hive#27991: "the issue's row is the one people
			// see") carries the pull request's ask and track on the issue's
			// row. The verdict for the issue would re-answer that row from
			// the issue's own facts — a covered-by-pr wait — and collapse
			// the ask the row is showing, so the row stands as built, the
			// way a row the verdict does not ask about does. The pull
			// request's own row, elsewhere in this response, carries its
			// verdict for the endpoint.
			continue
		}
		profile, cached := byRepo[it.Repo]
		if !cached {
			profile = s.workflowProfileForRepo(it.Repo)
			if profile == nil {
				// Every repository follows a model: one it is bound to, or
				// the hive-default the unbound repository follows.
				profile = defaultProfile
			}
			byRepo[it.Repo] = profile
		}
		facts, vcap := stageTrackerVerdictFacts(*it, cfg)
		verdict := stageengine.Evaluate(profile, facts, vcap)
		if lanes {
			offer := stageengine.WorkerOfferOf(profile, facts.Kind, verdict)
			it.workerOffer = &offer
		}
		if !board {
			continue
		}
		it.Simple.Verdict = stageTrackerVerdictWire(verdict)
		noun := forge.Kind(cfg.ForgeKindForRepo(it.Repo)).ChangeRequestNoun()
		stageTrackerRowFromVerdict(it, verdict, vcap, noun)
	}
}

// trackerConfig is the server's configuration, nil when there is none.
func trackerConfig(s *Server) *config.Config {
	if s == nil || s.deps == nil {
		return nil
	}
	return s.deps.Config
}

// boardVerdictMode is the effective decisions.board_verdict.
func boardVerdictMode(s *Server) string {
	if cfg := trackerConfig(s); cfg != nil {
		return cfg.Decisions.BoardVerdictMode()
	}
	return config.BoardVerdictLegacy
}

// stageTrackerRowFromVerdict sets a row's ask, buttons, hold, readiness and
// words from the verdict. The words are the verdict's forge-neutral ones with
// the repository's forge noun in place of "change request", so the browser
// renders them and works nothing out. Everything else the row carries — the
// actor, the wait, the claim, the checks count — stays as the build settled
// it; the verdict owns the six answers it owns. A held row keeps its column:
// the verdict's hold marker and reason carry it, and a hold is not a move.
//
// A row the verdict does not ask about and does not hold keeps the whole
// presentation the row pipeline settled (hivecommons/hive#28657's soak): the
// review track's progress — the perspective counts, the reviewing and passed
// states, the merge-admission captions — is the row's own telemetry, read
// from the activities, and the issue is plain that nothing else may move.
// The verdict still rides on the row (Simple.Verdict) for the decision
// endpoint, which reads it directly, and readiness is its answer
// (Simple.Ready).
//
// A row the verdict asks keeps the column the pipeline's ask grammar settled
// when the pipeline asked too, and carries neither a park nor an answer the
// pipeline left on it: the ask is the one thing the row then says.
func stageTrackerRowFromVerdict(it *StageTrackerItem, v stageengine.Verdict, vcap stageengine.Cap, noun string) {
	row := it.Simple
	if v.Stage.Abstain {
		// The evaluator answered nothing for the item: the row keeps what
		// the pipeline worked out rather than say an unknown thing. The
		// verdict rides along for the endpoint, which reads abstain as no
		// answer and changes nothing either.
		return
	}
	// Whether the row the pipeline built asks, captured before the verdict
	// states its own answer: a row nobody asks about keeps its presentation,
	// and a row the pipeline asked but the verdict does not is a
	// disagreement the owner settled, where the verdict's words replace the
	// ask.
	asked := row.NeedsDecision || row.Approve != ""
	approve, sendBack, security := row.Approve, row.SendBack, row.Security
	row.NeedsDecision = v.Ask != nil
	row.Approve, row.SendBack, row.Security = "", false, false
	row.Ready = v.Ready
	if v.Ask != nil {
		row.Approve = verdictApproveAction(v.Ask)
		if v.Ask.Kind == askpolicy.AskPRSecurity {
			row.Security = true
		}
		question := v.Ask.Question
		if v.Hold != nil && v.Hold.By == "cap" && vcap.Level < 6 {
			// The owner settled that a row the ACMM cap changed says so
			// (#28678): the row names the level in force for the
			// repository, where the verdict's own words stay generic (the
			// row goldens pin them).
			question = askpolicy.ReasonPersonMergesAtLevel(vcap.Level)
		}
		// The verdict's ask replaces whatever the pipeline parked or
		// answered on the row: a pill beside a blocked or hold marker, or
		// beside an answer's words and actions, asks two things at once,
		// and the row's own grammar never draws them together.
		row.Marker, row.Blocked = "", false
		row.Answer, row.Actions, row.WaitsFor = "", nil, ""
		row.Why, row.WhyFull = forgeNounWords(question, noun), ""
		if !asked {
			// A row only the verdict asks takes the verdict's column. A row
			// the pipeline asked keeps the column its own ask grammar
			// settled (triage asks at Open, a held CI run at CI), so the
			// board renders the same column in both modes.
			row.Stage = simpleStageFor(v.Stage.Stage.Number(), it.Kind == "pr")
		}
		row.Surface = verdictSurface(v.Ask, it.Kind == "pr")
		row.Outcome = &StageTrackerOutcome{State: string(askpolicy.StateAsks), Ask: string(v.Ask.Kind), Line: question}
		return
	}
	switch {
	case v.Hold != nil && v.Hold.By == "person":
		if row.Marker == "" {
			row.Marker = simpleMarkerHold
		}
		row.Why, row.WhyFull = forgeNounWords(v.Hold.Reason, noun), ""
		row.Outcome = &StageTrackerOutcome{State: string(askpolicy.StateHeld), Line: forgeNounWords(v.Hold.Reason, noun)}
	case v.Hold != nil && v.Hold.By == "blocked":
		row.Marker, row.Blocked = simpleMarkerBlocked, true
		row.Fact = v.Row.Fact
		row.Why, row.WhyFull = forgeNounWords(v.Hold.Reason, noun), ""
		row.Outcome = &StageTrackerOutcome{State: string(askpolicy.StateOutsideWait), Line: forgeNounWords(v.Hold.Reason, noun)}
	default:
		if !asked {
			// The row pipeline settled this row's presentation and the
			// verdict has no ask and no hold for it: the row stands as
			// built, so the board renders the same answer in both modes.
			row.Approve, row.SendBack, row.Security = approve, sendBack, security
			return
		}
		// The pipeline asked and the verdict does not: one of the
		// disagreements the owner settled before the wiring, so the
		// verdict's answer words replace the ask. A wait the row's own
		// progress owes (its checks, its mergeability, its soak, its turn in
		// the merge queue) is motion, not a block: the one rule's line
		// between moving and waiting-outside, so the row does not render
		// "blocked" while it is merely moving along.
		row.Marker = ""
		row.Blocked = verdictWaitIsOutside(v)
		row.Surface = verdictSurface(nil, it.Kind == "pr")
		row.Answer, row.Actions = forgeNounWords(v.Next.Reason, noun), nil
		row.Why, row.WhyFull = forgeNounWords(v.Row.Why, noun), ""
		row.Fact = forgeNounWords(v.Row.Fact, noun)
		row.Stage = simpleStageFor(v.Stage.Stage.Number(), it.Kind == "pr")
		row.Outcome = &StageTrackerOutcome{State: string(verdictOutcomeState(v)), Line: forgeNounWords(v.Next.Reason, noun)}
	}
}

// verdictOutcomeState is the one rule's vocabulary for the verdict's next
// action, so a row the verdict re-answered carries an outcome that agrees
// with it.
func verdictOutcomeState(v stageengine.Verdict) askpolicy.State {
	switch stageengine.ActionKind(v.Next.Kind) {
	case stageengine.ActionStuck:
		return askpolicy.StateStuck
	case stageengine.ActionWait:
		if v.Next.WaitFor == "person" || v.Next.WaitFor == "unhold" {
			return askpolicy.StateOwnerWait
		}
		if verdictWaitIsOutside(v) {
			return askpolicy.StateOutsideWait
		}
		return askpolicy.StateMoving
	case stageengine.ActionDone:
		return askpolicy.StateDone
	}
	return askpolicy.StateMoving
}

// verdictWaitIsOutside reports a verdict wait on something outside the item's
// own progress, in the one rule's sense of waiting-outside (a named blocker,
// a red base): a wait for the item's own checks, mergeability, soak or turn
// in the merge queue is motion, and so is a wait the hive itself chose — a
// freeze window (the deriver pins the stage and waits; the row keeps its
// words) or a shared CI incident (the deferral lane renders "Waiting on
// shared CI" as a wait, never a park). A row the verdict re-answers renders
// all of those as moving with their reason, never as blocked.
func verdictWaitIsOutside(v stageengine.Verdict) bool {
	if stageengine.ActionKind(v.Next.Kind) != stageengine.ActionWait || v.Next.WaitFor == "" {
		return false
	}
	switch v.Next.WaitFor {
	case "blocker", "base-ci":
		return true
	}
	return false
}

// verdictApproveAction is the row's lead action for a verdict ask: the same
// action ids the decision endpoint answers.
func verdictApproveAction(ask *stageengine.EvalAsk) string {
	switch {
	case ask.RunApproval:
		return decisionActionAllowCI
	case ask.Kind == askpolicy.AskIssueTriage:
		return decisionActionAcceptTriage
	}
	return decisionActionApprove
}

// forgeNounWords puts the forge's own noun where the verdict's forge-neutral
// words say "change request" (#28657's forge neutrality: the evaluator's
// words never name a forge; the page adds the forge's own noun).
func forgeNounWords(words, noun string) string {
	if words == "" || noun == "" || noun == forge.NeutralChangeRequestNoun {
		return words
	}
	return strings.ReplaceAll(words, forge.NeutralChangeRequestNoun, noun)
}

// verdictSurface maps the verdict's word buttons onto the row's action set:
// the same five verbs the page draws for the one rule's asks, in the
// verdict's order. An ask with no buttons keeps the two-button set.
func verdictSurface(ask *stageengine.EvalAsk, pr bool) *askpolicy.RowActionSet {
	kind := askpolicy.KindIssue
	if pr {
		kind = askpolicy.KindPR
	}
	if ask == nil || len(ask.Buttons) == 0 {
		surface := askpolicy.RowActions(kind, ask != nil)
		return &surface
	}
	surface := askpolicy.RowActions(kind, false)
	for _, button := range ask.Buttons {
		if action, ok := verdictButtonAction(button); ok {
			surface.Buttons = append(surface.Buttons, action)
		}
	}
	return &surface
}

// verdictButtonAction is one of the verdict's word buttons as a row action:
// the verb is the one the page runs for that word, and the label is the
// verdict's own word — the buttons come from Evaluate. A word the page has
// no verb for is dropped: the menu keeps the five verbs, so nothing is
// offered the decision endpoint would not answer.
func verdictButtonAction(button string) (askpolicy.RowAction, bool) {
	word := strings.TrimSpace(button)
	switch strings.ToLower(word) {
	case "approve", "accept triage", "merge", "allow ci":
		return askpolicy.RowAction{Verb: askpolicy.VerbApprove, Label: word}, true
	case "hold":
		return askpolicy.RowAction{Verb: askpolicy.VerbHold, Label: word}, true
	case "close":
		return askpolicy.RowAction{Verb: askpolicy.VerbClose, Label: word}, true
	case "let hive decide":
		return askpolicy.RowAction{Verb: askpolicy.VerbDelegate, Label: word}, true
	case "request changes":
		return askpolicy.RowAction{Verb: askpolicy.VerbSendBack, Label: word}, true
	}
	return askpolicy.RowAction{}, false
}

// stageTrackerVerdictFacts states a finished row's facts to the evaluator.
// It reads what the build already settled — the resolved row, the activities
// on the head, the merge blocker, the lane reason, the labels — and
// concludes nothing itself. A fact the row does not know stays unknown
// (TriState unknown, ChecksState unknown): the evaluator never counts
// unknown as passed, approved or mergeable.
func stageTrackerVerdictFacts(it StageTrackerItem, cfg *config.Config) (stageengine.EvalFacts, stageengine.Cap) {
	f := stageengine.EvalFacts{
		Kind:   stagelabels.IssueItem,
		Open:   it.Stage < stageTrackerHumanGateTerminal && !slices.Contains(it.Modifiers, "merged"),
		Merged: slices.Contains(it.Modifiers, "merged"),
		Draft:  slices.Contains(it.Modifiers, modDraft),
		Labels: append([]string{}, it.Labels...),
		Origin: it.Origin,
	}
	if it.Kind == "pr" {
		f.Kind = stagelabels.PRItem
	}
	f.HeldByPerson = stageTrackerHeldAside(it)
	if it.Hold != nil && it.Hold.Reason != "" {
		f.HoldReason = "held: " + it.Hold.Reason
	}
	// The engine's discipline: NeedsHuman and DecisionRequested are the
	// needs-decision park, never the triage question, which the issue facts
	// carry on their own so the triage verdict is reached before any other.
	triage := it.Kind != "pr" && (it.triageWaiting || it.WaitKind == waitKindTriage)
	if it.DecisionNeeded != nil && !triage {
		f.DecisionRequested = true
		f.DecisionQuestion = it.DecisionNeeded.Question
		f.NeedsHumanReason = it.DecisionNeeded.Blocker
		if it.Simple != nil && it.Simple.Fact == simpleFactOwnerChooses {
			f.OptionsCount = optionsWhenOffered
		}
		if it.workerFinding == "" && strings.Contains(strings.ToLower(it.DecisionNeeded.Question+" "+it.DecisionNeeded.Blocker+" "+it.DecisionNeeded.Detail), "recommend") {
			f.HasRecommendation = true
		}
	}
	f.NeedsHuman = it.NeedsHuman && !triage && !it.ownerWillDo && it.DecisionNeeded == nil
	if f.NeedsHuman && f.NeedsHumanReason == "" && it.NeedsHumanWhy != nil {
		f.NeedsHumanReason = it.NeedsHumanWhy.Reason
	}

	vcap := stageTrackerVerdictCap(it, cfg)

	if it.Kind != "pr" {
		// Read the resolved park so the evaluator keeps the issue's wait and
		// its display column, including waits with no raw blocked label.
		if row := it.Simple; row != nil && row.Marker == simpleMarkerBlocked {
			f.Blocked, f.BlockedReason = true, row.Why
		}
		f.Issue = stageTrackerVerdictIssueFacts(it)
		return f, vcap
	}
	f.PR = stageTrackerVerdictPRFacts(it)
	f.SentinelFlag = stageTrackerSentinelHeld(it) || it.SentinelAlert
	return f, vcap
}

// stageTrackerVerdictIssueFacts states an issue row's facts.
func stageTrackerVerdictIssueFacts(it StageTrackerItem) *stageengine.EvalIssueFacts {
	row := it.Simple
	iss := &stageengine.EvalIssueFacts{}
	labels := labelSet(it.Labels)
	switch {
	case it.Advisory != nil:
		iss.Bucket = stageengine.BucketHiveAdvisory
	case it.triageWaiting || it.WaitKind == waitKindTriage:
		iss.Bucket = stageengine.BucketReporterTriage
		iss.TriagePending = true
	case it.Stage == stagelabels.Claimed.Number():
		iss.Bucket = stageengine.BucketClaimed
		iss.Claimed = true
	case it.Stage == stagelabels.PRInProgress.Number():
		iss.Bucket = stageengine.BucketInProgress
		iss.Claimed, iss.PRStarted = true, true
	case it.WaitingOnPR || it.Mirrored || (row != nil && row.PR != 0):
		iss.Bucket = stageengine.BucketCoveredByPR
		iss.CoveredByPR = true
		iss.PRStarted = true
	default:
		iss.Bucket = stageengine.BucketActionable
	}
	if n := stageengine.ReasonCoveringPR(it.Reason); n > 0 {
		iss.CoveringPRNumber = n
		if stage := coveringPRStageOfReason(it.Reason); stage != stagelabels.None {
			iss.CoveringPRStage = stage
		}
	}
	if stageengine.ReasonIsPartialCover(it.Reason) {
		iss.CoveringPRPartial = true
	}
	iss.LikelyDone = it.likelyDone
	iss.StandingDirection = stageengine.ReasonIsOwnerDirection(it.Reason)
	iss.OpenChildren = stageengine.ReasonOpenChildren(it.Reason)
	iss.ApprovedDirection = labels[ghpkg.HumanAckLabel]
	iss.PossiblyExists = it.Stage == stagelabels.PossiblyExisting.Number()
	if reason := stageengine.ReasonDiscussionLabel(it.Reason); reason != "" {
		iss.DiscussionLabel = reason
	}
	if blocker := strings.TrimSpace(it.BlockedOwnerReason); blocker != "" {
		iss.Blocker, iss.BlockerShort = blocker, blocker
	}
	return iss
}

// coveringPRStageOfReason reads the "(PR at NNN-slug)" a covered issue's
// reason carries, as the stage the covering pull request stands at.
func coveringPRStageOfReason(reason string) stagelabels.Stage {
	rest, ok := strings.CutPrefix(strings.TrimSpace(reason), "open PR #")
	if !ok {
		return stagelabels.None
	}
	if _, after, ok := strings.Cut(rest, "(PR at "); ok {
		digits, _, _ := strings.Cut(after, "-")
		if n, err := strconv.Atoi(strings.TrimSpace(digits)); err == nil {
			return stageByNumber(n)
		}
	}
	return stagelabels.None
}

// stageTrackerVerdictPRFacts states a pull request row's facts.
func stageTrackerVerdictPRFacts(it StageTrackerItem) *stageengine.EvalPRFacts {
	row := it.Simple
	pr := &stageengine.EvalPRFacts{}
	review := StageTrackerActivity{}
	if stageTrackerHumanGateOnHead(it.ReviewActivity, it.Head) {
		review = *it.ReviewActivity
	}
	var ci *StageTrackerActivity
	if stageTrackerHumanGateOnHead(it.CIActivity, it.Head) {
		ci = it.CIActivity
	}
	switch {
	case ci != nil && stageTrackerActivityRed(*ci):
		pr.Checks = stageengine.ChecksFailed
	case stageTrackerCIKnownGreen(ci):
		pr.Checks = stageengine.ChecksPassed
	case stageTrackerCIGateState(ci) == gateCIRunning:
		pr.Checks = stageengine.ChecksPending
	case stageTrackerListingRed(it):
		pr.Checks = stageengine.ChecksFailed
	case row == nil:
		pr.Checks = stageengine.ChecksUnknown
	case row.Fact == simpleFactRed || row.stuckOn == simpleFactRed || strings.HasPrefix(row.Fact, simpleFactRed+","):
		pr.Checks = stageengine.ChecksFailed
	case row.Stage == simpleStageCI:
		pr.Checks = stageengine.ChecksPending
	}
	pr.Conflicting = triOfConflicting(it)
	pr.ChangesRequested = review.State == reviewStateChangesRequested && !it.RequestedChanges.Settled()
	pr.HumanChangesRequested = pr.ChangesRequested && review.State == reviewStateChangesRequested
	pr.PushedSinceChangeRequest = it.RequestedChanges.Settled()
	switch {
	case review.State == reviewStateApproved:
		pr.Approved = stageengine.TriYes
	case review.State == reviewStateChangesRequested:
		pr.Approved = stageengine.TriNo
	case review.State == reviewStateHumanDecision && it.reviewAnswered:
		pr.Approved = stageengine.TriYes
	}
	pr.HumanApproved = stageTrackerOwnerApproved(it)
	if held := stageTrackerHeldCI(it); held != nil {
		pr.WorkflowRunNeedsApproval, pr.WorkflowRunIsPersons = held.Asks, held.Asks
	}
	pr.BaseBranchRed = it.baseRedWait != ""
	pr.MergeKind = it.laneMergeKind
	pr.MergeQueued = it.Stage == stagelabels.MergeQueue.Number()
	pr.SoakRemaining = it.Stage == stagelabels.PreMergeSoak.Number()
	pr.AdoptionLive = it.Stage == stagelabels.AdoptedByHive.Number()
	pr.FixExhausted = it.hiveFixStalled != ""
	if pr.Conflicting != stageengine.TriYes && it.MergeBlocker == nil && pr.Checks == stageengine.ChecksPassed {
		pr.Conflicting = stageengine.TriNo
		pr.Mergeable = stageengine.TriYes
	}
	if reason := strings.TrimSpace(it.filedForHelpStuckReason); reason != "" {
		pr.FiledForHelpReason = reason
	}
	return pr
}

// triOfConflicting is the tri-state of a head's conflict with its base: yes
// when the row or the merge blocker names one, unknown when nothing does
// (the evaluator never counts unknown as mergeable, so an unanswered
// conflict reads mergeability-unknown, not clean).
func triOfConflicting(it StageTrackerItem) stageengine.TriState {
	blocker := ""
	if it.MergeBlocker != nil {
		blocker = it.MergeBlocker.Kind
	}
	if it.baseConflict || it.ConflictsWithBase || blocker == mergeBlockerConflict || slices.Contains(it.Modifiers, modNeedsRebase) ||
		(it.Simple != nil && (it.Simple.Fact == simpleFactConflicts || it.Simple.stuckOn == simpleFactConflicts)) {
		return stageengine.TriYes
	}
	return stageengine.TriUnknown
}

// stageTrackerVerdictCap is the ACMM and opener cap the verdict reads: the
// level in force for the repository, who opened the item, and the
// repository's own auto-merge switch.
func stageTrackerVerdictCap(it StageTrackerItem, cfg *config.Config) stageengine.Cap {
	opener := stageengine.Opener{Trusted: it.authorTrusted || it.laneTakesAuthor}
	switch {
	case it.hiveAuthored:
		opener.Class, opener.Trusted = stageengine.OpenerHive, true
		opener.Agent = it.attrAgent
	case strings.EqualFold(it.AuthorKind, "human"):
		opener.Class = stageengine.OpenerPerson
	case strings.EqualFold(it.AuthorKind, "clanker"):
		opener.Class = stageengine.OpenerContributor
	default:
		opener.Class = stageengine.OpenerUnknown
	}
	cap := stageengine.CapForRepo(cfg.ACMMLevelOrZero(), repoACMMOverride(cfg, it.Repo), opener)
	cap.RepoAutoMergeKnown, cap.RepoAutoMerge = true, cfg.RepoAutoMergeEnabled(it.Repo)
	return cap
}

// repoACMMOverride is the repository's own ACMM level override, nil when it
// has none.
func repoACMMOverride(cfg *config.Config, repo string) *int {
	if cfg == nil {
		return nil
	}
	if policy, ok := cfg.RepoPolicyFor(repo); ok && policy.ACMMLevel != nil {
		return policy.ACMMLevel
	}
	return nil
}
