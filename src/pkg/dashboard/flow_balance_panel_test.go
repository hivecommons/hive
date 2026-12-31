package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// The Flow panel's readings and its settings (hivecommons/hive#28692). The
// rules are tested in pkg/autobalance.

func flowPanelServer(t *testing.T) (*Server, *config.GovernorConfig, time.Time) {
	t.Helper()
	s, g := drainTestServer(t)
	now := mergedTestNow
	s.startedAt = now.Add(-24 * time.Hour)
	s.flow.once.Do(func() { s.flow.history = newFlowHistory("") })
	s.mergedOnce.Do(func() { s.merged = newMergedLedger("") })
	return s, g, now
}

func flowRow(number int, stage string, state askpolicy.State) StageTrackerItem {
	return StageTrackerItem{Kind: "pr", Repo: "acme/console", Number: number, Simple: &StageTrackerSimple{Stage: stage, Outcome: &StageTrackerOutcome{State: string(state)}}}
}

func TestFlowControlReadsTheBoard(t *testing.T) {
	s, g, now := flowPanelServer(t)
	g.FlowBalance.Targets = config.FlowTargetsConfig{MergesPerHourMin: 5, InWorkMax: 3}
	for i, ago := range []time.Duration{5 * time.Minute, 30 * time.Minute, 5 * time.Hour} {
		s.merged.Record(mergedEntry("acme/console", 100+i, now.Add(-ago)), now)
	}
	h := s.flowHistory()
	producer, person, unknown := flowIssue(1, now.Add(-10*time.Minute)), flowIssue(2, now.Add(-10*time.Minute)), flowIssue(3, now.Add(-10*time.Minute))
	producer.By, person.By = flowByProducer, flowByPerson
	h.RecordOpened([]flowOpenedIssue{producer, person, unknown, flowIssue(4, now.Add(-2*time.Hour))}, now)
	resp := &StageTrackerResponse{OpenIssues: 20, OpenPRs: 60, Health: &askpolicy.Health{Moving: 8}, YourTurn: &StageTrackerWaitingOnHuman{Count: 1}, Items: []StageTrackerItem{
		flowRow(10, simpleStageReview, askpolicy.StateMoving), flowRow(11, simpleStageReview, askpolicy.StateMoving),
		flowRow(12, simpleStageCI, askpolicy.StateMoving), flowRow(13, simpleStageMerge, askpolicy.StateMoving),
		flowRow(14, simpleStageReview, askpolicy.StateAsks), flowRow(15, simpleStageCI, askpolicy.StateStuck), flowRow(16, simpleStageReview, askpolicy.StateHeld),
	}}
	resp.Items[4].WaitingOnYou = true
	status := minimalPayload()
	status.Governor.Mode = "BUSY"
	got := s.flowControl(resp, status, nil, now)
	if got.Stages != (autobalance.FlowStages{Review: 2, CI: 1, Merging: 1, Person: 1, Stuck: 1}) {
		t.Errorf("stages = %+v: a row is counted once, a held one not at all", got.Stages)
	}
	if got.MergedRecent != 1 || got.MergedHour != 2 || got.MergedAverage != 0.1 || got.AverageSince != nil {
		t.Errorf("merged = %d recent, %d last hour, %v on average (since %v): the default start moves with the clock and is not sent", got.MergedRecent, got.MergedHour, got.MergedAverage, got.AverageSince)
	}
	if got.ByProducers != 1 || got.ByPeople != 1 || got.ByUnknown != 1 {
		t.Errorf("opened by = %d/%d/%d, want one each", got.ByProducers, got.ByPeople, got.ByUnknown)
	}
	// 8 in work against 3, whatever is open: the one producer moves one step in the mode in force.
	if a := got.Advice; a == nil || a.State != autobalance.FlowSlower || len(a.Changes) != 1 || a.Changes[0].Agent != "strategist" || a.Changes[0].Mode != "busy" || a.Changes[0].From != "1h" || a.Changes[0].To != "2h" {
		t.Fatalf("advice = %+v", got.Advice)
	}
	if g.Modes["busy"].Cadences["strategist"] != "1h" {
		t.Error("advice changed a cadence")
	}

	nine := 9
	got = s.flowControl(resp, status, []flowMovingSample{{At: now.Add(-3 * time.Hour), Moving: 4}, {At: now.Add(-61 * time.Minute), Moving: 9, Open: &nine}}, now)
	if len(got.OpenSeries) != 1 || got.Advice.State != autobalance.FlowSteady {
		t.Errorf("open series = %v, advice %q: 9 in work an hour ago is coming down, and a sample with no open count is left out", got.OpenSeries, got.Advice.Line)
	}

	off := false
	g.FlowBalance.Enabled = &off
	if got := s.flowControl(resp, status, nil, now); got.Advice != nil || got.Enabled || got.Say.Line == "" || strings.Contains(got.Say.Line, "Suggest") {
		t.Errorf("off: advice %+v, sentence %q; want the sentence and no suggestion", got.Advice, got.Say.Line)
	}

	// A hive that set nothing is measured against the defaults.
	g.FlowBalance = config.FlowBalanceConfig{}
	if got := s.flowControl(resp, status, nil, now); got.Targets.Any() || got.InForce != g.FlowTargets() || got.Advice == nil || got.Say.Line == "" {
		t.Errorf("nothing set: %+v", got)
	}
}

