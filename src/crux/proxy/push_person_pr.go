package proxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Lane writes onto a person's PR branch (#19545, the second #19297 rule).
//
// A squash merge lands every commit on a PR under the PR author. When an
// in-pod lane pushes onto a branch whose open PR a person opened, its work
// ships under the person's name.
//
// The rule is keyed on WHO pushes, never on commit metadata: the request's
// agentName is the proxy's authenticated attribution of the caller (pod UID),
// so a lane cannot dodge the rule with --amend, --author=, a different
// user.name or a cherry-pick. And it judges every ref update in the push,
// not the objects in the pack, so a fast-forward to a commit the server
// already has (an empty pack) is checked like any other push. Every
// refs/heads/ update of a lane push, deletes included, is resolved to the
// open PRs whose head it is, and the push is refused when such a PR was
// opened by a person, unless that PR carries mergeMethodMergeLabel (a merge
// commit keeps each commit's own author).
//
// The exemption is not self-grantable: lanes cannot add or remove any
// merge-method/* label through this proxy (laneLabelWriteRefusal, the
// GraphQL label mutations in lane_write_guard.go) or through the label relay
// (pkg/github reservedLabelPrefixes), so the label on a PR was put there by a
// person or by the hive's own stage pass.
//
// A PR counts as the hive's when GitHub reports its author as a Bot (an App),
// when the author is one of the hive's own logins (the review-thread guard's
// HiveLogins, the App bot login), or when the audit trail says a hive agent
// opened it (ReviewThreadGuard.OwnPR, which counts only PRs the relay
// opened, never a person's PR it reused). A reference repo's write Login is
// not used: it is the owner's own account, whose hand-made PRs are a
// person's.
//
// Fail closed: a refs list, PR lookup or ownership seam that errors or times
// out refuses the write and says why.
//
// PRs in every state are looked up, so a lane cannot close a person's PR,
// push, and reopen it.
//
// Not covered here (tracked in #20598): a PR opened from a fork into another
// repository is not found from the fork's push; pulls/N/update-branch
// and GraphQL updatePullRequestBranch (they merge the base and add no lane
// content); the hive's push relay (it runs in the control plane, not through
// this proxy); and any pod whose github.com traffic is not decrypted, which
// is every pod without HIVE_PROXY_INJECT_GH_AUTH=true.

// mergeMethodMergeLabel exempts a PR: it merges with a merge commit, so a
// lane's commits keep their own author.
const mergeMethodMergeLabel = "merge-method/merge"

// pushPRLookupPage bounds the PRs (any state) read per pushed branch. A full
// page refuses the push (fail closed).
const pushPRLookupPage = 30

// maxPushRefsChecked bounds the branch updates one push may carry, since
// each costs a GitHub lookup; a larger push is refused.
const maxPushRefsChecked = 64

