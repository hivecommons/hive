package dashboard

import (
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"regexp"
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
	// #26292: name the refusal instead of stumbling on. A refused handshake
	// (a register that answered "Already registered" with no token, a token
	// the store no longer matches) closes the socket quickly, and the next
	// mustConn lookup then failed with an opaque "no live connection" that
	// said nothing about why the hub said no.
	if got := readMsg(t, conn); got.Type != "auth_ok" {
		conn.Close()
		t.Fatalf("auth %s: expected auth_ok, got %s: %s", username, got.Type, got.Reason)
	}
	return conn, reg
}

// settleReadLoop proves the read loop is idle before the caller moves on:
// since #26207 only the liveness frames (ping/pong) are handled on the read
// goroutine, so a pong for a ping sent after a terminal frame's run record
// was observed proves the read loop has drained — NOT that the terminal
// frame's handler has returned, because that frame runs on the connection's
// worker goroutine (ws_inbox.go). A worker preempted between its run-record
// append and its profile save (both in handleTaskComplete/handleTaskFailed,
// in that order) resumes after a later setupWSTest has switched
// HIVE_CONTRIBUTORS_DIR to a fresh directory; the profile save resolves the
// store through the env var at call time, so it writes the earlier case's
// profile clone — same username, prior contributor id, prior token hash —
// into the fresh directory. The next case's register then answers "Already
// registered" with no token (or the handshake rejects the mismatched hash),
// which reads as a fast, sporadic "no live connection" only on loaded
// runners, where the preemption window is wide enough to hit. What
// serializes that save against the next case's env switch is the subtest
// teardown (hub Close, then waiting for every HandleWS — and with it its
// worker — to unwind) running before t.Setenv restores the previous
// directory: one subtest per case, never a flat loop reusing one username
// (#27022). This barrier covers only what stays on the read loop.
func settleReadLoop(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	const barrierSeq = 4242
	if err := conn.WriteJSON(WSMessage{Type: "ping", Seq: barrierSeq}); err != nil {
		t.Fatalf("send ping barrier: %v", err)
	}
	for i := 0; ; i++ {
		if i > 100 {
			t.Fatalf("pong barrier never answered")
		}
		if got := readMsg(t, conn); got.Type == "pong" && got.Seq == barrierSeq {
			return
		}
	}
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
		// One subtest per case: its cleanups (hub Close, then waiting for
		// every HandleWS — and with it the connection's worker — to unwind)
		// run before the next case points HIVE_CONTRIBUTORS_DIR at a fresh
		// dir. In one flat loop the previous case's task_complete handler
		// could still be between its run-record append and its profile save
		// (settleReadLoop's pong cannot see the worker, see its comment) and
		// save this same user's profile into the next case's dir, whose
		// register then answered "Already registered" with no token
		// (hivecommons/hive#27022, the #26292 window again).
		t.Run(tc.name, func(t *testing.T) {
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
			settleReadLoop(t, conn)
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
		})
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
		// One subtest per case: its cleanups (hub Close, then waiting for every
		// HandleWS to unwind) run before the next case points
		// HIVE_CONTRIBUTORS_DIR at a fresh dir. In one flat loop the previous
		// case's handler could still save this same user's profile into the
		// next case's dir, whose register then answered "Already registered"
		// with no token (hivecommons/hive#27022).
		t.Run(tc.name, func(t *testing.T) {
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
			// The terminal frame's handler may still be between its run-record
			// append and its profile save. This only drains the read loop; the
			// subtest teardown is what waits for the handler before the
			// contributors dir stops being the env dir (#26292).
			settleReadLoop(t, conn)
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
		})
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
		// A subtest per frame, so one connection's teardown finishes before
		// the next re-registers the same user (see TestTerminalFrameModelSourceBooked).
		t.Run(frame.Type, func(t *testing.T) {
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
		})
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

		// No run record may exist once the frame is fully handled. The
		// task_failed handler runs on the connection's worker goroutine
		// (ws_inbox.go), which a ping round-trip does not wait for, so
		// close the socket and wait for HandleWS to return: its
		// stopInbound blocks until the worker has finished the handler,
		// and with it any run-ledger write it would have made.
		conn.Close()
		s.contributeHub.handlers.Wait()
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

	hub.fixPushChecks.Wait() // the row follows the push check (#28095)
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
		{"alias unresolved", "9router/hive-free", "router_alias", "", "", "hive-free · from alias 9router/hive-free"},
		{"alias resolved", "9router/hive-free", "router_alias", "gpt-5.6-terra", "", "9router/hive-free → gpt-5.6-terra"},
		{"alias source case and space", "r/x", " Router_Alias ", " up ", "", "r/x → up"},
		{"alias unresolved with http status", "team/glm", "router_alias", "", "http_403", "glm · from alias team/glm"},
		{"alias unresolved no key", "team/glm", "router_alias", "", "no_key", "glm · from alias team/glm"},
		{"alias unresolved ambiguous", "team/glm", "router_alias", "", "alias_ambiguous", "team/glm · real model unknown (this alias spreads requests over several models)"},
		{"alias unresolved unknown status", "team/glm", "router_alias", "", "something_new", "glm · from alias team/glm"},
		{"alias unresolved other http status", "team/glm", "router_alias", "", "http_500", "glm · from alias team/glm"},
		{"alias unresolved not litellm", "team/glm", "router_alias", "", "not_litellm", "glm · from alias team/glm"},
		{"alias unresolved ok without upstream", "team/glm", "router_alias", "", "ok", "glm · from alias team/glm"},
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
		"proxyActivity": ` <span class="ref"><span class="cc-loadout-model"><span title="LiteLLM alias team/glm, resolved to openai/glm-5.3 from the proxy configuration (backend litellm)">glm-5.3 via LiteLLM</span></span></span>`,
		"unresolved":    `hive-free &middot; <span class="cc-model-alias" title="Model name read from the alias the relay declared; the proxy behind it has not confirmed it. This run isn&#39;t credited to any specific model.">from alias 9router/hive-free</span>`,
		"resolved":      "9router/hive-free &rarr; gpt-5.6-terra",
		"observed":      "gpt-5.6-terra",
		"configured":    "m",
		"unknown":       "m &middot; model source unknown",
		"absent":        "m",
		"none":          "",
		"override":      `exec &middot; <span class="cc-model-alias" title="Model name read from the alias the relay declared; the proxy behind it has not confirmed it. This run isn&#39;t credited to any specific model.">from alias</span>`,
		"history":       ` <span class="feed-cli">via omp CLI with <span class="cc-loadout-model">a &middot; <span class="cc-model-alias" title="Model name read from the alias the relay declared; the proxy behind it has not confirmed it. This run isn&#39;t credited to any specific model.">from alias r/a</span></span> (high &middot; observed)</span>`,
		// #23794: a model the relay gave no provenance for is never shown
		// as a concrete model on the feed line.
		"feedUnknown": ` <span class="ref">via omp CLI with <span class="cc-loadout-model">9router/hive-free &middot; model source unknown</span></span>`,
		// #25034, #25789, #25990: an unresolved router alias reads as the name in the alias, with why the LiteLLM lookup did not resolve in the tooltip, in the fleet card and on the feed line alike; only an alias spread over several models keeps the red reason.
		"statusHttp":                `glm &middot; <span class="cc-model-alias" title="Model name read from the alias the relay declared; the proxy behind it has not confirmed it. This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The hive asked that proxy which model the alias points to, and the proxy refused (HTTP 403), so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: set HIVE_LITELLM_API_KEY to a LiteLLM key that is allowed to read /model/info.">from alias team/glm</span>`,
		"statusNoKey":               `glm &middot; <span class="cc-model-alias" title="Model name read from the alias the relay declared; the proxy behind it has not confirmed it. This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The hive asked that proxy which model the alias points to, and the proxy asked for a key (HTTP 401) but none was set, so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: set HIVE_LITELLM_API_KEY to a LiteLLM key that is allowed to read /model/info.">from alias team/glm</span>`,
		"statusAmbiguous":           `team/glm &middot; <span class="cc-model-why" title="This name is an alias set up in the contributor&#39;s own LiteLLM proxy. That proxy spreads this alias over more than one model, so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: point the alias at a single model if runs should be credited to it.">real model unknown (this alias spreads requests over several models)</span>`,
		"statusUnknown":             `glm &middot; <span class="cc-model-alias" title="Model name read from the alias the relay declared; the proxy behind it has not confirmed it. This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The relay reported a lookup result this dashboard does not recognize (something_new), so this run isn&#39;t credited to any specific model.">from alias team/glm</span>`,
		"statusEscaped":             `glm &middot; <span class="cc-model-alias" title="Model name read from the alias the relay declared; the proxy behind it has not confirmed it. This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The relay reported a lookup result this dashboard does not recognize (&lt;b&gt;), so this run isn&#39;t credited to any specific model.">from alias team/glm</span>`,
		"statusIgnoredWhenResolved": "team/glm &rarr; openai/glm-5.3",
		"feedStatus":                ` <span class="ref">via litellm CLI with <span class="cc-loadout-model">glm &middot; <span class="cc-model-alias" title="Model name read from the alias the relay declared; the proxy behind it has not confirmed it. This name is an alias set up in the contributor&#39;s own LiteLLM proxy. That proxy&#39;s model list has no entry for this alias, so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: make sure the model name the agent uses is a model_name in the proxy&#39;s config.">from alias team/glm</span></span></span>`,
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

// TestCCModelStatusReasonInRed: the tooltip names why a LiteLLM alias has no
// recorded upstream and the contributor's fix (hivecommons/hive#25789). Since
// hivecommons/hive#25990 the line itself reads as the name in the alias,
// muted, for every status but alias_ambiguous, which alone keeps the red
// "real model unknown (why)" because no single name is honest there.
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
		"ok":                     `glm &middot; <span class="cc-model-alias" title="Model name read from the alias the relay declared; the proxy behind it has not confirmed it. This run isn&#39;t credited to any specific model.">from alias team/glm</span>`,
		"not_litellm":            `glm &middot; <span class="cc-model-alias" title="Model name read from the alias the relay declared; the proxy behind it has not confirmed it. This run isn&#39;t credited to any specific model.">from alias team/glm</span>`,
		"no_endpoint":            `glm &middot; <span class="cc-model-alias" title="Model name read from the alias the relay declared; the proxy behind it has not confirmed it. This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The relay was not told where that proxy is (HIVE_LITELLM_ENDPOINT is not set), so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: set HIVE_LITELLM_ENDPOINT to the proxy&#39;s URL.">from alias team/glm</span>`,
		"bad_endpoint":           `glm &middot; <span class="cc-model-alias" title="Model name read from the alias the relay declared; the proxy behind it has not confirmed it. This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The proxy address the relay was given (HIVE_LITELLM_ENDPOINT) is not a plain http(s) URL, so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: set HIVE_LITELLM_ENDPOINT to the proxy&#39;s http:// or https:// URL.">from alias team/glm</span>`,
		"no_key":                 `glm &middot; <span class="cc-model-alias" title="Model name read from the alias the relay declared; the proxy behind it has not confirmed it. This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The hive asked that proxy which model the alias points to, and the proxy asked for a key (HTTP 401) but none was set, so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: set HIVE_LITELLM_API_KEY to a LiteLLM key that is allowed to read /model/info.">from alias team/glm</span>`,
		"http_403":               `glm &middot; <span class="cc-model-alias" title="Model name read from the alias the relay declared; the proxy behind it has not confirmed it. This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The hive asked that proxy which model the alias points to, and the proxy refused (HTTP 403), so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: set HIVE_LITELLM_API_KEY to a LiteLLM key that is allowed to read /model/info.">from alias team/glm</span>`,
		"http_500":               `glm &middot; <span class="cc-model-alias" title="Model name read from the alias the relay declared; the proxy behind it has not confirmed it. This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The hive asked that proxy which model the alias points to, and the proxy answered with an error (HTTP 500), so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: check that HIVE_LITELLM_ENDPOINT points at the LiteLLM proxy and that HIVE_LITELLM_API_KEY is accepted there.">from alias team/glm</span>`,
		"timeout":                `glm &middot; <span class="cc-model-alias" title="Model name read from the alias the relay declared; the proxy behind it has not confirmed it. This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The hive asked that proxy which model the alias points to, and the proxy did not answer in time, so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: check that the proxy at HIVE_LITELLM_ENDPOINT is reachable from the relay.">from alias team/glm</span>`,
		"bad_json":               `glm &middot; <span class="cc-model-alias" title="Model name read from the alias the relay declared; the proxy behind it has not confirmed it. This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The hive asked that proxy which model the alias points to, and the answer was not usable JSON, so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: check that HIVE_LITELLM_ENDPOINT points at the LiteLLM proxy itself.">from alias team/glm</span>`,
		"error":                  `glm &middot; <span class="cc-model-alias" title="Model name read from the alias the relay declared; the proxy behind it has not confirmed it. This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The hive asked that proxy which model the alias points to, and the request failed before the proxy answered, so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: check that the proxy at HIVE_LITELLM_ENDPOINT is reachable from the relay.">from alias team/glm</span>`,
		"alias_missing":          `glm &middot; <span class="cc-model-alias" title="Model name read from the alias the relay declared; the proxy behind it has not confirmed it. This name is an alias set up in the contributor&#39;s own LiteLLM proxy. That proxy&#39;s model list has no entry for this alias, so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: make sure the model name the agent uses is a model_name in the proxy&#39;s config.">from alias team/glm</span>`,
		"alias_ambiguous":        `team/glm &middot; <span class="cc-model-why" title="This name is an alias set up in the contributor&#39;s own LiteLLM proxy. That proxy spreads this alias over more than one model, so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: point the alias at a single model if runs should be credited to it.">real model unknown (this alias spreads requests over several models)</span>`,
		"alias_invalid_upstream": `glm &middot; <span class="cc-model-alias" title="Model name read from the alias the relay declared; the proxy behind it has not confirmed it. This name is an alias set up in the contributor&#39;s own LiteLLM proxy. That proxy&#39;s entry for this alias names no usable model, so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: set litellm_params.model for this alias to the real model name (64 characters at most).">from alias team/glm</span>`,
	}
	for _, k := range []string{"ok", "not_litellm", "no_endpoint", "bad_endpoint", "no_key", "http_403", "http_500", "timeout", "bad_json", "error", "alias_missing", "alias_ambiguous", "alias_invalid_upstream"} {
		if got[k] != want[k] {
			t.Errorf("%s = %q, want %q", k, got[k], want[k])
		}
	}
}

