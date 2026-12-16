package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestRossoctlConfig(t *testing.T) {
	var def Config
	if err := yaml.Unmarshal([]byte("hive_id: x\n"), &def); err != nil {
		t.Fatal(err)
	}
	if def.Rossoctl.Enabled || def.Rossoctl.Validate() != nil {
		t.Fatalf("default must be off and valid: %+v", def.Rossoctl)
	}
	var c Config
	if err := yaml.Unmarshal([]byte("rossoctl:\n  enabled: true\n  control_url: https://c.example\n  harness_url: http://h.example:8080/\n  token_env: MY_TOKEN\n"), &c); err != nil {
		t.Fatal(err)
	}
	if err := c.Rossoctl.Validate(); err != nil || !c.Rossoctl.Enabled || c.Rossoctl.ResolvedTokenEnv() != "MY_TOKEN" {
		t.Fatalf("valid enabled block: %+v err=%v", c.Rossoctl, err)
	}
	if got := (RossoctlConfig{}).ResolvedTokenEnv(); got != DefaultRossoctlTokenEnv {
		t.Fatalf("default token env = %q", got)
	}
	for name, tc := range map[string]struct {
		c    RossoctlConfig
		want string
	}{
		"enabled no urls":    {RossoctlConfig{Enabled: true}, "rossoctl.control_url: required when rossoctl.enabled"},
		"enabled no harness": {RossoctlConfig{Enabled: true, ControlURL: "https://c.example"}, "rossoctl.harness_url"},
		"bad scheme":         {RossoctlConfig{ControlURL: "ftp://c.example"}, "rossoctl.control_url"},
		"credentials":        {RossoctlConfig{HarnessURL: "https://u:p@h.example"}, "rossoctl.harness_url"},
		"literal token":      {RossoctlConfig{TokenEnv: "s3cr3t-value!"}, "rossoctl.token_env"},
	} {
		if err := tc.c.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}
