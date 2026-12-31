package config

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/repoweight"
)

// ProducerRepoWeightingConfig is governor.producer_repo_weighting
// (hivecommons/hive#28991): producers favour the repositories with room, so
// one full repository does not starve the rest. pkg/repoweight owns the rule;
// these are its settings. In every number 0 means the default.
type ProducerRepoWeightingConfig struct {
	// Enabled turns it on. Off, every producer rotates over its own list.
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// FreeHours is how many hours of work a repository may hold and still get
	// full weight; from HeldHours it is held back.
	FreeHours int `yaml:"free_hours,omitempty" json:"free_hours,omitempty"`
	HeldHours int `yaml:"held_hours,omitempty" json:"held_hours,omitempty"`
	// HeldWeightPercent is the weight of a repository that is held back, in
	// percent of a full one. nil means the default; 0 sends it nothing.
	HeldWeightPercent *int `yaml:"held_weight_percent,omitempty" json:"held_weight_percent,omitempty"`
	// MinInFlight is the number of items below which a repository always has
	// room.
	MinInFlight int `yaml:"min_in_flight,omitempty" json:"min_in_flight,omitempty"`
	// WindowHours is the time over which merges are counted.
	WindowHours int `yaml:"window_hours,omitempty" json:"window_hours,omitempty"`
	// FullListRoles are the roles whose prompt names every repository, held
	// back or not: only the repository they start with follows the weights.
	// nil means DefaultFullListRoles; a configured list replaces it.
	FullListRoles *[]string `yaml:"full_list_roles,omitempty" json:"full_list_roles,omitempty"`
}

const (
	// DefaultRepoWeightFreeHours is the Flow panel's own measure of too much
	// in work.
	DefaultRepoWeightFreeHours   = FlowInWorkHours
	DefaultRepoWeightHeldHours   = 8
	DefaultRepoWeightHeldPercent = 5
	DefaultRepoWeightMinInFlight = 10
	DefaultRepoWeightWindowHours = 24

	repoWeightFullPercent    = 100
	repoWeightMaxHours       = 7 * 24
	repoWeightMaxMinInFlight = 10000
)

// DefaultFullListRoles is the security check, whose turn sweeps every managed
// repository for known vulnerabilities.
var DefaultFullListRoles = []string{"sec-check"}

// Validate refuses settings that contradict each other.
func (c ProducerRepoWeightingConfig) Validate() error {
	const key = "governor.producer_repo_weighting."
	for _, f := range []struct {
		name   string
		v, max int
	}{
		{"free_hours", c.FreeHours, repoWeightMaxHours}, {"held_hours", c.HeldHours, repoWeightMaxHours},
		{"window_hours", c.WindowHours, repoWeightMaxHours}, {"min_in_flight", c.MinInFlight, repoWeightMaxMinInFlight},
	} {
		if f.v < 0 || f.v > f.max {
			return fmt.Errorf("%s%s must be between 0 (the default) and %d", key, f.name, f.max)
		}
	}
	if p := c.HeldWeightPercent; p != nil && (*p < 0 || *p > repoWeightFullPercent) {
		return fmt.Errorf("%sheld_weight_percent must be between 0 and %d", key, repoWeightFullPercent)
	}
	if s := c.Settings(); s.HeldHours <= s.FreeHours {
		return fmt.Errorf("%sheld_hours (%v) must be above free_hours (%v)", key, s.HeldHours, s.FreeHours)
	}
	return nil
}

// Clone copies the settings with nothing shared, so a partial update can be
// decoded over the copy and thrown away when it is refused.
func (c ProducerRepoWeightingConfig) Clone() ProducerRepoWeightingConfig {
	if c.HeldWeightPercent != nil {
		percent := *c.HeldWeightPercent
		c.HeldWeightPercent = &percent
	}
	if c.FullListRoles != nil {
		roles := slices.Clone(*c.FullListRoles)
		c.FullListRoles = &roles
	}
	return c
}

// Settings resolves the defaults into the rule's settings.
func (c ProducerRepoWeightingConfig) Settings() repoweight.Settings {
	percent := DefaultRepoWeightHeldPercent
	if c.HeldWeightPercent != nil {
		percent = *c.HeldWeightPercent
	}
	return repoweight.Settings{
		Enabled:     c.Enabled,
		FreeHours:   float64(orDefaultInt(c.FreeHours, DefaultRepoWeightFreeHours)),
		HeldHours:   float64(orDefaultInt(c.HeldHours, DefaultRepoWeightHeldHours)),
		HeldWeight:  float64(percent) / repoWeightFullPercent,
		MinInFlight: orDefaultInt(c.MinInFlight, DefaultRepoWeightMinInFlight),
	}
}

// Window is the time over which merges are counted.
func (c ProducerRepoWeightingConfig) Window() time.Duration {
	return time.Duration(orDefaultInt(c.WindowHours, DefaultRepoWeightWindowHours)) * time.Hour
}

// FullListRole reports whether role's prompt always names every repository.
func (c ProducerRepoWeightingConfig) FullListRole(role string) bool {
	roles := DefaultFullListRoles
	if c.FullListRoles != nil {
		roles = *c.FullListRoles
	}
	return slices.ContainsFunc(roles, func(r string) bool { return strings.EqualFold(strings.TrimSpace(r), role) })
}

func orDefaultInt(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}
