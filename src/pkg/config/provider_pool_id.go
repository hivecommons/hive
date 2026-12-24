package config

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ProviderPoolIDMaxRunes caps governor.rotation.providers.<name>.pool_id, the
// operator-stated quota pool identity a spoke reports for fleet-level
// headroom aggregation (hivecommons/hive#26148, RFC #5691 slice 2).
const ProviderPoolIDMaxRunes = 100

// ValidateProviderPoolID reports whether s is a usable provider pool_id: a
// single token of at most ProviderPoolIDMaxRunes characters after trimming,
// no whitespace, control characters, markup or links. The value is an
// aggregation key the hub groups readings by and renders, so it stays
// identifier-shaped. Empty is valid and means "derive the pool identity from
// the credential source" (the default).
func ValidateProviderPoolID(s string) error {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if !utf8.ValidString(s) {
		return fmt.Errorf("pool_id must be valid UTF-8")
	}
	if n := utf8.RuneCountInString(s); n > ProviderPoolIDMaxRunes {
		return fmt.Errorf("pool_id is %d characters; at most %d are allowed", n, ProviderPoolIDMaxRunes)
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return fmt.Errorf("pool_id must be a single token without whitespace or control characters")
		}
	}
	lower := strings.ToLower(s)
	for _, bad := range hiveDescriptionForbidden {
		if strings.Contains(lower, bad) {
			return fmt.Errorf("pool_id must be plain text without markup or links (found %q)", bad)
		}
	}
	return nil
}
