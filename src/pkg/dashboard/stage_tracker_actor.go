package dashboard

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// StageTrackerActor is who (or what) holds the next move on a tracker row,
// derived server-side so the SPA draws the actor icon from Kind alone and
// never guesses from a login string (hivecommons/hive: docs#500 drew
// "Fixing" with no icon because its github-actions[bot] author matched
// none of the heuristics).
//
// Kind is one of StageActorHive (a hive lane or agent: honeycomb),
// StageActorClanker (a registered contributor agent: robot),
// StageActorHuman (a person: the same glyph as "Needs human decision"),
// StageActorBot (a non-hive GitHub bot such as github-actions[bot] or
// dependabot: cog) or StageActorNone (nobody is working on it right now —
// the SPA leads its tooltip with STAGE_TRACKER_NOBODY_LEAD, then Why). Login names the account or agent when
// known; Since is when the move became theirs (the stage entry time); Why
// is the plain-words reason, always set. HumanReason is set exactly when
// Kind is StageActorHuman: at most stageTrackerHumanReasonMax runes saying
// what the person is wanted for ("#15759 needs a decision", "workflow
// files"), which the SPA renders after the chevron word so the 👤 marker
// never ships without its why (hivecommons/hive#15773); Why stays the full
// question for the tooltip.
type StageTrackerActor struct {
	Kind        string     `json:"kind"`
	Login       string     `json:"login,omitempty"`
	Since       *time.Time `json:"since,omitempty"`
	Why         string     `json:"why"`
	HumanReason string     `json:"human_reason,omitempty"`
}

// stageTrackerHumanReasonMax caps HumanReason: it rides the chevron word.
const stageTrackerHumanReasonMax = 40

const (
	StageActorHive    = authorKindHive
	StageActorClanker = authorKindClanker
	StageActorHuman   = authorKindHuman
	StageActorBot     = "bot"
	StageActorNone    = "none"
)

// stageTrackerWorker is one busy agent on a current item, from the status
// payload the tracker already has (FrontendAgent.LastAction with Current
// set and Busy "working"); the SPA's stageTrackerWorkers reads the same
// fields.
type stageTrackerWorker struct {
	Agent  string
	Action string
	At     time.Time
}

// stageTrackerWorkersFromStatus keys the busy agents by
// lower-case owner/repo#number.
func stageTrackerWorkersFromStatus(status *StatusPayload) map[string]stageTrackerWorker {
	out := map[string]stageTrackerWorker{}
	if status == nil {
		return out
	}
	for _, a := range status.Agents {
		la := a.LastAction
		if la == nil || a.Busy != "working" || !la.Current || la.Repo == "" || la.Number <= 0 {
			continue
		}
		w := stageTrackerWorker{Agent: nonEmpty(a.Name, "an agent"), Action: la.Action}
		if t, err := time.Parse(time.RFC3339Nano, la.At); err == nil {
			w.At = t
		}
		out[strings.ToLower(la.Repo)+"#"+strconv.Itoa(la.Number)] = w
	}
	return out
}

// stageTrackerWorkerOn finds the agent on repo#number; a bare repo name in
// the audit ("hive") matches "hivecommons/hive" on its tail, as the SPA does.
func stageTrackerWorkerOn(workers map[string]stageTrackerWorker, repo string, number int) (stageTrackerWorker, bool) {
	if len(workers) == 0 || number <= 0 {
		return stageTrackerWorker{}, false
	}
	key := strings.ToLower(repo) + "#" + strconv.Itoa(number)
	if w, ok := workers[key]; ok {
		return w, true
	}
	suffix := "#" + strconv.Itoa(number)
	lr := strings.ToLower(repo)
	for k, w := range workers {
		if !strings.HasSuffix(k, suffix) {
			continue
		}
		wr := strings.TrimSuffix(k, suffix)
		if strings.HasSuffix(lr, "/"+wr) || strings.HasSuffix(wr, "/"+lr) {
			return w, true
		}
	}
	return stageTrackerWorker{}, false
}

// stageTrackerBotAuthor is true for a GitHub bot account the hive does not
// own: a "[bot]" login with no author kind resolved (the hive's own App
// PRs resolve to hive through AppAuthored / author/hive).
func stageTrackerBotAuthor(author, authorKind string) bool {
	return authorKind == "" && strings.HasSuffix(strings.ToLower(strings.TrimSpace(author)), botLoginSuffix)
}

