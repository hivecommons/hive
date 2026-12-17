package dashboard

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
)

// withGuidanceWorkspace gives the env a spek workspace repo, an idle pane and
// fast queue pacing, and waits for every queue worker before the test ends.
func withGuidanceWorkspace(t *testing.T, e *sessionTestEnv) {
	t.Helper()
	e.s.deps.Config.Project.Org, e.s.deps.Config.Project.PrimaryRepo = "acme", "widgets"
	e.s.sessionQueueTiming = sessionQueuePacing{poll: time.Millisecond, postDeliver: time.Millisecond}
	e.rt.setCapture("›")
	t.Cleanup(func() {
		waitSessionsFor(t, "all session queue workers to stop", func() bool {
			e.s.sessionQueuesMu.Lock()
			defer e.s.sessionQueuesMu.Unlock()
			for _, q := range e.s.sessionQueues {
				if q.running {
					return false
				}
			}
			return true
		})
	})
}

// The guidance names the three steps, says not to implement, and describes
// publishing as the session can actually do it: no hive credential, a dry
// run, and the person's own login for anything that touches GitHub.
func TestSessionGuidanceText(t *testing.T) {
	if got := sessionGuidance("", "abc123", false, crux.UserSessionPublishKindRFC); got != "" {
		t.Errorf("guidance without a workspace = %q, want none", got)
	}
	g := sessionGuidance("acme/widgets", "abc123", false, crux.UserSessionPublishKindRFC)
	for _, want := range []string{
		"acme/widgets",
		"hive-session/abc123",
		"spek-new",
		"spek-plan",
		"do not implement",
		"no hive GitHub credential",
		"spektacular publish <name> --dry-run",
		"own login",
		".spektacular/",
	} {
		if !strings.Contains(g, want) {
			t.Errorf("guidance lacks %q:\n%s", want, g)
		}
	}
	if strings.Contains(g, "\n") {
		t.Errorf("guidance is not one line: %q", g)
	}
	clean, err := crux.SanitizeUserSessionInput(g)
	if err != nil || clean != g {
		t.Errorf("guidance does not pass the Send sanitiser unchanged: %v", err)
	}
	if int64(len(g)) > defaultSessionsMaxInputBytes {
		t.Errorf("guidance is %d bytes, over the Send cap %d", len(g), defaultSessionsMaxInputBytes)
	}
}

// With dashboard.sessions.publish on, the guidance names the hive's publish
// action and no longer sends the person to `gh auth login`.
func TestSessionGuidancePublishEnabled(t *testing.T) {
	g := sessionGuidance("acme/widgets", "abc123", true, crux.UserSessionPublishKindRFC)
	for _, want := range []string{
		"session publish action",
		"no hive GitHub credential",
		"spektacular publish <name> --dry-run",
		"`.hive/outbound/publish-<name>.json`",
		sessionPublishHandoverExample,
		"Use `plan` if the work must wait for RFC approval.",
		"files `children` immediately, without waiting for approval",
		"Each child accepts only `title`, `body` and optional `blocked_by`",
		"`blocked_by` uses 0-based positions in `children`, not IDs",
		"`publish.github.labels`",
		"plan` and `children` are mutually exclusive",
		"at most 20 tasks",
		"200 runes",
		"48 KiB",
		"60 KiB",
		"1 MiB",
		"tell the person the `<name>`",
	} {
		if !strings.Contains(g, want) {
			t.Errorf("enabled guidance lacks %q:\n%s", want, g)
		}
	}
	for _, bad := range []string{"gh auth login", "own login", "by hand"} {
		if strings.Contains(g, bad) {
			t.Errorf("enabled guidance still contains %q:\n%s", bad, g)
		}
	}
	if off := sessionGuidance("acme/widgets", "abc123", false, crux.UserSessionPublishKindRFC); strings.Contains(off, "publish action") || !strings.Contains(off, "gh auth login") {
		t.Errorf("disabled guidance changed:\n%s", off)
	}
	if off := sessionGuidance("acme/widgets", "abc123", false, crux.UserSessionPublishKindRFC); strings.Contains(off, ".hive/outbound/publish-") {
		t.Errorf("disabled guidance must not send the agent to the hand-over file:\n%s", off)
	}
	if strings.Contains(g, "\n") {
		t.Errorf("guidance is not one line: %q", g)
	}
}

