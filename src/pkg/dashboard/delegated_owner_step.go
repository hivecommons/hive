package dashboard

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/delegatedecision"
)

// A decision the hive leaves to the owner. The preview used to say "Recommend
// only: ..." over a "Let hive do that" button that posted a comment and
// changed nothing (hivecommons/hive#26177). It now says what the owner has to
// do, and its button does that.

// delegatedCannotLead opens the answer to a click on such a decision; the
// dialog's eyebrow says the same words.
const delegatedCannotLead = "Hive cannot do this; you need to: "

// decisionActionOpen opens the item on GitHub, for a step taken there.
const decisionActionOpen = "open"

// delegatedLeftBehindMax caps the files a superseded close lists.
const delegatedLeftBehindMax = 10

// delegatedOwnerAction is the button that takes the owner's step: the row
// action for it where the dashboard has one, else the item on GitHub.
func (s *Server) delegatedOwnerAction(in delegatedecision.Input, d delegatedecision.Decision) StageTrackerDecisionOption {
	pr := in.Kind == delegatedecision.KindPR
	switch d.Rule {
	case delegatedecision.RuleHold:
		return decisionOption(decisionActionRelease, "Release the hold", true, "")
	case delegatedecision.RuleOwnerQuestion:
		return decisionOption(decisionActionDirection, "Answer the question", true, "")
	case delegatedecision.RuleCompetingOptions, delegatedecision.RuleAdoptedSecurityFinding:
		return decisionOption(decisionActionDirection, "Give direction", true, "")
	case "hive-policy", delegatedecision.RuleHumanOnly, delegatedecision.RuleSameIssueClaimConflict:
		return decisionOption(decisionActionApprove, "Approve", true, "")
	case "sentinel-untrusted":
		return decisionOption(gateActionConfirmSentinel, delegatedPlanConfirmVerb, true, "")
	case delegatedecision.RuleAbandonedStale:
		return decisionOption(decisionActionCloseWontfix, "Close as stale", true, "")
	case delegatedRuleAdoptionLooped:
		return decisionOption(decisionActionCloseWontfix, "Close it", true, "")
	case delegatedecision.RuleHiveSuperseder:
		if in.SignOffQuestion && strings.TrimSpace(in.HiveSupersederHardStop) == "" {
			return decisionOption(decisionActionDirection, "Answer the question", true, "")
		}
	case delegatedecision.RuleCoveredByOtherPR:
		if pr && !in.RepoPaused {
			return decisionOption(decisionActionCloseWontfix, "Close it", true, "")
		}
	case delegatedecision.RuleCapabilityGap:
		if url := s.blockerOptionsContext().AppSettingsURL; url != "" {
			o := decisionOption("open:app-settings", "Open App settings", true, "")
			o.URL = url
			return o
		}
	}
	return decisionOption(decisionActionOpen, "Open on GitHub", true, "")
}

// delegatedPlanOwnerStep turns the preview of a decision the hive leaves to
// the owner into that step and its button.
func (s *Server) delegatedPlanOwnerStep(plan *delegatedDecisionPlan, in delegatedecision.Input, d delegatedecision.Decision) {
	if !delegatedecision.LeavesToOwner(d) {
		return
	}
	plan.Cannot = true
	plan.Consequences = []string{}
	// A later write-access comment that moved the thread past the park text
	// (hivecommons/hive#26502) is already named in the preview wording; keep
	// it instead of replacing it with the bare option list.
	conflict := d.Rule == delegatedecision.RuleCompetingOptions && strings.TrimSpace(in.ConflictingRecommendation) != ""
	switch {
	case conflict:
		// plan.Summary stays as the wording set it.
	case d.Rule == delegatedecision.RuleCompetingOptions && len(in.Options) > 0:
		labels := make([]string, 0, len(in.Options))
		for _, o := range in.Options {
			labels = append(labels, o.Label)
		}
		plan.Summary = "say which option to build: " + strings.Join(labels, ", ")
	case d.Rule == delegatedHumanMergeRule:
		// The merge button beside it is the step; GitHub is the other way.
		plan.Summary = "Merge it yourself."
	case d.Verdict == delegatedecision.VerdictOwnerOnly:
		// The item's own question is the summary, whole: a question is never
		// cut in the dialog (hivecommons/hive#27810). OwnerStep carries
		// either a fixed sentence whose facts were checked (ownerAction) or
		// the item's own words.
		plan.Summary = strings.TrimSpace(delegatedecision.OwnerStep(d))
	default:
		plan.Summary = delegatedPlanPlain(delegatedecision.OwnerStep(d))
	}
	action := s.delegatedOwnerAction(in, d)
	if d.Verdict == delegatedecision.VerdictOwnerOnly {
		// Something only a person can do: the dialog says what is left in the
		// item's own words and offers the ways out: do it, hand it to an agent
		// (an issue only; the endpoint refuses a pull request), hold it, close
		// without it (hivecommons/hive#27810).
		action = decisionOption(decisionActionOwnerWillDo, delegatedOwnerStepDoIt, true, "")
		plan.Alternatives = nil
		if in.Kind == delegatedecision.KindIssue {
			plan.Alternatives = append(plan.Alternatives, decisionOption(decisionActionGiveBackToAgents, "Hand it to an agent with access", true, ""))
		}
		plan.Alternatives = append(plan.Alternatives, decisionOption(decisionActionHold, "Hold it", true, ""), decisionOption(decisionActionCloseWontfix, "Close without it", true, ""))
	}
	plan.OwnerAction = &action
}

