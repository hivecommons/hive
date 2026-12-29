package config

import "testing"

func TestFixerAuthoritySetting(t *testing.T) {
	for in, want := range map[string]string{
		"": FixerAuthorityShadow, "shadow": FixerAuthorityShadow, " Enforce ": FixerAuthorityEnforce,
	} {
		c := ContributeConfig{FixerAuthority: in}
		if got := c.EffectiveFixerAuthority(); got != want {
			t.Errorf("EffectiveFixerAuthority(%q) = %q, want %q", in, got, want)
		}
		if err := c.ValidateFixerAuthority(); err != nil {
			t.Errorf("ValidateFixerAuthority(%q): %v", in, err)
		}
	}
	bad := ContributeConfig{FixerAuthority: "always"}
	if bad.ValidateFixerAuthority() == nil {
		t.Error("an unknown value passed validation")
	}
	if got := bad.EffectiveFixerAuthority(); got != FixerAuthorityShadow {
		t.Errorf("an unknown value reads as %q, want shadow", got)
	}
}
