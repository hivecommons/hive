package github

import (
	"regexp"
	"slices"
	"strings"
)

// needsHumanRefusalRE is the sentence native-queue-policy refuses a held pull
// request with (.github/scripts/native-queue-policy.cjs, ineligibleReason and
// assertEligible). It names every label that blocks the pull request.
var needsHumanRefusalRE = regexp.MustCompile(`is held by label ([^;]+); not eligible for admission`)

// RedOnlyForNeedsHuman reports whether check is native-queue-policy and red for
// no reason but the needs-human label. It is read from evidence, never from the
// name alone: the label is on now, and every failure message read for the check
// says that the pull request is held by needs-human and by no other label. A
// check whose message was not read, or gives any other reason (a failed
// provider, a draft, another label), counts as red (hivecommons/hive#28170).
//
// HeldPolicyChecks is the older rule, which goes by the label and the name.
func (p PullRequest) RedOnlyForNeedsHuman(check string) bool {
	if !IsHeldPolicyCheck(p.Labels, check) {
		return false
	}
	// CIFailureAnnotations has the failure messages alone, and is not persisted:
	// on a restored listing the excerpt is what is left.
	evidence := p.CIFailureAnnotations
	if strings.TrimSpace(evidence) == "" {
		evidence = p.CIFailureExcerpt
	}
	held := false
	for _, line := range strings.Split(evidence, "\n") {
		msg, ok := strings.CutPrefix(strings.TrimSpace(line), check+": ")
		if !ok {
			continue
		}
		m := needsHumanRefusalRE.FindStringSubmatch(msg)
		if m == nil || !strings.EqualFold(strings.TrimSpace(m[1]), issueNeedsHumanLabel) {
			return false
		}
		held = true
	}
	return held
}

// WithoutNeedsHumanRed is p without the check that only needs-human keeps red
// (RedOnlyForNeedsHuman) in its failing checks, its base-red checks and its
// required set: how p would read if the label were off and nothing else changed.
// p itself is not changed, and it is returned as it is when no check qualifies.
func (p PullRequest) WithoutNeedsHumanRed() PullRequest {
	if !slices.ContainsFunc(p.FailingChecks, p.RedOnlyForNeedsHuman) {
		return p
	}
	out := p
	drop := func(names []string) []string {
		var rest []string
		for _, name := range names {
			if !p.RedOnlyForNeedsHuman(name) {
				rest = append(rest, name)
			}
		}
		return rest
	}
	out.FailingChecks, out.BaseRedChecks = drop(p.FailingChecks), drop(p.BaseRedChecks)
	if len(p.FailingCheckRunIDs) == len(p.FailingChecks) {
		out.FailingCheckRunIDs = nil
		for i, name := range p.FailingChecks {
			if !p.RedOnlyForNeedsHuman(name) {
				out.FailingCheckRunIDs = append(out.FailingCheckRunIDs, p.FailingCheckRunIDs[i])
			}
		}
	}
	if p.Protection != nil {
		facts := *p.Protection
		facts.FailingRequiredChecks = drop(facts.FailingRequiredChecks)
		out.Protection = &facts
	}
	if p.CIActivity != nil {
		activity := *p.CIActivity
		activity.Required = drop(activity.Required)
		out.CIActivity = &activity
	}
	return out
}
