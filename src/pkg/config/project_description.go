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

// SpokeCharterMaxRunes caps project.charter, the scope statement a spoke
// reports so a hub's fleet view can tell which spoke owns which kind of work
// (hivecommons/hive#26148, RFC #5691 slice 1).
const SpokeCharterMaxRunes = 200

// hiveDescriptionForbidden are substrings that make a description markup or a
// link. Clients render the description as plain text; refusing these keeps a
// hub's public listing from carrying HTML, Markdown links or URLs.
var hiveDescriptionForbidden = []string{"<", ">", "`", "](", "://", "www."}

// validatePlainOneLine is the shared shape check behind
// ValidateHiveDescription and ValidateSpokeCharter: plain text of at most
// maxRunes characters after trimming, one line, no control characters, no
// markup and no links. Empty is valid and means "not set".
func validatePlainOneLine(field, s string, maxRunes int) error {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if !utf8.ValidString(s) {
		return fmt.Errorf("%s must be valid UTF-8", field)
	}
	if n := utf8.RuneCountInString(s); n > maxRunes {
		return fmt.Errorf("%s is %d characters; at most %d are allowed", field, n, maxRunes)
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return fmt.Errorf("%s must be a single line of plain text without control characters", field)
		}
	}
	lower := strings.ToLower(s)
	for _, bad := range hiveDescriptionForbidden {
		if strings.Contains(lower, bad) {
			return fmt.Errorf("%s must be plain text without markup or links (found %q)", field, bad)
		}
	}
	return nil
}

// ValidateHiveDescription reports whether s is a usable hive description:
// plain text of at most HiveDescriptionMaxRunes characters after trimming,
// one line, no control characters, no markup and no links. Empty is valid and
// means "no description".
func ValidateHiveDescription(s string) error {
	return validatePlainOneLine("project.description", s, HiveDescriptionMaxRunes)
}

// ValidateSpokeCharter reports whether s is a usable spoke charter: the short
// plain-text scope statement (for example "OS, images, installers, and
// packaging") a spoke reports on its heartbeat so a fleet operator can tell
// which spoke should keep a contested repo. Same shape rules as a hive
// description. Empty is valid and means "no charter".
func ValidateSpokeCharter(s string) error {
	return validatePlainOneLine("project.charter", s, SpokeCharterMaxRunes)
}