func TestFlowControlHolds(t *testing.T) {
	s, g, now := flowPanelServer(t)
	g.FlowBalance.Targets = config.FlowTargetsConfig{InWorkMax: 3}
	resp := &StageTrackerResponse{OpenPRs: 8, Health: &askpolicy.Health{Moving: 8}}
	status := minimalPayload()
	status.Governor.Mode = "busy"
	state := func() string { return s.flowControl(resp, status, nil, now).Advice.State }
	if got := state(); got == autobalance.FlowHold {
		t.Fatal("held with nothing to hold for")
	}
	s.startedAt = now.Add(-time.Minute)
	if state() != autobalance.FlowHold {
		t.Error("a restart a minute ago does not hold")
	}
	s.startedAt = now.Add(-24 * time.Hour)
	resp.OpenCountsStaleReason = "incomplete"
	if state() != autobalance.FlowHold {
		t.Error("an incomplete scan does not hold")
	}
	resp.OpenCountsStaleReason, g.ProducerHold.Engaged = "", true
	if state() != autobalance.FlowHold {
		t.Error("Drain mode does not hold")
	}
	// With the one rule off there is no health line, so nothing counted the
	// rows in work: the readings hold and say so, they do not read 0.
	g.ProducerHold.Engaged, resp.Health = false, nil
	got := s.flowControl(resp, status, nil, now)
	if a := got.Advice; a == nil || a.State != autobalance.FlowHold || !strings.Contains(a.Line, "one rule") {
		t.Errorf("no health line: advice %+v, want a hold that names the one rule", got.Advice)
	}
	if say := got.Say; say.About != autobalance.FlowSayUncounted || strings.Contains(say.Line+" "+say.Source, "0 rows") {
		t.Errorf("no health line: sentence %q (about %s) with source %q, want the uncounted one", say.Line, say.About, say.Source)
	}
}

