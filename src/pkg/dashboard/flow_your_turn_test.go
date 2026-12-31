package dashboard

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/adjudication"
	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// The Flow panel's Your turn list (hivecommons/hive#28692, step 4). When a
// recommendation stands is pkg/adjudication's rule, tested there and in
// clanker_adjudication_recommendation_test.go; these tests cover what the
// row does with the settled record.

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

// The list is the payload's one Your turn list, as long as the count on the
// badge, whatever a wait hangs on.
func TestFlowYourTurnIsTheOneList(t *testing.T) {
	nested := turnItem(20, true)
	nested.NestedUnder = 5
	parent := turnItem(5, true)
	parent.Kind, parent.Head, parent.Simple.PR = "issue", "", 20
	resp := &StageTrackerResponse{Items: []StageTrackerItem{turnItem(9, true), turnItem(3, true), turnItem(4, false), parent, nested, {Kind: "pr", Repo: "acme/console", Number: 6}}}
	stageTrackerAlignWaiting(resp)
	rows := flowYourTurn(&config.Config{}, turnClaims(t), resp)

	if len(rows) == 0 || len(rows) != stageTrackerYourTurnCount(resp) {
		t.Fatalf("%d rows, the badge says %d", len(rows), stageTrackerYourTurnCount(resp))
	}
	var keys []string
	for i, r := range rows {
		keys = append(keys, r.Key)
		if w := resp.YourTurn.Items[i]; r.ID != strconv.Itoa(w.Number) || r.Since != w.Since {
			t.Errorf("row %d is %s since %v, the list has #%d since %v", i, r.Key, r.Since, w.Number, w.Since)
		}
		if r.Recommendation != nil || r.Selectable || r.Why == "" {
			t.Errorf("%s: %+v, want its reason, no recommendation and no selection", r.Key, r)
		}
	}
	at := slices.Index(keys, "acme/console/pr#20")
	if at < 0 || rows[at].Under != "acme/console/issue#5" || rows[at].Type != adjudication.TypeChange || rows[at].Revision != turnHead {
		t.Errorf("rows %v, want the pull request drawn under issue 5", keys)
	}

	// The wait is on the issue: it is decided on the pull request it shows. A
	// wait on something the board does not hold is still listed.
	resp.YourTurn = &StageTrackerWaitingOnHuman{Count: 2, Items: []StageTrackerWaitingItem{{Repo: "acme/console", Number: 5, Type: "issue"}, {Repo: "acme/console", Number: 77, Type: "pr"}}}
	rows = flowYourTurn(&config.Config{}, turnClaims(t), resp)
	if len(rows) != 2 || rows[0].Key != "acme/console/issue#5" || rows[0].ID != "20" || rows[0].Revision != turnHead || rows[1].ID != "77" {
		t.Errorf("rows = %+v", rows)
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
	for outcome, want := range map[string]adjudication.Recommendation{
		adjudicationOutcomeRecommendClose: adjudication.NeedsOwner, adjudicationOutcomeHandOff: adjudication.NeedsOwner,
		adjudicationOutcomeRepair: "", adjudicationOutcomeDeEscalate: "",
	} {
		claims := turnClaims(t)
		if !claims.recordRuling("acme/console", 8, clankerLaneRuling{HeadSHA: turnHead, Outcome: outcome, Holder: "bob"}) {
			t.Fatal("not recorded")
		}
		it := turnItem(8, true)
		got := flowRecommendation(claims, it)
		if (got == nil) != (want == "") || got != nil && (got.Recommendation != want || got.Reason == "") {
			t.Errorf("%s: %+v, want %q", outcome, got, want)
		}
		it.Head = "0123456789012345678901234567890123456789"
		if got := flowRecommendation(claims, it); got != nil {
			t.Errorf("%s: still there after a push: %+v", outcome, got)
		}
	}
	it := turnItem(8, true)
	it.Labels = []string{scheduler.ReviewerHandoffLabel}
	if got := flowRecommendation(turnClaims(t), it); got == nil || got.Recommendation != adjudication.NeedsOwner {
		t.Errorf("the hive's own adjudicator's label: %+v", got)
	}
}

// The row carries the board's settled record (hivecommons/hive#28737): an
// approval that stands selects the row, one the hive's own facts refused says
// why it needs the owner, and an issue's record is shown too.
func TestFlowRecommendationFromTheRecord(t *testing.T) {
	it := turnItem(8, true)
	it.WaitingOnYou = true
	it.Recommendation = &adjudication.Record{Recommendation: adjudication.Approve, Reason: "It is fine.", Revision: turnHead, By: "adjudicator"}
	row := flowYourTurnRow(&config.Config{}, turnClaims(t), it)
	if row.Recommendation == nil || row.Recommendation.Recommendation != adjudication.Approve || row.Recommendation.By != "adjudicator" || !row.Selectable {
		t.Errorf("a standing approval: %+v", row)
	}

	// Shadow mode, the default: the row says what would be recommended, and
	// nothing can be approved on it.
	shown := it.Recommendation.Show(true)
	shadowed := it
	shadowed.Recommendation = &shown
	if row := flowYourTurnRow(&config.Config{}, turnClaims(t), shadowed); row.Selectable || row.Recommendation.Says != "The adjudicator would recommend: approve." {
		t.Errorf("shadow mode: %+v %+v", row, row.Recommendation)
	}

	refused := *it.Recommendation
	refused.Recommendation, refused.Requested = adjudication.NeedsOwner, adjudication.Approve
	refused.Refusals = []adjudication.Refusal{{Fact: adjudication.FactReviewUnfinished, Detail: "The review of this commit has not finished."}}
	it.Recommendation = &refused
	got := flowRecommendation(turnClaims(t), it)
	if got == nil || got.Recommendation != adjudication.NeedsOwner || !strings.HasSuffix(got.Reason, "the hive refused: The review of this commit has not finished.") {
		t.Errorf("a refused approval: %+v", got)
	}
	if row := flowYourTurnRow(&config.Config{}, turnClaims(t), it); row.Selectable {
		t.Error("a refused approval selects the row")
	}

	issue := turnItem(8, true)
	issue.Kind, issue.Head = "issue", ""
	issue.Recommendation = &adjudication.Record{Recommendation: adjudication.Hold, Reason: "Wait for the audit.", Revision: "d1"}
	if got := flowRecommendation(turnClaims(t), issue); got == nil || got.Recommendation != adjudication.Hold {
		t.Errorf("an issue's record: %+v", got)
	}
	if row := flowYourTurnRow(&config.Config{}, turnClaims(t), issue); row.Selectable {
		t.Error("an issue is decided on its own")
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
	// A decision marks the board stale, and the next read would build it from
	// the empty status, so every press gets the board anew.
	press := func(it StageTrackerItem, body string) *httptest.ResponseRecorder {
		s.stageTrackerCacheMu.Lock()
		s.stageTrackerCache = stageTrackerCache{body: []byte("{}"), etag: "test", items: []StageTrackerItem{it}, generatedAt: time.Now().Add(time.Hour)}
		s.stageTrackerCacheMu.Unlock()
		return postRepoItemDecision(t, s, 8, "writer", body)
	}
	const notRecommended, moved, notBulk = "does not recommend", "new commits", "takes pull requests only"
	for name, c := range map[string]struct {
		body string
		code int
		why  string
	}{
		"not recommended":     {`{"type":"pr","decision":"approve","bulk":"flow-1","head":"` + turnHead + `"}`, http.StatusConflict, notRecommended},
		"another head":        {`{"type":"pr","decision":"approve","bulk":"flow-1","head":"0123"}`, http.StatusConflict, moved},
		"no head":             {`{"type":"pr","decision":"approve","bulk":"flow-1"}`, http.StatusBadRequest, notBulk},
		"an issue":            {`{"type":"issue","decision":"approve","bulk":"flow-1","head":"` + turnHead + `"}`, http.StatusBadRequest, notBulk},
		"another decision":    {`{"type":"pr","decision":"direction","comment":"x","bulk":"flow-1","head":"` + turnHead + `"}`, http.StatusBadRequest, notBulk},
		"overriding a review": {`{"type":"pr","decision":"approve","bulk":"flow-1","override_reason":"x","head":"` + turnHead + `"}`, http.StatusBadRequest, notBulk},
		"a name with a comma": {`{"type":"pr","decision":"approve","bulk":"a, user=b","head":"` + turnHead + `"}`, http.StatusBadRequest, notBulk},
	} {
		if rec := press(it, c.body); rec.Code != c.code || !strings.Contains(rec.Body.String(), c.why) {
			t.Errorf("%s: %d %s, want %d and %q", name, rec.Code, rec.Body.String(), c.code, c.why)
		}
	}
	if len(m.comments) != 0 || len(m.added) != 0 {
		t.Fatalf("a refused bulk approval wrote %v %v", m.comments, m.added)
	}

	// The same press goes through once the adjudicator recommends it, and not
	// in shadow mode.
	body := `{"type":"pr","decision":"approve","bulk":"flow-1","head":"` + turnHead + `"}`
	for _, shadow := range []bool{true, false} {
		shown := adjudication.Record{Type: adjudication.TypeChange, Recommendation: adjudication.Approve, Reason: "The checks pass.", Revision: turnHead}.Show(shadow)
		it.WaitingOnYou, it.Recommendation = true, &shown
		want, why := http.StatusOK, ""
		if shadow {
			want, why = http.StatusConflict, notRecommended
		}
		if rec := press(it, body); rec.Code != want || !strings.Contains(rec.Body.String(), why) {
			t.Errorf("recommended, shadow %v: %d %s, want %d and %q", shadow, rec.Code, rec.Body.String(), want, why)
		}
	}
}

// The sentence, the title of the list and the badge give one number: "4 items
// wait for you" never stands over an empty list.
func TestFlowSentenceCountsTheYourTurnList(t *testing.T) {
	s, _, now := flowPanelServer(t)
	status := minimalPayload()
	status.Governor.Mode = "busy"
	for _, asks := range []int{0, 4} {
		resp := &StageTrackerResponse{Health: &askpolicy.Health{Moving: 1}, Items: []StageTrackerItem{turnItem(50, false)}}
		for i := range asks {
			resp.Items = append(resp.Items, turnItem(i+1, true))
		}
		stageTrackerAlignWaiting(resp)
		got := s.flowControl(resp, status, nil, now)
		if len(got.YourTurn) != asks || got.Stages.Person != asks || stageTrackerYourTurnCount(resp) != asks {
			t.Fatalf("%d in the list, %d in the sentence, %d on the badge: want %d in each", len(got.YourTurn), got.Stages.Person, stageTrackerYourTurnCount(resp), asks)
		}
	}
}
