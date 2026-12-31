package stagelabels

import (
	"slices"
	"strings"
)

// AuthorRedChecks are the red checks on the head that the code can answer for.
// A fork guard waits for a maintainer's run, and a held check is red for a
// label (HeldChecks); neither is a reason to send the head to its author.
func (e Evidence) AuthorRedChecks() []string {
	if !e.Checks.Known {
		return nil
	}
	var red []string
	for _, name := range e.Checks.Red {
		if name = strings.TrimSpace(name); name != "" && !slices.Contains(e.ForkGuard, name) && !slices.Contains(e.HeldChecks, name) {
			red = append(red, name)
		}
	}
	return red
}

// OnlyOptionalRed is the one ruling on "only checks the base does not require
// are red": it returns those checks and true when the head has a red check of
// its own (AuthorRedChecks) and the base's required set holds none of them.
// A base that requires no check by name has no optional one either: every red
// check counts there and is fixed first (hivecommons/hive#29211). required nil
// means the set could not be read; an unknown base is not an empty one, and
// the answer is false either way.
func (e Evidence) OnlyOptionalRed(required map[string]bool) ([]string, bool) {
	red := e.AuthorRedChecks()
	if len(required) == 0 || len(red) == 0 || slices.ContainsFunc(red, func(name string) bool { return required[name] }) {
		return nil, false
	}
	return red, true
}

// The rest of this file holds the bot-author optional-red park's vocabulary: the 085
// reason the human route records for a bot's PR whose only red checks are
// ones the base branch does not require, and the route that hands the PR
// to a person with the check named.

// BotAuthorOptionalRedReason is the 085 reason for a bot's PR whose only
// red checks are not required (LaneReasonBotAuthorOptionalRedPrefix), named
// by the first of them; "" when checks names none.
func BotAuthorOptionalRedReason(checks []string) string {
	for _, c := range checks {
		if c = strings.TrimSpace(c); c != "" {
			return LaneReasonBotAuthorOptionalRedPrefix + c
		}
	}
	return ""
}

// ParseBotAuthorOptionalRed returns the check a
// LaneReasonBotAuthorOptionalRedPrefix reason names, and whether reason is
// one.
func ParseBotAuthorOptionalRed(reason string) (string, bool) {
	check, ok := strings.CutPrefix(strings.TrimSpace(reason), LaneReasonBotAuthorOptionalRedPrefix)
	check = strings.TrimSpace(check)
	return check, ok && check != ""
}

// BotAuthorOptionalRedRoute is the 085 route for a PR another bot opened
// that only a person merges, parked with reason (a
// LaneReasonBotAuthorOptionalRedPrefix reason) because the only red checks
// on head failed and are ones the base branch does not require. bot is the
// PR's author login. The merge-request relay refuses a PR with any failed
// check, the hive does not push to the bot's branch, and nothing the hive
// does to the branch changes what the check reports about the bump, so the
// comment hands the PR to a person with the check named, once per head.
// The route is built from the reason alone, so a pass that keeps the park
// while the checks re-run writes the same comment and never edits it.
func BotAuthorOptionalRedRoute(head, bot, reason string) Route {
	bot = strings.TrimSpace(bot)
	what := "a check the base branch does not require failed"
	if check, ok := ParseBotAuthorOptionalRed(reason); ok {
		what = "the non-required check `" + check + "` failed"
	}
	return Route{
		Stage:          NeedsDecision,
		Reasons:        []string{what + " on head " + ShortSHA(head) + ", and only checks the base branch does not require are red: this PR needs a person to merge it, the merge-request relay refuses a PR with any failed check, and the hive does not push to a branch that " + bot + " opened and regenerates"},
		Head:           head,
		ActionsHeading: "Your options:",
		Actions: []string{
			"**Merge it by hand**: when the failure is acceptable for this update, merge the PR yourself.",
			"**Re-run or fix the check**: re-run it when the failure looks flaky, or fix the cause on the base branch so " + bot + "'s next run brings it in.",
			"**Close or hold it**: close the PR, or put a hold on it, when this update should not land yet.",
		},
	}
}
