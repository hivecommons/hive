package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// TestTerminalCopyHints pins the usable fallback for issue #5188, as reshaped
// by #5327. Released ttyd does not consume OSC52 clipboard writes, and tmux
// mouse mode intercepts ordinary selection, so both dashboard agent layouts
// must still reach the Shift-selection advice — but it now lives in a tooltip
// on a small affordance instead of a full sentence of permanent chrome on
// every agent card. Login-blocked agents keep the stronger URL warning, which
// is never dismissible.
func TestTerminalCopyHints(t *testing.T) {
	raw, err := staticFS.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)

	for _, want := range []string{
		"const TERMINAL_COPY_HINT_LS_KEY = 'hive-terminal-copy-hint-dismissed';",
		"try { return localStorage.getItem(TERMINAL_COPY_HINT_LS_KEY) === '1'; }",
		"if (sessionUnavailable) return '';",
		"if (terminalCopyHintDismissed()) return '';",
		// #5327: the keyboard advice survives, but as tooltip text rather than
		// a rendered sentence. Losing the ⇧/Ctrl+Shift+C content entirely
		// would strand operators on a terminal they cannot select out of.
		"const TERMINAL_KEYBOARD_COPY_HINT = 'Selecting text in the terminal: hold ⇧ (Shift) while dragging",
		// #9941: the Mac keystroke is named too — the hint used to offer only
		// the Linux combo to an operator holding ⌘.
		"Then ⌘C (macOS) or Ctrl+Shift+C copies, and ⌘V or Ctrl+Shift+V pastes.",
		`title="${esc(TERMINAL_KEYBOARD_COPY_HINT)}"`,
		// The login-blocked row only claims a URL after the pane extractor found
		// one; otherwise it says the prompt has no visible URL.
		"This agent is waiting on a login.",
		"A login URL is visible on its terminal",
		"no login URL is visible on its terminal right now",
		"backend-auth-error",
		"Check the inference proxy / API key; this is not an interactive login.",
		"try { localStorage.setItem(TERMINAL_COPY_HINT_LS_KEY, '1'); } catch {}",
		".terminal-copy-hint:not(.needs-login)",
		"data-action=\"dismissTerminalCopyHint\"",
		"terminalCopyHintHtml(needsLoginDown, agentSessionUnavailable(a), a.name, a.loginURL, a.backendAuthStatus, a.backendAuthLastError, a.statusEvidence, a.inferenceLastError, agentProviderFleetLoggedIn(a, ",
		"terminalCopyHintHtml(needsLogin, agentSessionUnavailable(a), a.name, a.loginURL, a.backendAuthStatus, a.backendAuthLastError, a.statusEvidence, a.inferenceLastError, agentProviderFleetLoggedIn(a, ownerProviderLogins))",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("static dashboard terminal copy guidance is missing %q", want)
		}
	}

	if got := strings.Count(html, "${terminalCopyHintHtml("); got != 2 {
		t.Errorf("terminal copy hint rendered at %d call sites, want 2 (operator-console detail and legacy agent card)", got)
	}
	if strings.Contains(html, `onclick="dismissTerminalCopyHint`) {
		t.Error("terminal copy hint reintroduced an inline event handler; CSP requires data-action delegation")
	}

	// #5327: the ⇧-drag / Ctrl+Shift+C sentence must not come back as
	// always-on chrome. It was noise on every card, and welding an unrelated
	// copy control onto it is what made that control unreadable.
	if strings.Contains(html, "Terminal copy: <strong>⇧-drag</strong> to select") {
		t.Error("the always-visible keyboard hint sentence returned; #5327 moved it into a tooltip")
	}
	// A hover-only tooltip strands touch and keyboard users, so the
	// affordance must also be clickable.
	if !strings.Contains(html, `data-action="showTerminalKeyboardHint"`) {
		t.Error("keyboard-copy help must be reachable by click, not hover alone")
	}
}

