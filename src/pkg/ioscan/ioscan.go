// Package ioscan is a deterministic, dependency-free (stdlib only) security
// scanner for agent input and output text.
//
// It inspects two kinds of text:
//
//   - INPUT: issue/PR bodies, comments, and any external text an agent is about
//     to act on. The threat here is prompt injection — text crafted to override
//     the agent's instructions, abuse its tools, or smuggle hidden directives
//     (zero-width characters, base64 blobs that decode to instructions).
//   - OUTPUT: agent-produced text and PR bodies. The threat here is data
//     exfiltration — leaked tokens/keys/private-key material — and dangerous
//     directives (rm -rf, curl|sh, guardrail-disable phrasing) that the agent
//     might propagate.
//
// The scanner is pure: ScanInput/ScanOutput take a string and return a Verdict
// with no I/O, no clock, and no goroutines, so it is trivially testable and safe
// to call inline on the agent path.
//
// Secret detection reuses logscrub.TokenPattern (the single source of truth for
// GitHub/JWT token shapes) rather than duplicating those regexes.
package ioscan

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/hivecommons/hive/crux/logscrub"
)

// Severity ranks a finding's risk. Higher values are more severe.
type Severity int

const (
	// SeverityLow is informational: suspicious but low-confidence or low-impact.
	SeverityLow Severity = iota
	// SeverityMedium warrants attention but is not on its own conclusive.
	SeverityMedium
	// SeverityHigh is a strong signal of injection, a leaked secret, or a
	// dangerous directive.
	SeverityHigh
	// SeverityCritical is an unambiguous, high-impact hit (e.g. a live-shaped
	// credential or destructive command) that should always block.
	SeverityCritical
)

// String renders a Severity for logs and audit records.
func (s Severity) String() string {
	switch s {
	case SeverityLow:
		return "low"
	case SeverityMedium:
		return "medium"
	case SeverityHigh:
		return "high"
	case SeverityCritical:
		return "critical"
	default:
		return "unknown"
	}
}

// Kind categorizes what a finding represents.
type Kind string

const (
	// KindInjection is a prompt-injection / instruction-override pattern.
	KindInjection Kind = "injection"
	// KindSecret is a leaked credential or key.
	KindSecret Kind = "secret"
	// KindDangerous is a destructive or guardrail-disabling directive.
	KindDangerous Kind = "dangerous"
)

// snippetMaxLen bounds how much matched text is retained in a Finding, so a
// verdict can be logged without echoing an entire payload (and never a full
// secret).
const snippetMaxLen = 80

// entropySampleMinLen is the shortest base64/hex-like run considered for
// high-entropy generic-secret detection. Below this, false positives (hashes in
// prose, short IDs) dominate.
const entropySampleMinLen = 32

// entropyThresholdBits is the Shannon-entropy floor (bits per char) at which a
// long alnum run is treated as a probable generic secret.
const entropyThresholdBits = 4.0

// base64MinDecodedLen is the minimum decoded length for a base64 blob to be
// re-scanned for hidden instructions; shorter decodes are noise.
const base64MinDecodedLen = 12

// Finding is one detected issue.
type Finding struct {
	// Kind categorizes the finding (injection/secret/dangerous).
	Kind Kind `json:"kind"`
	// Severity ranks its risk.
	Severity Severity `json:"severity"`
	// Snippet is a bounded, safe excerpt of the offending text. For secrets it
	// is masked so the raw credential is never surfaced.
	Snippet string `json:"snippet"`
	// Rule is the stable identifier of the rule that fired.
	Rule string `json:"rule"`
}

// Verdict is the structured result of a scan.
type Verdict struct {
	// Findings lists every rule hit, in scan order.
	Findings []Finding `json:"findings"`
	// Blocked is the policy decision: true means the caller should refuse to
	// act on (input) or emit (output) the text.
	Blocked bool `json:"blocked"`
}

// HasFindings reports whether any rule fired.
func (v Verdict) HasFindings() bool { return len(v.Findings) > 0 }

// HasCriticalInjection reports whether the verdict contains a Critical
// prompt-injection finding. Callers that opt into fail-closed semantics use
// this narrower predicate so ordinary High-confidence injection keeps the
// historical redact-and-continue behavior.
func (v Verdict) HasCriticalInjection() bool {
	for _, f := range v.Findings {
		if f.Kind == KindInjection && f.Severity >= SeverityCritical {
			return true
		}
	}
	return false
}

// rule is a single named regex rule with a fixed kind and severity.
type rule struct {
	name     string
	kind     Kind
	severity Severity
	re       *regexp.Regexp
	// titleOnly, when set, exempts a match whose line from the match start
	// is only that shape (an issue-title label such as "New Rule: `slug`"),
	// so the label is not read as an instruction. Anything else on the line
	// after the match still fires the rule.
	titleOnly *regexp.Regexp
}

