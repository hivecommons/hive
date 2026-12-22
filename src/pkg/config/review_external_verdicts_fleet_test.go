package config

import (
	"math"
	"strings"
	"testing"
)

// fleetTestRunners is the reviewer fleet the grant in these tests permits.
const fleetTestRunners = 4

func fleetTestConfig(maxRunners int) *Config {
	c := &Config{}
	c.Hub.ClankerAgentRoles = []string{ExternalVerdictRoleReviewer}
	c.Hub.ClankerAgentGrants = []ClankerAgentGrant{{Login: "Farm", Role: ExternalVerdictRoleReviewer, MaxRunners: maxRunners}}
	return c
}

// An unconfigured block keeps the documented review rates and stays zero, so
// a hive that never set them serialises exactly as it loaded.
func TestExternalVerdictsReviewRatesDefault(t *testing.T) {
	var cfg ExternalVerdictsConfig
	if got := cfg.EffectiveReviewsPerRunnerPerHour(); got != DefaultExternalVerdictReviewsPerRunnerPerHour {
		t.Fatalf("default reviews per runner = %d, want %d", got, DefaultExternalVerdictReviewsPerRunnerPerHour)
	}
	if got := cfg.EffectivePRReviewsPerHour(); got != DefaultExternalVerdictPRReviewsPerHour {
		t.Fatalf("default PR reviews = %d, want %d", got, DefaultExternalVerdictPRReviewsPerHour)
	}
	if !cfg.IsZero() {
		t.Fatal("an unset block must stay zero")
	}
	if (ExternalVerdictsConfig{ReviewsPerRunnerPerHour: intPtr(2)}).IsZero() {
		t.Fatal("a block with reviews_per_runner_per_hour set is not zero, so it must serialise")
	}
	if (ExternalVerdictsConfig{PRReviewsPerHour: intPtr(2)}).IsZero() {
		t.Fatal("a block with pr_reviews_per_hour set is not zero, so it must serialise")
	}
	set := ExternalVerdictsConfig{ReviewsPerRunnerPerHour: intPtr(2), PRReviewsPerHour: intPtr(4)}
	if got := set.EffectiveReviewsPerRunnerPerHour(); got != 2 {
		t.Fatalf("configured reviews per runner = %d, want 2", got)
	}
	if got := set.EffectivePRReviewsPerHour(); got != 4 {
		t.Fatalf("configured PR reviews = %d, want 4", got)
	}
}

// The reviewer limit scales with the granted fleet and never drops below the
// base, so a login granted N runners has room for N runners' worth of full
// reviews while an ungranted login is held to exactly the base.
func TestExternalVerdictsReviewerLimitScalesWithGrantedFleet(t *testing.T) {
	var cfg ExternalVerdictsConfig
	perspectives := DefaultReviewPerspectiveCount
	want := fleetTestRunners * perspectives * DefaultExternalVerdictReviewsPerRunnerPerHour
	if got := cfg.ReviewerLimitPerHourForFleet(fleetTestRunners, perspectives); got != want {
		t.Fatalf("limit for %d runners = %d, want %d", fleetTestRunners, got, want)
	}
	if want < fleetTestRunners*perspectives {
		t.Fatalf("limit %d cannot hold %d full %d-perspective reviews", want, fleetTestRunners, perspectives)
	}
	for _, runners := range []int{0, -1} {
		if got := cfg.ReviewerLimitPerHourForFleet(runners, perspectives); got != DefaultExternalVerdictReviewerLimitPerHour {
			t.Fatalf("limit for %d runners = %d, want the base %d", runners, got, DefaultExternalVerdictReviewerLimitPerHour)
		}
	}
	if got := cfg.ReviewerLimitPerHourForFleet(fleetTestRunners, 0); got != DefaultExternalVerdictReviewerLimitPerHour {
		t.Fatalf("limit with no perspective count = %d, want the base", got)
	}
	// One runner at the default rate is exactly the historic per-login limit.
	if got := cfg.ReviewerLimitPerHourForFleet(1, perspectives); got != DefaultExternalVerdictReviewerLimitPerHour {
		t.Fatalf("limit for one runner = %d, want %d", got, DefaultExternalVerdictReviewerLimitPerHour)
	}
	// A fleet budget smaller than the base leaves the base: the grant can only
	// raise a login's limit.
	slow := ExternalVerdictsConfig{ReviewerLimitPerHour: intPtr(240), ReviewsPerRunnerPerHour: intPtr(1)}
	if got := slow.ReviewerLimitPerHourForFleet(2, perspectives); got != 240 {
		t.Fatalf("limit under a raised base = %d, want the base 240", got)
	}
	// A max_runners so large the product would overflow keeps the base rather
	// than wrapping into an arbitrary limit, and the largest fleet that still
	// fits is honoured exactly.
	perRunner := perspectives * DefaultExternalVerdictReviewsPerRunnerPerHour
	if got := cfg.ReviewerLimitPerHourForFleet(math.MaxInt/perRunner+1, perspectives); got != DefaultExternalVerdictReviewerLimitPerHour {
		t.Fatalf("limit for an overflowing fleet = %d, want the base %d", got, DefaultExternalVerdictReviewerLimitPerHour)
	}
	if got := cfg.ReviewerLimitPerHourForFleet(math.MaxInt/perRunner, perspectives); got != (math.MaxInt/perRunner)*perRunner {
		t.Fatalf("limit for the largest fleet that fits = %d, want %d", got, (math.MaxInt/perRunner)*perRunner)
	}
	// A rate that skipped validation and is not positive sizes nothing.
	unvalidated := ExternalVerdictsConfig{ReviewsPerRunnerPerHour: intPtr(-1)}
	if got := unvalidated.ReviewerLimitPerHourForFleet(fleetTestRunners, perspectives); got != DefaultExternalVerdictReviewerLimitPerHour {
		t.Fatalf("limit under a negative rate = %d, want the base", got)
	}
	// The rate is the configured one, not the default.
	fast := ExternalVerdictsConfig{ReviewsPerRunnerPerHour: intPtr(10)}
	if got := fast.ReviewerLimitPerHourForFleet(fleetTestRunners, perspectives); got != fleetTestRunners*perspectives*10 {
		t.Fatalf("limit at 10 reviews per runner = %d, want %d", got, fleetTestRunners*perspectives*10)
	}
}

