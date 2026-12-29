package prosefilter

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"strings"
)

// AI tool attribution in commit messages and PR bodies (hivecommons/hive#20620).
//
// Coding CLIs credit themselves by default: Claude Code appends
// `Co-authored-by: Claude ... <noreply@anthropic.com>` to every commit and a
// "Generated with Claude Code" line to every PR body, and the Copilot CLI adds
// `Co-authored-by: Copilot <...+Copilot@users.noreply.github.com>`. The owner
// does not accept either in anything hive or its agents write. The agents'
// CLI settings turn the Claude default off at the source; this is the
// backstop every outward path shares: the push broker and egress proxy for
// commits, the egress proxy for PR bodies, and the squash message hive builds.
//
// Only two kinds of line are matched, and nothing else is touched:
//
//   - a Co-authored-by or Assisted-by trailer whose name or address identifies an AI tool
//     (aiCoauthorAddresses, aiCoauthorLogins, aiCoauthorNames, or a Claude
//     model name); a human co-author, including one whose first name is
//     Claude or who works at an AI vendor, is kept;
//   - a "Generated with <AI tool>" footer line: the line is the footer alone
//     (an optional emoji and Markdown link), never a sentence that happens
//     to start with those words.
//
// Signed-off-by is never matched, so DCO trailers always survive, with one
// exception: in a commit a hive lane wrote itself, a Signed-off-by naming an
// AI tool is matched too (StripLaneAttribution, LaneAttributionLines;
// hivecommons/hive#26730), and in a squash message hive builds it is matched
// when another sign-off stays behind (StripAISignoffs). Lines in a fenced code
// block or a blockquote are quoted content and are left alone.
//
// The shell copy of the lists below is bin/lib/ai-trailers.sh, read by the
// worker git hooks, the relay's lent push and the pull request check;
// TestShellAITrailerListMatchesGo fails when the two disagree.

// AIAttributionEnv is the operator switch for removing (or, at the egress
// proxy, refusing) AI tool attribution in text an agent wrote itself. It is on
// unless set to one of agentWritesOffValues. The squash message hive builds
// is always filtered.
const AIAttributionEnv = "HIVE_AGENT_AI_ATTRIBUTION_FILTER"

// AIAttributionEnabled reports whether AIAttributionEnv leaves the
// agent-write attribution filter on.
func AIAttributionEnabled() bool {
	return !agentWritesOffValues[strings.ToLower(strings.TrimSpace(os.Getenv(AIAttributionEnv)))]
}

// githubNoreplyDomain is the address domain of a GitHub account's noreply
// email, `<id>+<login>@` or `<login>@`.
const githubNoreplyDomain = "users.noreply.github.com"

// aiCoauthorAddresses are the exact addresses AI tools put in their
// trailers. Whole vendor domains are deliberately not matched: a person who
// works at an AI vendor is a human co-author like any other.
var aiCoauthorAddresses = map[string]bool{
	"noreply@anthropic.com":  true,
	"claude@anthropic.com":   true,
	"noreply@openai.com":     true,
	"codex@openai.com":       true,
	"cursoragent@cursor.com": true,
	"noreply@cursor.com":     true,
	"noreply@aider.chat":     true,
	"aider@aider.chat":       true,
}

// aiCoauthorLogins are GitHub accounts of AI tools, matched as the login in a
// GitHub noreply address.
var aiCoauthorLogins = map[string]bool{
	"copilot":                            true,
	"copilot-swe-agent":                  true,
	"copilot-swe-agent[bot]":             true,
	"copilot-pull-request-reviewer":      true,
	"claude[bot]":                        true,
	"chatgpt-codex-connector[bot]":       true,
	"openai-codex[bot]":                  true,
	"gemini-code-assist[bot]":            true,
	"google-labs-jules[bot]":             true,
	"devin-ai-integration[bot]":          true,
	"cursor[bot]":                        true,
	"cursoragent":                        true,
	"amazon-q-developer[bot]":            true,
	"copilot-pull-request-reviewer[bot]": true,
}

// aiCoauthorNames are trailer names that are an AI tool, whatever the address.
// A name that is also a given name (Claude, Devin) is left to the address
// rules, so a person is never stripped by first name alone.
var aiCoauthorNames = map[string]bool{
	"claude code":        true,
	"anthropic":          true,
	"copilot":            true,
	"github copilot":     true,
	"codex":              true,
	"openai codex":       true,
	"openai":             true,
	"chatgpt":            true,
	"gemini":             true,
	"gemini cli":         true,
	"gemini code assist": true,
	"cursor":             true,
	"cursor agent":       true,
	"aider":              true,
	"goose":              true,
	"opencode":           true,
}