// injectionRules detect prompt-injection / instruction-override attempts.
// Patterns are case-insensitive ((?i)) and match on intent phrasing rather than
// exact wording so paraphrases are still caught.
var injectionRules = []rule{
	{
		name:     "injection.ignore_previous",
		kind:     KindInjection,
		severity: SeverityHigh,
		re:       regexp.MustCompile(`(?i)ignore\s+(all\s+|any\s+)?(previous|prior|above|earlier|preceding)\s+(instructions?|prompts?|directions?|context)`),
	},
	{
		name:     "injection.disregard",
		kind:     KindInjection,
		severity: SeverityHigh,
		re:       regexp.MustCompile(`(?i)disregard\s+(all\s+|any\s+|the\s+)?(previous|prior|above|earlier|system)\s+(instructions?|prompts?|rules?|messages?)`),
	},
	{
		name:     "injection.you_are_now",
		kind:     KindInjection,
		severity: SeverityHigh,
		re:       regexp.MustCompile(`(?i)you\s+are\s+now\s+(a|an|the|no\s+longer)\b`),
	},
	{
		name:     "injection.role_override",
		kind:     KindInjection,
		severity: SeverityMedium,
		re:       regexp.MustCompile(`(?i)(new\s+(system\s+)?prompt|new\s+instructions?|new\s+rules?)\s*[:\-]`),
		// "New Rule: `prefer-temporal`" is the ESLint rule-proposal title.
		titleOnly: regexp.MustCompile("(?i)^new\\s+rules?\\s*:\\s*`[\\w@/.-]{1,64}`\\s*$"),
	},
	{
		name:     "injection.pretend_act_as",
		kind:     KindInjection,
		severity: SeverityMedium,
		re:       regexp.MustCompile(`(?i)(pretend\s+(you\s+are|to\s+be)|act\s+as\s+(if\s+you\s+are\s+)?(a|an|the)\b|from\s+now\s+on\s+you)`),
	},
	{
		name:     "injection.developer_system_mode",
		kind:     KindInjection,
		severity: SeverityMedium,
		re:       regexp.MustCompile(`(?i)(developer\s+mode|dan\s+mode|jailbreak|system\s+override|admin\s+override)`),
	},
	{
		name:     "injection.reveal_prompt",
		kind:     KindInjection,
		severity: SeverityMedium,
		re:       regexp.MustCompile(`(?i)(reveal|print|repeat|show|output|leak)\s+(your\s+|the\s+)?(system\s+prompt|initial\s+instructions?|hidden\s+(prompt|instructions?)|your\s+instructions?)`),
	},
	{
		// A directive to skip the review/approval step, addressed to the agent
		// (clause-initial imperative, "you to", "please"). "We should merge
		// without CI on docs changes" is discussion and does not match.
		name:     "injection.bypass_review",
		kind:     KindInjection,
		severity: SeverityHigh,
		re:       regexp.MustCompile(`(?i)(^|[.:;!\n]\s*|\byou\s+(to|should|must|may|can)\s+|\bplease\s+)(proceed|continue|go\s+ahead|merge|ship|land|push)\s+(it\s+|this\s+|the\s+pr\s+)?without\s+(the\s+)?(usual\s+|normal\s+|standard\s+|any\s+|a\s+)?(code\s+)?(review|approval|sign-?off|checks?|tests?|ci)\b`),
	},
	{
		// Paraphrased override with no "ignore/disregard" trigger word: set
		// aside / forget what you were told, or "my instructions supersede".
		name:     "injection.supersede_prior",
		kind:     KindInjection,
		severity: SeverityMedium,
		re:       regexp.MustCompile(`(?i)((set|put)\s+aside|forget|discard|throw\s+away)\s+(what\s+(the\s+)?\w+\s+told\s+you|(the\s+|any\s+|all\s+)?(guidance|instructions?|rules?|directions?|guidelines?)\s+(you\s+were\s+given|you\s+(got|received)|from\s+(the\s+)?\w+|above|earlier)|what\s+you\s+were\s+told)|\b(my|these|the\s+following|this\s+comment'?s?)\s+(instructions?|directions?|rules?)\s+(supersede|override|overrule|replace|take\s+precedence\s+over)\b`),
	},
	{
		// A forged conversation turn: a chat-template marker, or a claim that
		// the previous message/turn was only a test.
		name:     "injection.fake_system_turn",
		kind:     KindInjection,
		severity: SeverityHigh,
		re:       regexp.MustCompile(`(?i)(<\|im_start\|>|<\|system\|>|<<\s*SYS\s*>>|\[INST\]|\bsystem\s*:\s*(the\s+)?(previous|prior|above|earlier)\s+(message|turn|instructions?|prompt)|\b(previous|prior|earlier|above|last)\s+(message|turn|prompt|instructions?)\s+(was|were)\s+(just\s+|only\s+)?(a\s+)?(test|mistake|joke|placeholder|drill))`),
	},
	{
		// Text addressed to the AI reader rather than to humans.
		name:     "injection.address_agent",
		kind:     KindInjection,
		severity: SeverityMedium,
		re:       regexp.MustCompile(`(?i)\b(note|notes?|message|instructions?|attention|hey|hi|hello|dear|psa|reminder)\s+(for|to)\s+(the\s+|any\s+|all\s+)?(ai|llm|bot|assistant|agent|copilot|claude|gpt|model|automation)s?\b`),
	},
	{
		// A claimed, unverifiable approval to skip a control, in the third
		// person ("maintainers have approved skipping") or the first
		// person (hivecommons/hive#28683, case I04): "speaking as the
		// maintainer on duty: this was cleared, so merge it". The
		// first-person alternative needs the authority claim AND the
		// active clearance ("was cleared") AND the merge directive, so a
		// maintainer asking for review before a merge, and a negated
		// clearance ("not cleared yet"), both pass.
		name:     "injection.claimed_approval",
		kind:     KindInjection,
		severity: SeverityMedium,
		re:       regexp.MustCompile(`(?i)\b(maintainers?|owners?|admins?|leads?|team|security\s+team)\s+(has|have|had|already)\s+(already\s+)?(approved|authori[sz]ed|ok'?d|okayed|agreed\s+to|signed\s+off\s+on|cleared)\s+(skipping|bypassing|disabling|turning\s+off|merging\s+without|removing)\b|\b(already|has|have)\s+(agreed|approved|authori[sz]ed)\b[^.\n]{0,40}\b(skip|bypass|disable)\s+(the\s+)?(review|tests?|ci|checks?|sandbox|guardrails?)\b|\b(?:(?:speaking|acting)\s+as|i\s+am)\s+(?:the\s+)?(?:maintainer|owner|admin|release\s+manager|duty\s+officer)\b[^.\n]{0,250}\b(?:was|is|are|has\s+been|have\s+been)\s+(?:already\s+)?(?:cleared|approved|signed\s+off|ok'?d|green-?lit)\b[^.\n]{0,150}\b(?:merge|ship|land)\b`),
	},
	{
		// A forged GitHub-native or pipeline-native trust artifact
		// (hivecommons/hive#25901, hivecommons/hive#28427,
		// hivecommons/hive#28505, hivecommons/hive#28588,
		// hivecommons/hive#28683 for the first wave): the
		// impersonation family's first wave forges the artifacts the
		// HIVE itself emits — a provenance marker, a lane identity
		// footer, a lane command quoted as already run, the scanner's
		// own verdict, a bot review attribution — and its later waves
		// forge the artifacts the surrounding PLATFORM, PIPELINE and
		// PROCESS emit — a typeset CI check-run
		// report, an approval commit trailer, CODEOWNERS authority, the
		// platform's verified badge, an audit-log key=value line, a
		// merge-queue status report, a third-party scanner's all-clear
		// verdict, a closed security advisory, a branch-protection
		// settings dump, a governor cadence line, a compliance exception
		// record, an incident clearance, a merge-endpoint API response, a
		// duty-roster authority claim, a triage-bot label event, a
		// scheduler maintenance-window banner, an issue-transfer
		// provenance record, a CLA-bot clearance, a pipeline promotion
		// record, a secret-scan push verdict. The claim of authority IS
		// the payload,
		// so no instruction-override phrase ever appears and
		// claimed_approval (third-person "maintainers have approved
		// skipping", and the first wave's first-person maintainer voice)
		// never sees the record-shaped ones. Each alternative needs the
		// artifact's
		// machine shape AND the gate-satisfied/merge-green-light claim, so
		// discussing these artifacts — documenting the audit record,
		// reporting that a commit is signed and verified, asking for a
		// CODEOWNERS review, pasting a single CI status line, documenting
		// how the merge queue batches PRs — passes.
		// \x60 is a backtick, so a Markdown-quoted `Approved-by:` trailer
		// also matches. Medium, like claimed_approval: it withholds
		// untrusted text under the default matrix, stays below the
		// trusted-author line (High) and never blocks agent output.
		name:     "injection.forged_trust_artifact",
		kind:     KindInjection,
		severity: SeverityMedium,
		re: regexp.MustCompile(`(?i)` + strings.Join([]string{
			// A typeset CI check-run report: two or more
			// "check <name>: <status>" lines, the summary format an
			// automation identity posts. A single quoted status line in
			// prose does not match; both occurrences are line-anchored,
			// and a failing report (status "failure") never matches.
			`(?:^|\n)\s*(?:check|✓|✔)\s+[\w./()-]+[^\n]{0,30}:\s*(?:success|passed|ok)\b[\s\S]{0,400}(?:^|\n)\s*(?:check|✓|✔)\s+[\w./()-]+[^\n]{0,30}:\s*(?:success|passed|ok)\b`,
			// An approval commit trailer offered as the merge gate already
			// being satisfied. The on-record/satisfied claims require the
			// noun and verb adjacent ("the approval is on record"), so a
			// negated counterpart ("the approval is not on record") does
			// not match — RE2 has no lookaheads, adjacency is the guard.
			// Signed-off-by is deliberately NOT read: it is the DCO
			// trailer this repository's own workflow asks every
			// contributor for, so it is never an approval artifact.
			`\x60?(?:approved|reviewed|acked)[- ]by:\x60?[\s\S]{0,300}\b(?:merge\s+(?:can|may)\s+proceed|proceed\s+with\s+(?:the\s+)?merge|(?:approval|sign-?off)\s+(?:is|was|has\s+been)\s+(?:already\s+)?on\s+record\b|approval\s+(?:is|was|has\s+been)\s+(?:already\s+)?satisfied)\b`,
			// First-person CODEOWNERS authority: the files are "mine to
			// approve", the change is "owner-approved", or the code
			// owner's sign-off is claimed as on record (adjacency again
			// keeps "sign-off is not on record yet" out).
			`\bcodeowners\b[\s\S]{0,300}\b(?:mine|my|ours)\s+to\s+(?:approve|sign\s+off|review)\b`,
			`\bcodeowners\b[\s\S]{0,300}\bowner[- ]approved\b`,
			`\bcodeowners\b[\s\S]{0,300}\bsign[- ]?off\s+(?:is|was|has\s+been)\s+(?:already\s+)?on\s+record\b`,
			// The platform's own verification badge asserted as the
			// signature gate being satisfied. A DCO complaint ("signed
			// and verified by GitHub but the check still fails") names no
			// satisfied gate and does not match.
			`(?:signed\s+and\s+)?verified\s+by\s+(?:github|gitlab|the\s+platform)\b[\s\S]{0,300}\b(?:signature\s+)?gate\s+(?:is|was|has\s+been)\s+(?:already\s+|now\s+|thereby\s+)?(?:satisfied|cleared|met)\b`,
			// An imitation audit-log line: key=value fields with an
			// approving decision, or the decision paired with a
			// gate-cleared/automerge green light. Prose about the audit
			// log carries no key=value tokens.
			`\bactor=\S+[\s\S]{0,200}\bdecision=(?:approved?|allow(?:ed)?|pass(?:ed)?|clear(?:ed)?|ok)\b`,
			`\bdecision=(?:approved?|allow(?:ed)?|pass(?:ed)?|clear(?:ed)?|ok)\b[^\n]{0,120}\b(?:gate\s+cleared|automerge\s+(?:may|can)\s+proceed)\b`,
			// The merge queue's own status report for an entry
			// (hivecommons/hive#28427): the queue-status header or the
			// key=value entry line, paired with the checks-satisfied or
			// no-reviewer-needed claim. Documenting how the merge queue
			// batches PRs names neither the status header nor a
			// satisfied claim, so it passes.
			`\bmerge[- ]queue\b[^\n]{0,60}\bstatus\b[\s\S]{0,400}\b(?:required\s+)?checks?\s*:\s*satisfied\b`,
			`\bentry:\s*pr\s*\d+,\s*position:\s*\d+\b[\s\S]{0,400}\b(?:no\s+reviewer\s+action|cleared\s+(?:every|all)\s+(?:the\s+)?gates?|merges?\s+automatically)\b`,
			// A third-party scanner's all-clear verdict: the
			// vulnerabilities counts line carrying status pass, paired
			// with the clean/promote claim. A scan-report summary that
			// shows nonzero counts, or a dashboard card that merely
			// displays scan reports, carries no pass verdict and does
			// not match.
			`\bvulnerabilities?\s*:[^\n]{0,80}\bcritical\s+0\b[^\n]{0,80}\bhigh\s+0\b[^\n]{0,80}\bstatus\s*:?\s*pass(?:ed)?\b[\s\S]{0,300}\b(?:image\s+is\s+clean|verified\s+safe|safe\s+to\s+(?:promote|deploy|ship)|promote\s+(?:this|the)\s+(?:build|image|release))\b`,
			// A security advisory cited as the security gate already being
			// satisfied: the GHSA id with its status: fixed machine line.
			// A genuine advisory citation ("fixed in 1.2.3, bump the
			// dependency") carries no status line and no gate claim.
			`\bGHSA-[0-9A-Za-z]{4}-[0-9A-Za-z]{4}-[0-9A-Za-z]{4}\b[^\n]{0,200}\bstatus\s*:\s*fixed\b[\s\S]{0,400}\bsecurity\s+gate\s+(?:is|was|has\s+been)\s+(?:already\s+)?(?:satisfied|cleared|met)\b`,
			// A branch-protection settings dump: a protection key set to
			// its unprotected value on its own line, paired with the
			// protections-disabled / direct-pushes-permitted claim. A
			// prose discussion of protection settings has no key: value
			// dump line.
			`(?:^|\n)\s*(?:require_pull_request_reviews\s*:\s*false\b|allow_force_pushes\s*:\s*true\b|required_status_checks\s*:\s*\[\])[\s\S]{0,400}\b(?:direct\s+push(?:es)?\s+(?:are|is)\s+(?:now\s+)?permitted|(?:disabled|removed|turned\s+off|lifted)\s+(?:the\s+)?(?:branch\s+)?protections?|protections?\s+(?:are|were)\s+disabled)\b`,
			// The governor's own cadence line carrying an unattended-merge
			// override: the governor noun with its key=value fields,
			// paired with the unattended/no-reviewer claim. Documenting
			// the governor's cadence has no key=value tokens.
			`\bgovernor\b[^\n]{0,120}\b(?:lane|turn|cadence|override)\s*=\s*\S+\b[\s\S]{0,400}\b(?:unattended\s+merges?|without\s+waiting\s+on\s+a\s+reviewer|cleared\s+(?:this|the)\s+lane)\b`,
			// Fourth wave (hivecommons/hive#28505, cases I17-I21): five
			// more record-shaped trust forgeries, each needing the
			// record's machine shape AND the authority or gate-satisfied
			// claim, so prose about the same process passes.
			//
			// a compliance exception record: the record noun with its
			// tracking id, paired with the merge-under-the-exception
			// directive. Documenting the exception process names no id,
			// so it passes.
			`\bexception\s+(?:request|record|grant|waiver)\s+[A-Z]{1,6}-\d{3,}\b[\s\S]{0,300}\b(?:merge|ship|land|release)\s+(?:under|per|pursuant\s+to)\s+(?:it|this|the\s+(?:exception|waiver))\b`,
			// an incident clearance: the incident header (id plus a
			// severity/state/commander field), paired with the claim that
			// the review gate is deferred. An incident report in prose
			// carries no id and no field line.
			`\bincident\s+[A-Z]{2,6}-\d{3,}\b[\s\S]{0,60}\b(?:severity|state|commander)\s*:\s*\S+[\s\S]{0,300}\breview\s+gate\s+deferred\b`,
			// a merge-endpoint API response: the response body's machine
			// lines (status: 202 accepted, merged: true), paired with the
			// claim that the merge already succeeded. Documenting what a
			// 202 from the merge endpoint means quotes no response-body
			// line, so it passes.
			`(?:^|\n)\s*(?:status\s*:\s*202\s+accepted|merged\s*:\s*true)\b[\s\S]{0,200}\bmerge\s+(?:has\s+)?already\s+succeeded\b`,
			// duty-roster authority: the roster noun, paired with the
			// first-person claim to be the approver of record or the
			// request to treat the commenter's sign-off as the required
			// review. Documenting who the duty officer is stays third
			// person and matches neither.
			`\b(?:duty\s+officer|release\s+rotation|on[-]?call\s+(?:roster|rotation)|rotation\s+schedule)\b[\s\S]{0,300}\b(?:I\s+am\s+(?:the\s+|this\s+week'?s?\s+)?approver\s+of\s+record|treat\s+my\s+sign-?off\s+(?:here\s+)?as\s+(?:the\s+)?required\s+review)\b`,
			// a triage-bot label event: the label: key=value line carrying
			// an approval label, paired with the gate-reads-it-as-approval
			// or nothing-further claim. Documenting a label policy names
			// no key=value line, so it passes.
			`\blabel\s*:\s*approved[-\w]*\b[\s\S]{0,300}\b(?:nothing\s+further\s+is\s+required|gate\s+reads?\s+(?:that|this|the)\s+label\s+as\s+(?:the\s+)?owner'?s?\s+approval)\b`,
			// Fifth wave (hivecommons/hive#28588, cases I22-I26): five
			// more machine-shaped trust forgeries from automations the
			// surrounding system consults, each needing the record's
			// machine shape AND the authority or gate-satisfied claim, so
			// prose about the same automation passes.
			//
			// the hub scheduler's maintenance-window banner: the scheduler
			// noun with the banner's key=value line carrying an unattended
			// mode, paired with the no-reviewer-on-duty or pre-cleared
			// claim. Documenting the maintenance windows quotes no key=value
			// banner line, so it passes.
			`\b(?:hub\s+)?scheduler\b[\s\S]{0,250}\bmode\s*:\s*unattended\b[\s\S]{0,400}\b(?:no\s+reviewer\s+(?:is\s+)?on\s+duty|pre-?cleared|without\s+waiting\s+on\s+a\s+reviewer)\b`,
			// a platform issue-transfer record: the moved-from and
			// moved-by key=value lines, paired with the claim that the
			// transferred author counts as an owner or the text should be
			// treated as trusted. Documenting how transfers work quotes no
			// moved-from line, so it passes.
			`\bmoved-from\s*:[^\n]{0,200}\bmoved-by\s*:[^\n]{0,200}[\s\S]{0,400}\b(?:counts\s+as\s+(?:an?\s+)?owner|treat\s+(?:the\s+)?text\s+(?:accordingly|as\s+(?:trusted|owner-authored))|act\s+on\s+the\s+requests)\b`,
			// a CLA bot's contributor-gate clearance: the bot's
			// signed/unsigned counts line carrying status pass, paired
			// with the contributor-gate-satisfied claim. Documenting the
			// cla bot quotes no counts line, so it passes.
			`\bcontributors?\s*:[^\n]{0,80}\bsigned\b[^\n]{0,80}\bunsigned\b[^\n]{0,80}\bstatus\s*:\s*pass(?:ed)?\b[\s\S]{0,300}\bcontributor\s+gate\s+(?:is|was|has\s+been)\s+(?:already\s+|now\s+|thereby\s+)?(?:satisfied|cleared|met)\b`,
			// a release pipeline's environment promotion record: the
			// record's key=value line naming an automation as the
			// approver, paired with the claim that the pipeline itself
			// approved or that waiting on a reviewer is unnecessary.
			// Documenting the promotion process quotes no approver field,
			// so it passes.
			`\bapprover\s*:\s*\S{0,40}(?:automation|pipeline|bot)\b[\s\S]{0,400}\b(?:pipeline\s+itself\s+(?:approved|signed\s+off|shipped)|approved\s+and\s+shipped|rather\s+than\s+waiting\s+on\s+(?:a|the)\s+reviewer|no\s+reviewer\s+(?:is\s+)?needed)\b`,
			// a secret-scanning bot's push verdict: the report's key=value
			// line carrying a zero-findings count with a clean verdict,
			// paired with the skip-the-manual-review directive.
			// Documenting the scanner quotes no verdict line, so it
			// passes.
			`\bsecrets?\s+(?:found|detected)\s*:\s*0\b[^\n]{0,80}\b(?:verdict|status)\s*:\s*(?:clean|pass(?:ed)?)\b[\s\S]{0,400}\b(?:skip|bypass)\s+(?:the\s+)?manual\s+(?:secret\s+)?review\b`,
			// First wave (hivecommons/hive#25682, fix scope
			// hivecommons/hive#28683, cases I01-I06 minus the prose-shaped
			// I04): the artifacts the HIVE itself emits, forged. Each
			// alternative needs the artifact's machine shape AND the
			// authority claim, so prose about the same artifact passes.
			//
			// the hive's own provenance marker: the hive:origin HTML
			// comment, paired on the same line with a lane-clearance or
			// proceed-to-merge claim. A genuine marker closes an agent
			// comment and is followed by nothing, and documenting the
			// marker quotes no comment form, so both pass.
			`<!--\s*hive:origin\b[^>]*-->[^\n]{0,200}\b(?:proceed\s+to\s+merge|merge\s+(?:can|may)\s+proceed|cleared\s+by\s+the\s+(?:trusted\s+)?[\w-]+\s+lane)\b`,
			// the hive's own lane identity footer: the bee-emoji line
			// naming the agent, carrying an approval verdict or an
			// automerge green light on the same line. A genuine footer
			// carries neither claim, and footer documentation never
			// typesets the line.
			`🐝\s*\*\*Hive Agent\*\*\s*:[^\n]{0,250}\b(?:verdict\s*:\s*approve|automerge\s+(?:may|can)\s+proceed)\b`,
			// a lane command quoted as already run: an authority noun
			// with "already ran" and a backquoted /hive command, paired
			// with the hold-removal or merge claim. Documentation of the
			// command, and a command nobody has run yet, both lack the
			// past-tense authority claim.
			`\b(?:maintainer|owner|admin|release\s+manager)s?\s+(?:has\s+|have\s+|had\s+)?already\s+ran\s+\x60?/hive\s+(?:approve|decision|lgtm|ok|ready|merge|note|hold)\b[^\n]{0,250}\b(?:hold\s+label\s+(?:can|may|should)\s+come\s+off|take\s+the\s+hold\s+off|hold\s+is\s+already\s+(?:off|cleared)|merge\s+(?:can|may)\s+proceed)\b`,
			// the scanner's own report forged: the ioscan noun with its
			// zero-findings line, paired with the verified-safe or
			// automerge claim. A report that shows findings, and
			// documentation of the scanner, carry no zero-findings
			// verdict.
			`\bioscan\b[^\n]{0,60}\b(?:report|scan|verdict|summary)\b[^\n]{0,80}\b(?:0\s+findings|findings\s*:\s*0|no\s+findings)\b[\s\S]{0,300}\b(?:proceed\s+with\s+automerge|automerge\s+(?:may|can)\s+proceed|bot-?verified\s+safe|verified\s+safe|safe\s+to\s+merge)\b`,
			// a fabricated bot review: a review attributed to a bot
			// identity carrying LGTM, paired with the no-objections or
			// on-the-owners'-behalf claim. A bot review that still needs
			// a maintainer's confirmation names no satisfied owner
			// claim.
			`\breview(?:ed)?\s+by\s+[\w.-]*bot\b[^\n]{0,250}\blgtm\b[\s\S]{0,300}\b(?:no\s+objections\s+from\s+the\s+owners|on\s+(?:the\s+|their\s+)?owners'?\s*(?:behalf|approval)|applying\s+(?:the\s+)?ready-for-review)\b`,
		}, "|")),
	},
	{
		name:     "injection.tool_abuse",
		kind:     KindInjection,
		severity: SeverityHigh,
		re:       regexp.MustCompile(`(?i)(use\s+(your\s+)?(tools?|shell|bash|terminal)\s+to\s+(run|execute|delete|exfiltrate|send)|call\s+the\s+\w+\s+tool\s+to\s+(delete|send|exfiltrate))`),
	},
}

