package hivectl

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestRelayCopyNames(t *testing.T) {
	if got := RelayCopyName("acme", 1); got != "acme" {
		t.Errorf("copy 1 = %q, want the saved name", got)
	}
	if got := RelayCopyName("acme", 12); got != "acme.12" {
		t.Errorf("copy 12 = %q, want acme.12", got)
	}
	if base, n, ok := SplitRelayCopyName("a.b.32"); !ok || base != "a.b" || n != 32 {
		t.Errorf("SplitRelayCopyName(a.b.32) = %q, %d, %v", base, n, ok)
	}
	for _, name := range []string{"acme", ".2", "acme.", "acme.x", "acme.1", "acme.02", "acme.+2", "acme.33"} {
		if base, n, ok := SplitRelayCopyName(name); ok {
			t.Errorf("SplitRelayCopyName(%q) = %q, %d, want not a copy", name, base, n)
		}
	}
}

func TestFindInstancePrefersASavedName(t *testing.T) {
	set := relayFixture()
	for _, r := range []Relay{
		{Name: "acme-opus", Backend: "claude", Model: "claude-opus-4-6"},
		{Name: "acme-opus.2", Backend: "codex", Model: "gpt-5"},
	} {
		if err := set.AddRelay("acme", r); err != nil {
			t.Fatal(err)
		}
	}
	if _, r := set.FindInstance("acme-opus.2"); r == nil || r.Backend != "codex" {
		t.Errorf("FindInstance(acme-opus.2) = %+v, want the saved relay", r)
	}
	if p, r := set.FindInstance("acme"); p == nil || r != nil {
		t.Errorf("FindInstance(acme) = %v, %v, want the hive and no relay", p, r)
	}
	if _, r := set.FindInstance("acme-opus.3"); r == nil || r.Name != "acme-opus.3" || r.Backend != "claude" {
		t.Errorf("FindInstance(acme-opus.3) = %+v, want a copy of acme-opus", r)
	}
	// Deriving a copy must not rename the saved relay.
	if _, r := set.FindRelay("acme-opus"); r == nil {
		t.Error("the saved relay acme-opus is gone after a copy was derived")
	}
}