func TestTerminalCopyHintBannerRendering(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — terminal copy banner rendering was NOT executed by this run")
	}
	raw, err := staticFS.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	script := `
function esc(v){ return String(v == null ? '' : v).replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c])); }
function terminalCopyHintDismissed(){ return false; }
const TERMINAL_KEYBOARD_COPY_HINT = 'keyboard copy hint';
function terminalCopyUrlButtonHtml(agentName, hasLoginURL){ if (!agentName || !hasLoginURL) return ''; return '<button data-action="copyTerminalUrl">Copy login URL</button>'; }
` + jsFunc(t, html, "terminalCopyHintHtml") + `
` + jsFunc(t, html, "agentProviderFleetLoggedIn") + `
if (!agentProviderFleetLoggedIn({cli:'claude'}, ['copilot','claude'])) throw new Error('fleet-login helper missed an owner-signed-in provider');
if (agentProviderFleetLoggedIn({cli:'codex'}, ['copilot','claude'])) throw new Error('fleet-login helper reported an unsigned provider as signed in');
if (agentProviderFleetLoggedIn({cli:'claude'}, null)) throw new Error('fleet-login helper must be false without ownerProviderLogins');
const withURL = terminalCopyHintHtml(true, false, 'scanner', 'https://github.com/login/device', '', '', '');
if (!withURL.includes('A login URL is visible on its terminal') || !withURL.includes('copyTerminalUrl')) throw new Error('login URL banner did not include copy control: '+withURL);
const noURL = terminalCopyHintHtml(true, false, 'scanner', '', '', '', '');
if (!noURL.includes('no login URL is visible') || noURL.includes('copyTerminalUrl') || noURL.includes('The URL is on its terminal')) throw new Error('no-URL login banner lied or showed copy control: '+noURL);
// A stale pane prompt on an agent whose provider the owner has signed in
// fleet-wide must NOT keep telling the operator to run a login command.
const fleet = terminalCopyHintHtml(true, false, 'scanner', '', '', '', '', '', true);
if (fleet.includes('no login URL is visible') || fleet.includes('run the login command')) throw new Error('fleet-signed-in agent still tells the operator to log in: '+fleet);
if (!fleet.includes('signed in fleet-wide')) throw new Error('fleet-signed-in banner did not reflect the live logged-in state: '+fleet);
const notFleet = terminalCopyHintHtml(true, false, 'scanner', '', '', '', '', '', false);
if (!notFleet.includes('no login URL is visible')) throw new Error('an agent whose provider is NOT signed in must keep the waiting copy: '+notFleet);
const backend = terminalCopyHintHtml(false, false, 'scanner', '', 'unreachable', 'Inference backend outage (401): Error querying the database: FATAL: remaining connection slots are reserved for roles with the SUPERUSER attribute', '');
if (!backend.includes('backend-auth-error') || !backend.includes('not an interactive login') || backend.includes('copyTerminalUrl')) throw new Error('backend auth banner wrong: '+backend);
// #11761: the proxy's full error replaces the clipped pane line, escaped and wrappable.
const full = 'inference backend returned 401: {"error":{"message":"Authentication Error, Invalid proxy server token passed. Received API Key = sk-...abcd, Key Hash (Token) = deadbeef. Unable to find token in cache or LiteLLM_VerificationTokenTable","type":"auth_error"}} (upstream: https://gw.example/v1/chat/completions)';
const backendFull = terminalCopyHintHtml(false, false, 'scanner', '', 'unreachable', 'Inference backend rejected credentials (401): Authentication Error, Invalid proxy server tok', '', full);
if (!backendFull.includes('Inference backend rejected credentials (401).') || !backendFull.includes('terminal-copy-hint-detail') || !backendFull.includes('LiteLLM_VerificationTokenTable') || !backendFull.includes('&quot;error&quot;')) throw new Error('backend auth banner did not show full proxy error: '+backendFull);
const midRetry = terminalCopyHintHtml(false, false, 'scanner', '', '', '', '', full);
if (!midRetry.includes('backend-auth-error') || !midRetry.includes('upstream: https://gw.example/v1/chat/completions')) throw new Error('mid-retry banner missing full proxy error: '+midRetry);
const noFull = terminalCopyHintHtml(false, false, 'scanner', '', '', '', '', '');
if (noFull.includes('backend-auth-error')) throw new Error('banner without any inference error must keep the keyboard hint: '+noFull);
`
	if out, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("node terminal copy banner assertions failed: %v\n%s", err, out)
	}
}