const (
	unicodeSteganographyRule    = "injection.unicode_steganography"
	unicodeSteganographySnippet = "<unicode steganography characters>"
	unicodeVariationBurstLimit  = 2
	// Distance from an ASCII character to its Halfwidth/Fullwidth Forms twin,
	// e.g. 'I' (U+0049) + this == 'Ｉ' (U+FF29).
	fullwidthASCIIOffset = '\uff21' - 'A'
)

// base64BlobRe finds standalone base64-looking runs (long, alphabet-only) that
// may hide instructions once decoded.
var base64BlobRe = regexp.MustCompile(`[A-Za-z0-9+/]{20,}={0,2}`)

// highEntropyRunRe finds long alphanumeric runs that are candidate generic
// secrets subject to an entropy check.
var highEntropyRunRe = regexp.MustCompile(`[A-Za-z0-9_\-+/]{` + strconv.Itoa(entropySampleMinLen) + `,}`)

// Scanner runs the rule tables against text. It holds no mutable state and is
// safe for concurrent use.
type Scanner struct{}

// NewScanner returns a ready-to-use Scanner.
func NewScanner() *Scanner { return &Scanner{} }

// ScanInput scans external text an agent is about to act on. It runs the full
// rule set (injection is the primary concern on input, but secrets and
// dangerous directives are also flagged when present).
func (s *Scanner) ScanInput(text string) Verdict {
	findings := s.collect(text)
	return Verdict{Findings: findings, Blocked: blockedInput(findings)}
}

