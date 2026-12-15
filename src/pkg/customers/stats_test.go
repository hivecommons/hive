package customers

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Stats is the aggregate-only view the Customers widget renders. This test
// pins the invariant the data-sharing rule draws: the aggregate carries counts
// and distributions only, so no customer name, identity value, email or domain
// can appear in it, however the store is seeded.
func TestStatsCarriesNoCustomerIdentifier(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "customers"), nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	// Deliberately distinctive values: if any leaked into the aggregate, the
	// substring search below would find them.
	sentinels := []string{"Acme Rocket Corp", "ada@acmerocket.example", "github.com/acmerocket", "secret@domain.example"}
	if _, err := store.Add("Acme Rocket Corp", []Identity{
		{Kind: KindEmail, Value: "ada@acmerocket.example"},
		{Kind: KindGitHub, Value: "github.com/acmerocket"},
		{Kind: KindGitEmail, Value: "secret@domain.example"},
	}, "owner"); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := store.Add("Grace Hopper", []Identity{
		{Kind: KindEmail, Value: "grace@navy.example"},
	}, "owner"); err != nil {
		t.Fatalf("Add: %v", err)
	}

	svc := NewService(store, nil, nil)
	stats := svc.Stats()

	if stats.Total != 2 {
		t.Fatalf("Total = %d, want 2", stats.Total)
	}
	if stats.ByTag == nil || stats.Satisfaction == nil || stats.NewPerDay == nil {
		t.Fatalf("aggregate maps must be non-nil: %+v", stats)
	}

	raw, err := json.Marshal(stats)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	body := strings.ToLower(string(raw))
	for _, s := range sentinels {
		if strings.Contains(body, strings.ToLower(s)) {
			t.Errorf("aggregate leaked identifier %q: %s", s, body)
		}
	}
	// Structural guard: none of the JSON keys may name an identifying field.
	for _, forbidden := range []string{`"name"`, `"email"`, `"domain"`, `"identity"`, `"login"`, `"repo"`, `"github"`} {
		if strings.Contains(body, forbidden) {
			t.Errorf("aggregate carries forbidden key %s: %s", forbidden, body)
		}
	}
}

// statsAt keeps the windowed counts deterministic for the widget and leans on
// Person.CreatedAt; this pins the 7/30-day buckets and the 14-day sparkline.
func TestStatsWindowsWithFixedClock(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	store, err := Open(filepath.Join(t.TempDir(), "customers"), func() time.Time { return now })
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := store.Add("Fresh", []Identity{{Kind: KindGitHub, Value: "fresh"}}, "owner"); err != nil {
		t.Fatalf("Add fresh: %v", err)
	}

	svc := NewService(store, nil, nil)
	stats := svc.statsAt(now)

	if stats.Total != 1 {
		t.Fatalf("Total = %d", stats.Total)
	}
	if stats.New7d != 1 || stats.New30d != 1 {
		t.Fatalf("a just-created profile should be in both windows: %+v", stats)
	}
	if got := len(stats.NewPerDay); got != statsSparklineDays {
		t.Fatalf("sparkline length = %d, want %d", got, statsSparklineDays)
	}
	if stats.NewPerDay[len(stats.NewPerDay)-1] != 1 {
		t.Fatalf("today's bucket should hold the new profile: %v", stats.NewPerDay)
	}
}
