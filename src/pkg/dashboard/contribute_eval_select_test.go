package dashboard

// contribute_eval_select_test.go — hivecommons/hive#22339: the operator eval
// queue is the lowest priority, goes only to opted-in relays under their cap,
// reaches distinct configurations, retires after enough results, and never
// writes to GitHub.

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// evalTestHub returns the server's own contribute hub with an eval queue in a
// temp file and one served repository with no actionable issues.
func evalTestHub(t *testing.T) (*ContributeWSHub, *Server) {
	t.Helper()
	_, s := covK2Hub(t)
	hub := s.contributeHub
	if hub == nil {
		t.Fatal("RegisterAPI left no contribute hub")
	}
	hub.evalQueue = newEvalQueue(filepath.Join(t.TempDir(), evalQueueFileName))
	// The operator switch gates eval dispatch (hub.contribute_eval_enabled);
	// every test here is a hive that explicitly turned the mode on.
	if s.deps == nil || s.deps.Config == nil {
		t.Fatal("test server has no config")
	}
	s.deps.Config.Hub.ContributeEvalEnabled = true
	s.statusMu.Lock()
	s.status = &StatusPayload{Repos: []FrontendRepo{{Name: "repo1", Full: "myorg/repo1"}}}
	s.statusMu.Unlock()
	return hub, s
}

func evalConn(id, backend, model, effort string, decl *ContributorEvalDeclaration) *ContributorConnection {
	c := &ContributorConnection{
		profile:         &ContributorProfile{GitHubUsername: id, ContributorID: "c-" + id, TrustTier: "contributor"},
		cliBackend:      backend,
		model:           model,
		reasoningEffort: effort,
		lastPong:        time.Now(),
	}
	if decl != nil {
		c.capabilities = &ContributorCapabilities{Eval: decl}
	}
	return c
}

func optIn(maxPerDay int) *ContributorEvalDeclaration {
	return &ContributorEvalDeclaration{OptIn: true, MaxPerDay: maxPerDay}
}

func noProductionWork(h *ContributeWSHub) func(*ContributorConnection) *WSMessage {
	return func(*ContributorConnection) *WSMessage { return h.taskUnavailable(taskUnavailableNoMatchingWork) }
}

func queueOne(t *testing.T, h *ContributeWSHub, number, wanted int) EvalQueueEntry {
	t.Helper()
	added, err := h.evalQueueStore().Enqueue([]EvalQueueEntry{{Repo: "myorg/repo1", Number: number, BaseSHA: "abc1234", WantedConfigurations: wanted}}, "op", time.Now())
	if err != nil || len(added) != 1 {
		t.Fatalf("enqueue: added=%v err=%v", added, err)
	}
	return added[0]
}

func TestEvalSelect_ProductionTaskAlwaysWins(t *testing.T) {
	hub, _ := evalTestHub(t)
	queueOne(t, hub, 101, 2)
	c := evalConn("alice", "claude", "sonnet", "high", optIn(5))

	hub.evalSelectProduction = func(*ContributorConnection) *WSMessage {
		return &WSMessage{Type: "task_assign", TaskID: "ct-myorg/repo1-7-1", Repo: "myorg/repo1", Number: 7}
	}
	got := hub.selectTaskOrEval(c)
	if got == nil || got.Type != "task_assign" || got.Number != 7 {
		t.Fatalf("selectTaskOrEval = %+v, want the production task_assign", got)
	}

	// A refusal that is not "nothing to do" (here a disabled tier) is not an
	// idle relay either: it gets the refusal, never an eval task.
	hub.evalSelectProduction = func(*ContributorConnection) *WSMessage {
		return hub.taskUnavailable(taskUnavailableTierDisabled)
	}
	if got := hub.selectTaskOrEval(c); got == nil || got.Type != "task_unavailable" || got.Reason != taskUnavailableTierDisabled {
		t.Fatalf("selectTaskOrEval = %+v, want the tier_disabled refusal", got)
	}
	for _, e := range hub.evalQueueStore().List() {
		if len(e.Assigned) != 0 {
			t.Fatalf("eval entry assigned while production work or a refusal applied: %+v", e)
		}
	}
	if n := hub.evalQueueStore().dispatchedToday(identityOf(c), time.Now()); n != 0 {
		t.Fatalf("daily eval counter = %d, want 0", n)
	}
}