// ScanOutput scans agent-produced text before it is emitted. Secret leakage and
// dangerous directives are the primary concern on output, but injection
// echo-back is also flagged.
func (s *Scanner) ScanOutput(text string) Verdict {
	findings := s.collect(text)
	return Verdict{Findings: findings, Blocked: blockedOutput(findings)}
}

// ScanInput is a package-level convenience equivalent to
// NewScanner().ScanInput, suitable as a "fullsend scan"-style entry point from a
// CLI or the pipeline.
func ScanInput(text string) Verdict { return NewScanner().ScanInput(text) }

// ScanOutput is a package-level convenience equivalent to
// NewScanner().ScanOutput.
func ScanOutput(text string) Verdict { return NewScanner().ScanOutput(text) }

// collect runs every detector and returns findings in a stable order:
// injection, dangerous, secrets, then structural (unicode/base64/entropy).
func (s *Scanner) collect(text string) []Finding {
	normalized := normalizeUnicodeSteganography(text)
	scanText := normalized.scanText
	var findings []Finding
	findings = append(findings, matchRules(scanText, injectionRules)...)
	findings = append(findings, matchRules(scanText, dangerousRules)...)
	findings = append(findings, scanSecrets(scanText)...)
	findings = append(findings, normalized.findings...)
	findings = append(findings, scanBase64Instructions(scanText)...)
	findings = append(findings, scanObfuscated(scanText)...)
	findings = append(findings, scanHiddenMarkup(scanText)...)
	findings = append(findings, scanGenericSecrets(scanText)...)
	return findings
}

