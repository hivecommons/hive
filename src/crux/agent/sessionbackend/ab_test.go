package sessionbackend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The tmux vs libghostty-vt A/B (crux#216). It drives the seam itself, so
// both arms run the same code and the numbers are those of the backends a
// host would select, not of a stand-in. Protocol, options and filed results:
// docs/tmux-vs-libghostty-ab.md.
//
//	CRUX_SB_AB=1 go test -count=1 -v -run '^TestAB$' ./agent/sessionbackend/
//
// CRUX_SESSION_BACKEND picks the arm (libghostty needs -tags libghostty).
const (
	abEnv       = "CRUX_SB_AB"         // non-empty enables TestAB
	abNsEnv     = "CRUX_SB_AB_NS"      // session counts, default 1,20,50
	abArgvEnv   = "CRUX_SB_AB_ARGV"    // real CLI argv, split on spaces; default synthetic
	abSettleEnv = "CRUX_SB_AB_SETTLE"  // how long the sessions may take to settle, default 20s
	abOutEnv    = "CRUX_SB_AB_OUT"     // append the JSON result line to this file
	abPassEnv   = "CRUX_SB_AB_PASSENV" // comma-separated names copied from the test's env into each session

	abDriverEnv = "CRUX_SB_AB_DRIVER" // internal: worker pid file of the crash-test child

	abLines    = 2000 // synthetic scrollback rows per session
	abCaptures = 5    // timed captures per session
)

type abPoint struct {
	N            int     `json:"n"`
	OwnerPssKiB  int     `json:"owner_pss_kib"`
	OwnerRssKiB  int     `json:"owner_rss_kib"`
	CaptureP50Us float64 `json:"capture_p50_us"`
	CaptureP95Us float64 `json:"capture_p95_us"`
	MinScreen    int     `json:"min_screen_bytes"` // smallest capture; 0 = a CLI drew nothing
}

type abResult struct {
	Backend          Kind            `json:"backend"`
	Workload         string          `json:"workload"`
	Points           []abPoint       `json:"points"`
	MarginalPssKiB   float64         `json:"marginal_pss_kib_per_session"`
	FailureModes     map[string]bool `json:"failure_modes"`
	RetainedLines    int             `json:"retained_lines_of_2000"`
	FirstScreenLines []string        `json:"first_screen_lines,omitempty"`
}

func TestAB(t *testing.T) {
	if os.Getenv(abEnv) == "" {
		t.Skipf("measurement, not a check: set %s=1 to run it", abEnv)
	}
	b, err := Select()
	if err != nil {
		t.Fatal(err)
	}
	settle := 20 * time.Second
	if v := os.Getenv(abSettleEnv); v != "" {
		if settle, err = time.ParseDuration(v); err != nil {
			t.Fatalf("%s: %v", abSettleEnv, err)
		}
	}
	res := abRun(t, b, abCounts(t, os.Getenv(abNsEnv)), strings.Fields(os.Getenv(abArgvEnv)),
		abPassedEnv(os.Getenv(abPassEnv)), settle)
	line, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("AB %s", line)
	if path := os.Getenv(abOutEnv); path != "" {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := fmt.Fprintf(f, "%s\n", line); err != nil {
			t.Fatal(err)
		}
	}
}

// TestABSmoke runs the harness at a token scale on every backend built in,
// so it cannot rot between filed runs. For tmux it also pins the behaviour
// the A/B compares libghostty-vt against; libghostty's own answers are
// logged, not asserted, because they are what the A/B is there to find out.
func TestABSmoke(t *testing.T) {
	for _, k := range []Kind{KindTmux, KindLibghostty} {
		t.Run(string(k), func(t *testing.T) {
			b, err := New(string(k))
			if errors.Is(err, ErrUnavailable) {
				t.Skip(err)
			}
			if err != nil {
				t.Fatal(err)
			}
			res := abRun(t, b, []int{1, 2}, nil, nil, 10*time.Second)
			line, err := json.Marshal(res)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("AB %s", line)
			for _, p := range res.Points {
				if p.CaptureP50Us <= 0 || p.MinScreen <= 0 {
					t.Errorf("N=%d measured nothing: %+v", p.N, p)
				}
			}
			if k != KindTmux {
				return
			}
			want := map[string]bool{
				"answers_cursor_position_query":       true,
				"joins_wrapped_lines":                 true,
				"session_survives_supervisor_sigkill": true,
				// The socket name carries the supervisor's pid, so the
				// session outlives it but a restarted one cannot find it.
				"restarted_supervisor_reaches_session": false,
			}
			if !maps.Equal(res.FailureModes, want) {
				t.Errorf("tmux failure modes = %v, want %v", res.FailureModes, want)
			}
			if res.RetainedLines != abLines {
				t.Errorf("tmux retained %d of %d lines", res.RetainedLines, abLines)
			}
		})
	}
}

// abPassedEnv returns NAME=value for each comma-separated name in v that is
// set. The seam passes a session only its allowlisted environment, so a real
// CLI behind a TLS-intercepting proxy needs the proxy and CA variables named
// here (for example HTTPS_PROXY,NODE_EXTRA_CA_CERTS). Only the names reach
// the result line, never the values.
func abPassedEnv(v string) []string {
	var env []string
	for _, name := range strings.Split(v, ",") {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		if val, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+val)
		}
	}
	return env
}

