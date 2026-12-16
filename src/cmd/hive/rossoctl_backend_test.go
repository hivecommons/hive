package main

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

func TestDecideRossoctl(t *testing.T) {
	on := config.RossoctlConfig{Enabled: true, ControlURL: "https://c.example", HarnessURL: "https://h.example", TokenEnv: "T"}
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, tc := range []struct {
		name    string
		cfg     config.RossoctlConfig
		backend string
		env     map[string]string
		want    bool
		errHas  string
	}{
		{"off by default", config.RossoctlConfig{}, "", nil, false, ""},
		{"off ignores incomplete block", config.RossoctlConfig{ControlURL: "https://c.example"}, "", nil, false, ""},
		{"off leaves CRUX_BACKEND alone", config.RossoctlConfig{}, "rossoctl", nil, false, ""},
		{"on", on, "", map[string]string{"T": "tok"}, true, ""},
		{"on with matching env", on, "rossoctl", map[string]string{"T": "tok"}, true, ""},
		{"on conflicts with crux env", on, "crux", map[string]string{"T": "tok"}, false, "CRUX_BACKEND"},
		{"on without token", on, "", nil, false, "token is empty"},
		{"on without endpoints", config.RossoctlConfig{Enabled: true}, "", map[string]string{config.DefaultRossoctlTokenEnv: "tok"}, false, "control_url"},
	} {
		d, err := decideRossoctl(tc.cfg, tc.backend, env(tc.env))
		if tc.errHas != "" {
			if err == nil || !strings.Contains(err.Error(), tc.errHas) {
				t.Errorf("%s: err = %v, want %q", tc.name, err, tc.errHas)
			}
			continue
		}
		if err != nil || d.Register() != tc.want {
			t.Errorf("%s: register=%v err=%v, want %v", tc.name, d.Register(), err, tc.want)
		}
		if tc.want && (d.Endpoints.Token != "tok" || d.Endpoints.Control != "https://c.example") {
			t.Errorf("%s: endpoints %+v", tc.name, d.Endpoints)
		}
	}
}
