package dashboard

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// api_sessions_jam_test.go covers the server-side jam session: the shared
// design session the meeting persona starts when an approved draft asks for
// one. It must be shared from birth, named and seeded like a person's
// create, captured by pluk once running, and accept queued input through the
// same Send path — while a private session must refuse it.

// jamAttach is a recorded AttachPluk call.
type jamAttach struct {
	id, vendor string
}

// attachPluk implements the optional plukAttacher on the fake runtime.
func (f *fakeSessionRuntime) AttachPluk(id, vendor string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.plukAttaches = append(f.plukAttaches, jamAttach{id: id, vendor: vendor})
	return "/var/run/pluk/logs/hive-sess-" + id + ".jsonl", nil
}

func (f *fakeSessionRuntime) plukAttachCalls() []jamAttach {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]jamAttach(nil), f.plukAttaches...)
}

// newJamTestEnv is a sessions-enabled env with pluk attach pacing shrunk and
// the pane showing an idle prompt, so queued seeds and input deliver at once.
func newJamTestEnv(t *testing.T) *sessionTestEnv {
	t.Helper()
	e := newSessionTestEnv(t, true)
	e.s.sessionQueueTiming = sessionQueuePacing{poll: time.Millisecond, postDeliver: time.Millisecond}
	jamPlukPoll = time.Millisecond
	t.Cleanup(func() { jamPlukPoll = time.Second })
	e.rt.setCapture("›")
	// Workers and startup auto-answer loops can touch the store or audit log
	// after the test returns, and must finish before jamPlukPoll resets or
	// TempDir cleanup runs.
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
		waitSessionsFor(t, "every startup loop to stop", func() bool {
			e.s.sessionStartupMu.Lock()
			defer e.s.sessionStartupMu.Unlock()
			for _, st := range e.s.sessionStartups {
				if st.state != sessionStartupStarted && st.state != sessionStartupUnknown {
					return false
				}
			}
			return true
		})
	})
	return e
}

// createJam starts a seeded jam session and waits for it to run, its start
// worker and seed delivery to finish writing, and pluk capture to attach
// before cleanup restores jamPlukPoll or removes TempDir.
func createJam(t *testing.T, e *sessionTestEnv, name string) (*JamSession, sessionRecord) {
	t.Helper()
	js, err := e.s.CreateJamSession(JamSessionOptions{Name: name, Vendor: "claude", Creator: "Betty",
		Files: []JamSessionFile{{Name: "meetings-act-123.md", Data: []byte("# Inbox source material\n\nenveloped draft")}}})
	if err != nil {
		t.Fatalf("CreateJamSession: %v", err)
	}
	rec := e.waitSettled(t, js.ID)
	if rec.Status != sessionStatusRunning {
		t.Fatalf("jam session settled as %s (%s), want running", rec.Status, rec.Error)
	}
	t.Cleanup(func() {
		waitSessionsFor(t, "jam pluk attach to finish", func() bool {
			for _, a := range e.rt.plukAttachCalls() {
				if a.id == js.ID {
					return true
				}
			}
			return false
		})
	})
	e.waitSeedSessionQuiet(t, js.ID)
	return js, rec
}

func TestCreateJamSessionIsSharedFromBirth(t *testing.T) {
	e := newJamTestEnv(t)
	e.s.deps.Config.Dashboard.PublicURL = "https://hive.example.org"

	js, rec := createJam(t, e, "onboarding-flow")
	if !rec.Shared {
		t.Fatalf("a jam session must be shared from birth")
	}
	if rec.Group != jamSessionGroup || rec.Creator != "Betty" || rec.Vendor != "claude" {
		t.Fatalf("jam record is %q/%q/%q, want %q/%q/%q", rec.Group, rec.Creator, rec.Vendor, jamSessionGroup, "Betty", "claude")
	}
	if js.ID != rec.ID || js.Name != "onboarding-flow" || !js.Shared || js.TmuxName != sessionTmuxPrefix+rec.ID {
		t.Fatalf("JamSession view is %+v for record %+v", js, rec)
	}
	wantURL := "https://hive.example.org/#section-sessions-section?session=" + js.ID
	if js.URL != wantURL {
		t.Fatalf("jam URL is %q, want %q", js.URL, wantURL)
	}
	// Every role may watch a shared session: the read role's list shows it.
	body := e.do(t, callerRead, "GET", "/api/sessions", nil)
	if body.Code != http.StatusOK {
		t.Fatalf("read role session list = %d: %s", body.Code, body.Body.String())
	}
	if !strings.Contains(body.Body.String(), js.ID) {
		t.Fatalf("the read role cannot see the shared jam session: %s", body.Body.String())
	}
}