func TestEvalSelect_WithoutOptInNeverReceivesEval(t *testing.T) {
	hub, _ := evalTestHub(t)
	hub.evalSelectProduction = noProductionWork(hub)
	queueOne(t, hub, 102, 2)

	for name, c := range map[string]*ContributorConnection{
		"no declaration": evalConn("bob", "claude", "sonnet", "high", nil),
		"opt_in false":   evalConn("carol", "claude", "sonnet", "high", &ContributorEvalDeclaration{MaxPerDay: 5}),
		"no model":       evalConn("dave", "claude", "", "high", optIn(5)),
		"role-mode relay": func() *ContributorConnection {
			c := evalConn("erin", "claude", "sonnet", "high", optIn(5))
			c.role = "scanner"
			return c
		}(),
		"quota held": func() *ContributorConnection {
			c := evalConn("frank", "claude", "sonnet", "high", optIn(5))
			c.quotaHeld = true
			return c
		}(),
	} {
		got := hub.selectTaskOrEval(c)
		if got == nil || got.Type != "task_unavailable" || got.Reason != taskUnavailableNoMatchingWork {
			t.Fatalf("%s: selectTaskOrEval = %+v, want the no_matching_work answer unchanged", name, got)
		}
	}
	if e := hub.evalQueueStore().List()[0]; len(e.Assigned) != 0 {
		t.Fatalf("entry assigned to an ineligible relay: %+v", e)
	}
}

func TestEvalSelect_DailyCapIsEnforcedByTheHub(t *testing.T) {
	hub, _ := evalTestHub(t)
	hub.evalSelectProduction = noProductionWork(hub)
	queueOne(t, hub, 103, 2)
	queueOne(t, hub, 104, 2)

	c := evalConn("gina", "claude", "sonnet", "high", optIn(1))
	if got := hub.selectTaskOrEval(c); got == nil || got.Type != evalAssignType {
		t.Fatalf("first ready = %+v, want an eval_assign", got)
	}
	// At the cap: another entry fits this configuration, but none is offered.
	if got := hub.selectTaskOrEval(c); got == nil || got.Type != "task_unavailable" {
		t.Fatalf("ready at cap = %+v, want task_unavailable", got)
	}
	// The hub's own count holds across a reconnect that re-declares the cap
	// and across a hub restart that reloads the queue file.
	reconnected := evalConn("gina", "claude", "sonnet", "high", optIn(1))
	if got := hub.selectTaskOrEval(reconnected); got.Type == evalAssignType {
		t.Fatalf("reconnected relay at cap got %+v", got)
	}
	reloaded := newEvalQueue(hub.evalQueueStore().path)
	if n := reloaded.dispatchedToday(identityOf(c), time.Now()); n != 1 {
		t.Fatalf("reloaded daily count = %d, want 1", n)
	}
	// Opt-in without a cap gets the conservative default of one a day.
	if got := (&ContributorEvalDeclaration{OptIn: true}).dailyCap(); got != evalDefaultDailyCap {
		t.Fatalf("default cap = %d, want %d", got, evalDefaultDailyCap)
	}
	// The window rolls: a day later the relay is under its cap again.
	if _, ok := hub.evalQueueStore().Offer(identityOf(c), evalConfigurationKey(c), 1, time.Now().Add(25*time.Hour)); !ok {
		t.Fatal("relay still capped 25h after its last eval dispatch")
	}
}