// The cool-down is read from the audit files, so it holds after a restart and
// after the log in memory has moved on.
func TestFlowCooldownSurvivesARestart(t *testing.T) {
	s, _, now := flowPanelServer(t)
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	t.Cleanup(setAuditLogPathForTest(path))
	s.audit = &AuditLog{}
	at := now.Add(-40 * time.Minute).UTC().Truncate(time.Second)
	line, err := json.Marshal(AuditEntry{Timestamp: at.Format(time.RFC3339), Action: "config_agent_cadences"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.flowLastCadenceChange(now); !got.Equal(at) {
		t.Fatalf("last change = %v, want %v from the file", got, at)
	}
	if got := s.flowLastCadenceChange(now.Add(21 * time.Minute)); !got.IsZero() {
		t.Fatalf("a change older than the cool-down still holds: %v", got)
	}
}

func TestFlowBaseRed(t *testing.T) {
	cfg := &config.Config{}
	cfg.Project.PrimaryRepo = "console"
	red := github.PullRequest{Number: 1, FailingChecks: []string{"build"}, BaseRedChecks: []string{"build"}}
	own := github.PullRequest{Number: 2, FailingChecks: []string{"build", "lint"}, BaseRedChecks: []string{"build"}}
	at := func(repo string, pr github.PullRequest) *StatusPayload {
		return &StatusPayload{Repos: []FrontendRepo{{Name: repo, Full: "acme/" + repo, OpenPrs: []any{pr}}}}
	}
	if !flowBaseRed(cfg, at("console", red)) {
		t.Error("a red base on the primary repository is not seen")
	}
	if flowBaseRed(cfg, at("console", own)) || flowBaseRed(cfg, at("docs", red)) {
		t.Error("a pull request's own failure, or another repository, counts as the base")
	}
	cfg.Project.PrimaryRepo = ""
	if !flowBaseRed(cfg, at("docs", red)) {
		t.Error("the only repository is the primary one, named or not")
	}
	two := at("docs", red)
	two.Repos = append(two.Repos, FrontendRepo{Name: "console", Full: "acme/console"})
	if flowBaseRed(cfg, two) {
		t.Error("with no primary repository named, one of several holds the whole hive")
	}
}

// The forge request budget (hivecommons/hive#28747): the GitHub reader feeds
// the panel's neutral line without calling the forge, a forge that reports
// none shows nothing, and the advice holds until the reset.
func TestFlowControlForgeBudget(t *testing.T) {
	s, g, now := flowPanelServer(t)
	g.FlowBalance.Targets = config.FlowTargetsConfig{InWorkMax: 3}
	resp := &StageTrackerResponse{OpenPRs: 8, Health: &askpolicy.Health{Moving: 8}}
	status := minimalPayload()
	status.Governor.Mode = "busy"

	// No GitHub client: the forge reports no budget here, so nothing shows
	// and the advice is the board's own: too much in work, but nothing was
	// opened by a producer in the last hour, so slowing them would not help.
	got := s.flowControl(resp, status, nil, now)
	if got.Budget != nil || got.Say.About == autobalance.FlowSayBudget || got.Advice.State != autobalance.FlowSteady {
		t.Fatalf("no client: budget %+v, sentence %+v, advice %+v", got.Budget, got.Say, got.Advice)
	}

	// Nothing recorded yet: a client that never saw a response has no budget
	// to report either.
	t.Cleanup(github.ResetRESTAccountingCoreForTest)
	github.ResetRESTAccountingCoreForTest()
	s.deps.GHClient = github.NewClientForTest("http://127.0.0.1:1", "myorg", []string{"repo1"}, s.deps.Logger)
	if got := s.flowControl(resp, status, nil, now); got.Budget != nil || got.Say.About == autobalance.FlowSayBudget {
		t.Fatalf("nothing recorded: budget %+v, sentence %+v", got.Budget, got.Say)
	}

	// A recorded core window below the critical floor: the sentence names the
	// budget, and the advice holds until the reset the transport observed.
	h := http.Header{}
	h.Set("X-RateLimit-Limit", "5000")
	h.Set("X-RateLimit-Remaining", "100")
	h.Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(42*time.Minute).Unix(), 10))
	h.Set("X-RateLimit-Resource", "core")
	github.RecordRESTRequest("hive", http.MethodGet, "/repos/myorg/repo1/pulls", http.StatusOK, h)
	got = s.flowControl(resp, status, nil, now)
	if got.Budget == nil || got.Budget.Remaining != 100 || got.Budget.Limit != 5000 || !got.Budget.Critical || got.Budget.ResetAt == nil {
		t.Fatalf("budget = %+v, want the recorded core window", got.Budget)
	}
	if got.Say.About != autobalance.FlowSayBudget || !strings.HasPrefix(got.Say.Line, "The hive has used up its requests to the forge.") || !strings.Contains(got.Say.Source, "100 of 5000 requests left") {
		t.Fatalf("sentence = %+v", got.Say)
	}
	if got.Advice.State != autobalance.FlowHold || got.Advice.Until == nil || !got.Advice.Until.Equal(*got.Budget.ResetAt) {
		t.Fatalf("advice = %+v, want held until the reset", got.Advice)
	}

	// The reader itself shapes the modes: what it calls normal or conserve is
	// not used up, a reset that passed reads as available again, and a reader
	// with nothing recorded reports no budget at all.
	for name, c := range map[string]struct {
		mode     github.APIBudgetMode
		snapshot github.APIBudgetSnapshot
		usedUp   bool
		shaped   bool
	}{
		"normal":       {github.APIBudgetNormal, github.APIBudgetSnapshot{Remaining: 4900, Limit: 5000, Reset: now.Add(time.Hour)}, false, true},
		"conserve":     {github.APIBudgetConserve, github.APIBudgetSnapshot{Remaining: 700, Limit: 5000, Reset: now.Add(time.Hour)}, false, true},
		"critical":     {github.APIBudgetCritical, github.APIBudgetSnapshot{Remaining: 100, Limit: 5000, Reset: now.Add(time.Hour)}, true, true},
		"nothing left": {github.APIBudgetNormal, github.APIBudgetSnapshot{Limit: 5000, Reset: now.Add(time.Hour)}, true, true},
		"reset passed": {github.APIBudgetCritical, github.APIBudgetSnapshot{Remaining: 0, Limit: 5000, Reset: now.Add(-time.Minute)}, false, true},
		"not reported": {github.APIBudgetNormal, github.APIBudgetSnapshot{}, false, false},
	} {
		b := flowBudgetFromSnapshot(c.mode, c.snapshot)
		if !c.shaped {
			if b != nil {
				t.Errorf("%s: shaped %+v, want no budget at all", name, b)
			}
			continue
		}
		if b == nil {
			t.Errorf("%s: no budget shaped", name)
			continue
		}
		if b.UsedUp(now) != c.usedUp {
			t.Errorf("%s: used up = %v, want %v", name, b.UsedUp(now), c.usedUp)
		}
	}
	if b := flowBudgetFromSnapshot(github.APIBudgetNormal, github.APIBudgetSnapshot{Mode: "normal"}); b != nil {
		t.Errorf("a reader with nothing recorded shaped %+v", b)
	}
}