// abRun measures b at each session count in ns. An empty argv means the
// synthetic workload; env is added to every session's environment.
func abRun(t *testing.T, b Backend, ns []int, argv, env []string, settle time.Duration) abResult {
	t.Helper()
	res := abResult{Backend: b.Kind(), Workload: strings.Join(argv, " ")}
	synthetic := len(argv) == 0
	if synthetic {
		res.Workload = "synthetic"
		argv = []string{"sh", "-c", fmt.Sprintf(
			"i=0; while [ $i -lt %d ]; do i=$((i+1)); echo \"row-$i %s\"; done; exec sleep 600",
			abLines, strings.Repeat("x", 40))}
	}
	var sessions []Session
	t.Cleanup(func() {
		for _, s := range sessions {
			_ = s.Kill()
		}
	})
	for _, n := range ns {
		for len(sessions) < n {
			s, err := b.Spawn(SpawnOptions{ID: fmt.Sprintf("ab-%d", len(sessions)), Argv: argv, Env: env})
			if err != nil {
				t.Fatalf("Spawn at N=%d: %v", len(sessions), err)
			}
			sessions = append(sessions, s)
		}
		// One shared deadline: a TUI with a spinner never goes idle, and
		// waiting it out per session would take N times as long.
		ctx, cancel := context.WithTimeout(context.Background(), settle)
		for _, s := range sessions {
			_ = s.WaitIdle(ctx, time.Second)
		}
		cancel()
		p := abMeasure(t, sessions)
		p.OwnerPssKiB, p.OwnerRssKiB = abOwnerMemory(t, b)
		for i, s := range sessions {
			if s.Exited() {
				out, _ := s.Capture()
				t.Fatalf("session %d exited during the run; screen: %q", i, out)
			}
		}
		res.Points = append(res.Points, p)
	}
	if first, last := res.Points[0], res.Points[len(res.Points)-1]; last.N > first.N {
		res.MarginalPssKiB = float64(last.OwnerPssKiB-first.OwnerPssKiB) / float64(last.N-first.N)
	}
	if !synthetic {
		out, _ := sessions[0].Capture()
		for _, l := range strings.Split(out, "\n") {
			if l = strings.TrimSpace(l); l != "" && len(res.FirstScreenLines) < 8 {
				res.FirstScreenLines = append(res.FirstScreenLines, l)
			}
		}
	}
	res.FailureModes, res.RetainedLines = abFailureModes(t, b)
	return res
}

func abCounts(t *testing.T, v string) []int {
	t.Helper()
	if v == "" {
		return []int{1, 20, 50}
	}
	var ns []int
	for _, f := range strings.Split(v, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(f))
		if err != nil || n < 1 || (len(ns) > 0 && n <= ns[len(ns)-1]) {
			t.Fatalf("%s=%q: want increasing positive counts", abNsEnv, v)
		}
		ns = append(ns, n)
	}
	return ns
}

func abMeasure(t *testing.T, sessions []Session) abPoint {
	t.Helper()
	p := abPoint{N: len(sessions), MinScreen: -1}
	var lat []time.Duration
	for range abCaptures {
		for _, s := range sessions {
			start := time.Now()
			out, err := s.Capture()
			lat = append(lat, time.Since(start))
			if err != nil {
				t.Fatalf("Capture %s: %v", s.ID(), err)
			}
			if n := len(strings.TrimSpace(out)); p.MinScreen < 0 || n < p.MinScreen {
				p.MinScreen = n
			}
		}
	}
	slices.Sort(lat)
	us := func(q float64) float64 {
		return float64(lat[int(q*float64(len(lat)-1))].Nanoseconds()) / 1000
	}
	p.CaptureP50Us, p.CaptureP95Us = us(0.50), us(0.95)
	return p
}

// abOwnerMemory reads the process that holds the terminals: the tmux server,
// or this process for an in-process backend; zero where /proc has no
// smaps_rollup (not Linux). An in-process figure includes the Go test
// runtime, so compare arms on the marginal cost, not on one point.
func abOwnerMemory(t *testing.T, b Backend) (pss, rss int) {
	t.Helper()
	pid := strconv.Itoa(os.Getpid())
	if tb, ok := b.(*TmuxBackend); ok {
		out, err := tb.cmd("display-message", "-p", "#{pid}").Output()
		if err != nil {
			t.Fatalf("tmux server pid: %v", err)
		}
		pid = strings.TrimSpace(string(out))
	}
	data, err := os.ReadFile(filepath.Join("/proc", pid, "smaps_rollup"))
	if err != nil {
		t.Logf("memory not measured, needs Linux smaps_rollup: %v", err)
		return 0, 0
	}
	for _, l := range strings.Split(string(data), "\n") {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		switch f[0] {
		case "Pss:":
			pss, _ = strconv.Atoi(f[1])
		case "Rss:":
			rss, _ = strconv.Atoi(f[1])
		}
	}
	return pss, rss
}

