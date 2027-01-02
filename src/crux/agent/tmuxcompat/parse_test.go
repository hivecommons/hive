package tmuxcompat

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/agent/sessionbackend"
)

var errClosedForTest = errors.New("no backend")

const (
	sigwinch = syscall.SIGWINCH
	sighup   = syscall.SIGHUP
)

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) write(p []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func (s *syncBuffer) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.b.Reset()
}

func TestSplitArgv(t *testing.T) {
	got := splitArgv([]string{"a", "x", ";", "b;", "c", `text\;`, ";", ";"})
	want := [][]string{{"a", "x"}, {"b"}, {"c", "text;"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestExpand(t *testing.T) {
	now := time.Date(2026, 12, 3, 14, 5, 9, 0, time.UTC)
	values := map[string]string{
		"one": "1", "zero": "0", "empty": "", "name": "hive-a", "path": "/a/b", "loop": "#{E:loop}",
		"session_name": "hive-a", "fmt": "<#{name}>", "clock": "%H", "when": "0", "word": "x",
	}
	vars := func(n string) (string, bool) { v, ok := values[n]; return v, ok }
	for in, want := range map[string]string{
		"plain":                                                "plain",
		"#{name}/#S/##/#,/#x/#":                                "hive-a/hive-a/#/,/#x/#",
		"#{?one,yes,no}#{?zero,yes,no}":                        "yesno",
		"#{?empty,a,}#{?missing,a,b}":                          "b",
		"#{?zero,a,one,b,c}#{?zero,a}":                         "b",
		"#{?#{==:#{name},hive-a},[#{name}],}":                  "[hive-a]",
		"#{?one,a#,b,c}":                                       "a,b",
		"#{?one}":                                              "",
		"#{||:#{zero},#{one}}#{&&:#{zero},#{one}}":             "10",
		"#{==:a,b}#{!=:a,b}#{<:a,b}#{>:a,b}#{<=:a,b}#{>=:a,b}": "011010",
		"#{e|+:2,3} #{e|-:2,3} #{e|*:2,3} #{e|/:7,2} #{e|m:7,2} #{e|/:7,0}":  "5 -1 6 3 1 ",
		"#{e|==:2,2}#{e|!=:2,2}#{e|<:9,10}#{e|>:9,10}#{e|<=:2,2}#{e|>=:2,2}": "101011",
		"#{e|+:#{missing},1}#{e|?:1,1}":                                      "1",
		"#{=3:name}|#{=-1:name}|#{=x:name}|#{=9:name}":                       "hiv|a|hive-a|hive-a",
		"#{E:fmt}#{T:clock}#{l:raw}":                                         "<hive-a>14raw",
		"#{b:path}#{d:path}#{b:#{path}}":                                     "b/ab",
		"#{t:when}#{t:name}":                                                 time.Unix(0, 0).Format(time.ANSIC),
		"#{nosuch:name}#{missing}":                                           "",
		"#{E:loop}":                                                          "",
		"a#{open":                                                            "a",
		"%H:%M:%S %d-%b-%y %Y%% %q %s":                                       "14:05:09 03-Dec-26 2026% %q 1796306709",
	} {
		if got := expandTime(in, vars, now); got != want {
			t.Errorf("%s = %q, want %q", in, got, want)
		}
	}
	if got := stripStyles("a#[fg=red]b#[x"); got != "ab" {
		t.Errorf("stripStyles: %q", got)
	}
}

func TestParseMouse(t *testing.T) {
	for in, want := range map[string]struct {
		ev      mouseEvent
		n       int
		partial bool
	}{
		"\x1b[<0;3;4Mrest": {ev: mouseEvent{x: 2, y: 3}, n: 9},
		"\x1b[<0;3;4m":     {ev: mouseEvent{x: 2, y: 3, release: true}, n: 9},
		"\x1b[<0;3":        {partial: true},
		"\x1b[":            {partial: true},
		"\x1b":             {},
		"\x1b[A.":          {},
		"\x1b[<x;yM":       {},
	} {
		ev, n, partial := parseMouse([]byte(in))
		if n != want.n || partial != want.partial || n > 0 && ev != want.ev {
			t.Errorf("%q: %+v %d %v", in, ev, n, partial)
		}
	}
}

func TestKeyLen(t *testing.T) {
	for in, want := range map[string]int{"a": 1, "é1": 2, "\x1b": 1, "\x1b[5~x": 4, "\x1bOAx": 3, "\x1bx": 1, "\x1b[1": 3} {
		if got := keyLen([]byte(in)); got != want {
			t.Errorf("%q: %d, want %d", in, got, want)
		}
	}
}

// TestMain lets the test binary stand in for the crux-tmux program, which
// starts its server by running itself. A child spawned with the fake-server
// env var serves on the test fake backend, so the server's serving path runs
// in a default build too (TestServerMainServesAndExitsClean).
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == serverArg {
		if os.Getenv(fakeServerBackendEnv) == "1" {
			newBackend = func() (sessionbackend.Backend, error) { return fakeBackend{}, nil }
		}
		os.Exit(Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}