// stageTrackerAuthorActorKind maps an item's author to an actor kind.
func stageTrackerAuthorActorKind(author, authorKind string) string {
	switch authorKind {
	case authorKindHive, authorKindClanker, authorKindHuman:
		return authorKind
	}
	if stageTrackerBotAuthor(author, authorKind) {
		return StageActorBot
	}
	return StageActorNone
}

// stageTrackerBotWhy says why nobody in the hive fixes a bot's PR.
func stageTrackerBotWhy(author string) string {
	return "bot-authored PR (@" + author + ") — " + stageTrackerBotWaitWords
}

// stageTrackerBotWaitWords is what a foreign bot's PR waits on, shared by
// the caption (stageTrackerBotWhy) and the 070 finisher reason
// (stageTrackerSetFinisher) so the two cannot drift.
const stageTrackerBotWaitWords = "the hive does not fix bot PRs; it waits for the bot's next run to replace it"

// stageTrackerBotOfferWords stands in their place on a bot's PR the simple
// workflow offers to workers.
const stageTrackerBotOfferWords = "on offer to a hive worker now; the bot's next run may still replace it"

// stageTrackerBotOnOffer makes the row of a bot's PR that is on offer say so in
// its caption, its finisher and its next mover, which were written before the
// lane was asked (hivecommons/hive#27632). `pr_wait` and `work.waiting_for` ask
// the lane themselves.
func stageTrackerBotOnOffer(it *StageTrackerItem) {
	say := func(text string) string {
		return strings.ReplaceAll(text, stageTrackerBotWaitWords, stageTrackerBotOfferWords)
	}
	it.Caption = say(it.Caption)
	if reason := say(it.FinisherReason); reason != it.FinisherReason {
		it.Finisher, it.FinisherReason = finisherHive, reason
	}
	if a := it.StageActor; a != nil && a.Kind == StageActorBot {
		it.StageActor = &StageTrackerActor{Kind: StageActorHive, Since: a.Since, Why: say(a.Why)}
	}
	if it.Actor == StageActorBot && it.Superseded == nil {
		// A replaced one keeps the bot: a person is not asked to close it
		// (stageTrackerSupersededAsks).
		it.Actor = prWaitOwnerHive
	}
}

// stageTrackerStageActor derives the row's actor from its finished fields.
// Issues at 030/040 and mirrored issues inherit their covering PR's actor
// in stageTrackerResolveActors once the PR rows are known; here they get
// the fallback for a PR not in the snapshot. A person's move carries its
// HumanReason.
func stageTrackerStageActor(it StageTrackerItem, workers map[string]stageTrackerWorker, now time.Time) *StageTrackerActor {
	a := stageTrackerStageActorOf(it, workers, now)
	if a.Kind == StageActorHuman {
		a.HumanReason = stageTrackerHumanReason(it, a)
	}
	return a
}

