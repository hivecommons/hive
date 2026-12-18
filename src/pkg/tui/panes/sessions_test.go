package panes

import (
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/tui/client"
)

func sessionList(sessions ...client.InceptionSession) client.SessionList {
	return client.SessionList{Enabled: true, Sessions: sessions}
}

var (
	triageA = client.InceptionSession{ID: "aaaa1111", Name: "triage", Status: client.SessionStatusRunning}
	triageB = client.InceptionSession{ID: "bbbb2222", Name: "triage", Status: client.SessionStatusRunning}
	ended   = client.InceptionSession{ID: "cccc3333", Name: "old", Status: "ended"}
)

// TestSessionsCursorFollowsTheIDAcrossReloads: the second of two same-named
// sessions is selected, then a re-read returns them in the other order with a
// newcomer on top. The cursor must still be on that session — by id — so
// enter attaches to the one the operator chose, not whatever now occupies its
// row or shares its name.
func TestSessionsCursorFollowsTheIDAcrossReloads(t *testing.T) {
	o := NewSessionsOverlay().SetList(sessionList(triageA, triageB)).Move(1)
	if s, _ := o.Selected(); s.ID != triageB.ID {
		t.Fatalf("selected %q after j, want %q", s.ID, triageB.ID)
	}

	newcomer := client.InceptionSession{ID: "dddd4444", Name: "triage", Status: client.SessionStatusRunning}
	o = o.Reload().SetList(sessionList(newcomer, triageB, triageA))

	next, s, ok := o.BeginAttach()
	if !ok {
		t.Fatal("BeginAttach refused a running selected session")
	}
	if s.ID != triageB.ID {
		t.Errorf("attach addressed to %q after reload, want %q", s.ID, triageB.ID)
	}
	if !next.Pending() {
		t.Error("overlay not pending after BeginAttach")
	}
}

func TestSessionsCursorParksAtTopWhenTheSelectedSessionIsGone(t *testing.T) {
	o := NewSessionsOverlay().SetList(sessionList(triageA, triageB)).Move(1)
	o = o.SetList(sessionList(triageA))
	if s, ok := o.Selected(); !ok || s.ID != triageA.ID {
		t.Errorf("selected %q (ok=%v) after the chosen session vanished, want %q", s.ID, ok, triageA.ID)
	}
}

func TestSessionsBeginAttachRefusesAStoppedSessionAndASecondAttach(t *testing.T) {
	o := NewSessionsOverlay().SetList(sessionList(ended))
	o, _, ok := o.BeginAttach()
	if ok {
		t.Fatal("BeginAttach accepted an ended session")
	}
	if !strings.Contains(o.Notice(), "ended") || !strings.Contains(o.Notice(), ended.ID) {
		t.Errorf("notice %q does not say which session is not running and why", o.Notice())
	}

	o = NewSessionsOverlay().SetList(sessionList(triageA))
	o, _, ok = o.BeginAttach()
	if !ok {
		t.Fatal("first BeginAttach refused")
	}
	if _, _, ok = o.BeginAttach(); ok {
		t.Error("a second attach started while the first was in flight")
	}
	if o = o.EndAttach(""); o.Pending() {
		t.Error("EndAttach left the overlay pending")
	}
}

// TestSessionsViewTellsEmptyDisabledAndDeniedApart: each is a different
// answer and must not read like another.
func TestSessionsViewTellsEmptyDisabledAndDeniedApart(t *testing.T) {
	cases := map[string]struct {
		overlay SessionsOverlay
		want    string
	}{
		"empty":     {NewSessionsOverlay().SetList(sessionList()), sessionsEmptyNote},
		"disabled":  {NewSessionsOverlay().SetList(client.SessionList{}), sessionsDisabledNote},
		"forbidden": {NewSessionsOverlay().SetListError(&client.APIError{StatusCode: http.StatusForbidden}), "access denied"},
		"unauthorized": {
			NewSessionsOverlay().SetListError(&client.APIError{StatusCode: http.StatusUnauthorized}),
			"authentication required",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			view := tc.overlay.View(120)
			if !strings.Contains(view, tc.want) {
				t.Errorf("view does not contain %q:\n%s", tc.want, view)
			}
			for other, oc := range cases {
				if other != name && strings.Contains(view, oc.want) {
					t.Errorf("%s view also reads as %s (%q)", name, other, oc.want)
				}
			}
			if _, ok := tc.overlay.Selected(); ok {
				t.Error("a row is selectable with nothing listed")
			}
		})
	}
}

func TestSessionsViewShowsTheIDOfSameNamedSessions(t *testing.T) {
	view := NewSessionsOverlay().SetList(sessionList(triageA, triageB)).View(120)
	for _, id := range []string{triageA.ID, triageB.ID} {
		if !strings.Contains(view, id) {
			t.Errorf("view does not show id %q; same-named rows are indistinguishable:\n%s", id, view)
		}
	}
}
