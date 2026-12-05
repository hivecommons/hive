package betty

import "testing"

// TestParseModeCommand pins the exact phrases the persona recognizes as
// explicit mode commands, tolerant of speech-to-text spellings and chat
// phrasing. Voice and chat lines are parsed by the same function.
func TestParseModeCommand(t *testing.T) {
	cases := []struct {
		text string
		want string
	}{
		// Force 1:1.
		{"go one-on-one", ModeOneOnOne},
		{"go into one on one", ModeOneOnOne},
		{"switch to one-on-one mode", ModeOneOnOne},
		{"solo mode please", ModeOneOnOne},
		{"let's do one on one", ModeOneOnOne},
		{"just you and me", ModeOneOnOne},
		{"Betty, can you switch to one on one mode?", ModeOneOnOne},
		{"one on 1", ModeOneOnOne},
		{"private mode", ModeOneOnOne},
		// Return to group.
		{"back to group mode", ModeGroup},
		{"back to the group", ModeGroup},
		{"listen to the room", ModeGroup},
		{"listen to everyone", ModeGroup},
		{"group mode", ModeGroup},
		{"switch to group mode please", ModeGroup},
		{"back to everybody", ModeGroup},
		// Reset.
		{"go back to automatic mode", ModeAuto},
		{"switch to auto mode", ModeAuto},
		{"reset mode", ModeAuto},
		{"back to normal", ModeAuto},
		// The last mode named wins.
		{"go from one on one back to group mode", ModeGroup},
		{"go from group mode to one on one", ModeOneOnOne},
		// Not commands: a question about the mode, an unrelated line, and
		// the pause command.
		{"what is group mode?", ""},
		{"how does solo mode work?", ""},
		{"the deploy window is tight", ""},
		{"just listen", ""},
	}
	for _, c := range cases {
		if got := parseModeCommand(c.text); got != c.want {
			t.Errorf("parseModeCommand(%q) = %q, want %q", c.text, got, c.want)
		}
	}
}

// TestRestoreMode checks a persisted manual mode survives the engine rebuild
// on a reconnect: it sets the mode without announcing anything, and an empty
// or auto value restores automatic detection.
func TestRestoreMode(t *testing.T) {
	e := New(Settings{}, Deps{})
	e.RestoreMode(ModeOneOnOne)
	if !e.oneOnOneWanted() {
		t.Fatal("restored one-on-one mode is not active")
	}
	e.RestoreMode(ModeGroup)
	if e.oneOnOneWanted() {
		t.Fatal("restored group mode still treats unnamed lines as hers")
	}
	e.RestoreMode(ModeAuto)
	if e.oneOnOneWanted() {
		t.Fatal("auto mode with no participants is not a 1:1")
	}
	e.RestoreMode("bogus")
	if e.manualMode != "" {
		t.Fatalf("an unknown persisted mode was applied: %q", e.manualMode)
	}
}

// TestModeCommandPhrasesLocalized checks every language confirms the reset,
// and that forcing a mode reuses the existing localized 1:1 lines.
func TestModeCommandPhrasesLocalized(t *testing.T) {
	for lang, ph := range localized {
		if ph.modeAutoAck == "" {
			t.Errorf("%s: modeAutoAck is blank", lang)
		}
		if ph.oneOnOneEnter == "" || ph.oneOnOneLeave == "" {
			t.Errorf("%s: 1:1 transition lines are blank", lang)
		}
	}
}