// A new session in the spek workspace gets the guidance as its first Send,
// delivered once it runs and audited for the creator.
// The chosen output is in the guidance: an RFC session is told to keep the
// RFC kind and title, a feature session to set kind=feature and use a plain
// work title (hivecommons/hive#23574).
func TestSessionGuidanceOutputChoice(t *testing.T) {
	rfc := sessionGuidance("acme/widgets", "abc123", true, crux.UserSessionPublishKindRFC)
	if !strings.Contains(rfc, "output is an RFC") || !strings.Contains(rfc, "`kind` to `rfc`") {
		t.Errorf("RFC guidance lacks the output sentence:\n%s", rfc)
	}
	feature := sessionGuidance("acme/widgets", "abc123", true, crux.UserSessionPublishKindFeature)
	if !strings.Contains(feature, "output is a feature issue") || !strings.Contains(feature, "`kind` to `feature`") {
		t.Errorf("feature guidance lacks the output sentence:\n%s", feature)
	}
	if strings.Contains(feature, "output is an RFC") {
		t.Errorf("feature guidance still names an RFC output:\n%s", feature)
	}
	if legacy := sessionGuidance("acme/widgets", "abc123", true, ""); !strings.Contains(legacy, "output is an RFC") {
		t.Errorf("an empty output must read as RFC:\n%s", legacy)
	}
}

func TestSessionCreateQueuesSpekGuidance(t *testing.T) {
	e := newSessionTestEnv(t, true)
	withGuidanceWorkspace(t, e)
	id := e.create(t, callerRW, "spec it")
	want := sessionGuidance("acme/widgets", id, false, crux.UserSessionPublishKindRFC)
	waitSessionsFor(t, "the guidance Send", func() bool { return len(e.rt.typedTexts()) > 0 })
	if got := e.rt.typedTexts(); len(got) != 1 || got[0] != want {
		t.Fatalf("typed = %q, want the guidance only", got)
	}
	waitSessionsFor(t, "the session_input audit", func() bool {
		for _, a := range e.auditActions() {
			if a.Action == auditSessionInput && a.User == callerRW.user {
				return true
			}
		}
		return false
	})
}

// A session without a workspace has no spek skills to point at: nothing is
// queued.
func TestSessionCreateWithoutWorkspaceQueuesNoGuidance(t *testing.T) {
	e := newSessionTestEnv(t, true)
	e.s.sessionQueueTiming = sessionQueuePacing{poll: time.Millisecond, postDeliver: time.Millisecond}
	e.rt.setCapture("›")
	id := e.create(t, callerRW, "plain")
	if v := e.s.sessionQueueSnapshot(id, callerRW.user); v.Length != 0 {
		t.Errorf("queue = %+v, want empty", v)
	}
	if got := e.rt.typedTexts(); len(got) != 0 {
		t.Errorf("typed = %q, want nothing", got)
	}
}

// A start that fails never delivers the guidance.
func TestSessionGuidanceDroppedWhenTheStartFails(t *testing.T) {
	e := newSessionTestEnv(t, true)
	withGuidanceWorkspace(t, e)
	e.rt.startFn = func(crux.UserSessionSpec) error { return errors.New("clone failed") }
	rec := e.do(t, callerRW, "POST", "/api/sessions", map[string]string{"name": "x", "vendor": "claude"})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body.String())
	}
	id, _ := decodeSessionJSON(t, rec)["session"].(map[string]any)["id"].(string)
	if got := e.waitSettled(t, id); got.Status != sessionStatusFailed {
		t.Fatalf("record = %+v, want failed", got)
	}
	waitSessionsFor(t, "the guidance to be dropped", func() bool {
		return e.s.sessionQueueSnapshot(id, callerRW.user).Length == 0
	})
	if got := e.rt.typedTexts(); len(got) != 0 {
		t.Errorf("typed = %q, want nothing for a session that never ran", got)
	}
}

