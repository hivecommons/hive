package dashboard

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/delegatedecision"
)

const actionHistoryTestRepo = "acme/api"

func actionHistoryTestTime(minute int) time.Time {
	return time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC).Add(time.Duration(minute) * time.Minute)
}

func actionHistoryTestRecord(t *testing.T, st *operatorActionStore, number int, a OperatorAction) {
	t.Helper()
	if a.ActorKind == "" {
		a.ActorKind = actorKindHuman
	}
	if a.Outcome == "" {
		a.Outcome = operatorActionOutcomeApplied
	}
	if err := st.Record(actionHistoryTestRepo, number, a); err != nil {
		t.Fatalf("record: %v", err)
	}
}

// The history is what people did, oldest first, with who and when.
func TestActionHistoryKeepsOrderAndSaysWhatInPlainWords(t *testing.T) {
	s := &Server{operatorActionStore: newOperatorActionStore("")}
	st := s.operatorActions()
	actionHistoryTestRecord(t, st, 7, OperatorAction{Action: operatorActionHold, Actor: "@ada", At: actionHistoryTestTime(0)})
	actionHistoryTestRecord(t, st, 7, OperatorAction{Action: operatorActionGiveDirection, Actor: "grace", At: actionHistoryTestTime(1), Note: "keep the   old flag " + strings.Repeat("and say why ", 20)})
	actionHistoryTestRecord(t, st, 7, OperatorAction{Action: operatorActionLetHiveDecide, Actor: "ada", At: actionHistoryTestTime(2), Verdict: "adopt-supersede", Note: "previewed"})
	actionHistoryTestRecord(t, st, 7, OperatorAction{Action: operatorActionCloseSuperseded, Actor: "ada", At: actionHistoryTestTime(3), Target: "41"})
	actionHistoryTestRecord(t, st, 7, OperatorAction{Action: operatorActionApprove, Actor: "ada", At: actionHistoryTestTime(4), Outcome: operatorActionOutcomeFailed, Detail: "github down"})

	items := []StageTrackerItem{{Repo: actionHistoryTestRepo, Kind: "pr", Number: 7}, {Repo: actionHistoryTestRepo, Kind: "pr", Number: 8}}
	s.applyActionHistory(items)

	got := items[0].ActionHistory
	if len(got) != 5 || items[0].ActionHistoryEarlier != 0 {
		t.Fatalf("history = %+v earlier = %d, want 5 lines and 0 earlier", got, items[0].ActionHistoryEarlier)
	}
	for i, e := range got {
		if !e.At.Equal(actionHistoryTestTime(i)) {
			t.Errorf("line %d is from %s, want the order the actions were taken in", i, e.At)
		}
		if strings.Contains(e.By, "@") || e.On != 0 {
			t.Errorf("line %d: by = %q on = %d, want a plain login and no other item", i, e.By, e.On)
		}
	}
	if got[0].Action != "Put on hold" || got[0].By != "ada" {
		t.Errorf("hold line = %+v", got[0])
	}
	if got[1].Action != "Gave direction" || !strings.HasPrefix(got[1].Note, "keep the old flag and say why") || !strings.HasSuffix(got[1].Note, "…") {
		t.Errorf("direction line = %+v", got[1])
	}
	if n := len([]rune(got[1].Note)); n > stageTrackerActionHistoryNoteMax {
		t.Errorf("direction note is %d characters, want at most %d", n, stageTrackerActionHistoryNoteMax)
	}
	if got[2].Action != "Let hive decide" || got[2].Note == "" || got[2].Note == "previewed" {
		t.Errorf("let hive decide line = %+v, want what the hive decided as the note", got[2])
	}
	if got[3].Action != "Closed as superseded by #41" {
		t.Errorf("close line = %+v", got[3])
	}
	if got[4].Action != "Approve" || got[4].Note != "did not go through" {
		t.Errorf("failed approve line = %+v, want it not to read as approved", got[4])
	}
	if items[1].ActionHistory != nil {
		t.Errorf("an item nobody acted on has history %+v", items[1].ActionHistory)
	}
	raw, err := json.Marshal(items[1])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "action_history") {
		t.Errorf("an item nobody acted on carries an action_history key")
	}
}

// A row carries the newest stageTrackerActionHistoryMax lines and counts the rest.
func TestActionHistoryIsCappedAndCountsTheEarlierOnes(t *testing.T) {
	const extra = 3
	records := map[int][]OperatorAction{}
	for i := 0; i < stageTrackerActionHistoryMax+extra; i++ {
		records[7] = append(records[7], OperatorAction{Action: operatorActionGiveDirection, Actor: "ada", ActorKind: actorKindHuman, At: actionHistoryTestTime(i), Outcome: operatorActionOutcomeApplied, Note: "step " + strconv.Itoa(i)})
	}
	got, earlier := stageTrackerActionHistory(7, delegatedecision.KindIssue, records, "hive")
	if len(got) != stageTrackerActionHistoryMax || earlier != extra {
		t.Fatalf("got %d lines and %d earlier, want %d and %d", len(got), earlier, stageTrackerActionHistoryMax, extra)
	}
	if got[0].Note != "step "+strconv.Itoa(extra) || got[len(got)-1].Note != "step "+strconv.Itoa(stageTrackerActionHistoryMax+extra-1) {
		t.Errorf("kept %q .. %q, want the newest lines, oldest first", got[0].Note, got[len(got)-1].Note)
	}
}

