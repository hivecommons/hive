package github

import (
	"regexp"
	"strings"
)

// Role credit on hive-made items (hivecommons/hive#23629).
//
// An item the hive produced in stages names every role that worked it, in
// the order they worked it, in one hidden body marker:
//
//	<!-- hive:credit=spektacular,decomposer:scanner,consolidator:bundle -->
//
// Each entry is a role, optionally qualified by the process that played it
// (`decomposer:scanner` names the agent that split the item out,
// `consolidator:bundle` the dispatch-time bundler). The list only grows: a
// later role is appended and no earlier one is dropped, so a consolidation
// PR keeps the plan producer and the decomposer next to itself. The GitHub
// author stays the App; this marker is a display and attribution layer the
// dashboard draws as one badge per entry.

// creditEntryPattern is one credit entry: a role slug with an optional
// `:name` qualifier in the agent-name alphabet.
const creditEntryPattern = `[a-z0-9][a-z0-9_.-]*(?::[A-Za-z0-9_.-]+)?` // #nosec G101 -- a role-name regexp, not a credential

var (
	creditMarkerRe = regexp.MustCompile(`<!--\s*hive:credit=([^\s>]*)\s*-->`)
	creditEntryRe  = regexp.MustCompile(`^` + creditEntryPattern + `$`)
	creditBlankRe  = regexp.MustCompile(`\n{3,}`)
)

// Credit roles the hive stamps.
const (
	CreditSpektacular  = "spektacular"  // #nosec G101 -- a role name, not a credential
	CreditDecomposer   = "decomposer"   // #nosec G101 -- a role name, not a credential
	CreditConsolidator = "consolidator" // #nosec G101 -- a role name, not a credential
)

// CreditRole returns the role part of a credit entry ("decomposer" for
// "decomposer:scanner").
func CreditRole(entry string) string {
	role, _, _ := strings.Cut(entry, ":")
	return role
}

// normalizeCredits keeps the well-formed entries of list in order, one per
// role (the first wins, so a role's original credit is never displaced).
func normalizeCredits(list []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, raw := range list {
		entry := strings.TrimSpace(raw)
		if entry == "" || !creditEntryRe.MatchString(entry) {
			continue
		}
		role := CreditRole(entry)
		if seen[role] {
			continue
		}
		seen[role] = true
		out = append(out, entry)
	}
	return out
}

// ParseCreditMarker returns the credit entries of every credit marker in
// body, merged in order with one entry per role; nil when there is none.
func ParseCreditMarker(body string) []string {
	var all []string
	for _, m := range creditMarkerRe.FindAllStringSubmatch(body, -1) {
		all = append(all, strings.Split(m[1], ",")...)
	}
	return normalizeCredits(all)
}

// CreditMarker renders the hidden credit marker for list, "" when no entry
// is well formed.
func CreditMarker(list []string) string {
	list = normalizeCredits(list)
	if len(list) == 0 {
		return ""
	}
	return "<!-- hive:credit=" + strings.Join(list, ",") + " -->"
}

// stripCreditMarker drops every credit marker from body.
func stripCreditMarker(body string) string {
	if creditMarkerRe.MatchString(body) {
		body = creditMarkerRe.ReplaceAllString(body, "")
		body = creditBlankRe.ReplaceAllString(body, "\n\n")
	}
	return strings.TrimRight(body, "\n")
}

// WithCredit returns body with entries appended to its credit list: the
// existing entries keep their place, a role already credited is not
// repeated, and the merged list is written as one marker at the end of the
// body. A body that gains nothing is returned unchanged.
func WithCredit(body string, entries ...string) string {
	existing := ParseCreditMarker(body)
	merged := normalizeCredits(append(append([]string{}, existing...), entries...))
	if len(merged) == len(existing) {
		return body
	}
	body = stripCreditMarker(body)
	marker := CreditMarker(merged)
	if body == "" {
		return marker
	}
	return body + "\n\n" + marker
}

// decomposerCredit is the credit entry for agent splitting an item out:
// `decomposer:<agent>`, or a bare `decomposer` when the agent name is
// empty or outside the marker alphabet.
func decomposerCredit(agent string) string {
	entry := CreditDecomposer + ":" + strings.TrimSpace(agent)
	if !creditEntryRe.MatchString(entry) {
		return CreditDecomposer
	}
	return entry
}
