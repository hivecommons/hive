package config

import (
	"strings"
	"testing"
)

func TestExternalVerdictsAllowedFailsClosed(t *testing.T) {
	granted := ExternalVerdictsConfig{
		Enabled: true,
		Grants:  []ExternalVerdictGrant{{Login: "alice", Role: ExternalVerdictRoleReviewer, Repos: []string{"o/r"}}},
	}
	if ok, reason := granted.Allowed("ALICE", "O/R", nil); !ok {
		t.Fatalf("granted login and repo refused: %s", reason)
	}
	if ok, reason := granted.Allowed("bob", "o/r", nil); ok || !strings.Contains(reason, "no external review verdict grant") {
		t.Fatalf("ungranted login = %t %q, want refused with the missing grant", ok, reason)
	}
	if ok, reason := granted.Allowed("alice", "other/repo", nil); ok || !strings.Contains(reason, "does not name repository") {
		t.Fatalf("out-of-grant repo = %t %q, want refused with the repo", ok, reason)
	}
	if ok, reason := granted.Allowed("", "o/r", nil); ok || reason == "" {
		t.Fatalf("empty login = %t %q, want refused with a reason", ok, reason)
	}
	if ok, reason := granted.Allowed("alice", "", nil); ok || reason == "" {
		t.Fatalf("empty repo = %t %q, want refused with a reason", ok, reason)
	}

	disabled := ExternalVerdictsConfig{
		Grants: []ExternalVerdictGrant{{Login: "alice", Role: ExternalVerdictRoleReviewer, Repos: []string{"o/r"}}},
	}
	if ok, reason := disabled.Allowed("alice", "o/r", nil); ok || !strings.Contains(reason, "disabled") {
		t.Fatalf("disabled config = %t %q, want refused", ok, reason)
	}

	wrongRole := ExternalVerdictsConfig{
		Enabled: true,
		Grants:  []ExternalVerdictGrant{{Login: "alice", Role: "scanner", Repos: []string{"o/r"}}},
	}
	if ok, reason := wrongRole.Allowed("alice", "o/r", nil); ok || !strings.Contains(reason, "reviewer") {
		t.Fatalf("wrong role = %t %q, want refused naming reviewer", ok, reason)
	}
}

func TestExternalVerdictsValidate(t *testing.T) {
	cases := []struct {
		name    string
		cfg     ExternalVerdictsConfig
		wantErr bool
	}{
		{name: "disabled needs nothing", cfg: ExternalVerdictsConfig{}},
		{name: "enabled with a scoped grant", cfg: ExternalVerdictsConfig{Enabled: true, Grants: []ExternalVerdictGrant{{Login: "alice", Role: "reviewer", Repos: []string{"o/r"}}}}},
		{name: "enabled with no grants", cfg: ExternalVerdictsConfig{Enabled: true}, wantErr: true},
		{name: "empty login", cfg: ExternalVerdictsConfig{Enabled: true, Grants: []ExternalVerdictGrant{{Login: "", Role: "reviewer", Repos: []string{"o/r"}}}}, wantErr: true},
		{name: "wrong role", cfg: ExternalVerdictsConfig{Enabled: true, Grants: []ExternalVerdictGrant{{Login: "alice", Role: "scanner", Repos: []string{"o/r"}}}}, wantErr: true},
		{name: "no repos means every managed repo", cfg: ExternalVerdictsConfig{Enabled: true, Grants: []ExternalVerdictGrant{{Login: "alice", Role: "reviewer"}}}},
		{name: "blank repo entry", cfg: ExternalVerdictsConfig{Enabled: true, Grants: []ExternalVerdictGrant{{Login: "alice", Role: "reviewer", Repos: []string{""}}}}, wantErr: true},
		{name: "bad repo", cfg: ExternalVerdictsConfig{Enabled: true, Grants: []ExternalVerdictGrant{{Login: "alice", Role: "reviewer", Repos: []string{"r"}}}}, wantErr: true},
		{name: "duplicate login and repo", cfg: ExternalVerdictsConfig{Enabled: true, Grants: []ExternalVerdictGrant{
			{Login: "alice", Role: "reviewer", Repos: []string{"o/r"}},
			{Login: "ALICE", Role: "reviewer", Repos: []string{"O/R"}},
		}}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if (err != nil) != tc.wantErr {
				t.Fatalf("Validate() err = %v, wantErr = %t", err, tc.wantErr)
			}
		})
	}
}

// An unconfigured hive keeps the historic limits: the fields are nil, the
// effective values are 30 and 10, and nothing a config file did before this
// knob existed changes.
func TestExternalVerdictsLimitsDefaultUnchanged(t *testing.T) {
	var cfg ExternalVerdictsConfig
	if got := cfg.EffectiveReviewerLimitPerHour(); got != 30 {
		t.Fatalf("default reviewer limit = %d, want 30", got)
	}
	if got := cfg.EffectivePRLimitPerHour(); got != 10 {
		t.Fatalf("default PR limit = %d, want 10", got)
	}
	reviewer, pr := cfg.LimitsPerHour()
	if reviewer != 30 || pr != 10 {
		t.Fatalf("LimitsPerHour() = %d,%d, want 30,10", reviewer, pr)
	}
	for _, perspectives := range []int{0, 1, 5, 12} {
		if err := cfg.ValidateLimits(perspectives); err != nil {
			t.Fatalf("unset limits refused with %d perspectives: %v", perspectives, err)
		}
	}
	if !cfg.IsZero() {
		t.Fatal("a block with no limits and no grants should still be zero")
	}
}

