package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestTokensSourceModeDefaultsToCurrent(t *testing.T) {
	var c TokensConfig
	if got := c.SourceMode(); got != TokenSourceModeCurrent {
		t.Fatalf("nil source: mode %q", got)
	}
	c.Source = &TokenSourceConfig{}
	if got := c.SourceMode(); got != TokenSourceModeCurrent {
		t.Fatalf("empty mode: %q", got)
	}
	if err := c.ValidateSource(); err != nil {
		t.Fatalf("current mode needs nothing else: %v", err)
	}
	c.Source.Mode = " Hybrid "
	if got := c.SourceMode(); got != TokenSourceModeHybrid {
		t.Fatalf("mode not normalized: %q", got)
	}
}

func TestTokensSourceYAML(t *testing.T) {
	var cfg Config
	doc := `
tokens:
  source:
    mode: hybrid
    ccusage:
      path: /usr/local/bin/ccusage
      version: "20.0.20"
      backends: [claude, copilot, codex]
      parallel_diff: [claude, copilot]
`
	if err := yaml.Unmarshal([]byte(doc), &cfg); err != nil {
		t.Fatal(err)
	}
	src := cfg.Tokens.Source
	if src == nil || src.CCUsage.Path != "/usr/local/bin/ccusage" || src.CCUsage.Version != "20.0.20" ||
		len(src.CCUsage.Backends) != 3 || len(src.CCUsage.ParallelDiff) != 2 {
		t.Fatalf("parsed %+v", src)
	}
	if err := cfg.Tokens.ValidateSource(); err != nil {
		t.Fatal(err)
	}
}

func TestTokensValidateSourceRejects(t *testing.T) {
	ok := CCUsageSourceConfig{Path: "/usr/local/bin/ccusage", Version: "20.0.20", Backends: []string{"claude"}}
	cases := map[string]struct {
		mode string
		cc   func(CCUsageSourceConfig) CCUsageSourceConfig
		want string
	}{
		"unknown mode":    {"auto", nil, "tokens.source.mode"},
		"no path":         {"ccusage", func(c CCUsageSourceConfig) CCUsageSourceConfig { c.Path = ""; return c }, "path"},
		"relative path":   {"ccusage", func(c CCUsageSourceConfig) CCUsageSourceConfig { c.Path = "bin/ccusage"; return c }, "path"},
		"no version":      {"hybrid", func(c CCUsageSourceConfig) CCUsageSourceConfig { c.Version = ""; return c }, "version"},
		"no backends":     {"ccusage", func(c CCUsageSourceConfig) CCUsageSourceConfig { c.Backends = nil; return c }, "backends"},
		"bob":             {"hybrid", func(c CCUsageSourceConfig) CCUsageSourceConfig { c.Backends = []string{"bob"}; return c }, "bob"},
		"diff not listed": {"hybrid", func(c CCUsageSourceConfig) CCUsageSourceConfig { c.ParallelDiff = []string{"copilot"}; return c }, "parallel_diff"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cc := ok
			if tc.cc != nil {
				cc = tc.cc(ok)
			}
			c := TokensConfig{Source: &TokenSourceConfig{Mode: tc.mode, CCUsage: cc}}
			err := c.ValidateSource()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want mention of %q", err, tc.want)
			}
		})
	}
	c := TokensConfig{Source: &TokenSourceConfig{Mode: "ccusage", CCUsage: ok}}
	if err := c.ValidateSource(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
}
