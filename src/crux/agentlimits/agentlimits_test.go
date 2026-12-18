package agentlimits

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// cgroupDir fakes what the kernel creates on mkdir in cgroupfs.
func cgroupDir(t *testing.T, dir string) {
	t.Helper()
	for _, f := range []string{"cgroup.procs", "memory.max", "memory.high", "memory.swap.max", "cpu.max"} {
		write(t, filepath.Join(dir, f), "")
	}
}

// fakeHost is a container whose cgroup root holds hive (pid 1) and an agent
// pane (pid 10) whose shell runs jest (11) with a worker (12).
func fakeHost(t *testing.T) (*Controller, string) {
	t.Helper()
	root, proc := t.TempDir(), t.TempDir()
	write(t, filepath.Join(proc, "self", "cgroup"), "0::/\n")
	for pid, ppid := range map[string]string{"1": "0", "10": "1", "11": "10", "12": "11", "20": "1"} {
		write(t, filepath.Join(proc, pid, "stat"), pid+" (a (b) c) S "+ppid+" 1 1 0\n")
	}
	write(t, filepath.Join(root, "cgroup.controllers"), "cpuset cpu io memory pids\n")
	write(t, filepath.Join(root, "cgroup.subtree_control"), "")
	write(t, filepath.Join(root, "cgroup.procs"), "1\n10\n")
	write(t, filepath.Join(root, "memory.max"), "max\n")
	cgroupDir(t, filepath.Join(root, LeafName))
	cgroupDir(t, filepath.Join(root, AgentPrefix+"scanner"))
	return &Controller{Root: root, Proc: proc}, root
}

func TestConfineGivesTheAgentCgroupAMemoryLimit(t *testing.T) {
	c, root := fakeHost(t)
	var moved []string
	orig := movePidFn
	movePidFn = func(dir string, pid int) error {
		moved = append(moved, filepath.Base(dir)+":"+strconv.Itoa(pid))
		return orig(dir, pid)
	}
	t.Cleanup(func() { movePidFn = orig })

	lim := Default(Host{MemoryBytes: 16 << 30, CPUs: 10}, 4)
	dir, err := c.Confine("scanner", []int{10}, lim)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(dir, "memory.max")); got == "max" || got == "" || got != strconv.FormatInt(lim.MemoryMax, 10) {
		t.Fatalf("memory.max = %q, want %d", got, lim.MemoryMax)
	}
	if got := read(t, filepath.Join(dir, "cpu.max")); got != "500000 100000" {
		t.Fatalf("cpu.max = %q", got)
	}
	if got := read(t, filepath.Join(root, "cgroup.subtree_control")); got != "+memory +cpu" {
		t.Fatalf("subtree_control = %q", got)
	}
	want := "hive:1,hive:10,agent-scanner:10,agent-scanner:11,agent-scanner:12"
	if got := strings.Join(moved, ","); got != want {
		t.Fatalf("moves = %s, want %s (pid 20 is another agent's and must stay)", got, want)
	}
}

func TestConfineAlreadyDelegatedMovesNothingIntoTheLeaf(t *testing.T) {
	c, root := fakeHost(t)
	write(t, filepath.Join(root, "cgroup.subtree_control"), "cpu memory pids\n")
	if _, err := c.Confine("scanner", []int{10}, Default(Host{MemoryBytes: 8 << 30, CPUs: 4}, 1)); err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(root, LeafName, "cgroup.procs")); got != "" {
		t.Fatalf("leaf got pid %q though controllers were already enabled", got)
	}
}

func TestConfineUnavailable(t *testing.T) {
	for name, mutate := range map[string]func(root, proc string){
		"cgroup v1":         func(_, proc string) { write(t, filepath.Join(proc, "self", "cgroup"), "4:memory:/\n") },
		"no memory":         func(root, _ string) { write(t, filepath.Join(root, "cgroup.controllers"), "cpu pids\n") },
		"read-only cgroups": func(root, _ string) { _ = os.Remove(filepath.Join(root, "cgroup.subtree_control")) },
	} {
		t.Run(name, func(t *testing.T) {
			c, root := fakeHost(t)
			mutate(root, c.Proc)
			_, err := c.Confine("scanner", []int{10}, Limits{MemoryMax: 1 << 30})
			if !errors.Is(err, ErrUnavailable) {
				t.Fatalf("err = %v, want ErrUnavailable", err)
			}
		})
	}
}

func TestDefault(t *testing.T) {
	cases := []struct {
		host   Host
		agents int
		mem    int64
		cpus   float64
	}{
		// The reported host: 16 GiB, 10 vCPUs, a handful of agents.
		{Host{16 << 30, 10}, 5, 4 << 30, 5},
		{Host{16 << 30, 10}, 1, 12 << 30, 5},
		// An unknown fleet size (0) is sized as a single agent.
		{Host{16 << 30, 10}, 0, 12 << 30, 5},
		{Host{4 << 30, 1}, 8, MinMemoryMax, 1},
	}
	for _, tc := range cases {
		l := Default(tc.host, tc.agents)
		if l.MemoryMax != tc.mem || l.CPUs != tc.cpus {
			t.Errorf("Default(%+v, %d) = %+v, want mem %d cpus %v", tc.host, tc.agents, l, tc.mem, tc.cpus)
		}
		if l.MemoryHigh <= 0 || l.MemoryHigh >= l.MemoryMax || l.SwapMax != l.MemoryMax/4 {
			t.Errorf("derived high/swap wrong: %+v", l)
		}
	}
}

