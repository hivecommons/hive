package delegatedecision

import "strings"

// How a comment that leaves the step to the owner opens. OwnerStep and
// KeptParkComment read them back.
const (
	recommendLead = "hive recommends: "
	ownerStepLead = "owner action required: "
)

// LeavesToOwner reports a decision that changes nothing by itself: what it
// names is the owner's to do. A button must offer that step, never the
// decision, or pressing it does nothing (hivecommons/hive#26177).
func LeavesToOwner(d Decision) bool {
	return d.Verdict == VerdictRecommendOnly || d.Verdict == VerdictOwnerOnly ||
		d.Verdict == VerdictRefused && (d.Rule == RuleCompetingOptions || d.Rule == RuleHold)
}

// RuleHold is the rail that refuses a held item.
const RuleHold = "rail-hold"

// OwnerStep is what d leaves to the owner, without the words around it.
func OwnerStep(d Decision) string {
	switch d.Rule {
	case RuleHold:
		return "release the hold, then decide again"
	case RuleCompetingOptions:
		return "say which of the options it offers to build"
	}
	text := strings.TrimSpace(d.Text)
	for _, lead := range []string{recommendLead, ownerStepLead} {
		text = strings.TrimPrefix(text, lead)
	}
	text = strings.TrimSuffix(text, "; owner to confirm")
	if text == "" {
		text = d.Rationale
	}
	return strings.TrimSuffix(text, ".")
}

// KeptParkComment reports a comment that recorded a decision left to the
// owner. It decided nothing, so it never answers a later click.
func KeptParkComment(body string) bool {
	return strings.HasPrefix(body, recommendLead) || strings.HasPrefix(body, ownerStepLead)
}
