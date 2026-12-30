package hivectl

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Relay copies: several containers of one saved relay.
//
// `hivectl relay start <name> --count N` keeps N copies of one saved relay or
// hive running. Copy 1 is <name> itself; copy 2 and up are <name>.2, <name>.3
// and so on. A copy is not saved in profiles.yml: FindInstance derives it from
// the saved entry, so editing that entry changes every copy at its next start.
// Each copy has its own instance directory, container, supervisor and hive
// session, so one copy that dies does not stop the others.

// MaxRelayCopies bounds --count. It equals the default of
// HIVE_LOCAL_RELAY_MAX_INSTANCES.
const MaxRelayCopies = 32

// relaySessionLabelMax is the hub limit on a session label. A longer label is
// cut, and two copies cut to the same label would share one task slot.
const relaySessionLabelMax = 32

// RelayCopiesSchemaV1 names the object `relay start --count` reports.
const RelayCopiesSchemaV1 = "hive.relay.copies/v1"

// RelayCopiesV1 is what `relay start --count` reports: how many copies were
// asked for, how many run towards that count, and the status of each running
// copy. A copy a person or the launcher drained counts as running, because it
// runs and takes work again once its drain is lifted; only a copy an earlier
// count drained does not, because it is on its way out (#28143).
type RelayCopiesV1 struct {
	Schema    string          `json:"schema" yaml:"schema"`
	Name      string          `json:"name" yaml:"name"`
	Requested int             `json:"requested" yaml:"requested"`
	Running   int             `json:"running" yaml:"running"`
	Copies    []RelayStatusV1 `json:"copies" yaml:"copies"`
}

// RelayCopyName is the instance name of copy n of name.
func RelayCopyName(name string, n int) string {
	if n <= 1 {
		return name
	}
	return name + "." + strconv.Itoa(n)
}

// SplitRelayCopyName splits "<name>.<n>" into its parts. ok is false when the
// name does not end in a copy number from 2 to MaxRelayCopies.
func SplitRelayCopyName(name string) (base string, n int, ok bool) {
	i := strings.LastIndex(name, ".")
	if i <= 0 {
		return "", 0, false
	}
	n, err := strconv.Atoi(name[i+1:])
	if err != nil || n < 2 || n > MaxRelayCopies || strconv.Itoa(n) != name[i+1:] {
		return "", 0, false
	}
	return name[:i], n, true
}

// FindInstance resolves a saved relay, a saved hive (nil relay), or a copy of
// either. A saved name always wins over a copy of the same spelling.
func (set *ProfileSet) FindInstance(name string) (*Profile, *Relay) {
	if p, r := set.FindRelay(name); r != nil {
		return p, r
	}
	if p, _ := set.Find(name); p != nil {
		return p, nil
	}
	base, n, ok := SplitRelayCopyName(name)
	if !ok {
		return nil, nil
	}
	if p, r := set.FindRelay(base); r != nil {
		relayCopy := *r
		relayCopy.Name = RelayCopyName(r.Name, n)
		return p, &relayCopy
	}
	if p, _ := set.Find(base); p != nil {
		return p, &Relay{
			Name: RelayCopyName(p.Name, n), Backend: p.Backend, Model: p.Model,
			Effort: p.Effort, QuotaReserve: p.QuotaReserve, AutoUpdate: p.AutoUpdate,
		}
	}
	return nil, nil
}

// savedInstance reports whether name is a saved relay or hive, not a copy.
func (set *ProfileSet) savedInstance(name string) bool {
	if _, r := set.FindRelay(name); r != nil {
		return true
	}
	p, _ := set.Find(name)
	return p != nil
}

// IsRelayCopy reports whether name is a copy such as <name>.2, and not a saved
// relay or hive that happens to be spelled that way.
func (set *ProfileSet) IsRelayCopy(name string) bool {
	_, _, ok := SplitRelayCopyName(name)
	return ok && !set.savedInstance(name)
}

// CheckRelayCopies refuses a --count that cannot give every copy its own name
// and its own hive session.
func (set *ProfileSet) CheckRelayCopies(name string, count int) error {
	if count < 1 || count > MaxRelayCopies {
		return fmt.Errorf("--count must be from 1 to %d, got %d", MaxRelayCopies, count)
	}
	if !set.savedInstance(name) {
		return fmt.Errorf("--count needs a saved hive or relay name, and %q is a copy of one", name)
	}
	for n := 2; n <= count; n++ {
		copyName := RelayCopyName(name, n)
		if set.savedInstance(copyName) {
			return fmt.Errorf("copy %d would be named %q, which is already a saved hive or relay; rename that one first", n, copyName)
		}
		if len(copyName) > relaySessionLabelMax {
			return fmt.Errorf("copy name %q is longer than the %d characters a hive keeps of a session name; use a shorter relay name", copyName, relaySessionLabelMax)
		}
	}
	return nil
}

