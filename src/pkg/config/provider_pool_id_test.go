package config

import (
	"strings"
	"testing"
)

func TestValidateProviderPoolID(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		wantErr bool
	}{
		{"empty means derive", "", false},
		{"plain token", "acme-anthropic", false},
		{"path-shaped", "/data/pools/anthropic", false},
		{"whitespace rejected", "two words", true},
		{"newline rejected", "pool\nid", true},
		{"markup rejected", "<b>pool</b>", true},
		{"link rejected", "https://example.com", true},
		{"overlong rejected", strings.Repeat("a", 101), true},
		{"at the cap", strings.Repeat("a", 100), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := ValidateProviderPoolID(c.in)
			if (err != nil) != c.wantErr {
				t.Errorf("ValidateProviderPoolID(%q) = %v, wantErr %v", c.in, err, c.wantErr)
			}
		})
	}
}
