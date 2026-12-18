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
	if ok, reason := granted.Allowed("ALICE", "O/R"); !ok {
		t.Fatalf("granted login and repo refused: %s", reason)
	}
	if ok, reason := granted.Allowed("bob", "o/r"); ok || !strings.Contains(reason, "no external review verdict grant") {
		t.Fatalf("ungranted login = %t %q, want refused with the missing grant", ok, reason)
	}
	if ok, reason := granted.Allowed("alice", "other/repo"); ok || !strings.Contains(reason, "does not name repository") {
		t.Fatalf("out-of-grant repo = %t %q, want refused with the repo", ok, reason)
	}
	if ok, reason := granted.Allowed("", "o/r"); ok || reason == "" {
		t.Fatalf("empty login = %t %q, want refused with a reason", ok, reason)
	}
	if ok, reason := granted.Allowed("alice", ""); ok || reason == "" {
		t.Fatalf("empty repo = %t %q, want refused with a reason", ok, reason)
	}

	disabled := ExternalVerdictsConfig{
		Grants: []ExternalVerdictGrant{{Login: "alice", Role: ExternalVerdictRoleReviewer, Repos: []string{"o/r"}}},
	}
	if ok, reason := disabled.Allowed("alice", "o/r"); ok || !strings.Contains(reason, "disabled") {
		t.Fatalf("disabled config = %t %q, want refused", ok, reason)
	}

	wrongRole := ExternalVerdictsConfig{
		Enabled: true,
		Grants:  []ExternalVerdictGrant{{Login: "alice", Role: "scanner", Repos: []string{"o/r"}}},
	}
	if ok, reason := wrongRole.Allowed("alice", "o/r"); ok || !strings.Contains(reason, "reviewer") {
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
		{name: "no repos", cfg: ExternalVerdictsConfig{Enabled: true, Grants: []ExternalVerdictGrant{{Login: "alice", Role: "reviewer"}}}, wantErr: true},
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