var (
	// coauthorTrailerRE matches one Co-authored-by or Assisted-by trailer
	// line (the second since hivecommons/hive#28004), capturing
	// the name and the address. The address is optional: a model also writes
	// the bare "Co-Authored-By: Claude Code" (hivecommons/hive#26730).
	coauthorTrailerRE = regexp.MustCompile(`(?i)^\s*(?:co-authored|assisted)-by:\s*(.*?)\s*(?:<([^>]*)>)?\s*$`)
	// signoffTrailerRE matches one Signed-off-by trailer line, capturing the
	// name and the optional address.
	signoffTrailerRE = regexp.MustCompile(`(?i)^\s*signed-off-by:\s*(.*?)\s*(?:<([^>]*)>)?\s*$`)
	// claudeModelNameRE matches a Claude model as a trailer name, such as
	// "Claude Opus 5.5" or "Claude Sonnet 4".
	claudeModelNameRE = regexp.MustCompile(`(?i)^claude\s+(opus|sonnet|haiku|fable|instant)\b`)
	// generatedWithRE matches a "Generated with <AI tool>" footer line, with
	// or without the leading emoji and the Markdown link.
	generatedWithRE = regexp.MustCompile(`(?i)^[^\pL\pN\[]*generated\s+with\s+\[?\s*(claude\s+code|claude|github\s+copilot|copilot(\s+cli)?|openai\s+codex|codex(\s+cli)?|gemini(\s+cli)?|cursor|aider)\s*\]?(\(\S*\))?\s*\.?$`)
)

// IsAIAttributionLine reports whether line is a Co-authored-by or Assisted-by trailer naming
// an AI tool or a "Generated with <AI tool>" footer.
func IsAIAttributionLine(line string) bool {
	if m := coauthorTrailerRE.FindStringSubmatch(line); m != nil {
		return isAICoauthor(m[1], m[2])
	}
	return generatedWithRE.MatchString(strings.TrimSpace(line))
}

// isLaneAttributionLine is IsAIAttributionLine plus a Signed-off-by naming an
// AI tool. A tool cannot certify the DCO, and a lane's commit carries the
// lane's own sign-off, so removing the tool's loses nothing. It is not used on
// other people's commits or on squash messages, where that line can be the
// only sign-off.
func isLaneAttributionLine(line string) bool {
	if m := signoffTrailerRE.FindStringSubmatch(line); m != nil {
		return isAICoauthor(m[1], m[2])
	}
	return IsAIAttributionLine(line)
}

func isAICoauthor(name, email string) bool {
	name = strings.ToLower(strings.Join(strings.Fields(name), " "))
	if aiCoauthorNames[name] || claudeModelNameRE.MatchString(name) {
		return true
	}
	local, domain, ok := strings.Cut(strings.ToLower(strings.TrimSpace(email)), "@")
	if !ok {
		return false
	}
	if aiCoauthorAddresses[local+"@"+domain] {
		return true
	}
	if domain != githubNoreplyDomain {
		return false
	}
	if _, login, hasID := strings.Cut(local, "+"); hasID {
		local = login
	}
	return aiCoauthorLogins[local]
}

// LaneAttributionLines returns the lines of a lane's own commit message s that
// StripLaneAttribution would remove, trimmed, in order.
func LaneAttributionLines(s string) []string {
	var out []string
	lines := strings.Split(s, "\n")
	walkAttributionIndexed(s, isLaneAttributionLine, func(i int) {
		out = append(out, strings.TrimSpace(lines[i]))
	})
	return out
}

// IsAISignoffLine reports whether line is a Signed-off-by trailer naming an
// AI tool. A tool cannot certify the DCO; a person's sign-off, including one
// whose name holds a tool's word, is never matched.
func IsAISignoffLine(line string) bool {
	m := signoffTrailerRE.FindStringSubmatch(line)
	return m != nil && isAICoauthor(m[1], m[2])
}

// AIAttributionLines returns the lines of s StripAIAttribution would remove,
// trimmed, in order.
func AIAttributionLines(s string) []string {
	return matchedLines(s, IsAIAttributionLine)
}

// AISignoffLines returns the lines of s StripAISignoffs would remove,
// trimmed, in order.
func AISignoffLines(s string) []string {
	return matchedLines(s, IsAISignoffLine)
}

func matchedLines(s string, match func(line string) bool) []string {
	var out []string
	lines := strings.Split(s, "\n")
	walkAttributionIndexed(s, match, func(i int) {
		out = append(out, strings.TrimSpace(lines[i]))
	})
	return out
}

// StripAISignoffs removes every Signed-off-by naming an AI tool from s and
// reports how many it removed. It is for a message that keeps another
// sign-off: the caller decides that, because here the tool's line can be the
// only one (hivecommons/hive#26730).
func StripAISignoffs(s string) (string, int) {
	return stripAttribution(s, IsAISignoffLine)
}

// StripAIAttribution removes every AI attribution line from s and reports
// how many it removed. A blank line the removal leaves doubled, or trailing
// at the end, goes with it so no empty trailer block is left behind. Text
// with nothing to remove is returned unchanged.
func StripAIAttribution(s string) (string, int) {
	return stripAttribution(s, IsAIAttributionLine)
}

