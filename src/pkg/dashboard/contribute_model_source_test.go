package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// contribute_model_source_test.go - hivecommons/hive#23356 (hub child
// #23359): the relay reports where its model came from (model_source:
// observed, configured, router_alias, unknown) and, for a router alias, the
// upstream model it recorded (resolved_model). The hub stores both and never
// infers either.

func TestNormalizeModelSource(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"observed", modelSourceObserved},
		{"configured", modelSourceConfigured},
		{"router_alias", modelSourceRouterAlias},
		{"unknown", modelSourceUnknown},
		{"", modelSourceUnknown},
		{" Router_Alias ", modelSourceRouterAlias},
		{"guessed", modelSourceUnknown},
		{"<script>", modelSourceUnknown},
	} {
		if got := normalizeModelSource(tc.in); got != tc.want {
			t.Errorf("normalizeModelSource(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if got := sanitizeModelSource(tc.in); got != tc.want {
			t.Errorf("sanitizeModelSource(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSanitizeResolvedModelOnlyForRouterAlias(t *testing.T) {
	for _, src := range []string{modelSourceObserved, modelSourceConfigured, modelSourceUnknown, ""} {
		if got := sanitizeResolvedModel(src, "gpt-6.1-terra"); got != "" {
			t.Errorf("source %q kept resolved_model %q", src, got)
		}
	}
	if got := sanitizeResolvedModel(modelSourceRouterAlias, "gpt-6.1-terra"); got != "gpt-6.1-terra" {
		t.Errorf("router_alias resolved_model = %q", got)
	}
	long := strings.Repeat("a", 5000)
	if got := sanitizeResolvedModel(modelSourceRouterAlias, long); len(got) >= len(long) {
		t.Errorf("resolved_model not bounded: %d bytes", len(got))
	}
}

func authWithModelSource(t *testing.T, s *Server, ts *httptest.Server, username, source, resolved string, status ...string) (*websocket.Conn, map[string]string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/register", strings.NewReader(`{"github_username":"`+username+`"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	var reg map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &reg); err != nil {
		t.Fatalf("register decode: %v", err)
	}
	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	readMsg(t, conn) // auth_challenge
	msg := WSMessage{
		Type: "auth_response", RegistrationToken: reg["registration_token"],
		CLIBackend: "omp", Model: "9router/hive-free",
		ModelSource: source, ResolvedModel: resolved,
	}
	if len(status) > 0 {
		msg.ResolvedModelStatus = status[0]
	}
	conn.WriteJSON(msg)
	readMsg(t, conn) // auth_ok
	return conn, reg
}

func TestAuthResponseStoresModelSource(t *testing.T) {
	for _, tc := range []struct {
		source, resolved       string
		wantSource, wantResolv string
	}{
		{modelSourceRouterAlias, "gpt-6.1-terra", modelSourceRouterAlias, "gpt-6.1-terra"},
		{modelSourceObserved, "gpt-6.1-terra", modelSourceObserved, ""},
		{"", "gpt-6.1-terra", modelSourceUnknown, ""},
		{"confident", "gpt-6.1-terra", modelSourceUnknown, ""},
	} {
		s, ts := setupWSTest(t)
		conn, reg := authWithModelSource(t, s, ts, "modelsrc-"+strings.ToLower(tc.source)+"x", tc.source, tc.resolved)
		holder := mustConn(t, s.contributeHub, reg["contributor_id"])
		holder.mu.Lock()
		gotSrc, gotRes := holder.modelSource, holder.resolvedModel
		profSrc, profRes := holder.profile.ModelSource, holder.profile.ResolvedModel
		holder.mu.Unlock()
		if gotSrc != tc.wantSource || gotRes != tc.wantResolv || profSrc != tc.wantSource || profRes != tc.wantResolv {
			t.Errorf("sent %q/%q: conn %q/%q profile %q/%q, want %q/%q", tc.source, tc.resolved, gotSrc, gotRes, profSrc, profRes, tc.wantSource, tc.wantResolv)
		}
		conn.Close()
		ts.Close()
	}
}

func TestFleetExposesModelSource(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	conn, _ := authWithModelSource(t, s, ts, "fleetmodelsrc", modelSourceRouterAlias, "gpt-6.1-terra")
	defer conn.Close()

	req := httptest.NewRequest(http.MethodGet, "/api/contribute/fleet", nil)
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	fleet := w.Body.String()
	for _, want := range []string{`"model_source":"router_alias"`, `"resolved_model":"gpt-6.1-terra"`} {
		if !strings.Contains(fleet, want) {
			t.Errorf("fleet snapshot lacks %s: %s", want, fleet)
		}
	}
}

// hivecommons/hive#25034: a relay that reports why its LiteLLM /model/info
// lookup did not resolve the alias gets that status stored on the live
// connection and the profile, and served back by the fleet snapshot and the
// contributors API — so an unresolved router alias is diagnosable without
// access to the proxy. The status is kept only for a router_alias, like
// resolved_model itself.
func TestAuthResponseStoresResolvedModelStatus(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	conn, reg := authWithModelSource(t, s, ts, "modelstatus", modelSourceRouterAlias, "", "http_403")
	defer conn.Close()

	holder := mustConn(t, s.contributeHub, reg["contributor_id"])
	holder.mu.Lock()
	gotStatus, profStatus := holder.resolvedModelStatus, holder.profile.ResolvedModelStatus
	holder.mu.Unlock()
	if gotStatus != "http_403" || profStatus != "http_403" {
		t.Fatalf("conn/profile status = %q/%q, want http_403/http_403", gotStatus, profStatus)
	}

	fleet := httptest.NewRequest(http.MethodGet, "/api/contribute/fleet", nil)
	fw := httptest.NewRecorder()
	s.mux.ServeHTTP(fw, fleet)
	if want := `"resolved_model_status":"http_403"`; !strings.Contains(fw.Body.String(), want) {
		t.Errorf("fleet snapshot lacks %s: %s", want, fw.Body.String())
	}

	cw := httptest.NewRecorder()
	s.mux.ServeHTTP(cw, httptest.NewRequest(http.MethodGet, "/api/contributors", nil))
	if want := `"resolved_model_status":"http_403"`; !strings.Contains(cw.Body.String(), want) {
		t.Errorf("contributors API lacks %s: %s", want, cw.Body.String())
	}
}

// A status reported beside a source that is not router_alias is dropped, the
// same rule resolved_model follows: a direct-provider model never carries
// lookup diagnostics.
func TestResolvedModelStatusOnlyForRouterAlias(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	conn, reg := authWithModelSource(t, s, ts, "modelstatusother", modelSourceObserved, "", "http_403")
	defer conn.Close()

	holder := mustConn(t, s.contributeHub, reg["contributor_id"])
	holder.mu.Lock()
	gotStatus, profStatus := holder.resolvedModelStatus, holder.profile.ResolvedModelStatus
	holder.mu.Unlock()
	if gotStatus != "" || profStatus != "" {
		t.Fatalf("non-router_alias status = %q/%q, want empty", gotStatus, profStatus)
	}
}

// A terminal frame's status travels through the same guard that preserves
// recorded response evidence (hivecommons/hive#25034): the frame names why
// the proxy lookup did not resolve, not which upstream served, so the
// resolved model an earlier frame recorded survives while the status lands
// on the connection, the profile and the booked run.
func TestTerminalFrameStatusPreservesRecordedEvidence(t *testing.T) {
	for _, tc := range []struct {
		name         string
		authStatus   string
		frameStatus  string
		wantResolved string
		wantStatus   string
	}{
		{"status lands beside preserved evidence", "", "http_403", "gpt-6.1-terra", "http_403"},
		{"status updates on change", "http_403", "alias_ambiguous", "gpt-6.1-terra", "alias_ambiguous"},
	} {
		path := scratchRunLog(t)
		s, ts := setupWSTest(t)
		user := "terminalmodelstatus"
		conn, reg := authWithModelSource(t, s, ts, user, modelSourceRouterAlias, "gpt-6.1-terra", tc.authStatus)
		holder := mustConn(t, s.contributeHub, reg["contributor_id"])
		holder.mu.Lock()
		holder.currentTask = &WSTaskAssign{TaskID: "t-status-alias", Kind: "issue", Repo: "acme/widgets", Number: 1}
		holder.mu.Unlock()
		if err := conn.WriteJSON(WSMessage{
			Type: "task_complete", Result: "completed", TaskID: "t-status-alias",
			ModelSource: modelSourceRouterAlias, ResolvedModelStatus: tc.frameStatus,
		}); err != nil {
			t.Fatalf("%s: send task_complete: %v", tc.name, err)
		}
		var rec *TaskRunRecord
		waitFor(t, func() bool {
			recs, err := readTaskRunsForUser(path, user, time.Hour, 10)
			if err != nil {
				return false
			}
			for i := range recs {
				if recs[i].TaskID == "t-status-alias" {
					rec = &recs[i]
					return true
				}
			}
			return false
		}, "status run record")
		holder.mu.Lock()
		gotStatus, profStatus, profResolved := holder.resolvedModelStatus, holder.profile.ResolvedModelStatus, holder.profile.ResolvedModel
		holder.mu.Unlock()
		if gotStatus != tc.wantStatus || profStatus != tc.wantStatus {
			t.Errorf("%s: conn/profile status = %q/%q, want %q", tc.name, gotStatus, profStatus, tc.wantStatus)
		}
		if profResolved != tc.wantResolved || rec.ResolvedModel != tc.wantResolved {
			t.Errorf("%s: recorded evidence not preserved: profile %q run %q, want %q", tc.name, profResolved, rec.ResolvedModel, tc.wantResolved)
		}
		if rec.ResolvedModelStatus != tc.wantStatus {
			t.Errorf("%s: booked status = %q, want %q", tc.name, rec.ResolvedModelStatus, tc.wantStatus)
		}
		conn.Close()
		ts.Close()
	}
}

func TestTaskRunRecordModelSourceRoundTrip(t *testing.T) {
	in := TaskRunRecord{Model: "9router/hive-free", ModelSource: modelSourceRouterAlias, ResolvedModel: "gpt-6.1-terra", ResolvedModelStatus: "http_403"}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out TaskRunRecord
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out.ModelSource != in.ModelSource || out.ResolvedModel != in.ResolvedModel || out.ResolvedModelStatus != in.ResolvedModelStatus {
		t.Errorf("round trip = %q/%q/%q", out.ModelSource, out.ResolvedModel, out.ResolvedModelStatus)
	}
	legacy, _ := json.Marshal(TaskRunRecord{Model: "m"})
	if strings.Contains(string(legacy), "model_source") || strings.Contains(string(legacy), "resolved_model") {
		t.Errorf("legacy record gained fields: %s", legacy)
	}
}

// A run that fails through a router alias must carry the same provenance the
// completed and abandoned records do, or run history shows the alias alone.
func TestFailedTaskRunRecordCarriesModelSource(t *testing.T) {
	path := scratchRunLog(t)
	s, ts := setupWSTest(t)
	defer ts.Close()
	const user = "failedmodelsrc"
	conn, reg := authWithModelSource(t, s, ts, user, modelSourceRouterAlias, "gpt-6.1-terra")
	defer conn.Close()

	holder := mustConn(t, s.contributeHub, reg["contributor_id"])
	holder.mu.Lock()
	holder.currentTask = &WSTaskAssign{TaskID: "t-failed-alias", Kind: "issue", Repo: "acme/widgets", Number: 1}
	holder.mu.Unlock()
	if err := conn.WriteJSON(WSMessage{Type: "task_failed", TaskID: "t-failed-alias", Reason: "tests failed"}); err != nil {
		t.Fatalf("send task_failed: %v", err)
	}

	var rec *TaskRunRecord
	waitFor(t, func() bool {
		recs, err := readTaskRunsForUser(path, user, time.Hour, 10)
		if err != nil {
			return false
		}
		for i := range recs {
			if recs[i].TaskID == "t-failed-alias" {
				rec = &recs[i]
				return true
			}
		}
		return false
	}, "failed run record")
	if rec.Outcome != outcomeFailed {
		t.Fatalf("outcome = %q, want %q", rec.Outcome, outcomeFailed)
	}
	if rec.ModelSource != modelSourceRouterAlias || rec.ResolvedModel != "gpt-6.1-terra" {
		t.Errorf("failed run record provenance = %q/%q, want %q/%q", rec.ModelSource, rec.ResolvedModel, modelSourceRouterAlias, "gpt-6.1-terra")
	}
}

// A terminal frame's provenance wins over the state the last progress tick
// left behind: the router read the relay forced at completion names the
// upstream that actually served this task, and the booked run must say so.
// A terminal frame with no source at all (an older relay) changes nothing,
// and neither does one that names the current source with no resolved
// model (a relay with no upstream known yet): the resolved model an
// earlier progress frame recorded survives both.
func TestTerminalFrameModelSourceBooked(t *testing.T) {
	for _, tc := range []struct {
		name         string
		frame        WSMessage
		wantOutcome  string
		wantResolved string
	}{
		{"complete carries proxy config", WSMessage{Type: "task_complete", Result: "completed", ModelSource: modelSourceRouterAlias, ResolvedModel: "openai/glm-5.3", ResolvedModelSource: "proxy_config"}, outcomeCompleted, "openai/glm-5.3"},
		{"complete carries terminal resolved", WSMessage{Type: "task_complete", Result: "completed", ModelSource: modelSourceRouterAlias, ResolvedModel: "deepseek-v4"}, outcomeCompleted, "deepseek-v4"},
		{"failed carries terminal resolved", WSMessage{Type: "task_failed", Reason: "tests failed", ModelSource: modelSourceRouterAlias, ResolvedModel: "deepseek-v4"}, outcomeFailed, "deepseek-v4"},
		{"failed without a source keeps earlier state", WSMessage{Type: "task_failed", Reason: "tests failed"}, outcomeFailed, "gpt-6.1-terra"},
		{"complete with source but no resolved keeps earlier resolved", WSMessage{Type: "task_complete", Result: "completed", ModelSource: modelSourceRouterAlias}, outcomeCompleted, "gpt-6.1-terra"},
		{"failed with source but no resolved keeps earlier resolved", WSMessage{Type: "task_failed", Reason: "tests failed", ModelSource: modelSourceRouterAlias}, outcomeFailed, "gpt-6.1-terra"},
	} {
		path := scratchRunLog(t)
		s, ts := setupWSTest(t)
		user := "terminalmodelsrc"
		conn, reg := authWithModelSource(t, s, ts, user, modelSourceRouterAlias, "gpt-6.1-terra")
		holder := mustConn(t, s.contributeHub, reg["contributor_id"])
		holder.mu.Lock()
		holder.currentTask = &WSTaskAssign{TaskID: "t-terminal-alias", Kind: "issue", Repo: "acme/widgets", Number: 1}
		holder.mu.Unlock()
		frame := tc.frame
		frame.TaskID = "t-terminal-alias"
		if err := conn.WriteJSON(frame); err != nil {
			t.Fatalf("%s: send %s: %v", tc.name, frame.Type, err)
		}
		var rec *TaskRunRecord
		waitFor(t, func() bool {
			recs, err := readTaskRunsForUser(path, user, time.Hour, 10)
			if err != nil {
				return false
			}
			for i := range recs {
				if recs[i].TaskID == "t-terminal-alias" {
					rec = &recs[i]
					return true
				}
			}
			return false
		}, "terminal run record")
		if rec.Outcome != tc.wantOutcome {
			t.Fatalf("%s: outcome = %q, want %q", tc.name, rec.Outcome, tc.wantOutcome)
		}
		if rec.ResolvedModelSource != tc.frame.ResolvedModelSource {
			t.Errorf("%s: booked resolution source = %q, want %q", tc.name, rec.ResolvedModelSource, tc.frame.ResolvedModelSource)
		}
		if rec.ModelSource != modelSourceRouterAlias || rec.ResolvedModel != tc.wantResolved {
			t.Errorf("%s: booked provenance = %q/%q, want %q/%q", tc.name, rec.ModelSource, rec.ResolvedModel, modelSourceRouterAlias, tc.wantResolved)
		}
		conn.Close()
		ts.Close()
	}
}

// A stale-generation terminal frame is refused before any mutation: its
// provenance must not overwrite the live contributor the new owner is
// working through (#23828 gap 2, the #2568 Gate's "checked before any
// mutation" contract). Driven synchronously through the handlers, so the
// assertion is on state immediately after the refused frame.
func TestTerminalFrameStaleGenerationDoesNotOverwriteProvenance(t *testing.T) {
	for _, frame := range []WSMessage{
		{Type: "task_complete", Result: "completed"},
		{Type: "task_failed", Reason: "tests failed"},
	} {
		s, ts := setupWSTest(t)
		conn, reg := authWithModelSource(t, s, ts, "staleterminal", modelSourceRouterAlias, "gpt-6.1-terra")
		holder := mustConn(t, s.contributeHub, reg["contributor_id"])
		holder.mu.Lock()
		holder.currentTask = &WSTaskAssign{TaskID: "t-stale-terminal", Kind: "issue", Repo: "acme/widgets", Number: 1}
		holder.currentTaskGen = 9
		holder.sawTaskGen = true
		holder.mu.Unlock()

		frame.TaskID = "t-stale-terminal"
		frame.TaskGen = 3
		frame.ModelSource = modelSourceRouterAlias
		frame.ResolvedModel = "deepseek-v4"
		sess := &wsSession{h: s.contributeHub, contributor: holder}
		if frame.Type == "task_complete" {
			sess.handleTaskComplete(frame)
		} else {
			sess.handleTaskFailed(frame)
		}

		holder.mu.Lock()
		gotSource, gotResolved := holder.modelSource, holder.resolvedModel
		profSource, profResolved := holder.profile.ModelSource, holder.profile.ResolvedModel
		held := holder.currentTask
		holder.mu.Unlock()
		if gotSource != modelSourceRouterAlias || gotResolved != "gpt-6.1-terra" ||
			profSource != modelSourceRouterAlias || profResolved != "gpt-6.1-terra" {
			t.Fatalf("%s stale-gen frame overwrote provenance: conn %q/%q profile %q/%q, want router_alias/gpt-6.1-terra",
				frame.Type, gotSource, gotResolved, profSource, profResolved)
		}
		if held == nil || held.TaskID != "t-stale-terminal" {
			t.Fatalf("%s stale-gen frame disturbed the held task: %+v", frame.Type, held)
		}
		conn.Close()
		ts.Close()
	}
}

// A fix-pr task_failed settles in the fix queue, not the primary run
// ledger: the recorded decision (hivecommons/hive#23828 criterion 4,
// review 6327434021 on #23831) is that fix-pr settlements stay
// activity-only, because one dispatch can cover several PRs and a
// finished attempt proves neither CI nor merge. The terminal frame's
// provenance must still be applied before that branch runs, so the
// contributor's later activity lines name the upstream that actually
// served the fix; a frame with no source (an older relay) keeps the
// prior state. Neither case writes a TaskRunRecord for the fix task.
func TestFixPRTerminalFailureModelSourceNoRunRecord(t *testing.T) {
	run := func(user string, frame WSMessage, wantResolved string) {
		path := scratchRunLog(t)
		s, ts := setupWSTest(t)
		conn, reg := authWithModelSource(t, s, ts, user, modelSourceRouterAlias, "gpt-6.1-terra")
		defer ts.Close()
		holder := mustConn(t, s.contributeHub, reg["contributor_id"])
		defer conn.Close()
		const fixTaskID = "t-fixpr-terminal-alias"
		holder.mu.Lock()
		if holder.fixTasks == nil {
			holder.fixTasks = map[string]*WSTaskAssign{}
		}
		if holder.fixTasksAt == nil {
			holder.fixTasksAt = map[string]time.Time{}
		}
		holder.fixTasks[fixTaskID] = &WSTaskAssign{
			TaskID: fixTaskID, Kind: taskKindFixPR, Repo: "acme/widgets", Number: 7,
			FixPRs: []WSFixPR{{Repo: "acme/widgets", Number: 7}},
		}
		holder.fixTasksAt[fixTaskID] = time.Now()
		holder.mu.Unlock()

		if err := conn.WriteJSON(frame); err != nil {
			t.Fatalf("%s: send %s: %v", user, frame.Type, err)
		}
		waitFor(t, func() bool {
			holder.mu.Lock()
			defer holder.mu.Unlock()
			_, held := holder.fixTasks[fixTaskID]
			return !held && holder.modelSource == modelSourceRouterAlias && holder.resolvedModel == wantResolved
		}, "fix-pr task settled with terminal provenance")

		holder.mu.Lock()
		profSrc, profRes := holder.profile.ModelSource, holder.profile.ResolvedModel
		holder.mu.Unlock()
		if profSrc != modelSourceRouterAlias || profRes != wantResolved {
			t.Errorf("%s: profile provenance = %q/%q, want %q/%q", user, profSrc, profRes, modelSourceRouterAlias, wantResolved)
		}

		// No run record may exist once the frame is fully handled. Frames
		// dispatch sequentially on the read loop, so round-tripping a
		// ping past the task_failed proves its handler has returned
		// (and with it any run-ledger write it would have made) — a
		// deterministic barrier, not a fixed sleep.
		if err := conn.WriteJSON(WSMessage{Type: "ping", Seq: 4242}); err != nil {
			t.Fatalf("%s: send ping barrier: %v", user, err)
		}
		for i := 0; ; i++ {
			if i > 100 {
				t.Fatalf("%s: pong barrier never answered", user)
			}
			if got := readMsg(t, conn); got.Type == "pong" && got.Seq == 4242 {
				break
			}
		}
		recs, err := readTaskRunsForUser(path, user, time.Hour, 10)
		if err != nil {
			t.Fatalf("%s: read run log: %v", user, err)
		}
		for i := range recs {
			if recs[i].TaskID == fixTaskID {
				t.Fatalf("%s: fix-pr settlement wrote a TaskRunRecord for %s", user, fixTaskID)
			}
		}
	}
	run("fixprterminalmodelsrc", WSMessage{
		Type: "task_failed", TaskID: "t-fixpr-terminal-alias", Reason: "tests failed",
		ModelSource: modelSourceRouterAlias, ResolvedModel: "deepseek-v4",
	}, "deepseek-v4")
	run("fixprterminalkeepprior", WSMessage{
		Type: "task_failed", TaskID: "t-fixpr-terminal-alias", Reason: "tests failed",
	}, "gpt-6.1-terra")
}

// The fix-pr terminal path (#23828's live failure): a fix settlement writes
// no run-ledger record (the documented decision in recordFixTaskFinished),
// but the terminal frame's provenance must land on the live
// contributor/profile and in the activity snapshot the settlement records,
// and the fix task must settle.
func TestFixTaskTerminalFrameProvenanceInActivitySnapshot(t *testing.T) {
	hub, c, fix, _, _ := spawnedFixForDecline(t)
	c.mu.Lock()
	c.modelSource, c.resolvedModel = modelSourceRouterAlias, "gpt-6.1-terra"
	c.profile.ModelSource, c.profile.ResolvedModel = modelSourceRouterAlias, "gpt-6.1-terra"
	c.mu.Unlock()

	(&wsSession{h: hub, contributor: c}).handleTaskComplete(WSMessage{
		Type: "task_complete", TaskID: fix.TaskID,
		ModelSource: modelSourceRouterAlias, ResolvedModel: "deepseek-v4",
	})

	c.mu.Lock()
	gotSource, gotResolved := c.modelSource, c.resolvedModel
	profSource, profResolved := c.profile.ModelSource, c.profile.ResolvedModel
	_, held := c.fixTasks[fix.TaskID]
	c.mu.Unlock()
	if gotSource != modelSourceRouterAlias || gotResolved != "deepseek-v4" ||
		profSource != modelSourceRouterAlias || profResolved != "deepseek-v4" {
		t.Fatalf("fix terminal provenance = conn %q/%q profile %q/%q, want router_alias/deepseek-v4",
			gotSource, gotResolved, profSource, profResolved)
	}
	if held {
		t.Fatal("fix task still held after its terminal frame")
	}

	hub.activityMu.Lock()
	var snap *ActivityEntry
	for i := range hub.activity {
		if hub.activity[i].Username == "bob" && hub.activity[i].Action == activityFixAttemptFinished {
			snap = &hub.activity[i]
		}
	}
	hub.activityMu.Unlock()
	if snap == nil {
		t.Fatal("no finished-fix activity entry recorded")
	}
	if snap.ModelSource != modelSourceRouterAlias || snap.ResolvedModel != "deepseek-v4" {
		t.Fatalf("fix activity snapshot provenance = %q/%q, want router_alias/deepseek-v4", snap.ModelSource, snap.ResolvedModel)
	}
}

func TestModelSourceLabel(t *testing.T) {
	cases := []struct {
		name, model, source, resolved, status, want string
	}{
		{"alias unresolved", "9router/hive-free", "router_alias", "", "", "9router/hive-free · real model unknown"},
		{"alias resolved", "9router/hive-free", "router_alias", "gpt-5.6-terra", "", "9router/hive-free → gpt-5.6-terra"},
		{"alias source case and space", "r/x", " Router_Alias ", " up ", "", "r/x → up"},
		{"alias unresolved with http status", "team/glm", "router_alias", "", "http_403", "team/glm · real model unknown (their LiteLLM proxy refused the lookup)"},
		{"alias unresolved no key", "team/glm", "router_alias", "", "no_key", "team/glm · real model unknown (no LiteLLM key was set for the lookup)"},
		{"alias unresolved ambiguous", "team/glm", "router_alias", "", "alias_ambiguous", "team/glm · real model unknown (this alias spreads requests over several models)"},
		{"alias unresolved unknown status", "team/glm", "router_alias", "", "something_new", "team/glm · real model unknown (unrecognized lookup result something_new)"},
		{"alias unresolved other http status", "team/glm", "router_alias", "", "http_500", "team/glm · real model unknown (their LiteLLM proxy returned error 500)"},
		{"alias unresolved not litellm", "team/glm", "router_alias", "", "not_litellm", "team/glm · real model unknown"},
		{"alias unresolved ok without upstream", "team/glm", "router_alias", "", "ok", "team/glm · real model unknown"},
		{"status ignored once resolved", "team/glm", "router_alias", "openai/glm-5.3", "http_403", "team/glm → openai/glm-5.3"},
		{"status ignored for observed", "gpt-5.6-terra", "observed", "", "http_403", "gpt-5.6-terra"},
		{"observed", "gpt-5.6-terra", "observed", "", "", "gpt-5.6-terra"},
		{"observed ignores resolved", "gpt-5.6-terra", "observed", "other", "", "gpt-5.6-terra"},
		{"configured", "m", "configured", "", "", "m"},
		{"unknown", "m", "unknown", "", "", "m · model source unknown"},
		{"absent", "m", "", "", "", "m"},
		{"unrecognized", "m", "bogus", "x", "", "m · model source unknown"},
		{"no model", "", "router_alias", "x", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := modelSourceLabel(tc.model, tc.source, tc.resolved, tc.status); got != tc.want {
				t.Errorf("modelSourceLabel(%q, %q, %q, %q) = %q, want %q", tc.model, tc.source, tc.resolved, tc.status, got, tc.want)
			}
		})
	}
}

// TestCCModelWithSource_Behaviour runs the real fleet-card/history/feed model
// renderer and checks it agrees with the Go modelSourceLabel table.
func TestCCModelWithSource_Behaviour(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	page := renderContributePage(t)
	script := extractJSFunc(t, page, "function esc(s){") + "\n" +
		jsFunc(t, page, "ccModelWithSource") + "\n" +
		jsFunc(t, page, "ccModelStatusPhrase") + "\n" +
		jsFunc(t, page, "ccModelStatusTip") + "\n" +
		jsFunc(t, page, "ccEffortWithSource") + "\n" +
		jsFunc(t, page, "ccFormatLoadout") + "\n" +
		jsFunc(t, page, "ccAdvisorLabel") + "\n" +
		jsFunc(t, page, "ccPrewalkLabel") + `
const out = {
  unresolved: ccModelWithSource({model: '9router/hive-free', model_source: 'router_alias'}),
  resolved: ccModelWithSource({model: '9router/hive-free', model_source: 'router_alias', resolved_model: 'gpt-5.6-terra'}),
  proxyFleet: ccModelWithSource({model: 'team/glm', model_source: 'router_alias', resolved_model: 'openai/glm-5.3', resolved_model_source: 'proxy_config'}),
  proxyActivity: ccFormatLoadout({cli: 'litellm', model: 'team/glm', model_source: 'router_alias', resolved_model: 'openai/glm-5.3', resolved_model_source: 'proxy_config'}, 'ref'),
  observed: ccModelWithSource({model: 'gpt-5.6-terra', model_source: 'observed', resolved_model: 'x'}),
  configured: ccModelWithSource({model: 'm', model_source: 'configured'}),
  unknown: ccModelWithSource({model: 'm', model_source: 'unknown'}),
  absent: ccModelWithSource({model: 'm'}),
  none: ccModelWithSource({model_source: 'router_alias'}),
  escaped: ccModelWithSource({model: '<b>', model_source: 'router_alias', resolved_model: '"x"'}),
  override: ccModelWithSource({model_source: 'router_alias'}, 'exec'),
  history: ccFormatLoadout({cli: 'omp', model: 'r/a', model_source: 'router_alias', effort: 'high', effort_source: 'observed'}, 'feed-cli'),
  feedUnknown: ccFormatLoadout({cli: 'omp', model: '9router/hive-free', model_source: 'unknown'}, 'ref'),
  statusHttp: ccModelWithSource({model: 'team/glm', model_source: 'router_alias', resolved_model_status: 'http_403'}),
  statusNoKey: ccModelWithSource({model: 'team/glm', model_source: 'router_alias', resolved_model_status: 'no_key'}),
  statusAmbiguous: ccModelWithSource({model: 'team/glm', model_source: 'router_alias', resolved_model_status: 'alias_ambiguous'}),
  statusUnknown: ccModelWithSource({model: 'team/glm', model_source: 'router_alias', resolved_model_status: 'something_new'}),
  statusEscaped: ccModelWithSource({model: 'team/glm', model_source: 'router_alias', resolved_model_status: '<b>'}),
  statusIgnoredWhenResolved: ccModelWithSource({model: 'team/glm', model_source: 'router_alias', resolved_model: 'openai/glm-5.3', resolved_model_status: 'http_403'}),
  feedStatus: ccFormatLoadout({cli: 'litellm', model: 'team/glm', model_source: 'router_alias', resolved_model_status: 'alias_missing'}, 'ref'),
};
console.log(JSON.stringify(out));
`
	raw, err := exec.Command("node", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, raw)
	}
	var got map[string]string
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	want := map[string]string{
		"proxyFleet":    `<span title="LiteLLM alias team/glm, resolved to openai/glm-5.3 from the proxy configuration">glm-5.3 via LiteLLM</span>`,
		"proxyActivity": ` <span class="ref"><span title="LiteLLM alias team/glm, resolved to openai/glm-5.3 from the proxy configuration (backend litellm)">glm-5.3 via LiteLLM</span></span>`,
		"unresolved":    "9router/hive-free &middot; real model unknown",
		"resolved":      "9router/hive-free &rarr; gpt-5.6-terra",
		"observed":      "gpt-5.6-terra",
		"configured":    "m",
		"unknown":       "m &middot; model source unknown",
		"absent":        "m",
		"none":          "",
		"override":      "exec &middot; real model unknown",
		"history":       ` <span class="feed-cli">via omp CLI with r/a &middot; real model unknown (high &middot; observed)</span>`,
		// #23794: a model the relay gave no provenance for is never shown
		// as a concrete model on the feed line.
		"feedUnknown": ` <span class="ref">via omp CLI with 9router/hive-free &middot; model source unknown</span>`,
		// #25034, #25789: an unresolved router alias names why the LiteLLM lookup did not resolve, in plain words and in red, in the fleet card and on the feed line alike.
		"statusHttp":                `team/glm &middot; <span class="cc-model-why" title="This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The hive asked that proxy which model the alias points to, and the proxy refused (HTTP 403), so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: set HIVE_LITELLM_API_KEY to a LiteLLM key that is allowed to read /model/info.">real model unknown (their LiteLLM proxy refused the lookup)</span>`,
		"statusNoKey":               `team/glm &middot; <span class="cc-model-why" title="This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The hive asked that proxy which model the alias points to, and the proxy asked for a key (HTTP 401) but none was set, so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: set HIVE_LITELLM_API_KEY to a LiteLLM key that is allowed to read /model/info.">real model unknown (no LiteLLM key was set for the lookup)</span>`,
		"statusAmbiguous":           `team/glm &middot; <span class="cc-model-why" title="This name is an alias set up in the contributor&#39;s own LiteLLM proxy. That proxy spreads this alias over more than one model, so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: point the alias at a single model if runs should be credited to it.">real model unknown (this alias spreads requests over several models)</span>`,
		"statusUnknown":             `team/glm &middot; <span class="cc-model-why" title="This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The relay reported a lookup result this dashboard does not recognize (something_new), so this run isn&#39;t credited to any specific model.">real model unknown (unrecognized lookup result something_new)</span>`,
		"statusEscaped":             `team/glm &middot; <span class="cc-model-why" title="This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The relay reported a lookup result this dashboard does not recognize (&lt;b&gt;), so this run isn&#39;t credited to any specific model.">real model unknown (unrecognized lookup result &lt;b&gt;)</span>`,
		"statusIgnoredWhenResolved": "team/glm &rarr; openai/glm-5.3",
		"feedStatus":                ` <span class="ref">via litellm CLI with team/glm &middot; <span class="cc-model-why" title="This name is an alias set up in the contributor&#39;s own LiteLLM proxy. That proxy&#39;s model list has no entry for this alias, so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: make sure the model name the agent uses is a model_name in the proxy&#39;s config.">real model unknown (their proxy doesn&#39;t list this alias)</span></span>`,
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s = %q, want %q", k, got[k], w)
		}
	}
	if strings.Contains(got["escaped"], "<b>") || strings.Contains(got["escaped"], `"x"`) {
		t.Errorf("model not escaped: %q", got["escaped"])
	}
}

