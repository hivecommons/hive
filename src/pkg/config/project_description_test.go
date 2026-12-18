package config

import (
	"strings"
	"testing"
)

func TestValidateHiveDescription(t *testing.T) {
	for _, ok := range []string{
		"",
		"   ",
		"Desktop app for lending your AI tool to a hive.",
		strings.Repeat("é", HiveDescriptionMaxRunes),
		"  " + strings.Repeat("a", HiveDescriptionMaxRunes) + "  ",
	} {
		if err := ValidateHiveDescription(ok); err != nil {
			t.Errorf("ValidateHiveDescription(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{
		strings.Repeat("a", HiveDescriptionMaxRunes+1),
		"two\nlines",
		"tab\there",
		"<em>markup</em>",
		"`code`",
		"[a link](somewhere)",
		"visit HTTPS://example.com",
		"visit WWW.example.com",
		"bad \xff utf-8",
	} {
		if err := ValidateHiveDescription(bad); err == nil {
			t.Errorf("ValidateHiveDescription(%q) accepted", bad)
		}
	}
}

func TestValidateRefusesBadProjectDescription(t *testing.T) {
	cfg := &Config{Project: ProjectConfig{Org: "o", Description: "see https://example.com"}}
	err := cfg.ValidateWithOptions(ValidateOptions{})
	if err == nil || !strings.Contains(err.Error(), "project.description") {
		t.Fatalf("Validate = %v, want a project.description error", err)
	}
}
