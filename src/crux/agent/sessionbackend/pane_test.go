package sessionbackend

import (
	"strings"
	"testing"
)

func filterAll(chunks []string, csi func([]byte) []byte) string {
	var f screenFilter
	var out strings.Builder
	for _, c := range chunks {
		f.feed([]byte(c), func(b []byte) { out.Write(b) }, csi)
	}
	return out.String()
}

func TestScreenFilterFindsSequencesAcrossReads(t *testing.T) {
	const in = "a\x1b[?1049h\x1b[31mred\x1b[0m\x1b]0;t[2J\x07\x1b[2Jend\x1b[?25lx\x1b(B"
	want := strings.NewReplacer("\x1b[?1049h", "<\x1b[?1049h>", "\x1b[2J", "<\x1b[2J>", "\x1b[?25l", "<\x1b[?25l>").Replace(in)
	mark := func(seq []byte) []byte { return []byte("<" + string(seq) + ">") }
	if got := filterAll([]string{in}, mark); got != want {
		t.Errorf("one read: %q, want %q", got, want)
	}
	for i := 1; i < len(in); i++ {
		if got := filterAll([]string{in[:i], in[i:]}, mark); got != want {
			t.Errorf("split at %d: %q, want %q", i, got, want)
		}
	}
	if got := filterAll(strings.Split(in, ""), mark); got != want {
		t.Errorf("byte by byte: %q, want %q", got, want)
	}
}

func TestScreenFilterGivesUpOnMalformedSequences(t *testing.T) {
	drop := func([]byte) []byte { return nil }
	for _, in := range []string{
		"\x1b[1\nJ ok", // control character inside
		"\x1b[" + strings.Repeat("1", 80) + "h end", // absurdly long
	} {
		if got := filterAll([]string{in}, drop); got != in {
			t.Errorf("%q became %q", in, got)
		}
	}
}

func TestRewriteCSI(t *testing.T) {
	for _, tc := range []struct {
		in               string
		alt, home, onAlt bool
		want             string
	}{
		{in: "\x1b[?1049h", want: ""},
		{in: "\x1b[?1049h", alt: true, want: "\x1b[?1049h"},
		{in: "\x1b[?25;1049;2004l", want: "\x1b[?25;2004l"},
		{in: "\x1b[4h", want: "\x1b[4h"},
		{in: "\x1b[2J", want: "\x1b[22J"},
		{in: "\x1b[2J", onAlt: true, want: "\x1b[2J"},
		{in: "\x1b[J", home: true, want: "\x1b[22J"},
		{in: "\x1b[J", want: "\x1b[J"},
		{in: "\x1b[1J", home: true, want: "\x1b[1J"},
		{in: "\x1b[3J", want: "\x1b[3J"},
	} {
		got := rewriteCSI([]byte(tc.in), tc.alt, func() bool { return tc.home }, func() bool { return !tc.onAlt })
		if string(got) != tc.want {
			t.Errorf("%+v: got %q", tc, got)
		}
	}
}

func TestPainterSendsOnlyChanges(t *testing.T) {
	var p Painter
	f := Frame{Cols: 10, Lines: []string{"one", "two"}, Cursor: true, Modes: map[int]bool{2004: true}}
	first := p.Paint(f)
	for _, want := range []string{"\x1b[2J", "one", "two", "\x1b[?2004h", "\x1b[1;1H\x1b[?25h"} {
		if !strings.Contains(first, want) {
			t.Errorf("first frame lacks %q: %q", want, first)
		}
	}
	if got := p.Paint(f); got != "" {
		t.Errorf("unchanged frame painted %q", got)
	}
	f.Lines, f.CursorX = []string{"one", "2"}, 1
	got := p.Paint(f)
	if strings.Contains(got, "one") || !strings.Contains(got, "\x1b[2;1H\x1b[0m\x1b[2K2") || !strings.Contains(got, "\x1b[1;2H") {
		t.Errorf("second frame: %q", got)
	}
	f.Modes, f.Cols = nil, 12
	if got := p.Paint(f); !strings.Contains(got, "\x1b[?2004l") || !strings.Contains(got, "one") {
		t.Errorf("after a resize: %q", got)
	}
}

func TestExactEnv(t *testing.T) {
	o := SpawnOptions{Env: []string{"ONLY=this"}, ExactEnv: true}
	if got := o.environ(); len(got) != 1 || got[0] != "ONLY=this" {
		t.Errorf("exact environment is %v", got)
	}
	o.ExactEnv = false
	if got := strings.Join(o.environ(), " "); !strings.Contains(got, "TERM=xterm-256color ONLY=this") {
		t.Errorf("default environment is %v", got)
	}
}