func TestResolveOverrides(t *testing.T) {
	h := Host{16 << 30, 10}
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	if _, ok, _ := Resolve(env(map[string]string{EnvEnabled: "off"}), h, 3); ok {
		t.Fatal("off must disable limits")
	}
	l, ok, err := Resolve(env(map[string]string{EnvMemoryMax: "3G", EnvCPUMax: "1.5"}), h, 3)
	if !ok || err != nil || l.MemoryMax != 3<<30 || l.SwapMax != 3<<30/4 || l.CPUs != 1.5 {
		t.Fatalf("overrides = %+v ok=%v err=%v", l, ok, err)
	}
	l, _, err = Resolve(env(map[string]string{EnvMemoryMax: "max", EnvCPUMax: "max"}), h, 3)
	if err != nil || l.Enabled() {
		t.Fatalf("max/max = %+v err=%v, want no limit", l, err)
	}
	l, _, err = Resolve(env(map[string]string{EnvMemoryMax: "lots", EnvCPUMax: "-1"}), h, 3)
	if err == nil || l != Default(h, 3) {
		t.Fatalf("malformed overrides = %+v err=%v, want defaults and an error", l, err)
	}
}

func TestParseBytes(t *testing.T) {
	for in, want := range map[string]int64{"1024": 1024, "512M": 512 << 20, "2g": 2 << 30, "1.5GiB": 3 << 29, "4GB": 4 << 30, "64K": 64 << 10, "1T": 1 << 40, "max": 0} {
		if got, err := ParseBytes(in); err != nil || got != want {
			t.Errorf("ParseBytes(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "G", "-1G", "abc"} {
		if _, err := ParseBytes(in); err == nil {
			t.Errorf("ParseBytes(%q) succeeded", in)
		}
	}
}

func TestProbeSizesTheHostFromHivesCgroup(t *testing.T) {
	cpus := float64(runtime.NumCPU())
	cases := []struct {
		name  string
		setup func(t *testing.T, root, proc string)
		mem   int64
		cpus  float64
	}{
		{"container limits win over host RAM", func(t *testing.T, root, proc string) {
			// hive already moved itself into its leaf: the limits are on the parent.
			write(t, filepath.Join(proc, "self", "cgroup"), "0::/pod/"+LeafName+"\n")
			write(t, filepath.Join(root, "pod", "memory.max"), "8589934592\n")
			write(t, filepath.Join(root, "pod", "cpu.max"), "150000 100000\n")
			write(t, filepath.Join(proc, "meminfo"), "MemTotal:       16777216 kB\n")
		}, 8 << 30, math.Min(1.5, cpus)},
		{"unlimited cgroup falls back to MemTotal and the CPU count", func(t *testing.T, root, proc string) {
			write(t, filepath.Join(proc, "self", "cgroup"), "0::/\n")
			write(t, filepath.Join(root, "memory.max"), "max\n")
			write(t, filepath.Join(root, "cpu.max"), "max 100000\n")
			write(t, filepath.Join(proc, "meminfo"), "MemFree:         1024 kB\nMemTotal:       16777216 kB\n")
		}, 16 << 30, cpus},
		{"cgroup v1 and no MemTotal", func(t *testing.T, _, proc string) {
			write(t, filepath.Join(proc, "self", "cgroup"), "4:memory:/\n")
			write(t, filepath.Join(proc, "meminfo"), "MemFree:         1024 kB\n")
		}, 0, cpus},
		{"nothing readable", func(*testing.T, string, string) {}, 0, cpus},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, proc := t.TempDir(), t.TempDir()
			tc.setup(t, root, proc)
			if h := (&Controller{Root: root, Proc: proc}).Probe(); h.MemoryBytes != tc.mem || h.CPUs != tc.cpus {
				t.Fatalf("Probe() = %+v, want memory %d cpus %v", h, tc.mem, tc.cpus)
			}
		})
	}
}

func TestCPUMax(t *testing.T) {
	for cpus, want := range map[float64]string{0: "max 100000", 2.5: "250000 100000", 0.001: "1000 100000"} {
		if got := (Limits{CPUs: cpus}).CPUMax(); got != want {
			t.Errorf("Limits{CPUs: %v}.CPUMax() = %q, want %q", cpus, got, want)
		}
	}
}

// An agent name is a path component under hive's cgroup: it must not be able
// to climb out of it. With memory set to "max" only the CPU limit applies.
func TestConfineKeepsAgentCgroupsUnderHive(t *testing.T) {
	c, root := fakeHost(t)
	cgroupDir(t, filepath.Join(root, AgentPrefix+"______evil"))
	dir, err := c.Confine("../../evil", []int{20}, Limits{CPUs: 2})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(dir) != root {
		t.Fatalf("agent cgroup %s escaped %s", dir, root)
	}
	if got := read(t, filepath.Join(dir, "memory.max")); got != "max" {
		t.Fatalf("memory.max = %q, want max", got)
	}
	if got := read(t, filepath.Join(dir, "cpu.max")); got != "200000 100000" {
		t.Fatalf("cpu.max = %q", got)
	}
	if got := sanitize(""); got != "_" {
		t.Fatalf("sanitize(\"\") = %q, want _", got)
	}
}

func TestParsePPID(t *testing.T) {
	for stat, want := range map[string]int{"12 (bash) S 1 12 12": 1, "13 (a) b) S 7 1 1": 7} {
		if got, ok := parsePPID(stat); !ok || got != want {
			t.Errorf("parsePPID(%q) = %d, %v; want %d", stat, got, ok, want)
		}
	}
	for _, stat := range []string{"garbage", "12 (bash) S"} {
		if _, ok := parsePPID(stat); ok {
			t.Errorf("parsePPID(%q) parsed a malformed stat", stat)
		}
	}
}