// delegatedOwnerStepDoIt labels the owner-only plan's primary button: the
// owner takes the step it names, and the row records that.
const delegatedOwnerStepDoIt = "I will do it"

// delegatedLeftBehind lists the files a superseded pull request changed and
// the merged one did not, so nothing it carried is lost silently. "" when
// there are none or either list cannot be read.
func (s *Server) delegatedLeftBehind(ctx context.Context, repoFull string, number, merged int) string {
	if merged <= 0 {
		return ""
	}
	closed, err := s.delegatedPRFiles(ctx, repoFull, number)
	if err != nil {
		return ""
	}
	landed, err := s.delegatedPRFiles(ctx, repoFull, merged)
	if err != nil {
		return ""
	}
	return delegatedLeftBehindText(closed, landed, merged)
}

func delegatedLeftBehindText(closed, landed []*gh.CommitFile, merged int) string {
	var left []string
	for _, f := range closed {
		// A file the merged one renamed landed under its new name.
		if !slices.ContainsFunc(landed, func(l *gh.CommitFile) bool {
			return l.GetFilename() == f.GetFilename() || l.GetPreviousFilename() == f.GetFilename()
		}) {
			left = append(left, f.GetFilename())
		}
	}
	if len(left) == 0 {
		return ""
	}
	// A filename is the closed PR's author's own string, and each name is
	// wrapped in backticks inside a comment posted under the hive's name:
	// strip the characters that would break out of that code span.
	for i, f := range left {
		left[i] = strings.Map(func(r rune) rune {
			if r == '`' || r == '\n' || r == '\r' {
				return -1
			}
			return r
		}, f)
	}
	more := ""
	if n := len(left) - delegatedLeftBehindMax; n > 0 {
		left, more = left[:delegatedLeftBehindMax], fmt.Sprintf(" and %d more", n)
	}
	return "\n\nIt also changed files that #" + strconv.Itoa(merged) + " did not: `" + strings.Join(left, "`, `") + "`" + more + ". Open a new pull request for them if they are still wanted."
}

func (s *Server) delegatedPRFiles(ctx context.Context, repoFull string, number int) ([]*gh.CommitFile, error) {
	owner, repo, _ := strings.Cut(repoFull, "/")
	var out []*gh.CommitFile
	opts := &gh.ListOptions{PerPage: delegatedDecisionGatherLimit}
	for {
		files, resp, err := s.deps.GHClient.GoGitHub().PullRequests.ListFiles(ctx, owner, repo, number, opts)
		if err != nil {
			return nil, err
		}
		out = append(out, files...)
		if resp == nil || resp.NextPage == 0 {
			return out, nil
		}
		opts.Page = resp.NextPage
	}
}

// delegatedPreviewedMark separates the pressed button's label from the verdict
// the dialog showed ("Let hive do that · previewed close-superseded").
const delegatedPreviewedMark = " · previewed "

// delegatedCloseConfirmed reports that the person pressed the button under a
// preview of the close. An item that changed since, so that a close is now
// decided where something else was shown, is not confirmed.
func delegatedCloseConfirmed(chosen string) bool {
	_, previewed, ok := strings.Cut(chosen, delegatedPreviewedMark)
	return ok && strings.TrimSpace(previewed) == string(delegatedecision.VerdictCloseSuperseded)
}
