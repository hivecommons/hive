package automerge

// A bot's PR that only a person merges, blocked only by failed checks the
// base branch does not require.
//
// The sweep lanes gate on required checks only, so a bot's PR they merge on
// their own goes through a red optional check; that PR is left alone here.
// This is the PR a lane handed to a person instead: a human-merge label
// (needs-owner-merge) or a manual-merge lane rule. Its person has to merge
// it, the merge-request relay refuses a PR with any failed check, and the hive
// never pushes to a branch another bot opened and regenerates. The human
// route still read its red check as the author's to fix and sent it to the
// fixing stage, 070 "the hive fixing this head" on the self-authored lane
// that sweeps trusted bots, with nothing working it and the person's inbox
// losing it each time the check went red. The stage pass now parks it at
// 085 with the check named, once per head, so a person decides: merge it by
// hand, re-run or fix the check, or close or hold it.

import (
	"context"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/authorkind"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// nonHiveBotAuthor returns the author login when obs is a PR another bot
// opened: a dependency bot (hgithub.IsDependencyBotAuthor), a "[bot]" login on
// a dependency bot's branch (hgithub.DependencyBotBranch), a login
// review.bot_authors names exactly, or an auto_merge.trusted_bot_authors
// login. Pattern entries of review.bot_authors (the default "*[bot]") are
// left out, as the CI-failure webhook does, so a contributor agent posting
// as an App with no origin marker is not taken for another bot. It is ""
// for this hive's App and agents (author/hive, the App login, an
// App-authored head), a contributor agent (author/clanker, which has a
// relay to fix its own PR), and a PR the hive adopted, which the hive
// pushes to.
func (c *Engine) nonHiveBotAuthor(obs stageObservation, pass *stageengine.PRPassFacts) string {
	if c == nil || (pass != nil && pass.AuthorIsApp) || obs.AuthorKind == authorkind.Hive || obs.AuthorKind == authorkind.Clanker {
		return ""
	}
	if hasLabelFold(obs.Labels, stagelabels.AdoptedByHive.Label()) {
		return ""
	}
	login := strings.TrimSpace(obs.Author)
	app := ""
	if c.transport != nil {
		app = c.transport.AppBotLogin()
	}
	if login == "" || (app != "" && strings.EqualFold(normalizeBotLogin(login), normalizeBotLogin(app))) {
		return ""
	}
	// A `renovate/` head ref alone is not a bot: anybody can name a branch
	// that. It counts only for a "[bot]" account, a self-hosted Renovate App.
	renovateApp := hgithub.DependencyBotBranch(obs.HeadRef, login) && strings.HasSuffix(strings.ToLower(login), "[bot]")
	if hgithub.IsDependencyBotAuthor(login) || renovateApp || c.isTrustedBotLaneAuthor(login) {
		return login
	}
	if c.reviewBotAuthors != nil {
		var exact []string
		for _, p := range c.reviewBotAuthors() {
			if p = strings.TrimSpace(p); p != "" && !strings.HasPrefix(p, "*") {
				exact = append(exact, p)
			}
		}
		if review.IsBotAuthor(login, exact, app) {
			return login
		}
	}
	return ""
}

// botAuthorOptionalRed returns the 085 reason when obs is another bot's PR
// that only a person merges and whose only red checks failed and are not
// required; "" otherwise.
//
// Both modes need stageengine.BotAuthorOptionalRedApplies (the route's
// evidence: a person's merge no approval releases, no gate, no conflict,
// no reviewer question or change request, no required check reported
// missing, not green) and a non-hive bot author.
//
//   - Handing off (no park on this head yet): the route sent the head to
//     its fixing stage for the red checks (reason "check-failing:<name>"),
//     the digest was read with nothing still running, every red check
//     concluded failure or timed_out (a cancelled, action_required,
//     startup_failure or stale run is another problem), and the base's
//     required set is known, not empty and holds none of them.
//   - Keeping it (the prior record is this park on the same head,
//     stageengine.BotAuthorOptionalRedKeep): the reason stays as recorded
//     while the checks re-run, or the digest or the required set could not
//     be read, so the PR does not drop to 050/060 and come back. Only
//     positive evidence ends it: a green head or a new head, a red check
//     the known required set holds, or what the evidence test above reads.
func (c *Engine) botAuthorOptionalRed(ctx context.Context, tracker *StageTracker, obs stageObservation, pass *stageengine.PRPassFacts, verdict stageVerdict, prev stagelabels.Record, hadPrev bool, now time.Time) string {
	if c == nil || tracker == nil || pass == nil {
		return ""
	}
	keep := stageengine.BotAuthorOptionalRedKeep(prev, hadPrev, obs.HeadSHA)
	if !stageengine.BotAuthorOptionalRedApplies(verdict, obs, pass.Route, keep) || c.nonHiveBotAuthor(obs, pass) == "" {
		return ""
	}
	e := pass.Route
	required := c.headRequiredChecks(ctx, tracker, obs, now)
	if keep {
		if e.Checks.Known {
			for _, name := range e.Checks.Red {
				if required[strings.TrimSpace(name)] {
					return ""
				}
			}
		}
		return strings.TrimSpace(prev.Reason)
	}
	if _, ok := strings.CutPrefix(obs.Reason, "check-failing:"); !ok || verdict.Stage != fixingStage(obs) || !e.Checks.Known || e.Checks.Pending > 0 || len(required) == 0 {
		return ""
	}
	failed := map[string]bool{}
	for _, name := range e.Checks.Failed {
		failed[strings.TrimSpace(name)] = true
	}
	var red []string
	for _, name := range e.Checks.Red {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		if !failed[name] || required[name] {
			return ""
		}
		red = append(red, name)
	}
	return stagelabels.BotAuthorOptionalRedReason(red)
}
