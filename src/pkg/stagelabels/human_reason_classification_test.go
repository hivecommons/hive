package stagelabels

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// RFC #25721 invariant 4: a human stage (045 / 085 / 090) is reachable only
// for triage or merge approval, or a listed exception. Every entry carries
// a reason from a closed vocabulary, and every reason token classifies into
// exactly one of the three classes below. The vocabulary this test closes
// is the one the stagelabels package itself emits (the LaneReason family
// and its fellow park reasons in human.go and hold.go); the lane-side
// CauseReason tokens (contributor-lane:*) belong to other packages and are
// covered by their caption tests. A new reason token added without a class
// here fails CI, which is the RFC's chosen answer to its open question
// (a closed list pinned by tests, not a production enum).

// reasonClass is what a human-stage entry reason asks of the person.
type reasonClass string

const (
	// classTriage: a person must decide what this item is — parks,
	// prior-art findings, bot-author findings, handed-back work.
	classTriage reasonClass = "triage"
	// classMergeApproval: a person must approve or merge — requires_human
	// verdicts, review-required refusals, trust hand-offs.
	classMergeApproval reasonClass = "merge-approval"
	// classException: an action only a person can perform, or an exhausted
	// escalation — workflow approvals, fork guards, fixer exhaustion,
	// adoption stalls, merge-queue rejections.
	classException reasonClass = "exception"
)

var reasonClasses = []reasonClass{classTriage, classMergeApproval, classException}

// humanParkReasons maps every LaneReason identifier whose token can park an
// item at a human stage to its class, keyed by identifier so the closure
// scan below can hold the vocabulary to the constants human.go declares.
// The token is bound to the production constant at compile time, so a value
// change rides along.
var humanParkReasons = map[string]struct {
	token string
	class reasonClass
}{
	// Merge approval: the reviewer deferred to a person who must rule on
	// the head before it can merge.
	"LaneReasonReviewerQuestion": {LaneReasonReviewerQuestion, classMergeApproval},
	// Merge approval: only a person merges a bot's PR whose optional check
	// is red.
	"LaneReasonBotAuthorOptionalRedPrefix": {LaneReasonBotAuthorOptionalRedPrefix, classMergeApproval},
	// Triage: a person was asked for help, or answered a nudge in writing —
	// a maintainer decides what happens to the item.
	"LaneReasonFiledForHelpPrefix":               {LaneReasonFiledForHelpPrefix, classTriage},
	"LaneReasonAuthorRepliedAfterNudge":          {LaneReasonAuthorRepliedAfterNudge, classTriage},
	"LaneReasonAuthorRepliedPersonChangesSuffix": {LaneReasonAuthorRepliedPersonChangesSuffix, classTriage},
	// Triage: a bot's PR the reviewer asked changes on — the finding goes
	// to a maintainer, not to an author who cannot act.
	"LaneReasonBotAuthorFinding": {LaneReasonBotAuthorFinding, classTriage},
	// Exception: actions only a person can perform, or exhausted
	// escalations.
	"LaneReasonForkGuardPrefix":       {LaneReasonForkGuardPrefix, classException},
	"LaneReasonAdoptionStalledPrefix": {LaneReasonAdoptionStalledPrefix, classException},
	"LaneReasonRebaseFailedTwice":     {LaneReasonRebaseFailedTwice, classException},
	"LaneReasonFixerExhaustedPrefix":  {LaneReasonFixerExhaustedPrefix, classException},
	// Exception: an emergent problem with a hive superseding PR.
	"LaneReasonHiveSupersederHardStopPrefix": {LaneReasonHiveSupersederHardStopPrefix, classException},
}

