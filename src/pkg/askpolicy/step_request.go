package askpolicy

import (
	"regexp"
	"strings"
)

// A worker that reports "X needs to be done and I am not allowed to do it",
// where X is one of the hive's own automatic steps, has not found a block and
// has not found something only a person can do: the hive has the permission
// the worker's session lacks and takes the step itself
// (hivecommons/hive#27691). This file reads such a report into the step.
//
// A worker should not have to rely on wording. StepRequestMarker is the
// structured way to ask; HiveStepFor reads the phrasings workers use today.

// stepRequestRe matches `<!-- hive:request step=<kind> ... -->`.
var stepRequestRe = regexp.MustCompile(`<!--\s*hive:request\s+step=([a-z-]+)([^>]*?)-->`)

// stepRequestArgRe matches one ` key=value` of a step request.
var stepRequestArgRe = regexp.MustCompile(`([a-z_]+)=([^\s>]+)`)

// requestableSteps are the steps a worker may ask the hive to take for it.
var requestableSteps = []StepKind{StepRerunCI, StepRebase, StepOpenPRFromBranch, StepRedispatch}

// StepRequestMarker is the hidden marker a worker leaves to ask the hive for
// a step: StepRequestMarker(StepRerunCI, "run", "123") is
// `<!-- hive:request step=rerun-ci run=123 -->`. args are key, value pairs.
func StepRequestMarker(step StepKind, args ...string) string {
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
func ParseStepRequest(text string) (step StepKind, args map[string]string, ok bool) {
	m := stepRequestRe.FindStringSubmatch(text)
	if m == nil {
		return "", nil, false
	}
	step = StepKind(m[1])
	if !requestable(step) {
		return "", nil, false
	}
	args = map[string]string{}
	for _, kv := range stepRequestArgRe.FindAllStringSubmatch(m[2], -1) {
		args[kv[1]] = kv[2]
	}
	return step, args, true
}

func requestable(step StepKind) bool {
	for _, k := range requestableSteps {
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
func HiveStepFor(text string) (StepKind, bool) {
	if step, _, ok := ParseStepRequest(text); ok {
		return step, true
	}
	if strings.TrimSpace(text) == "" || personOnlyRe.MatchString(text) {
		return "", false
	}
	switch {
	case rerunPhraseRe.MatchString(text):
		return StepRerunCI, true
	case rebasePhraseRe.MatchString(text):
		return StepRebase, true
	case openPRPhraseRe.MatchString(text):
		return StepOpenPRFromBranch, true
	}
	return "", false
}