// TestAliasDerivedModel pins the alias parser (hivecommons/hive#25990): the
// final path segment is the display name, everything before it the route,
// the segment is kept as written, and nothing is invented when there is no
// usable final segment.
func TestAliasDerivedModel(t *testing.T) {
	cases := []struct {
		name, alias, wantModel, wantRoute string
	}{
		{"no prefix", "claude-opus-5-5", "claude-opus-5-5", ""},
		{"one prefix", "openrouter/glm-5-3", "glm-5-3", "openrouter"},
		{"several prefixes", "rits/zai-org/glm-5-3", "glm-5-3", "rits/zai-org"},
		{"surrounding whitespace", "  rits/zai-org/glm-5-3\t", "glm-5-3", "rits/zai-org"},
		{"whitespace around segments", "rits / glm-5-3", "glm-5-3", "rits"},
		{"tag kept as written", "ollama/qwen4:35b", "qwen4:35b", "ollama"},
		{"version suffix kept as written", "team/gpt-4o-2024-08-06", "gpt-4o-2024-08-06", "team"},
		{"case kept as written", "lemonade/Qwen4-35B", "Qwen4-35B", "lemonade"},
		{"leading separator", "/glm-5-3", "glm-5-3", ""},
		{"empty", "", "", ""},
		{"whitespace only", " \t ", "", ""},
		{"ends in separator", "rits/zai-org/", "", ""},
		{"ends in separator then space", "rits/zai-org/  ", "", ""},
		{"separator only", "/", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			model, route := aliasDerivedModel(tc.alias)
			if model != tc.wantModel || route != tc.wantRoute {
				t.Errorf("aliasDerivedModel(%q) = (%q, %q), want (%q, %q)", tc.alias, model, route, tc.wantModel, tc.wantRoute)
			}
		})
	}
}

