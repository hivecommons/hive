package config

import (
	"fmt"
	"strings"
)

// hub.priority_items - which items the hive hands out first
// (hivecommons/hive#26224).
//
// A priority item is an item a dashboard user starred, an issue an end-user
// customer opened, or an item carrying a high-priority label. Every hand-out
// surface that reads this setting offers priority items before the others.
// It changes ORDER only: grants, holds, claims, exclusivity and the review
// and merge gates decide what a worker may take exactly as before.
const (
	// DefaultPriorityItemsEnabled: the rule is on unless turned off.
	DefaultPriorityItemsEnabled = true
	// DefaultPriorityItemsStars: a counted star makes an item a priority item.
	DefaultPriorityItemsStars = true
	// DefaultPriorityItemsEndUserIssues: an end-user customer's issue is a
	// priority item.
	DefaultPriorityItemsEndUserIssues = true
	// DefaultPriorityItemsMinLabelPriority is the lowest
	// governor.labels.priority level whose labels count as high priority.
	DefaultPriorityItemsMinLabelPriority = "high"
	// PriorityItemsLabelPriorityOff stops governor.labels.priority from
	// contributing any label; only hub.priority_items.labels count then.
	PriorityItemsLabelPriorityOff = "off"
	// DefaultPriorityItemsOrdinaryAfter is the starvation guard: one ordinary
	// item is offered after every run of this many priority items.
	DefaultPriorityItemsOrdinaryAfter = 3
	// MaxPriorityItemsOrdinaryAfter bounds the guard so a typo cannot turn it
	// into "never".
	MaxPriorityItemsOrdinaryAfter = 1000
)

// DefaultPriorityItemsStarRoles are the dashboard roles whose stars count.
// Stars are kept per user, so a read-only viewer's star is a bookmark; only
// an owner's star reorders the hive's work by default (the owner's decision
// on hivecommons/hive#26224: "owner stars are good enough"). A hive that
// wants its mergers' stars to count as well lists them in star_roles.
var DefaultPriorityItemsStarRoles = []string{RoleOwner}

// DefaultPriorityItemsLabels are the labels that count as high priority in
// addition to the ones governor.labels.priority maps at or above
// min_label_priority.
var DefaultPriorityItemsLabels = []string{"priority/high"}

// PriorityItemsConfig is hub.priority_items. Every field is optional; an
// absent block means the defaults above.
type PriorityItemsConfig struct {
	// Enabled turns the rule on or off (default on).
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Stars says whether a star makes an item a priority item (default yes).
	Stars *bool `yaml:"stars,omitempty" json:"stars,omitempty"`
	// StarRoles lists the dashboard roles whose stars count (default owner
	// only). An explicit empty list means nobody's stars count.
	StarRoles []string `yaml:"star_roles,omitempty" json:"star_roles,omitempty"`
	// EndUserIssues says whether an end-user customer's issue is a priority
	// item (default yes).
	EndUserIssues *bool `yaml:"end_user_issues,omitempty" json:"end_user_issues,omitempty"`
	// MinLabelPriority is the lowest governor.labels.priority level whose
	// labels count as high priority: urgent, high (default), medium or low,
	// or off to take no label from that mapping.
	MinLabelPriority string `yaml:"min_label_priority,omitempty" json:"min_label_priority,omitempty"`
	// Labels are further labels that count as high priority (default
	// priority/high). An explicit empty list adds none.
	Labels []string `yaml:"labels,omitempty" json:"labels,omitempty"`
	// OrdinaryAfter is the starvation guard: one ordinary item is offered
	// after every run of this many priority items (default 3). 0 offers
	// every priority item before any ordinary one.
	OrdinaryAfter *int `yaml:"ordinary_after,omitempty" json:"ordinary_after,omitempty"`
}

// PriorityItemsEnabled resolves hub.priority_items.enabled.
func (h HubConfig) PriorityItemsEnabled() bool {
	if h.PriorityItems == nil || h.PriorityItems.Enabled == nil {
		return DefaultPriorityItemsEnabled
	}
	return *h.PriorityItems.Enabled
}

// PriorityItemsStars resolves hub.priority_items.stars.
func (h HubConfig) PriorityItemsStars() bool {
	if h.PriorityItems == nil || h.PriorityItems.Stars == nil {
		return DefaultPriorityItemsStars
	}
	return *h.PriorityItems.Stars
}