// pushHeadPR is the slice of a GitHub pull request the check reads.
type pushHeadPR struct {
	Number int `json:"number"`
	User   struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

func (pr pushHeadPR) hasLabel(name string) bool {
	for _, l := range pr.Labels {
		if strings.EqualFold(strings.TrimSpace(l.Name), name) {
			return true
		}
	}
	return false
}

// receivePackRepo returns the owner/repo slug of a GitHub git-receive-pack
// path, with or without the ".git" suffix, or "" when it is not one.
func receivePackRepo(path string) string {
	p := strings.TrimSuffix(path, "/git-receive-pack")
	if p == path {
		return ""
	}
	p = strings.TrimSuffix(strings.Trim(p, "/"), ".git")
	parts := strings.Split(p, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	return unescapeSlug(p)
}

// personPRRefusalText is the agent-facing refusal for a lane write onto a
// person's PR branch. verb is "push" or "write".
func personPRRefusalText(verb, ref string, pr pushHeadPR) string {
	return fmt.Sprintf("%s refused: %s is the head branch of #%d, opened by %s, and hive lanes may not write to a person's PR branch: a squash merge would land your work under %s's name. Do NOT push to a person's PR branch: push to a new branch and open your own PR, or ask a maintainer to add the %s label to #%d so it merges with a merge commit", verb, ref, pr.Number, pr.User.Login, pr.User.Login, mergeMethodMergeLabel, pr.Number)
}

// personPRLookupFailedText is the fail-closed refusal when the check could
// not tell whose PR a branch belongs to.
func personPRLookupFailedText(verb, ref, why string) string {
	return fmt.Sprintf("%s refused: could not confirm that %s is not a person's PR branch (%s); lane writes to a person's PR are refused, so this %s fails closed. Retry shortly; if it keeps happening, report it to the operator as a hive fault", verb, ref, why, verb)
}

// personPRPushRefusal applies the rule to an in-pod git-receive-pack from
// agentName (any identified caller other than the hive itself). It returns
// an agent-facing reason, or "" to let the push through. The request body is
// restored so it forwards unchanged.
func (p *GitHubProxy) personPRPushRefusal(req *http.Request, agentName string) string {
	if req == nil || req.Method != http.MethodPost || !isGitReceivePack(req.URL.Path) || agentName == "" || agentName == internalCallerName {
		return ""
	}
	repo := receivePackRepo(req.URL.Path)
	if repo == "" {
		return personPRLookupFailedText("push", "the pushed branch", "the repository could not be read from "+req.URL.Path)
	}
	refs, err := peekReceivePackRefs(req)
	if err != nil {
		return personPRLookupFailedText("push", "the pushed branch", "push command list unreadable: "+err.Error())
	}
	if len(refs) > maxPushRefsChecked {
		return personPRLookupFailedText("push", "the pushed branches", fmt.Sprintf("more than %d ref updates in one push; split it", maxPushRefsChecked))
	}
	for _, ref := range refs {
		branch, ok := strings.CutPrefix(ref, "refs/heads/")
		if !ok || branch == "" {
			continue // tags and other refs are never a PR head
		}
		if reason := p.personPRBranchRefusal(req, agentName, "push", repo, branch); reason != "" {
			return reason
		}
	}
	return ""
}

// personPRBranchRefusal refuses a lane write to branch of repo when an open
// PR a person opened has it as head and does not carry the exemption label.
// verb names the write in the reason ("push" or "write").
func (p *GitHubProxy) personPRBranchRefusal(req *http.Request, agentName, verb, repo, branch string) string {
	ref := "refs/heads/" + branch
	owner, _, _ := strings.Cut(repo, "/")
	prs, err := p.pushHeadPRs(req, agentName, repo, owner+":"+branch)
	if err != nil {
		return personPRLookupFailedText(verb, ref, "open PR lookup failed: "+err.Error())
	}
	for _, pr := range prs {
		hive, err := p.hiveAuthoredPR(repo, pr)
		if err != nil {
			return personPRLookupFailedText(verb, ref, err.Error())
		}
		if hive || pr.hasLabel(mergeMethodMergeLabel) {
			continue
		}
		return personPRRefusalText(verb, ref, pr)
	}
	return ""
}

// pushHeadPRs lists the PRs in repo, open or closed, whose head is head
// ("owner:branch").
func (p *GitHubProxy) pushHeadPRs(req *http.Request, agentName, repo, head string) ([]pushHeadPR, error) {
	u := fmt.Sprintf("%s/repos/%s/pulls?state=all&per_page=%d&head=%s", referenceAPIBase(req), repo, pushPRLookupPage, url.QueryEscape(head))
	body, err := p.referenceLookupOrDefault()(u, p.reviewLookupToken(req, agentName, repo))
	if err != nil {
		return nil, err
	}
	var prs []pushHeadPR
	if err := json.Unmarshal(body, &prs); err != nil {
		return nil, fmt.Errorf("unreadable PR list: %w", err)
	}
	if len(prs) >= pushPRLookupPage {
		return nil, fmt.Errorf("%d or more PRs share this head, more than one page", pushPRLookupPage)
	}
	for _, pr := range prs {
		if pr.Number <= 0 || pr.User.Login == "" {
			return nil, fmt.Errorf("PR list entry without a number or author")
		}
	}
	return prs, nil
}

// hiveAuthoredPR reports whether pr was opened by the hive rather than a
// person. An ownership seam that fails is an error (fail closed).
func (p *GitHubProxy) hiveAuthoredPR(repo string, pr pushHeadPR) (bool, error) {
	if strings.EqualFold(pr.User.Type, "Bot") {
		return true, nil
	}
	var failed bool
	g := p.guardedReviewThreadGuard(&failed)
	var logins []string
	if g.HiveLogins != nil {
		logins = append(logins, g.HiveLogins()...)
	}
	if appBot := p.pushAppBotIdentity(); appBot != nil {
		// A pending or failed App bot lookup only loses a login here, which
		// can refuse more, never less.
		if _, login := appBot(); login != "" {
			logins = append(logins, login)
		}
	}
	if failed {
		return false, fmt.Errorf("the hive login lookup failed or timed out")
	}
	for _, l := range logins {
		if strings.EqualFold(strings.TrimSpace(l), pr.User.Login) {
			return true, nil
		}
	}
	if g.OwnPR != nil {
		_, owned := g.OwnPR(repo, pr.Number)
		if failed {
			return false, fmt.Errorf("the PR ownership lookup for #%d failed or timed out", pr.Number)
		}
		if owned {
			return true, nil
		}
	}
	return false, nil
}
