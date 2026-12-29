package prosefilter

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"slices"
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
//   - a Co-authored-by, Assisted-by or Generated-by trailer whose name or
//     address identifies an AI tool
//     (aiCoauthorAddresses, aiCoauthorLogins, or a name read as a whole by
//     aiNameKindOf); a human co-author, including one whose first name is
//     Claude or who works at an AI vendor, is kept;
//   - a line that is only a footer crediting an AI tool ("Generated with
//     <AI tool>" and the like): the line is the footer alone
//     (an optional emoji, Markdown link or "This commit was"), never a
//     sentence that says more than that.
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
// TestShellAITrailerTwinIsExhaustive compares every list and fails when the two
// disagree.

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

// The words an AI tool's name is read from (hivecommons/hive#28004). Every
// word of a name must be one of these or a version, so one word never makes a
// person a tool ("Claude Dupont", "Gemini Rossi").
var (
	// aiToolWordRE is a word that names a tool wherever it stands in such a
	// name ("GPT-5 via Codex CLI").
	aiToolWordRE = regexp.MustCompile(`^(anthropic|copilot|codex|openai|(chat)?gpt[0-9a-z.]*|gemini|cursor|aider|goose|opencode|claudecode|cline|codewhale|grok|kiro|litellm|openclaw|openhands|qwen[0-9.]*|windsurf)$`)
	// aiVersionRE is a version or a model number: 5, 5.5, v2, 4o, 1m, o3.
	aiVersionRE = regexp.MustCompile(`^(v?[0-9]+(\.[0-9]+)*[a-z]?|o[0-9]+)$`)
	// aiGivenNames are tool names that are also given names. Alone beside an
	// address they are a person ("Claude <claude@example.com>").
	aiGivenNames = wordSet("claude devin jules")
	// aiProductWords beside a given name mean the tool, address or not.
	aiProductWords = wordSet("code cli ai agent assistant opus sonnet haiku fable instant")
	// aiFillerWords say nothing alone but may stand in a tool's name.
	aiFillerWords = wordSet("assist bot app chat desktop web model llm github google microsoft amazon aws " +
		"pro flash ultra nano mini max turbo preview latest low medium high xhigh thinking reasoning sol swe " +
		"coding developer action actions autofix powered a an and by in the using via with")

	// aiToolPairs are word pairs that name a tool only together ("Amazon Q"):
	// neither word alone does, so the pair is matched as one unit. The shell
	// twin (bin/lib/ai-trailers.sh) reads the same pairs.
	aiToolPairs = map[string]bool{"amazon q": true}

	// aiNameLinkRE and aiNameURLRE are a Markdown link's target and a bare
	// URL, which say nothing about the name.
	aiNameLinkRE = regexp.MustCompile(`\]\([^)]*\)`)
	aiNameURLRE  = regexp.MustCompile(`(?i)https?://[^\s)]*`)
	// aiNameSeparators stand between the words of a name.
	aiNameSeparators = strings.NewReplacer("🤖", " ", "(", " ", ")", " ", "[", " ", "]", " ", "{", " ", "}", " ",
		"/", " ", ",", " ", ":", " ", ";", " ", "+", " ", "_", " ", "-", " ", "*", " ", "|", " ", "&", " ", "@", " ")
)

func wordSet(words string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(words) {
		set[w] = true
	}
	return set
}

// aiNameKind is what a trailer name, read as a whole, stands for.
type aiNameKind int

const (
	aiNameNone  aiNameKind = iota // a person, or no tool at all
	aiNameGiven                   // a tool name that is also a given name, alone
	aiNameTool
)

func aiNameKindOf(name string) aiNameKind {
	name = aiNameURLRE.ReplaceAllString(aiNameLinkRE.ReplaceAllString(name, " "), " ")
	var given, tool, product bool
	prev := ""
	for _, word := range strings.Fields(aiNameSeparators.Replace(strings.ToLower(name))) {
		word = strings.TrimRight(word, ".")
		switch {
		case word == "":
			continue
		case aiToolWordRE.MatchString(word), aiToolPairs[prev+" "+word]:
			tool = true
		case aiGivenNames[word]:
			given = true
		case aiVersionRE.MatchString(word), aiProductWords[word]:
			product = true
		case !aiFillerWords[word]:
			return aiNameNone
		}
		prev = word
	}
	switch {
	case tool, given && product:
		return aiNameTool
	case given:
		return aiNameGiven
	}
	return aiNameNone
}

