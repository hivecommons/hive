package proxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// The lane write guard's reserved merge-train branch namespace
// (hivecommons/hive#28351): a merge train's own branch is a reserved name
// whatever points at it, because creating one mints the prefix the train's
// exemptions key on — a hive-authored pull request opened from such a branch
// would be shielded from CI-failure kicks, escalation and the work lists for
// good. A ref or branch creation writes on no existing branch, so it needs no
// person's-PR lookup: the reserved name alone is refused, by every route the
// mode table allows a ref or branch creation on.

// restGitRefsRE matches the ref-creation path in every form the mode table
// lists (GitHub, GHE, and the Gitea/Forgejo /api/v1 spelling).
var restGitRefsRE = regexp.MustCompile(`(?i)^(?:/api/v3|/api/v1)?/repos/([^/]+/[^/]+)/git/refs/?$`)

// forgeBranchCreateRE matches the Gitea/Forgejo branch-creation path in every
// form the mode table lists (the /api/v1 spelling and the bare one);
// gitlabBranchCreateRE matches GitLab's, and gitlabCommitsRE GitLab's commit
// endpoint, which mints the named branch when it does not exist yet. All are
// inspected for the reserved train prefix on every host, not only GitHub's.
var (
	forgeBranchCreateRE  = regexp.MustCompile(`(?i)^(?:/api/v1)?/repos/[^/]+/[^/]+/branches/?$`)
	gitlabBranchCreateRE = regexp.MustCompile(`(?i)^(?:/api/v4)?/projects/.+?/repository/branches/?$`)
	gitlabCommitsRE      = regexp.MustCompile(`(?i)^(?:/api/v4)?/projects/.+?/repository/commits/?$`)
)

// trainBranchCandidate reports whether ref names a branch in the reserved
// train namespace, returning that branch.
func trainBranchCandidate(ref string) (string, bool) {
	for _, b := range branchNameCandidates(ref) {
		if isTrainBranchName(b) {
			return b, true
		}
	}
	return "", false
}

// isTrainBranchName reports whether branch names a branch in the reserved
// train namespace, whatever leading refs/heads/ spellings it carries. The
// exemption side (pkg/github's IsTrainPRBranch, which this module cannot
// import) strips one refs/heads/ before testing the prefix, so a branch
// literally named refs/heads/hive-train-pr/... — what a doubled
// refs/heads/refs/heads/... spelling mints, a legal refname — is a train
// branch there; every leading refs/heads/ is stripped here so each refusal
// honours every spelling of the names the exemptions honour
// (hivecommons/hive#28351).
func isTrainBranchName(branch string) bool {
	b := strings.TrimSpace(branch)
	for {
		if strings.HasPrefix(b, trainPRBranchPrefix) {
			return true
		}
		next, ok := strings.CutPrefix(b, "refs/heads/")
		if !ok || next == "" {
			return false
		}
		b = next
	}
}

// trainNameUnreadableText is the fail-closed refusal when a train guard could
// not read the name a creation would mint. It names the reserved-namespace
// rule these guards apply, not the person's-PR rule they deliberately do
// not, so the refusal tells the agent which check actually failed.
func trainNameUnreadableText(what, why string) string {
	return fmt.Sprintf("write refused: could not read the %s (%s); a branch in the reserved merge-train namespace cannot be told from it, so this write fails closed. Retry shortly; if it keeps happening, report it to the operator as a hive fault", what, why)
}

// restTrainRefCreateRefusal refuses a lane's REST ref creation (POST
// /repos/{repo}/git/refs) that would mint a branch in the reserved train
// namespace. Creating a ref writes on no existing branch, so the reserved
// name is all that is checked and anything else needs no lookup
// (hivecommons/hive#28351). It buffers and restores the body it reads.
func restTrainRefCreateRefusal(req *http.Request) (reason string, refused, closeConn bool) {
	body, reason, refused, closeConn := bufferLaneWriteBody(req)
	if refused {
		return reason, true, closeConn
	}
	var v struct {
		Ref string `json:"ref"`
	}
	if err := json.Unmarshal(body, &v); err != nil || strings.TrimSpace(v.Ref) == "" {
		return trainNameUnreadableText("ref the creation would mint", "the ref creation body names no readable ref"), true, false
	}
	if b, train := trainBranchCandidate(v.Ref); train {
		return trainBranchRefusalText("write", "refs/heads/"+b), true, false
	}
	return "", false, false
}

// laneBranchCreateTrainRefusal refuses a lane's creation of a branch in the
// reserved train namespace on every host, through every endpoint the mode
// table allows a branch or ref creation on that the GitHub-only
// laneRESTWriteRefusal does not already cover: POST
// /repos/{owner}/{repo}/branches (new_branch_name) on Gitea and Forgejo,
// POST /repos/{owner}/{repo}/git/refs (ref) in the Gitea/Forgejo /api/v1
// spelling, and POST /projects/{id}/repository/branches (branch, as a body
// field or a query parameter) and POST /projects/{id}/repository/commits
// (branch, which GitLab mints when it does not exist yet) on GitLab. Those
// hosts never reach laneRESTWriteRefusal — the person's-PR guard is
// GitHub-only — so this check is name-only and needs no lookup: minting the
// prefix is what buys a train's exemptions, whatever forge holds the branch
// (hivecommons/hive#28351). It buffers and restores the body it reads.
func laneBranchCreateTrainRefusal(req *http.Request) (reason string, refused, closeConn bool) {
	if req == nil || req.Method != http.MethodPost {
		return "", false, false
	}
	if !forgeBranchCreateRE.MatchString(req.URL.Path) && !gitlabBranchCreateRE.MatchString(req.URL.Path) &&
		!gitlabCommitsRE.MatchString(req.URL.Path) && !restGitRefsRE.MatchString(req.URL.Path) {
		return "", false, false
	}
	// The ref field names the branch this creation would mint only on the
	// ref-creation route; on the branch-creation routes it names the source
	// the new branch is cut from (GitLab's ref, and Gitea's old_ref_name is
	// not read at all), so there it is neither a train-name candidate nor
	// evidence a name was read — a nameless body still fails closed
	// (hivecommons/hive#28351).
	refCreation := restGitRefsRE.MatchString(req.URL.Path)
	names := []string{req.URL.Query().Get("branch")} // GitLab takes it here too
	body, reason, refused, closeConn := bufferLaneWriteBody(req)
	if refused {
		return reason, true, closeConn
	}
	var v struct {
		Branch    string `json:"branch"`          // GitLab
		NewBranch string `json:"new_branch_name"` // Gitea / Forgejo
		Ref       string `json:"ref"`             // ref creation, every forge
	}
	if err := json.Unmarshal(body, &v); err == nil {
		names = append(names, v.Branch, v.NewBranch)
		if refCreation {
			names = append(names, v.Ref)
		}
	} else if form, err := url.ParseQuery(string(body)); err == nil {
		names = append(names, form.Get("branch"), form.Get("new_branch_name"))
		if refCreation {
			names = append(names, form.Get("ref"))
		}
	}
	for _, n := range names {
		if b, train := trainBranchCandidate(n); train {
			return trainBranchRefusalText("write", "refs/heads/"+b), true, false
		}
	}
	for _, n := range names {
		if strings.TrimSpace(n) != "" {
			return "", false, false
		}
	}
	// A body the guard cannot read a branch name from fails closed.
	return trainNameUnreadableText("branch or ref the creation would mint", "the creation names no readable branch or ref"), true, false
}
