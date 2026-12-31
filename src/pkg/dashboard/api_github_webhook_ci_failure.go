package dashboard

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// auditActionCIFailureKick is the activity-log action for a webhook
// CI-failure signal that kicked an agent or nudged the contributor lane.
const auditActionCIFailureKick = "ci_failure_kick"

// CIFailureKickOutcome is what the governor-side CIFailureKick hook reports
// for one hive-authored PR signal.
type CIFailureKickOutcome struct {
	// Agent is the agent the PR was attributed to ("" when unattributed).
	Agent string `json:"agent,omitempty"`
	// Kicked is true when a targeted kick was dispatched.
	Kicked bool `json:"kicked"`
	// Reason names why no kick went out (paused, cooldown, …).
	Reason string `json:"reason,omitempty"`
}

// ciFailureReaction is the per-PR record the webhook response carries.
type ciFailureReaction struct {
	Number  int    `json:"number"`
	Check   string `json:"check"`
	Route   string `json:"route"`
	Agent   string `json:"agent,omitempty"`
	Outcome string `json:"outcome"`
}

// reactToCIFailure turns a failed-check delivery into "ci failure signals"
// and reacts to each one now rather than on the next sweep: a hive-authored
// PR goes to the CIFailureKick hook (targeted kick of the owning agent); a
// contributor PR goes to SweepNudge (the contributor lane / stage 072 path);
// a PR another bot opened goes to SweepNudge too, for a targeted re-sweep,
// and is logged as that, since no contributor fixes a bot's branch.
// Agents never watch or poll CI themselves — this out-of-band signal, or
// the sweep as fallback, is the only detection. Guards: config flag, repo
// pause, dedup per head+check, and the per-head kick cooldown.
func (s *Server) reactToCIFailure(res github.WebhookEventResult) []ciFailureReaction {
	f := res.CIFailure
	if f == nil || s == nil || s.deps == nil {
		return nil
	}
	store := github.CIFailureSignals()
	var integrationContext *github.IntegrationFailureContext
	memberHead := ""
	if owner, context, head := s.integrationFailureOwner(res.Repo, f); owner != nil {
		copyFailure := *f
		copyFailure.PRs = []github.CIFailurePR{*owner}
		f = &copyFailure
		integrationContext, memberHead = context, head
	}
	if len(f.PRs) == 0 {
		store.RecordUnmatched()
		return nil
	}
	// owner/name as the payload reports it: the sweep trigger, the repo
	// pause predicate and the signal store all accept that form.
	repo := res.Repo
	if repo == "" {
		repo = res.ConfiguredRepo
	}
	cfg := s.deps.Config
	enabled := cfg == nil || cfg.CIFailureWebhookKick()
	repoPaused := cfg != nil && cfg.IsRepoPaused(repo)
	cooldown := cfg.CIFailureKickCooldown()
	now := time.Now().UTC()

	var out []ciFailureReaction
	for _, pr := range f.PRs {
		sig := github.CIFailureSignal{
			Repo: repo, Number: pr.Number, HeadSHA: f.HeadSHA, HeadRef: pr.HeadRef, Check: f.Check,
			Conclusion: f.Conclusion, DetailsURL: f.DetailsURL, Title: pr.Title,
			Author: pr.Author, HiveAuthored: pr.HiveAuthored, At: now,
		}
		if integrationContext != nil {
			sig.Integration, sig.HeadSHA = integrationContext, memberHead
		}
		r := ciFailureReaction{Number: pr.Number, Check: f.Check, Route: "contributor"}
		otherBot := !pr.HiveAuthored && ciFailureOtherBotAuthor(cfg, pr.Author)
		switch {
		case pr.HiveAuthored:
			r.Route = "agent"
		case otherBot:
			r.Route = "bot"
		}
		if pr.Train {
			// The merge engine splits a red train itself; an agent that
			// pushes a fix to it closes it (hivecommons/hive#28351).
			r.Route, r.Outcome = "merge engine", ciFailureTrainOutcome
			out = append(out, r)
			continue
		}
		if pr.HiveAuthored && pr.Draft {
			// Drafts stay out of the repair lane until ready, as in the
			// sweep's ci-failing.json (hivecommons/hive#25941). Not recorded,
			// so the ready PR's same head and check still kick.
			r.Outcome = ciFailureDraftOutcome
			out = append(out, r)
			continue
		}
		fresh := store.Record(sig)
		switch {
		case !fresh:
			r.Outcome = "duplicate"
		case !enabled:
			r.Outcome = "disabled"
		case repoPaused:
			r.Outcome = "repo paused"
		case pr.HiveAuthored:
			r.Agent, r.Outcome = s.kickForCIFailure(sig)
		case otherBot:
			// Another bot opened this PR and regenerates its branch: no
			// contributor can push to it and the hive does not fix it. The
			// targeted re-sweep still helps (the stage pass hands such a PR
			// to a person when it waits on one), so it runs as for any PR;
			// only the words say what it is.
			r.Outcome = s.nudgeForCIFailure(sig, cooldown, ciFailureBotResweep, ciFailureBotResweep)
		default:
			r.Outcome = s.nudgeForCIFailure(sig, cooldown, "nudged contributor lane", "nudged")
		}
		out = append(out, r)
	}
	return out
}