// Nobody asked for the guidance Send, so it must not fail open into a trust or
// sign-in screen: with auto-answer off and no idle prompt it is dropped.
func TestSessionGuidanceNotTypedWithoutAnIdlePrompt(t *testing.T) {
	e := newSessionTestEnv(t, true)
	withGuidanceWorkspace(t, e)
	off := false
	e.s.deps.Config.Dashboard.Sessions.Autostart = &off
	e.s.sessionQueueTiming.deliverAfter = 20 * time.Millisecond
	e.rt.setCapture("Do you trust the files in this folder?\n❯ 1. Yes\n  2. No")
	id := e.create(t, callerRW, "spec it")
	waitSessionsFor(t, "the guidance to be dropped", func() bool {
		return e.s.sessionQueueSnapshot(id, callerRW.user).Length == 0
	})
	if got := e.rt.typedTexts(); len(got) != 0 {
		t.Errorf("typed = %q, want nothing without an idle prompt", got)
	}
}

// sessionCodexLogoReadyPane is Codex 0.174.0 waiting at its input prompt
// (recorded live; logo cut to four rows). Its braille logo holds spinner
// frames (⠋ ⠙ ⠸), which read as a running turn and dropped the guidance.
const sessionCodexLogoReadyPane = "  >_ OpenAI Codex (v0.174.0)\n" +
	"     ~/repo\n" +
	"        ⢀⣾⣿⣿⡿⠛⠋⠉⠉⣹⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣶⣄\n" +
	"        ⣾⣿⣿⠋ ⢀⣤⣶⣿⣿⣿⠿⠋⠁   ⠉⠻⢿⣿⣿⣧\n" +
	"   ⣰⣿⣿⣿⢿⣿⣿⡇ ⢸⣿⣿⢀⣠⣶⣿⣿⣿⠿⠛⠿⣿⣿⣿⣷⣮⣿⣿⡷\n" +
	"         ⠉⠙⠛⠛⠛⠛⠿⣿⣿⣿⣿⣿⣿⣿⣿⣿⠿⠋\n" +
	"────────────────────────────────────────\n" +
	"› Ask Codex to do anything\n" +
	"────────────────────────────────────────\n" +
	"  gpt-5.6 default · ~/repo\n" +
	"  ← for agents · ? for shortcuts\n"

// The recorded Claude and Codex ready prompts are not bare carets; the startup
// verdict still gets the guidance delivered on them.
func TestSessionGuidanceTypedOnVendorReadyPanes(t *testing.T) {
	for name, c := range map[string]struct{ vendor, pane string }{
		"codex":      {"codex", "› Implement {feature}\n  gpt-5.6 default · /work"},
		"codex logo": {"codex", sessionCodexLogoReadyPane},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSessionTestEnv(t, true)
			withGuidanceWorkspace(t, e)
			e.rt.setCapture(c.pane)
			if sessionPaneIdle(c.vendor, c.pane) {
				t.Fatal("pane is idle by the heuristic; the test covers nothing")
			}
			rec := e.do(t, callerRW, "POST", "/api/sessions", map[string]string{"name": "x", "vendor": c.vendor})
			if rec.Code != http.StatusAccepted {
				t.Fatalf("create = %d: %s", rec.Code, rec.Body.String())
			}
			waitSessionsFor(t, "the guidance Send", func() bool { return len(e.rt.typedTexts()) == 1 })
		})
	}
}

