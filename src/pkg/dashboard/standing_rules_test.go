package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/standingrules"
)

// The store's own bounds, lifecycle and persistence are tested in
// pkg/standingrules. These tests cover the dashboard's wiring: the owner
// gate, the page, the owner calls, the exclusions the feed states from the
// row's own facts, and that a row decision a person made reaches the store.

// standingRulesTestServer returns a server whose standing-rules store points
// at a temp file, restoring the package path afterwards.
func standingRulesTestServer(t *testing.T, mode string) *Server {
	t.Helper()
	s, deps := apiServer(t)
	oldPath := standingRulesPath
	standingRulesPath = filepath.Join(t.TempDir(), "standing-rules.json")
	t.Cleanup(func() { standingRulesPath = oldPath })
	if mode != "" {
		deps.Config.Hub.AdjudicatorSelfTuning = mode
	}
	return s
}

// swapStandingRulesSeams points the feed's item lookup and forge reads at
// fixed answers, restoring them afterwards.
func swapStandingRulesSeams(t *testing.T, item StageTrackerItem, facts func(repoFull string, number int) (string, string, []string, error)) {
	t.Helper()
	oldItem, oldFacts := standingRulesItemForFunc, standingRulesFactsFunc
	standingRulesItemForFunc = func(s *Server, repoFull string, number int) (StageTrackerItem, bool) {
		return item, true
	}
	if facts != nil {
		standingRulesFactsFunc = func(ctx context.Context, repoFull string, number int, kind string) (string, string, []string, error) {
			return facts(repoFull, number)
		}
	}
	t.Cleanup(func() {
		standingRulesItemForFunc, standingRulesFactsFunc = oldItem, oldFacts
	})
}

func TestStandingRulesRequireOwnerRole(t *testing.T) {
	s := standingRulesTestServer(t, "")
	for _, call := range []struct {
		method, path string
	}{
		{http.MethodGet, "/api/adjudicator/standing-rules"},
		{http.MethodPost, "/api/adjudicator/standing-rules/sr-x/accept"},
		{http.MethodPost, "/api/adjudicator/standing-rules/sr-x/decline"},
		{http.MethodPost, "/api/adjudicator/standing-rules/sr-x/remove"},
	} {
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, httptest.NewRequest(call.method, call.path, nil))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s without owner role: code=%d body=%s", call.method, call.path, rec.Code, rec.Body.String())
		}
	}
}