// An operator may raise a limit, and the effective value is what the route
// uses.
func TestExternalVerdictsLimitsAcceptRaisedValues(t *testing.T) {
	cfg := ExternalVerdictsConfig{
		Enabled:              true,
		ReviewerLimitPerHour: intPtr(240),
		PRLimitPerHour:       intPtr(60),
		Grants:               []ExternalVerdictGrant{{Login: "alice", Role: "reviewer", Repos: []string{"o/r"}}},
	}
	if err := cfg.ValidateLimits(5); err != nil {
		t.Fatalf("raised limits refused: %v", err)
	}
	reviewer, pr := cfg.LimitsPerHour()
	if reviewer != 240 || pr != 60 {
		t.Fatalf("LimitsPerHour() = %d,%d, want 240,60", reviewer, pr)
	}
	if cfg.IsZero() {
		t.Fatal("a block with limits set is not zero, so it must serialise")
	}
}

// An invalid value is refused by name, at load and at the dashboard's shared
// validator, rather than silently falling back to the default: a silent
// fallback is indistinguishable from the rate-limit failures the limits exist
// to prevent.
func TestExternalVerdictsLimitsRejectInvalidValues(t *testing.T) {
	cases := []struct {
		name             string
		cfg              ExternalVerdictsConfig
		perspectives     int
		wantField        string
		wantBelowPerspec bool
	}{
		{name: "reviewer zero", cfg: ExternalVerdictsConfig{ReviewerLimitPerHour: intPtr(0)}, perspectives: 5, wantField: "reviewer_limit_per_hour"},
		{name: "reviewer negative", cfg: ExternalVerdictsConfig{ReviewerLimitPerHour: intPtr(-1)}, perspectives: 5, wantField: "reviewer_limit_per_hour"},
		{name: "pr zero", cfg: ExternalVerdictsConfig{PRLimitPerHour: intPtr(0)}, perspectives: 5, wantField: "pr_limit_per_hour"},
		{name: "pr negative", cfg: ExternalVerdictsConfig{PRLimitPerHour: intPtr(-3)}, perspectives: 5, wantField: "pr_limit_per_hour"},
		{name: "reviewer below perspectives", cfg: ExternalVerdictsConfig{ReviewerLimitPerHour: intPtr(3)}, perspectives: 5, wantField: "reviewer_limit_per_hour", wantBelowPerspec: true},
		{name: "pr below perspectives", cfg: ExternalVerdictsConfig{PRLimitPerHour: intPtr(4)}, perspectives: 5, wantField: "pr_limit_per_hour", wantBelowPerspec: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.ValidateLimits(tc.perspectives)
			if err == nil {
				t.Fatal("ValidateLimits accepted an invalid limit")
			}
			if !strings.Contains(err.Error(), "review.external_verdicts."+tc.wantField) {
				t.Fatalf("error does not name the field: %v", err)
			}
			if tc.wantBelowPerspec && !strings.Contains(err.Error(), "review perspectives") {
				t.Fatalf("error does not explain the perspective count: %v", err)
			}
		})
	}
}

// A limit equal to the perspective count is the smallest value that can still
// complete one PR, so it is accepted.
func TestExternalVerdictsLimitsAcceptExactlyThePerspectiveCount(t *testing.T) {
	cfg := ExternalVerdictsConfig{ReviewerLimitPerHour: intPtr(5), PRLimitPerHour: intPtr(5)}
	if err := cfg.ValidateLimits(5); err != nil {
		t.Fatalf("a limit equal to the perspective count was refused: %v", err)
	}
}

// An unconfigured hive has an empty review.perspectives list but still
// reviews with the built-in set (review.NewPerspectiveSet), so the count the
// limits are checked against is never zero. Without this a default hive could
// load reviewer_limit_per_hour: 2 and never fully review a PR again.
func TestReviewEffectivePerspectiveCountFallsBackToBuiltins(t *testing.T) {
	cases := []struct {
		name string
		rc   ReviewConfig
		want int
	}{
		{name: "unset", rc: ReviewConfig{}, want: DefaultReviewPerspectiveCount},
		{name: "blank entries only", rc: ReviewConfig{Perspectives: []string{"", "  "}}, want: DefaultReviewPerspectiveCount},
		{name: "explicit list", rc: ReviewConfig{Perspectives: []string{"correctness", "security", "tests"}}, want: 3},
		{name: "linked list wins", rc: ReviewConfig{
			Perspectives:       []string{"correctness"},
			PerspectivesSource: &DefinitionSourceConfig{Owner: "o", Repo: "r", Path: "p.yaml"},
			LinkedPerspectives: &LinkedPerspectives{Names: []string{"a", "b"}},
		}, want: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.rc.EffectivePerspectiveCount(); got != tc.want {
				t.Fatalf("EffectivePerspectiveCount() = %d, want %d", got, tc.want)
			}
		})
	}

	var c Config
	c.Review.ExternalVerdicts.ReviewerLimitPerHour = intPtr(2)
	err := c.Review.ExternalVerdicts.ValidateLimits(c.Review.EffectivePerspectiveCount())
	if err == nil {
		t.Fatal("reviewer_limit_per_hour: 2 was accepted on a hive with no review.perspectives")
	}
	if !strings.Contains(err.Error(), "below the 5 configured review perspectives") {
		t.Fatalf("refusal does not name the built-in perspective count: %v", err)
	}
}