func TestFlowCadences(t *testing.T) {
	s, g, now := flowPanelServer(t)
	g.Modes["busy"].Cadences["strategist"] = "pause"
	got, single := flowCadences(s.deps.Config, "busy", now)
	if !single || len(got) != 1 || got[0].Agent != "strategist" || got[0].Every != 0 {
		t.Fatalf("cadences = %+v (single %v), want the one producer, paused so not movable", got, single)
	}
	g.CadenceScope = config.CadenceScopePerRepo
	if got, single := flowCadences(s.deps.Config, "busy", now); got != nil || single {
		t.Errorf("with a mode per repository there is no one cadence to move, got %+v (single %v)", got, single)
	}
	// The advice then says there is no one mode to move, not that every
	// producer is paused or at its end.
	g.FlowBalance.Targets = config.FlowTargetsConfig{InWorkMax: 3}
	byProducer := flowIssue(5, now.Add(-10*time.Minute))
	byProducer.By = flowByProducer
	s.flowHistory().RecordOpened([]flowOpenedIssue{byProducer}, now)
	status := minimalPayload()
	status.Governor.Mode = "busy"
	a := s.flowControl(&StageTrackerResponse{OpenPRs: 8, Health: &askpolicy.Health{Moving: 8}}, status, nil, now).Advice
	if a == nil || a.State != autobalance.FlowSteady || !strings.Contains(a.Line, "no single governor mode") {
		t.Fatalf("per-repo advice = %+v, want steady naming that no one mode is in force", a)
	}
}

// Who opened an issue: a later reading fills in what was not known, and an
// issue a producer's turn named stays the producer's whoever's account it used.
func TestFlowHistoryWhoOpened(t *testing.T) {
	path := flowTestPath(t)
	now := mergedTestNow
	h := newFlowHistory(path)
	issue := flowIssue(7, now.Add(-time.Minute))
	h.RecordOpened([]flowOpenedIssue{issue}, now)
	issue.By = flowByPerson
	h.RecordOpened([]flowOpenedIssue{issue}, now)
	if p, people, unknown := h.OpenedBy(now.Add(-time.Hour), now); p != 0 || people != 1 || unknown != 0 {
		t.Fatalf("by = %d/%d/%d, want one person", p, people, unknown)
	}
	h.NoteProducerTurns([]roleTurnRecord{{Role: "quality", Issues: []string{"acme/console#7", "acme/console#8", "junk"}}}, now)
	h.RecordOpened([]flowOpenedIssue{issue}, now)
	if p, people, _ := newFlowHistory(path).OpenedBy(now.Add(-time.Hour), now); p != 1 || people != 0 {
		t.Fatalf("after a restart: %d by producers, %d by people, want the producer's", p, people)
	}
}

