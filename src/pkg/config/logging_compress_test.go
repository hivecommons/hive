package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// TestLoggingCompressFalseSurvivesLoad: compression turned off is a saved
// choice, not a missing value for the default to fill
// (hivecommons/hive#27678).
func TestLoggingCompressFalseSurvivesLoad(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want bool
	}{
		{"not mentioned: the default is on", "max_size_mb: 10\n", true},
		{"explicit false is kept", "compress: false\n", false},
		{"explicit true is kept", "compress: true\n", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var c Config
			if err := yaml.Unmarshal([]byte(tc.yaml), &c.Governor.Logging); err != nil {
				t.Fatalf("decode: %v", err)
			}
			c.applyDefaults()
			if got := c.Governor.Logging.Compress; got != tc.want {
				t.Errorf("compress after defaults = %v, want %v", got, tc.want)
			}
		})
	}

	// A value set in code (the settings handler) is kept through a marshal,
	// a load and the defaults, in both directions.
	for _, want := range []bool{false, true} {
		var c Config
		c.Governor.Logging.SetCompress(want)
		c.applyDefaults()
		if c.Governor.Logging.Compress != want {
			t.Fatalf("SetCompress(%v) undone by the defaults", want)
		}
		out, err := yaml.Marshal(&c.Governor.Logging)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var back Config
		if err := yaml.Unmarshal(out, &back.Governor.Logging); err != nil {
			t.Fatalf("decode: %v", err)
		}
		back.applyDefaults()
		if back.Governor.Logging.Compress != want {
			t.Errorf("compress saved as %v came back %v after a load", want, back.Governor.Logging.Compress)
		}
	}
}
