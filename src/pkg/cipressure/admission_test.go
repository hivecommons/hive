package cipressure

import (
	"reflect"
	"testing"
	"time"
)

func TestClosenessTier(t *testing.T) {
	cases := []struct {
		name string
		c    Closeness
		want Tier
	}{
		{"approved one red", Closeness{Approved: true, RedChecks: 1}, TierApprovedOneRed},
		{"approved two red", Closeness{Approved: true, RedChecks: 2}, TierRest},
		{"approved green not queued", Closeness{Approved: true}, TierRest},
		{"queue front", Closeness{QueueFront: true}, TierQueueFront},
		{"fix main", Closeness{FixMain: true}, TierFixMain},
		{"carried approved one red", Closeness{Approved: true, RedChecks: 1, Carried: true}, TierRest},
		{"zero", Closeness{}, TierRest},
	}
	for _, tc := range cases {
		if got := tc.c.Tier(); got != tc.want {
			t.Errorf("%s: tier %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestEffectiveAgeBoost(t *testing.T) {
	boost := 10 * time.Minute
	rest := Closeness{}
	for _, tc := range []struct {
		waited time.Duration
		want   Tier
	}{
		{0, TierRest},
		{9 * time.Minute, TierRest},
		{10 * time.Minute, TierFixMain},
		{20 * time.Minute, TierQueueFront},
		{30 * time.Minute, TierApprovedOneRed},
		{5 * time.Hour, TierApprovedOneRed},
	} {
		if got := Effective(rest, tc.waited, boost); got != tc.want {
			t.Errorf("waited %v: effective %v, want %v", tc.waited, got, tc.want)
		}
	}
	if Admitted(rest, 9*time.Minute, boost) || !Admitted(rest, 10*time.Minute, boost) {
		t.Fatal("rest work must be parked until one boost has elapsed, then admitted")
	}
	if got := Effective(rest, DefaultAgeBoost, 0); got != TierFixMain {
		t.Fatalf("boost 0 must mean DefaultAgeBoost, got %v", got)
	}
}

func TestOrderByClosenessWithAgeBoost(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	boost := time.Hour
	cands := []Candidate{
		{Key: "rest-new", Since: now.Add(-time.Minute)},
		{Key: "fixmain", Closeness: Closeness{FixMain: true}, Since: now.Add(-time.Minute)},
		{Key: "front", Closeness: Closeness{QueueFront: true}, Since: now.Add(-time.Minute)},
		{Key: "approved", Closeness: Closeness{Approved: true, RedChecks: 1}, Since: now},
		// Waited two boosts: rest -> queue-front, older than "front".
		{Key: "rest-old", Since: now.Add(-2 * time.Hour)},
		{Key: "carried", Closeness: Closeness{Approved: true, RedChecks: 1, Carried: true}, Since: now},
	}
	admitted, parked := Order(cands, now, boost)
	keys := func(cs []Candidate) []string {
		var out []string
		for _, c := range cs {
			out = append(out, c.Key)
		}
		return out
	}
	if want := []string{"approved", "rest-old", "front", "fixmain"}; !reflect.DeepEqual(keys(admitted), want) {
		t.Fatalf("admitted %v, want %v", keys(admitted), want)
	}
	if want := []string{"rest-new", "carried"}; !reflect.DeepEqual(keys(parked), want) {
		t.Fatalf("parked %v, want %v", keys(parked), want)
	}
}

func TestGateSaturated(t *testing.T) {
	g := &Gate{}
	if g.Saturated("o/r") || g.Saturated("") {
		t.Fatal("zero gate must enforce nothing")
	}
	g.SetLevel("O/R", LevelSaturated, false)
	if g.Saturated("o/r") {
		t.Fatal("observe mode must not gate")
	}
	g.SetLevel("O/R", LevelSaturated, true)
	if !g.Saturated("o/r") || !g.Saturated("r") || !g.Saturated("") || g.Saturated("o/other") {
		t.Fatal("enforced saturated repo must gate by full name, bare name and the empty repo")
	}
	g.SetLevel("o/r", LevelBusy, true)
	if g.Saturated("o/r") || g.Saturated("") {
		t.Fatal("busy must not gate admission")
	}
	if g.AgeBoost() != DefaultAgeBoost {
		t.Fatal("unset boost must read as the default")
	}
	g.SetAgeBoost(time.Minute)
	if g.AgeBoost() != time.Minute {
		t.Fatal("SetAgeBoost not applied")
	}
}

func TestTierString(t *testing.T) {
	cases := map[Tier]string{
		TierApprovedOneRed: "approved-one-red",
		TierQueueFront:     "queue-front",
		TierFixMain:        "fix-main",
		TierRest:           "rest",
	}
	for tier, want := range cases {
		if got := tier.String(); got != want {
			t.Errorf("Tier(%d).String() = %q, want %q", int(tier), got, want)
		}
	}
}

func TestOrderTieBreaksOnKey(t *testing.T) {
	now := time.Now()
	since := now.Add(-time.Minute)
	cands := []Candidate{
		{Key: "b", Closeness: Closeness{FixMain: true}, Since: since},
		{Key: "a", Closeness: Closeness{FixMain: true}, Since: since},
	}
	admitted, parked := Order(cands, now, 0)
	if len(parked) != 0 || len(admitted) != 2 || admitted[0].Key != "a" || admitted[1].Key != "b" {
		t.Fatalf("Order = admitted %+v parked %+v, want a then b admitted", admitted, parked)
	}
}

func TestGateSetLevelIgnoresBlankRepo(t *testing.T) {
	var g Gate
	g.SetLevel("  ", LevelSaturated, true)
	if g.Saturated("") {
		t.Fatal("blank repo SetLevel must not record a level")
	}
}

// SetLevels is the per-cycle form: enforce replaces the whole set, and
// observe or off clears it.
func TestGateSetLevelsReplacesAndClears(t *testing.T) {
	var g Gate
	g.SetLevels(map[string]string{"Acme/Widget": LevelSaturated, "acme/api": LevelBusy}, true)
	if !g.Saturated("widget") || !g.Saturated("acme/widget") {
		t.Fatal("enforce must gate a saturated repo under either spelling")
	}
	// acme/api is busy: a busy level gates nothing.
	if g.Saturated("api") {
		t.Fatal("a busy level must not gate")
	}
	g.SetLevels(map[string]string{"acme/widget": LevelNormal}, true)
	if g.Saturated("widget") {
		t.Fatal("a repo absent from the new set must stop gating")
	}
	g.SetLevels(map[string]string{"acme/widget": LevelSaturated}, false)
	if g.Saturated("widget") {
		t.Fatal("observe must clear every enforced level")
	}
	g.SetLevels(map[string]string{"acme/widget": LevelSaturated}, true)
	g.SetLevels(nil, false)
	if g.Saturated("") {
		t.Fatal("off must clear every enforced level")
	}
}

func TestBookReplaceGetAndForBranch(t *testing.T) {
	var b Book
	b.Replace([]Entry{
		{Repo: "Acme/Widget", Number: 7, Branch: "fix/one", Closeness: Closeness{Approved: true, RedChecks: 1}},
		{Repo: "acme/api", Number: 3, Branch: "fix/two", Closeness: Closeness{FixMain: true}},
		{Repo: "acme/widget", Number: 0, Branch: "bad", Closeness: Closeness{QueueFront: true}},
		{Repo: "", Number: 9, Closeness: Closeness{QueueFront: true}},
	})
	if got := b.Get("acme/widget", 7); got != (Closeness{Approved: true, RedChecks: 1}) {
		t.Fatalf("Get owner/name = %+v", got)
	}
	if got := b.Get("widget", 7); got != (Closeness{Approved: true, RedChecks: 1}) {
		t.Fatalf("Get bare = %+v", got)
	}
	if got := b.ForBranch("acme/widget", "fix/one"); got != (Closeness{Approved: true, RedChecks: 1}) {
		t.Fatalf("ForBranch = %+v", got)
	}
	if got := b.ForBranch("widget", "fix/one"); got != (Closeness{Approved: true, RedChecks: 1}) {
		t.Fatalf("ForBranch bare = %+v", got)
	}
	if got := b.Get("acme/widget", 3); got != (Closeness{}) {
		t.Fatalf("a record under another repo must not match: %+v", got)
	}
	if got := b.Get("acme/widget", 0); got != (Closeness{}) {
		t.Fatalf("a PR with no number must not be published: %+v", got)
	}
	if got := b.ForBranch("acme/widget", ""); got != (Closeness{}) {
		t.Fatalf("blank branch must read as the rest tier: %+v", got)
	}
	// A replaced snapshot drops the records it no longer carries.
	b.Replace([]Entry{{Repo: "acme/api", Number: 3, Branch: "fix/two", Closeness: Closeness{FixMain: true}}})
	if got := b.Get("acme/widget", 7); got != (Closeness{}) {
		t.Fatalf("Replace must drop stale records: %+v", got)
	}
	if got := b.ForBranch("acme/api", "fix/two"); got != (Closeness{FixMain: true}) {
		t.Fatalf("Replace must keep the new snapshot: %+v", got)
	}
}

func TestBookZeroValueRemembersNothing(t *testing.T) {
	var b Book
	if b.Get("acme/widget", 1) != (Closeness{}) || b.ForBranch("acme/widget", "main") != (Closeness{}) {
		t.Fatal("the zero Book must read as the rest tier")
	}
}
