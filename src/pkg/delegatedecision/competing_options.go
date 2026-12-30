package delegatedecision

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Competing options on a parked issue. An issue that asks its owner to pick
// one of several alternatives (projectbluefin/utah#920: carry the tools in
// the image, a `ujust` recipe, or a -dx flavor) used to fall to
// default-approve, whose "approve the direction" recorded no choice, so the
// claiming agent picked one itself. The delegate now goes with an option only
// when the issue recommends one, and names it in the recorded decision;
// otherwise it leaves the choice to a person.

const (
	// RuleRecommendedOption approves the option the issue itself recommends.
	RuleRecommendedOption = "recommended-option"
	// RuleCompetingOptions refuses: the issue offers options and recommends
	// none, so choosing is the owner's.
	RuleCompetingOptions = "competing-options"
)

// Option is one alternative a parked issue offers its owner: its label as
// the issue writes it ("A", "2") and a one-line summary.
type Option struct {
	Label   string `json:"label"`
	Summary string `json:"summary,omitempty"`
	// Untrusted marks an option read from an issue body a non-hive account
	// wrote: its summary is reporter prose and is never quoted into the
	// owner-attributed decision, which names the option by label alone.
	Untrusted bool `json:"untrusted,omitempty"`
	// Unread marks an option named by letter whose own words were not found,
	// so no safety rail could check what it proposes (hivecommons/hive#27810).
	Unread bool `json:"unread,omitempty"`
}

// UnreadOptions lists the labels of the options marked Unread.
func UnreadOptions(options []Option) []string {
	var out []string
	for _, o := range options {
		if o.Unread {
			out = append(out, o.Label)
		}
	}
	return out
}

// Name is the option as a decision names it: "option 2: A ujust recipe".
func (o Option) Name() string {
	name := "option " + o.Label
	if s := strings.TrimSpace(o.Summary); s != "" && !o.Untrusted {
		name += ": " + s
	}
	return name
}

// optionRecommendedRE marks an option the issue itself presents as the
// recommended one: "(recommended)", "Recommended:", "preferred", or a
// check / star glyph beside it. It is read from the option's own text, so an
// issue that offers options and marks exactly one needs no separate
// recommendation line for the delegate to go with it (hivecommons/hive#25695,
// #25319, #1200, #837: in every observed case a single option was marked and
// the owner then replied "/hive approve" or "go with the recommendation").
var optionRecommendedRE = regexp.MustCompile(`(?i)\b(?:recommended|recommendation|preferred|prefer)\b|✅|⭐|★`)

// irreversibleOptionRE names an action a delegate must not approve without a
// person: deleting or destroying data, force-pushing, rewriting history or
// revoking access. A choice that proposes one is not reversible, so it stays
// the owner's.
var irreversibleOptionRE = regexp.MustCompile(`(?i)\b(?:delete|drop|destroy|purge|wipe|force[- ]?push|rewrite history|revoke|terminate)\b`)

// crossRepoScopeRE names an ask whose fix lives in another repository. Closing
// cross-repo or out-of-scope work is a person's call, never the delegate's
// (Danathar/goodreads-mcp#1569), so a competing-options choice that reads as
// one is refused rather than approved.
var crossRepoScopeRE = regexp.MustCompile(`(?i)\b(?:different repo(?:sitory)?|another repo(?:sitory)?|other repo(?:sitory)?|cross[- ]repo|out[- ]of[- ]scope|out of scope)\b`)

// credentialOptionRE names an option that creates an access token or a key.
// issueOwnerAskRE leaves the bare word token out, because prose mentions tokens
// all the time; an option that creates one is a step only the owner can take
// (hivecommons/hotshot#456).
var credentialOptionRE = regexp.MustCompile(`(?i)\b(?:add|create|generate|issue|mint|provision)\b[^\n.]{0,30}\b(?:access|classic|deploy|fine-grained|scoped)\s+(?:keys?|tokens?)\b`)

// optionNeedsCredential reports an option whose own step is to create or change
// a credential or a permission. No agent can do that, so approving it for
// agents only sends one to report that the step is the owner's.
func optionNeedsCredential(o Option) bool {
	return credentialOptionRE.MatchString(o.Summary) || issueOwnerAskRE.MatchString(o.Summary)
}

// recommendedChoice is the option the issue recommends: the one the caller
// read out of the text (RecommendedOption), else the single option that marks
// itself recommended. ok is false when none is recommended or when more than
// one is — "exactly one" is the bar, so two marked options are still a choice
// for a person (console#25417).
func recommendedChoice(in Input) (Option, bool) {
	if r := strings.TrimSpace(in.RecommendedOption); r != "" {
		for _, o := range in.Options {
			if o.Label == r {
				return o, true
			}
		}
		// A recommendation that names none of the offered options is no
		// recommendation at all.
		return Option{}, false
	}
	var marked []Option
	for _, o := range in.Options {
		if optionRecommendedRE.MatchString(o.Summary) {
			marked = append(marked, o)
		}
	}
	if len(marked) == 1 {
		return marked[0], true
	}
	return Option{}, false
}