func stageTrackerStageActorOf(it StageTrackerItem, workers map[string]stageTrackerWorker, now time.Time) *StageTrackerActor {
	a := &StageTrackerActor{Since: it.StageSince}
	set := func(kind, login, why string) *StageTrackerActor {
		a.Kind, a.Login, a.Why = kind, login, why
		return a
	}
	mods := it.Modifiers
	if slices.Contains(mods, modHold) {
		return set(StageActorNone, "", "on hold — the owner paused it on purpose; nothing moves until the hold is lifted")
	}
	if it.Superseded != nil && it.Superseded.CloserPR > 0 && !stageTrackerBotAuthor(it.Author, it.AuthorKind) {
		return set(StageActorHuman, "", "superseded by #"+strconv.Itoa(it.Superseded.CloserPR)+" — a maintainer decides whether to close it")
	}
	stage := stageByNumber(it.Stage)
	if it.Kind == "issue" && it.Mirrored {
		return set(StageActorNone, "", "covered by PR #"+strconv.Itoa(it.LinkedPR)+", which is not in this snapshot")
	}
	switch stage {
	case stagelabels.None:
		switch {
		case slices.Contains(mods, modBlocked):
			return set(StageActorNone, "", stageTrackerBlockedWhy(it))
		case slices.Contains(mods, modDraft):
			k := stageTrackerAuthorActorKind(it.Author, it.AuthorKind)
			if k == StageActorNone {
				return set(k, it.Author, "draft — the author has not marked it ready for review")
			}
			return set(k, it.Author, "draft — waits for the author to mark it ready for review")
		}
		return set(StageActorNone, "", "not in any stage yet — the stage engine has not classified it")
	case stagelabels.Excluded:
		// 005 is open work that is not on the ladder: the reason names why
		// nobody in the hive moves it (held, blocked, a tracker, sidelined),
		// and the row never reads "out of the pipeline".
		if slices.Contains(mods, modBlocked) {
			return set(StageActorNone, "", stageTrackerBlockedWhy(it))
		}
		return set(StageActorNone, "", joinClause("open, not on the ladder", humanizeStageReason(it.Reason)))
	case stagelabels.Actionable:
		if it.OpenChildren > 0 {
			return set(StageActorNone, "", stageTrackerTrackingWhy(it.OpenChildren))
		}
		if it.issueChurnReason != "" {
			return set(StageActorHuman, "", it.issueChurnReason)
		}
		if reason := stageTrackerFiledForHelpStuckReason(it); reason != "" {
			return set(StageActorHuman, "", reason)
		}
		if it.FiledForHelp != "" {
			// The filer-only claim block (#17299): other agents may still
			// claim it, so the next move stays the hive's.
			return set(StageActorHive, "", stageTrackerFiledForHelpWaitWhy(it, now))
		}
		if it.Withheld != nil {
			return set(StageActorHive, "", "not on offer to workers: "+it.Withheld.Short)
		}
		return set(StageActorHive, "", "waiting for the scanner to pick it up")
	case stagelabels.TriageNeeded:
		return set(StageActorHuman, "", "no maintainer has triaged it yet")
	case stagelabels.PossiblyExisting:
		k := stageTrackerAuthorActorKind(it.Author, it.AuthorKind)
		if k == StageActorNone || k == StageActorBot {
			k = StageActorHuman
		}
		return set(k, it.Author, "prior art found — the author must confirm the gap or close it")
	case stagelabels.OpenForDiscussion:
		return set(StageActorHuman, "", "open for discussion — no agent work is queued; anyone may claim it")
	case stagelabels.Claimed:
		switch it.ClaimantKind {
		case authorKindHive, authorKindClanker, authorKindHuman:
			return set(it.ClaimantKind, "", "holds the live claim; work is about to start")
		}
		return set(StageActorNone, "", "claimed, but no live claim is in the worker ledger")
	case stagelabels.PRInProgress:
		return set(StageActorHive, "", "an agent has a PR under way; not yet opened")
	case stagelabels.CoveredByPR:
		return set(StageActorNone, "", "covered by PR #"+strconv.Itoa(it.LinkedPR)+", which is not in this snapshot")
	case stagelabels.ReviewPending:
		return set(StageActorHive, "", "review swarm — waiting for a verdict on the current head")
	case stagelabels.Reviewed:
		return set(StageActorHive, "", "approved; a required check is still pending")
	case stagelabels.Fixing, stagelabels.NeedsAuthor, stagelabels.ReturnedToContributor:
		// The author's push landed and CI / the re-review for it still
		// run: the ball is back with the hive, the person glyph goes
		// (hivecommons/hive#15784).
		if it.Push != nil && (it.Push.State == pushStatePushed || it.Push.State == pushStateChecking) {
			return set(StageActorHive, "", stageTrackerPushWhy(it.Push))
		}
		return stageTrackerAuthorStageActor(a, it, stage, workers, now)
	case stagelabels.AdoptedByHive:
		if w, ok := stageTrackerWorkerOn(workers, it.Repo, it.Number); ok {
			return set(StageActorHive, w.Agent, stageTrackerWorkerWhy(w, now))
		}
		return set(StageActorHive, "", "adopted — the hive carries it from here")
	case stagelabels.AwaitingMergeAdmission:
		return set(StageActorHive, "", "automerge lane — waiting to be admitted")
	case stagelabels.NeedsDecision, stagelabels.IssueNeedsDecision:
		if step, _ := stageTrackerUnauthorized(it.Reason); step != "" {
			return set(StageActorHuman, "", "the hive is not permitted to "+step+"; a person must")
		}
		// The why says what is owed, not only that it is (hivecommons/hive#15773):
		// the lane's reason in plain words, else the decision's own question.
		return set(StageActorHuman, "", joinClause("a human decision is owed", stageTrackerDecisionWhy(it)))
	case stagelabels.ReadyForHumanMerge:
		// The chevron and the popover already carry HumanMergeReasonText;
		// the next-move line says only who moves (hivecommons/hive#15394).
		return set(StageActorHuman, it.HumanApprover, "a maintainer merges it")
	case stagelabels.PreMergeSoak:
		return set(StageActorHive, "", "automerge lane — the pre-merge soak window is running")
	case stagelabels.MergeQueue:
		if nativeQueuedReason(it.Reason) {
			// GitHub's merge queue (it acts as a GitHub bot) merges it, not
			// the hive, whoever queued it.
			return set(StageActorBot, "", stageTrackerNativeQueuedWhy)
		}
		return set(StageActorHive, "", "in the merge queue — tide or the merge window takes it")
	}
	return set(StageActorNone, "", "no stage recorded yet")
}