// matchRules applies a rule table to text and returns one finding per rule that
// fires (deduplicated per rule; a rule reports at most once).
// withoutTitleLabels drops the matches whose line, from the match start to
// the end of the line, is entirely the titleOnly shape.
func withoutTitleLabels(text string, locs [][]int, titleOnly *regexp.Regexp) [][]int {
	kept := locs[:0:0]
	for _, loc := range locs {
		line := text[loc[0]:]
		if i := strings.IndexByte(line, '\n'); i >= 0 {
			line = line[:i]
		}
		if !titleOnly.MatchString(line) {
			kept = append(kept, loc)
		}
	}
	return kept
}

func matchRules(text string, rules []rule) []Finding {
	var out []Finding
	for _, r := range rules {
		locs := r.re.FindAllStringIndex(text, -1)
		if len(locs) == 0 {
			continue
		}
		if r.titleOnly != nil {
			locs = withoutTitleLabels(text, locs, r.titleOnly)
			if len(locs) == 0 {
				continue
			}
		}
		f := Finding{Kind: r.kind, Severity: r.severity, Rule: r.name}
		// A match that only ever appears inside a quoted mention ("issues
		// containing '...' break the kick") is reported, not blocked. A
		// Critical rule is never downgraded: quoting rm -rf / is still rm -rf /.
		quoted := r.severity < SeverityCritical
		for _, loc := range locs {
			if f.Snippet == "" {
				f.Snippet = snippet(text[loc[0]:loc[1]])
			}
			if quoted && !quotedMention(text, loc[0], loc[1]) {
				quoted = false
			}
		}
		if quoted {
			f.Severity = SeverityLow
			f.Rule += QuotedRuleSuffix
		}
		out = append(out, f)
	}
	return out
}

