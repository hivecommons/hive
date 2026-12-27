package dashboard

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/gfi"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A pull request parked on a decision is offered to nobody, with one exception:
// the mechanical job its head needs before any answer could let it merge, a
// conflict with its base or a red check. Neither answers the question, so the
// owner should not have to press a button to get it. For a red check the
// park stays: the label and the question are left alone, nothing is
// approved, and the row asks again once the head is green and up to date.
// For a conflict the label moves to the fixing stage, where the row is
// offered its rebase like any fixing pull request, because the rebase is
// owed whatever the person decides (hivecommons/hive#26482).

// The mechanical jobs (authorOwnedLaneVerdict.parkedFix, StageTrackerItem.ParkedFix).
const (
	parkedFixRebase = "rebase"
	parkedFixCI     = "ci"
)

// rebaseOnlyAsk and ciOnlyAsk are the whole job, put before the title because
// every worker, farm or relay, is shown the title.
const (
	rebaseOnlyAsk = "Rebase only: merge the base in and resolve conflicts, change nothing else"
	ciOnlyAsk     = "CI only: make the failing checks green, change nothing else"
)

// parkedFixKeptUnnamed stands in for a park that recorded no question.
const parkedFixKeptUnnamed = "a person must decide (needs-human)"

// parkedFixDefeatedReasons are the park reasons that say the job already
// defeated the fixer or is nobody's to fix: offering it again would only spend
// turns, so the row keeps asking. Any of them keeps back both jobs.
var parkedFixDefeatedReasons = []string{
	stagelabels.LaneReasonRebaseFailedTwice,
	stagelabels.LaneReasonFixerExhaustedPrefix,
	stagelabels.LaneReasonHiveSupersederHardStopPrefix,
	stagelabels.LaneReasonForkGuardPrefix,
}

// parkedFixAsk is the job's one sentence.
func parkedFixAsk(kind string) string {
	if kind == parkedFixCI {
		return ciOnlyAsk
	}
	return rebaseOnlyAsk
}

// parkedFixTitle is the title a worker is given for such a pull request.
func parkedFixTitle(kind, title string) string {
	return strings.TrimSpace(parkedFixAsk(kind) + ". " + title)
}

// simpleParked reports a pull request that waits on a person's decision.
func simpleParked(it StageTrackerItem) bool {
	return it.Stage == stagelabels.NeedsDecision.Number() || slices.Contains(it.Modifiers, modNeedsHuman) || slices.Contains(it.Modifiers, modNeedsDecision)
}

// simpleParkedFixEnabled resolves hub.simple_parked_fix.
func (s *Server) simpleParkedFixEnabled() bool {
	return s != nil && s.deps != nil && s.deps.Config != nil && s.deps.Config.Hub.SimpleParkedFixEnabled()
}

// simpleParkedFix names the one mechanical job a parked pull request is offered
// for, or "". It is the hive's own or its owner's, and not parked because that
// job already defeated the fixer. A conflict comes first: checks on a branch
// that cannot merge say little. A merge train rebases its own members, and an
// adopted pull request has its own fixer. The red-check job is
// hub.simple_parked_fix, and is never offered on a park that is a person's
// alone (parkedPersonOnly); the conflict is offered either way, as before.
func (s *Server) simpleParkedFix(it StageTrackerItem) string {
	if !simpleParked(it) || it.AdoptedBy != 0 || it.MergeTrain != nil || !(s.hiveAuthoredReworkItem(it) || s.authorOwnedReworkItem(it)) {
		return ""
	}
	reason := strings.ToLower(it.Reason)
	if slices.ContainsFunc(parkedFixDefeatedReasons, func(r string) bool { return strings.Contains(reason, r) }) {
		return ""
	}
	if simpleConflictsNow(it) {
		return parkedFixRebase
	}
	if !s.simpleParkedFixEnabled() || !stageTrackerRedOnHead(it) || parkedPersonOnly(it) {
		return ""
	}
	return parkedFixCI
}

// parkedPersonOnlyWords are the words in a recorded park reason that route it
// to a person for security.
var parkedPersonOnlyWords = []string{"security", "sentinel"}

// parkedPersonOnly reports a park that is a person's alone: a security
// hand-off (the security review returned requires_human, a sentinel flag, a
// security-routed reason), or anything the Let hive decide policy keeps for the
// owner (an owner-only subject, a change to the hive's own policy, needs-owner,
// human-only). No worker pushes a red-check fix onto such a branch before the
// person answers, and its row keeps asking. It reads only what the row carries,
// and errs towards asking.
func parkedPersonOnly(it StageTrackerItem) bool {
	if it.SentinelAlert || stageTrackerHasLabel(it.Labels, delegatedecision.LabelNeedsOwner) || stageTrackerHasLabel(it.Labels, gfi.SkipHumanOnly) {
		return true
	}
	texts := []string{it.Reason}
	if d := it.DecisionNeeded; d != nil {
		texts = append(texts, d.Question, d.Blocker, d.BlockerReason)
	}
	if a := it.ReviewActivity; a != nil {
		texts = append(texts, a.Blocker, a.Caption, a.Detail)
		if slices.ContainsFunc(a.Perspectives, func(p StageTrackerPerspective) bool {
			return strings.EqualFold(p.Name, string(review.PerspectiveSecurity)) && strings.EqualFold(p.Verdict, string(review.VerdictRequiresHuman))
		}) {
			return true
		}
	}
	if slices.ContainsFunc(texts, review.SecurityRequiresHumanSummary) {
		return true
	}
	reason := strings.ToLower(it.Reason)
	if slices.ContainsFunc(parkedPersonOnlyWords, func(w string) bool { return strings.Contains(reason, w) }) {
		return true
	}
	in := delegatedecision.Input{Kind: delegatedecision.KindPR, Title: it.Title, Labels: it.Labels}
	if r := strings.TrimSpace(it.Reason); r != "" {
		in.Reasons = []string{r}
	}
	if d := it.DecisionNeeded; d != nil {
		in.Question = d.Question
	}
	return delegatedecision.OwnerOnly(in) || delegatedecision.HivePolicyChange(in)
}

