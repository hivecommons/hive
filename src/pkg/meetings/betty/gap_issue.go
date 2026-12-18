package betty

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// A knowledge gap, a pipeline defect or a provider outage is filed as a
// GitHub issue the hive's agents resolve. Issues are public, so the text
// that reached the meeting is scrubbed before it is filed: no participant
// names or ids, no raw transcript, no meeting links, no URLs with
// credentials, no emails, phones, tokens or user/host paths, and no
// Discord/Teams/Meet identifiers beyond the platform name. When a redaction
// happened the verbatim question is omitted and the issue asks about its
// topic instead.

// GapIssueLabel is the label every filed gap issue carries. The label is
// applied by name; creating it is the hive operator's job.
const GapIssueLabel = "betty-gap"

// Issue shaping bounds.
const (
	// maxGapIssueQuestionRunes bounds the question in an issue.
	maxGapIssueQuestionRunes = 200
	// maxGapIssueTitleRunes bounds an issue title.
	maxGapIssueTitleRunes = 120
	// maxGapIssueSources bounds the attempted sources listed.
	maxGapIssueSources = 12
	// gapReliabilityWindow buckets provider failures so one outage hour is
	// one issue, not one issue per question.
	gapReliabilityWindow = time.Hour
	// gapIssueRedacted replaces a sensitive match.
	gapIssueRedacted = "[redacted]"
)