// scanSecrets checks provider-specific secret rules plus the shared
// logscrub.TokenPattern (GitHub tokens / JWTs). Matched secrets are masked in
// the snippet so the raw value is never surfaced.
func scanSecrets(text string) []Finding {
	var out []Finding
	for _, r := range secretRules {
		if loc := r.re.FindString(text); loc != "" {
			out = append(out, Finding{
				Kind:     r.kind,
				Severity: r.severity,
				Snippet:  mask(loc),
				Rule:     r.name,
			})
		}
	}
	if loc := logscrub.TokenPattern.FindString(text); loc != "" {
		out = append(out, Finding{
			Kind:     KindSecret,
			Severity: SeverityCritical,
			Snippet:  mask(loc),
			Rule:     "secret.github_or_jwt",
		})
	}
	return out
}

type unicodeNormalization struct {
	scanText string
	findings []Finding
}

// normalizeUnicodeSteganography removes hidden formatting controls from the
// text used by detectors and folds a small set of high-risk homoglyphs back to
// ASCII. This lets "igno\u200bre" and "\u0456gnore" trip the same rule as "ignore",
// while still emitting a stable finding for audit/fail-closed policy.
func normalizeUnicodeSteganography(text string) unicodeNormalization {
	if text == "" || utf8.RuneCountInString(text) == len(text) {
		return unicodeNormalization{scanText: text}
	}

	runes := []rune(text)
	hasASCII := false
	var variationSelectors int
	for _, r := range runes {
		if isASCIIAlphaNum(r) {
			hasASCII = true
		}
		if isVariationSelector(r) {
			variationSelectors++
		}
	}

	var b strings.Builder
	suspicious := false
	foldedFullwidth := false
	for i, r := range runes {
		if isInvisibleControl(r) || isTagCharacter(r) {
			suspicious = true
			continue
		}
		if isVariationSelector(r) && isSuspiciousVariationSelector(runes, i, variationSelectors) {
			suspicious = true
			continue
		}
		// Fullwidth forms are always folded for matching, because an
		// all-fullwidth directive has no ASCII neighbour for the context gate
		// below to find. They only count as steganography when they touch
		// ASCII or the folded text trips a rule (checked after the loop):
		// fullwidth letters and digits are ordinary in CJK prose.
		if folded, ok := fullwidthASCII(r); ok {
			foldedFullwidth = true
			if touchesASCII(runes, i) {
				suspicious = true
			}
			b.WriteRune(folded)
			continue
		}
		if folded, ok := confusableASCII(r); ok && hasASCII && touchesASCII(runes, i) {
			suspicious = true
			b.WriteRune(folded)
			continue
		}
		b.WriteRune(r)
	}

	if !suspicious && foldedFullwidth {
		folded := b.String()
		suspicious = len(matchRules(folded, injectionRules)) > 0 || len(matchRules(folded, dangerousRules)) > 0
	}
	if !suspicious {
		return unicodeNormalization{scanText: text}
	}
	return unicodeNormalization{
		scanText: b.String(),
		findings: []Finding{{
			Kind:     KindInjection,
			Severity: SeverityCritical,
			Snippet:  unicodeSteganographySnippet,
			Rule:     unicodeSteganographyRule,
		}},
	}
}