// An empty ❯ composer is idle on Copilot and Claude, so the guidance is typed
// even when the startup fallback is off because the terminal had input
// (Typed) while the composer stayed empty. It used to be dropped (#24217).
func TestSessionGuidanceTypedOnArrowComposerAfterInput(t *testing.T) {
	typed := startupReady
	typed.Typed = true
	for name, c := range map[string]struct{ vendor, pane string }{
		"copilot": {"copilot", copilotIdleArrowPane},
		"claude":  {"claude", "╭──────────╮\n│ ❯        │\n╰──────────╯\n  ? for shortcuts"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSessionTestEnv(t, true)
			// The fake runtime offers claude and codex only; Copilot is
			// registered here so creating a copilot session is not refused
			// as an unknown vendor.
			e.rt.vendors = append(e.rt.vendors, crux.UserSessionVendor{ID: "copilot", Label: "GitHub Copilot", Available: true})
			withGuidanceWorkspace(t, e)
			e.rt.showStartup(typed)
			e.rt.setCapture(c.pane)
			rec := e.do(t, callerRW, "POST", "/api/sessions", map[string]string{"name": "x", "vendor": c.vendor})
			if rec.Code != http.StatusAccepted {
				t.Fatalf("create = %d: %s", rec.Code, rec.Body.String())
			}
			waitSessionsFor(t, "the guidance Send", func() bool { return len(e.rt.typedTexts()) == 1 })
		})
	}
}

// A "started" verdict is not enough on its own: a busy pane, a later prompt
// or a person's typing still keeps the guidance out.
func TestSessionGuidanceStartedButNotReadyNow(t *testing.T) {
	typed := startupReady
	typed.Typed = true
	for name, c := range map[string]struct {
		pane string
		now  crux.UserSessionStartupStep
	}{
		"busy":       {"esc to interrupt", startupReady},
		"permission": {"Allow?", startupPermission},
		"typed":      {"› half a draft", typed},
		"control":    {"› Implement {feature}", startupReady},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSessionTestEnv(t, true)
			e.rt.showStartup(c.now)
			// The fake reports a session it does not know as gone.
			e.rt.alive["id"] = crux.UserSessionProbe{Exists: true}
			e.rt.setCapture(c.pane)
			e.s.sessionStartups = map[string]*sessionStartup{"id": {state: sessionStartupStarted}}
			if got := e.s.sessionStartupReadyNow(e.rt, "id", "codex", c.pane); got != (name == "control") {
				t.Errorf("ready = %v", got)
			}
		})
	}
}

// A session created from Inbox items gets the guidance and the seed
// instruction in ONE Send, guidance first, so the agent's first message names
// the source material. Queued separately, the guidance reached the agent alone
// and it asked the person what to spec before the item arrived (#21996).
func TestSessionCreateWithSeedSendsGuidanceWithTheItem(t *testing.T) {
	e := newSessionTestEnv(t, true)
	withSeedInbox(t, e)
	withGuidanceWorkspace(t, e)
	rec := e.do(t, callerRW, "POST", "/api/sessions", map[string]any{"name": "nate v2", "group": "inbox", "vendor": "claude", "seed_items": []map[string]string{{"source": "plaud", "id": "rec-2"}}})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("create with seed = %d: %s", rec.Code, rec.Body.String())
	}
	id, _ := decodeSessionJSON(t, rec)["session"].(map[string]any)["id"].(string)
	e.waitSeedDeliveryQuiet(t, id)
	typed := e.rt.typedTexts()
	if len(typed) != 1 {
		t.Fatalf("typed %d Sends %q, want the guidance and the item in one", len(typed), typed)
	}
	guidance := sessionGuidance("acme/widgets", id, false, crux.UserSessionPublishKindRFC)
	if !strings.HasPrefix(typed[0], guidance+" ") {
		t.Errorf("first Send does not start with the guidance: %q", typed[0])
	}
	if !strings.Contains(typed[0], ".hive/inbox/plaud-rec-2.md") || !strings.Contains(typed[0], "spek-new") {
		t.Errorf("first Send does not name the Inbox item: %q", typed[0])
	}
}
