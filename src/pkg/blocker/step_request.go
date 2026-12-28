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
	return stepRequestRE.ReplaceAllString(text, " ")
}

func requestable(step HiveStep) bool {
	for _, k := range RequestableSteps {
		if k == step {
			return true
		}
	}
	return false
}

// The phrasings workers use for a step they may not take themselves.
var (
	rerunPhraseRe  = regexp.MustCompile(`(?i)\bre-?(?:run|start|trigger|kick)\w*\b[^.\n]{0,40}\b(?:ci|check|checks|job|jobs|workflow|workflows|pipeline|build)\b|\b(?:ci|check|checks|job|jobs|workflow|workflows|pipeline|build)\b[^.\n]{0,40}\bre-?(?:run|start|trigger)\w*\b|\bneeds? a re-?run\b|\b/retest\b`)
	rebasePhraseRe = regexp.MustCompile(`(?i)\brebas(?:e|ed|ing)\b|\bupdate(?:d)? (?:the branch )?(?:from|with|onto) (?:its |the )?base\b|\bmerge (?:the )?base (?:branch )?in\b`)
	openPRPhraseRe = regexp.MustCompile(`(?i)\b(?:open|create)\w* (?:the|a) pull request\b[^.\n]{0,40}\b(?:branch|pushed)\b|\bbranch (?:is )?pushed\b[^.\n]{0,60}\b(?:no|cannot open|could not open) (?:a |the )?pull request\b|\bclaim is not live\b`)
)

// personOnlyRe matches what only a person can physically do. A report that
// mentions one of these is left a person's even when it also mentions a step.
var personOnlyRe = regexp.MustCompile(`(?i)\bsecrets?\b|\bcertificates?\b|\bcredentials?\b|\btoken\b|\bapi key\b|\bpassword\b|\breal call\b|\bsign(?:ing)? in\b|\bsubmit\w* (?:it )?to\b|\bapprove the (?:workflow )?run\b|\ballow (?:the )?(?:workflow )?run\b`)

// HiveStepFor reads a worker's free-text block or owner-action reason
// ("a maintainer must rerun ci on GitHub") into the automatic step it asks
// for. ok is false when the text asks for nothing the hive does itself, or
// names something only a person can physically do.
func HiveStepFor(text string) (HiveStep, bool) {
	if step, _, ok := ParseStepRequest(text); ok {
		return step, true
	}
	if strings.TrimSpace(text) == "" || personOnlyRe.MatchString(text) {
		return "", false
	}
	switch {
	case rerunPhraseRe.MatchString(text):
		return HiveStepRerunCI, true
	case rebasePhraseRe.MatchString(text):
		return HiveStepRebase, true
	case openPRPhraseRe.MatchString(text):
		return HiveStepOpenPRFromBranch, true
	}
	return "", false
}
