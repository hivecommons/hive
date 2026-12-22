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

// hivecommons/hive#25790: a "completed" Live activity entry says how
// long the run took.

// finishOverWSAssignedAgo is completeOverWS (contribute_activity_pr_link_24397_test.go)
// with the task assigned `ago` before it ends. frame is the relay's closing
// frame ("task_complete", no PR reported, or "task_failed"); action is the
// feed entry it books ("completed" or "failed"), which is returned.
func finishOverWSAssignedAgo(t *testing.T, s *Server, ts *httptest.Server, username, taskID, frame, action string, ago time.Duration) ActivityEntry {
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
	t.Cleanup(func() { conn.Close() })
	readMsg(t, conn) // auth_challenge
	conn.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: reg["registration_token"], CLIBackend: "claude"})
	readMsg(t, conn) // auth_ok

	hub := s.contributeHub
	hub.mu.RLock()
	var c *ContributorConnection
	for _, candidate := range hub.connections {
		if candidate.profile != nil && candidate.profile.GitHubUsername == username {
			c = candidate
		}
	}
	hub.mu.RUnlock()
	if c == nil {
		t.Fatal("no live contributor connection")
	}
	c.mu.Lock()
	c.currentTask = &WSTaskAssign{TaskID: taskID, Kind: "issue", Repo: "acme/widgets", Number: 1, Title: "fix the widget"}
	c.taskAssignedAt = time.Now().Add(-ago)
	c.clearResumeAnchorLocked()
	c.mu.Unlock()

	msg := WSMessage{Type: frame, TaskID: taskID, Result: "done"}
	if frame == "task_failed" {
		msg = WSMessage{Type: frame, TaskID: taskID, Reason: "the build broke"}
	}
	if err := conn.WriteJSON(msg); err != nil {
		t.Fatalf("write %s: %v", frame, err)
	}
	var got ActivityEntry
	waitFor(t, func() bool {
		for _, e := range hub.RecentActivity() {
			if e.Action == action && e.Username == username {
				got = e
				return true
			}
		}
		return false
	}, "the "+action+" activity entry")
	return got
}

func TestCompletedActivityCarriesDuration(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	e := finishOverWSAssignedAgo(t, s, ts, "duration-feed-user", "ct-duration-1", "task_complete", "completed", 90*time.Second)
	if e.DurationS < 90 || e.DurationS > 150 {
		t.Fatalf("completed entry duration_s = %d; want 90..150 (the run was assigned 90s before it completed)", e.DurationS)
	}
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(b), `"duration_s":`) {
		t.Fatalf("completed entry JSON has no duration_s: %s", b)
	}
	// An entry with no duration (unknown start, another action, or an older
	// hub's) carries no duration_s key at all.
	b2, err := json.Marshal(ActivityEntry{Action: "completed", Username: "u"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(b2), "duration_s") {
		t.Fatalf("an entry with no duration still has a duration_s key: %s", b2)
	}
}

func TestFailedActivityCarriesDuration(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	e := finishOverWSAssignedAgo(t, s, ts, "duration-fail-user", "ct-duration-2", "task_failed", "failed", 90*time.Second)
	if e.DurationS < 90 || e.DurationS > 150 {
		t.Fatalf("failed entry duration_s = %d; want 90..150 (the run was assigned 90s before it failed)", e.DurationS)
	}
	if e.Reason == "" {
		t.Fatal("failed entry lost its reason")
	}
}

func TestCCNarrateCompletedDuration(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is required")
	}
	body := renderContributePage(t)
	script := `
const assert = require('node:assert/strict');
function ccTaskRefLink(t) { return '<TASK>'; }
` + extractJSFunc(t, body, "function esc(s){") + "\n" +
		jsFunc(t, body, "ccIssueURL") + "\n" +
		jsFunc(t, body, "ccIssueLinkHTML") + "\n" +
		jsFunc(t, body, "ccEffortWithSource") + "\n" +
		jsFunc(t, body, "ccModelWithSource") + "\n" +
		jsFunc(t, body, "ccAdvisorLabel") + "\n" +
		jsFunc(t, body, "ccPrewalkLabel") + "\n" +
		jsFunc(t, body, "ccFormatLoadout") + "\n" +
		jsFunc(t, body, "ccPRLine") + "\n" +
		jsFunc(t, body, "ccPersonName") + "\n" +
		jsFunc(t, body, "ccCompletedLook") + "\n" +
		jsFunc(t, body, "ccFmtDuration") + "\n" +
		jsFunc(t, body, "ccDurationLine") + "\n" +
		jsFunc(t, body, "ccNarrate") + `
const base = {action: 'completed', username: 'knuckle', task: 'issue acme/widgets#1: fix', cli: 'agy', model: 'm', timestamp: 'now', verdict: 'shipped'};
const long = ccNarrate(Object.assign({}, base, {duration_s: 2820}));
assert.ok(long.body.includes('<span class="cc-log-dur">took 47m</span>'), 'a completed entry with duration_s says how long the run took: ' + long.body);
const hours = ccNarrate(Object.assign({}, base, {duration_s: 5400}));
assert.ok(hours.body.includes('took 1h 30m'), hours.body);
const idle = ccNarrate(Object.assign({}, base, {verdict: 'idle', reason: 'no reason given', duration_s: 30}));
assert.ok(idle.body.includes('took 30s'), 'a run that opened no PR also says how long it took: ' + idle.body);
const old = ccNarrate(base);
assert.ok(!old.body.includes('cc-log-dur'), 'an entry without duration_s (an older hub) renders no duration line: ' + old.body);
const zero = ccNarrate(Object.assign({}, base, {duration_s: 0}));
assert.ok(!zero.body.includes('cc-log-dur'), 'duration_s 0 renders no duration line: ' + zero.body);
const failed = ccNarrate({action: 'failed', username: 'knuckle', task: 'issue acme/widgets#1: fix', reason: 'the build broke', timestamp: 'now', duration_s: 600});
assert.ok(failed.body.includes('<span class="cc-log-dur">took 10m</span>'), 'a failed entry with duration_s says how long the run took: ' + failed.body);
assert.ok(failed.body.includes('<span class="ref cc-log-err">(the build broke)</span>'), 'a failed entry marks its reason as an error: ' + failed.body);
assert.ok(!idle.body.includes('cc-log-err'), 'a completed run with no PR does not mark its reason as an error: ' + idle.body);
const failedOld = ccNarrate({action: 'failed', username: 'knuckle', task: 'issue acme/widgets#1: fix', timestamp: 'now'});
assert.ok(!failedOld.body.includes('cc-log-dur'), 'a failed entry without duration_s renders no duration line: ' + failedOld.body);
`
	out, err := exec.Command("node", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("ccNarrate duration render: %v\n%s", err, out)
	}
	if !strings.Contains(body, ".cc-log-body .cc-log-dur{display:block}") {
		t.Fatal("the page has no .cc-log-dur rule, so the duration does not sit on its own line")
	}
	if !strings.Contains(body, ".cc-log-body .ref.cc-log-err{color:var(--cc-red)}") {
		t.Fatal("the page has no .cc-log-err rule, so a failed run's error message is not red")
	}
}
