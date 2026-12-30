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
// On an exempt PR, every commit a push adds must be authored and committed
// by a hive lane (push_person_pr_exempt.go, #20636), since the merge commit
// keeps whatever author a commit names. pulls/N/update-branch, GraphQL
// updatePullRequestBranch, and merging or enabling auto-merge on a PR whose
// base is a person's PR head are held to the same rule in
// lane_write_guard.go (#20632, #20635). The hive's push and merge relays
// apply it in the control plane (pkg/github person_pr_head.go, #20631).
//
// Coverage (#20637): on a pod without HIVE_PROXY_INJECT_GH_AUTH, an
// identified lane's github.com push is not tunneled but relayed by
// relayLanePushGuarded (lane_github_intercept.go), which applies this rule
// using the lane's own credential for the lookup (reviewLookupToken) and
// closes the connection after each request. Unidentified callers and lanes
// reaching GitHub by IP literal or alias are held to it too (#20837,
// lane_github_sni.go). Registered GHE hosts with a validated CA are covered
// too; the operator rollback HIVE_PROXY_LANE_GITHUB_TUNNEL=true disables it.

// mergeMethodMergeLabel exempts a PR: it merges with a merge commit, so a
// lane's commits keep their own author.
const mergeMethodMergeLabel = "merge-method/merge"

// trainPRBranchPrefix starts the name of every branch a merge train is built
// on; it is pkg/github's TrainPRBranchPrefix, which this module cannot import
// (the two must stay in step). Any commit pushed there closes the train, so
// no lane writes one (hivecommons/hive#28351).
const trainPRBranchPrefix = "hive-train-pr/"

// trainBranchRefusalText is the agent-facing refusal for a lane write onto a
// merge train's branch (hive pkg/github.TrainPRBranchPushRefusal; the two
// must stay in step — this module cannot import that one).
func trainBranchRefusalText(verb, ref string) string {
	return fmt.Sprintf("%s refused: %s is a merge train's own branch and only the merge engine writes it: a push there closes the train. Push the fix to the branch of the pull request that causes the failure", verb, ref)
}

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
// agentName: any caller other than the hive itself, including an
// unidentified one ("", #20837), whose push is looked up with its own
// credential. It returns an agent-facing reason, or "" to let the push
// through. The request body is restored so it forwards unchanged.
func (p *GitHubProxy) personPRPushRefusal(req *http.Request, agentName string) string {
	if req == nil || req.Method != http.MethodPost || !isGitReceivePack(req.URL.Path) || !guardedCaller(agentName) {
		return ""
	}
	repo := receivePackRepo(req.URL.Path)
	if repo == "" {
		return personPRLookupFailedText("push", "the pushed branch", "the repository could not be read from "+req.URL.Path)
	}
	cmds, err := peekReceivePackCommands(req)
	if err != nil {
		return personPRLookupFailedText("push", "the pushed branch", "push command list unreadable: "+err.Error())
	}
	if len(cmds) > maxPushRefsChecked {
		return personPRLookupFailedText("push", "the pushed branches", fmt.Sprintf("more than %d ref updates in one push; split it", maxPushRefsChecked))
	}
	var pack exemptPushPack
	for _, cmd := range cmds {
		branch, ok := strings.CutPrefix(cmd.ref, "refs/heads/")
		if !ok || branch == "" {
			continue // tags and other refs are never a PR head
		}
		reason, exempt := p.personPRBranchVerdict(req, agentName, "push", repo, branch)
		if reason != "" {
			return reason
		}
		if exempt != nil {
			if reason := p.exemptPushIdentityRefusal(req, agentName, repo, cmd, *exempt, &pack); reason != "" {
				return reason
			}
		}
	}
	return ""
}

// personPRBranchRefusal refuses a lane write to branch of repo when a PR a
// person opened has it as head and does not carry the exemption label.
// verb names the write in the reason ("push" or "write").
func (p *GitHubProxy) personPRBranchRefusal(req *http.Request, agentName, verb, repo, branch string) string {
	reason, _ := p.personPRBranchVerdict(req, agentName, verb, repo, branch)
	return reason
}

