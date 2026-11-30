package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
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
// A PR counts as the hive's when its author is one of the hive's own logins
// (the review-thread guard's HiveLogins, the App bot login), or when the audit trail says a hive agent
// opened it (ReviewThreadGuard.OwnPR, which counts only PRs the relay
// opened, never a person's PR it reused). A reference repo's write Login is
// not used: it is the owner's own account, whose hand-made PRs are a
// person's. Any other Bot author (a third-party App) counts as a person's.
//
// The repository is canonicalized with GET /repos/{repo} first, so a lane
// naming a renamed or transferred repository by its old slug is still
// matched, and when it is a fork the parent and source are asked too, since
// a PR from the fork into them lives there (#20629).
//
// Fail closed: a repository lookup, refs list, PR lookup or ownership seam that errors or times
// out refuses the write and says why.
//
// PRs in every state are looked up, so a lane cannot close a person's PR,
// push, and reopen it.
//
// The hive's push relays run in the control plane, not through this proxy;
// they apply the same rule through PersonPRBranchRefusal and
// PersonPRHeadRefusal (#20631).
//
// Not covered here (tracked in #20598): pulls/N/update-branch
// and GraphQL updatePullRequestBranch (they merge the base and add no lane
// content); and any pod whose github.com traffic is not decrypted, which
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

// personPRBranchRefusal refuses a lane write to branch of repo when a PR a
// person opened has it as head and does not carry the exemption label.
// verb names the write in the reason ("push" or "write").
func (p *GitHubProxy) personPRBranchRefusal(req *http.Request, agentName, verb, repo, branch string) string {
	token := p.reviewLookupToken(req, agentName, repo)
	get := p.referenceLookupOrDefault()
	lookup := func(u string) ([]byte, error) { return get(u, token) }
	reason, err := PersonPRBranchRefusal(lookup, referenceAPIBase(req), verb, repo, branch, p.prHeadOwnership())
	if err != nil {
		return personPRLookupFailedText(verb, "refs/heads/"+branch, err.Error())
	}
	return reason
}

// PRHeadOwnership is what tells a hive-opened PR from a person's. Both
// seams may be nil (nothing counts as the hive's through it); an error
// from either is an ownership lookup that failed (fail closed).
type PRHeadOwnership struct {
	// HiveLogins returns the hive's own GitHub (or forge) logins: the App
	// bot login and the configured hive login. Never a person's account.
	HiveLogins func() ([]string, error)
	// OwnPR reports whether the audit trail says a hive agent opened
	// repo#number through the relay (never a person's PR it reused).
	OwnPR func(repo string, number int) (bool, error)
}

// PRHead is a PR whose head is the written branch: the repository it lives
// in, its number, its author login and its labels.
type PRHead struct {
	Repo   string
	Number int
	Author string
	Labels []string
}

// HeadLookupFunc is an authenticated GitHub REST GET: an absolute URL in,
// the response body out, an error for any failure or non-2xx answer.
type HeadLookupFunc = headLookupFunc

// PersonPRBranchRefusal is the person's-PR rule shared by this proxy and
// the control-plane push relays (#20631): it lists the PRs, in any state,
// whose head is branch of repo (canonical slug, plus the parent and source
// of a fork) through lookup against apiBase, and refuses the write when one
// was opened by a person and does not carry merge-method/merge. verb names
// the write in the reason ("push" or "write").
//
// It returns the refusal reason, or "" to let the write through. A lookup
// returning a full page is refused (the reason says so). Any other lookup
// or ownership failure is returned as an error and nothing is decided: the
// caller refuses or retries, never treats it as "no PR".
func PersonPRBranchRefusal(lookup HeadLookupFunc, apiBase, verb, repo, branch string, own PRHeadOwnership) (string, error) {
	ref := "refs/heads/" + branch
	prs, err := branchHeadPRs(lookup, apiBase, repo, branch)
	if errors.Is(err, errHeadPRPageFull) {
		return personPRLookupFailedText(verb, ref, err.Error()), nil
	}
	if err != nil {
		return "", err
	}
	heads := make([]PRHead, 0, len(prs))
	for _, h := range prs {
		heads = append(heads, h.export())
	}
	return PersonPRHeadRefusal(heads, verb, branch, own)
}

