package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// The lane write guard's PR-level checks (#20632, #20635): update-branch is
// judged on the PR itself, a merge or auto-merge on the PR's base.

// restPull is the slice of GET /repos/{repo}/pulls/{n} the update-branch
// and merge checks read.
type restPull struct {
	pushHeadPR
	Head struct {
		Ref string `json:"ref"`
	} `json:"head"`
	Base struct {
		Ref  string `json:"ref"`
		Repo struct {
			FullName      string `json:"full_name"`
			DefaultBranch string `json:"default_branch"`
		} `json:"repo"`
	} `json:"base"`
}

// lanePull reads PR number of repo for the guard.
func (p *GitHubProxy) lanePull(req *http.Request, agentName, repo, number string) (restPull, error) {
	var pr restPull
	body, err := p.referenceLookupOrDefault()(fmt.Sprintf("%s/repos/%s/pulls/%s", referenceAPIBase(req), repo, number), p.reviewLookupToken(req, agentName, repo))
	if err != nil {
		return pr, fmt.Errorf("PR lookup failed: %w", err)
	}
	if err := json.Unmarshal(body, &pr); err != nil {
		return pr, fmt.Errorf("unreadable PR")
	}
	if pr.Number <= 0 || pr.User.Login == "" {
		return pr, fmt.Errorf("the PR answer has no number or author")
	}
	return pr, nil
}

// lanePullRetargetRefusal checks the proposed base, not the current PR base.
func (p *GitHubProxy) lanePullRetargetRefusal(req *http.Request, agentName, repo, number string) (string, bool, bool) {
	body, reason, refused, closeConn := bufferLaneWriteBody(req)
	if refused {
		return personPRLookupFailedText("write", "the proposed base", reason), true, closeConn
	}
	fail := func(why string) (string, bool, bool) {
		return personPRLookupFailedText("write", "the proposed base", why), true, false
	}
	if !json.Valid(body) {
		return fail("unreadable PR update")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return fail("unreadable PR update")
	}
	var base string
	found := false
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return fail("unreadable PR update")
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return fail("unreadable PR update")
		}
		if strings.EqualFold(key.(string), "base") {
			if found || json.Unmarshal(value, &base) != nil || strings.TrimSpace(base) == "" {
				return fail("unreadable or duplicate base")
			}
			found = true
		}
	}
	if _, err := dec.Token(); err != nil {
		return fail("unreadable PR update")
	}
	if !found {
		return "", false, false
	}
	pr, err := p.lanePull(req, agentName, repo, number)
	if err != nil {
		return fail(err.Error())
	}
	if !validRepoSlug(pr.Base.Repo.FullName) || strings.TrimSpace(pr.Base.Repo.DefaultBranch) == "" {
		return fail("the pull request's base repository or default branch could not be resolved")
	}
	for _, candidate := range branchNameCandidates(base) {
		if strings.TrimSpace(candidate) == "" {
			return fail("empty base branch")
		}
		if candidate != pr.Base.Repo.DefaultBranch {
			if reason := p.personPRBranchRefusal(req, agentName, "write", pr.Base.Repo.FullName, candidate); reason != "" {
				return reason, true, false
			}
		}
	}
	return "", false, false
}

// laneUpdateBranchRefusal refuses a lane update-branch on repo#number when
// a person opened that PR and it is not exempt (#20632).
func (p *GitHubProxy) laneUpdateBranchRefusal(req *http.Request, agentName, repo, number string) string {
	pr, err := p.lanePull(req, agentName, repo, number)
	if err != nil {
		return personPRLookupFailedText("write", "the head branch of #"+number, err.Error())
	}
	return p.personPRTargetRefusal("write", "refs/heads/"+pr.Head.Ref, repo, pr.pushHeadPR)
}

// laneStackedMergeRefusal refuses a lane merge of repo#number when its base
// is the head of a person's PR (#20635).
func (p *GitHubProxy) laneStackedMergeRefusal(req *http.Request, agentName, repo, number string) string {
	pr, err := p.lanePull(req, agentName, repo, number)
	if err != nil {
		return personPRLookupFailedText("write", "the base branch of #"+number, err.Error())
	}
	baseRepo := pr.Base.Repo.FullName
	if baseRepo == "" || pr.Base.Ref == "" || pr.Base.Repo.DefaultBranch == "" {
		return personPRLookupFailedText("write", "the base branch of #"+number, "the PR answer has no base branch or default branch")
	}
	if pr.Base.Ref == pr.Base.Repo.DefaultBranch {
		return ""
	}
	return p.personPRBranchRefusal(req, agentName, "write", baseRepo, pr.Base.Ref)
}

// graphQLBotLoginSuffix is the suffix REST puts on an App's login and
// GraphQL leaves off.
const graphQLBotLoginSuffix = "[bot]"

// pullRequest is n as the PR shape the person's-PR rule judges. ok is false
// when n is not a PR whose author and full label set were read. A Bot
// author's login gets the "[bot]" suffix REST reports, so it compares with
// the hive's logins the same way a REST answer does.
func (n graphQLNode) pullRequest() (pushHeadPR, bool) {
	var pr pushHeadPR
	if n.Typename != "PullRequest" || n.Number <= 0 || n.Author == nil || n.Author.Login == "" {
		return pr, false
	}
	if n.Labels == nil || n.Labels.TotalCount > len(n.Labels.Nodes) {
		return pr, false
	}
	pr.Number = n.Number
	pr.User.Login = n.Author.Login
	if n.Author.Typename == "Bot" {
		pr.User.Type = "Bot"
		if !strings.HasSuffix(strings.ToLower(pr.User.Login), graphQLBotLoginSuffix) {
			pr.User.Login += graphQLBotLoginSuffix
		}
	}
	for _, l := range n.Labels.Nodes {
		pr.Labels = append(pr.Labels, struct {
			Name string `json:"name"`
		}{Name: l.Name})
	}
	return pr, true
}
