// Package agentlimits bounds the memory and CPU an agent session's tool
// processes may use, so one heavy test run hits its own limit instead of
// swapping out the whole hive host (#22206).
//
// On the default tmux path each agent's pane is moved into its own cgroup v2
// child of hive's cgroup with memory.max, memory.high, memory.swap.max and
// cpu.max set; everything the agent CLI later forks inherits that cgroup. The
// Podman sandbox path passes the same limits as --memory/--memory-swap/--cpus.
package agentlimits

import (
	"bufio"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

const (
	// EnvEnabled turns per-agent limits off when set to off/false/0/no.
	EnvEnabled = "HIVE_AGENT_RESOURCE_LIMITS"
	// EnvMemoryMax overrides the per-agent memory.max: bytes, a K/M/G/T
	// suffixed size, or "max" for no memory limit.
	EnvMemoryMax = "HIVE_AGENT_MEMORY_MAX"
	// EnvCPUMax overrides the per-agent CPU limit in cores (e.g. "2.5"), or
	// "max" for no CPU limit.
	EnvCPUMax = "HIVE_AGENT_CPU_MAX"

	// CPUPeriodMicros is the cpu.max period the quota is expressed against.
	CPUPeriodMicros = 100000

	// MinMemoryMax is the smallest derived per-agent memory.max: an agent
	// CLI plus an ordinary build needs this much on any host.
	MinMemoryMax int64 = 2 << 30
)

// Limits are one agent session's resource limits. Zero in a field means no
// limit for that resource.
type Limits struct {
	MemoryMax  int64 // memory.max / podman --memory, bytes
	MemoryHigh int64 // memory.high (reclaim pressure before the OOM kill), bytes
	SwapMax    int64 // memory.swap.max, bytes; podman --memory-swap is MemoryMax+SwapMax
	CPUs       float64
}

// Enabled reports whether any limit is set.
func (l Limits) Enabled() bool { return l.MemoryMax > 0 || l.CPUs > 0 }

// CPUMax renders l.CPUs as a cgroup v2 cpu.max value.
func (l Limits) CPUMax() string {
	if l.CPUs <= 0 {
		return "max " + strconv.Itoa(CPUPeriodMicros)
	}
	quota := int64(math.Ceil(l.CPUs * CPUPeriodMicros))
	if quota < 1000 {
		quota = 1000
	}
	return fmt.Sprintf("%d %d", quota, CPUPeriodMicros)
}

// Host is the size of the machine (or container) agents share.
type Host struct {
	MemoryBytes int64
	CPUs        float64
}

// Default derives per-agent limits from the host's size and the number of
// agents that share it. It assumes at most half the agents run something
// heavy at once: each gets 3/4 of host memory split across ceil(agents/2),
// never under MinMemoryMax, and half the host's CPUs (at least one).
func Default(h Host, agents int) Limits {
	if agents < 1 {
		agents = 1
	}
	var l Limits
	if h.MemoryBytes > 0 {
		share := h.MemoryBytes / 4 * 3 / int64((agents+1)/2)
		if share < MinMemoryMax {
			share = MinMemoryMax
		}
		l.MemoryMax = share
	}
	if h.CPUs > 0 {
		l.CPUs = math.Max(1, math.Floor(h.CPUs/2))
	}
	return l.withDerived()
}

// withDerived fills MemoryHigh (90% of MemoryMax) and SwapMax (a quarter of
// MemoryMax) from MemoryMax.
func (l Limits) withDerived() Limits {
	if l.MemoryMax > 0 {
		l.MemoryHigh = l.MemoryMax / 10 * 9
		l.SwapMax = l.MemoryMax / 4
	} else {
		l.MemoryHigh, l.SwapMax = 0, 0
	}
	return l
}

// Resolve returns the per-agent limits for this hive: Default(h, agents)
// with the operator's env overrides applied. ok is false when the operator
// turned limits off. A malformed override is reported in err and ignored.
func Resolve(getenv func(string) string, h Host, agents int) (l Limits, ok bool, err error) {
	switch strings.ToLower(strings.TrimSpace(getenv(EnvEnabled))) {
	case "off", "false", "0", "no", "disabled":
		return Limits{}, false, nil
	}
	l = Default(h, agents)
	var errs []error
	if v := strings.TrimSpace(getenv(EnvMemoryMax)); v != "" {
		if n, perr := ParseBytes(v); perr != nil {
			errs = append(errs, fmt.Errorf("%s: %w", EnvMemoryMax, perr))
		} else {
			l.MemoryMax = n
			l = l.withDerived()
		}
	}
	if v := strings.TrimSpace(getenv(EnvCPUMax)); v != "" {
		if strings.EqualFold(v, "max") {
			l.CPUs = 0
		} else if f, perr := strconv.ParseFloat(v, 64); perr != nil || f <= 0 || math.IsInf(f, 0) || math.IsNaN(f) {
			errs = append(errs, fmt.Errorf("%s: %q is not a positive number of cores or \"max\"", EnvCPUMax, v))
		} else {
			l.CPUs = f
		}
	}
	return l, true, errors.Join(errs...)
}

// ParseBytes parses a byte size: a plain integer, an integer or decimal with
// a K/M/G/T suffix (binary units, optional trailing B/iB), or "max" (0).
func ParseBytes(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if strings.EqualFold(s, "max") {
		return 0, nil
	}
	u := strings.ToUpper(s)
	u = strings.TrimSuffix(strings.TrimSuffix(u, "B"), "I")
	mult := int64(1)
	if u != "" {
		switch u[len(u)-1] {
		case 'K':
			mult = 1 << 10
		case 'M':
			mult = 1 << 20
		case 'G':
			mult = 1 << 30
		case 'T':
			mult = 1 << 40
		}
		if mult > 1 {
			u = u[:len(u)-1]
		}
	}
	f, err := strconv.ParseFloat(u, 64)
	if err != nil || f <= 0 || math.IsInf(f, 0) || math.IsNaN(f) || f*float64(mult) >= math.MaxInt64 {
		return 0, fmt.Errorf("%q is not a positive size (bytes, K/M/G/T) or \"max\"", s)
	}
	return int64(f * float64(mult)), nil
}

// ErrUnavailable wraps every reason per-agent cgroups cannot be used here
// (cgroup v1, a read-only cgroupfs, no memory controller delegated).
var ErrUnavailable = errors.New("per-agent cgroup limits unavailable")

// Controller creates and fills per-agent cgroups under hive's own cgroup.
// The zero value uses /sys/fs/cgroup and /proc.
type Controller struct {
	// Root is the cgroup v2 mount; empty means /sys/fs/cgroup.
	Root string
	// Proc is the procfs mount; empty means /proc.
	Proc string

	mu       sync.Mutex
	prepared bool
	base     string
	prepErr  error
}

func (c *Controller) root() string {
	if c.Root != "" {
		return c.Root
	}
	return "/sys/fs/cgroup"
}

func (c *Controller) proc() string {
	if c.Proc != "" {
		return c.Proc
	}
	return "/proc"
}

// LeafName holds the processes that were in hive's cgroup before it was
// opened up for children: cgroup v2 only lets a cgroup with no processes of
// its own hand controllers down.
const LeafName = "hive"

// AgentPrefix names agent cgroups, so they are recognisable next to the leaf.
const AgentPrefix = "agent-"

// Probe reports the host size from hive's cgroup (a finite memory.max /
// cpu.max) and falls back to /proc/meminfo and the CPU count.
func (c *Controller) Probe() Host {
	var h Host
	if base, err := c.ownCgroup(); err == nil {
		if b, err := os.ReadFile(filepath.Join(base, "memory.max")); err == nil {
			if n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err == nil && n > 0 {
				h.MemoryBytes = n
			}
		}
		if b, err := os.ReadFile(filepath.Join(base, "cpu.max")); err == nil {
			f := strings.Fields(string(b))
			if len(f) == 2 && f[0] != "max" {
				q, qerr := strconv.ParseFloat(f[0], 64)
				p, perr := strconv.ParseFloat(f[1], 64)
				if qerr == nil && perr == nil && p > 0 {
					h.CPUs = q / p
				}
			}
		}
	}
	if h.MemoryBytes == 0 {
		h.MemoryBytes = memTotal(filepath.Join(c.proc(), "meminfo"))
	}
	if n := float64(runtime.NumCPU()); h.CPUs == 0 || n < h.CPUs {
		h.CPUs = n
	}
	return h
}

func memTotal(path string) int64 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 2 && fields[0] == "MemTotal:" {
			n, err := strconv.ParseInt(fields[1], 10, 64)
			if err == nil {
				return n << 10
			}
		}
	}
	return 0
}