// progressLaneReasons are the LaneReason identifiers that route to a fixing
// stage, a close or the fixer — never a human park. They are listed so the
// closure scan can tell "classified as not a park" from "forgotten".
var progressLaneReasons = map[string]string{
	"LaneReasonChangesRequested":       LaneReasonChangesRequested,
	"LaneReasonHumanChangesRequested":  LaneReasonHumanChangesRequested,
	"LaneReasonDCOMissing":             LaneReasonDCOMissing,
	"LaneReasonHiveSignoffAttribution": LaneReasonHiveSignoffAttribution,
	"LaneReasonConflicting":            LaneReasonConflicting,
	"LaneReasonDraftIdle":              LaneReasonDraftIdle,
	"laneReasonCheckFailing":           laneReasonCheckFailing,
	"LaneReasonSupersededByMerge":      LaneReasonSupersededByMerge,
	"LaneReasonAlreadyLanded":          LaneReasonAlreadyLanded,
	"LaneReasonReauthoringPrefix":      LaneReasonReauthoringPrefix,
	"LaneReasonHiveSupersederFix":      LaneReasonHiveSupersederFix,
}

// laneReasonDeclRE matches one LaneReason constant declaration line in
// human.go (indentation, identifier, alignment spaces, '='). Function-local
// assignments (`laneReason = lane`) do not carry a word character after
// "Reason" and so do not match.
var laneReasonDeclRE = regexp.MustCompile(`(?m)^\s*([Ll]aneReason\w+)\s*=`)

// TestHumanParkReasonsClassify is the classification itself: every park
// reason carries one of the three RFC classes and a non-empty token.
func TestHumanParkReasonsClassify(t *testing.T) {
	for id, e := range humanParkReasons {
		if strings.TrimSpace(e.token) == "" {
			t.Errorf("%s has an empty token", id)
		}
		if !slices.Contains(reasonClasses, e.class) {
			t.Errorf("%s class %q is not one of %v", id, e.class, reasonClasses)
		}
	}
}

// TestLaneReasonVocabularyIsClosed scans human.go for every LaneReason
// constant declaration and requires each identifier to appear in exactly
// one inventory: a classified human-park reason or a progress reason. A new
// reason constant added to human.go without an inventory entry fails here;
// a stale entry for a constant that no longer exists fails too.
func TestLaneReasonVocabularyIsClosed(t *testing.T) {
	src, err := os.ReadFile("human.go")
	if err != nil {
		t.Fatalf("reading human.go: %v", err)
	}
	declared := map[string]bool{}
	for _, m := range laneReasonDeclRE.FindAllStringSubmatch(string(src), -1) {
		declared[m[1]] = true
	}
	if len(declared) == 0 {
		t.Fatal("no LaneReason declarations found in human.go; the scan pattern is stale")
	}
	for id := range declared {
		_, park := humanParkReasons[id]
		_, progress := progressLaneReasons[id]
		if park == progress {
			where := "is in neither"
			if park {
				where = "appears in both"
			}
			t.Errorf("%s is declared in human.go but %s; classify it in exactly one inventory (RFC #25721 invariant 4)",
				id, where)
		}
	}
	for id := range humanParkReasons {
		if !declared[id] {
			t.Errorf("%s is classified but not declared in human.go; remove the stale entry", id)
		}
	}
	for id := range progressLaneReasons {
		if !declared[id] {
			t.Errorf("%s is listed as progress but not declared in human.go; remove the stale entry", id)
		}
	}
}

// holdLabelClasses classify the hold-class modifier labels that park a PR
// at 085 (HoldLabels): a park a person placed is triage — the person
// decides whether it lifts — while the human-merge hand-off gate asks for
// the merge itself.
var holdLabelClasses = map[string]reasonClass{
	"hold":             classTriage,
	"do-not-merge":     classTriage,
	"needs-decision":   classTriage,
	"decision-needed":  classTriage,
	"ready-for-review": classMergeApproval,
}