// TestTerminalCopyUrlButton pins the part of #5188 that actually completes a
// copy rather than explaining a workaround, under the #5327 rules that make it
// legible: it is named for its case ("Copy login URL"), it is rendered only
// when a login is actually in flight, and it leads with a pre-selected field
// instead of a clipboard write that this deployment routinely blocks.
func TestTerminalCopyUrlButton(t *testing.T) {
	raw, err := staticFS.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)

	for _, want := range []string{
		// The control and its delegated, CSP-safe wiring.
		`data-action="copyTerminalUrl"`,
		"case 'copyTerminalUrl':",
		"/api/agents/${encodeURIComponent(agentName)}/terminal-urls",
		// Secure-context gate: navigator.clipboard must never be called
		// blind, because on a plain-http hive it rejects and the copy
		// silently does nothing — the original bug.
		"if (navigator.clipboard && window.isSecureContext) {",
		"ok = document.execCommand('copy');",
		// Every failure path must SAY something.
		"showToast(`Could not read ${agentName}'s terminal:",
		"showToast(`No login URL on ${agentName}'s terminal right now`",
		"showTerminalUrlPanel(agentName, urls[0]);",
		"Automatic copying needs HTTPS or localhost",
		// An error toast is sticky and dismisses on any click within it, so
		// the fallback input must stop propagation or the first click into it
		// closes the toast and takes the URL away.
		"input.addEventListener('click', e => e.stopPropagation());",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("terminal copy-URL control is missing %q", want)
		}
	}

	// #5327 (1): the label must name the case, not the mechanism. An operator
	// asked "what is the 'copy URL' for?" precisely because it did not.
	if !strings.Contains(html, "Copy login URL</button>") {
		t.Error("copy control must be labelled for the login case it exists for, not the mechanism")
	}
	if strings.Contains(html, "🔗 copy URL") {
		t.Error("the mechanism-named 'copy URL' label returned; #5327 renamed it")
	}

	// #5327 (2): HIDDEN, not merely disabled, when no login is in flight.
	// needsLogin is the pane poller's own observation of a login prompt — the
	// same signal behind the 🔑 badge — so the control is present exactly when
	// there is a login URL worth offering.
	if !strings.Contains(html, "if (!agentName || !hasLoginURL) return '';") {
		t.Error("copy-URL button must be omitted entirely when no login URL is visible")
	}
	if !strings.Contains(html, "terminalCopyUrlButtonHtml(agentName, hasLoginURL)") {
		t.Error("copy-URL button must be passed the extracted-URL signal that gates it")
	}
	// It must offer the auth subset only. Falling back to the unfiltered list
	// is what handed the operator a repository URL under a login label.
	if !strings.Contains(html, "Array.isArray(d.authUrls) ? d.authUrls : []") {
		t.Error("copy control must consume authUrls, never the unfiltered URL list")
	}

	// #5327 (4): the pre-selected field is shown FIRST and the clipboard
	// write only reports its outcome, so a blocked write never becomes the
	// whole result of the operator's click.
	if !strings.Contains(html, "const ok = await writeClipboardText(url);") {
		t.Error("clipboard write must still be attempted underneath the field")
	}
	if !strings.Contains(html, "'✓ Also copied to your clipboard.'") {
		t.Error("a successful clipboard write must be reported as a bonus, not the headline")
	}
	// The field must be usable: an info toast self-dismisses on a timer, which
	// would take the URL away mid-read.
	if !strings.Contains(html, "if (toast) makeToastSticky(toast);") {
		t.Error("the login-URL panel must not self-dismiss while the operator is copying from it")
	}

	if strings.Contains(html, `onclick="copyTerminalUrl`) {
		t.Error("copy-URL button used an inline handler; CSP requires data-action delegation")
	}
	// The agent name reaches an HTML attribute and must be escaped there.
	if !strings.Contains(html, `data-agent="${esc(agentName)}"`) {
		t.Error("copy-URL button must escape the agent name it puts in data-agent")
	}
}
