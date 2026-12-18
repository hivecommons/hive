package hivectl

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestRelayBudgetValidate(t *testing.T) {
	tests := []struct {
		name    string
		budget  RelayBudget
		wantErr string
	}{
		{"none", RelayBudget{}, ""},
		{"local", RelayBudget{Kind: BudgetKindLocal}, ""},
		{"pay per use with cap", RelayBudget{Kind: BudgetKindPayPerUse, MonthlyCapUSD: 40}, ""},
		{"unknown kind", RelayBudget{Kind: "free"}, "must be one of"},
		{"negative cap", RelayBudget{Kind: BudgetKindPayPerUse, MonthlyCapUSD: -1}, "zero or more"},
		{"cap on subscription", RelayBudget{Kind: BudgetKindSubscription, MonthlyCapUSD: 5}, "needs budget kind pay_per_use"},
		{"cap on local", RelayBudget{Kind: BudgetKindLocal, MonthlyCapUSD: 5}, "needs budget kind pay_per_use"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.budget.Validate()
			if (err == nil) != (tc.wantErr == "") || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("Validate() = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

// The budget block round-trips through profiles.yml with keys this hivectl
// does not know kept, at both the relay and the budget level.
func TestRelayBudgetRoundTripKeepsUnknownKeys(t *testing.T) {
	store := NewProfileStore(t.TempDir())
	yml := `version: 1
active: acme
profiles:
  - name: acme
    hub: wss://acme.example/contribute
    contributor_id: id
    registration_token: tok
    backend: claude
    model: m
    relays:
      - name: acme-pay
        backend: claude
        model: m
        future_relay_key: keep-me
        budget:
          kind: pay_per_use
          monthly_cap_usd: 40
          future_budget_key: keep-me-too
`
	if err := os.WriteFile(store.Path(), []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	set, _, err := store.LoadOrMigrate()
	if err != nil {
		t.Fatal(err)
	}
	_, relay := set.FindRelay("acme-pay")
	if relay == nil || relay.Budget.Kind != BudgetKindPayPerUse || relay.Budget.MonthlyCapUSD != 40 {
		t.Fatalf("relay budget = %+v", relay)
	}
	next := *relay
	next.Budget.MonthlyCapUSD = 50
	if _, err := set.UpdateRelay("acme-pay", next); err != nil {
		t.Fatal(err)
	}
	if err := store.Commit(set); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(store.Path())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"future_relay_key: keep-me", "future_budget_key: keep-me-too", "monthly_cap_usd: 50"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("profiles.yml lost %q:\n%s", want, data)
		}
	}
}

func TestProjectProfileBudgetEnv(t *testing.T) {
	base := NewProfileStore(t.TempDir())
	set := relayFixture()
	if err := set.AddRelay("acme", Relay{Name: "acme-pay", Backend: "claude", Model: "m",
		Budget: RelayBudget{Kind: BudgetKindPayPerUse, MonthlyCapUSD: 12.5}}); err != nil {
		t.Fatal(err)
	}
	if err := set.AddRelay("acme", Relay{Name: "acme-sub", Backend: "claude", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	if err := base.Commit(set); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][2]string{"acme-pay": {"pay_per_use", "12.5"}, "acme-sub": {"", ""}} {
		dir, err := base.ProjectProfile(name)
		if err != nil {
			t.Fatal(err)
		}
		env, err := readEnvFile(NewProfileStore(dir).EnvPath())
		if err != nil {
			t.Fatal(err)
		}
		if got := [2]string{env.value(envBudgetKind), env.value(envBudgetMonthlyCap)}; got != want {
			t.Fatalf("%s budget env = %v, want %v", name, got, want)
		}
	}
}

func TestBudgetSpendAndHold(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.Local)
	usd := func(v float64) *float64 { return &v }
	row := func(ts time.Time, cost *float64, status string) RelayAuditRecord {
		return RelayAuditRecord{Event: auditTerminalRow, TS: ts, CostUSD: cost, CostStatus: status}
	}
	records := []RelayAuditRecord{
		row(now.AddDate(0, 0, -1), usd(10), CostStatusPriced),
		row(now.AddDate(0, 0, -2), usd(5.5), CostStatusEstimated),
		row(now.AddDate(0, -1, 0), usd(100), CostStatusPriced),
		{Event: "assigned", TS: now, CostUSD: usd(99)},
	}
	spend, estimated := BudgetSpend(records, now)
	if spend != 15.5 || !estimated {
		t.Fatalf("spend = %v estimated = %v, want 15.5 true", spend, estimated)
	}
	for _, tc := range []struct {
		cap  float64
		want bool
	}{{0, false}, {15.51, false}, {15.5, true}, {10, true}} {
		if got := BudgetHeld(RelayBudget{Kind: BudgetKindPayPerUse, MonthlyCapUSD: tc.cap}, spend); got != tc.want {
			t.Fatalf("BudgetHeld(cap %v) = %v, want %v", tc.cap, got, tc.want)
		}
	}
}
