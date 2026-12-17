package config

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// HiveDescriptionMaxRunes caps project.description, the one-line summary a
// hub lists next to the hive's name (hivecommons/hive#24543).
const HiveDescriptionMaxRunes = 200

// hiveDescriptionForbidden are substrings that make a description markup or a
// link. Clients render the description as plain text; refusing these keeps a
// hub's public listing from carrying HTML, Markdown links or URLs.
var hiveDescriptionForbidden = []string{"<", ">", "`", "](", "://", "www."}

// ValidateHiveDescription reports whether s is a usable hive description:
// plain text of at most HiveDescriptionMaxRunes characters after trimming,
// one line, no control characters, no markup and no links. Empty is valid and
// means "no description".
func ValidateHiveDescription(s string) error {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if !utf8.ValidString(s) {
		return fmt.Errorf("project.description must be valid UTF-8")
	}
	if n := utf8.RuneCountInString(s); n > HiveDescriptionMaxRunes {
		return fmt.Errorf("project.description is %d characters; at most %d are allowed", n, HiveDescriptionMaxRunes)
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return fmt.Errorf("project.description must be a single line of plain text without control characters")
		}
	}
	lower := strings.ToLower(s)
	for _, bad := range hiveDescriptionForbidden {
		if strings.Contains(lower, bad) {
			return fmt.Errorf("project.description must be plain text without markup or links (found %q)", bad)
		}
	}
	return nil
}
