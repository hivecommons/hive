package review

import (
	"regexp"
	"strings"
)

// A reviewer that could not read the PR is told to say so with
// requires_human (buildReadInstruction) rather than guess. That is the right
// answer when the diff is genuinely unreviewable — too large, masked — and a
// person has to look. It is the wrong answer when the cause is the hive's own
// plumbing: the agent's GitHub API cap (agents.github_api_hourly_cap, the
// proxy's 429), GitHub's rate limit, or a gh the agent could not use at all
// because its per-agent scoped token was never delivered. Then nothing about
// the PR needs a person; the read has to be tried again once the limit
// resets or the token arrives.
//
// Recorded as a verdict, that report did real damage
// (projectbluefin/testsuite#1116, 2026-11-07): five perspectives each wrote
// "requires human: could not read the delta: every GitHub read returned HTTP
// 429 … Not reviewed". The security one counted as "the security review
// withheld approval" (IsSecuritySensitiveFinding), the PR parked at
// stage/085-needs-decision, and the owner's delegate asked a person to rule
// on a security finding that did not exist. On a contributor PR without the
// security one, the same requires_human would have resolved hands-free to
// approve — an unread head marked merge-eligible.
//
// The missing token did the same (2026-11-28): a reviewer replica whose
// token cache was never provisioned had every gh call refused by the wrapper
// with reason=token_cache_unavailable, and wrote "Could not review head …:
// the per-agent GitHub token for reviewer-3 is missing". There was no proxy
// record (CapStoppedReviewReason) and no rate-limit words, so all five
// perspectives were recorded as requires_human, the security one became
// "the security review withheld approval", and the PR parked at 085 with
// nothing re-asking it while the head stayed the same.
//
// UnreadableReviewReason recognises such a report, so the relay can decline
// to record it as a verdict: the dispatch row it answered stays open,
// expires after review.pending_ttl, and the planner asks again. Each such
// expiry spends review.max_redispatch like any other, so a reviewer that can
// never read still reaches a person.

// unreadableReviewTerms say the reviewer did not read the change.
var unreadableReviewTerms = []string{
	"could not read", "couldn't read", "cannot read", "can't read", "unable to read",
	"not readable", "unreadable", "could not fetch", "couldn't fetch", "unable to fetch",
	"could not load", "could not access", "unable to access", "not reviewed",
	"could not review", "unable to review", "could not be read",
}

// rateLimitCauseRe names a rate limit as the reason: an HTTP 429, GitHub's
// rate limit (primary or secondary), or the hive proxy's per-agent hourly
// API cap. "429" is matched as a whole number so a line number or count that
// happens to contain it does not.
var rateLimitCauseRe = regexp.MustCompile(`(?i)(?:\b429\b|too many requests|rate[- ]?limit|hourly cap|api cap|api (?:hourly )?budget|quota exhausted|quota exceeded)`)

// ghUnusableCauseRe names a gh the agent could not use at all as the reason.
// It matches the gh wrapper's two stable reason codes for that
// (docs/github-cli-compact.md, "Denial format") in the wrapper's refusal
// form, "reason=<code>" or the code a few words after "refused":
// token_cache_unavailable (the per-agent scoped token was not delivered) and
// gh_unavailable (no real gh in the image). The wrapper's other codes are
// policy, such as enumeration_disabled, surface_allowlist or the mode_*
// gates: an agent refused one of those can still read the PR another way,
// and a refusal can be deliberate, so they do not count. It also matches
// the plain wording for the missing token: a per-agent or scoped token, or
// the token cache, said to be missing, absent, not delivered, not
// provisioned or unavailable.
//
// Those words also describe code that handles the token ("the fallback reads
// the per-agent token and, when it is missing, …"), so the check only reads
// the first sentence of a report that opens by saying it could not read the
// change (ghUnusableReviewSentence). Unlike a rate limit, this cause is not
// matched anywhere in the text.
var ghUnusableCauseRe = regexp.MustCompile(`(?i)(?:\breason=(?:token_cache_unavailable|gh_unavailable)\b|` +
	`\brefused\b[^.;\n]{0,30}?\b(?:token_cache_unavailable|gh_unavailable)\b|` +
	`\b(?:per-agent|scoped)\b[\w' -]{0,20}?\btoken\b[^.;\n]{0,80}?\b(?:missing|absent|undelivered|unavailable|not (?:been )?(?:delivered|provisioned|present|found)|never (?:been )?(?:delivered|provisioned))\b|` +
	`\btoken[- ]cache\b[^.;\n]{0,80}?\b(?:missing|absent|unavailable|unreadable|not (?:been )?(?:delivered|provisioned|present|found)|never (?:been )?(?:delivered|provisioned))\b)`)

