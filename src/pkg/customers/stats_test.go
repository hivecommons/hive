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

// TestStatsTotalTagPartition pins the relationship between the aggregate's
// Total and its ByTag distribution, which is what makes the Customers widget's
// "total 32, tags 15+10+4 = 29" read as intended rather than as a lost count.
//
// Total is every profile the store holds. ByTag counts only tags whose state
// is on, so a person with no tag on (never tagged, or every tag off) adds to
// Total but to no ByTag bucket. The two therefore partition the store:
// people with at least one tag on, plus people with none, is every profile.
// A zero-count tag is absent from the map rather than present as 0, which is
// why a widget can show fewer tag keys than the four default tags the owner
// page offers.
func TestStatsTotalTagPartition(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "customers"), nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	add := func(name, login string) Person {
		t.Helper()
		p, err := store.Add(name, []Identity{{Kind: KindGitHub, Value: login}}, "owner")
		if err != nil {
			t.Fatalf("Add %s: %v", name, err)
		}
		return p
	}
	tagged := add("Tagged Contributor", "tagged-contributor")
	if _, err := store.SetTag(tagged.ID, TagContributor, true, "owner"); err != nil {
		t.Fatalf("SetTag contributor: %v", err)
	}
	// A profile may carry more than one on tag, so sum(ByTag) counts tag
	// incidences, not people: it is why 32 minus 29 need not be the number of
	// untagged profiles on a real hive.
	if _, err := store.SetTag(tagged.ID, TagMaintainer, true, "owner"); err != nil {
		t.Fatalf("SetTag maintainer: %v", err)
	}
	taggedEndUser := add("Tagged End User", "tagged-end-user")
	if _, err := store.SetTag(taggedEndUser.ID, TagEndUser, true, "owner"); err != nil {
		t.Fatalf("SetTag end-user: %v", err)
	}
	add("Never Tagged", "never-tagged")
	toggledOff := add("Tag Toggled Off", "tag-toggled-off")
	if _, err := store.SetTag(toggledOff.ID, TagStakeholder, true, "owner"); err != nil {
		t.Fatalf("SetTag on: %v", err)
	}
	if _, err := store.SetTag(toggledOff.ID, TagStakeholder, false, "owner"); err != nil {
		t.Fatalf("SetTag off: %v", err)
	}

	svc := NewService(store, nil, nil)
	stats := svc.Stats()
	people := store.People()

	// Total is the whole store, with no identity, origin, bot or state filter.
	if stats.Total != len(people) {
		t.Fatalf("Total = %d, want every stored profile = %d", stats.Total, len(people))
	}
	if stats.Total != 4 {
		t.Fatalf("Total = %d, want 4", stats.Total)
	}

	// ByTag counts exactly the on-state tags, and a zero-count tag has no key.
	wantByTag := map[string]int{TagContributor: 1, TagMaintainer: 1, TagEndUser: 1}
	if len(stats.ByTag) != len(wantByTag) {
		t.Fatalf("ByTag = %v, want only the non-empty buckets %v", stats.ByTag, wantByTag)
	}
	for name, want := range wantByTag {
		if got := stats.ByTag[name]; got != want {
			t.Fatalf("ByTag[%s] = %d, want %d", name, got, want)
		}
	}
	for name, n := range stats.ByTag {
		if n == 0 {
			t.Fatalf("ByTag carries a zero-count bucket %q; absent is the contract", name)
		}
	}

	// Every profile is either tagged or untagged, and the two add up.
	taggedPeople := 0
	for _, p := range people {
		for _, tg := range p.Tags {
			if tg.State == TagOn {
				taggedPeople++
				break
			}
		}
	}
	sumByTag := 0
	for _, n := range stats.ByTag {
		sumByTag += n
	}
	if sumByTag != 3 {
		t.Fatalf("sum(ByTag) = %d, want 3 tag incidences", sumByTag)
	}
	if sumByTag < taggedPeople {
		t.Fatalf("sum(ByTag) = %d < %d people with a tag on", sumByTag, taggedPeople)
	}
	// The untagged count comes from people, not from Total minus sum(ByTag):
	// one profile above carries two on tags, so 4-3 is not the untagged count.
	untagged := stats.Total - taggedPeople
	if untagged != 2 {
		t.Fatalf("untagged = %d, want 2 (never tagged and toggled off)", untagged)
	}
	if taggedPeople+untagged != stats.Total {
		t.Fatalf("tagged %d + untagged %d != Total %d", taggedPeople, untagged, stats.Total)
	}
	if stats.Total-sumByTag != 1 {
		t.Fatalf("Total - sum(ByTag) = %d, want 1 tag incidence gap", stats.Total-sumByTag)
	}

	// Satisfaction partitions too: every profile sits at a level, unknown by
	// default, so this distribution always sums to Total.
	sumLevels := 0
	for _, n := range stats.Satisfaction {
		sumLevels += n
	}
	if sumLevels != stats.Total {
		t.Fatalf("sum(Satisfaction) = %d, want Total %d", sumLevels, stats.Total)
	}
	if stats.Satisfaction[string(LevelUnknown)] != stats.Total {
		t.Fatalf("Satisfaction = %v, want every profile unknown by default", stats.Satisfaction)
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