func TestFlowBalanceSettingsPut(t *testing.T) {
	s, g, _ := flowPanelServer(t)
	const path = "/api/config/governor/flow-balance"
	put := func(body map[string]any) int { return doPut(s, path, body).Code }
	if code := put(map[string]any{"targets": map[string]int{"merges_per_hour_min": 20, "merges_per_hour_max": 30, "in_work_max": 110}}); code != http.StatusOK {
		t.Fatalf("targets refused: %d", code)
	}
	if g.FlowBalance.Targets != (config.FlowTargetsConfig{MergesPerHourMin: 20, MergesPerHourMax: 30, InWorkMax: 110}) {
		t.Fatalf("stored %+v", g.FlowBalance.Targets)
	}
	since := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	if put(map[string]any{"enabled": false, "average_since": since}) != http.StatusOK || g.FlowBalanceEnabled() || g.FlowBalance.AverageSince == nil || !g.FlowBalance.Targets.Any() {
		t.Fatalf("after switching off and choosing a start: %+v", g.FlowBalance)
	}
	if put(map[string]any{"average_since": ""}) != http.StatusOK || g.FlowBalance.AverageSince != nil {
		t.Error("an empty start does not go back to the default")
	}
	before := g.FlowBalance.Targets
	for _, bad := range []map[string]any{
		{"targets": map[string]int{"in_work_max": -1}},
		{"targets": map[string]int{"merges_per_hour_min": 9, "merges_per_hour_max": 3}},
		{"average_since": "yesterday"},
		{"average_since": time.Now().Add(time.Hour).Format(time.RFC3339)},
	} {
		if code := put(bad); code != http.StatusBadRequest {
			t.Errorf("%v: status %d, want 400", bad, code)
		}
	}
	if g.FlowBalance.Targets != before {
		t.Error("a refused write changed the targets")
	}
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, path, strings.NewReader(`{"enabled":true}`)))
	if rec.Code != http.StatusForbidden || g.FlowBalanceEnabled() {
		t.Errorf("a caller who is not the owner got %d", rec.Code)
	}
}

// With a target set the panel is the one adviser: the depth rules' alert goes.
func TestFlowTargetsSilenceTheDepthAlert(t *testing.T) {
	s, g, _ := flowPanelServer(t)
	status := minimalPayload()
	status.Governor.Issues, status.Governor.Mode = 500, "surge"
	alerted := func() bool {
		s.reconcileFlowBalance(status)
		raw, _ := json.Marshal(s.systemAlerts)
		return strings.Contains(string(raw), flowBalanceAlertID)
	}
	if !alerted() {
		t.Fatal("no depth alert to begin with")
	}
	g.FlowBalance.Targets.MergesPerHourMin = 20
	if alerted() || s.flowBalance.currentSuggestion() != nil {
		t.Error("two advisers at once")
	}
}

// The card's Working is the Throughput chip's middle number, health.moving, on
// a real build of a board that also has held and blocked rows; those are open
// and not in work.
func TestFlowWorkingIsTheChipsNumber(t *testing.T) {
	now := time.Date(2026, 12, 30, 21, 0, 0, 0, time.UTC)
	s, store := stageTrackerFixture(t, now)
	s.deps = testDeps(t)
	repo := &s.status.Repos[0]
	repo.ActionableIssues = append(repo.ActionableIssues,
		github.Issue{Number: 21, Title: "On hold", Author: "pat", AuthorIsHuman: true, Labels: []string{"hold"}},
		github.Issue{Number: 22, Title: "Blocked", Author: "pat", AuthorIsHuman: true, Labels: []string{github.BlockedLabel}},
		github.Issue{Number: 23, Title: "Claimed", Author: "hive-app[bot]", ClaimedBy: "sam", Labels: []string{"stage/020-claimed"}})
	repo.OpenPrs = append(repo.OpenPrs,
		FrontendPR{PullRequest: github.PullRequest{Number: 124, Title: "In checks", Author: "hive-app[bot]", AppAuthored: true, Labels: []string{"stage/040-ci-running", "author/hive"}}})
	resp := s.buildStageTracker(s.status, store, now)
	if resp.Health == nil || resp.Flow == nil || resp.Flow.Control == nil {
		t.Fatalf("health %v, flow %v", resp.Health, resp.Flow)
	}
	c, open := resp.Flow.Control, resp.OpenIssues+resp.OpenPRs
	if c.InWork != resp.Health.Moving {
		t.Errorf("Working = %d, the chip says %d", c.InWork, resp.Health.Moving)
	}
	if open != len(resp.Items) || c.InWork >= open {
		t.Errorf("%d in work of %d open (%d rows)", c.InWork, open, len(resp.Items))
	}
	for _, number := range []int{21, 22} {
		if it := trackerItem(t, resp, "issue", number); it.Simple == nil || it.Simple.Outcome == nil || it.Simple.Outcome.State == string(askpolicy.StateMoving) {
			t.Errorf("issue %d is not something the hive can move: %+v", number, it.Simple)
		}
	}
}
