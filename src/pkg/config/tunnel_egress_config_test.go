package config

import (
	"strings"
	"testing"
)

// TestTunnelEgressConfigValidate pins that a malformed pattern in the opt-in
// egress policy stops the config from loading with the offending key named,
// while an unset block and well-formed patterns validate.
func TestTunnelEgressConfigValidate(t *testing.T) {
	ok := []TunnelEgressConfig{
		{},
		{Allow: []string{"example.com", "*.example.com", ".corp.example", "203.0.113.7", "10.0.0.0/8", "*"}},
		{Deny: []string{"evil.example", "169.254.0.0/16"}},
	}
	for _, c := range ok {
		if err := c.Validate(); err != nil {
			t.Errorf("%+v: unexpected error %v", c, err)
		}
	}
	for key, c := range map[string]TunnelEgressConfig{
		"network.tunnel_egress.allow": {Allow: []string{"10.0.0.0/99"}},
		"network.tunnel_egress.deny":  {Deny: []string{"evil.example", "bad host"}},
	} {
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("%+v: err = %v, want an error naming %s", c, err, key)
		}
	}
}
