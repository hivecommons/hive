// Package prosefilter is the root-module entry point to hive's one outbound
// dash filter. The implementation lives in the crux module
// (github.com/hivecommons/hive/crux/prosefilter) so the GitHub egress proxy,
// which cannot import pkg/, applies the very same rule to agent writes
// (hivecommons/hive#19103). Every function here delegates; do not add a
// second implementation.
package prosefilter

import cruxprose "github.com/hivecommons/hive/crux/prosefilter"

const (
	emDash = cruxprose.EmDash
	enDash = cruxprose.EnDash
)

// HasDash reports whether s contains an em-dash or an en-dash.
func HasDash(s string) bool { return cruxprose.HasDash(s) }

// Sanitize replaces em-dashes, and en-dashes used as spaced dashes, in the
// prose of s with a plain hyphen. Code fences, inline code and blockquote
// lines are untouched.
func Sanitize(s string) string { return cruxprose.Sanitize(s) }

// SanitizeTitle is Sanitize for a single-line title.
func SanitizeTitle(s string) string { return cruxprose.SanitizeTitle(s) }

// Keys, Kind, Prose, Title and Stats are the shared filter's JSON field
// selectors and change counts.
type (
	Keys  = cruxprose.Keys
	Kind  = cruxprose.Kind
	Stats = cruxprose.Stats
)

const (
	Prose = cruxprose.Prose
	Title = cruxprose.Title
)

// SanitizeJSON rewrites the string values under keys, at any depth of a JSON
// document, with the shared rule. Anything that is not JSON, or has nothing
// to change, is returned as is.
func SanitizeJSON(body []byte, keys Keys) ([]byte, Stats) { return cruxprose.SanitizeJSON(body, keys) }

// StripAIAttribution removes Co-authored-by, Assisted-by and Generated-by
// trailers naming an AI tool, and lines that are only a footer crediting one
// ("Generated with", "Made with" and the like), from s, keeping human
// co-authors and every Signed-off-by (hivecommons/hive#20620). It reports how many lines it removed.
func StripAIAttribution(s string) (string, int) { return cruxprose.StripAIAttribution(s) }

// AIAttributionLines returns the lines StripAIAttribution would remove from
// s, trimmed, in order, for a caller that logs what it removed.
func AIAttributionLines(s string) []string { return cruxprose.AIAttributionLines(s) }

// IsAISignoffLine reports whether line is a Signed-off-by naming an AI tool
// (hivecommons/hive#26730). A person's sign-off is never matched.
func IsAISignoffLine(line string) bool { return cruxprose.IsAISignoffLine(line) }

// AISignoffLines returns the lines StripAISignoffs would remove from s,
// trimmed, in order.
func AISignoffLines(s string) []string { return cruxprose.AISignoffLines(s) }

// StripAISignoffs removes every Signed-off-by naming an AI tool from s and
// reports how many it removed. Only for a message that keeps another sign-off.
func StripAISignoffs(s string) (string, int) { return cruxprose.StripAISignoffs(s) }

// IsAIAttributionLine reports whether line is a Co-authored-by, Assisted-by or
// Generated-by trailer naming an AI tool, or a footer crediting one: the exact
// per-line predicate StripAIAttribution applies, for callers that need the
// verdict on one line without building a synthetic document around it.
func IsAIAttributionLine(line string) bool { return cruxprose.IsAIAttributionLine(line) }

// StripAgentAttribution is StripAIAttribution for text an agent wrote (a PR,
// issue or comment body a relay posts for it): it applies while the
// HIVE_AGENT_AI_ATTRIBUTION_FILTER switch is on and returns s unchanged when
// it is off.
func StripAgentAttribution(s string) string {
	if !cruxprose.AIAttributionEnabled() {
		return s
	}
	out, _ := cruxprose.StripAIAttribution(s)
	return out
}

// NeutralizeSlashCommands escapes every bot-slash-command-shaped line in
// agent-authored text with a backslash before the slash
// (hivecommons/hive#20580, #20584).
func NeutralizeSlashCommands(s string) string { return cruxprose.NeutralizeSlashCommands(s) }
