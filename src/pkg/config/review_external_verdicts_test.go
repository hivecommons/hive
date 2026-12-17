package config

import (
	"strings"
	"testing"
)

func TestExternalVerdictsAllowedFailsClosed(t *testing.T) {
	granted := ExternalVerdictsConfig{
		Enabled: true,
		Grants:  []ExternalVerdictGrant{{Login: "alice", Role: ExternalVerdictRoleReviewer}},
	}
	if ok, reason := granted.Allowed("ALICE"); !ok {
		t.Fatalf("granted login refused: %s", reason)
	}
	if ok, reason := granted.Allowed("bob"); ok || !strings.Contains(reason, "no external review verdict grant") {
		t.Fatalf("ungranted login = %t %q, want refused with the missing grant", ok, reason)
	}
	if ok, reason := granted.Allowed(""); ok || reason == "" {
		t.Fatalf("empty login = %t %q, want refused with a reason", ok, reason)
	}

	disabled := ExternalVerdictsConfig{
		Grants: []ExternalVerdictGrant{{Login: "alice", Role: ExternalVerdictRoleReviewer}},
	}
	if ok, reason := disabled.Allowed("alice"); ok || !strings.Contains(reason, "disabled") {
		t.Fatalf("disabled config = %t %q, want refused", ok, reason)
	}

	wrongRole := ExternalVerdictsConfig{
		Enabled: true,
		Grants:  []ExternalVerdictGrant{{Login: "alice", Role: "scanner"}},
	}
	if ok, reason := wrongRole.Allowed("alice"); ok || !strings.Contains(reason, "reviewer") {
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
		{name: "enabled with a grant", cfg: ExternalVerdictsConfig{Enabled: true, Grants: []ExternalVerdictGrant{{Login: "alice", Role: "reviewer"}}}},
		{name: "enabled with no grants", cfg: ExternalVerdictsConfig{Enabled: true}, wantErr: true},
		{name: "empty login", cfg: ExternalVerdictsConfig{Enabled: true, Grants: []ExternalVerdictGrant{{Login: "", Role: "reviewer"}}}, wantErr: true},
		{name: "wrong role", cfg: ExternalVerdictsConfig{Enabled: true, Grants: []ExternalVerdictGrant{{Login: "alice", Role: "scanner"}}}, wantErr: true},
		{name: "duplicate login", cfg: ExternalVerdictsConfig{Enabled: true, Grants: []ExternalVerdictGrant{
			{Login: "alice", Role: "reviewer"}, {Login: "ALICE", Role: "reviewer"},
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