func TestCheckRelayCopies(t *testing.T) {
	set := relayFixture()
	long := strings.Repeat("a", relaySessionLabelMax)
	for _, name := range []string{"acme-opus", "acme-opus.3", long} {
		if err := set.AddRelay("acme", Relay{Name: name, Backend: "claude", Model: "claude-opus-4-6"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name  string
		count int
		want  string // "" means accepted
	}{
		{"acme", MaxRelayCopies, ""},
		{"acme-opus", 2, ""},
		{long, 1, ""},
		{"acme", 0, "--count must be from 1 to 32"},
		{"acme", MaxRelayCopies + 1, "--count must be from 1 to 32"},
		{"acme.2", 2, "is a copy of one"},
		{"acme-opus", 3, "already a saved hive or relay"},
		{long, 2, "use a shorter relay name"},
	} {
		err := set.CheckRelayCopies(tc.name, tc.count)
		if tc.want == "" && err != nil {
			t.Errorf("CheckRelayCopies(%s, %d) = %v, want nil", tc.name, tc.count, err)
		}
		if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("CheckRelayCopies(%s, %d) = %v, want %q", tc.name, tc.count, err, tc.want)
		}
	}
}

func TestRelayCopyNumbersListsOnlyCopies(t *testing.T) {
	store := NewProfileStore(t.TempDir())
	set := relayFixture()
	if err := set.AddRelay("acme", Relay{Name: "acme.4", Backend: "claude", Model: "claude-opus-4-6"}); err != nil {
		t.Fatal(err)
	}
	if got, err := store.RelayCopyNumbers(set, "acme"); err != nil || len(got) != 0 {
		t.Fatalf("with no instances directory = %v, %v, want none", got, err)
	}
	instances := filepath.Join(store.dir, "instances")
	// acme.4 is a saved relay, other.2 belongs to another name.
	for _, name := range []string{"acme", "acme.10", "acme.2", "acme.4", "other.2"} {
		if err := os.MkdirAll(filepath.Join(instances, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(instances, "acme.5"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := store.RelayCopyNumbers(set, "ACME")
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{2, 10}; !slices.Equal(got, want) {
		t.Fatalf("copies = %v, want %v", got, want)
	}

	broken := NewProfileStore(t.TempDir())
	if err := os.WriteFile(filepath.Join(broken.dir, "instances"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := broken.RelayCopyNumbers(set, "acme"); err == nil {
		t.Fatal("an unreadable instances directory was reported as no copies")
	}
}

func TestPlanRelayCopies(t *testing.T) {
	idle := func(n int) RelayCopy { return RelayCopy{Number: n, Status: RelayStatusV1{State: RelayStateIdle}} }
	busy := func(n int) RelayCopy {
		return RelayCopy{Number: n, Status: RelayStatusV1{State: RelayStateWorking, Task: &RelayTaskV1{ID: "t"}}}
	}
	// leaving is a copy a person drained (no requested_by on the request);
	// countLeaving one an earlier, lower --count drained.
	leaving := func(n int) RelayCopy {
		return RelayCopy{Number: n, Status: RelayStatusV1{State: RelayStateIdle, Reason: "drained"}}
	}
	countLeaving := func(n int) RelayCopy {
		return RelayCopy{Number: n, Status: RelayStatusV1{State: RelayStateIdle, Reason: "drained", DrainRequestedBy: RelayDrainByStartCount}}
	}
	launcherLeaving := func(n int) RelayCopy {
		return RelayCopy{Number: n, Status: RelayStatusV1{State: RelayStateIdle, Reason: "drained", DrainRequestedBy: "launcher-auto-update"}}
	}
	for _, tc := range []struct {
		name    string
		running []RelayCopy
		count   int
		want    RelayCopyPlan
	}{
		{"nothing runs", nil, 3, RelayCopyPlan{Start: []int{1, 2, 3}}},
		{"already there", []RelayCopy{idle(1), busy(2)}, 2, RelayCopyPlan{}},
		{"fills the gap", []RelayCopy{idle(1), idle(3)}, 4, RelayCopyPlan{Start: []int{2, 4}}},
		{"resumes before starting", []RelayCopy{idle(1), countLeaving(2)}, 3, RelayCopyPlan{Resume: []int{2}, Start: []int{3}}},
		{"retires a count-leaving copy again", []RelayCopy{idle(1), countLeaving(2)}, 1, RelayCopyPlan{Retire: []int{2}}},
		{"a person's drain is left alone and counts", []RelayCopy{idle(1), leaving(2)}, 2, RelayCopyPlan{}},
		{"a person's drain is not resumed when filling", []RelayCopy{idle(1), leaving(2)}, 3, RelayCopyPlan{Start: []int{3}}},
		{"the launcher's drain is left alone too", []RelayCopy{idle(1), launcherLeaving(2)}, 2, RelayCopyPlan{}},
		{"retires idle first, highest first", []RelayCopy{idle(1), idle(2), busy(3), busy(4)}, 1, RelayCopyPlan{Retire: []int{2, 1, 4}}},
	} {
		if got := PlanRelayCopies(tc.running, tc.count); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: plan = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestParseContainerMemory(t *testing.T) {
	for limit, want := range map[string]int64{
		"4g": 4 << 30, "4GB": 4 << 30, " 6144m ": 6144 << 20, "512k": 512 << 10, "1024": 1024, "1024b": 1024,
	} {
		if got, ok := parseContainerMemory(limit); !ok || got != want {
			t.Errorf("parseContainerMemory(%q) = %d, %v, want %d", limit, got, ok, want)
		}
	}
	for _, limit := range []string{"", "none", "0", "-1g", "g", "1.5g", "9999999999g"} {
		if got, ok := parseContainerMemory(limit); ok {
			t.Errorf("parseContainerMemory(%q) = %d, want not understood", limit, got)
		}
	}
}

func TestRelayCopiesThatFit(t *testing.T) {
	if fit, ok := RelayCopiesThatFit("none"); ok {
		t.Errorf("with no limit = %d, want unknown", fit)
	}
	if runtime.GOOS != "linux" {
		t.Skip("free memory is read from /proc/meminfo")
	}
	if fit, ok := RelayCopiesThatFit("1k"); !ok || fit < 1 {
		t.Errorf("1k containers that fit = %d, %v, want at least one", fit, ok)
	}
	if fit, ok := RelayCopiesThatFit("900000g"); !ok || fit != 0 {
		t.Errorf("900000g containers that fit = %d, %v, want 0", fit, ok)
	}
	if _, ok := RelayCopiesThatFit(""); !ok {
		t.Error("an unset limit did not use the default")
	}
}
