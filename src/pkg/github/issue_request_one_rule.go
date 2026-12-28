package github

import (
	"context"
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/decisionpolicy"
)

// oneRuleBareQuestionNote is what an agent's park request reads back when it
// asked a person a question without proposing anything.
const oneRuleBareQuestionNote = "Hive did not park this: the request asks a person to decide and proposes no options and no recommendation. " +
	"The hive asks for a choice only on a proposal (hivecommons/hive#27691): post the options with the one you recommend, or carry on with your best reading."

// oneRuleDecisionDowngrade applies the one rule for asking a person
// (pkg/askpolicy) to an agent's request to park an issue on a decision: the
// issue asks only when the request proposes options or a recommendation. A
// bare "a person must decide" is not parked; the agent is told to propose.
// With the rule off or reporting, nothing is downgraded.
func (c *Client) oneRuleDecisionDowngrade(title, body string) issueDecisionDowngrade {
	if c.OneRuleMode() != config.OneRuleModeEnforce {
		return issueDecisionDowngrade{}
	}
	facts := decisionRequestFacts(title, body)
	if c.OneRuleSettings().Decide(facts) != nil {
		return issueDecisionDowngrade{}
	}
	question := decisionQuestionSummary(title, body)
	return issueDecisionDowngrade{Active: true, Question: question, Note: oneRuleBareQuestionNote}
}

// ownOpenPRDecisionDowngrade keeps an agent's decision request on repo#number
// from parking the issue when the hive's own open pull request already closes
// it: the question belongs on that pull request (hivecommons/hive#27696). A
// request on a risk only a person may take, or on a step only the owner can
// do, still parks, and so does everything unless the one rule is enforced.
func (c *Client) ownOpenPRDecisionDowngrade(ctx context.Context, repo string, number int, title, body string) issueDecisionDowngrade {
	if c.OneRuleMode() != config.OneRuleModeEnforce ||
		decisionpolicy.EffectivePolicy(c.getAgentIssueDecisionPolicy()) == decisionpolicy.PolicyEscalate {
		return issueDecisionDowngrade{}
	}
	text := strings.TrimSpace(title + "\n" + body)
	if decisionpolicy.Classify(text).Escalate || decisionpolicy.IsOwnerAction(text) {
		return issueDecisionDowngrade{}
	}
	pr := c.ownOpenPRClosing(ctx, repo, number)
	if pr == 0 {
		return issueDecisionDowngrade{}
	}
	return issueDecisionDowngrade{
		Active:   true,
		Question: decisionQuestionSummary(title, body),
		OwnPR:    pr,
		Note: fmt.Sprintf("Hive did not park this: its own open pull request #%d already closes this issue. "+
			"Continue on #%d, and put any question that is still open there.", pr, pr),
	}
}

// decisionRequestFacts reads what a park request proposes: the options it
// lists (lettered or numbered) and whether it recommends one.
func decisionRequestFacts(title, body string) askpolicy.Facts {
	text := strings.TrimSpace(title + "\n" + body)
	options := len(unparkOptionLabels(text))
	if n := len(numberedDecisionOptions(text)); n > options {
		options = n
	}
	recommends := false
	for _, line := range strings.Split(text, "\n") {
		if unparkMentionsRecommendation(line) {
			recommends = true
			break
		}
	}
	return askpolicy.Facts{Kind: askpolicy.KindIssue, ChoiceOwed: true, Options: options, Recommendation: recommends}
}

// notAgentWorkOwnerStep is what the owner is waited on for when a worker
// reports that an issue is not agent work.
const notAgentWorkOwnerStep = "look at this issue: a worker reported that it is not work an agent can do"

// taskListRemainderOwnerStep is what the owner is waited on for when a
// merged pull request says the rest of its issue needs a person.
const taskListRemainderOwnerStep = "finish what the merged pull request left for a person"

// reporterConfirmationQuestion is what a maintainer who reported an issue is
// waited on for when the hive asks them to confirm the fix.
const reporterConfirmationQuestion = "the reporter is asked to confirm the fix"
