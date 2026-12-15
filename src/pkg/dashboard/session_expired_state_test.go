package dashboard

import (
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// TestSessionExpiredGuardNodeSuite runs the browser-side session-expiry suite
// (session_expired_guard.test.js) the same way TestDashboardFormFactors runs
// the form-factor suites: it loads core.js and js/session-expired.js in a vm
// and pins that one gate redirect becomes ONE session-expired event, stops
// the pollers and shows the sign-in affordance, while genuine errors keep
// their per-fetch behavior.
func TestSessionExpiredGuardNodeSuite(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — session-expiry guard behavior not executed")
	}
	if out, err := exec.Command(node, "--test", "session_expired_guard.test.js").CombinedOutput(); err != nil {
		t.Fatalf("session-expiry node suite failed: %v\n%s", err, out)
	}
}

// The tests below pin the wiring in the embedded static/index.html, so the
// contract holds even where node is absent. They scope every assertion to the
// fetch wrapper IIFE (fetchWrapperSource) or the session-expired module, not
// the whole 26k-line document.

// sessionExpiredModuleSource returns the source of js/session-expired.js as
// concatenated into index.html, located by its banner id.
func sessionExpiredModuleSource(t *testing.T, html string) string {
	t.Helper()
	const start = "The dashboard's single session-expired state."
	i := strings.Index(html, start)
	if i < 0 {
		t.Fatal("index.html has no session-expired module (js/session-expired.js)")
	}
	rest := html[i:]
	loc := regexp.MustCompile(`(?m)^    \}\)\(\);\n`).FindStringIndex(rest)
	if loc == nil {
		t.Fatal("could not find the end of the session-expired module IIFE")
	}
	return rest[:loc[1]]
}

// TestSessionExpiredEmitsOneEvent: the guard must latch the first
// opaqueredirect and emit exactly one 'hive:session-expired' event, and
// answer further guarded calls locally, so an expired session stops being
// one error per fetch (about 40 per dashboard load on a hosted spoke).
func TestSessionExpiredEmitsOneEvent(t *testing.T) {
	wrapper := fetchWrapperSource(t, indexHTML(t))
	for _, want := range []string{
		"const SESSION_EXPIRED_EVENT = 'hive:session-expired';",
		"function _markSessionExpired() {",
		"if (_sessionExpired) return;",
		"window.dispatchEvent(new CustomEvent(SESSION_EXPIRED_EVENT))",
		"_markSessionExpired();",
	} {
		if !strings.Contains(wrapper, want) {
			t.Errorf("the fetch guard is missing the single session-expired signal; missing %q", want)
		}
	}
	if !strings.Contains(wrapper, "if (_sessionExpired && !_isSessionRecoveryRequest(url)) return _sessionExpiredResponse();") {
		t.Error("the fetch guard does not answer further guarded calls locally once the session is known expired, so pollers keep generating failures")
	}
	// Terminal assertion renewal is a probe: its redirect must be handed back
	// as a 401 WITHOUT latching, or a signed-in owner's handoff is answered
	// locally as a synthetic session_expired and the terminal never opens.
	if !strings.Contains(wrapper, "const SESSION_EXPIRED_PROBE_PATHS = ['/api/terminal/assertion/renew'];") {
		t.Error("the fetch guard has no terminal-assertion probe path, so renewal's expected 401 latches a false session expiry")
	}
	if !strings.Contains(wrapper, "if (_isSessionProbeRequest(url)) return _sessionExpiredResponse();") {
		t.Error("the fetch guard latches the page-wide expiry on the terminal-assertion probe redirect before the handoff runs")
	}
	// A latched session expiry must not be mistaken for a rejected dashboard
	// token: the 401 retry branch would drop a still-valid stored token.
	if !strings.Contains(wrapper, "&& !_sessionExpired && !opts.__hiveAuthRetried") {
		t.Error("the stale-token retry does not skip a latched session expiry, so a gate redirect drops a stored dashboard token that is still valid")
	}
}

// TestSessionRecoveryPathsStayLive: once the latch is set, the login
// machinery must still reach the network, or the sign-in the affordance
// offers could never complete.
func TestSessionRecoveryPathsStayLive(t *testing.T) {
	wrapper := fetchWrapperSource(t, indexHTML(t))
	if !strings.Contains(wrapper, "const SESSION_RECOVERY_PATH_PREFIX = '/api/gh-user-auth/';") {
		t.Error("the fetch guard has no session recovery path prefix, so the latch would gate the device-flow login itself")
	}
	if !strings.Contains(wrapper, "return u.pathname.indexOf(SESSION_RECOVERY_PATH_PREFIX) === 0;") {
		t.Error("_isSessionRecoveryRequest does not consult the recovery prefix, so the exemption is inert")
	}
}

// TestSessionExpiredModuleStopsPollersAndShowsAffordance: the module listening
// for the event must stop the shared interval registry and show exactly one
// persistent sign-in affordance whose hop is rate-limited.
func TestSessionExpiredModuleStopsPollersAndShowsAffordance(t *testing.T) {
	mod := sessionExpiredModuleSource(t, indexHTML(t))
	for _, want := range []string{
		"window.addEventListener(SESSION_EXPIRED_EVENT, onSessionExpired);",
		"window.__dashboardIntervals",
		"clearInterval(entry.timer)",
		"const BANNER_ID = 'hive-session-expired-banner';",
		"document.getElementById('toast-container')",
		"const HOP_ATTEMPT_STORAGE_KEY = 'hive.session.hop.at';",
		// An explicit click must always navigate; the server's hop counter is
		// the loop backstop, not a client timer that leaves the toast inert.
		"function recordHop()",
		"const target = window.location.href;",
		"window.location.assign(target)",
	} {
		if !strings.Contains(mod, want) {
			t.Errorf("the session-expired module is missing %q", want)
		}
	}
	// The affordance must be a full-page navigation, not an XHR: fetch cannot
	// follow the gate's cross-origin 302 to the login host, a navigation can,
	// and it carries the current page as the return target.
	if strings.Contains(mod, "fetch(") {
		t.Error("the session-expired module issues fetches; sign-in must be a full-page navigation so the browser can follow the gate's redirect")
	}
}
