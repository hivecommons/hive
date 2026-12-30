package dashboard

import (
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// The Flow panel's Your turn list (hivecommons/hive#28692, step 4). When a
// recommendation stands is tested in pkg/autobalance.

const turnHead = "feedfacefeedfacefeedfacefeedfacefeedface"

func turnItem(number int, asks bool) StageTrackerItem {
	since := time.Date(2026, 12, 30, 12, number, 0, 0, time.UTC)
	return StageTrackerItem{Kind: "pr", Repo: "acme/console", Number: number, Title: "a change", Author: "hive[bot]", Head: turnHead, hiveAuthored: true, StageSince: &since,
		Simple: &StageTrackerSimple{Stage: simpleStageReview, NeedsDecision: asks, Why: "It is yours to merge.", Approve: decisionActionApprove}}
}

func turnClaims(t *testing.T) *clankerLaneClaimStore {
	t.Helper()
	st := newClankerLaneClaimStore()
	st.setLedgerPath(filepath.Join(t.TempDir(), "claims.json"))
	return st
}

// The rows are the monitor's rows that ask, no more and no fewer, and an issue
// that shows its pull request is decided on the pull request.
func TestFlowYourTurnIsTheMonitorsAskingRows(t *testing.T) {
	nested := turnItem(20, false)
	nested.NestedUnder = 5
	parent := turnItem(5, true)
	parent.Kind, parent.Head, parent.Simple.PR = "issue", "", 20
	items := []StageTrackerItem{turnItem(9, true), turnItem(3, true), turnItem(4, false), parent, nested, {Kind: "pr", Repo: "acme/console", Number: 6}}
	rows := flowYourTurn(&config.Config{}, turnClaims(t), items)

	want := map[string]bool{}
	for _, i := range stageTrackerRowIndices(items) {
		if s := items[i].Simple; s != nil && s.NeedsDecision {
			want[items[i].Repo+"/"+items[i].Kind+"#"+strconv.Itoa(items[i].Number)] = true
		}
	}
	var keys, ids []string
	for _, r := range rows {
		keys, ids = append(keys, r.Key), append(ids, r.ID)
		if !want[r.Key] {
			t.Errorf("%s does not ask in the monitor", r.Key)
		}
		if r.Recommendation != nil || r.Selectable || r.Why == "" {
			t.Errorf("%s: %+v, want its reason, no recommendation and no selection", r.Key, r)
		}
	}
	if len(rows) != len(want) || !slices.Equal(ids, []string{"3", "9", "20"}) {
		t.Fatalf("rows %v (ids %v), want %d with the longest waiting first and the pull request behind issue 5", keys, ids, len(want))
	}
	if keys[2] != "acme/console/issue#5" || rows[2].Type != autobalance.TurnChange || rows[2].Revision != turnHead {
		t.Errorf("issue row = %+v", rows[2])
	}
}

func TestFlowYourTurnFlags(t *testing.T) {
	cfg := &config.Config{Agents: map[string]config.AgentConfig{"rt": {Role: config.RedTeamRole}}}
	for flag, change := range map[string]func(*StageTrackerItem){
		"":                        func(*StageTrackerItem) {},
		autobalance.FlagSecurity:  func(it *StageTrackerItem) { it.SentinelAlert = true },
		autobalance.FlagWorkflow:  func(it *StageTrackerItem) { it.WorkflowPath = true },
		autobalance.FlagProtected: func(it *StageTrackerItem) { it.laneMergeKind = askpolicy.MergeKindHumanMergePath },
		autobalance.FlagAdopters:  func(it *StageTrackerItem) { it.laneMergeKind = askpolicy.MergeKindAdoptersFile },
		autobalance.FlagRedTeam:   func(it *StageTrackerItem) { it.attrAgent = "rt" },
		autobalance.FlagUntrusted: func(it *StageTrackerItem) { it.hiveAuthored = false },
	} {
		it := turnItem(8, true)
		change(&it)
		row := flowYourTurnRow(cfg, turnClaims(t), it)
		if got := strings.Join(row.Flags, ","); got != flag {
			t.Errorf("flags = %q, want %q", got, flag)
		}
		if row.AuthorTrusted == (flag == autobalance.FlagUntrusted) {
			t.Errorf("%q: author trusted = %v", flag, row.AuthorTrusted)
		}
	}
	// One flag never hides another.
	it := turnItem(8, true)
	it.WorkflowPath, it.SentinelAlert, it.hiveAuthored, it.laneMergeKind = true, true, false, askpolicy.MergeKindAdoptersFile
	if row := flowYourTurnRow(cfg, turnClaims(t), it); len(row.Flags) != 4 {
		t.Errorf("flags = %v, want four", row.Flags)
	}
}

// What the adjudicator records today never recommends an approval, and a new
// head voids it.
func TestFlowRecommendationFromTodaysVerdicts(t *testing.T) {
	for outcome, want := range map[string]string{
		adjudicationOutcomeRecommendClose: autobalance.RecommendOwner, adjudicationOutcomeHandOff: autobalance.RecommendOwner,
		adjudicationOutcomeRepair: "", adjudicationOutcomeDeEscalate: "",
	} {
		claims := turnClaims(t)
		if !claims.recordRuling("acme/console", 8, clankerLaneRuling{HeadSHA: turnHead, Outcome: outcome, Holder: "bob"}) {
			t.Fatal("not recorded")
		}
		it := turnItem(8, true)
		got := flowRecommendation(claims, it, stageTrackerAskFacts(it))
		if (got == nil) != (want == "") || got != nil && (got.Recommendation != want || got.Reason == "") {
			t.Errorf("%s: %+v, want %q", outcome, got, want)
		}
		it.Head = "0123456789012345678901234567890123456789"
		if got := flowRecommendation(claims, it, stageTrackerAskFacts(it)); got != nil {
			t.Errorf("%s: still there after a push: %+v", outcome, got)
		}
	}
	it := turnItem(8, true)
	it.Labels = []string{scheduler.ReviewerHandoffLabel}
	if got := flowRecommendation(turnClaims(t), it, stageTrackerAskFacts(it)); got == nil || got.Recommendation != autobalance.RecommendOwner {
		t.Errorf("the hive's own adjudicator's label: %+v", got)
	}
}

// An approval is refused when the head moved, and nothing is written.
func TestApproveIsPinnedToTheHead(t *testing.T) {
	m := &repoItemDecisionMock{prLabels: []string{"size/XS"}}
	s := newRepoItemDecisionServer(t, m)
	rec := postRepoItemDecision(t, s, 8, "writer", `{"type":"pr","decision":"approve","head":"0123456789012345678901234567890123456789"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "new commits") {
		t.Fatalf("moved head: %d %s", rec.Code, rec.Body.String())
	}
	if len(m.comments) != 0 || len(m.added) != 0 {
		t.Fatalf("a refused approval wrote %v %v", m.comments, m.added)
	}
	if rec := postRepoItemDecision(t, s, 8, "writer", `{"type":"pr","decision":"approve","head":"`+turnHead+`"}`); rec.Code != http.StatusOK {
		t.Fatalf("same head: %d %s", rec.Code, rec.Body.String())
	}
}

// The page picks the rows, so the server checks each one itself.
func TestBulkApprovalNeedsTheRecommendation(t *testing.T) {
	m := &repoItemDecisionMock{prLabels: []string{"size/XS"}}
	s := newRepoItemDecisionServer(t, m)
	it := turnItem(8, true)
	it.Repo = "testorg/testrepo"
	s.statusMu.Lock()
	if s.status == nil {
		s.status = minimalPayload()
	}
	s.statusMu.Unlock()
	s.stageTrackerCacheMu.Lock()
	s.stageTrackerCache = stageTrackerCache{body: []byte("{}"), etag: "test", items: []StageTrackerItem{it}, generatedAt: time.Now().Add(time.Hour)}
	s.stageTrackerCacheMu.Unlock()
	for name, c := range map[string]struct {
		body string
		code int
	}{
		"not recommended":     {`{"type":"pr","decision":"approve","bulk":"flow-1","head":"` + turnHead + `"}`, http.StatusConflict},
		"another head":        {`{"type":"pr","decision":"approve","bulk":"flow-1","head":"0123"}`, http.StatusConflict},
		"no head":             {`{"type":"pr","decision":"approve","bulk":"flow-1"}`, http.StatusBadRequest},
		"an issue":            {`{"type":"issue","decision":"approve","bulk":"flow-1","head":"` + turnHead + `"}`, http.StatusBadRequest},
		"another decision":    {`{"type":"pr","decision":"direction","comment":"x","bulk":"flow-1","head":"` + turnHead + `"}`, http.StatusBadRequest},
		"overriding a review": {`{"type":"pr","decision":"approve","bulk":"flow-1","override_reason":"x","head":"` + turnHead + `"}`, http.StatusBadRequest},
		"a name with a comma": {`{"type":"pr","decision":"approve","bulk":"a, user=b","head":"` + turnHead + `"}`, http.StatusBadRequest},
	} {
		if rec := postRepoItemDecision(t, s, 8, "writer", c.body); rec.Code != c.code {
			t.Errorf("%s: %d %s, want %d", name, rec.Code, rec.Body.String(), c.code)
		}
	}
	if len(m.comments) != 0 || len(m.added) != 0 {
		t.Fatalf("a refused bulk approval wrote %v %v", m.comments, m.added)
	}
}