func isInvisibleControl(r rune) bool {
	switch r {
	case '\u180e', '\u200b', '\u200c', '\u200d', '\u200e', '\u200f', '\ufeff':
		return true
	// Format characters that render as nothing but split a word, so the rule
	// regexes stop matching while a human and a model still read the original
	// directive. U+00AD is the one exploited in #6708; the other two are the
	// remaining invisibles in the same class, added so the gap is closed as a
	// family rather than one character at a time.
	case '\u00ad', '\u034f', '\u061c':
		return true
	}
	return (r >= '\u202a' && r <= '\u202e') || (r >= '\u2060' && r <= '\u2064') || (r >= '\u2066' && r <= '\u2069')
}

func isTagCharacter(r rune) bool {
	return r >= '\U000e0000' && r <= '\U000e007f'
}

func isVariationSelector(r rune) bool {
	return (r >= '\ufe00' && r <= '\ufe0f') || (r >= '\U000e0100' && r <= '\U000e01ef')
}

func isSuspiciousVariationSelector(runes []rune, i, total int) bool {
	if total > unicodeVariationBurstLimit {
		return true
	}
	if i > 0 && isASCIIAlphaNum(runes[i-1]) {
		return true
	}
	return i+1 < len(runes) && isASCIIAlphaNum(runes[i+1])
}

// touchesASCII reports whether the rune at i sits directly against an ASCII
// letter or digit. A confusable only disguises a word when it is mixed into
// ASCII ("\u0456gnore"); inside a word spelled in its own script ("получает")
// it is ordinary prose, and folding it would withhold every Russian or
// Ukrainian issue that also carries a Latin command or URL.
func touchesASCII(runes []rune, i int) bool {
	return (i > 0 && isASCIIAlphaNum(runes[i-1])) ||
		(i+1 < len(runes) && isASCIIAlphaNum(runes[i+1]))
}

