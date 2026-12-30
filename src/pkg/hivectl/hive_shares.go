package hivectl

import (
	"fmt"
	"strconv"
	"strings"
)

// Per-hive shares (#24846 H7). The `shares` Commons strategy splits a relay's
// tasks between its hives in proportion to each hive's share number. A hive
// with no share counts as DefaultHiveShares, so turning the strategy on
// without setting any share splits work evenly.
const (
	DefaultHiveShares = 1
	MaxHiveShares     = 1000
)

// ValidateHiveShares accepts 0 (unset, meaning DefaultHiveShares) or a share
// number up to MaxHiveShares.
func ValidateHiveShares(shares int) error {
	if shares < 0 || shares > MaxHiveShares {
		return fmt.Errorf("shares %d must be between 1 and %d", shares, MaxHiveShares)
	}
	return nil
}

// EffectiveShares is the share number the relay applies to this profile.
func (p Profile) EffectiveShares() int {
	if p.Shares <= 0 {
		return DefaultHiveShares
	}
	return p.Shares
}

// SetShares records a hive's share number. Like every mutation it does not
// write; callers commit, which also projects HIVE_HUB_SHARES.
func (set *ProfileSet) SetShares(name string, shares int) (Profile, error) {
	if shares < 1 {
		return Profile{}, fmt.Errorf("shares %d must be between 1 and %d", shares, MaxHiveShares)
	}
	if err := ValidateHiveShares(shares); err != nil {
		return Profile{}, err
	}
	target, _ := set.Find(name)
	if target == nil {
		return Profile{}, fmt.Errorf("%w: %q", ErrProfileNotFound, name)
	}
	target.Shares = shares
	return *target, nil
}

// projectHiveShares writes HIVE_HUB_SHARES with one entry per hub, aligned
// with HIVE_HUB, once any profile has a share number. With none set the key
// is dropped: a stale list would no longer match HIVE_HUB.
func projectHiveShares(env *envFile, ordered []Profile) {
	anySet := false
	shares := make([]string, 0, len(ordered))
	for _, p := range ordered {
		if p.Shares > 0 {
			anySet = true
		}
		shares = append(shares, strconv.Itoa(p.EffectiveShares()))
	}
	if anySet {
		env.set("HIVE_HUB_SHARES", strings.Join(shares, ","))
		return
	}
	env.unset("HIVE_HUB_SHARES")
}

// AITool is the AI tool a hive's own profile saves: backend, model, effort.
type AITool struct {
	Backend, Model, Effort string
}

// SetAITool replaces the backend, model and effort saved on a hive's own
// profile. Empty values clear them. The registration, relays, shares and
// repository selection are left as they are.
func (set *ProfileSet) SetAITool(name string, tool AITool) (Profile, error) {
	target, _ := set.Find(name)
	if target == nil {
		return Profile{}, fmt.Errorf("%w: %q", ErrProfileNotFound, name)
	}
	for field, value := range map[string]string{"backend": tool.Backend, "model": tool.Model} {
		if err := validateEnvValue(field, value); err != nil {
			return Profile{}, err
		}
	}
	if err := ValidateReasoningEffort(tool.Effort); err != nil {
		return Profile{}, err
	}
	target.Backend, target.Model, target.Effort = tool.Backend, tool.Model, tool.Effort
	return *target, nil
}
