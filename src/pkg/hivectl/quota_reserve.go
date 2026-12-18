package hivectl

import (
	"fmt"
	"strconv"
	"strings"
)

// QuotaReserve holds optional launch-time quota guard percentages.
// An empty field leaves the corresponding environment setting unset by
// the profile or relay. "0" is an explicit reserve.
type QuotaReserve struct {
	MinRemainingPct       string `yaml:"min_remaining_pct,omitempty" json:"min_remaining_pct,omitempty"`
	ShortMinRemainingPct  string `yaml:"short_min_remaining_pct,omitempty" json:"short_min_remaining_pct,omitempty"`
	WeeklyMinRemainingPct string `yaml:"weekly_min_remaining_pct,omitempty" json:"weekly_min_remaining_pct,omitempty"`
}

// Validate checks the same whole-percent range as the contributor relay.
func (q QuotaReserve) Validate() error {
	for _, field := range []struct{ name, value string }{
		{"min_remaining_pct", q.MinRemainingPct},
		{"short_min_remaining_pct", q.ShortMinRemainingPct},
		{"weekly_min_remaining_pct", q.WeeklyMinRemainingPct},
	} {
		if field.value == "" {
			continue
		}
		pct, err := strconv.Atoi(field.value)
		if err != nil || pct > 100 || strings.Trim(field.value, "0123456789") != "" {
			return fmt.Errorf("quota reserve %s must be a whole percentage from 0 to 100", field.name)
		}
	}
	return nil
}
