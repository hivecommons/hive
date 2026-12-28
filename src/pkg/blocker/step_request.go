package blocker

import (
	"regexp"
	"strings"
)

// A worker's report that "X needs to be done and I am not allowed to do it",
// where X is one of the hive's own automatic steps, is not a blocker and not
// an owner action: the hive has the permission the worker's session lacks
// and takes the step itself (hivecommons/hive#27719). This file reads such a
// report into the step it asks for.
//
// A worker should not have to rely on wording. StepRequestMarker is the
// structured way to ask; HiveStepFor reads the phrasings workers use today.

// HiveStep names one of the hive's own automatic steps, as a worker's report
// or an owner-action reason words it. The constants below are the whole set
// of steps a worker may ask the hive to take for it.
type HiveStep string

const (
	// HiveStepRerunCI re-runs a failed, cancelled or timed-out job on a
	// head (a worker's session is regularly refused the re-run write).
	HiveStepRerunCI HiveStep = "rerun-ci"
	// HiveStepRebase updates a head from its base branch.
	HiveStepRebase HiveStep = "rebase"
	// HiveStepOpenPRFromBranch opens the pull request for a branch a
	// worker pushed but could not open a pull request for.
	HiveStepOpenPRFromBranch HiveStep = "open-pr-from-branch"
	// HiveStepRedispatch offers the item to a worker that has the
	// permission this one lacked.
	HiveStepRedispatch HiveStep = "redispatch"
)

// RequestableSteps is the closed set of steps a worker may ask the hive to
// take for it, in display order.
var RequestableSteps = []HiveStep{HiveStepRerunCI, HiveStepRebase, HiveStepOpenPRFromBranch, HiveStepRedispatch}

// stepRequestRe matches `<!-- hive:request step=<kind> ... -->`.
var stepRequestRe = regexp.MustCompile(`<!--\s*hive:request\s+step=([a-z-]+)([^>]*?)-->`)

// stepRequestArgRe matches one ` key=value` of a step request.
var stepRequestArgRe = regexp.MustCompile(`([a-z_]+)=([^\s>]+)`)

// StepRequestMarker is the hidden marker a worker leaves to ask the hive for
// a step: StepRequestMarker(HiveStepRerunCI, "run", "123") is
// `<!-- hive:request step=rerun-ci run=123 -->`. args are key, value pairs.
func StepRequestMarker(step HiveStep, args ...string) string {
	var b strings.Builder
	b.WriteString("<!-- hive:request step=" + string(step))
	for i := 0; i+1 < len(args); i += 2 {
		b.WriteString(" " + args[i] + "=" + args[i+1])
	}
	b.WriteString(" -->")
	return b.String()
}

// ParseStepRequest reads the first step request marker in text. ok is false
// when there is none or it names a step a worker may not ask for.
func ParseStepRequest(text string) (step HiveStep, args map[string]string, ok bool) {
	m := stepRequestRe.FindStringSubmatch(text)
	if m == nil {
		return "", nil, false
	}
	step = HiveStep(m[1])
	if !requestable(step) {
		return "", nil, false
	}
	args = map[string]string{}
	for _, kv := range stepRequestArgRe.FindAllStringSubmatch(m[2], -1) {
		args[kv[1]] = kv[2]
	}
	return step, args, true
}

// HasStepRequest reports whether text carries a step request marker, of a
// requestable step or not. A reader that acts on a marker an untrusted author
// could write uses this to tell whose marker it is reading.
func HasStepRequest(text string) bool {
	return stepRequestRe.MatchString(text)
}

// StripStepRequests removes every step request marker from text. The rest of
// the text stays: only the ask itself is dropped.
func StripStepRequests(text string) string {
	return stepRequestRe.ReplaceAllString(text, " ")
}

func requestable(step HiveStep) bool {
	for _, k := range RequestableSteps {
		if k == step {
			return true
		}
	}
	return false
}