// The history is on disk: a new process reads back what the last one recorded.
func TestActionHistorySurvivesARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "operator-actions.json")
	before := newOperatorActionStore(path)
	actionHistoryTestRecord(t, before, 7, OperatorAction{Action: operatorActionAdopt, Actor: "ada", At: actionHistoryTestTime(0)})
	actionHistoryTestRecord(t, before, 7, OperatorAction{Action: operatorActionRelease, Actor: "grace", At: actionHistoryTestTime(1)})

	s := &Server{operatorActionStore: newOperatorActionStore(path)}
	items := []StageTrackerItem{{Repo: actionHistoryTestRepo, Kind: "pr", Number: 7}}
	s.applyActionHistory(items)
	got := items[0].ActionHistory
	if len(got) != 2 || got[0].Action != "Adopted" || got[0].By != "ada" || got[1].Action != "Released hold" || got[1].By != "grace" {
		t.Fatalf("after a restart the history is %+v, want Adopted by ada then Released hold by grace", got)
	}
}

// Following a pull request and a decision the hive started by itself are not
// things a person did to the item.
func TestActionHistoryLeavesOutFollowsAndTheHivesOwnDecisions(t *testing.T) {
	records := map[int][]OperatorAction{7: {
		{Action: operatorActionWatch, Actor: "ada", ActorKind: actorKindHuman, At: actionHistoryTestTime(0), Outcome: operatorActionOutcomeApplied},
		{Action: operatorActionLetHiveDecide, Actor: "hive", At: actionHistoryTestTime(1), Outcome: operatorActionOutcomeApplied, Note: operatorActionAutoNotePrefix + "a reviewer asked"},
		{Action: operatorActionUnwatch, Actor: "ada", ActorKind: actorKindHuman, At: actionHistoryTestTime(2), Outcome: operatorActionOutcomeApplied},
		// Written before actor_kind existed: still a person's.
		{Action: operatorActionApprove, Actor: "grace", At: actionHistoryTestTime(3), Outcome: operatorActionOutcomeApplied},
	}}
	got, earlier := stageTrackerActionHistory(7, delegatedecision.KindIssue, records, "hive")
	if len(got) != 1 || earlier != 0 || got[0].Action != "Approved" || got[0].By != "grace" {
		t.Fatalf("history = %+v earlier = %d, want only grace's approval", got, earlier)
	}
}

// An issue row stands for its pull requests too, so it lists their actions,
// in time order, each marked with the pull request it was taken on.
func TestActionHistoryOnAnIssueRowIncludesItsPullRequests(t *testing.T) {
	s := &Server{operatorActionStore: newOperatorActionStore("")}
	st := s.operatorActions()
	actionHistoryTestRecord(t, st, 12, OperatorAction{Action: operatorActionApprove, Actor: "ada", At: actionHistoryTestTime(2)})
	actionHistoryTestRecord(t, st, 5, OperatorAction{Action: operatorActionAcceptTriage, Actor: "ada", At: actionHistoryTestTime(1)})
	actionHistoryTestRecord(t, st, 12, OperatorAction{Action: operatorActionHold, Actor: "grace", At: actionHistoryTestTime(0)})

	items := []StageTrackerItem{{Repo: actionHistoryTestRepo, Kind: "issue", Number: 5, LinkedPRs: []StageTrackerLinkedPR{{Number: 12}}}}
	s.applyActionHistory(items)
	got := items[0].ActionHistory
	if len(got) != 3 {
		t.Fatalf("history = %+v, want 3 lines", got)
	}
	want := []struct {
		action string
		on     int
	}{{"Put on hold", 12}, {"Accepted triage", 0}, {"Approved", 12}}
	for i, w := range want {
		if got[i].Action != w.action || got[i].On != w.on {
			t.Errorf("line %d = %+v, want %q on %d", i, got[i], w.action, w.on)
		}
	}
}

// A released claim is recorded beside the decisions, with whose claim it was.
func TestActionHistoryListsAReleasedClaim(t *testing.T) {
	s := &Server{operatorActionStore: newOperatorActionStore("")}
	s.recordClaimRelease(claims.Claim{Holder: "bee2"}, actionHistoryTestRepo, 5, "ada", "stale for a week")

	items := []StageTrackerItem{{Repo: actionHistoryTestRepo, Kind: "issue", Number: 5}}
	s.applyActionHistory(items)
	got := items[0].ActionHistory
	if len(got) != 1 || got[0].Action != "Released claim held by bee2" || got[0].By != "ada" || got[0].Note != "stale for a week" {
		t.Fatalf("history = %+v, want ada's release of bee2's claim with the reason", got)
	}
	a := OperatorAction{Action: operatorActionReleaseClaim, Outcome: operatorActionOutcomeApplied}
	if !operatorActionAddressed(a, 0, nil) {
		t.Errorf("a recorded claim release reads as still waiting; it already happened")
	}
}
