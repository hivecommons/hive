package governor

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Budget pace offload (#24945). Once the budget is exhausted the governor
// suppresses kicks until the window rolls over, and the hive stalls even with
// trusted contributors online. These helpers notice earlier that the hive is
// on pace to run out, and hand hive agent roles to contributors one step at a
// time. The math and the policy are pure so they can be tested by hand.

// Pace sources.
const (
	PaceSourceTokens     = "tokens"
	PaceSourceUsageGauge = "usage_gauge"
)

// BudgetPaceInput is everything ComputeBudgetPace reads.
type BudgetPaceInput struct {
	// Limit and Spend are governor.budget.total_tokens and the spend inside
	// the current window.
	Limit int64
	Spend int64
	// WindowStart and WindowEnd bound the current budget window.
	WindowStart time.Time
	WindowEnd   time.Time
	Now         time.Time
	// RecentBurnPerHour is the recent token burn rate. Zero falls back to
	// the window's average rate. Only used with a token limit.
	RecentBurnPerHour float64
	// GaugePct is the subscription usage gauge (0-100). It is the budget
	// when Limit is 0, as it is for the boost gate.
	GaugePct float64
	GaugeOK  bool
}

// BudgetPace is the pace of spend against the budget window.
type BudgetPace struct {
	Source string `json:"source"`
	// ElapsedFraction is how much of the window has passed (0-1).
	ElapsedFraction float64 `json:"elapsed_fraction"`
	// UsedFraction is how much of the budget is spent (0-1, may exceed 1).
	UsedFraction float64 `json:"used_fraction"`
	// Ratio is actual / expected spend; 1 means exactly on pace.
	Ratio float64 `json:"ratio"`
	// ProjectedExhaustion is when the budget runs out at the current burn
	// rate; zero when nothing is burning. It is capped at one window period
	// past now, so a tiny burn rate cannot overflow time.Duration.
	ProjectedExhaustion time.Time `json:"projected_exhaustion,omitempty"`
	// ExhaustsBeforeReset is true when ProjectedExhaustion falls before the
	// window ends.
	ExhaustsBeforeReset bool `json:"exhausts_before_reset"`
	// PeriodDays and DaysToExhaustion (counted from the window start)
	// describe the same numbers in days, for the one-line reason ("run out
	// on day 2.1 of 7").
	PeriodDays       float64 `json:"period_days"`
	DaysToExhaustion float64 `json:"days_to_exhaustion,omitempty"`
}

// paceMinElapsedFraction is how much of the budget window must pass before
// the pace means anything. Before it, the ratio divides by a tiny elapsed
// fraction and the burn-rate fallback extrapolates the first minutes of
// spend, so a small early spend reads as a large ratio.
const paceMinElapsedFraction = 0.05

// ComputeBudgetPace returns the pace of spend, or ok=false when there is no
// budget to pace against (no limit and no gauge), the window has not
// started, or less than paceMinElapsedFraction of it has passed.
//
//	expected = limit × elapsed ÷ period
//	ratio    = actual ÷ expected
//	exhaust  = now + remaining ÷ burn rate
func ComputeBudgetPace(in BudgetPaceInput) (BudgetPace, bool) {
	period := in.WindowEnd.Sub(in.WindowStart)
	elapsed := in.Now.Sub(in.WindowStart)
	if period <= 0 || elapsed <= 0 {
		return BudgetPace{}, false
	}
	if elapsed > period {
		elapsed = period
	}
	// The first minutes of a window are all noise: a small early spend over
	// a tiny elapsed fraction reads as a ratio far above the upper
	// threshold, which in on mode would offload a role right after every
	// rollover. No pace until part of the window has passed.
	if float64(elapsed) < paceMinElapsedFraction*float64(period) {
		return BudgetPace{}, false
	}
	pace := BudgetPace{
		ElapsedFraction: elapsed.Hours() / period.Hours(),
		PeriodDays:      period.Hours() / hoursPerDay,
	}
	// burnPerHour is in budget fractions per hour.
	var burnPerHour float64
	switch {
	case in.Limit > 0:
		pace.Source = PaceSourceTokens
		pace.UsedFraction = float64(in.Spend) / float64(in.Limit)
		if in.RecentBurnPerHour > 0 {
			burnPerHour = in.RecentBurnPerHour / float64(in.Limit)
		}
	case in.GaugeOK:
		pace.Source = PaceSourceUsageGauge
		pace.UsedFraction = in.GaugePct / 100
	default:
		return BudgetPace{}, false
	}
	if pace.UsedFraction < 0 {
		pace.UsedFraction = 0
	}
	if burnPerHour <= 0 {
		burnPerHour = pace.UsedFraction / elapsed.Hours()
	}
	pace.Ratio = pace.UsedFraction / pace.ElapsedFraction
	if burnPerHour > 0 {
		remaining := math.Max(0, 1-pace.UsedFraction)
		hours := remaining / burnPerHour
		// A very slow burn projects centuries out, past what time.Duration
		// holds; the conversion would wrap negative and read as already
		// exhausted. Anything past now + period is after the window end
		// anyway (now > WindowStart), so the cap does not change the answer.
		if maxHours := period.Hours(); hours > maxHours || math.IsInf(hours, 0) || math.IsNaN(hours) {
			hours = maxHours
		}
		pace.ProjectedExhaustion = in.Now.Add(time.Duration(hours * float64(time.Hour)))
		pace.ExhaustsBeforeReset = pace.ProjectedExhaustion.Before(in.WindowEnd)
		pace.DaysToExhaustion = (in.Now.Sub(in.WindowStart).Hours() + hours) / hoursPerDay
	}
	return pace, true
}

// Pace offload actions.
const (
	PaceActionNone     = "none"
	PaceActionOffload  = "offload"
	PaceActionHandBack = "hand_back"
)

// PaceOffloadedRole is a hive agent role currently handed to a contributor.
type PaceOffloadedRole struct {
	Role        string    `json:"role"`
	Contributor string    `json:"contributor"`
	Since       time.Time `json:"since"`
}

// PaceContributor is a contributor the governor may hand a role to.
type PaceContributor struct {
	ID            string
	Online        bool
	Tier          string
	ModelAccepted bool
	// BusyRoles are roles the contributor already works.
	BusyRoles []string
}

// PaceOffloadInput is everything DecidePaceOffload reads.
type PaceOffloadInput struct {
	Mode   string
	Policy config.PaceOffloadPolicy
	Pace   BudgetPace
	PaceOK bool
	// RoleSpend is each hive agent role's spend this window; the most
	// expensive role is offloaded first.
	RoleSpend    map[string]int64
	Offloaded    []PaceOffloadedRole
	Contributors []PaceContributor
	LastStep     time.Time
	Now          time.Time
	// HandedBack is when each role was last handed back (keyed lower-case).
	// A role handed back less than PaceRoleCooldown ago is not offloaded
	// again automatically, so a pace flapping across the band does not
	// repeat the same handoff.
	HandedBack map[string]time.Time
	// Force is the owner's manual override: PaceActionOffload ("Offload
	// now") or PaceActionHandBack ("Hand back now"). It acts regardless of
	// pace, cool-down, mode and the kill switch.
	Force string
}

// PaceOffloadDecision is one step of the policy.
type PaceOffloadDecision struct {
	Action      string `json:"action"`
	Role        string `json:"role,omitempty"`
	Contributor string `json:"contributor,omitempty"`
	Reason      string `json:"reason"`
	// Apply is true when the step should be carried out; false in
	// recommend mode, where it is only shown.
	Apply  bool `json:"apply"`
	Manual bool `json:"manual,omitempty"`
}

// DecidePaceOffload returns at most one step: offload the most expensive
// eligible role, hand one back, or nothing.
func DecidePaceOffload(in PaceOffloadInput) PaceOffloadDecision {
	policy := in.Policy.Effective()
	mode := config.BudgetConfig{PaceOffload: in.Mode}.EffectivePaceOffloadMode()
	none := func(reason string) PaceOffloadDecision {
		return PaceOffloadDecision{Action: PaceActionNone, Reason: reason}
	}
	manual := in.Force == PaceActionOffload || in.Force == PaceActionHandBack
	apply := mode == PaceOffloadModeOn || manual

	// A role whose contributor went offline comes back first, whatever the
	// pace: nobody is working it. The kill switch stops this like every
	// other automatic step; the owner can still return the role with
	// "Hand back now".
	if !manual && mode != config.PaceOffloadOff && !policy.Stopped {
		online := map[string]bool{}
		for _, c := range in.Contributors {
			online[c.ID] = c.Online
		}
		for _, o := range in.Offloaded {
			if !online[o.Contributor] {
				return PaceOffloadDecision{Action: PaceActionHandBack, Role: o.Role, Contributor: o.Contributor,
					Reason: fmt.Sprintf("%s went offline; handed %s back", o.Contributor, o.Role), Apply: apply}
			}
		}
	}

	if in.Force == PaceActionHandBack {
		if len(in.Offloaded) == 0 {
			return none("Hand back now: no role is offloaded")
		}
		o := newestOffload(in.Offloaded)
		return PaceOffloadDecision{Action: PaceActionHandBack, Role: o.Role, Contributor: o.Contributor,
			Reason: fmt.Sprintf("Hand back now: handed %s back from %s", o.Role, o.Contributor), Apply: true, Manual: true}
	}
	if !manual {
		switch {
		case mode == config.PaceOffloadOff:
			return none("pace offload is off")
		case policy.Stopped:
			return none("pace offload is stopped")
		case !in.PaceOK:
			return none("no budget pace yet")
		case !in.LastStep.IsZero() && in.Now.Sub(in.LastStep) < policy.MinStep():
			return none("waiting for the step cool-down")
		}
	}

	over := in.PaceOK && (in.Pace.Ratio > policy.UpperRatio || in.Pace.ExhaustsBeforeReset)
	under := in.PaceOK && in.Pace.Ratio < policy.LowerRatio && !in.Pace.ExhaustsBeforeReset
	paceText := paceReason(in.Pace, in.PaceOK)

	if !manual && under {
		if len(in.Offloaded) == 0 {
			return none(paceText + "; on pace")
		}
		o := newestOffload(in.Offloaded)
		return PaceOffloadDecision{Action: PaceActionHandBack, Role: o.Role, Contributor: o.Contributor,
			Reason: fmt.Sprintf("%s; handed %s back from %s", paceText, o.Role, o.Contributor), Apply: apply}
	}
	if !manual && !over {
		return none(paceText + "; within thresholds")
	}
	if len(in.Offloaded) >= policy.MaxRoles {
		return none(fmt.Sprintf("%s; already at the cap of %d offloaded roles", paceText, policy.MaxRoles))
	}
	role, contributor := nextPaceOffload(in, policy)
	if role == "" {
		return none(paceText + "; no role left to offload")
	}
	if contributor == "" {
		return none(fmt.Sprintf("%s; no eligible contributor for %s", paceText, role))
	}
	reason := fmt.Sprintf("%s; offloaded %s to %s", paceText, role, contributor)
	if manual {
		reason = fmt.Sprintf("Offload now: offloaded %s to %s", role, contributor)
	}
	return PaceOffloadDecision{Action: PaceActionOffload, Role: role, Contributor: contributor,
		Reason: reason, Apply: apply, Manual: manual}
}

// PaceRoleCooldown is how long a handed-back role stays ineligible for an
// automatic re-offload: a few step cool-downs, so one flap of the pace ratio
// across the band cannot hand the same role out again on the next step.
func PaceRoleCooldown(policy config.PaceOffloadPolicy) time.Duration {
	return paceRoleCooldownSteps * policy.Effective().MinStep()
}

const paceRoleCooldownSteps = 4

// PaceOffloadModeOn is config.PaceOffloadOn, named here for readers of the
// governor package.
const PaceOffloadModeOn = config.PaceOffloadOn

func paceReason(p BudgetPace, ok bool) string {
	if !ok {
		return "no budget pace"
	}
	if p.ExhaustsBeforeReset {
		return fmt.Sprintf("on track to run out on day %.1f of %.0f (pace %.2f×)", p.DaysToExhaustion, p.PeriodDays, p.Ratio)
	}
	return fmt.Sprintf("pace %.2f×", p.Ratio)
}

func newestOffload(roles []PaceOffloadedRole) PaceOffloadedRole {
	newest := roles[0]
	for _, o := range roles[1:] {
		if o.Since.After(newest.Since) {
			newest = o
		}
	}
	return newest
}

// nextPaceOffload picks the most expensive role not already offloaded, not
// kept on the hive and (unless forced) not handed back within the role
// cool-down, that has an eligible contributor. A role nobody can take is
// skipped so it does not hold up cheaper roles; when no role has a taker it
// returns the most expensive candidate with an empty contributor, for the
// reason text.
func nextPaceOffload(in PaceOffloadInput, policy config.PaceOffloadPolicy) (role, contributor string) {
	manual := in.Force == PaceActionOffload
	cooldown := PaceRoleCooldown(policy)
	taken := map[string]bool{}
	assigned := map[string]bool{}
	for _, o := range in.Offloaded {
		taken[strings.ToLower(o.Role)] = true
		assigned[o.Contributor] = true
	}
	roles := make([]string, 0, len(in.RoleSpend))
	for r := range in.RoleSpend {
		if taken[strings.ToLower(r)] || policy.IsNeverOffload(r) {
			continue
		}
		if at, ok := in.HandedBack[strings.ToLower(r)]; ok && !manual && in.Now.Sub(at) < cooldown {
			continue
		}
		roles = append(roles, r)
	}
	sort.Slice(roles, func(i, j int) bool {
		if in.RoleSpend[roles[i]] != in.RoleSpend[roles[j]] {
			return in.RoleSpend[roles[i]] > in.RoleSpend[roles[j]]
		}
		return roles[i] < roles[j]
	})
	if len(roles) == 0 {
		return "", ""
	}
	for _, r := range roles {
		for _, c := range in.Contributors {
			if !assigned[c.ID] && paceContributorEligible(c, r) {
				return r, c.ID
			}
		}
	}
	return roles[0], ""
}

// paceContributorEligible: online, trusted tier or above, an accepted model,
// and not already busy in that role.
func paceContributorEligible(c PaceContributor, role string) bool {
	if !c.Online || !c.ModelAccepted || strings.TrimSpace(c.ID) == "" {
		return false
	}
	tierOK := false
	for _, t := range config.DefaultClankerApprovedTiers {
		if strings.EqualFold(strings.TrimSpace(c.Tier), t) {
			tierOK = true
			break
		}
	}
	if !tierOK {
		return false
	}
	for _, r := range c.BusyRoles {
		if strings.EqualFold(r, role) {
			return false
		}
	}
	return true
}

// PaceOffloader carries out pace offload decisions and keeps what it handed
// out. Assign and HandBack are the clanker role assignment; Audit records the
// one-line reason. Any of them may be nil.
type PaceOffloader struct {
	Assign   func(role, contributor string) error
	HandBack func(role, contributor string) error
	Audit    func(d PaceOffloadDecision)

	mu         sync.Mutex
	offloaded  []PaceOffloadedRole
	lastStep   time.Time
	handedBack map[string]time.Time
}

// Offloaded returns the roles currently handed out.
func (o *PaceOffloader) Offloaded() []PaceOffloadedRole {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]PaceOffloadedRole(nil), o.offloaded...)
}