// PersonPRHeadRefusal applies the ownership half of the rule to PRs already
// known to have branch as head: the first one a person opened that lacks
// merge-method/merge refuses the write. A forge relay that reads PRs
// through its own adapter uses it directly. It returns the refusal reason,
// or "" to allow, and an error when ownership could not be read.
func PersonPRHeadRefusal(prs []PRHead, verb, branch string, own PRHeadOwnership) (string, error) {
	ref := "refs/heads/" + branch
	for _, h := range prs {
		hive, err := own.hiveAuthored(h)
		if err != nil {
			return "", err
		}
		if hive || h.hasLabel(mergeMethodMergeLabel) {
			continue
		}
		return personPRRefusalText(verb, ref, h.pushHeadPR()), nil
	}
	return "", nil
}

func (h PRHead) hasLabel(name string) bool {
	for _, l := range h.Labels {
		if strings.EqualFold(strings.TrimSpace(l), name) {
			return true
		}
	}
	return false
}

func (h PRHead) pushHeadPR() pushHeadPR {
	var pr pushHeadPR
	pr.Number = h.Number
	pr.User.Login = h.Author
	return pr
}

func (h headPR) export() PRHead {
	out := PRHead{Repo: h.repo, Number: h.pr.Number, Author: h.pr.User.Login}
	for _, l := range h.pr.Labels {
		out.Labels = append(out.Labels, l.Name)
	}
	return out
}

// headLookupFunc is the GitHub GET behind the person's-PR lookup: a REST URL
// in, the response body out. It carries no *http.Request, so a caller
// outside this proxy (the control-plane push relay) can reuse
// branchHeadPRs with its own client.
type headLookupFunc func(url string) ([]byte, error)

// headPR is a PR whose head is the written branch, with the repository it
// lives in (the pushed repository, or the parent or source of a fork).
type headPR struct {
	repo string
	pr   pushHeadPR
}

// pushRepoInfo is the slice of GET /repos/{repo} the lookup reads.
type pushRepoInfo struct {
	FullName string `json:"full_name"`
	Fork     bool   `json:"fork"`
	Parent   *struct {
		FullName string `json:"full_name"`
	} `json:"parent"`
	Source *struct {
		FullName string `json:"full_name"`
	} `json:"source"`
}

// validRepoSlug reports whether s is a plain owner/name slug.
func validRepoSlug(s string) bool {
	owner, name, ok := strings.Cut(s, "/")
	return ok && owner != "" && name != "" && !strings.Contains(name, "/")
}

// pushPRRepos canonicalizes repo with GET /repos/{repo} (a renamed or
// transferred repository answers under its current full_name) and returns
// the canonical slug followed by every repository a PR from it may live in:
// for a fork, its parent and, when different, its source. A lookup that
// fails or answers without a full_name is an error (fail closed).
func pushPRRepos(lookup headLookupFunc, apiBase, repo string) ([]string, error) {
	body, err := lookup(fmt.Sprintf("%s/repos/%s", apiBase, repo))
	if err != nil {
		return nil, fmt.Errorf("repository lookup failed: %w", err)
	}
	var info pushRepoInfo
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, fmt.Errorf("unreadable repository answer for %s", repo)
	}
	if !validRepoSlug(info.FullName) {
		return nil, fmt.Errorf("the repository answer for %s has no full_name", repo)
	}
	repos := []string{info.FullName}
	if !info.Fork {
		return repos, nil
	}
	if info.Parent == nil || !validRepoSlug(info.Parent.FullName) {
		return nil, fmt.Errorf("%s is a fork but its parent could not be read", info.FullName)
	}
	for _, base := range []string{info.Parent.FullName, sourceFullName(info)} {
		if base == "" || slices.ContainsFunc(repos, func(r string) bool { return strings.EqualFold(r, base) }) {
			continue
		}
		repos = append(repos, base)
	}
	return repos, nil
}

func sourceFullName(info pushRepoInfo) string {
	if info.Source == nil || !validRepoSlug(info.Source.FullName) {
		return ""
	}
	return info.Source.FullName
}