// TestModelSourceLabel_AliasDerived: an unresolved router alias reads as the
// name in the alias with the from-alias provenance, whatever the lookup
// status, instead of "real model unknown" (hivecommons/hive#25990). A
// recorded upstream still wins, and an alias no name can honestly be read
// from keeps the old wording.
func TestModelSourceLabel_AliasDerived(t *testing.T) {
	const alias = "rits/zai-org/glm-5-3"
	cases := []struct {
		name, model, resolved, status, want string
	}{
		{"refused lookup", alias, "", "http_403", "glm-5-3 · from alias " + alias},
		{"unreachable proxy", alias, "", "timeout", "glm-5-3 · from alias " + alias},
		{"alias not listed", alias, "", "alias_missing", "glm-5-3 · from alias " + alias},
		{"no status", alias, "", "", "glm-5-3 · from alias " + alias},
		{"bare alias names itself", "glm-5-3", "", "http_403", "glm-5-3 · from alias"},
		{"leading separator still names the alias", "/glm-5-3", "", "http_403", "glm-5-3 · from alias /glm-5-3"},
		{"recorded upstream wins over the alias", alias, "zai/glm-5.3-turbo", "http_403", alias + " → zai/glm-5.3-turbo"},
		{"ambiguous alias is not named", alias, "", "alias_ambiguous", alias + " · real model unknown (this alias spreads requests over several models)"},
		{"ambiguous status is trimmed", alias, "", " alias_ambiguous ", alias + " · real model unknown (this alias spreads requests over several models)"},
		{"alias ending in a separator invents nothing", "rits/zai-org/", "", "http_403", "rits/zai-org/ · real model unknown (their LiteLLM proxy refused the lookup)"},
		{"alias ending in a separator without status", "rits/zai-org/", "", "", "rits/zai-org/ · real model unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := modelSourceLabel(tc.model, modelSourceRouterAlias, tc.resolved, tc.status)
			if got != tc.want {
				t.Errorf("modelSourceLabel(%q, router_alias, %q, %q) = %q, want %q", tc.model, tc.resolved, tc.status, got, tc.want)
			}
		})
	}
	// An observed model is untouched: no alias wording, whatever the status.
	if got := modelSourceLabel("claude-opus-5-5", modelSourceObserved, "", "http_403"); got != "claude-opus-5-5" {
		t.Errorf("observed model label = %q, want it unchanged", got)
	}
	if got := modelSourceLabel("anthropic/claude-opus-5-5", modelSourceConfigured, "", ""); got != "anthropic/claude-opus-5-5" {
		t.Errorf("configured model label = %q, want it unchanged", got)
	}
}