func TestCreateJamSessionSeedsTheDraftOnceRunning(t *testing.T) {
	e := newJamTestEnv(t)

	js, _ := createJam(t, e, "calendar-sync")
	waitSessionsFor(t, "the seed instruction to be queued", func() bool {
		for _, typed := range e.rt.typedTexts() {
			if strings.Contains(typed, "spek-new") {
				return true
			}
		}
		return false
	})
	files := e.rt.storedInboxFiles()
	if len(files) != 1 || files[0].id != js.ID || files[0].name != "meetings-act-123.md" {
		t.Fatalf("the seed file was not written into the session: %+v", files)
	}
	// The typed instruction is the fixed one over the file path, never the
	// draft's text.
	typed := e.rt.typedTexts()
	if len(typed) != 1 {
		t.Fatalf("got %d queued sends, want only the seed instruction: %q", len(typed), typed)
	}
	if !strings.Contains(typed[0], ".hive/inbox/meetings-act-123.md") || !strings.Contains(typed[0], "spek-new") {
		t.Fatalf("the queued instruction is not the seed instruction: %q", typed[0])
	}
	if strings.Contains(typed[0], "enveloped draft") {
		t.Fatalf("the queued instruction carries the draft's text: %q", typed[0])
	}
}

func TestCreateJamSessionAttachesPlukOnceRunning(t *testing.T) {
	e := newJamTestEnv(t)

	js, _ := createJam(t, e, "search-ranking")
	var attaches []jamAttach
	waitSessionsFor(t, "the jam pluk attach", func() bool {
		attaches = e.rt.plukAttachCalls()
		return len(attaches) == 1
	})
	if attaches[0].id != js.ID || attaches[0].vendor != "claude" {
		t.Fatalf("pluk attached to %+v, want session %s as claude", attaches[0], js.ID)
	}
}

func TestCreateJamSessionRejectsBadInput(t *testing.T) {
	e := newJamTestEnv(t)
	for _, tc := range []struct {
		name string
		opts JamSessionOptions
		want string
	}{
		{"no name", JamSessionOptions{Name: "  ", Vendor: "claude", Creator: "Betty"}, "name"},
		{"no creator", JamSessionOptions{Name: "x", Vendor: "claude", Creator: " "}, "who asked"},
		{"unknown vendor", JamSessionOptions{Name: "x", Vendor: "nope", Creator: "Betty"}, "unknown session vendor"},
		{"unavailable vendor", JamSessionOptions{Name: "x", Vendor: "goose", Creator: "Betty"}, "not installed"},
		{"escaping seed name", JamSessionOptions{Name: "x", Vendor: "claude", Creator: "Betty",
			Files: []JamSessionFile{{Name: "../../etc/passwd", Data: []byte("x")}}}, "plain file name"},
	} {
		if _, err := e.s.CreateJamSession(tc.opts); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: CreateJamSession(%+v) = %v, want an error containing %q", tc.name, tc.opts, err, tc.want)
		}
	}
}

func TestCreateJamSessionWithoutSessionsEnabled(t *testing.T) {
	e := newSessionTestEnv(t, false)
	if _, err := e.s.CreateJamSession(JamSessionOptions{Name: "x", Vendor: "claude", Creator: "Betty"}); err == nil || !strings.Contains(err.Error(), "not enabled") {
		t.Fatalf("CreateJamSession with sessions off = %v, want the not-enabled error", err)
	}
}

func TestSendJamInputQueuesIntoTheSharedSession(t *testing.T) {
	e := newJamTestEnv(t)
	js, _ := createJam(t, e, "lobby-timeout")

	if err := e.s.SendJamInput(js.ID, "Ana", "Make the lobby timeout five minutes."); err != nil {
		t.Fatalf("SendJamInput: %v", err)
	}
	waitSessionsFor(t, "the jam input to be delivered", func() bool {
		for _, typed := range e.rt.typedTexts() {
			if strings.Contains(typed, "five minutes") {
				return true
			}
		}
		return false
	})
	// A control character is refused, exactly as a dashboard Send.
	if err := e.s.SendJamInput(js.ID, "Ana", "bad\x1b[2Ainput"); err == nil {
		t.Fatalf("SendJamInput accepted an escape character")
	}
}

func TestSendJamInputRefusesPrivateAndUnknownSessions(t *testing.T) {
	e := newJamTestEnv(t)
	// A person's private session through the ordinary API.
	id := e.create(t, callerRW, "mine")
	if err := e.s.SendJamInput(id, "Ana", "hello"); err == nil || !strings.Contains(err.Error(), "shared") {
		t.Fatalf("SendJamInput into a private session = %v, want the shared-only error", err)
	}
	if err := e.s.SendJamInput("deadbeef00", "Ana", "hello"); err == nil {
		t.Fatalf("SendJamInput into an unknown session succeeded")
	}
}
