package review

import (
	"regexp"

	"github.com/hivecommons/hive/pkg/outputschema"
)

// aiCreditTrailerGuidance tells the reviewer not to ask the hive for the
// AI-credit trailers it is forbidden to write (hivecommons/hive#22782).
const aiCreditTrailerGuidance = "Hive-authored commits never carry AI-credit trailers (Assisted-by:, Generated-by:, or an AI Co-authored-by: such as Copilot or Claude): the owner forbids them and the hive strips them on every outward path, while its `-- hive:` attribution line already discloses the agent and model. Do not raise a missing AI-credit trailer as a finding on a Hive-authored PR, even when the repository's AGENTS.md or CONTRIBUTING asks for one. A missing DCO Signed-off-by is a different trailer and still counts.\n" // #nosec G101 -- "Credit" in the name is AI attribution, the value is reviewer prompt text, not a credential

var (
	// aiCreditAskRE matches a reviewer asking for an AI-credit trailer: an
	// Assisted-by / Generated-by trailer, a Co-authored-by naming an AI tool,
	// or the policy named directly ("AI attribution trailer").
	aiCreditAskRE = regexp.MustCompile(`(?i)\b(assisted|generated)-by\b|co-authored-by:?\s*(copilot|claude|anthropic|openai|chatgpt|gpt|codex|gemini)\b|\bai[- ](credit|attribution|disclosure)\b`)
	// aiCreditMissingRE matches the ask wording itself. Naming a trailer is
	// not asking for it: a defect in the hive's own trailer-handling code
	// ("stripTrailers no longer removes Assisted-by: lines") names one too.
	aiCreditMissingRE = regexp.MustCompile(`(?i)\b(missing|lacks?|lacking|absent|without|add|adding|include|including|required?|requires|needs?|must)\b`)
	// signOffAskRE matches a DCO ask. A finding that mentions one is not
	// only an AI-credit ask: the hive does write Signed-off-by, so it blocks.
	signOffAskRE = regexp.MustCompile(`(?i)signed-off-by|sign-?off|\bdco\b`)
)

// AICreditTrailerAsk reports whether a review finding only asks for an
// AI-credit commit trailer: it names one and asks for it (Assisted-by, Co-authored-by: Copilot, …). The
// owner rule (#20620, crux/prosefilter) strips those trailers from
// everything the hive writes, so on a Hive-authored PR such a finding can
// never be fixed and must not hold the merge (hivecommons/hive#22782).
func AICreditTrailerAsk(f outputschema.Finding) bool {
	text := f.Title + "\n" + f.Summary
	return aiCreditAskRE.MatchString(text) && aiCreditMissingRE.MatchString(text) && !signOffAskRE.MatchString(text)
}

// aiCreditExempt reports whether finding f, raised by perspective p, is an
// AI-credit trailer ask the hive must not be held on. Only the convention
// perspectives (style, intent-alignment) relay a repository's trailer
// policy; a correctness or security finding that names a trailer is a
// defect report about trailer handling and always counts.
func aiCreditExempt(hiveAuthored bool, p Perspective, f outputschema.Finding) bool {
	return hiveAuthored && (p == PerspectiveStyle || p == PerspectiveIntentAlignment) && AICreditTrailerAsk(f)
}

// blockingFinding reports whether finding f of a report counts against the
// PR: it is in scope, and it is not an AI-credit trailer ask on a
// Hive-authored PR (aiCreditExempt).
func blockingFinding(hiveAuthored bool, p Perspective, f outputschema.Finding) bool {
	return InScopeFinding(f) && !aiCreditExempt(hiveAuthored, p, f)
}
