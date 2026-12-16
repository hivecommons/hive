package config

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// DefaultRossoctlTokenEnv is the environment variable that holds the moca API
// token when rossoctl.token_env is empty.
const DefaultRossoctlTokenEnv = "HIVE_MOCA_API_TOKEN" // #nosec G101 -- the name of an environment variable, not a credential

var rossoctlEnvNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// RossoctlConfig is the per-hive switch for the opt-in Rossoctl (moca) runtime
// backend (docs/design/rossoctl-backends.md). Off by default: with Enabled
// false the hive runs the Crux backend and nothing else in this block is read.
// The runtime is built once at boot, so a change needs a restart. The token is
// never stored in hive.yaml; TokenEnv names the environment variable holding it.
type RossoctlConfig struct {
	// Enabled selects the rossoctl backend. Misconfiguration while enabled is a
	// boot error; the hive never falls back to Crux.
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// ControlURL is the moca control endpoint (http or https). Required when enabled.
	ControlURL string `yaml:"control_url,omitempty" json:"control_url,omitempty"`
	// HarnessURL is the moca harness endpoint (http or https). Required when enabled.
	HarnessURL string `yaml:"harness_url,omitempty" json:"harness_url,omitempty"`
	// TokenEnv names the environment variable holding the moca API token.
	// Empty means HIVE_MOCA_API_TOKEN.
	TokenEnv string `yaml:"token_env,omitempty" json:"token_env,omitempty"`
}

// ResolvedTokenEnv is TokenEnv, or the default when empty.
func (c RossoctlConfig) ResolvedTokenEnv() string {
	if v := strings.TrimSpace(c.TokenEnv); v != "" {
		return v
	}
	return DefaultRossoctlTokenEnv
}

// Validate checks the block. Fields are checked for shape even while disabled
// so a typo is caught before the switch is turned on; the endpoints are
// required only when enabled.
func (c RossoctlConfig) Validate() error {
	// Ordered, not a map: the first failing field reported must be stable.
	for _, f := range [...]struct{ key, val string }{{"control_url", c.ControlURL}, {"harness_url", c.HarnessURL}} {
		key, val := f.key, strings.TrimSpace(f.val)
		if val == "" {
			if c.Enabled {
				return fmt.Errorf("rossoctl.%s: required when rossoctl.enabled is true", key)
			}
			continue
		}
		u, err := url.Parse(val)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			return fmt.Errorf("rossoctl.%s: %q must be an http(s) URL without credentials", key, val)
		}
	}
	if v := strings.TrimSpace(c.TokenEnv); v != "" && !rossoctlEnvNameRE.MatchString(v) {
		return fmt.Errorf("rossoctl.token_env: %q is not an environment variable name (the token itself must not be written in hive.yaml)", v)
	}
	return nil
}