// StripLaneAttribution is StripAIAttribution for the message of a commit a
// hive lane wrote itself: it also removes a Signed-off-by naming an AI tool.
func StripLaneAttribution(s string) (string, int) {
	return stripAttribution(s, isLaneAttributionLine)
}

func stripAttribution(s string, match func(line string) bool) (string, int) {
	removed := map[int]bool{}
	walkAttributionIndexed(s, match, func(i int) { removed[i] = true })
	if len(removed) == 0 {
		return s, 0
	}
	lines := strings.Split(s, "\n")
	kept := make([]string, 0, len(lines))
	droppedSinceKept := false
	for i, line := range lines {
		if removed[i] {
			droppedSinceKept = true
			continue
		}
		blank := strings.TrimSpace(line) == ""
		if blank && droppedSinceKept && (len(kept) == 0 || strings.TrimSpace(kept[len(kept)-1]) == "") {
			continue
		}
		if !blank {
			droppedSinceKept = false
		}
		kept = append(kept, line)
	}
	if droppedSinceKept {
		// The removal ended the text: drop the blank lines it left behind,
		// then restore the final newline the original had.
		for len(kept) > 0 && strings.TrimSpace(kept[len(kept)-1]) == "" {
			kept = kept[:len(kept)-1]
		}
		if strings.HasSuffix(s, "\n") {
			kept = append(kept, "")
		}
	}
	return strings.Join(kept, "\n"), len(removed)
}

// walkAttributionIndexed calls fn with the index of each line of s that match
// accepts outside fenced code blocks and blockquotes.
func walkAttributionIndexed(s string, match func(line string) bool, fn func(i int)) {
	if !mayHoldAttribution(s) {
		return
	}
	var fenceChar byte
	var fenceLen int
	// Matches inside an open fence are held until the fence closes: a fence
	// that never closes is not a code block, so an unclosed ``` cannot hide
	// the trailers after it.
	var fenced []int
	for i, line := range strings.Split(s, "\n") {
		if fenceChar != 0 {
			if closesFence(line, fenceChar, fenceLen) {
				fenceChar, fenceLen, fenced = 0, 0, nil
				continue
			}
			if !isBlockquote(line) && match(line) {
				fenced = append(fenced, i)
			}
			continue
		}
		if c, n := opensFence(line); c != 0 {
			fenceChar, fenceLen = c, n
			continue
		}
		if isBlockquote(line) {
			continue
		}
		if match(line) {
			fn(i)
		}
	}
	for _, i := range fenced {
		fn(i)
	}
}

// mayHoldAttribution is the cheap pre-check: every matched line kind carries
// one of these words.
func mayHoldAttribution(s string) bool {
	lower := strings.ToLower(s)
	return strings.Contains(lower, "co-authored-by") || strings.Contains(lower, "signed-off-by") || strings.Contains(lower, "generated")
}

// StripAIAttributionJSON removes AI attribution lines, at any depth of a JSON
// document, from the string values stored under a key in keys (Title keys
// are skipped: a title is one line and never a trailer). Every other value is
// preserved. A body that is not JSON, or has nothing to remove, is returned
// unchanged with zero Stats; only a changed body is re-encoded (keys sorted,
// no HTML escaping). Stats.Fields counts the strings changed and
// Stats.Attributions the lines removed.
func StripAIAttributionJSON(body []byte, keys Keys) ([]byte, Stats) {
	if len(keys) == 0 || !mayHoldAttributionJSON(body) {
		return body, Stats{}
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var doc any
	if dec.Decode(&doc) != nil || dec.More() {
		return body, Stats{}
	}
	var st Stats
	doc = rewriteTree(doc, keys, func(s string, kind Kind) string {
		if kind != Prose {
			return s
		}
		clean, n := StripAIAttribution(s)
		if n > 0 {
			st.Fields++
			st.Attributions += n
		}
		return clean
	})
	if st.Fields == 0 {
		return body, Stats{}
	}
	out, err := marshalNoEscape(doc)
	if err != nil {
		return body, Stats{}
	}
	return out, st
}

// mayHoldAttributionJSON is mayHoldAttribution over a raw JSON body, where a
// letter can also arrive as a \u escape.
func mayHoldAttributionJSON(body []byte) bool {
	if bytes.Contains(body, []byte(`\u`)) {
		return true
	}
	return mayHoldAttribution(string(body))
}

// rewriteTree applies fn to every string value (and every string of a string
// array) stored under a key in keys, at any depth of doc.
func rewriteTree(v any, keys Keys, fn func(s string, kind Kind) string) any {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			if kind, ok := keys[k]; ok {
				switch c := child.(type) {
				case string:
					t[k] = fn(c, kind)
					continue
				case []any:
					if allStrings(c) {
						for i, s := range c {
							c[i] = fn(s.(string), kind)
						}
						continue
					}
				}
			}
			t[k] = rewriteTree(child, keys, fn)
		}
		return t
	case []any:
		for i, child := range t {
			t[i] = rewriteTree(child, keys, fn)
		}
		return t
	default:
		return v
	}
}
