package betty

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/meetings/actions"
)

// TestDraftTitleFromRequest covers the request line as the title when the
// request names no subject: the wake word and the lead words that ask go,
// everything that says what to do stays.
func TestDraftTitleFromRequest(t *testing.T) {
	cases := map[string]string{
		"let's start a design session":               "Start a design session",
		"lets start a design session.":               "Start a design session",
		"please open an issue for the lobby timeout": "Open an issue for the lobby timeout",
		"can you write an rfc for calendar sync":     "Write an rfc for calendar sync",
		"make that an rfc":                           "",
		"design that":                                "",
		"that":                                       "",
		"":                                           "",
		"   ":                                        "",
		"design a feature that exports meeting notes.": "Design a feature that exports meeting notes",
	}
	for rest, want := range cases {
		if got := draftTitleFromRequest(rest); got != want {
			t.Errorf("draftTitleFromRequest(%q) = %q, want %q", rest, got, want)
		}
	}
}

// TestDraftContextSkipsChatter pins the body's context window: recent
// substantive lines, no acknowledgements, no extemporising, no repeat of the
// subject.
func TestDraftContextSkipsChatter(t *testing.T) {
	lines := []recentLine{
		{Who: "A", Text: "We'll start a design session with us, and Spektacular does its thing"},
		{Who: "B", Text: "Yeah."},
		{Who: "A", Text: "Let's see, she just thought we invoke turtles."},
		{Who: "A", Text: "Betty will prompt us with the design questions"},
	}
	got := draftContext(lines, "")
	if len(got) != 2 {
		t.Fatalf("context = %+v, want the two substantive lines", got)
	}
	if got[0].Text != lines[0].Text || got[1].Text != lines[3].Text {
		t.Fatalf("context order = %+v", got)
	}
	if got := draftContext(nil, ""); len(got) != 0 {
		t.Fatalf("nil context = %+v", got)
	}
}

// TestDraftFromAddressedRequestUsesRequestLine is the regression for the
// real hive transcript of 2026-12-04: "Betty, let's start a design session."
// was drafted with the title and body taken from the chatter around it
// ("Let's see, she just thought we invoke turtles."). The title must be the
// addressed request, and the body the request plus the nearest substantive
// lines, never the trailing extemporising.
func TestDraftFromAddressedRequestUsesRequestLine(t *testing.T) {
	r := newActionRig(t, nil, nil)
	for _, l := range []recentLine{
		{Who: "andy", Text: "We'll start a design session with us, and then what she does is, Spektacular does what it does in the session."},
		{Who: "andy", Text: "The dashboard for hive commons, and what I want to do is say-"},
		{Who: "James", Text: "Yeah."},
		{Who: "andy", Text: "Let's see, she just thought we invoke turtles."},
		{Who: "andy", Text: "Betty, let's start a design session."},
	} {
		r.e.Observe(Line{Who: l.Who, Text: l.Text, Spoken: true})
	}
	rep := r.reply()
	if rep.Trigger != TriggerAction || !strings.Contains(rep.Text, "Start a design session") {
		t.Fatalf("confirmation %+v", rep)
	}
	d := r.only()
	if d.Type != actions.TypeSpek {
		t.Fatalf("type %q, want spek", d.Type)
	}
	if d.Title != "Start a design session" {
		t.Fatalf("title %q, want the addressed request", d.Title)
	}
	if strings.Contains(d.Body, "turtles") || strings.Contains(d.Body, "Yeah.") {
		t.Fatalf("body carries chatter: %q", d.Body)
	}
	if !strings.Contains(d.Body, "asked for a Spek session") || !strings.Contains(d.Body, "Betty, let's start a design session.") {
		t.Fatalf("body %q", d.Body)
	}
	if !strings.Contains(d.Body, "We'll start a design session with us") {
		t.Fatalf("body drops the nearest substantive context: %q", d.Body)
	}
	if !strings.Contains(d.Excerpt, "Betty, let's start a design session.") {
		t.Fatalf("excerpt %q", d.Excerpt)
	}
}