// PriorityItemsEndUserIssues resolves hub.priority_items.end_user_issues.
func (h HubConfig) PriorityItemsEndUserIssues() bool {
	if h.PriorityItems == nil || h.PriorityItems.EndUserIssues == nil {
		return DefaultPriorityItemsEndUserIssues
	}
	return *h.PriorityItems.EndUserIssues
}

// PriorityItemsStarRoles resolves hub.priority_items.star_roles, lower-cased
// and trimmed. nil means the default; an explicit empty list stays empty.
func (h HubConfig) PriorityItemsStarRoles() []string {
	if h.PriorityItems == nil || h.PriorityItems.StarRoles == nil {
		return append([]string(nil), DefaultPriorityItemsStarRoles...)
	}
	return cleanPriorityItemsList(h.PriorityItems.StarRoles)
}

// PriorityItemsStarRoleCounts reports whether a star set by a user holding
// role counts.
func (h HubConfig) PriorityItemsStarRoleCounts(role string) bool {
	role = strings.ToLower(strings.TrimSpace(role))
	if role == "" {
		return false
	}
	for _, allowed := range h.PriorityItemsStarRoles() {
		if allowed == role {
			return true
		}
	}
	return false
}

// PriorityItemsMinLabelPriority resolves hub.priority_items.min_label_priority.
func (h HubConfig) PriorityItemsMinLabelPriority() string {
	if h.PriorityItems == nil {
		return DefaultPriorityItemsMinLabelPriority
	}
	if v := strings.ToLower(strings.TrimSpace(h.PriorityItems.MinLabelPriority)); v != "" {
		return v
	}
	return DefaultPriorityItemsMinLabelPriority
}

// PriorityItemsLabels resolves hub.priority_items.labels, lower-cased and
// trimmed. nil means the default; an explicit empty list stays empty.
func (h HubConfig) PriorityItemsLabels() []string {
	if h.PriorityItems == nil || h.PriorityItems.Labels == nil {
		return append([]string(nil), DefaultPriorityItemsLabels...)
	}
	return cleanPriorityItemsList(h.PriorityItems.Labels)
}

// PriorityItemsOrdinaryAfter resolves hub.priority_items.ordinary_after,
// clamped into [0, MaxPriorityItemsOrdinaryAfter] so a hand-edited value can
// never produce a negative run.
func (h HubConfig) PriorityItemsOrdinaryAfter() int {
	if h.PriorityItems == nil || h.PriorityItems.OrdinaryAfter == nil {
		return DefaultPriorityItemsOrdinaryAfter
	}
	n := *h.PriorityItems.OrdinaryAfter
	if n < 0 {
		return 0
	}
	if n > MaxPriorityItemsOrdinaryAfter {
		return MaxPriorityItemsOrdinaryAfter
	}
	return n
}

// ValidatePriorityItems rejects a hub.priority_items block that could not
// mean what it says: an unknown role, an unknown priority level, a blank or
// `hold` label (a hold is hands-off, never a priority, #18468), or a guard
// outside its range.
func (h HubConfig) ValidatePriorityItems() error {
	p := h.PriorityItems
	if p == nil {
		return nil
	}
	for i, role := range p.StarRoles {
		if !ValidRole(role) {
			return fmt.Errorf("hub.priority_items.star_roles[%d] %q is not a dashboard role (owner, merger, read-write, read)", i, role)
		}
	}
	switch strings.ToLower(strings.TrimSpace(p.MinLabelPriority)) {
	case "", "urgent", "high", "medium", "low", PriorityItemsLabelPriorityOff:
	default:
		return fmt.Errorf("hub.priority_items.min_label_priority %q must be one of urgent, high, medium, low, off", p.MinLabelPriority)
	}
	for i, label := range p.Labels {
		label = strings.TrimSpace(label)
		if label == "" {
			return fmt.Errorf("hub.priority_items.labels[%d] must not be empty", i)
		}
		if strings.EqualFold(label, "hold") {
			return fmt.Errorf("hub.priority_items.labels[%d] must not be %q: a hold is hands-off, never a priority (#18468)", i, label)
		}
	}
	if p.OrdinaryAfter != nil && (*p.OrdinaryAfter < 0 || *p.OrdinaryAfter > MaxPriorityItemsOrdinaryAfter) {
		return fmt.Errorf("hub.priority_items.ordinary_after must be between 0 and %d (got %d; 0 offers every priority item first)",
			MaxPriorityItemsOrdinaryAfter, *p.OrdinaryAfter)
	}
	return nil
}

func cleanPriorityItemsList(in []string) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v = strings.ToLower(strings.TrimSpace(v)); v != "" {
			out = append(out, v)
		}
	}
	return out
}