// ciFailureBotResweep is the reaction outcome and activity wording for a
// failed check on a PR another bot opened.
const ciFailureBotResweep = "bot-authored: re-swept, no contributor fix"

// ciFailureDraftOutcome is the reaction outcome for a failed check on a
// hive-authored draft PR: no kick until the PR is ready for review.
const ciFailureDraftOutcome = "draft"

// ciFailureTrainOutcome is the reaction outcome for a failed check on a merge
// train's own pull request: nobody is kicked.
const ciFailureTrainOutcome = "merge train"

// ciFailureOtherBotAuthor reports a PR author that is another bot: a
// dependency bot (github.IsDependencyBotAuthor) or a login review.bot_authors
// names exactly. Pattern entries (the default "*[bot]") are left out, so a
// contributor agent that posts as an App is still a contributor here. The
// caller has already ruled out the hive's own PRs.
func ciFailureOtherBotAuthor(cfg *config.Config, author string) bool {
	if github.IsDependencyBotAuthor(author) {
		return true
	}
	var rc config.ReviewConfig
	if cfg != nil {
		rc = cfg.Review
	}
	var exact []string
	for _, p := range rc.EffectiveBotAuthors() {
		if p = strings.TrimSpace(p); p != "" && !strings.HasPrefix(p, "*") {
			exact = append(exact, p)
		}
	}
	return review.IsBotAuthor(author, exact, "")
}

func (s *Server) kickForCIFailure(sig github.CIFailureSignal) (agent, outcome string) {
	if s.deps.CIFailureKick == nil {
		return "", "no kick hook"
	}
	res := s.deps.CIFailureKick(sig)
	if res.Agent != "" {
		github.CIFailureSignals().SetAgent(sig.Repo, sig.Number, res.Agent)
	}
	if !res.Kicked {
		if res.Reason == "" {
			res.Reason = "not kicked"
		}
		return res.Agent, res.Reason
	}
	s.logCIFailureReaction(sig, fmt.Sprintf("kicked agent %s", res.Agent), res.Agent)
	return res.Agent, "kicked"
}

// nudgeForCIFailure schedules a targeted automerge pass for the PR, once
// per head within the cooldown, logging what and answering outcome.
func (s *Server) nudgeForCIFailure(sig github.CIFailureSignal, cooldown time.Duration, what, outcome string) string {
	if s.deps.SweepNudge == nil {
		return "no sweep nudge"
	}
	if !github.CIFailureSignals().AllowKick(sig.Repo, sig.Number, sig.HeadSHA, cooldown) {
		return "cooldown"
	}
	s.deps.SweepNudge(sig.Repo, sig.Number)
	s.logCIFailureReaction(sig, what, "")
	return outcome
}

// logCIFailureReaction writes the one-line activity entry
// "CI failed on #N (check) — kicked agent X".
func (s *Server) logCIFailureReaction(sig github.CIFailureSignal, what, agent string) {
	if s.audit == nil {
		return
	}
	line := fmt.Sprintf("CI failed on #%d (%s) — %s", sig.Number, sig.Check, what)
	if s.logger != nil {
		s.logger.Info("github webhook: "+line, "repo", sig.Repo, "head", shortSHA(sig.HeadSHA), "details", sig.DetailsURL)
	}
	s.audit.LogRecord("system", auditActionCIFailureKick, line, agent, sig.Repo, sig.Number)
}