func TestEvalSelect_DistinctConfigurationsAndRetirement(t *testing.T) {
	hub, _ := evalTestHub(t)
	hub.evalSelectProduction = noProductionWork(hub)
	entry := queueOne(t, hub, 105, 2)

	a := evalConn("hank", "claude", "sonnet", "high", optIn(5))
	sameConfig := evalConn("ivy", "Claude", "SONNET", "high", optIn(5))
	b := evalConn("jack", "codex", "gpt-5", "medium", optIn(5))
	third := evalConn("kim", "pi", "other", "low", optIn(5))

	got := hub.selectTaskOrEval(a)
	if got == nil || got.Type != evalAssignType || got.EvalID != entry.EvalID || got.BaseSHA != "abc1234" || got.Kind != "eval" {
		t.Fatalf("first configuration got %+v, want eval_assign for %s", got, entry.EvalID)
	}
	if got := hub.selectTaskOrEval(sameConfig); got.Type == evalAssignType {
		t.Fatalf("same configuration on another relay got the entry again: %+v", got)
	}
	if got := hub.selectTaskOrEval(b); got == nil || got.Type != evalAssignType || got.EvalID != entry.EvalID {
		t.Fatalf("second configuration got %+v, want the same entry", got)
	}
	if got := hub.selectTaskOrEval(third); got.Type == evalAssignType {
		t.Fatalf("entry handed past wanted_configurations: %+v", got)
	}

	q := hub.evalQueueStore()
	if _, err := q.RecordResult(entry.EvalID, "pi/other/low", time.Now()); err == nil {
		t.Fatal("result from a configuration the entry never went to was accepted")
	}
	e, err := q.RecordResult(entry.EvalID, evalConfigurationKey(a), time.Now())
	if err != nil || e.retired() {
		t.Fatalf("first result: entry=%+v err=%v, want recorded and still live", e, err)
	}
	if _, err := q.RecordResult(entry.EvalID, evalConfigurationKey(a), time.Now()); err == nil {
		t.Fatal("duplicate result from one configuration was accepted")
	}
	e, err = q.RecordResult(entry.EvalID, evalConfigurationKey(b), time.Now())
	if err != nil || !e.retired() {
		t.Fatalf("second result: entry=%+v err=%v, want retired", e, err)
	}
	if got := hub.selectTaskOrEval(third); got.Type == evalAssignType {
		t.Fatalf("retired entry offered: %+v", got)
	}
	if _, err := q.RecordResult("ev-missing", "x/y/z", time.Now()); err != errEvalEntryNotFound {
		t.Fatalf("unknown eval id err = %v", err)
	}
}

// githubRecorder is a fake GitHub API that answers the read-only base-commit
// lookups and counts every write.
type githubRecorder struct {
	mu     sync.Mutex
	writes []string
	reads  []string
}

func (g *githubRecorder) handler(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		g.writes = append(g.writes, r.Method+" "+r.URL.Path)
	} else {
		g.reads = append(g.reads, r.URL.Path)
	}
	g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/repos/myorg/repo1/issues/5":
		io.WriteString(w, `{"number":5,"state":"open"}`)
	case "/repos/myorg/repo1/issues/6":
		io.WriteString(w, `{"number":6,"state":"closed"}`)
	case "/repos/myorg/repo1/issues/6/events":
		io.WriteString(w, `[{"event":"referenced","commit_id":"1111111"},{"event":"closed","commit_id":"fix0000fix0000"}]`)
	case "/repos/myorg/repo1/git/commits/fix0000fix0000":
		io.WriteString(w, `{"sha":"fix0000fix0000","parents":[{"sha":"base6666base6666"}]}`)
	case "/repos/myorg/repo1":
		io.WriteString(w, `{"full_name":"myorg/repo1","default_branch":"main"}`)
	case "/repos/myorg/repo1/branches/main":
		io.WriteString(w, `{"name":"main","commit":{"sha":"head5555head5555"}}`)
	default:
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"message":"Not Found"}`)
	}
}

func (g *githubRecorder) writeCalls() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.writes...)
}

func TestEvalDispatch_MakesNoGitHubWrites(t *testing.T) {
	hub, s := evalTestHub(t)
	rec := &githubRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(rec.handler))
	t.Cleanup(srv.Close)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	s.deps.GHClient = ghpkg.NewClientForTest(srv.URL, "myorg", []string{"repo1"}, logger)

	// Queue through the operator endpoint, resolving both base commits.
	body, _ := json.Marshal(evalTasksRequest{Tasks: []evalTaskRequest{{Issue: "myorg/repo1#5"}, {Issue: "myorg/repo1#6"}}})
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/eval/tasks", bytes.NewReader(body))
	req.Header.Set("X-Hive-Role", "owner")
	w := httptest.NewRecorder()
	s.handleContributeEvalTasks(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST status = %d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Added []EvalQueueEntry `json:"added"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || len(resp.Added) != 2 {
		t.Fatalf("POST response %s err=%v", w.Body.String(), err)
	}
	if resp.Added[0].BaseSHA != "head5555head5555" {
		t.Fatalf("open issue base_sha = %q, want the default branch head", resp.Added[0].BaseSHA)
	}
	if resp.Added[1].BaseSHA != "base6666base6666" {
		t.Fatalf("merged issue base_sha = %q, want the closing commit's parent", resp.Added[1].BaseSHA)
	}

	// Dispatch through the real production selection: no actionable issue,
	// so the opted-in relay is handed an eval entry.
	c := evalConn("lena", "claude", "sonnet", "high", optIn(3))
	hub.mu.Lock()
	hub.connections["c-lena"] = c
	hub.mu.Unlock()
	got := hub.selectTaskOrEval(c)
	if got == nil || got.Type != evalAssignType {
		t.Fatalf("selectTaskOrEval = %+v, want eval_assign", got)
	}
	c.mu.Lock()
	held := c.currentTask
	c.mu.Unlock()
	if held != nil {
		t.Fatalf("eval dispatch set currentTask %+v; it must hold no claim or lease", held)
	}
	if writes := rec.writeCalls(); len(writes) != 0 {
		t.Fatalf("eval queue and dispatch wrote to GitHub: %v", writes)
	}
}

