package config

import (
	"strings"
	"testing"
)

// governor.producer_max_issues (hivecommons/hive#28748): the hive's cap on
// how many issues one producer turn files. Unset means today's behaviour
// (the worker's own HIVE_PRODUCER_MAX_ISSUES stays the only cap), a per-role
// entry beats the global number, and an explicit 0 is refused rather than
// silently read as "no cap".

func TestProducerMaxIssuesUnsetMeansTodayBehaviour(t *testing.T) {
	var g GovernorConfig
	if n, ok := g.ProducerMaxIssuesFor("quality"); ok || n != 0 {
		t.Fatalf("unset global = (%d, %v), want (0, false): the worker's own number stays the only cap", n, ok)
	}
	if g.StatesProducerMaxIssues() {
		t.Fatal("unset global: StatesProducerMaxIssues must be false so the autoscaler keeps steering")
	}
	if err := ValidateProducerMaxIssues(g); err != nil {
		t.Fatalf("unset config must validate: %v", err)
	}
	// An explicitly empty per-role map is the same as none.
	g.ProducerMaxIssuesByRole = map[string]int{}
	if n, ok := g.ProducerMaxIssuesFor("quality"); ok || n != 0 {
		t.Fatalf("empty per-role map = (%d, %v), want (0, false)", n, ok)
	}
	if err := ValidateProducerMaxIssues(g); err != nil {
		t.Fatalf("empty per-role map must validate: %v", err)
	}
}

func TestProducerMaxIssuesGlobalAppliesToEveryRole(t *testing.T) {
	three := 3
	g := GovernorConfig{ProducerMaxIssues: &three}
	for _, role := range []string{"quality", "architect", "sec-check", "Quality", " guide "} {
		if n, ok := g.ProducerMaxIssuesFor(role); !ok || n != 3 {
			t.Fatalf("role %q = (%d, %v), want (3, true)", role, n, ok)
		}
	}
	if !g.StatesProducerMaxIssues() {
		t.Fatal("a global number means the hive states a cap")
	}
	if got := g.ProducerMaxIssuesForGlobal(); got != 3 {
		t.Fatalf("global getter = %d, want 3", got)
	}
	if err := ValidateProducerMaxIssues(g); err != nil {
		t.Fatalf("valid global must validate: %v", err)
	}
}

func TestProducerMaxIssuesPerRoleBeatsGlobal(t *testing.T) {
	five := 5
	g := GovernorConfig{
		ProducerMaxIssues:       &five,
		ProducerMaxIssuesByRole: map[string]int{"scanner": 1, "Quality": 2},
	}
	if n, ok := g.ProducerMaxIssuesFor("scanner"); !ok || n != 1 {
		t.Fatalf("scanner = (%d, %v), want the per-role (1, true)", n, ok)
	}
	if n, ok := g.ProducerMaxIssuesFor("quality"); !ok || n != 2 {
		t.Fatalf("quality (case-insensitive) = (%d, %v), want the per-role (2, true)", n, ok)
	}
	// A role with no entry reads the global number.
	if n, ok := g.ProducerMaxIssuesFor("architect"); !ok || n != 5 {
		t.Fatalf("architect = (%d, %v), want the global (5, true)", n, ok)
	}
	if err := ValidateProducerMaxIssues(g); err != nil {
		t.Fatalf("valid per-role map must validate: %v", err)
	}
}

func TestProducerMaxIssuesPerRoleWithoutGlobal(t *testing.T) {
	g := GovernorConfig{ProducerMaxIssuesByRole: map[string]int{"quality": 4}}
	if n, ok := g.ProducerMaxIssuesFor("quality"); !ok || n != 4 {
		t.Fatalf("quality = (%d, %v), want (4, true)", n, ok)
	}
	// No global: a role without an entry gets nothing, which keeps the
	// worker's own number for it.
	if n, ok := g.ProducerMaxIssuesFor("architect"); ok || n != 0 {
		t.Fatalf("architect = (%d, %v), want (0, false): no global to fall back to", n, ok)
	}
	if got := g.ProducerMaxIssuesForGlobal(); got != 0 {
		t.Fatalf("global getter = %d, want 0", got)
	}
	// The hive still states a cap somewhere, so the autoscaler stands back.
	if !g.StatesProducerMaxIssues() {
		t.Fatal("a per-role entry alone means the hive states a cap")
	}
	if err := ValidateProducerMaxIssues(g); err != nil {
		t.Fatalf("per-role only must validate: %v", err)
	}
}