// abFailureModes records what each backend does, without judging it: these
// are the differences the conformance suite does not cover.
func abFailureModes(t *testing.T, b Backend) (modes map[string]bool, retained int) {
	t.Helper()
	modes = map[string]bool{}

	// Agent TUIs ask the terminal for the cursor position (DSR 6) and may
	// stall or abort without a reply. ESC is shown as '!'.
	s := spawnIdle(t, b, SpawnOptions{ID: "ab-dsr", Argv: []string{"sh", "-c",
		"stty raw -echo min 0 time 20; printf '\\033[6n'; r=$(dd bs=32 count=1 2>/dev/null | tr '\\033' '!'); " +
			"stty sane; printf 'reply=[%s]\\n' \"$r\"; exec sleep 60"}})
	modes["answers_cursor_position_query"] = strings.Contains(abWaitFor(t, s, "reply=["), "reply=[!")

	// A line wider than the terminal: one logical line, or split rows.
	wide := strings.Repeat("w", 300)
	s = spawnIdle(t, b, SpawnOptions{ID: "ab-wrap", Argv: []string{"sh", "-c", "echo " + wide + "; echo end; exec sleep 60"}})
	modes["joins_wrapped_lines"] = strings.Contains(abWaitFor(t, s, "end"), wide)

	s = spawnIdle(t, b, SpawnOptions{ID: "ab-scrollback", Argv: []string{"sh", "-c", fmt.Sprintf(
		"i=0; while [ $i -lt %d ]; do i=$((i+1)); echo row-$i; done; echo end; exec sleep 60", abLines)}})
	retained = strings.Count(abWaitFor(t, s, "end"), "row-")

	modes["session_survives_supervisor_sigkill"], modes["restarted_supervisor_reaches_session"] = abCrash(t, b)
	return modes, retained
}

func abWaitFor(t *testing.T, s Session, want string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		out, err := s.Capture()
		if err == nil && strings.Contains(out, want) {
			return out
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never showed %q: %q, %v", s.ID(), want, out, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// abCrash spawns a session from a child process (the supervisor), kills the
// child with SIGKILL, and reports whether the session's process is still
// alive and whether a backend in another process, which is what a restarted
// supervisor has, can capture it. The seam has no way to attach to an
// existing session, so an in-process backend is never reachable.
func abCrash(t *testing.T, b Backend) (survives, reachable bool) {
	t.Helper()
	pidFile := filepath.Join(t.TempDir(), "worker.pid")
	child := exec.Command(os.Args[0], "-test.run=^TestABDriver$")
	child.Env = append(os.Environ(), abDriverEnv+"="+pidFile, EnvVar+"="+string(b.Kind()))
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	worker := 0
	for deadline := time.Now().Add(10 * time.Second); worker == 0 && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
		data, _ := os.ReadFile(pidFile)
		if strings.HasSuffix(string(data), "\n") {
			worker, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		}
	}
	_ = child.Process.Kill()
	_ = child.Wait()
	if tb, ok := b.(*TmuxBackend); ok {
		old := &TmuxBackend{socket: fmt.Sprintf("crux-sb-%d", child.Process.Pid)}
		defer func() { _ = old.cmd("kill-server").Run() }()
		_, err := (&tmuxSession{backend: tb, id: "ab-crash"}).Capture()
		reachable = err == nil
	}
	if worker == 0 {
		t.Error("the crash-test session never reported its pid")
		return false, reachable
	}
	time.Sleep(time.Second) // let a hangup from a closed PTY master land
	return abAlive(worker), reachable
}

// abAlive is false for a zombie too: a container without a reaping init
// keeps a dead worker's pid around.
func abAlive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	return err != nil || !strings.Contains(string(stat), ") Z ")
}

// TestABDriver is abCrash's child process, not a test.
func TestABDriver(t *testing.T) {
	pidFile := os.Getenv(abDriverEnv)
	if pidFile == "" {
		t.Skip("helper process for the A/B crash test")
	}
	b, err := Select()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Spawn(SpawnOptions{ID: "ab-crash", Env: []string{"PID_FILE=" + pidFile},
		Argv: []string{"sh", "-c", "echo $$ > \"$PID_FILE\"; exec sleep 60"}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Second) // killed long before this
}

func TestABPassedEnv(t *testing.T) {
	t.Setenv("CRUX_AB_PASS_A", "a=1")
	t.Setenv("CRUX_AB_PASS_B", "")
	got := abPassedEnv(" CRUX_AB_PASS_A, ,CRUX_AB_PASS_B,CRUX_AB_PASS_UNSET")
	want := []string{"CRUX_AB_PASS_A=a=1", "CRUX_AB_PASS_B="}
	if !slices.Equal(got, want) {
		t.Errorf("abPassedEnv = %q, want %q", got, want)
	}
	if got := abPassedEnv(""); got != nil {
		t.Errorf("abPassedEnv(\"\") = %q, want nil", got)
	}
}