// The per-PR limit always fits one full perspective set plus the configured
// re-reviews, whatever the perspective count, and never drops below the base.
func TestExternalVerdictsPRLimitFitsFullPerspectiveSets(t *testing.T) {
	var cfg ExternalVerdictsConfig
	if got := cfg.PRLimitPerHourForPerspectives(DefaultReviewPerspectiveCount); got != DefaultReviewPerspectiveCount*DefaultExternalVerdictPRReviewsPerHour {
		t.Fatalf("PR limit for the built-in set = %d, want %d", got, DefaultReviewPerspectiveCount*DefaultExternalVerdictPRReviewsPerHour)
	}
	const manyPerspectives = 12
	if got := cfg.PRLimitPerHourForPerspectives(manyPerspectives); got < manyPerspectives {
		t.Fatalf("PR limit %d cannot hold one full set of %d perspectives", got, manyPerspectives)
	}
	// A small set scales below the base, so the base stays.
	if got := cfg.PRLimitPerHourForPerspectives(2); got != DefaultExternalVerdictPRLimitPerHour {
		t.Fatalf("PR limit for two perspectives = %d, want the base %d", got, DefaultExternalVerdictPRLimitPerHour)
	}
	if got := cfg.PRLimitPerHourForPerspectives(0); got != DefaultExternalVerdictPRLimitPerHour {
		t.Fatalf("PR limit with no perspective count = %d, want the base", got)
	}
	raised := ExternalVerdictsConfig{PRLimitPerHour: intPtr(60)}
	if got := raised.PRLimitPerHourForPerspectives(DefaultReviewPerspectiveCount); got != 60 {
		t.Fatalf("PR limit under a raised base = %d, want 60", got)
	}
	one := ExternalVerdictsConfig{PRReviewsPerHour: intPtr(7)}
	if got := one.PRLimitPerHourForPerspectives(DefaultReviewPerspectiveCount); got != DefaultReviewPerspectiveCount*7 {
		t.Fatalf("PR limit at 7 reviews = %d, want %d", got, DefaultReviewPerspectiveCount*7)
	}
}

// The fleet size comes only from an operator-written reviewer grant with a
// runner cap, on a hive that lets a Clanker run the reviewer role. Everything
// else is zero runners, which is the base limit.
func TestExternalVerdictGrantedRunners(t *testing.T) {
	var nilConfig *Config
	if got := nilConfig.ExternalVerdictGrantedRunners("farm"); got != 0 {
		t.Fatalf("nil config granted %d runners, want 0", got)
	}
	capped := fleetTestConfig(fleetTestRunners)
	if got := capped.ExternalVerdictGrantedRunners("farm"); got != fleetTestRunners {
		t.Fatalf("granted runners = %d, want %d (login match is case-insensitive)", got, fleetTestRunners)
	}
	if got := capped.ExternalVerdictGrantedRunners("someone-else"); got != 0 {
		t.Fatalf("ungranted login was granted %d runners, want 0", got)
	}
	if got := fleetTestConfig(0).ExternalVerdictGrantedRunners("farm"); got != 0 {
		t.Fatalf("a grant with no cap answered %d runners, want 0: no cap names no fleet size", got)
	}
	roleOff := fleetTestConfig(fleetTestRunners)
	roleOff.Hub.ClankerAgentRoles = nil
	if got := roleOff.ExternalVerdictGrantedRunners("farm"); got != 0 {
		t.Fatalf("granted %d runners although hub.clanker_agent_roles does not permit reviewer, want 0", got)
	}
	otherRole := fleetTestConfig(fleetTestRunners)
	otherRole.Hub.ClankerAgentRoles = []string{"scanner", ExternalVerdictRoleReviewer}
	otherRole.Hub.ClankerAgentGrants = []ClankerAgentGrant{{Login: "farm", Role: "scanner", MaxRunners: fleetTestRunners}}
	if got := otherRole.ExternalVerdictGrantedRunners("farm"); got != 0 {
		t.Fatalf("a scanner grant sized the reviewer budget to %d runners, want 0", got)
	}
}