// The phrasings workers use for a step they may not take themselves. Each is
// matched against the whole text: the step must be all the report asks for. A
// report that merely mentions one ("I rebased; a maintainer must decide on
// the OWNERS change") asks for something else and stays a person's. Keep the
// pieces in sync with HIVE_STEP_* in bin/contributor-relay.js.
const (
	stepActorPart  = `(?:(?:(?:a|an|the|some) )?(?:maintainer|person|owner|human|hive|someone|somebody) (?:must|has to|needs to|should) |please )?`
	stepRunPart    = `(?:(?:the|failed|failing|cancelled|canceled|timed-out|live) )*(?:ci|checks?|jobs?|workflows?(?: runs?)?|pipelines?|builds?)`
	stepNeedsPart  = `(?:must|needs? to|has to|have to|should) be `
	stepHeadPart   = `(?:the |this )?(?:branch|pull request|head)`
	stepBasePart   = `(?:from|with|onto|on) (?:its |the )?base(?: branch)?`
	stepBeforePart = `(?:` + stepRunPart + ` (?:failed|timed out|was cancelled|was canceled)(?: once)?[;:,.] (?:and )?|the hive claim is not live[;:,.] )?`
	stepAfterPart  = `(?: on (?:github|the pull request|this pull request|#\d+))?` +
		`(?:,? (?:and|but) (?:i|my session|this session) (?:may not|cannot|can't|could not|am not allowed to|is not allowed to) (?:push|do it|do that|re-?run it|re-?run them|rebase it))?[.!]?`

	rerunAsk = stepActorPart + `re-?(?:run|start|trigger|kick) ` + stepRunPart +
		`|` + stepRunPart + ` ` + stepNeedsPart + `re-?(?:run|started|triggered|kicked)` +
		`|(?:` + stepRunPart + ` )?needs? a re-?run` +
		`|(?:` + stepActorPart + `(?:post|comment) )?/retest`
	rebaseAsk = stepActorPart + `rebase ` + stepHeadPart + `(?: ` + stepBasePart + `)?` +
		`|` + stepHeadPart + ` ` + stepNeedsPart + `(?:rebased(?: ` + stepBasePart + `)?|updated ` + stepBasePart + `)` +
		`|` + stepActorPart + `update (?:` + stepHeadPart + ` )?` + stepBasePart +
		`|` + stepActorPart + `merge (?:the )?base (?:branch )?in`
	openPRAsk = stepActorPart + `(?:open|create) (?:the|a) pull request (?:from|for) (?:the|my) (?:pushed )?branch` +
		`|(?:the|my) branch (?:is|was) pushed,? (?:and|but) (?:i )?(?:cannot|could not|may not) open (?:the|a) pull request`
)

func wholeAsk(ask string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)^` + stepBeforePart + `(?:` + ask + `)` + stepAfterPart + `$`)
}

var (
	rerunAskRe  = wholeAsk(rerunAsk)
	rebaseAskRe = wholeAsk(rebaseAsk)
	openPRAskRe = wholeAsk(openPRAsk)
)

// personOnlyRe matches what only a person can physically do or decide. A
// report that mentions one of these is left a person's even when it also
// mentions a step or carries a step request marker.
var personOnlyRe = regexp.MustCompile(`(?i)\bsecrets?\b|\bcertificates?\b|\bcredentials?\b|\btoken\b|\bapi key\b|\bpassword\b|\breal call\b|\bsign(?:ing)? in\b|\bsubmit\w* (?:it )?to\b|\bapprove the (?:workflow )?run\b|\ballow (?:the )?(?:workflow )?run\b|\bdecid(?:e|es|ing)\b|\bdecisions?\b`)

// NamesPersonOnly reports whether text asks for something only a person can
// do. Step request markers in it are not read: a branch name is not an ask.
func NamesPersonOnly(text string) bool {
	return personOnlyRe.MatchString(StripStepRequests(text))
}

// HiveStepFor reads a worker's free-text block or owner-action reason
// ("a maintainer must rerun ci on GitHub") into the automatic step it asks
// for. ok is false when the text asks for nothing the hive does itself, asks
// for anything besides the step, or names something only a person can do; that
// refusal also wins over a step request marker in the text.
func HiveStepFor(text string) (HiveStep, bool) {
	if NamesPersonOnly(text) {
		return "", false
	}
	if step, _, ok := ParseStepRequest(text); ok {
		return step, true
	}
	text = strings.Join(strings.Fields(text), " ")
	switch {
	case rerunAskRe.MatchString(text):
		return HiveStepRerunCI, true
	case rebaseAskRe.MatchString(text):
		return HiveStepRebase, true
	case openPRAskRe.MatchString(text):
		return HiveStepOpenPRFromBranch, true
	}
	return "", false
}