// TestHoldLabelsClassify pins the hold-class park vocabulary: every label
// in HoldLabels carries exactly one RFC class.
func TestHoldLabelsClassify(t *testing.T) {
	for _, l := range DecisionHoldLabels {
		class, ok := holdLabelClasses[l]
		if !ok {
			t.Errorf("hold label %q has no RFC class; a hold-class park is a 085 entry reason and must classify", l)
			continue
		}
		if !slices.Contains(reasonClasses, class) {
			t.Errorf("hold label %q class %q is not one of %v", l, class, reasonClasses)
		}
	}
	for l := range holdLabelClasses {
		if !slices.Contains(DecisionHoldLabels, l) {
			t.Errorf("%q is classified but not in HoldLabels; remove the stale entry", l)
		}
	}
}

// hardStopClasses classify the hive-superseder hard-stop tokens, the one
// set that parks the hive's own superseding PR: a hold is a person's park
// (triage, as above); the rest are emergent problems and exhausted
// escalations (exception).
var hardStopClasses = []struct {
	token string
	class reasonClass
}{
	{HiveSupersederHardStopSentinel, classException},
	{HiveSupersederHardStopHold, classTriage},
	{HiveSupersederHardStopFixExhausted, classException},
	{HiveSupersederHardStopCIRed, classException},
	{HiveSupersederHardStopConflict, classException},
}

// TestSupersederHardStopTokensClassify pins the hard-stop token set: every
// token classifies, renders prose (the 085 comment names it in words), and
// the classified set is exactly the declared one.
func TestSupersederHardStopTokensClassify(t *testing.T) {
	declared := []string{
		HiveSupersederHardStopSentinel, HiveSupersederHardStopHold, HiveSupersederHardStopFixExhausted,
		HiveSupersederHardStopCIRed, HiveSupersederHardStopConflict,
	}
	classified := make([]string, 0, len(hardStopClasses))
	for _, e := range hardStopClasses {
		if !slices.Contains(reasonClasses, e.class) {
			t.Errorf("hard stop %q class %q is not one of %v", e.token, e.class, reasonClasses)
		}
		if HiveSupersederHardStopProse(e.token) == "" {
			t.Errorf("hard stop %q renders no prose; a classified hard stop must be named in words", e.token)
		}
		classified = append(classified, e.token)
	}
	for _, token := range declared {
		if !slices.Contains(classified, token) {
			t.Errorf("hard stop %q is declared but carries no RFC class", token)
		}
	}
	for _, token := range classified {
		if !slices.Contains(declared, token) {
			t.Errorf("hard stop %q is classified but not declared; remove the stale entry", token)
		}
	}
}

// issueParkLabelClasses classify the issue-side 045 entry reasons. The park
// labels themselves are configuration (pkg/config defaults
// DefaultNeedsHumanLabel "needs-human" and DefaultNeedsSpecLabel
// "needs-spec" — the spellings the stage table's own contract names), so
// they are pinned here by value: a person must decide what the issue is,
// which is triage in the RFC's sense every time.
var issueParkLabelClasses = map[string]reasonClass{
	"needs-human": classTriage,
	"needs-spec":  classTriage,
	// DecisionParkedReason is the 085 side of the same ask: a person was
	// asked to decide on the PR and it waits for their answer.
	DecisionParkedReason: classTriage,
	// HumanMergePathReason is the cause behind a hold the hive sets on a
	// human-merge path: only a person can merge that change, and no
	// approval reassigns it — the RFC's exception class.
	HumanMergePathReason: classException,
}

// TestIssueParkReasonsClassify pins the issue-side park vocabulary: every
// 045/085 entry reason that is not a LaneReason token still classifies.
func TestIssueParkReasonsClassify(t *testing.T) {
	for token, class := range issueParkLabelClasses {
		if strings.TrimSpace(token) == "" {
			t.Fatal("empty issue park token")
		}
		if !slices.Contains(reasonClasses, class) {
			t.Errorf("issue park %q class %q is not one of %v", token, class, reasonClasses)
		}
	}
}
