package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

// contribute_activity_pr_link_24397_test.go: hivecommons/hive#24397. A
// "completed" Live Activity entry names the pull request the run opened, with
// a link — but only the PR the hub verified itself, never the relay's
// unverified pr_url. An entry without a PR, and one retained from an older
// hub, render exactly as before.

// completeOverWS registers username, completes one task in acme/widgets#1
// reporting prURL, and returns the "completed" activity entry it booked.
func completeOverWS(t *testing.T, s *Server, ts *httptest.Server, username, taskID, prURL string) ActivityEntry {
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
	c.mu.Unlock()

	if err := conn.WriteJSON(WSMessage{Type: "task_complete", TaskID: taskID, Result: "done", PRURL: prURL}); err != nil {
		t.Fatalf("write task_complete: %v", err)
	}
	var got ActivityEntry
	waitFor(t, func() bool {
		for _, e := range hub.RecentActivity() {
			if e.Action == "completed" && e.Username == username {
				got = e
				return true
			}
		}
		return false
	}, "the completed activity entry")
	return got
}

// A verified PR rides on the completed entry as its URL and owner/repo#N, and
// survives the JSON round trip the SSE frame and the retained feed both use.
func TestCompletedActivityCarriesVerifiedPR(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	s.deps = verifyDepsFor(t, "acme", "widgets", "pr-feed-user")

	prURL := "https://github.com/acme/widgets/pull/42"
	e := completeOverWS(t, s, ts, "pr-feed-user", "ct-24397-verified", prURL)
	if e.PRURL != prURL || e.PRRef != "acme/widgets#42" {
		t.Fatalf("completed entry PR = %q / %q, want %q / acme/widgets#42", e.PRURL, e.PRRef, prURL)
	}
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"pr_url":"`+prURL+`"`) || !strings.Contains(string(raw), `"pr_ref":"acme/widgets#42"`) {
		t.Fatalf("serialized entry %s does not carry pr_url/pr_ref", raw)
	}
}

// A reported PR the hub cannot verify (authored by someone else) is never put
// on the feed: the entry carries no PR at all.
func TestCompletedActivityOmitsUnverifiedPR(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	s.deps = verifyDepsFor(t, "acme", "widgets", "someone-else")

	e := completeOverWS(t, s, ts, "pr-feed-liar", "ct-24397-unverified", "https://github.com/acme/widgets/pull/43")
	if e.PRURL != "" || e.PRRef != "" {
		t.Fatalf("unverified PR leaked onto the feed: %q / %q", e.PRURL, e.PRRef)
	}
	raw, _ := json.Marshal(e)
	if strings.Contains(string(raw), "pr_url") || strings.Contains(string(raw), "pr_ref") {
		t.Fatalf("entry without a PR serializes PR fields: %s", raw)
	}
}

// Only completed entries carry a PR, and only an https pull-request URL is
// accepted; it is rebuilt from its parts.
func TestActivityPRLink(t *testing.T) {
	for _, tc := range []struct{ in, url, ref string }{
		{"https://github.com/acme/widgets/pull/42", "https://github.com/acme/widgets/pull/42", "acme/widgets#42"},
		{" https://github.com/acme/widgets/pull/42/files?x=1#y ", "https://github.com/acme/widgets/pull/42", "acme/widgets#42"},
		{"", "", ""},
		{"http://github.com/acme/widgets/pull/42", "", ""},
		{"javascript:alert(1)//github.com/acme/widgets/pull/42", "", ""},
		{"https://github.com/acme/widgets/issues/42", "", ""},
		{"https://github.com/acme/widgets/pull/0", "", ""},
		{"https://u:p@github.com/acme/widgets/pull/42", "", ""},
	} {
		u, r := activityPRLink(tc.in)
		if u != tc.url || r != tc.ref {
			t.Errorf("activityPRLink(%q) = %q, %q; want %q, %q", tc.in, u, r, tc.url, tc.ref)
		}
	}

	s, ts := setupWSTest(t)
	defer ts.Close()
	hub := s.contributeHub
	hub.addActivityEntry("", "https://github.com/acme/widgets/pull/9", "x", "failed", "", "", "", "", "", "t")
	acts := hub.RecentActivity()
	if last := acts[len(acts)-1]; last.PRURL != "" || last.PRRef != "" {
		t.Fatalf("a non-completed entry carries a PR: %+v", last)
	}
}

// The real ccNarrate draws the "opened PR owner/repo#N" line, linking to the
// PR, only for a completed entry that carries one; a completed entry without a
// PR — including one retained from an older hub — renders exactly as before.
func TestCCNarrateCompletedPRLine(t *testing.T) {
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
		// #25715: ccNarrate's "completed" case now draws through
		// ccCompletedLook, so it rides along in the extraction set.
		jsFunc(t, body, "ccCompletedLook") + "\n" +
		jsFunc(t, body, "ccFmtDuration") + "\n" +
		jsFunc(t, body, "ccDurationLine") + "\n" +
		jsFunc(t, body, "ccFmtDuration") + "\n" +
		jsFunc(t, body, "ccDurationLine") + "\n" +
		jsFunc(t, body, "ccNarrate") + `
const base = {action: 'completed', username: 'knuckle', task: 'issue acme/widgets#1: fix', cli: 'agy', model: 'm', timestamp: 'now'};
const old = ccNarrate(base).body;
assert.ok(old.startsWith('<span class="who">' + ccPersonName('knuckle') + '</span> completed <TASK>'), old);
assert.ok(!old.includes('opened PR'), 'no PR, no PR line\n' + old);

const withPR = ccNarrate(Object.assign({}, base, {pr_url: 'https://github.com/acme/widgets/pull/42', pr_ref: 'acme/widgets#42'})).body;
assert.ok(withPR.includes('<span class="cc-log-pr">opened PR <a class="cc-issue-link ref" href="https://github.com/acme/widgets/pull/42" target="_blank" rel="noopener noreferrer"'), withPR);
assert.ok(withPR.includes('>acme/widgets#42<svg class="cc-issue-link-ic"'), 'the link text is the PR reference, with the external-link icon\n' + withPR);
assert.equal(withPR.replace(/<span class="cc-log-pr">.*?<\/a><\/span>/, ''), old, 'the PR line is the only difference');
assert.ok(withPR.indexOf('opened PR') < withPR.indexOf('via agy CLI'), 'the PR line sits under the task, before the loadout');

const bad = ccNarrate(Object.assign({}, base, {pr_url: 'javascript:alert(1)//x/y/pull/1', pr_ref: 'x/y#1'})).body;
assert.equal(bad, old, 'a URL that is not an https PR link is never rendered');
const refOnly = ccNarrate(Object.assign({}, base, {pr_ref: 'acme/widgets#42'})).body;
assert.equal(refOnly, old, 'a reference without a URL renders no line');

const failed = ccNarrate({action: 'failed', username: 'k', task: 't', pr_url: 'https://github.com/acme/widgets/pull/42', pr_ref: 'acme/widgets#42'}).body;
assert.ok(!failed.includes('opened PR'), 'only completed rows name a PR');
`
	out, err := exec.Command("node", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("ccNarrate render: %v\n%s", err, out)
	}
}

// hivecommons/hive#24813: the "opened PR" line on a completed row is shown in
// the hive's success green, so a run that produced a PR stands out from the
// accent-blue issue link above it. The link inside the line is green too, via
// a selector more specific than the accent-blue `.cc-log-body
// a.ref.cc-issue-link` rule (one more class, .cc-log-pr, so it wins whatever
// the source order), and the issue link keeps the accent.
func TestCCLogPRLineIsGreen(t *testing.T) {
	body := contributeBody(t)

	for _, want := range []string{
		".cc-log-body .cc-log-pr{display:block;color:var(--cc-green);font-weight:600}",
		".cc-log-body .cc-log-pr a.ref.cc-issue-link,.cc-log-body .cc-log-pr a.ref.cc-issue-link:hover,.cc-log-body .cc-log-pr a.ref.cc-issue-link:focus-visible{color:var(--cc-green)}",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("served CSS missing the green PR-line rule %q", want)
		}
	}
	// The issue link on the same row keeps the accent color: only the PR line
	// turns green.
	for _, want := range []string{
		".cc-log-body a.ref.cc-issue-link{color:var(--cc-accent)}",
		".cc-log-body a.ref.cc-issue-link:hover,.cc-log-body a.ref.cc-issue-link:focus-visible{color:var(--cc-accent)}",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("served CSS lost the accent issue-link rule %q", want)
		}
	}
}