// ghUnusableReviewSentence reports whether text opens by saying the
// reviewer could not read the change and names an unusable gh as the cause
// in that same first sentence. Both reports the missing token produced did:
// "Could not review head …: the per-agent GitHub token for reviewer-3 is
// missing (… reason=token_cache_unavailable)". The first sentence ends at
// the first newline or at a ". " before a capital letter, so a period inside
// a path or a SHA range does not end it.
func ghUnusableReviewSentence(text string) bool {
	sentence := strings.TrimSpace(text)
	if i := strings.IndexByte(sentence, '\n'); i >= 0 {
		sentence = sentence[:i]
	}
	for i := 0; i+2 < len(sentence); i++ {
		if sentence[i] == '.' && sentence[i+1] == ' ' && sentence[i+2] >= 'A' && sentence[i+2] <= 'Z' {
			sentence = sentence[:i]
			break
		}
	}
	lower := strings.ToLower(sentence)
	opens := false
	for _, term := range unreadableReviewTerms {
		if strings.HasPrefix(lower, term) {
			opens = true
			break
		}
	}
	return opens && ghUnusableCauseRe.MatchString(sentence)
}

// UnreadableReviewReason reports whether r is a requires_human that only
// says the reviewer could not read the PR because of the hive's own
// plumbing (a rate limit, or a gh it could not use because its token was not
// delivered), and returns the reviewer's own summary as the reason.
//
// It is deliberately narrow. The report must:
//   - be requires_human (an approve or changes_requested is a judgement);
//   - not carry the reviewer's explicit high-risk marker;
//   - not ask a decision question (the needs-decision marker): a reviewer
//     that asks the owner something read enough to ask it, even when the
//     PR it read is about rate limits;
//   - raise no in-scope finding (a finding means it read something);
//   - say, in its summary or decision question, both that it could not read
//     the change and that a rate limit was the cause; or open its summary
//     or decision question with "could not read" (or the like) and name an
//     unusable gh in that first sentence (ghUnusableReviewSentence).
//
// A requires_human for a diff that is too large, or for any other reason
// than those, still parks the PR as before.
func UnreadableReviewReason(r PerspectiveReport) (string, bool) {
	if r.Verdict != VerdictRequiresHuman || r.DecisionRiskHigh || r.DecisionRequested {
		return "", false
	}
	for _, f := range r.Findings {
		if InScopeFinding(f) {
			return "", false
		}
	}
	text := strings.TrimSpace(r.Summary + "\n" + r.DecisionQuestion)
	if text == "" {
		return "", false
	}
	if rateLimitCauseRe.MatchString(text) {
		lower := strings.ToLower(text)
		for _, term := range unreadableReviewTerms {
			if strings.Contains(lower, term) {
				return strings.TrimSpace(r.Summary), true
			}
		}
	}
	if ghUnusableReviewSentence(r.Summary) || ghUnusableReviewSentence(r.DecisionQuestion) {
		return strings.TrimSpace(r.Summary), true
	}
	return "", false
}

// CapStoppedReviewReason reports whether r is a requires_human that the
// relay should set aside because the hive proxy refused the reviewer's
// GitHub reads during the session (its agents.github_api_hourly_cap or the
// shared reserve floor). The caller supplies that fact from the proxy's own
// record; this decides only whether the report is the kind such a refusal
// can produce. It returns the reviewer's summary as the reason.
//
// UnreadableReviewReason needs the reviewer to say, in words it knows, that
// a rate limit kept it from reading. Reviewers do not keep to those words:
// on projectbluefin/utah-packages#959 (2026-11-09) the reviewer wrote
// "GitHub reads stopped at the user's request after the hourly cap; …
// could not be verified", and on projectbluefin/utah#1161 "not assessed:
// GitHub API cap prevented reading". Each parked its PR at 085. The cap
// event itself is the evidence, so the wording does not matter here.
//
// The report must:
//   - be requires_human (an approve or changes_requested is a judgement);
//   - not carry the reviewer's explicit high-risk marker;
//   - raise no in-scope finding (a finding is something it read and judged);
//   - not name a PR that already carries the change (RedundantOf), which the
//     hive's own already-landed close acts on.
//
// A decision question does not keep it: a session the proxy cut short asks
// for "a review with access to the changes" (projectbluefin/finpilot#659),
// and a real question is asked again by the re-review that reads the PR.
func CapStoppedReviewReason(r PerspectiveReport) (string, bool) {
	if r.Verdict != VerdictRequiresHuman || r.DecisionRiskHigh || r.RedundantOf > 0 {
		return "", false
	}
	for _, f := range r.Findings {
		if InScopeFinding(f) {
			return "", false
		}
	}
	reason := strings.TrimSpace(r.Summary)
	if reason == "" {
		reason = strings.TrimSpace(r.DecisionQuestion)
	}
	if reason == "" {
		reason = "requires_human from a review session the hive proxy refused GitHub reads"
	}
	return reason, true
}