// stageTrackerBlockedWhy is the nobody-moves wording of a blocked row,
// shared by the stageless and the excluded reading of the blocked modifier.
func stageTrackerBlockedWhy(it StageTrackerItem) string {
	why := "blocked"
	if it.BlockedOnPR != nil && it.BlockedOnPR.Number > 0 {
		why += " on PR #" + strconv.Itoa(it.BlockedOnPR.Number)
	} else if len(it.BlockedOn) > 0 {
		why += " on " + strings.Join(it.BlockedOn, ", ")
	} else if it.BlockedOutsideReason != "" {
		// An outside event is nobody's turn and no dependency that closes
		// (hivecommons/hive#26504).
		return why + " — an outside event; nobody's turn until it comes to pass"
	}
	return why + " — nothing moves until the dependency closes"
}

// stageTrackerHumanReason is the short "what for" of a person's move on
// it: the specific thing when the row knows it (the 090 merge-reason word,
// the 085 lane reason), else what the stage asks of a person. Never "".
func stageTrackerHumanReason(it StageTrackerItem, a *StageTrackerActor) string {
	if it.Superseded != nil && it.Superseded.CloserPR > 0 {
		return "superseded by #" + strconv.Itoa(it.Superseded.CloserPR)
	}
	stage := stageByNumber(it.Stage)
	switch stage {
	case stagelabels.Actionable:
		if stageTrackerFiledForHelpStuckReason(it) != "" {
			return stageTrackerClipReason(stageTrackerFiledForHelpHumanReason(it))
		}
		if it.issueChurnReason != "" {
			return "check if it is finished"
		}
	case stagelabels.NeedsDecision, stagelabels.IssueNeedsDecision:
		if step, _ := stageTrackerUnauthorized(it.Reason); step != "" {
			return stageTrackerClipReason("hive may not " + step)
		}
		if clause := stageTrackerDecisionWhy(it); clause != "" {
			return stageTrackerClipReason(clause)
		}
	case stagelabels.ReadyForHumanMerge:
		if w, _, ok := stageengineprstage.HumanMergeReasonWords(it.HumanMergeReason); ok {
			return w
		}
	case stagelabels.Fixing, stagelabels.NeedsAuthor, stagelabels.ReturnedToContributor:
		if stage == stagelabels.Fixing && stageTrackerHiveFixStalledReason(it) != "" {
			return stageTrackerHiveFixStalledAsk
		}
		if a != nil && a.Login != "" {
			if stage == stagelabels.Fixing {
				return stageTrackerClipReason("@" + a.Login + " must push a fix")
			}
			return stageTrackerClipReason("@" + a.Login + " must act")
		}
	}
	return stageTrackerHumanAsk(stage)
}

// stageTrackerHumanAsk is what a stage asks of a person, in a few words;
// an issue riding its PR prefixes the PR ("#15759 needs a decision").
func stageTrackerHumanAsk(stage stagelabels.Stage) string {
	switch stage {
	case stagelabels.NeedsDecision, stagelabels.IssueNeedsDecision:
		return "needs a decision"
	case stagelabels.ReadyForHumanMerge:
		return "needs a person to merge"
	case stagelabels.TriageNeeded:
		return "needs triage"
	case stagelabels.PossiblyExisting:
		return "author confirms the gap"
	case stagelabels.OpenForDiscussion:
		return "open for discussion"
	case stagelabels.Claimed:
		return "a person holds the claim"
	case stagelabels.Fixing, stagelabels.NeedsAuthor, stagelabels.ReturnedToContributor:
		return "waits on its author"
	case stagelabels.None:
		return "author marks it ready"
	}
	return "needs a person"
}

