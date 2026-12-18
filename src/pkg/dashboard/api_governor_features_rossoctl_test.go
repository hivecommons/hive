package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

func TestFeaturesRossoctlBody(t *testing.T) {
	on, off := true, false
	url := "https://moca.example"
	if r := featuresRossoctlResponse(&config.Config{}); r["rossoctlEnabled"] != false || r["rossoctlRestartRequired"] != true {
		t.Fatalf("default response: %v", r)
	}
	if _, err := (featuresRossoctlBody{RossoctlEnabled: &on}).prepare(config.RossoctlConfig{}); err == nil || !strings.Contains(err.Error(), "required") {
		t.Fatalf("enabling without endpoints: err = %v", err)
	}
	apply, err := (featuresRossoctlBody{RossoctlEnabled: &on, RossoctlControlURL: &url, RossoctlHarnessURL: &url}).prepare(config.RossoctlConfig{})
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	apply(cfg)
	if !cfg.Rossoctl.Enabled || cfg.Rossoctl.ControlURL != url {
		t.Fatalf("not applied: %+v", cfg.Rossoctl)
	}
	apply, err = (featuresRossoctlBody{RossoctlEnabled: &off}).prepare(cfg.Rossoctl)
	if err != nil {
		t.Fatal(err)
	}
	apply(cfg)
	if cfg.Rossoctl.Enabled {
		t.Fatal("toggle off not applied")
	}
}