// TestCCModelStatusReasonInRed: when the relay says why a LiteLLM alias's
// real model is unknown, the fleet card, run history and Live Activity line
// give that reason in plain words, in red, with a tooltip naming the cause
// and the contributor's fix (hivecommons/hive#25789). ok and not_litellm
// give no reason, so they are not red.
func TestCCModelStatusReasonInRed(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	page := renderContributePage(t)
	if !strings.Contains(page, ".cc-model-why{color:var(--cc-red)}") {
		t.Errorf("contribute page has no .cc-model-why{color:var(--cc-red)} rule")
	}
	script := extractJSFunc(t, page, "function esc(s){") + "\n" +
		jsFunc(t, page, "ccModelWithSource") + "\n" +
		jsFunc(t, page, "ccModelStatusPhrase") + "\n" +
		jsFunc(t, page, "ccModelStatusTip") + `
const out = {};
for (const st of ['ok', 'not_litellm', 'no_endpoint', 'bad_endpoint', 'no_key', 'http_403', 'http_500', 'timeout', 'bad_json', 'error', 'alias_missing', 'alias_ambiguous', 'alias_invalid_upstream']) {
  out[st] = ccModelWithSource({model: 'team/glm', model_source: 'router_alias', resolved_model_status: st});
}
console.log(JSON.stringify(out));
`
	raw, err := exec.Command("node", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, raw)
	}
	var got map[string]string
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	want := map[string]string{
		"ok":                     `team/glm &middot; real model unknown`,
		"not_litellm":            `team/glm &middot; real model unknown`,
		"no_endpoint":            `team/glm &middot; <span class="cc-model-why" title="This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The relay was not told where that proxy is (HIVE_LITELLM_ENDPOINT is not set), so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: set HIVE_LITELLM_ENDPOINT to the proxy&#39;s URL.">real model unknown (the relay wasn&#39;t told where their LiteLLM proxy is)</span>`,
		"bad_endpoint":           `team/glm &middot; <span class="cc-model-why" title="This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The proxy address the relay was given (HIVE_LITELLM_ENDPOINT) is not a plain http(s) URL, so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: set HIVE_LITELLM_ENDPOINT to the proxy&#39;s http:// or https:// URL.">real model unknown (the LiteLLM proxy address is malformed)</span>`,
		"no_key":                 `team/glm &middot; <span class="cc-model-why" title="This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The hive asked that proxy which model the alias points to, and the proxy asked for a key (HTTP 401) but none was set, so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: set HIVE_LITELLM_API_KEY to a LiteLLM key that is allowed to read /model/info.">real model unknown (no LiteLLM key was set for the lookup)</span>`,
		"http_403":               `team/glm &middot; <span class="cc-model-why" title="This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The hive asked that proxy which model the alias points to, and the proxy refused (HTTP 403), so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: set HIVE_LITELLM_API_KEY to a LiteLLM key that is allowed to read /model/info.">real model unknown (their LiteLLM proxy refused the lookup)</span>`,
		"http_500":               `team/glm &middot; <span class="cc-model-why" title="This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The hive asked that proxy which model the alias points to, and the proxy answered with an error (HTTP 500), so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: check that HIVE_LITELLM_ENDPOINT points at the LiteLLM proxy and that HIVE_LITELLM_API_KEY is accepted there.">real model unknown (their LiteLLM proxy returned error 500)</span>`,
		"timeout":                `team/glm &middot; <span class="cc-model-why" title="This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The hive asked that proxy which model the alias points to, and the proxy did not answer in time, so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: check that the proxy at HIVE_LITELLM_ENDPOINT is reachable from the relay.">real model unknown (their LiteLLM proxy didn&#39;t answer in time)</span>`,
		"bad_json":               `team/glm &middot; <span class="cc-model-why" title="This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The hive asked that proxy which model the alias points to, and the answer was not usable JSON, so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: check that HIVE_LITELLM_ENDPOINT points at the LiteLLM proxy itself.">real model unknown (the lookup to their LiteLLM proxy failed)</span>`,
		"error":                  `team/glm &middot; <span class="cc-model-why" title="This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The hive asked that proxy which model the alias points to, and the request failed before the proxy answered, so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: check that the proxy at HIVE_LITELLM_ENDPOINT is reachable from the relay.">real model unknown (the lookup to their LiteLLM proxy failed)</span>`,
		"alias_missing":          `team/glm &middot; <span class="cc-model-why" title="This name is an alias set up in the contributor&#39;s own LiteLLM proxy. That proxy&#39;s model list has no entry for this alias, so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: make sure the model name the agent uses is a model_name in the proxy&#39;s config.">real model unknown (their proxy doesn&#39;t list this alias)</span>`,
		"alias_ambiguous":        `team/glm &middot; <span class="cc-model-why" title="This name is an alias set up in the contributor&#39;s own LiteLLM proxy. That proxy spreads this alias over more than one model, so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: point the alias at a single model if runs should be credited to it.">real model unknown (this alias spreads requests over several models)</span>`,
		"alias_invalid_upstream": `team/glm &middot; <span class="cc-model-why" title="This name is an alias set up in the contributor&#39;s own LiteLLM proxy. That proxy&#39;s entry for this alias names no usable model, so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: set litellm_params.model for this alias to the real model name (64 characters at most).">real model unknown (their proxy lists no usable model for this alias)</span>`,
	}
	for _, k := range []string{"ok", "not_litellm", "no_endpoint", "bad_endpoint", "no_key", "http_403", "http_500", "timeout", "bad_json", "error", "alias_missing", "alias_ambiguous", "alias_invalid_upstream"} {
		if got[k] != want[k] {
			t.Errorf("%s = %q, want %q", k, got[k], want[k])
		}
	}
}
