package hivectl

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"gopkg.in/yaml.v3"
)

// Relay budget declaration (#25051 H20, design: docs/rfc-24999-local-model-and-budget.md).
//
// A relay declares what its work costs the contributor: a subscription (the
// quota guard measures it), pay-per-use credit, or a local model that costs
// nothing. The declaration stays on this machine; the hive never sees it.

const (
	BudgetKindSubscription = "subscription"
	BudgetKindPayPerUse    = "pay_per_use"
	BudgetKindLocal        = "local"

	// BudgetHoldReason is the relay status reason while the month's spend has
	// reached the cap.
	BudgetHoldReason = "budget_hold"

	budgetStateFileName = "budget-state.json"
	budgetStateMode     = 0o600
	budgetMonthLayout   = "2006-01"

	envBudgetKind       = "HIVE_CONTRIBUTOR_BUDGET_KIND"
	envBudgetMonthlyCap = "HIVE_CONTRIBUTOR_BUDGET_MONTHLY_CAP_USD"
)

// BudgetKinds lists the values of --budget-kind.
var BudgetKinds = []string{BudgetKindSubscription, BudgetKindPayPerUse, BudgetKindLocal}

// RelayBudget is the optional `budget` block of a relay entry.
type RelayBudget struct {
	Kind string `yaml:"kind,omitempty" json:"kind,omitempty"`
	// MonthlyCapUSD is the calendar-month cap in the contributor's local time;
	// 0 means no cap.
	MonthlyCapUSD float64              `yaml:"monthly_cap_usd,omitempty" json:"monthly_cap_usd,omitempty"`
	Unknown       map[string]yaml.Node `yaml:",inline" json:"-"`
}

// IsZero lets omitzero drop an empty block.
func (b RelayBudget) IsZero() bool {
	return b.Kind == "" && b.MonthlyCapUSD == 0 && len(b.Unknown) == 0
}

// ValidateBudgetKind accepts the empty kind (subscription) or one of BudgetKinds.
func ValidateBudgetKind(kind string) error {
	if kind == "" {
		return nil
	}
	for _, k := range BudgetKinds {
		if kind == k {
			return nil
		}
	}
	return fmt.Errorf("budget kind %q must be one of %v", kind, BudgetKinds)
}

// Validate checks the kind and cap. A cap only means something for pay_per_use.
func (b RelayBudget) Validate() error {
	if err := ValidateBudgetKind(b.Kind); err != nil {
		return err
	}
	if math.IsNaN(b.MonthlyCapUSD) || math.IsInf(b.MonthlyCapUSD, 0) || b.MonthlyCapUSD < 0 {
		return fmt.Errorf("monthly cap %v must be a number of dollars, zero or more", b.MonthlyCapUSD)
	}
	if b.MonthlyCapUSD > 0 && b.Kind != BudgetKindPayPerUse {
		return errors.New("a monthly cap needs budget kind pay_per_use")
	}
	return nil
}

// WithModelServer applies the default of a relay that has a model server: its
// kind is local unless it declares another one.
func (b RelayBudget) WithModelServer(m ModelServer) RelayBudget {
	if b.Kind == "" && !m.IsZero() {
		b.Kind = BudgetKindLocal
	}
	return b
}

// EffectiveKind is the declared kind, subscription when none is declared.
func (b RelayBudget) EffectiveKind() string {
	if b.Kind == "" {
		return BudgetKindSubscription
	}
	return b.Kind
}

// BudgetSpend sums the cost of the terminal rows of the month containing now
// (local time). estimated is true when any counted row is a tier estimate or
// has no cost at all, so a cap is read as conservative.
func BudgetSpend(records []RelayAuditRecord, now time.Time) (usd float64, estimated bool) {
	month := now.Local().Format(budgetMonthLayout)
	for _, r := range records {
		if !r.IsTerminal() || r.TS.Local().Format(budgetMonthLayout) != month {
			continue
		}
		if r.CostUSD != nil {
			usd += *r.CostUSD
		}
		if r.CostStatus == CostStatusEstimated || r.CostStatus == CostStatusUnknown {
			estimated = true
		}
	}
	return math.Round(usd*costDecimals) / costDecimals, estimated
}

// BudgetHeld reports whether spend has reached a set cap.
func BudgetHeld(b RelayBudget, spend float64) bool {
	return b.MonthlyCapUSD > 0 && spend >= b.MonthlyCapUSD
}