func TestStandingRulesListReportsModeAndCandidates(t *testing.T) {
	s := standingRulesTestServer(t, "")
	// Observe is the default: the bounds are scanned and listed, but
	// nothing is proposed.
	rec := doOwnerGet(s, "/api/adjudicator/standing-rules")
	if rec.Code != http.StatusOK {
		t.Fatalf("list: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Mode              string               `json:"mode"`
		Rules             []standingrules.Rule `json:"rules"`
		Candidates        []standingrules.Rule `json:"candidates"`
		DecisionsRecorded int                  `json:"decisions_recorded"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Mode != config.AdjudicatorSelfTuningObserve {
		t.Fatalf("mode = %q; an unset switch must observe", body.Mode)
	}
	if len(body.Rules) != 0 || len(body.Candidates) != 0 {
		t.Fatalf("an empty store listed rules=%d candidates=%d", len(body.Rules), len(body.Candidates))
	}
}

func TestStandingRuleOwnerCalls(t *testing.T) {
	s := standingRulesTestServer(t, "on")
	store := s.standingRules()
	// Ten same-way decisions over eighteen days make one candidate; the
	// switch being on, the feed's weekly proposal is made directly here.
	day0 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 10; i++ {
		if err := store.Record(standingrules.Decision{
			Facts:  standingrules.Facts{Repo: "testorg/testrepo", Shape: "issue", AuthorTrusted: true},
			Number: 100 + i, Action: operatorActionApprove, Actor: "owner", ActorTrusted: true,
			At: day0.Add(time.Duration(i) * 48 * time.Hour),
		}); err != nil {
			t.Fatalf("record: %v", err)
		}
	}
	rule, err := store.Propose(day0.Add(30 * 24 * time.Hour))
	if err != nil || rule == nil {
		t.Fatalf("propose: %v, %v", rule, err)
	}

	if rec := doPost(s, "/api/adjudicator/standing-rules/sr-none/accept", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("accept an unknown rule: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doPost(s, "/api/adjudicator/standing-rules/"+rule.ID+"/remove", nil); rec.Code != http.StatusConflict {
		t.Fatalf("remove a proposed rule: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doPost(s, "/api/adjudicator/standing-rules/"+rule.ID+"/accept", nil); rec.Code != http.StatusOK {
		t.Fatalf("accept: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doPost(s, "/api/adjudicator/standing-rules/"+rule.ID+"/accept", nil); rec.Code != http.StatusConflict {
		t.Fatalf("accept twice: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doPost(s, "/api/adjudicator/standing-rules/"+rule.ID+"/remove", nil); rec.Code != http.StatusOK {
		t.Fatalf("remove: code=%d body=%s", rec.Code, rec.Body.String())
	}
	// The rule is off and the kind stays out: the list shows the removal.
	rec := doOwnerGet(s, "/api/adjudicator/standing-rules")
	var body struct {
		Rules      []standingrules.Rule `json:"rules"`
		Candidates []standingrules.Rule `json:"candidates"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Rules) != 1 || body.Rules[0].State != standingrules.StateRemoved {
		t.Fatalf("rules after removal = %+v", body.Rules)
	}
	if len(body.Candidates) != 0 {
		t.Fatalf("a removed kind was offered as a candidate again: %+v", body.Candidates)
	}
}

func TestStandingRuleDecisionFeedRecordsRowDecision(t *testing.T) {
	s := standingRulesTestServer(t, "")
	row := StageTrackerItem{Repo: "testorg/testrepo", Number: 7, Kind: "issue", Author: "someone"}
	swapStandingRulesSeams(t, row, func(repoFull string, number int) (string, string, []string, error) {
		return "someone", "COLLABORATOR", nil, nil
	})
	s.noteStandingRuleDecision("testorg/testrepo", 7, operatorActionApprove, "writer", operatorActionOutcomeApplied)
	if _, decisions := s.standingRules().List(); decisions != 1 {
		t.Fatalf("an applied row decision recorded %d decisions, want 1", decisions)
	}
	// A failed decision, a free-text direction and a non-decision never
	// teach.
	for _, tc := range []struct{ action, outcome string }{
		{operatorActionApprove, operatorActionOutcomeFailed},
		{operatorActionGiveDirection, operatorActionOutcomeApplied},
		{operatorActionWatch, operatorActionOutcomeApplied},
	} {
		s.noteStandingRuleDecision("testorg/testrepo", 7, tc.action, "writer", tc.outcome)
	}
	if _, decisions := s.standingRules().List(); decisions != 1 {
		t.Fatalf("decisions = %d; only an applied typed decision teaches", decisions)
	}
	// With the switch off, nothing is recorded at all.
	s2 := standingRulesTestServer(t, "off")
	swapStandingRulesSeams(t, row, func(repoFull string, number int) (string, string, []string, error) {
		return "someone", "COLLABORATOR", nil, nil
	})
	s2.noteStandingRuleDecision("testorg/testrepo", 7, operatorActionApprove, "writer", operatorActionOutcomeApplied)
	if _, decisions := s2.standingRules().List(); decisions != 0 {
		t.Fatalf("with self-tuning off, %d decisions were recorded", decisions)
	}
}

func TestStandingRuleDecisionFeedFailsClosedWithoutFacts(t *testing.T) {
	s := standingRulesTestServer(t, "")
	row := StageTrackerItem{Repo: "testorg/testrepo", Number: 7, Kind: "pr", Author: "someone"}
	swapStandingRulesSeams(t, row, func(repoFull string, number int) (string, string, []string, error) {
		return "", "", nil, context.DeadlineExceeded
	})
	s.noteStandingRuleDecision("testorg/testrepo", 7, operatorActionApprove, "writer", operatorActionOutcomeApplied)
	if _, decisions := s.standingRules().List(); decisions != 0 {
		t.Fatalf("a decision whose facts could not be read recorded %d decisions", decisions)
	}
	// No row for the item: the decision cannot be classified.
	swapStandingRulesSeams(t, StageTrackerItem{}, func(repoFull string, number int) (string, string, []string, error) {
		return "someone", "COLLABORATOR", nil, nil
	})
	standingRulesItemForFunc = func(s *Server, repoFull string, number int) (StageTrackerItem, bool) {
		return StageTrackerItem{}, false
	}
	s.noteStandingRuleDecision("testorg/testrepo", 8, operatorActionApprove, "writer", operatorActionOutcomeApplied)
	if _, decisions := s.standingRules().List(); decisions != 0 {
		t.Fatalf("a decision with no row recorded %d decisions", decisions)
	}
}

func TestStandingRulesExclusions(t *testing.T) {
	s := standingRulesTestServer(t, "")
	base := StageTrackerItem{Repo: "testorg/testrepo", Kind: "pr", Author: "someone"}
	plain := []string{"src/main.go"}
	// A change on a sensitive path excludes the decisions that approve the
	// item...
	got := s.standingRulesExclusions(base, operatorActionApprove, []string{"src/main.go", "go.mod"}, s.standingRulesSensitivePaths("testorg/testrepo"))
	if !got.ProtectedPath {
		t.Fatalf("approving a change on a sensitive path was not excluded: %+v", got)
	}
	// ...and allow-ci too: no verb's rule covers a protected path.
	got = s.standingRulesExclusions(base, operatorActionAllowCI, []string{".github/workflows/ci.yml"}, s.standingRulesSensitivePaths("testorg/testrepo"))
	if !got.ProtectedPath {
		t.Fatalf("allowing the runs of a workflow-file caller was not excluded: %+v", got)
	}
	if got := s.standingRulesExclusions(base, operatorActionApprove, plain, s.standingRulesSensitivePaths("testorg/testrepo")); got.Any() {
		t.Fatalf("a plain change by a trusted author was excluded: %+v", got)
	}
	// The sentinel's items, red-team items, ADOPTERS and level-capped rows
	// always need the owner.
	cases := []struct {
		name string
		item StageTrackerItem
	}{
		{"sentinel", StageTrackerItem{Repo: "testorg/testrepo", Kind: "pr", Author: "someone", SentinelAlert: true}},
		{"red-team", StageTrackerItem{Repo: "testorg/testrepo", Kind: "pr", Author: "redteam"}},
		{"level-capped", StageTrackerItem{Repo: "testorg/testrepo", Kind: "pr", Author: "someone", levelGateOnly: true}},
	}
	for _, tc := range cases {
		if got := s.standingRulesExclusions(tc.item, operatorActionAllowCI, plain, s.standingRulesSensitivePaths("testorg/testrepo")); !got.Any() {
			t.Fatalf("%s item was not excluded: %+v", tc.name, got)
		}
	}
	if got := s.standingRulesExclusions(base, operatorActionAllowCI, []string{"ADOPTERS.md"}, s.standingRulesSensitivePaths("testorg/testrepo")); !got.Adopters {
		t.Fatalf("an adopters change was not excluded: %+v", got)
	}
	// Any directory, as the merge gate's adoptersFiles reads it: a nested
	// adopters.md says who is listed just as much as the root one.
	if got := s.standingRulesExclusions(base, operatorActionAllowCI, []string{"docs/adopters.md"}, s.standingRulesSensitivePaths("testorg/testrepo")); !got.Adopters {
		t.Fatalf("a nested adopters change was not excluded: %+v", got)
	}
	if got := s.standingRulesExclusions(base, operatorActionApprove, []string{"docs/not-adopters.md"}, s.standingRulesSensitivePaths("testorg/testrepo")); got.Adopters {
		t.Fatalf("a file merely ending in adopters.md was excluded: %+v", got)
	}
}

func TestStandingRulesSensitivePathsReadEveryLanesList(t *testing.T) {
	s, deps := apiServer(t)
	oldPath := standingRulesPath
	standingRulesPath = filepath.Join(t.TempDir(), "standing-rules.json")
	t.Cleanup(func() { standingRulesPath = oldPath })
	row := StageTrackerItem{Repo: "testorg/testrepo", Kind: "pr", Author: "someone"}
	excludes := func(files ...string) bool {
		return s.standingRulesExclusions(row, operatorActionApprove, files, s.standingRulesSensitivePaths("testorg/testrepo")).ProtectedPath
	}
	// An operator-added sentinel path excludes even before the periodic
	// sweep has labelled an item carrying it: a rule can never cover a path
	// the sentinel watches. The fixture paths are deliberately outside the
	// shipped defaults (charts/** and secrets* already are defaults), so
	// each assertion answers its own list and only it.
	deps.Config.Sentinel.SensitivePaths = []string{"ops/rotation.txt"}
	if !excludes("ops/rotation.txt") {
		t.Fatalf("a hive-wide sentinel.sensitive_paths path was not excluded")
	}
	// The security review's own extra globs exclude the same way.
	deps.Config.Security.SensitivePaths = []string{"internal/gateway.conf"}
	if !excludes("internal/gateway.conf") {
		t.Fatalf("a security.sensitive_paths path was not excluded")
	}
	// A repository's own repo_policies override of the sentinel list is read
	// for that repository's decisions, not just the hive-wide value.
	deps.Config.Sentinel.SensitivePaths = nil
	deps.Config.Project.RepoPolicies = []config.RepoPolicy{{Repo: "testorg/testrepo", SentinelSensitivePaths: []string{"local/only.txt"}}}
	if !excludes("local/only.txt") {
		t.Fatalf("a repo_policies sentinel override path was not excluded")
	}
	// The override replaces sentinel.sensitive_paths for that repository —
	// a path only the earlier hive-wide list named is no longer excluded —
	// but the feed's exclusion keeps the shipped defaults as its floor.
	if excludes("ops/rotation.txt") {
		t.Fatalf("a path only the replaced hive-wide sentinel list named was still excluded")
	}
	if !excludes(".github/workflows/ci.yml", "src/main.go") {
		t.Fatalf("the shipped default sensitive paths were dropped from the exclusion floor")
	}
}

func TestStandingRulesShapeClassifiesFromFiles(t *testing.T) {
	if got := standingRulesShape("pr", []string{".github/workflows/ci.yml", "src/main.go"}); got != "workflow-files" {
		t.Fatalf("shape = %q; a change to what CI executes is workflow-files", got)
	}
	if got := standingRulesShape("pr", []string{"src/main.go"}); got != "plain" {
		t.Fatalf("shape = %q, want plain", got)
	}
	if got := standingRulesShape("issue", nil); got != "issue" {
		t.Fatalf("shape = %q, want issue", got)
	}
}

func TestStandingRuleDecisionThroughEndpoint(t *testing.T) {
	// The full path: the decide endpoint's own wrapper feeds the store
	// (operator_actions.go), with the forge reads answered by the row test
	// server's mock GitHub.
	mock := &repoItemDecisionMock{issueLabels: []string{"bug", "stage/045-needs-decision"}}
	srv := newRepoItemDecisionServer(t, mock)
	srv.operatorActionStore = newOperatorActionStore(filepath.Join(t.TempDir(), "ops.json"))
	srv.stageStore = stagelabels.NewStore("", func() time.Time { return time.Now().UTC() })
	srv.stageStore.Observe(stagelabels.Key("testorg/testrepo", 7), stagelabels.NeedsDecision, "test")
	oldPath := standingRulesPath
	standingRulesPath = filepath.Join(t.TempDir(), "standing-rules.json")
	t.Cleanup(func() { standingRulesPath = oldPath })
	swapStandingRulesSeams(t, StageTrackerItem{Repo: "testorg/testrepo", Number: 7, Kind: "issue", Author: "someone"},
		func(repoFull string, number int) (string, string, []string, error) {
			return "someone", "COLLABORATOR", nil, nil
		})

	if w := postRepoItemDecision(t, srv, 7, "writer", `{"decision":"approve"}`); w.Code != http.StatusOK {
		t.Fatalf("approve: code=%d body=%s", w.Code, w.Body.String())
	}
	if _, decisions := srv.standingRules().List(); decisions != 1 {
		t.Fatalf("the decide endpoint fed %d decisions to the standing-rules store, want 1", decisions)
	}
	// A refused request teaches nothing.
	if w := postRepoItemDecision(t, srv, 7, "reader", `{"decision":"approve"}`); w.Code != http.StatusForbidden {
		t.Fatalf("reader: code=%d body=%s", w.Code, w.Body.String())
	}
	if _, decisions := srv.standingRules().List(); decisions != 1 {
		t.Fatalf("a refused request taught the store: %d decisions", decisions)
	}
}

func TestStandingRulesModeReader(t *testing.T) {
	s, deps := apiServer(t)
	if got := s.adjudicatorSelfTuningMode(); got != config.AdjudicatorSelfTuningObserve {
		t.Fatalf("mode = %q; unset must observe", got)
	}
	for want, set := range map[string]string{
		config.AdjudicatorSelfTuningOn:      "on",
		config.AdjudicatorSelfTuningOff:     "off",
		config.AdjudicatorSelfTuningObserve: "nonsense",
	} {
		deps.Config.Hub.AdjudicatorSelfTuning = set
		if got := s.adjudicatorSelfTuningMode(); got != want {
			t.Fatalf("mode for %q = %q, want %q", set, got, want)
		}
	}
	deps.Config.Hub.AdjudicatorSelfTuning = " On "
	if got := s.adjudicatorSelfTuningMode(); got != config.AdjudicatorSelfTuningOn {
		t.Fatalf("mode for a padded value = %q", got)
	}
}

func TestStandingRulesTeachingActionsAreTypedVerbs(t *testing.T) {
	for action := range standingRulesTeachingActions {
		if strings.Contains(action, " ") {
			t.Fatalf("teaching action %q is not a typed verb", action)
		}
	}
	for _, notTeaching := range []string{operatorActionGiveDirection, operatorActionLetHiveDecide, operatorActionWatch, operatorActionHold, operatorActionReroute} {
		if standingRulesTeachingActions[notTeaching] {
			t.Fatalf("%q must not teach a standing rule", notTeaching)
		}
	}
}

func TestStandingRulesAdoptNowTeachesAndOwnerOnly(t *testing.T) {
	if !standingRulesTeachingActions[operatorActionAdoptNow] {
		t.Fatal("adopt-now is decided through the same endpoint as adopt and must teach")
	}
	s := standingRulesTestServer(t, "")
	row := StageTrackerItem{Repo: "testorg/testrepo", Number: 7, Kind: "issue", Author: "someone"}
	swapStandingRulesSeams(t, row, func(repoFull string, number int) (string, string, []string, error) {
		return "someone", "COLLABORATOR", nil, nil
	})
	// A writer who is not an owner is kept as history, never as evidence.
	s.noteStandingRuleDecision("testorg/testrepo", 7, operatorActionAdoptNow, "writer", operatorActionOutcomeApplied)
	if _, decisions := s.standingRules().List(); decisions != 1 {
		t.Fatalf("decisions = %d, want 1", decisions)
	}
}

func TestStandingRulesCachedRowNeverBuilds(t *testing.T) {
	s := standingRulesTestServer(t, "")
	if _, ok := s.standingRulesCachedRow("testorg/testrepo", 7); ok {
		t.Fatal("an empty cache produced a row")
	}
	s.stageTrackerCacheMu.Lock()
	s.stageTrackerCache.items = []StageTrackerItem{{Repo: "TestOrg/TestRepo", Number: 7}}
	s.stageTrackerCache.stale = true
	s.stageTrackerCacheMu.Unlock()
	if it, ok := s.standingRulesCachedRow("testorg/testrepo", 7); !ok || it.Number != 7 {
		t.Fatalf("a stale cached row was not found: %+v %v", it, ok)
	}
}

func TestStandingRuleOwnerReversalTakesDecisionBack(t *testing.T) {
	s := standingRulesTestServer(t, "")
	s.deps.Config.Dashboard.AuthorizedUsers = append(s.deps.Config.Dashboard.AuthorizedUsers, "boss:owner")
	row := StageTrackerItem{Repo: "testorg/testrepo", Number: 7, Kind: "issue", Author: "someone"}
	swapStandingRulesSeams(t, row, func(repoFull string, number int) (string, string, []string, error) {
		return "someone", "COLLABORATOR", nil, nil
	})
	taken := func() bool {
		data, err := os.ReadFile(standingRulesPath)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(string(data), `"taken_back": true`)
	}
	s.noteStandingRuleDecision("testorg/testrepo", 7, operatorActionApprove, "boss", operatorActionOutcomeApplied)
	// A non-owner's reversal does not take an owner's decision back.
	s.noteStandingRuleDecision("testorg/testrepo", 7, operatorActionHold, "writer", operatorActionOutcomeApplied)
	if taken() {
		t.Fatal("a non-owner's reversal took a decision back")
	}
	s.noteStandingRuleDecision("testorg/testrepo", 7, operatorActionHold, "boss", operatorActionOutcomeApplied)
	if !taken() {
		t.Fatal("the owner's reversal did not mark the decision taken back")
	}
	if _, n := s.standingRules().List(); n != 1 {
		t.Fatalf("decisions = %d; a reversal must not add to the log", n)
	}
}