// TestAliasDerivedNameNeverCountsAsObserved: the name read from an alias is
// display only (hivecommons/hive#25990). Rankings still file the run under
// the unresolved-alias bucket, the hub still stores no resolved_model for
// it, and the display provenance is not a model_source the hub accepts.
func TestAliasDerivedNameNeverCountsAsObserved(t *testing.T) {
	const alias = "rits/zai-org/glm-5-3"
	rec := TaskRunRecord{Model: alias, ModelSource: modelSourceRouterAlias, ResolvedModelStatus: "http_403"}
	if got := routerAliasStatsModel(rec); got != modelStatsUnresolvedAlias {
		t.Errorf("routerAliasStatsModel(unresolved %q) = %q, want the unresolved-alias bucket %q", alias, got, modelStatsUnresolvedAlias)
	}
	if !unattributedStatsModel(routerAliasStatsModel(rec)) {
		t.Errorf("an unresolved alias must stay unranked, got ranked model %q", routerAliasStatsModel(rec))
	}
	rec.ResolvedModel = "zai/glm-5.3-turbo"
	if got := routerAliasStatsModel(rec); got != "zai/glm-5.3-turbo" {
		t.Errorf("routerAliasStatsModel(resolved) = %q, want the recorded upstream", got)
	}
	if got := sanitizeResolvedModel(modelSourceRouterAlias, ""); got != "" {
		t.Errorf("sanitizeResolvedModel with no upstream = %q, want it left empty", got)
	}
	if got := normalizeModelSource(modelDisplaySourceAlias); got != modelSourceUnknown {
		t.Errorf("normalizeModelSource(%q) = %q, want %q: the display provenance must not be a stored source", modelDisplaySourceAlias, got, modelSourceUnknown)
	}
	if got := sanitizeResolvedModelSource("glm-5-3", modelDisplaySourceAlias); got != "" {
		t.Errorf("sanitizeResolvedModelSource(%q) = %q, want it dropped", modelDisplaySourceAlias, got)
	}
}