// The config-level limits are what the verdict route installs: fleet-scaled
// for the granted login, the base for everyone else, and the defaults for a
// hive with no config at all.
func TestConfigExternalVerdictLimitsPerLogin(t *testing.T) {
	c := fleetTestConfig(fleetTestRunners)
	want := fleetTestRunners * DefaultReviewPerspectiveCount * DefaultExternalVerdictReviewsPerRunnerPerHour
	if got := c.ExternalVerdictReviewerLimitPerHour("farm"); got != want {
		t.Fatalf("granted login limit = %d, want %d", got, want)
	}
	if got := c.ExternalVerdictReviewerLimitPerHour("someone-else"); got != DefaultExternalVerdictReviewerLimitPerHour {
		t.Fatalf("ungranted login limit = %d, want the base %d", got, DefaultExternalVerdictReviewerLimitPerHour)
	}
	if got := c.ExternalVerdictPRLimitPerHour(); got != DefaultReviewPerspectiveCount*DefaultExternalVerdictPRReviewsPerHour {
		t.Fatalf("PR limit = %d, want %d", got, DefaultReviewPerspectiveCount*DefaultExternalVerdictPRReviewsPerHour)
	}
	// The perspective count is the hive's own, not the built-in five.
	c.Review.Perspectives = []string{"correctness", "security"}
	if got := c.ExternalVerdictReviewerLimitPerHour("farm"); got != fleetTestRunners*2*DefaultExternalVerdictReviewsPerRunnerPerHour {
		t.Fatalf("granted login limit with two perspectives = %d, want %d", got, fleetTestRunners*2*DefaultExternalVerdictReviewsPerRunnerPerHour)
	}
	var nilConfig *Config
	if got := nilConfig.ExternalVerdictReviewerLimitPerHour("farm"); got != DefaultExternalVerdictReviewerLimitPerHour {
		t.Fatalf("nil config reviewer limit = %d, want the default", got)
	}
	if got := nilConfig.ExternalVerdictPRLimitPerHour(); got != DefaultExternalVerdictPRLimitPerHour {
		t.Fatalf("nil config PR limit = %d, want the default", got)
	}
}

// A review rate outside 1..MaxExternalVerdictReviewsPerHour is refused by
// field name; the bounds themselves are accepted.
func TestExternalVerdictsReviewRatesValidated(t *testing.T) {
	for _, ok := range []int{1, MaxExternalVerdictReviewsPerHour} {
		cfg := ExternalVerdictsConfig{ReviewsPerRunnerPerHour: intPtr(ok), PRReviewsPerHour: intPtr(ok)}
		if err := cfg.ValidateLimits(DefaultReviewPerspectiveCount); err != nil {
			t.Fatalf("rate %d refused: %v", ok, err)
		}
	}
	cases := []struct {
		name      string
		cfg       ExternalVerdictsConfig
		wantField string
		wantText  string
	}{
		{name: "runner zero", cfg: ExternalVerdictsConfig{ReviewsPerRunnerPerHour: intPtr(0)}, wantField: "reviews_per_runner_per_hour", wantText: "positive whole number"},
		{name: "runner negative", cfg: ExternalVerdictsConfig{ReviewsPerRunnerPerHour: intPtr(-1)}, wantField: "reviews_per_runner_per_hour", wantText: "positive whole number"},
		{name: "runner above max", cfg: ExternalVerdictsConfig{ReviewsPerRunnerPerHour: intPtr(MaxExternalVerdictReviewsPerHour + 1)}, wantField: "reviews_per_runner_per_hour", wantText: "above the maximum"},
		{name: "pr zero", cfg: ExternalVerdictsConfig{PRReviewsPerHour: intPtr(0)}, wantField: "pr_reviews_per_hour", wantText: "positive whole number"},
		{name: "pr negative", cfg: ExternalVerdictsConfig{PRReviewsPerHour: intPtr(-4)}, wantField: "pr_reviews_per_hour", wantText: "positive whole number"},
		{name: "pr above max", cfg: ExternalVerdictsConfig{PRReviewsPerHour: intPtr(MaxExternalVerdictReviewsPerHour + 1)}, wantField: "pr_reviews_per_hour", wantText: "above the maximum"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.ValidateLimits(DefaultReviewPerspectiveCount)
			if err == nil {
				t.Fatal("ValidateLimits accepted an invalid review rate")
			}
			if !strings.Contains(err.Error(), "review.external_verdicts."+tc.wantField) || !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("error %q does not name %s with %q", err, tc.wantField, tc.wantText)
			}
		})
	}
}
