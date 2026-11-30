package proxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Lane pushes onto a person's PR branch (#19545, the second #19297 rule).
//
// A squash merge lands every commit on a PR under the PR author. When an
// in-pod lane pushes its own commit onto a branch whose open PR a person
// opened, that commit ships under the person's name. This check runs after
// the sign-off rules on the same parsed pack (inspectLanePush): when any
// pushed commit is lane-authored, each pushed branch is resolved to its open
// PR by head branch, and the push is refused when such a PR was opened by a
// person, unless the PR carries mergeMethodMergeLabel (a merge commit keeps
// each commit's own author).
//
// A PR counts as the hive's when GitHub reports its author as a Bot (an App),
// when the author is one of the hive's own logins (the review-thread guard's
// HiveLogins, the App bot login, a reference repo's write Login), or when the
// audit trail says a hive agent opened it (ReviewThreadGuard.OwnPR).
//
// Fail closed: a refs list, PR lookup or ownership seam that errors or times
// out refuses the push and says why.
//
// Scope: the lookup asks the pushed repository for PRs whose head is
// <owner>:<branch> in that repository. A PR opened from a fork into another
// repository is not found from the fork's push and is not checked here.

// mergeMethodMergeLabel exempts a PR: it merges with a merge commit, so a
// lane's commits keep their own author.
const mergeMethodMergeLabel = "merge-method/merge"

// pushPRLookupPage bounds the open PRs read per pushed branch; a branch is
// the head of at most one open PR per base repository.
const pushPRLookupPage = 10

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

// laneAuthoredCommit reports whether any pushed commit is authored by the
// lane, merge commits included: a squash folds them under the PR author too.
func laneAuthoredCommit(push *lanePush) bool {
	for _, c := range push.commits {
		if push.lane.Matches(c.authorName, c.authorEmail) {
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

// personPRRefusalText is the agent-facing refusal for a lane push onto a
// person's PR branch.
func personPRRefusalText(ref string, pr pushHeadPR) string {
	return fmt.Sprintf("push refused: %s is the head branch of #%d, opened by %s, and this push carries commits authored by your lane; a squash merge would land them under %s's name. Do NOT push to a person's PR branch: push to a new branch and open your own PR, or ask a maintainer to add the %s label to #%d so it merges with a merge commit", ref, pr.Number, pr.User.Login, pr.User.Login, mergeMethodMergeLabel, pr.Number)
}

// personPRLookupFailedText is the fail-closed refusal when the check could
// not tell whose PR a pushed branch belongs to.
func personPRLookupFailedText(ref, why string) string {
	return fmt.Sprintf("push refused: could not confirm that %s is not a person's PR branch (%s); lane pushes to a person's PR are refused, so this push fails closed. Retry shortly; if it keeps happening, report it to the operator as a hive fault", ref, why)
}

// personPRPushRefusal applies the rule to a push inspectLanePush accepted.
// It returns an agent-facing reason, or "" to let the push through.
func (p *GitHubProxy) personPRPushRefusal(req *http.Request, agentName string, push *lanePush) string {
	if push == nil || !laneAuthoredCommit(push) {
		return ""
	}
	repo := receivePackRepo(req.URL.Path)
	if repo == "" {
		return personPRLookupFailedText("the pushed branch", "the repository could not be read from "+req.URL.Path)
	}
	refs, err := peekReceivePackRefs(req)
	if err != nil {
		return personPRLookupFailedText("the pushed branch", "push command list unreadable: "+err.Error())
	}
	owner, _, _ := strings.Cut(repo, "/")
	for _, ref := range refs {
		branch, ok := strings.CutPrefix(ref, "refs/heads/")
		if !ok || branch == "" {
			continue // tags and other refs are never a PR head
		}
		prs, err := p.pushHeadPRs(req, agentName, repo, owner+":"+branch)
		if err != nil {
			return personPRLookupFailedText(ref, "open PR lookup failed: "+err.Error())
		}
		for _, pr := range prs {
			if pr.hasLabel(mergeMethodMergeLabel) {
				continue
			}
			hive, err := p.hiveAuthoredPR(repo, pr)
			if err != nil {
				return personPRLookupFailedText(ref, err.Error())
			}
			if !hive {
				return personPRRefusalText(ref, pr)
			}
		}
	}
	return ""
}

// pushHeadPRs lists the open PRs in repo whose head is head ("owner:branch").
func (p *GitHubProxy) pushHeadPRs(req *http.Request, agentName, repo, head string) ([]pushHeadPR, error) {
	u := fmt.Sprintf("%s/repos/%s/pulls?state=open&per_page=%d&head=%s", referenceAPIBase(req), repo, pushPRLookupPage, url.QueryEscape(head))
	body, err := p.referenceLookupOrDefault()(u, p.reviewLookupToken(req, agentName, repo))
	if err != nil {
		return nil, err
	}
	var prs []pushHeadPR
	if err := json.Unmarshal(body, &prs); err != nil {
		return nil, fmt.Errorf("unreadable PR list: %w", err)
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
	logins := p.hiveLoginsFor(repo, g)
	if appBot := p.pushAppBotIdentity(); appBot != nil {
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