// stageTrackerClipReason trims s to stageTrackerHumanReasonMax runes on a
// word boundary, with an ellipsis when cut.
func stageTrackerClipReason(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= stageTrackerHumanReasonMax {
		return s
	}
	cut := string(r[:stageTrackerHumanReasonMax-1])
	if i := strings.LastIndex(cut, " "); i > 0 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:—-") + "…"
}

// stageTrackerDecisionWhy: the clause after "a human decision is owed" —
// the lane reason humanized ("workflow path"), else the asker's question.
func stageTrackerDecisionWhy(it StageTrackerItem) string {
	if len(it.ChangesAddressedBy) > 0 {
		return changesAddressedWord
	}
	if it.SentinelNotice && it.DecisionNeeded != nil && it.DecisionNeeded.AskedBy == decisionAskedByReviewer {
		if question := strings.TrimSpace(it.DecisionNeeded.Question); question != "" {
			return "reviewer question: " + question
		}
	}
	if clause := humanizeStageReason(it.Reason); clause != "" {
		return clause
	}
	if it.DecisionNeeded != nil {
		return strings.TrimSpace(it.DecisionNeeded.Question)
	}
	return ""
}

// stageTrackerAuthorStageActor: 070 / 071 / 072 park the PR on its
// author. A hive PR is the hive's (an agent on it is named; otherwise the
// hive re-kicks it), a clanker's is re-kicked by its contributor hive, a
// human must act, a foreign bot's PR is nobody's to fix (StageActorBot:
// icon of the bot, caption says it waits for the bot's next run), and an
// unknown author is StageActorNone.
func stageTrackerAuthorStageActor(a *StageTrackerActor, it StageTrackerItem, stage stagelabels.Stage, workers map[string]stageTrackerWorker, now time.Time) *StageTrackerActor {
	kind := stageTrackerAuthorActorKind(it.Author, it.AuthorKind)
	if it.Adoption != nil && it.Adoption.BlockedBy == stagelabels.AdoptBlockedAuthorPerson {
		kind = StageActorHuman
	}
	a.Kind, a.Login = kind, it.Author
	switch kind {
	case StageActorHive:
		if w, ok := stageTrackerWorkerOn(workers, it.Repo, it.Number); ok {
			a.Login, a.Why = w.Agent, stageTrackerWorkerWhy(w, now)
			return a
		}
		if reason := stageTrackerHiveFixStalledReason(it); reason != "" {
			// Stalled at 070 with no hive repair path open: the your-turn
			// decision put it on a person (ownership_hive_fix_stalled.go).
			a.Kind, a.Login, a.Why = StageActorHuman, "", reason
			return a
		}
		if reason := stageTrackerHiveFixDeferredReason(it); reason != "" {
			// Stalled at 070 with its red deferred to an open shared-CI
			// incident or to external CI: nobody re-kicks it until that
			// lifts (ownership_hive_fix_stalled.go).
			a.Kind, a.Login, a.Why = StageActorNone, "", reason
			return a
		}
		if stage == stagelabels.Fixing {
			a.Why = "hive PR — no agent is on it this moment; the hive re-kicks it on its next cycle"
		} else {
			a.Why = "hive PR — the hive re-kicks it on its next cycle"
		}
	case StageActorClanker:
		if it.Adoption != nil && it.Adoption.Text != "" {
			a.Why = it.Adoption.Text
		} else {
			a.Why = "contributor agent's PR — its hive re-kicks it; adopted by this hive if it goes quiet"
		}
	case StageActorHuman:
		if stage == stagelabels.Fixing {
			a.Why = "@" + it.Author + " must push a fix; the hive does not edit a person's PR"
		} else {
			a.Why = "@" + it.Author + " must act"
		}
	case StageActorBot:
		a.Why = stageTrackerBotWhy(it.Author)
	default:
		a.Login = ""
		a.Why = "author kind unknown — no author/<kind> label and no hive marker on the PR"
	}
	return a
}

func stageTrackerWorkerWhy(w stageTrackerWorker, now time.Time) string {
	why := w.Agent + " is on it"
	if word := stageTrackerWorkWord(w.Action); word != "" {
		why = w.Agent + " " + word
	}
	if !w.At.IsZero() && now.After(w.At) {
		why += " · " + stageTrackerShortAgoText(now.Sub(w.At)) + " ago"
	}
	return why
}