// gapRedactionPatterns are scrubbed from any text that reaches an issue.
var (
	gapEmailRE   = regexp.MustCompile(`(?i)[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	gapURLRE     = regexp.MustCompile(`(?i)\b(?:https?|ftp)://[^\s<>"']+`)
	gapMentionRE = regexp.MustCompile(`(^|[\s(])@[A-Za-z0-9][A-Za-z0-9_-]*`)
	gapTokenRE   = regexp.MustCompile(`(?i)\b(?:ghp_|gho_|ghs_|github_pat_|xox[baprs]-|sk-|AKIA)[A-Za-z0-9_\-]{6,}`)
	gapPathRE    = regexp.MustCompile(`(?i)(?:/Users/|/home/|/var/|[A-Z]:\\Users\\)[^\s]+`)
	gapPhoneRE   = regexp.MustCompile(`\+?\b(?:\d[\s.\-]?){9,}\d\b`)
	gapSecretRE  = regexp.MustCompile(`(?i)\b(?:password|passwd|token|secret|api[_-]?key)\s*[:=]\s*\S+`)
)

// scrubGapText redacts sensitive patterns and reports whether any match was
// replaced, so the caller can fall back to a topic-only issue.
func scrubGapText(s string) (string, bool) {
	s = strings.Join(strings.Fields(s), " ")
	redacted := false
	replace := func(re *regexp.Regexp, repl string) {
		if re.MatchString(s) {
			s = re.ReplaceAllString(s, repl)
			redacted = true
		}
	}
	replace(gapEmailRE, gapIssueRedacted)
	replace(gapURLRE, gapIssueRedacted)
	replace(gapMentionRE, "$1"+gapIssueRedacted)
	replace(gapTokenRE, gapIssueRedacted)
	replace(gapPathRE, gapIssueRedacted)
	replace(gapPhoneRE, gapIssueRedacted)
	replace(gapSecretRE, gapIssueRedacted)
	return s, redacted
}

// SanitizeGapText is scrubbed, whitespace-collapsed text bounded for an
// issue. It is exported so the filer and tests share one scrubber.
func SanitizeGapText(s string) string {
	out, _ := scrubGapText(s)
	return clip(out, maxGapIssueQuestionRunes)
}

// gapQuestionForIssue is the question as it may appear on a public issue.
// A redaction drops the verbatim text and asks about the topic instead.
func gapQuestionForIssue(g Gap) string {
	scrubbed, redacted := scrubGapText(g.Question)
	if redacted || strings.TrimSpace(scrubbed) == "" {
		return "a question about " + genericGapTopic(g)
	}
	return clip(scrubbed, maxGapIssueQuestionRunes)
}

func genericGapTopic(g Gap) string {
	if t := SanitizeGapText(g.Topic); t != "" {
		return t
	}
	if i := strings.TrimSpace(g.Intent); i != "" {
		return i
	}
	return "an unspecified topic"
}

// GapIssueKind is the kind of work an issue asks for: a knowledge entry, a
// pipeline fix, a provider reliability fix, or an observed improvement (not
// filed as a gap).
func GapIssueKind(g Gap) string {
	switch g.Reason {
	case ReasonResearchTruncated:
		return "pipeline"
	case ReasonProviderFailure:
		return "reliability"
	case ReasonDirectSourceDefect, ReasonHedgeMisuse:
		return "observed"
	default:
		return "knowledge"
	}
}

// GapIssueTitle is the issue title. It is stable for the same theme, so the
// issue creator's exact-title dedupe keeps one open issue per gap.
func GapIssueTitle(g Gap) string {
	switch GapIssueKind(g) {
	case "pipeline":
		topic := g.Topic
		if strings.TrimSpace(topic) == "" {
			topic = "meeting answer"
		}
		return clip("betty-pipeline: "+string(g.Reason)+": "+topic, maxGapIssueTitleRunes)
	case "reliability":
		return clip("betty-reliability: "+SanitizeGapText(g.Question), maxGapIssueTitleRunes)
	default:
		return clip("betty-gap: "+gapQuestionForIssue(g), maxGapIssueTitleRunes)
	}
}

// GapIssueBody is the sanitized body of the issue that closes a gap. It
// carries enough evidence (the attempted sources and their outcomes) for a
// fix agent to act without re-triaging, and nothing that identifies a
// participant, a meeting platform channel or a raw transcript.
func GapIssueBody(g Gap) string {
	var b strings.Builder
	switch GapIssueKind(g) {
	case "pipeline":
		fmt.Fprintf(&b, "The meeting attendee's research pipeline returned no usable answer (defect class: %s). Fix the pipeline, not the knowledge.\n\n", g.Reason)
	case "reliability":
		b.WriteString("The meeting attendee could not answer because the meetings model provider failed (a rate limit, a timeout or a transport error). One issue is opened per provider outage window; further failures in the same window are counted here rather than opening more issues.\n\n")
	default:
		b.WriteString("The meeting attendee could not answer a meeting question from anything the hive knows. Add the missing knowledge from an authoritative source (a documentation entry, a direct-source addition, or an FAQ); do not guess.\n\n")
	}
	if GapIssueKind(g) == "reliability" {
		fmt.Fprintf(&b, "Provider window: %s\n", SanitizeGapText(g.Question))
	} else {
		fmt.Fprintf(&b, "Question: %s\n", gapQuestionForIssue(g))
	}
	if g.Topic != "" {
		fmt.Fprintf(&b, "Topic: %s\n", SanitizeGapText(g.Topic))
	}
	fmt.Fprintf(&b, "Reason: %s\n", g.Reason)
	if g.HiveID != "" {
		fmt.Fprintf(&b, "Hive: %s\n", SanitizeGapText(g.HiveID))
	}
	if g.Platform != "" {
		fmt.Fprintf(&b, "Platform: %s\n", SanitizeGapText(g.Platform))
	}
	if g.Kind != "" {
		fmt.Fprintf(&b, "Kind: %s\n", g.Kind)
	}
	if g.Seen > 1 {
		fmt.Fprintf(&b, "Seen: %d times\n", g.Seen)
	}
	if !g.FirstSeen.IsZero() {
		fmt.Fprintf(&b, "First seen: %s\n", g.FirstSeen.UTC().Format(time.RFC3339))
	}
	if !g.LastSeen.IsZero() {
		fmt.Fprintf(&b, "Last seen: %s\n", g.LastSeen.UTC().Format(time.RFC3339))
	}
	if len(g.Sources) > 0 {
		b.WriteString("\nAttempted sources:\n")
		for i, s := range g.Sources {
			if i == maxGapIssueSources {
				break
			}
			fmt.Fprintf(&b, "- %s: %s (%d hits)\n", SanitizeGapText(s.Source), s.Outcome, s.Hits)
		}
	}
	b.WriteString("\nRecorded automatically by the meeting attendee. This gap closes when this issue closes.")
	return b.String()
}

// GapSeenNote is the comment posted when a filed gap is seen again. It
// carries the count and the attempted sources, never the question text.
func GapSeenNote(g Gap) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Seen again: %d times, most recently %s.\n", g.Seen, g.LastSeen.UTC().Format(time.RFC3339))
	if len(g.Sources) > 0 {
		b.WriteString("Attempted sources this time:\n")
		for i, s := range g.Sources {
			if i == maxGapIssueSources {
				break
			}
			fmt.Fprintf(&b, "- %s: %s (%d hits)\n", SanitizeGapText(s.Source), s.Outcome, s.Hits)
		}
	}
	return b.String()
}

// Research markers. A summary that says it was cut off is a pipeline
// defect; one that says it found nothing is a knowledge gap.
var (
	researchTruncatedMarkers = []string{
		"cut off", "truncated", "incomplete", "usable answer", "summary came through cut", "came through cut",
	}
	researchNoAnswerMarkers = []string{
		"wasn't able to find", "was not able to find", "weren't able to find", "not able to find",
		"couldn't find", "could not find", "doesn't actually address", "does not actually address",
		"no real answer", "there is no answer", "no information",
	}
)

