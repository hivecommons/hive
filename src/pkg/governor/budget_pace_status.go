package governor

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Live budget pace (#24945). budget_pace.go holds the pure math and policy;
// this file feeds them from the governor's own budget window, role spend and
// the contributor roster the eval cycle reports, so the dashboard, the admin
// MCP and anything reading them (Buzzsaw) see the same numbers.
//
// Nothing here assigns a role: every mode only shows the recommendation
// (Acting is always false), and the status says so when the mode is on.

// PaceOffloadNotActingNote is the status note while pace_offload is on, which
// shows the same advice as recommend.
const PaceOffloadNotActingNote = "pace_offload is advice only: on shows the same recommendation as recommend, and the governor never moves a role. To let contributors spend their own inference on a role, set agents.<name>.contributor_first"

// PaceOffloadStatus is the governor's live budget pace and the step the pace
// offload policy recommends now.
type PaceOffloadStatus struct {
	At     time.Time                `json:"at"`
	Mode   string                   `json:"mode"`
	Policy config.PaceOffloadPolicy `json:"policy"`
	PaceOK bool                     `json:"pace_ok"`
	Pace   *BudgetPace              `json:"pace,omitempty"`
	// NoPaceReason says why there is no pace when PaceOK is false.
	NoPaceReason   string              `json:"no_pace_reason,omitempty"`
	Recommendation PaceOffloadDecision `json:"recommendation"`
	// Offloaded is the roles handed to contributors; empty until the step
	// is carried out.
	Offloaded []PaceOffloadedRole `json:"offloaded"`
	// RoleSpend is the lifetime token spend per hive agent role the policy
	// ranks by (most expensive is offloaded first).
	RoleSpend map[string]int64 `json:"role_spend"`
	// Contributors and EligibleContributors count the roster the eval cycle
	// last reported, and how many of them could take some role.
	Contributors         int `json:"contributors"`
	EligibleContributors int `json:"eligible_contributors"`
	// Acting is always false: the governor never carries the recommendation
	// out. See Note.
	Acting bool   `json:"acting"`
	Note   string `json:"note,omitempty"`
}

// SetPaceOffloadRoster replaces the contributor roster the pace offload
// policy picks from. The eval cycle calls it once per tick with every
// connected relay; nil means nobody is connected.
func (g *Governor) SetPaceOffloadRoster(roster []PaceContributor) {
	cp := make([]PaceContributor, 0, len(roster))
	for _, c := range roster {
		c.BusyRoles = append([]string(nil), c.BusyRoles...)
		cp = append(cp, c)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.paceRoster = cp
}

// PaceGaugeReading is how much of a subscription window is used, with the
// window it was measured over.
type PaceGaugeReading struct {
	PctUsed     float64
	WindowStart time.Time
	WindowEnd   time.Time
}

// PaceUsageGauge reads the subscription window the pace is measured against
// when no token budget is set; false when no provider states one.
type PaceUsageGauge func(now time.Time) (PaceGaugeReading, bool)

// SetPaceUsageGauge installs the gauge.
func (g *Governor) SetPaceUsageGauge(gauge PaceUsageGauge) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.paceUsageGauge = gauge
}

// PaceOffloadStatus computes the live pace and the recommended step. It
// changes nothing.
func (g *Governor) PaceOffloadStatus() PaceOffloadStatus {
	g.mu.RLock()
	now := g.now()
	budgetCfg := g.cfg.Budget
	in := BudgetPaceInput{
		Limit: g.budget.WeeklyLimit,
		Spend: g.budget.CurrentSpend,
		Now:   now,
	}
	if !g.budget.ResetAt.IsZero() {
		in.WindowStart = g.budget.ResetAt
		in.WindowEnd = g.budget.ResetAt.Add(g.budgetWindowDuration())
	}
	gauge := g.paceUsageGauge
	roleSpend := g.paceRoleSpendLocked()
	roster := make([]PaceContributor, len(g.paceRoster))
	copy(roster, g.paceRoster)
	g.mu.RUnlock()

	policy := budgetCfg.PaceOffloadPolicy.Effective()
	in.MinElapsedFraction = policy.MinElapsedFraction()
	if in.Limit <= 0 && gauge != nil {
		if reading, ok := gauge(now); ok {
			in.GaugePct, in.GaugeOK = reading.PctUsed, true
			in.GaugeWindowStart, in.GaugeWindowEnd = reading.WindowStart, reading.WindowEnd
		}
	}

	st := PaceOffloadStatus{
		At:           now,
		Mode:         budgetCfg.EffectivePaceOffloadMode(),
		Policy:       policy,
		RoleSpend:    roleSpend,
		Contributors: len(roster),
		Offloaded:    []PaceOffloadedRole{},
	}
	pace, ok := ComputeBudgetPace(in)
	st.PaceOK = ok
	if ok {
		st.Pace = &pace
	} else {
		st.NoPaceReason = noPaceReason(in, policy)
	}
	for _, c := range roster {
		for role := range roleSpend {
			if paceContributorEligible(c, role) {
				st.EligibleContributors++
				break
			}
		}
	}
	d := DecidePaceOffload(PaceOffloadInput{
		Mode:         st.Mode,
		Policy:       budgetCfg.PaceOffloadPolicy,
		Pace:         pace,
		PaceOK:       ok,
		RoleSpend:    roleSpend,
		Offloaded:    st.Offloaded,
		Contributors: roster,
		Now:          now,
	})
	d.Apply = false
	st.Recommendation = d
	if st.Mode == config.PaceOffloadOn {
		st.Note = PaceOffloadNotActingNote
	}
	return st
}

// ObservePaceOffload computes the status and logs the recommendation when it
// differs from the last one observed, so the hive log records each change
// once rather than every tick. changed reports whether it logged.
func (g *Governor) ObservePaceOffload() (st PaceOffloadStatus, changed bool) {
	st = g.PaceOffloadStatus()
	r := st.Recommendation
	key := r.Action + "|" + r.Role + "|" + r.Contributor
	g.mu.Lock()
	if key != g.paceLastRecommendation {
		g.paceLastRecommendation = key
		changed = true
	}
	logger := g.logger
	g.mu.Unlock()
	if changed && logger != nil && st.Mode != config.PaceOffloadOff {
		logger.Info("budget pace offload recommendation",
			"mode", st.Mode,
			"action", r.Action,
			"role", r.Role,
			"contributor", r.Contributor,
			"reason", r.Reason,
			"acting", st.Acting,
		)
	}
	return st, changed
}

// paceRoleSpendLocked is the spend per hive agent role the policy may
// offload: every configured agent except the supervisor, which a Clanker may
// never run. Spend is the token collector's lifetime total per agent, the
// only per-agent figure the governor keeps; it ranks the roles, nothing more.
// Callers hold g.mu.
func (g *Governor) paceRoleSpendLocked() map[string]int64 {
	out := make(map[string]int64, len(g.agents))
	for name := range g.agents {
		if strings.EqualFold(strings.TrimSpace(name), config.ClankerRoleSupervisor) {
			continue
		}
		out[name] = g.budget.ByAgent[name]
	}
	return out
}

func noPaceReason(in BudgetPaceInput, policy config.PaceOffloadPolicy) string {
	switch {
	case in.Limit <= 0 && !in.GaugeOK:
		return "no token budget is set (governor.budget.total_tokens is 0) and no subscription usage reading states its window length and reset time"
	case in.Limit > 0 && in.WindowStart.IsZero():
		return "the budget window has not opened yet"
	}
	return fmt.Sprintf("less than %d%% of the budget window has passed", policy.MinElapsedPct)
}