// reversibleOption reports whether approving the chosen option is a
// reversible action: an issue-side direction (a comment plus a label), not a
// delete, force-push, history rewrite, revocation or a cross-repo close. A
// caller may also mark the item irreversible outright (Input.Irreversible).
func reversibleOption(in Input) bool {
	if in.Irreversible {
		return false
	}
	body := firstLines(in.Body, 12)
	if irreversibleOptionRE.MatchString(in.headline()) || irreversibleOptionRE.MatchString(body) {
		return false
	}
	if crossRepoScopeRE.MatchString(in.headline()) || crossRepoScopeRE.MatchString(body) {
		return false
	}
	for _, o := range in.Options {
		if irreversibleOptionRE.MatchString(o.Summary) || crossRepoScopeRE.MatchString(o.Summary) {
			return false
		}
	}
	return true
}

// competingOptionsRefusal is the refusal an issue with several options and no
// single recommendation gets: the choice is a person's.
func competingOptionsRefusal(in Input, labels []string) Decision {
	return Decision{
		Verdict: VerdictRefused, Rule: RuleCompetingOptions, KeepsPark: true,
		Text: "choose one of #" + strconv.Itoa(in.Number) + "'s options with Give direction",
		Rationale: fmt.Sprintf("the issue asks a person to choose between %d options (%s) and recommends none; the hive does not pick one for you",
			len(in.Options), strings.Join(labels, ", ")),
	}
}

// competingOptionsDecision decides an issue that offers two or more options:
// it goes with the single option the issue recommends when that choice is
// reversible and the item is not the owner's own; otherwise it refuses. ok is
// false for an issue offering fewer than two options.
func competingOptionsDecision(in Input) (Decision, bool) {
	if len(in.Options) < 2 {
		return Decision{}, false
	}
	labels := make([]string, 0, len(in.Options))
	for _, o := range in.Options {
		labels = append(labels, o.Label)
	}
	// An owner-only subject or an irreversible / cross-repo choice is never
	// auto-approved, whatever one option recommends.
	if OwnerOnly(in) || !reversibleOption(in) {
		return Decision{
			Verdict: VerdictRefused, Rule: RuleCompetingOptions, KeepsPark: true,
			Text: "choose one of #" + strconv.Itoa(in.Number) + "'s options with Give direction",
			Rationale: fmt.Sprintf("the issue offers %d options (%s) but the choice is either the owner's alone or not reversible; the hive does not pick one for you",
				len(in.Options), strings.Join(labels, ", ")),
		}, true
	}
	if conflict := strings.TrimSpace(in.ConflictingRecommendation); conflict != "" {
		// A person with write access recommended differently after the
		// text the recommendation was read from: the thread moved past it,
		// and picking either side is a person's call, not the delegate's.
		return Decision{
			Verdict: VerdictRefused, Rule: RuleCompetingOptions, KeepsPark: true,
			Text:      "choose one of #" + strconv.Itoa(in.Number) + "'s options with Give direction",
			Rationale: conflict + "; the hive does not pick between them for you",
		}, true
	}
	if unread := UnreadOptions(in.Options); len(unread) > 0 {
		return Decision{
			Verdict: VerdictRefused, Rule: RuleCompetingOptions, KeepsPark: true,
			Text: "choose one of #" + strconv.Itoa(in.Number) + "'s options with Give direction",
			Rationale: "the hive could not read what these options propose: " + strings.Join(unread, ", ") +
				", so it cannot check that a pick is safe and does not make one for you",
		}, true
	}
	chosen, ok := recommendedChoice(in)
	if !ok {
		return competingOptionsRefusal(in, labels), true
	}
	if optionNeedsCredential(chosen) {
		text := ownerStepLead + "do the recommended option yourself (" + strings.TrimSuffix(chosen.Name(), ".") + "), then remove `decision-needed` and `needs-owner`; or give another direction"
		return Decision{
			Verdict: VerdictOwnerOnly, Rule: "owner-only", Text: text, KeepsPark: true,
			Rationale: "the recommended option creates or changes a credential or a permission, which only the owner can do",
			Actions: []Action{
				{Kind: ActionLabelsAdd, Labels: []string{LabelNeedsOwner, LabelDecisionNeeded}},
				{Kind: ActionRecommendOnly, Text: text},
			},
		}, true
	}
	d := approveIssue(RuleRecommendedOption, "go with "+chosen.Name(),
		fmt.Sprintf("the issue offers %d options and recommends option %s", len(in.Options), chosen.Label))
	d.Option = &chosen
	return d, true
}