func TestProducerMaxIssuesCaseInsensitiveRoleNames(t *testing.T) {
	five := 5
	g := GovernorConfig{
		ProducerMaxIssues:       &five,
		ProducerMaxIssuesByRole: map[string]int{"scanner": 1, "Quality": 2},
	}
	// The map keys come straight from YAML with their case, so the lookup
	// folds both sides: an entry keyed "Quality" caps the role "quality",
	// and a padded probe name resolves too.
	for _, role := range []string{"quality", "Quality", " QUALITY ", " quality"} {
		if n, ok := g.ProducerMaxIssuesFor(role); !ok || n != 2 {
			t.Fatalf("role %q = (%d, %v), want the per-role (2, true)", role, n, ok)
		}
	}
	// Two entries that fold to the same role are a duplicate: the lookup
	// could not say which one wins, so validation refuses the pair.
	g.ProducerMaxIssuesByRole = map[string]int{"quality": 1, "Quality": 2}
	if err := ValidateProducerMaxIssues(g); err == nil ||
		!strings.Contains(err.Error(), "case-insensitively") {
		t.Fatalf("case-variant duplicate roles must be refused, got %v", err)
	}
	g.ProducerMaxIssuesByRole = map[string]int{" quality": 1, "Quality": 2}
	if err := ValidateProducerMaxIssues(g); err == nil {
		t.Fatal("a padded case-variant duplicate must be refused")
	}
}

func TestProducerMaxIssuesZeroIsRefused(t *testing.T) {
	zero := 0
	g := GovernorConfig{ProducerMaxIssues: &zero}
	if err := ValidateProducerMaxIssues(g); err == nil || !strings.Contains(err.Error(), "governor.producer_max_issues") {
		t.Fatalf("an explicit global 0 must be refused with the key named, got %v", err)
	}
	neg := -1
	g = GovernorConfig{ProducerMaxIssues: &neg}
	if err := ValidateProducerMaxIssues(g); err == nil {
		t.Fatal("a negative global must be refused")
	}
	// Per-role entries are refused the same way: unset already means "read
	// the global number", so a zero entry would look configured while
	// doing nothing.
	g = GovernorConfig{ProducerMaxIssuesByRole: map[string]int{"quality": 0}}
	if err := ValidateProducerMaxIssues(g); err == nil || !strings.Contains(err.Error(), "producer_max_issues_by_role.quality") {
		t.Fatalf("a per-role 0 must be refused with the entry named, got %v", err)
	}
	g = GovernorConfig{ProducerMaxIssuesByRole: map[string]int{"quality": -2}}
	if err := ValidateProducerMaxIssues(g); err == nil {
		t.Fatal("a negative per-role entry must be refused")
	}
	g = GovernorConfig{ProducerMaxIssuesByRole: map[string]int{" ": 1}}
	if err := ValidateProducerMaxIssues(g); err == nil {
		t.Fatal("a blank role name must be refused")
	}
}

func TestProducerMaxIssuesValidatesThroughConfig(t *testing.T) {
	zero := 0
	cfg := validatableConfig(nil)
	cfg.Governor.ProducerMaxIssues = &zero
	if err := cfg.ValidateWithOptions(ValidateOptions{}); err == nil ||
		!strings.Contains(err.Error(), "producer_max_issues") {
		t.Fatalf("Config.Validate must refuse an explicit 0, got %v", err)
	}
}