var (
	// creditTrailerRE matches a trailer that credits somebody, capturing its
	// kind and the identity. The address is optional: a model also writes the
	// bare "Co-Authored-By: Claude Code" (hivecommons/hive#26730).
	creditTrailerRE = regexp.MustCompile(`(?i)^\s*(co-?authored|assisted|generated)[- ]by\s*:(.*)$`)
	// signoffTrailerRE matches one Signed-off-by trailer line, capturing the
	// identity.
	signoffTrailerRE = regexp.MustCompile(`(?i)^\s*signed-off-by\s*:(.*)$`)
	// identityAddressRE is the first address of an identity.
	identityAddressRE = regexp.MustCompile(`<([^<>]*)>`)
	// claudeProductRE matches a name that starts as a Claude product, whatever
	// follows, such as "Claude Opus 5.5 running overnight".
	claudeProductRE = regexp.MustCompile(`(?i)^claude\s+(code|opus|sonnet|haiku|fable|instant)\b`)
	// footerRE matches a "Generated with <AI tool>" footer line, with or
	// without a leading emoji, a Markdown link or "This commit was", capturing
	// the verb and what follows. A quoted line is not one.
	footerRE = regexp.MustCompile("(?i)^[^\\pL\\pN`\">]*(?:(?:this|the)\\s+(?:commit|change|patch|code|message|pr|pull\\s+request)\\s+(?:was|is)\\s+)?(generated|created|made|written|built|authored)\\s+(?:with|by|using|via)\\s+(.*)$")
)

// IsAIAttributionLine reports whether line is a Co-authored-by, Assisted-by or
// Generated-by trailer naming an AI tool, or a "Generated with <AI tool>"
// footer.
func IsAIAttributionLine(line string) bool {
	line = strings.TrimSpace(line)
	if m := creditTrailerRE.FindStringSubmatch(line); m != nil {
		name, email := splitIdentity(m[2])
		if isAICoauthor(name, email) {
			return true
		}
		// People do not credit each other with the other two trailers, so
		// "Claude" there is the tool even with an address.
		return !strings.HasPrefix(strings.ToLower(m[1]), "co") && strings.EqualFold(name, "claude")
	}
	if m := footerRE.FindStringSubmatch(line); m != nil {
		name, email := splitIdentity(m[2])
		switch aiNameKindOf(name) {
		case aiNameTool:
			return true
		case aiNameGiven:
			// "Written by Claude" can be a person; "Generated with Claude"
			// is not.
			return strings.EqualFold(m[1], "generated") && (!strings.Contains(email, "@") || isAIAddress(email))
		}
		return isAIAddress(email)
	}
	return false
}

// splitIdentity splits "<name> <<email>>" into its name and address; the
// address is optional.
func splitIdentity(identity string) (name, email string) {
	if at := identityAddressRE.FindStringSubmatchIndex(identity); at != nil {
		email = strings.TrimSpace(identity[at[2]:at[3]])
		identity = identity[:at[0]] + " " + identity[at[1]:]
	}
	return strings.TrimSpace(identity), email
}

// isLaneAttributionLine is IsAIAttributionLine plus a Signed-off-by naming an
// AI tool. A tool cannot certify the DCO, and a lane's commit carries the
// lane's own sign-off, so removing the tool's loses nothing. It is not used on
// other people's commits or on squash messages, where that line can be the
// only sign-off.
func isLaneAttributionLine(line string) bool {
	if signoffTrailerRE.MatchString(strings.TrimSpace(line)) {
		return IsAISignoffLine(line)
	}
	return IsAIAttributionLine(line)
}

func isAICoauthor(name, email string) bool {
	name = strings.TrimSpace(name)
	kind := aiNameKindOf(name)
	if kind == aiNameTool || claudeProductRE.MatchString(name) {
		return true
	}
	if !strings.Contains(email, "@") {
		// A person's credit carries an address, so a given name without one is
		// the tool.
		return kind == aiNameGiven
	}
	return isAIAddress(email)
}

// isAIAddress reports whether email is a tool's own address or the GitHub
// noreply address of a tool's account.
func isAIAddress(email string) bool {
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
// whose name holds a tool's word, is never matched. The line is trimmed
// first: callers hand it the raw match of a multiline "find all" regex, whose
// last line can keep the newline the match drank (a sign-off followed by a
// blank line), and `$` alone would refuse that.
func IsAISignoffLine(line string) bool {
	line = strings.TrimSpace(line)
	m := signoffTrailerRE.FindStringSubmatch(line)
	if m == nil {
		return false
	}
	return isAICoauthor(splitIdentity(m[1]))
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

// attributionWords holds one word of every line creditTrailerRE, footerRE and
// signoffTrailerRE can match. A word added to one of those patterns has to be
// added here too, or the strip functions never look at the line
// (hivecommons/hive#28004); TestAICreditLineTableStrips holds them together.
var attributionWords = []string{"authored", "assisted", "generated", "created", "made", "written", "built", "signed-off-by"}

// mayHoldAttribution is the cheap pre-check: every matched line kind carries
// one of attributionWords.
func mayHoldAttribution(s string) bool {
	lower := strings.ToLower(s)
	return slices.ContainsFunc(attributionWords, func(word string) bool { return strings.Contains(lower, word) })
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