// ownCgroup returns the directory of this process's cgroup v2 (the parent
// of LeafName once hive has moved itself there).
func (c *Controller) ownCgroup() (string, error) {
	b, err := os.ReadFile(filepath.Join(c.proc(), "self", "cgroup"))
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(line, "0::"); ok {
			rel := filepath.Clean("/" + strings.TrimSpace(rest))
			if filepath.Base(rel) == LeafName {
				rel = filepath.Dir(rel)
			}
			return filepath.Join(c.root(), rel), nil
		}
	}
	return "", fmt.Errorf("%w: no cgroup v2 entry in /proc/self/cgroup (cgroup v1 host)", ErrUnavailable)
}

// prepare makes hive's cgroup able to host agent children, once per Controller.
func (c *Controller) prepare() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.prepared {
		return c.base, c.prepErr
	}
	c.prepared = true
	c.base, c.prepErr = c.delegate()
	return c.base, c.prepErr
}

func (c *Controller) delegate() (string, error) {
	base, err := c.ownCgroup()
	if err != nil {
		return "", err
	}
	controllers, err := readWords(filepath.Join(base, "cgroup.controllers"))
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if !controllers["memory"] {
		return "", fmt.Errorf("%w: the memory controller is not delegated to %s", ErrUnavailable, base)
	}
	want := []string{"memory"}
	if controllers["cpu"] {
		want = append(want, "cpu")
	}
	enabled, _ := readWords(filepath.Join(base, "cgroup.subtree_control"))
	var missing []string
	for _, name := range want {
		if !enabled[name] {
			missing = append(missing, "+"+name)
		}
	}
	if len(missing) == 0 {
		return base, nil
	}
	// The host's real root cgroup has no memory.max and is exempt from the
	// no-internal-processes rule; never move the whole host's processes.
	if _, err := os.Stat(filepath.Join(base, "memory.max")); err == nil {
		if err := c.evacuate(base); err != nil {
			return "", err
		}
	}
	ctl := strings.Join(missing, " ")
	subtree := filepath.Join(base, "cgroup.subtree_control")
	if err := writeFile(subtree, ctl); err != nil {
		// A process forked between the move and the write lands in base
		// again (EBUSY); move it and retry once.
		if errors.Is(err, syscall.EBUSY) {
			if err2 := c.evacuate(base); err2 == nil {
				err = writeFile(subtree, ctl)
			}
		}
		if err != nil {
			return "", fmt.Errorf("%w: enable %s in %s: %v", ErrUnavailable, ctl, base, err)
		}
	}
	return base, nil
}