// TestCCModelFromAlias_FeedLine pins the Live Activity line from the report
// (hivecommons/hive#25990) through the real page renderer: the name in the
// alias, a muted from-alias note carrying the reason and the fix as a
// tooltip, no red "real model unknown". It also checks the renderer agrees
// with the Go modelSourceLabel once tags are stripped.
func TestCCModelFromAlias_FeedLine(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	page := renderContributePage(t)
	if !strings.Contains(page, ".cc-model-alias{color:var(--text-muted)}") {
		t.Errorf("contribute page has no muted .cc-model-alias rule")
	}
	script := extractJSFunc(t, page, "function esc(s){") + "\n" +
		jsFunc(t, page, "ccModelWithSource") + "\n" +
		jsFunc(t, page, "ccModelStatusPhrase") + "\n" +
		jsFunc(t, page, "ccModelStatusTip") + "\n" +
		jsFunc(t, page, "ccEffortWithSource") + "\n" +
		jsFunc(t, page, "ccFormatLoadout") + "\n" +
		jsFunc(t, page, "ccAdvisorLabel") + "\n" +
		jsFunc(t, page, "ccPrewalkLabel") + `
const a = 'rits/zai-org/glm-5-3';
const al = (model, st, extra) => ccModelWithSource(Object.assign({model: model, model_source: 'router_alias', resolved_model_status: st}, extra || {}));
const out = {
  feed: ccFormatLoadout({cli: 'litellm', model: a, model_source: 'router_alias', resolved_model_status: 'http_403', effort: 'high'}, 'feed-cli'),
  refused: al(a, 'http_403'),
  timeout: al(a, 'timeout'),
  noStatus: al(a, ''),
  bare: al('glm-5-3', 'http_403'),
  leading: al('/glm-5-3', 'http_403'),
  spaced: al('  rits / glm-5-3 ', 'http_403'),
  resolved: al(a, 'http_403', {resolved_model: 'zai/glm-5.3-turbo'}),
  proxy: al(a, 'ok', {resolved_model: 'zai/glm-5-3', resolved_model_source: 'proxy_config'}),
  ambiguous: al(a, 'alias_ambiguous'),
  ambiguousSpaced: al(a, ' alias_ambiguous '),
  trailing: al('rits/zai-org/', 'http_403'),
  trailingNoStatus: al('rits/zai-org/', ''),
  observed: ccModelWithSource({model: 'claude-opus-5-5', model_source: 'observed', resolved_model_status: 'http_403'}),
  escaped: al('r/<b>', 'http_403'),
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
	const alias = "rits/zai-org/glm-5-3"
	const tip403 = `Model name read from the alias the relay declared; the proxy behind it has not confirmed it. This name is an alias set up in the contributor&#39;s own LiteLLM proxy. The hive asked that proxy which model the alias points to, and the proxy refused (HTTP 403), so this run isn&#39;t credited to any specific model. Fix on the contributor&#39;s side: set HIVE_LITELLM_API_KEY to a LiteLLM key that is allowed to read /model/info.`
	wantRefused := `glm-5-3 &middot; <span class="cc-model-alias" title="` + tip403 + `">from alias ` + alias + `</span>`
	want := map[string]string{
		"feed":     ` <span class="feed-cli">via litellm CLI with <span class="cc-loadout-model">` + wantRefused + `</span> (high &middot; unknown)</span>`,
		"refused":  wantRefused,
		"noStatus": `glm-5-3 &middot; <span class="cc-model-alias" title="Model name read from the alias the relay declared; the proxy behind it has not confirmed it. This run isn&#39;t credited to any specific model.">from alias ` + alias + `</span>`,
		"bare":     `glm-5-3 &middot; <span class="cc-model-alias" title="` + tip403 + `">from alias</span>`,
		"leading":  `glm-5-3 &middot; <span class="cc-model-alias" title="` + tip403 + `">from alias /glm-5-3</span>`,
		"spaced":   `glm-5-3 &middot; <span class="cc-model-alias" title="` + tip403 + `">from alias rits / glm-5-3</span>`,
		"resolved": alias + ` &rarr; zai/glm-5.3-turbo`,
		"observed": `claude-opus-5-5`,
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s = %q, want %q", k, got[k], w)
		}
	}
	tags := regexp.MustCompile(`<[^>]*>`)
	plain := func(s string) string {
		return html.UnescapeString(tags.ReplaceAllString(s, ""))
	}
	// The page and the Go label agree on the visible text for every shape.
	parity := []struct{ key, model, resolved, status string }{
		{"refused", alias, "", "http_403"},
		{"timeout", alias, "", "timeout"},
		{"noStatus", alias, "", ""},
		{"bare", "glm-5-3", "", "http_403"},
		{"leading", "/glm-5-3", "", "http_403"},
		{"spaced", "  rits / glm-5-3 ", "", "http_403"},
		{"resolved", alias, "zai/glm-5.3-turbo", "http_403"},
		{"ambiguous", alias, "", "alias_ambiguous"},
		{"ambiguousSpaced", alias, "", " alias_ambiguous "},
		{"trailing", "rits/zai-org/", "", "http_403"},
		{"trailingNoStatus", "rits/zai-org/", "", ""},
	}
	for _, p := range parity {
		if g, w := plain(got[p.key]), modelSourceLabel(p.model, modelSourceRouterAlias, p.resolved, p.status); g != w {
			t.Errorf("%s: page text %q, Go label %q", p.key, g, w)
		}
	}
	// A named alias never carries the red "unknown" marker; an alias with no
	// readable name, or one spread over several models, still does.
	for _, k := range []string{"feed", "refused", "timeout", "noStatus", "bare", "leading", "spaced"} {
		if strings.Contains(got[k], "real model unknown") || strings.Contains(got[k], "cc-model-why") {
			t.Errorf("%s still reads as unknown: %q", k, got[k])
		}
	}
	for _, k := range []string{"ambiguous", "ambiguousSpaced", "trailing"} {
		if !strings.Contains(got[k], `class="cc-model-why"`) || !strings.Contains(got[k], "real model unknown") || strings.Contains(got[k], "cc-model-alias") {
			t.Errorf("%s must keep the unknown wording: %q", k, got[k])
		}
	}
	if !strings.Contains(got["proxy"], "glm-5.3 via LiteLLM") || strings.Contains(got["proxy"], "from alias") {
		t.Errorf("a proxy-resolved upstream must win over the alias: %q", got["proxy"])
	}
	if strings.Contains(got["escaped"], "<b>") {
		t.Errorf("alias not escaped: %q", got["escaped"])
	}
}