// BudgetStateV1 is budget-state.json, which the relay reads at admission.
// hivectl writes it because the price table lives here, not in the relay.
type BudgetStateV1 struct {
	Month     string  `json:"month"`
	SpendUSD  float64 `json:"spend_usd"`
	CapUSD    float64 `json:"cap_usd"`
	Estimated bool    `json:"estimated"`
	Held      bool    `json:"held"`
}

// BudgetStatePath is where the relay looks for the spend state.
func (s *ProfileStore) BudgetStatePath() string { return filepath.Join(s.dir, budgetStateFileName) }

// RefreshBudgetState recomputes the month's spend from the audit rows and
// writes it for the relay. With no cap the file is removed. A missing audit
// file counts as no spend.
func (s *ProfileStore) RefreshBudgetState(b RelayBudget, now time.Time) (BudgetStateV1, error) {
	path := s.BudgetStatePath()
	if b.MonthlyCapUSD <= 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return BudgetStateV1{}, fmt.Errorf("remove budget state: %w", err)
		}
		return BudgetStateV1{}, nil
	}
	records, _, err := s.LoadRelayAudit()
	if err != nil && !errors.Is(err, ErrRelayActivityUnavailable) {
		return BudgetStateV1{}, err
	}
	state := budgetStateFor(b, records, now)
	data, err := json.Marshal(state)
	if err != nil {
		return state, err
	}
	if err := s.writeFile(path, "budget-state-*.json.tmp", data); err != nil {
		return state, fmt.Errorf("write budget state: %w", err)
	}
	return state, os.Chmod(path, budgetStateMode)
}

// budgetStateFor builds one month's spend state from already-priced rows: the
// shape RefreshBudgetState writes for the instance dir and the rootless launch
// refreshes into the staged copy (relay_budget_stage.go).
func budgetStateFor(b RelayBudget, records []RelayAuditRecord, now time.Time) BudgetStateV1 {
	spend, estimated := BudgetSpend(records, now)
	return BudgetStateV1{Month: now.Local().Format(budgetMonthLayout), SpendUSD: spend, CapUSD: b.MonthlyCapUSD,
		Estimated: estimated, Held: BudgetHeld(b, spend)}
}

// RelayBudgetV1 is the budget block of `relay status`.
type RelayBudgetV1 struct {
	Kind      string  `json:"kind" yaml:"kind"`
	CapUSD    float64 `json:"monthly_cap_usd,omitempty" yaml:"monthly_cap_usd,omitempty"`
	SpendUSD  float64 `json:"spend_usd,omitempty" yaml:"spend_usd,omitempty"`
	Estimated bool    `json:"estimated,omitempty" yaml:"estimated,omitempty"`
}

// budgetEnvSource reads the sourced environment the budget block was
// projected into: the instance's envFile on the status path, the launch's
// relayLaunchEnv on the launch path.
type budgetEnvSource interface {
	value(key string) string
}

// budgetFromEnv reads the budget the launcher projected into the instance env.
func budgetFromEnv(env budgetEnvSource) RelayBudget {
	if env == nil {
		return RelayBudget{}
	}
	b := RelayBudget{Kind: env.value(envBudgetKind)}
	if raw := env.value(envBudgetMonthlyCap); raw != "" {
		b.MonthlyCapUSD, _ = strconv.ParseFloat(raw, 64)
	}
	return b
}

// instanceBudgetStatus refreshes the spend state and reports it, or nil for a
// relay that declared no budget.
func instanceBudgetStatus(instance *ProfileStore, now time.Time) *RelayBudgetV1 {
	env, err := readEnvFile(instance.EnvPath())
	if err != nil {
		return nil
	}
	b := budgetFromEnv(env)
	if b.IsZero() {
		return nil
	}
	out := &RelayBudgetV1{Kind: b.EffectiveKind(), CapUSD: b.MonthlyCapUSD}
	if state, err := instance.RefreshBudgetState(b, now); err == nil {
		out.SpendUSD, out.Estimated = state.SpendUSD, state.Estimated
	}
	return out
}

func budgetCapEnv(b RelayBudget) string {
	if b.MonthlyCapUSD <= 0 {
		return ""
	}
	return strconv.FormatFloat(b.MonthlyCapUSD, 'f', -1, 64)
}