// evacuate moves every process in base into base/LeafName.
func (c *Controller) evacuate(base string) error {
	leaf := filepath.Join(base, LeafName)
	if err := os.Mkdir(leaf, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%w: create %s: %v", ErrUnavailable, leaf, err)
	}
	pids, err := readPids(filepath.Join(base, "cgroup.procs"))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	for _, pid := range pids {
		if err := movePidFn(leaf, pid); err != nil {
			return fmt.Errorf("%w: move pid %d into %s: %v", ErrUnavailable, pid, leaf, err)
		}
	}
	return nil
}

// Confine writes lim into the agent's cgroup and moves every pid in roots,
// with all their descendants, into it. It returns the cgroup directory.
func (c *Controller) Confine(agent string, roots []int, lim Limits) (string, error) {
	base, err := c.prepare()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, AgentPrefix+sanitize(agent))
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return "", fmt.Errorf("create %s: %w", dir, err)
	}
	files := []struct {
		name, value string
		optional    bool
	}{
		{"memory.max", bytesOrMax(lim.MemoryMax), false},
		{"memory.high", bytesOrMax(lim.MemoryHigh), true},
		{"memory.swap.max", bytesOrMax(lim.SwapMax), true},
		{"cpu.max", lim.CPUMax(), true},
	}
	for _, f := range files {
		err := writeFile(filepath.Join(dir, f.name), f.value)
		if err != nil && !(f.optional && errors.Is(err, os.ErrNotExist)) {
			return dir, fmt.Errorf("set %s/%s=%s: %w", dir, f.name, f.value, err)
		}
	}
	for _, pid := range c.descendants(roots) {
		if err := movePidFn(dir, pid); err != nil {
			return dir, fmt.Errorf("move pid %d into %s: %w", pid, dir, err)
		}
	}
	return dir, nil
}

// writeFile writes an existing cgroup interface file; cgroupfs files cannot
// be created, so a missing one is os.ErrNotExist rather than a new file.
func writeFile(path, value string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(value)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func bytesOrMax(n int64) string {
	if n <= 0 {
		return "max"
	}
	return strconv.FormatInt(n, 10)
}

// movePidFn is movePid; a variable only so tests can record every move.
var movePidFn = movePid

func movePid(dir string, pid int) error {
	err := writeFile(filepath.Join(dir, "cgroup.procs"), strconv.Itoa(pid))
	if errors.Is(err, syscall.ESRCH) {
		return nil // exited meanwhile
	}
	return err
}

// descendants returns roots plus every live descendant, parents first.
func (c *Controller) descendants(roots []int) []int {
	children := map[int][]int{}
	entries, _ := os.ReadDir(c.proc())
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join(c.proc(), e.Name(), "stat"))
		if err != nil {
			continue
		}
		if ppid, ok := parsePPID(string(b)); ok {
			children[ppid] = append(children[ppid], pid)
		}
	}
	seen := map[int]bool{}
	var out []int
	queue := append([]int(nil), roots...)
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		if pid <= 0 || seen[pid] {
			continue
		}
		seen[pid] = true
		out = append(out, pid)
		queue = append(queue, children[pid]...)
	}
	return out
}

// parsePPID reads field 4 of /proc/<pid>/stat; comm (field 2) may hold
// spaces and parentheses, so fields are counted after its last ')'.
func parsePPID(stat string) (int, bool) {
	i := strings.LastIndexByte(stat, ')')
	if i < 0 {
		return 0, false
	}
	f := strings.Fields(stat[i+1:])
	if len(f) < 2 {
		return 0, false
	}
	n, err := strconv.Atoi(f[1])
	return n, err == nil
}

func readWords(path string) (map[string]bool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, w := range strings.Fields(string(b)) {
		out[w] = true
	}
	return out, nil
}

func readPids(path string) ([]int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []int
	for _, w := range strings.Fields(string(b)) {
		if n, err := strconv.Atoi(w); err == nil {
			out = append(out, n)
		}
	}
	return out, nil
}

func sanitize(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "_"
	}
	return b.String()
}