// branchHeadPRs lists the PRs, in any state, whose head is branch of repo:
// in the repository itself under its canonical slug, and, when it is a
// fork, in its parent and source from {canonical-fork-owner}:{branch}.
func branchHeadPRs(lookup headLookupFunc, apiBase, repo, branch string) ([]headPR, error) {
	repos, err := pushPRRepos(lookup, apiBase, repo)
	if err != nil {
		return nil, err
	}
	owner, _, _ := strings.Cut(repos[0], "/")
	head := owner + ":" + branch
	var out []headPR
	for _, r := range repos {
		prs, err := pushHeadPRs(lookup, apiBase, r, head)
		if err != nil {
			return nil, fmt.Errorf("PR lookup in %s failed: %w", r, err)
		}
		for _, pr := range prs {
			out = append(out, headPR{repo: r, pr: pr})
		}
	}
	return out, nil
}

// errHeadPRPageFull marks a PR lookup that returned a full page: the
// answer may be incomplete, so the write is refused, not retried.
var errHeadPRPageFull = errors.New("more than one page of PRs")

// pushHeadPRs lists the PRs in repo, open or closed, whose head is head
// ("owner:branch").
func pushHeadPRs(lookup headLookupFunc, apiBase, repo, head string) ([]pushHeadPR, error) {
	u := fmt.Sprintf("%s/repos/%s/pulls?state=all&per_page=%d&head=%s", apiBase, repo, pushPRLookupPage, url.QueryEscape(head))
	body, err := lookup(u)
	if err != nil {
		return nil, err
	}
	var prs []pushHeadPR
	if err := json.Unmarshal(body, &prs); err != nil {
		return nil, fmt.Errorf("unreadable PR list: %w", err)
	}
	if len(prs) >= pushPRLookupPage {
		return nil, fmt.Errorf("%w: %d or more PRs share this head", errHeadPRPageFull, pushPRLookupPage)
	}
	for _, pr := range prs {
		if pr.Number <= 0 || pr.User.Login == "" {
			return nil, fmt.Errorf("PR list entry without a number or author")
		}
	}
	return prs, nil
}

// prHeadOwnership is the proxy's ownership inputs for the person's-PR rule:
// the review-thread guard's HiveLogins plus the App bot login, and its
// OwnPR, each routed through the policy-seam guard. A seam that panics or
// times out is an error (fail closed).
func (p *GitHubProxy) prHeadOwnership() PRHeadOwnership {
	var own PRHeadOwnership
	own.HiveLogins = func() ([]string, error) {
		var failed bool
		g := p.guardedReviewThreadGuard(&failed)
		var logins []string
		if g.HiveLogins != nil {
			logins = append(logins, g.HiveLogins()...)
		}
		if appBot := p.pushAppBotIdentity(); appBot != nil {
			// A pending or failed App bot lookup only loses a login here,
			// which can refuse more, never less.
			if _, login := appBot(); login != "" {
				logins = append(logins, login)
			}
		}
		if failed {
			return nil, fmt.Errorf("the hive login lookup failed or timed out")
		}
		return logins, nil
	}
	if p.reviewThreadGuard().OwnPR != nil {
		own.OwnPR = func(repo string, number int) (bool, error) {
			var failed bool
			g := p.guardedReviewThreadGuard(&failed)
			if g.OwnPR == nil {
				return false, nil
			}
			_, owned := g.OwnPR(repo, number)
			if failed {
				return false, fmt.Errorf("the PR ownership lookup for #%d failed or timed out", number)
			}
			return owned, nil
		}
	}
	return own
}

// hiveAuthored reports whether pr was opened by the hive rather than a
// person. A Bot author is not enough on its own: a third-party App's PR (a
// coding agent a person assigned) is that person's, so only the hive's own
// logins and the relay's audit trail count. An ownership seam that fails is
// an error (fail closed).
func (o PRHeadOwnership) hiveAuthored(pr PRHead) (bool, error) {
	if o.HiveLogins != nil {
		logins, err := o.HiveLogins()
		if err != nil {
			return false, err
		}
		for _, l := range logins {
			if l = strings.TrimSpace(l); l != "" && strings.EqualFold(l, pr.Author) {
				return true, nil
			}
		}
	}
	if o.OwnPR != nil {
		return o.OwnPR(pr.Repo, pr.Number)
	}
	return false, nil
}