// Step decides one step from in (Offloaded, LastStep and HandedBack are
// filled from the offloader's own state), and carries it out and audits it when the decision
// says to apply it. A recommend-mode step is only returned, for display.
func (o *PaceOffloader) Step(in PaceOffloadInput) (PaceOffloadDecision, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	in.Offloaded = append([]PaceOffloadedRole(nil), o.offloaded...)
	in.LastStep = o.lastStep
	in.HandedBack = make(map[string]time.Time, len(o.handedBack))
	for r, at := range o.handedBack {
		in.HandedBack[r] = at
	}
	d := DecidePaceOffload(in)
	if d.Action == PaceActionNone {
		return d, nil
	}
	if d.Apply {
		switch d.Action {
		case PaceActionOffload:
			if o.Assign != nil {
				if err := o.Assign(d.Role, d.Contributor); err != nil {
					return d, err
				}
			}
			o.offloaded = append(o.offloaded, PaceOffloadedRole{Role: d.Role, Contributor: d.Contributor, Since: in.Now})
		case PaceActionHandBack:
			if o.HandBack != nil {
				if err := o.HandBack(d.Role, d.Contributor); err != nil {
					return d, err
				}
			}
			kept := o.offloaded[:0]
			for _, r := range o.offloaded {
				if !(r.Role == d.Role && r.Contributor == d.Contributor) {
					kept = append(kept, r)
				}
			}
			o.offloaded = kept
			if o.handedBack == nil {
				o.handedBack = map[string]time.Time{}
			}
			o.handedBack[strings.ToLower(d.Role)] = in.Now
		}
		o.lastStep = in.Now
		if o.Audit != nil {
			o.Audit(d)
		}
	}
	return d, nil
}