func TestEvalTasksAPI_RequiresWriteRoleAndValidates(t *testing.T) {
	hub, s := evalTestHub(t)
	hub.evalBaseResolver = nil

	for _, role := range []string{"", "read"} {
		req := httptest.NewRequest(http.MethodPost, "/api/contribute/eval/tasks", strings.NewReader(`{"tasks":[{"issue":"myorg/repo1#1","base_sha":"abc1234"}]}`))
		if role != "" {
			req.Header.Set("X-Hive-Role", role)
		}
		w := httptest.NewRecorder()
		s.handleContributeEvalTasks(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("role %q: status %d, want 403", role, w.Code)
		}
	}
	for _, bad := range []string{
		`{"tasks":[]}`,
		`{"tasks":[{"issue":"myorg/repo1"}]}`,
		`{"tasks":[{"issue":"other/repo#1","base_sha":"abc1234"}]}`,
		`{"tasks":[{"issue":"myorg/repo1#1","base_sha":"not-a-sha"}]}`,
		`{"tasks":[{"issue":"myorg/repo1#1","base_sha":"abc1234","wanted_configurations":99}]}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/contribute/eval/tasks", strings.NewReader(bad))
		req.Header.Set("X-Hive-Role", "read-write")
		w := httptest.NewRecorder()
		s.handleContributeEvalTasks(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("body %s: status %d, want 400", bad, w.Code)
		}
	}

	// An explicit base_sha needs no lookup; a repeat is skipped as a duplicate.
	for i, wantAdded := range []int{1, 0} {
		req := httptest.NewRequest(http.MethodPost, "/api/contribute/eval/tasks", strings.NewReader(`{"tasks":[{"issue":"myorg/repo1#9","base_sha":"ABC1234","wanted_configurations":3}]}`))
		req.Header.Set("X-Hive-Role", "owner")
		w := httptest.NewRecorder()
		s.handleContributeEvalTasks(w, req)
		var resp struct {
			Added []EvalQueueEntry `json:"added"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &resp) != nil || len(resp.Added) != wantAdded {
			t.Fatalf("POST %d: status %d body %s, want %d added", i, w.Code, w.Body.String(), wantAdded)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/contribute/eval/tasks", nil)
	req.Header.Set("X-Hive-Role", "owner")
	w := httptest.NewRecorder()
	s.handleContributeEvalTasks(w, req)
	var list struct {
		Entries []EvalQueueEntry `json:"entries"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &list) != nil || len(list.Entries) != 1 {
		t.Fatalf("GET status %d body %s", w.Code, w.Body.String())
	}
	if e := list.Entries[0]; e.BaseSHA != "abc1234" || e.WantedConfigurations != 3 || e.Repo != "myorg/repo1" || e.Number != 9 {
		t.Fatalf("listed entry %+v", e)
	}
}