// stageTrackerWorkWord mirrors the SPA's STAGE_TRACKER_WORK_WORDS.
func stageTrackerWorkWord(action string) string {
	switch action {
	case "agent_pr_created":
		return "opened a pull request"
	case "agent_issue_created":
		return "opened an issue"
	case "agent_comment_created":
		return "commented"
	case "agent_issue_claimed":
		return "claimed it"
	case "agent_label_applied":
		return "changed labels"
	case "agent_review_requested":
		return "asked for review"
	case "agent_issue_closed", "pr_closed":
		return "closed it"
	case "agent_pr_reviewed":
		return "reviewed it"
	case "pr_merged":
		return "merged it"
	}
	return ""
}

func stageTrackerShortAgoText(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d/time.Second))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}
	return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
}

// stageTrackerBotFixingCaption is the honest caption for a foreign bot's
// PR the lane filed under 070-fixing: nobody is fixing it. Red or
// conflicting is named from the modifiers; a supersession names the PR
// that replaced it.
func stageTrackerBotFixingCaption(it StageTrackerItem) string {
	lead := "Red or changes requested"
	if slices.Contains(it.Modifiers, modNeedsRebase) {
		lead = "Conflicting with the base branch"
	}
	c := lead + "; " + stageTrackerBotWhy(it.Author)
	if it.Superseded != nil && it.Superseded.CloserPR > 0 {
		c += " (superseded by #" + strconv.Itoa(it.Superseded.CloserPR) + ")"
	}
	return c
}

// stageTrackerResolveActors runs after stageTrackerResolveLinkedPRs: an
// issue riding its covering PR (including stale intake narration replaced
// after link resolution) takes that PR's actor, and each nested sub-row
// carries its PR's actor so the SPA draws the same icon on both.
func stageTrackerResolveActors(items []StageTrackerItem) {
	prs := map[string]*StageTrackerItem{}
	for i := range items {
		if items[i].Kind == "pr" {
			prs[items[i].Repo+"#"+strconv.Itoa(items[i].Number)] = &items[i]
		}
	}
	for i := range items {
		it := &items[i]
		if it.Kind != "issue" {
			continue
		}
		for j := range it.LinkedPRs {
			if pr := prs[it.Repo+"#"+strconv.Itoa(it.LinkedPRs[j].Number)]; pr != nil && pr.StageActor != nil {
				cp := *pr.StageActor
				it.LinkedPRs[j].StageActor = &cp
			}
		}
		if it.StageActor == nil || slices.Contains(it.Modifiers, modHold) {
			continue
		}
		rides := it.Mirrored || it.Stage == trackerNumberPRInProgress || it.Stage == trackerNumberCoveredByPR || it.Actor == "its PR"
		if !rides || len(it.LinkedPRs) == 0 {
			continue
		}
		lead := it.LinkedPRs[0]
		for _, lp := range it.LinkedPRs {
			if lp.DrawnUnder == 0 || lp.DrawnUnder == it.Number {
				lead = lp
				break
			}
		}
		if lead.StageActor == nil && it.Actor == "its PR" && it.Stage == stagelabels.Actionable.Number() && prs[it.Repo+"#"+strconv.Itoa(lead.Number)] == nil {
			it.StageActor = &StageTrackerActor{Kind: StageActorNone, Since: it.StageSince, Why: "covered by PR #" + strconv.Itoa(lead.Number) + ", which is not in this snapshot"}
		}
		if lead.StageActor != nil {
			cp := *lead.StageActor
			// The issue's chevron names the PR the person is wanted on.
			if cp.Kind == StageActorHuman {
				ask := cp.HumanReason
				if pr := prs[it.Repo+"#"+strconv.Itoa(lead.Number)]; ask == "" && pr != nil {
					ask = stageTrackerHumanAsk(stageByNumber(pr.Stage))
				}
				if ask == "" {
					ask = "needs a person"
				}
				cp.HumanReason = stageTrackerClipReason("#" + strconv.Itoa(lead.Number) + " " + ask)
			}
			it.StageActor = &cp
			// A live holder took the covering PR's chevron face
			// (stageTrackerApplyLiveHolderIdentity) while the row still
			// needs the person that face named: the stash rides the copy
			// so the issue's human ask keeps its owner instead of
			// degrading to an ownerless one while the chevron names the
			// holder (hivecommons/hive#25986).
			if pr := prs[it.Repo+"#"+strconv.Itoa(lead.Number)]; pr != nil && pr.heldHumanActor != nil {
				stash := *pr.heldHumanActor
				it.heldHumanActor = &stash
			}
		}
	}
}