// researchResultGapReason classifies a research result: the research
// agent's structured truncation flag wins, and only an unflagged result falls
// back to classifying its summary's text (researchGapReason).
func researchResultGapReason(res ResearchResult) GapReason {
	if res.Truncated {
		return ReasonResearchTruncated
	}
	return researchGapReason(res.Summary)
}

// researchGapReason classifies a research follow-up's text, the fallback for
// a result with no structured truncation flag: a truncated summary is
// a pipeline defect, a "found nothing" summary is a knowledge gap, and a
// usable summary is no gap at all.
func researchGapReason(summary string) GapReason {
	s := strings.ToLower(strings.TrimSpace(summary))
	if s == "" {
		return ReasonResearchTruncated
	}
	for _, m := range researchTruncatedMarkers {
		if strings.Contains(s, m) {
			return ReasonResearchTruncated
		}
	}
	for _, m := range researchNoAnswerMarkers {
		if strings.Contains(s, m) {
			return ReasonNoSource
		}
	}
	return ""
}

// unsureHeadRunes is how much of an answer is checked for an unsure hedge.
const unsureHeadRunes = 60

// hasUnsurePhrase reports whether text opens with an unsure hedge
// ("I'm not sure, but ..."), the hedge-misuse signal.
func hasUnsurePhrase(text string) bool {
	head := strings.ToLower(strings.TrimSpace(text))
	if r := []rune(head); len(r) > unsureHeadRunes {
		head = string(r[:unsureHeadRunes])
	}
	for _, p := range unsurePhrases {
		if strings.Contains(head, p) {
			return true
		}
	}
	return false
}

// usStateAbbrevs expands a two-letter US state so a weather question's
// region can be compared with the resolved snippet's title.
var usStateAbbrevs = map[string]string{
	"al": "alabama", "ak": "alaska", "az": "arizona", "ar": "arkansas", "ca": "california",
	"co": "colorado", "ct": "connecticut", "de": "delaware", "fl": "florida", "ga": "georgia",
	"hi": "hawaii", "id": "idaho", "il": "illinois", "in": "indiana", "ia": "iowa",
	"ks": "kansas", "ky": "kentucky", "la": "louisiana", "me": "maine", "md": "maryland",
	"ma": "massachusetts", "mi": "michigan", "mn": "minnesota", "ms": "mississippi", "mo": "missouri",
	"mt": "montana", "ne": "nebraska", "nv": "nevada", "nh": "new hampshire", "nj": "new jersey",
	"nm": "new mexico", "ny": "new york", "nc": "north carolina", "nd": "north dakota", "oh": "ohio",
	"ok": "oklahoma", "or": "oregon", "pa": "pennsylvania", "ri": "rhode island", "sc": "south carolina",
	"sd": "south dakota", "tn": "tennessee", "tx": "texas", "ut": "utah", "vt": "vermont",
	"va": "virginia", "wa": "washington", "wv": "west virginia", "wi": "wisconsin", "wy": "wyoming",
}

// weatherQuestionRegion is the US state a weather question names, expanded
// to its full name: the last word or two of the place, or the tail after a
// comma. splitRegion only matches full state names, so "carmel ny" needs
// the postal-code table here.
func weatherQuestionRegion(place string) string {
	place = strings.ToLower(strings.TrimSpace(place))
	if i := strings.LastIndex(place, ","); i > 0 {
		tail := strings.TrimSpace(place[i+1:])
		if full, ok := usStateAbbrevs[tail]; ok {
			return full
		}
		if _, ok := usStates[tail]; ok {
			return tail
		}
	}
	words := strings.Fields(strings.ReplaceAll(place, ",", " "))
	if len(words) >= 2 {
		two := words[len(words)-2] + " " + words[len(words)-1]
		if _, ok := usStates[two]; ok {
			return two
		}
	}
	if len(words) >= 1 {
		last := words[len(words)-1]
		if full, ok := usStateAbbrevs[last]; ok {
			return full
		}
		if _, ok := usStates[last]; ok {
			return last
		}
	}
	return ""
}

// weatherLocationMismatch reports whether a weather question named a region
// the resolved weather snippet is not in (for example "Carmel ny" resolved
// to Carmel, Indiana): a direct-source defect, recorded but not filed as a
// knowledge gap.
func weatherLocationMismatch(question string, snips []Snippet) bool {
	place, ok := weatherPlace(cleanQuery(question).Query)
	if !ok || place == "" {
		return false
	}
	region := weatherQuestionRegion(place)
	if region == "" {
		return false
	}
	for _, s := range snips {
		if s.Source == SourceOpenMeteo || s.Source == SourceNWS {
			return !strings.Contains(strings.ToLower(s.Title), region)
		}
	}
	return false
}