// RelayCopyNumbers lists the copies of name that have an instance directory,
// lowest first. Copy 1, name itself, is not listed.
func (s *ProfileStore) RelayCopyNumbers(set *ProfileSet, name string) ([]int, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir, "instances"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list relay copies: %w", err)
	}
	var numbers []int
	for _, entry := range entries {
		base, n, ok := SplitRelayCopyName(entry.Name())
		if ok && entry.IsDir() && base == InstanceName(name) && !set.savedInstance(entry.Name()) {
			numbers = append(numbers, n)
		}
	}
	slices.Sort(numbers)
	return numbers, nil
}

// RelayCopy is one running copy as PlanRelayCopies sees it.
type RelayCopy struct {
	Number int
	Status RelayStatusV1
}

// Busy reports whether the copy holds a task, a parallel fix included.
func (c RelayCopy) Busy() bool { return c.Status.Task != nil || len(c.Status.Tasks) > 0 }

// Leaving reports whether the copy was told to take no more work.
func (c RelayCopy) Leaving() bool {
	return c.Status.Reason == "drained" || c.Status.Reason == "drain_requested"
}

// RelayCopyPlan is what brings the running copies to the wanted count.
type RelayCopyPlan struct {
	Resume []int
	Retire []int
	Start  []int
}

// PlanRelayCopies compares the running copies with the wanted count. Too few:
// it resumes copies that an earlier, lower count drained, then starts the
// lowest free numbers. Too many: it retires idle copies before busy ones,
// highest number first. A copy that a person drained, or that the launcher's
// image update drained, is never resumed: it keeps running, counts towards
// the wanted count and is left to the drain's asker, so nobody's drain is
// cancelled without being told (#28143).
func PlanRelayCopies(running []RelayCopy, count int) RelayCopyPlan {
	var plan RelayCopyPlan
	var staying, leaving []RelayCopy
	used := map[int]bool{}
	for _, c := range running {
		used[c.Number] = true
		switch {
		case c.Leaving() && c.Status.DrainRequestedBy == RelayDrainByStartCount:
			// On its way out because an earlier count drained it: a later
			// count brings it back rather than starting an extra copy.
			leaving = append(leaving, c)
		default:
			staying = append(staying, c)
		}
	}
	missing := count - len(staying)
	for _, c := range leaving {
		if missing > 0 {
			plan.Resume = append(plan.Resume, c.Number)
			missing--
		} else {
			plan.Retire = append(plan.Retire, c.Number)
		}
	}
	for n := 1; missing > 0; n++ {
		if !used[n] {
			plan.Start = append(plan.Start, n)
			missing--
		}
	}
	slices.SortFunc(staying, func(a, b RelayCopy) int {
		if a.Busy() != b.Busy() {
			if b.Busy() {
				return -1
			}
			return 1
		}
		return b.Number - a.Number
	})
	for i := 0; i < len(staying)-count; i++ {
		plan.Retire = append(plan.Retire, staying[i].Number)
	}
	return plan
}

// RelayCopiesThatFit is how many more containers of the given memory limit
// (HIVE_CONTAINER_MEMORY; empty means the default) fit in the memory free now.
// ok is false when that cannot be told: no limit is set, the limit is not
// understood, or the system has no /proc/meminfo.
func RelayCopiesThatFit(limit string) (fit int, ok bool) {
	if limit == "" {
		limit = relayContributorMemoryDefault
	}
	need, ok := parseContainerMemory(limit)
	if !ok {
		return 0, false
	}
	free, ok := memAvailableBytes()
	if !ok {
		return 0, false
	}
	return int(free / need), true
}

// ValidContainerMemory reports whether limit is a memory limit a relay can
// start with: a size such as 6g or 6144m, or none.
func ValidContainerMemory(limit string) bool {
	_, ok := parseContainerMemory(limit)
	return ok || limit == "none"
}

// parseContainerMemory reads a docker/podman memory limit such as 4g or 6144m.
func parseContainerMemory(limit string) (int64, bool) {
	text := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(limit)), "b")
	unit := int64(1)
	if text != "" {
		switch text[len(text)-1] {
		case 'k':
			unit = 1 << 10
		case 'm':
			unit = 1 << 20
		case 'g':
			unit = 1 << 30
		}
	}
	if unit > 1 {
		text = text[:len(text)-1]
	}
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil || n <= 0 || n > (1<<62)/unit {
		return 0, false
	}
	return n * unit, true
}

// memAvailableBytes is MemAvailable from /proc/meminfo (Linux only).
func memAvailableBytes() (int64, bool) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, false
	}
	defer func() { _ = f.Close() }()
	for scanner := bufio.NewScanner(f); scanner.Scan(); {
		fields := strings.Fields(scanner.Text())
		if len(fields) >= 2 && fields[0] == "MemAvailable:" {
			kib, err := strconv.ParseInt(fields[1], 10, 64)
			return kib << 10, err == nil
		}
	}
	return 0, false
}
