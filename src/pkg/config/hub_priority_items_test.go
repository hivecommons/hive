package config

import (
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// hub.priority_items (hivecommons/hive#26224): an absent block means the
// documented defaults, every knob overrides one of them, and an explicit
// empty list is honoured instead of falling back to the default.
func TestPriorityItems_DefaultsWhenUnset(t *testing.T) {
	var h HubConfig
	if !h.PriorityItemsEnabled() || !h.PriorityItemsStars() || !h.PriorityItemsEndUserIssues() {
		t.Fatalf("the rule, stars and end-user issues must default on")
	}
	if got := h.PriorityItemsStarRoles(); !reflect.DeepEqual(got, []string{RoleOwner, RoleMerger}) {
		t.Fatalf("default star roles = %v, want owner and merger", got)
	}
	if got := h.PriorityItemsLabels(); !reflect.DeepEqual(got, []string{"priority/high"}) {
		t.Fatalf("default labels = %v", got)
	}
	if got := h.PriorityItemsMinLabelPriority(); got != "high" {
		t.Fatalf("default min label priority = %q, want high", got)
	}
	if got := h.PriorityItemsOrdinaryAfter(); got != DefaultPriorityItemsOrdinaryAfter {
		t.Fatalf("default ordinary_after = %d, want %d", got, DefaultPriorityItemsOrdinaryAfter)
	}
	if !h.PriorityItemsStarRoleCounts("Owner") || !h.PriorityItemsStarRoleCounts(RoleMerger) {
		t.Fatalf("an owner's and a merger's star must count by default")
	}
	if h.PriorityItemsStarRoleCounts(RoleReadWrite) || h.PriorityItemsStarRoleCounts(RoleRead) || h.PriorityItemsStarRoleCounts("") {
		t.Fatalf("a read-write, read or unknown user's star must not count by default")
	}
	// The defaults are copies: a caller cannot edit the package's lists.
	h.PriorityItemsStarRoles()[0] = "read"
	h.PriorityItemsLabels()[0] = "x"
	if DefaultPriorityItemsStarRoles[0] != RoleOwner || DefaultPriorityItemsLabels[0] != "priority/high" {
		t.Fatalf("the default lists were modified through an accessor")
	}
	// An empty block is the same as no block.
	h.PriorityItems = &PriorityItemsConfig{}
	if !h.PriorityItemsEnabled() || !h.PriorityItemsStars() || !h.PriorityItemsEndUserIssues() ||
		h.PriorityItemsMinLabelPriority() != "high" || h.PriorityItemsOrdinaryAfter() != DefaultPriorityItemsOrdinaryAfter ||
		len(h.PriorityItemsStarRoles()) != 2 || len(h.PriorityItemsLabels()) != 1 {
		t.Fatalf("an empty hub.priority_items block must resolve to the defaults")
	}
}

func TestPriorityItems_YAMLOverridesAndExplicitEmptyLists(t *testing.T) {
	var cfg struct {
		Hub HubConfig `yaml:"hub"`
	}
	src := `
hub:
  priority_items:
    enabled: false
    stars: false
    star_roles: []
    end_user_issues: false
    min_label_priority: " Urgent "
    labels: []
    ordinary_after: 0
`
	if err := yaml.Unmarshal([]byte(src), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	h := cfg.Hub
	if h.PriorityItemsEnabled() || h.PriorityItemsStars() || h.PriorityItemsEndUserIssues() {
		t.Fatalf("explicit false must turn each switch off")
	}
	if got := h.PriorityItemsStarRoles(); len(got) != 0 {
		t.Fatalf("an explicit empty star_roles must mean nobody, got %v", got)
	}
	if h.PriorityItemsStarRoleCounts(RoleOwner) {
		t.Fatalf("with star_roles: [] not even an owner's star counts")
	}
	if got := h.PriorityItemsLabels(); len(got) != 0 {
		t.Fatalf("an explicit empty labels must add none, got %v", got)
	}
	if got := h.PriorityItemsMinLabelPriority(); got != "urgent" {
		t.Fatalf("min_label_priority = %q, want urgent", got)
	}
	if got := h.PriorityItemsOrdinaryAfter(); got != 0 {
		t.Fatalf("ordinary_after = %d, want 0", got)
	}
	if err := h.ValidatePriorityItems(); err != nil {
		t.Fatalf("a well-formed block must validate: %v", err)
	}

	h.PriorityItems = &PriorityItemsConfig{StarRoles: []string{" Owner ", ""}, Labels: []string{" Sev/1 "}}
	if got := h.PriorityItemsStarRoles(); !reflect.DeepEqual(got, []string{"owner"}) {
		t.Fatalf("star roles are trimmed and lower-cased, got %v", got)
	}
	if got := h.PriorityItemsLabels(); !reflect.DeepEqual(got, []string{"sev/1"}) {
		t.Fatalf("labels are trimmed and lower-cased, got %v", got)
	}
}

func TestPriorityItems_OrdinaryAfterIsClamped(t *testing.T) {
	h := HubConfig{PriorityItems: &PriorityItemsConfig{OrdinaryAfter: intPtr(-4)}}
	if got := h.PriorityItemsOrdinaryAfter(); got != 0 {
		t.Fatalf("a negative guard resolves to 0, got %d", got)
	}
	h.PriorityItems.OrdinaryAfter = intPtr(MaxPriorityItemsOrdinaryAfter + 1)
	if got := h.PriorityItemsOrdinaryAfter(); got != MaxPriorityItemsOrdinaryAfter {
		t.Fatalf("an oversized guard resolves to the ceiling, got %d", got)
	}
	h.PriorityItems.OrdinaryAfter = intPtr(MaxPriorityItemsOrdinaryAfter)
	if got := h.PriorityItemsOrdinaryAfter(); got != MaxPriorityItemsOrdinaryAfter {
		t.Fatalf("the ceiling itself is kept, got %d", got)
	}
}

func TestPriorityItems_Validation(t *testing.T) {
	if err := (HubConfig{}).ValidatePriorityItems(); err != nil {
		t.Fatalf("an absent block must validate: %v", err)
	}
	cases := []struct {
		name string
		cfg  PriorityItemsConfig
		want string
	}{
		{"unknown role", PriorityItemsConfig{StarRoles: []string{"owner", "maintainer"}}, "star_roles[1]"},
		{"unknown level", PriorityItemsConfig{MinLabelPriority: "p0"}, "min_label_priority"},
		{"blank label", PriorityItemsConfig{Labels: []string{"priority/high", "  "}}, "labels[1] must not be empty"},
		{"hold label", PriorityItemsConfig{Labels: []string{"Hold"}}, "hands-off"},
		{"negative guard", PriorityItemsConfig{OrdinaryAfter: intPtr(-1)}, "ordinary_after"},
		{"oversized guard", PriorityItemsConfig{OrdinaryAfter: intPtr(MaxPriorityItemsOrdinaryAfter + 1)}, "ordinary_after"},
	}
	for _, tc := range cases {
		cfg := tc.cfg
		err := HubConfig{PriorityItems: &cfg}.ValidatePriorityItems()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want one naming %q", tc.name, err, tc.want)
		}
	}
	for _, level := range []string{"urgent", "high", "medium", "low", "off", " OFF "} {
		if err := (HubConfig{PriorityItems: &PriorityItemsConfig{MinLabelPriority: level}}).ValidatePriorityItems(); err != nil {
			t.Errorf("min_label_priority %q must validate: %v", level, err)
		}
	}
	ok := PriorityItemsConfig{StarRoles: []string{"owner", "merger", "read-write", "read"}, Labels: []string{"sev/1"},
		OrdinaryAfter: intPtr(MaxPriorityItemsOrdinaryAfter)}
	if err := (HubConfig{PriorityItems: &ok}).ValidatePriorityItems(); err != nil {
		t.Fatalf("every dashboard role and the ceiling must validate: %v", err)
	}
}