// personPRBranchVerdict is personPRBranchRefusal that also returns, when the
// write is allowed only because a person's PR on branch carries the
// exemption label, that PR: a push to it is then held to the exempt-PR
// identity rule (#20636).
func (p *GitHubProxy) personPRBranchVerdict(req *http.Request, agentName, verb, repo, branch string) (string, *pushHeadPR) {
	ref := "refs/heads/" + branch
	// The exemption side also honours a branch literally named
	// refs/heads/hive-train-pr/... (IsTrainPRBranch strips one qualifier), so
	// the refusal tests every spelling of the name, not only the bare prefix.
	if isTrainBranchName(branch) {
		return trainBranchRefusalText(verb, ref), nil
	}
	token := p.reviewLookupToken(req, agentName, repo)
	get := p.referenceLookupOrDefault()
	lookup := func(u string) ([]byte, error) { return get(u, token) }
	prs, err := branchHeadPRs(lookup, referenceAPIBase(req), repo, branch)
	if err != nil {
		return personPRLookupFailedText(verb, ref, err.Error()), nil
	}
	var exempt *pushHeadPR
	for i, h := range prs {
		hive, err := p.hiveAuthoredPR(h.repo, h.pr)
		if err != nil {
			return personPRLookupFailedText(verb, ref, err.Error()), nil
		}
		if hive {
			continue
		}
		if h.pr.hasLabel(mergeMethodMergeLabel) {
			if exempt == nil {
				exempt = &prs[i].pr
			}
			continue
		}
		return personPRRefusalText(verb, ref, h.pr), nil
	}
	return "", exempt
}

// personPRTargetRefusal applies the rule to a write whose target is pr
// itself (update-branch, #20632): refused when a person opened pr and it
// does not carry the exemption label. ref names its head branch.
func (p *GitHubProxy) personPRTargetRefusal(verb, ref, repo string, pr pushHeadPR) string {
	// ref carries the refs/heads/ its callers compose onto the head branch
	// name, and the head branch itself may carry another (a branch literally
	// named refs/heads/hive-train-pr/...), so every spelling is tested.
	if isTrainBranchName(ref) {
		return trainBranchRefusalText(verb, ref)
	}
	hive, err := p.hiveAuthoredPR(repo, pr)
	if err != nil {
		return personPRLookupFailedText(verb, ref, err.Error())
	}
	if hive || pr.hasLabel(mergeMethodMergeLabel) {
		return ""
	}
	return personPRRefusalText(verb, ref, pr)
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

// ErrBranchHeadPRPageFull means the lookup cannot exclude additional PRs.
var ErrBranchHeadPRPageFull = errors.New("one page or more PRs share this head")

// BranchHeadPR identifies a PR and the repository in which it lives.
type BranchHeadPR struct {
	Repo   string
	Number int
	Login  string
	Labels []string
}

// BranchHeadPRs resolves renamed repositories and searches a fork's parent and
// source for PRs in any state whose head is branch. Lookup performs a GET.
func BranchHeadPRs(lookup func(string) ([]byte, error), apiBase, repo, branch string) ([]BranchHeadPR, error) {
	prs, err := branchHeadPRs(lookup, apiBase, repo, branch)
	if err != nil {
		return nil, err
	}
	out := make([]BranchHeadPR, 0, len(prs))
	for _, h := range prs {
		pr := BranchHeadPR{Repo: h.repo, Number: h.pr.Number, Login: h.pr.User.Login}
		for _, label := range h.pr.Labels {
			pr.Labels = append(pr.Labels, label.Name)
		}
		out = append(out, pr)
	}
	return out, nil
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
		return nil, fmt.Errorf("%w: %d or more", ErrBranchHeadPRPageFull, pushPRLookupPage)
	}
	for _, pr := range prs {
		if pr.Number <= 0 || pr.User.Login == "" {
			return nil, fmt.Errorf("PR list entry without a number or author")
		}
	}
	return prs, nil
}

// hiveAuthoredPR reports whether pr was opened by the hive rather than a
// person. A Bot author is not enough on its own: a third-party App's PR (a
// coding agent a person assigned) is that person's, so only the hive's own
// logins and the relay's audit trail count. An ownership seam that fails is
// an error (fail closed).
func (p *GitHubProxy) hiveAuthoredPR(repo string, pr pushHeadPR) (bool, error) {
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
