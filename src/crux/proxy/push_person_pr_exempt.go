package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/hivecommons/hive/crux/gitidentity"
)

// Forged authors on an exempt person's PR (#20636, item 6 of #20598).
//
// A person's PR carrying merge-method/merge is exempt from the person's-PR
// rule because a merge commit keeps each commit's own author. That holds
// only when the lane's commits name the lane: git author and committer are
// free text, so a lane could push a commit authored as the person, and the
// merge commit would keep that attribution. So a lane push to an exempt
// person's PR head must add only commits authored AND committed by a hive
// lane: the pushing lane's own identity (lanePushIdentity, as the sign-off
// rule uses), or another lane's "<agent>@<bot email domain>" address under
// that agent's name.
//
// The commits a ref update adds are found by walking back from its new id:
// a commit in the pushed pack is judged from the pack; a commit outside it
// already exists on GitHub, so the commits it adds are read with
// GET /repos/{repo}/compare/{old}...{id}. The walk stops at the old id.
// Fail closed: a new branch (zero old id), a pack that cannot be read, a
// compare that errors, times out or is truncated, or more boundary commits
// than maxExemptPushBoundaries refuses the push. A branch delete adds no
// commit and is not refused here.
//
// A lane that wants the base branch on an exempt PR uses update-branch
// (which adds no lane-authored commit) instead of merging it locally: a
// local merge brings the base's commits, authored by people, into the push.
//
// GraphQL createCommitOnBranch onto an exempt branch is attributed to the
// App by GitHub, so it is left alone. The GraphQL ref moves (updateRef,
// updateRefs, mergeBranch, mergePullRequest and the auto-merge and queue
// mutations into the branch) could point it at commits authored as the
// person, so lane_write_guard.go refuses them on an exempt person's PR head
// outright (exemptRefMoveRefusalText).

// maxExemptPushBoundaries bounds the compare lookups one ref update may
// cost (each existing commit the new pack commits build on is one).
const maxExemptPushBoundaries = 8

// exemptComparePage is the compare page read; a ref update adding more
// existing commits than one page is refused.
const exemptComparePage = 100

// isZeroOID reports whether id is git's all-zero object id (a create's old id
// or a delete's new id).
func isZeroOID(id string) bool {
	return id != "" && strings.Trim(id, "0") == ""
}

// exemptPushPack parses the pushed pack once per request, on the first
// exempt ref update that needs it.
type exemptPushPack struct {
	loaded  bool
	err     error
	commits map[string]pushCommit
}

func (pk *exemptPushPack) load(req *http.Request) (map[string]pushCommit, error) {
	if pk.loaded {
		return pk.commits, pk.err
	}
	pk.loaded = true
	if req.Body == nil {
		pk.err = fmt.Errorf("no push body")
		return nil, pk.err
	}
	if enc := req.Header.Get("Content-Encoding"); enc != "" && enc != "identity" {
		pk.err = fmt.Errorf("content-encoded push body")
		return nil, pk.err
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, maxPushSignoffBody+1))
	// Put back exactly what was read, followed by anything unread, so the
	// request forwards unchanged whatever happens below.
	req.Body = bodyReadCloser{Reader: io.MultiReader(bytes.NewReader(body), req.Body), Closer: req.Body}
	if err != nil || len(body) > maxPushSignoffBody {
		pk.err = fmt.Errorf("push body unreadable or larger than %d bytes", maxPushSignoffBody)
		return nil, pk.err
	}
	commits, err := parsePushCommits(body)
	if err != nil {
		pk.err = err
		return nil, err
	}
	pk.commits = make(map[string]pushCommit, len(commits))
	for _, c := range commits {
		pk.commits[c.sha] = c
	}
	return pk.commits, nil
}

// exemptPushRefusalText is the refusal for a push to an exempt person's PR
// that adds a commit not authored and committed by a hive lane.
func exemptPushRefusalText(ref string, pr pushHeadPR, why string) string {
	return fmt.Sprintf("push refused: %s is the head branch of #%d, opened by %s. It carries the %s label, so its merge commit keeps each commit's author, and every commit a hive lane adds to it must be authored and committed by that lane (%s). Rewrite the commits with your own git identity and push again; to bring in the base branch, use the PR's update-branch instead of merging it locally", ref, pr.Number, pr.User.Login, mergeMethodMergeLabel, why)
}

// exemptRefMoveRefusalText refuses a GraphQL ref move (updateRef,
// updateRefs, mergeBranch, or merging a PR into the branch) onto an exempt
// person's PR head: it can point the branch at commits authored as anyone
// (REST git/commits takes any author), and the guard does not read them.
func exemptRefMoveRefusalText(ref string, pr pushHeadPR) string {
	return fmt.Sprintf("write refused: %s is the head branch of #%d, opened by %s. It carries the %s label, so its merge commit keeps each commit's author, and a lane may add commits to it only by a git push (whose commits are checked) or createCommitOnBranch, never by moving the ref or merging into it. Push your commits instead", ref, pr.Number, pr.User.Login, mergeMethodMergeLabel)
}