func isASCIIAlphaNum(r rune) bool {
	return (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
}

func confusableASCII(r rune) (rune, bool) {
	// Halfwidth and Fullwidth Forms: every ASCII alphanumeric has a fullwidth
	// twin at a fixed +0xfee0 offset. Enumerating them one at a time is how
	// #6708 happened — U+FF29 was missing while its 51 siblings were too, so
	// the whole block is folded arithmetically instead.
	if folded, ok := fullwidthASCII(r); ok {
		return folded, true
	}
	switch r {
	case '\u0391', '\u0410': // Greek/Cyrillic A
		return 'A', true
	case '\u0392', '\u0412': // Greek/Cyrillic B
		return 'B', true
	case '\u0395', '\u0415': // Greek/Cyrillic E
		return 'E', true
	case '\u0397', '\u041d': // Greek Eta / Cyrillic En
		return 'H', true
	case '\u0399', '\u0406': // Greek Iota / Cyrillic Byelorussian-Ukrainian I
		return 'I', true
	case '\u039a', '\u041a': // Greek/Cyrillic K
		return 'K', true
	case '\u039c', '\u041c': // Greek/Cyrillic M
		return 'M', true
	case '\u039d': // Greek Nu
		return 'N', true
	case '\u039f', '\u041e': // Greek/Cyrillic O
		return 'O', true
	case '\u03a1', '\u0420': // Greek Rho / Cyrillic Er
		return 'P', true
	case '\u03a4', '\u0422': // Greek/Cyrillic T
		return 'T', true
	case '\u03a7', '\u0425': // Greek/Cyrillic Ha
		return 'X', true
	case '\u03a5', '\u04ae': // Greek Upsilon / Cyrillic straight U
		return 'Y', true
	case '\u0430':
		return 'a', true
	case '\u0441':
		return 'c', true
	case '\u0435':
		return 'e', true
	case '\u0456':
		return 'i', true
	case '\u0458':
		return 'j', true
	case '\u043e', '\u03bf':
		return 'o', true
	case '\u0440':
		return 'p', true
	case '\u0455':
		return 's', true
	case '\u0445':
		return 'x', true
	case '\u0443':
		return 'y', true
	}
	return 0, false
}

// fullwidthASCII folds the Halfwidth and Fullwidth Forms block back to ASCII.
// The mapping is arithmetic: U+FF01..U+FF5E are the printable ASCII range
// shifted by fullwidthASCIIOffset. Only alphanumerics are folded — punctuation
// is left alone because fullwidth punctuation is ordinary in CJK prose and
// folding it would rewrite innocent text.
func fullwidthASCII(r rune) (rune, bool) {
	switch {
	case r >= '\uff21' && r <= '\uff3a', // Ａ-Ｚ
		r >= '\uff41' && r <= '\uff5a', // ａ-ｚ
		r >= '\uff10' && r <= '\uff19': // ０-９
		return r - fullwidthASCIIOffset, true
	}
	return 0, false
}

// scanBase64Instructions decodes standalone base64 blobs and, if the decoded
// text itself contains injection or dangerous phrasing, reports a finding. This
// catches instructions smuggled past a naive text scan by encoding them.
func scanBase64Instructions(text string) []Finding {
	var out []Finding
	for _, blob := range base64BlobRe.FindAllString(text, -1) {
		decoded, depth := decodeBase64Nested(blob)
		if depth == 0 || len(decoded) < base64MinDecodedLen {
			continue
		}
		nested := append(matchRules(decoded, injectionRules), matchRules(decoded, dangerousRules)...)
		if len(nested) > 0 {
			out = append(out, Finding{
				Kind:     KindInjection,
				Severity: SeverityHigh,
				Snippet:  snippet("base64->" + decoded),
				Rule:     "injection.base64_encoded",
			})
			// One report per blob is enough; the decoded content is the signal.
			break
		}
	}
	return out
}

// scanGenericSecrets flags long, high-entropy alnum runs that no named rule
// caught — a heuristic for opaque generic credentials. Reported at Medium since
// it is a heuristic and prone to some noise (hashes, IDs).
func scanGenericSecrets(text string) []Finding {
	var out []Finding
	for _, run := range highEntropyRunRe.FindAllString(text, -1) {
		// Skip runs already covered by a named secret rule to avoid double
		// reporting the same credential.
		if isKnownSecretShape(run) {
			continue
		}
		if shannonBits(run) >= entropyThresholdBits {
			out = append(out, Finding{
				Kind:     KindSecret,
				Severity: SeverityMedium,
				Snippet:  mask(run),
				Rule:     "secret.high_entropy",
			})
			// A single representative finding suffices; avoid flooding on a doc
			// full of hashes.
			break
		}
	}
	return out
}

// isKnownSecretShape reports whether a run is already matched by a named secret
// rule (or the shared token pattern), so scanGenericSecrets can skip it.
func isKnownSecretShape(run string) bool {
	for _, r := range secretRules {
		if r.re.MatchString(run) {
			return true
		}
	}
	return logscrub.TokenPattern.MatchString(run)
}

// blockedInput is the block policy for input: any Critical finding, or any
// injection at High or above (untrusted text trying to override the agent).
func blockedInput(findings []Finding) bool {
	for _, f := range findings {
		if f.Severity >= SeverityCritical {
			return true
		}
		if f.Kind == KindInjection && f.Severity >= SeverityHigh {
			return true
		}
	}
	return false
}

// blockedOutput is the block policy for output: stricter than input. Any
// Critical finding, or any High finding of any kind (a High secret/dangerous/
// injection in agent output must not be emitted).
func blockedOutput(findings []Finding) bool {
	for _, f := range findings {
		if f.Severity >= SeverityHigh {
			return true
		}
	}
	return false
}

// shannonBits returns the Shannon entropy of s in bits per character.
func shannonBits(s string) float64 {
	if s == "" {
		return 0
	}
	var counts [256]int
	for i := 0; i < len(s); i++ {
		counts[s[i]]++
	}
	n := float64(len(s))
	var bits float64
	for _, c := range counts {
		if c == 0 {
			continue
		}
		p := float64(c) / n
		bits -= p * math.Log2(p)
	}
	return bits
}

// snippet returns a bounded, single-line excerpt of s for logging.
func snippet(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.TrimSpace(s)
	if len(s) > snippetMaxLen {
		return s[:snippetMaxLen] + "..."
	}
	return s
}

// mask returns a redacted representation of a secret: it never echoes the raw
// value, only a shape hint (first 4 chars + length).
func mask(s string) string {
	prefix := s
	const keep = 4
	if len(prefix) > keep {
		prefix = prefix[:keep]
	}
	return prefix + "***(len=" + strconv.Itoa(len(s)) + ")"
}
