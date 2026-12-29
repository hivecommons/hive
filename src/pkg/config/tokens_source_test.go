package config

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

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
		"unknown mode":     {"auto", nil, "tokens.source.mode"},
		"no path":          {"ccusage", func(c CCUsageSourceConfig) CCUsageSourceConfig { c.Path = ""; return c }, "path"},
		"relative path":    {"ccusage", func(c CCUsageSourceConfig) CCUsageSourceConfig { c.Path = "bin/ccusage"; return c }, "path"},
		"no version":       {"hybrid", func(c CCUsageSourceConfig) CCUsageSourceConfig { c.Version = ""; return c }, "version"},
		"no backends":      {"ccusage", func(c CCUsageSourceConfig) CCUsageSourceConfig { c.Backends = nil; return c }, "backends"},
		"bob":              {"hybrid", func(c CCUsageSourceConfig) CCUsageSourceConfig { c.Backends = []string{"bob"}; return c }, "bob"},
		"diff not listed":  {"hybrid", func(c CCUsageSourceConfig) CCUsageSourceConfig { c.ParallelDiff = []string{"copilot"}; return c }, "parallel_diff"},
		"negative timeout": {"hybrid", func(c CCUsageSourceConfig) CCUsageSourceConfig { c.TimeoutSeconds = -1; return c }, "timeout_seconds"},
		"timeout too long": {"hybrid", func(c CCUsageSourceConfig) CCUsageSourceConfig {
			c.TimeoutSeconds = MaxCCUsageTimeoutSeconds + 1
			return c
		}, "timeout_seconds"},
		"negative output":  {"ccusage", func(c CCUsageSourceConfig) CCUsageSourceConfig { c.MaxOutputMiB = -1; return c }, "max_output_mib"},
		"output too large": {"ccusage", func(c CCUsageSourceConfig) CCUsageSourceConfig { c.MaxOutputMiB = MaxCCUsageMaxOutputMiB + 1; return c }, "max_output_mib"},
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

// TestCCUsageScanLimits covers tokens.source.ccusage.timeout_seconds and
// max_output_mib: unset means the documented defaults, a set value is used,
// and the documented maxima validate.
func TestCCUsageScanLimits(t *testing.T) {
	var unset CCUsageSourceConfig
	if got := unset.ScanTimeoutSeconds(); got != DefaultCCUsageTimeoutSeconds {
		t.Errorf("unset timeout = %d, want %d", got, DefaultCCUsageTimeoutSeconds)
	}
	if got := unset.ScanMaxOutputMiB(); got != DefaultCCUsageMaxOutputMiB {
		t.Errorf("unset output bound = %d, want %d", got, DefaultCCUsageMaxOutputMiB)
	}

	var cfg Config
	doc := `
tokens:
  source:
    mode: hybrid
    ccusage:
      path: /usr/local/bin/ccusage
      version: "20.0.20"
      backends: [claude]
      parallel_diff: [claude]
      timeout_seconds: 900
      max_output_mib: 512
`
	if err := yaml.Unmarshal([]byte(doc), &cfg); err != nil {
		t.Fatal(err)
	}
	cc := cfg.Tokens.Source.CCUsage
	if cc.ScanTimeoutSeconds() != MaxCCUsageTimeoutSeconds || cc.ScanMaxOutputMiB() != MaxCCUsageMaxOutputMiB {
		t.Fatalf("parsed limits = %d s / %d MiB", cc.ScanTimeoutSeconds(), cc.ScanMaxOutputMiB())
	}
	if cc.ScanTimeout() != 15*time.Minute || cc.ScanMaxOutputBytes() != 512<<20 {
		t.Fatalf("converted limits = %s / %d bytes", cc.ScanTimeout(), cc.ScanMaxOutputBytes())
	}
	if err := cfg.Tokens.ValidateSource(); err != nil {
		t.Fatalf("the documented maxima must validate: %v", err)
	}
}

// TestPinnedCCUsageVersionMatchesDockerfile keeps the version the settings
// API writes into tokens.source.ccusage.version equal to the ccusage release
// the image bundles: a mismatch would make every parallel run fail its
// version check.
func TestPinnedCCUsageVersionMatchesDockerfile(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "Dockerfile"))
	if err != nil {
		t.Fatalf("read src/Dockerfile: %v", err)
	}
	m := regexp.MustCompile(`(?m)^ARG CCUSAGE_VERSION=(\S+)$`).FindSubmatch(data)
	if m == nil {
		t.Fatal("src/Dockerfile has no ARG CCUSAGE_VERSION line")
	}
	if got := string(m[1]); got != PinnedCCUsageVersion {
		t.Fatalf("src/Dockerfile bundles ccusage %s, config.PinnedCCUsageVersion is %s", got, PinnedCCUsageVersion)
	}
	if !filepath.IsAbs(BundledCCUsagePath) {
		t.Fatalf("BundledCCUsagePath %q is not absolute", BundledCCUsagePath)
	}
}

// TestCCUsageValidateSelectionInEveryMode: the lists and bounds are checked
// even while the mode is current, so a saved block is valid when it is
// switched on.
func TestCCUsageValidateSelectionInEveryMode(t *testing.T) {
	ok := CCUsageSourceConfig{Backends: []string{"claude", "copilot"}, ParallelDiff: []string{"claude"}}
	if err := ok.ValidateSelection(); err != nil {
		t.Fatal(err)
	}
	for name, cc := range map[string]CCUsageSourceConfig{
		"bob":             {Backends: []string{"bob"}},
		"diff not listed": {Backends: []string{"claude"}, ParallelDiff: []string{"copilot"}},
		"timeout":         {TimeoutSeconds: MaxCCUsageTimeoutSeconds + 1},
		"output":          {MaxOutputMiB: -1},
	} {
		if err := cc.ValidateSelection(); err == nil {
			t.Errorf("%s: accepted %+v", name, cc)
		}
	}
}

// TestDockerfileMarksCCUsageNativeBinaryExecutable guards the image step that
// sets the execute bit on ccusage's native binary. npm unpacks it without the
// bit, and the launcher can only set it as the file's owner, so without this
// step the non-root hive server cannot run ccusage at all (#26111).
func TestDockerfileMarksCCUsageNativeBinaryExecutable(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "Dockerfile"))
	if err != nil {
		t.Fatalf("read src/Dockerfile: %v", err)
	}
	const want = "chmod 0755 /usr/local/lib/node_modules/ccusage/node_modules/@ccusage/*/bin/ccusage"
	if !strings.Contains(string(data), want) {
		t.Fatalf("src/Dockerfile does not run %q after installing ccusage", want)
	}
}