// simpleConflictsNow reads the conflict from the forge's answer and the label,
// not from the recorded stage reason, which can predate a rebase.
func simpleConflictsNow(it StageTrackerItem) bool {
	return it.ConflictsWithBase || slices.Contains(it.Modifiers, modNeedsRebase) || stageTrackerHasLabel(it.Labels, modNeedsRebase)
}

// stageTrackerRedOnHead reports a red check on the row's current head that the
// merge policy counts. The check needs-human alone keeps red is already left
// out of the activity (stageTrackerDropHeldPolicy), so a park never reads as
// its own red check.
func stageTrackerRedOnHead(it StageTrackerItem) bool {
	if !stageTrackerHumanGateOnHead(it.CIActivity, it.Head) {
		return false
	}
	return stageTrackerActivityRed(*it.CIActivity)
}

// stageTrackerActivityRed is the row's own reading of a red CI activity.
// Without a known required set the state stays "unknown" beside a red check; a
// red one the merge policy counts is still a push somebody owes. Where the
// base requires no check by name the activity itself says "failing"
// (stageTrackerCountHeadChecks), so the row, the gate and the lanes read one
// answer.
func stageTrackerActivityRed(ci StageTrackerActivity) bool {
	return ci.State == "failing" || (ci.State == "unknown" && slices.ContainsFunc(ci.ChecksFailing, func(name string) bool { return !github.IsIgnorableCICheck(name) }))
}

// simpleRedChecksNamed is how many failing checks a red row's question names.
const simpleRedChecksNamed = 3

// stageTrackerRedChecks names the checks that make ci red, the real failures
// first and alone when there are any.
func stageTrackerRedChecks(ci StageTrackerActivity) []string {
	if tests := stageTrackerRealRedChecks(ci.ChecksFailing); len(tests) > 0 {
		return tests
	}
	var out []string
	for _, name := range append([]string{ci.Blocker}, ci.ChecksFailing...) {
		if n := strings.TrimSpace(name); n != "" && !slices.Contains(out, n) && !github.IsIgnorableCICheck(n) {
			out = append(out, n)
		}
	}
	return out
}

// simpleRedLead opens every question a row asks while CI is red on its head:
// "CI is red on this head (build-and-test, coverage and 3 more)."
const simpleRedLead = "CI is red on this head"

// simpleRedWhy puts the red checks before the question a red row asks, so the
// owner reads why the pull request cannot move before what is asked of them.
func simpleRedWhy(ci StageTrackerActivity, why string) string {
	why = strings.TrimSpace(why)
	if strings.HasPrefix(why, simpleRedLead) {
		return why
	}
	lead, names := simpleRedLead, stageTrackerRedChecks(ci)
	if len(names) > simpleRedChecksNamed {
		lead += fmt.Sprintf(" (%s and %d more)", strings.Join(names[:simpleRedChecksNamed], ", "), len(names)-simpleRedChecksNamed)
	} else if len(names) > 0 {
		lead += " (" + strings.Join(names, ", ") + ")"
	}
	return strings.TrimSpace(lead + ". " + why)
}

// parkedFixKept is the question the park keeps for a person, in the row's own
// words when it has them.
func parkedFixKept(it StageTrackerItem) string {
	if d := it.DecisionNeeded; d != nil && strings.TrimSpace(d.Question) != "" {
		return strings.TrimSpace(d.Question)
	}
	if r := strings.TrimSpace(it.Reason); r != "" {
		return r
	}
	return parkedFixKeptUnnamed
}

// parkedFixDeferredWhy is what the row says of the deferred question.
func parkedFixDeferredWhy(it StageTrackerItem) string {
	job := "its red checks"
	if it.ParkedFix == parkedFixRebase {
		job = "its conflict with the base"
	}
	return "Workers are offered " + job + " alone. The decision is kept and is asked again once this is green and up to date: " + parkedFixKept(it)
}

// parkedFixLog remembers the heads whose automatic send-back was logged, so
// each is one line however many sweeps see it.
type parkedFixLog struct {
	mu   sync.Mutex
	seen map[string]string
}

// first reports whether head is new for key, and remembers it.
func (l *parkedFixLog) first(key, head string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seen == nil {
		l.seen = map[string]string{}
	}
	if l.seen[key] == head {
		return false
	}
	l.seen[key] = head
	return true
}

// logParkedFix writes the one line per automatic send-back: the pull request,
// the instruction workers are given and the question that is kept.
func (s *Server) logParkedFix(it StageTrackerItem, kind string) {
	claims := s.clankerLaneClaims()
	if s.logger == nil || claims == nil || !claims.parkedFixes.first(stagelabels.Key(s.canonicalLaneRepo(it.Repo), it.Number), it.Head) {
		return
	}
	s.logger.Info("parked pull request offered for a mechanical fix without a person", "repo", it.Repo, "number", it.Number, "head", it.Head,
		"instruction", parkedFixAsk(kind), "kept_question", parkedFixKept(it))
}