// exemptPushIdentityRefusal applies the identity rule to one ref update of
// a lane push onto pr's head branch, an exempt person's PR. pack is the
// request's pushed pack, parsed on first use.
func (p *GitHubProxy) exemptPushIdentityRefusal(req *http.Request, agentName, repo string, cmd receivePackCommand, pr pushHeadPR, pack *exemptPushPack) string {
	ref := cmd.ref
	if isZeroOID(cmd.new) {
		return "" // a delete adds no commit
	}
	if isZeroOID(cmd.old) || !isHexOID(cmd.old) || !isHexOID(cmd.new) {
		return exemptPushRefusalText(ref, pr, "the push creates the branch, so there is no previous head to tell the added commits from")
	}
	lane, ok, pending := lanePushIdentity(agentName, p.pushAppBotIdentity())
	if !ok || pending {
		return exemptPushRefusalText(ref, pr, "the lane's own commit identity could not be resolved")
	}
	commits, err := pack.load(req)
	if err != nil {
		return exemptPushRefusalText(ref, pr, "the pushed commits could not be read: "+err.Error())
	}
	judge := func(sha, an, ae, cn, ce string) string {
		if gitidentity.ExemptLaneIdentity(lane, an, ae) && gitidentity.ExemptLaneIdentity(lane, cn, ce) {
			return ""
		}
		return exemptPushRefusalText(ref, pr, fmt.Sprintf("commit %s is authored by %s <%s> and committed by %s <%s>", shortOID(sha), an, ae, cn, ce))
	}
	seen := map[string]bool{}
	descends := false // the walk reached the old head: the push fast-forwards it
	queue := []string{cmd.new}
	var existing []string
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if id == cmd.old {
			descends = true
			continue
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		c, inPack := commits[id]
		if !inPack {
			existing = append(existing, id)
			continue
		}
		if reason := judge(c.sha, c.authorName, c.authorEmail, c.committerName, c.committerEmail); reason != "" {
			return reason
		}
		queue = append(queue, c.parents...)
	}
	if len(existing) > maxExemptPushBoundaries {
		return exemptPushRefusalText(ref, pr, fmt.Sprintf("the pushed commits build on more than %d existing commits; push fewer at a time", maxExemptPushBoundaries))
	}
	for _, id := range existing {
		added, status, err := p.compareAddedCommits(req, agentName, repo, cmd.old, id)
		if err != nil {
			return exemptPushRefusalText(ref, pr, fmt.Sprintf("the commits up to %s could not be read (%s), so this push fails closed", shortOID(id), err.Error()))
		}
		if status == "ahead" || status == "identical" {
			descends = true
		}
		for _, c := range added {
			if reason := judge(c.SHA, c.Commit.Author.Name, c.Commit.Author.Email, c.Commit.Committer.Name, c.Commit.Committer.Email); reason != "" {
				return reason
			}
		}
	}
	if !descends {
		return exemptPushNonFastForwardText(ref, pr)
	}
	return ""
}

// exemptPushNonFastForwardText refuses a push that does not descend from the
// exempt PR's current head. Even a force-with-lease whose new commits all
// carry the lane identity can rewind the branch and drop the person's own
// commits, so a non-fast-forward is refused outright (#20933).
func exemptPushNonFastForwardText(ref string, pr pushHeadPR) string {
	return fmt.Sprintf("push refused: %s is the head branch of #%d, opened by %s. It carries the %s label, and this push is not a fast-forward of its current head, so it could rewind the branch and drop the person's commits. Force pushes (including --force-with-lease) onto it are refused: fetch the branch and push new commits on top of its head", ref, pr.Number, pr.User.Login, mergeMethodMergeLabel)
}

// compareCommit is the slice of a compare entry the rule reads.
type compareCommit struct {
	SHA    string `json:"sha"`
	Commit struct {
		Author struct {
			Name  string `json:"name"`
			Email string `json:"email"`
		} `json:"author"`
		Committer struct {
			Name  string `json:"name"`
			Email string `json:"email"`
		} `json:"committer"`
	} `json:"commit"`
}

// compareAddedCommits reads the commits head adds over base in repo, and
// the compare status ("ahead" or "identical" when base is an ancestor of
// head). A truncated answer (more commits than one page) or one without a
// status is an error.
func (p *GitHubProxy) compareAddedCommits(req *http.Request, agentName, repo, base, head string) ([]compareCommit, string, error) {
	u := fmt.Sprintf("%s/repos/%s/compare/%s...%s?per_page=%d", referenceAPIBase(req), repo, base, head, exemptComparePage)
	body, err := p.referenceLookupOrDefault()(u, p.reviewLookupToken(req, agentName, repo))
	if err != nil {
		return nil, "", err
	}
	var resp struct {
		Status       string          `json:"status"`
		TotalCommits *int            `json:"total_commits"`
		Commits      []compareCommit `json:"commits"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, "", fmt.Errorf("unreadable compare answer")
	}
	if resp.TotalCommits == nil {
		return nil, "", fmt.Errorf("compare answer without total_commits")
	}
	if *resp.TotalCommits > len(resp.Commits) {
		return nil, "", fmt.Errorf("%d commits, more than one page", *resp.TotalCommits)
	}
	for _, c := range resp.Commits {
		if c.SHA == "" {
			return nil, "", fmt.Errorf("compare entry without a sha")
		}
	}
	if resp.Status == "" {
		return nil, "", fmt.Errorf("compare answer without a status")
	}
	return resp.Commits, resp.Status, nil
}

// shortOID is the abbreviated form of a commit id for a refusal.
func shortOID(id string) string {
	const shortLen = 12
	if len(id) > shortLen {
		return id[:shortLen]
	}
	return id
}
