package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/vektah/gqlparser/v2/ast"
)

// Lane write guard (#19545): the non-push half of the person's-PR rule.
//
// The merge-method/merge exemption in push_person_pr.go only means something
// when a lane cannot grant it to itself, so lanes may not add or remove any
// merge-method/* label over REST or GraphQL, by any route that names or
// replaces a label set: POST/PUT/DELETE issues/N/labels, PATCH issues/N or
// POST issues with a labels field, and the GraphQL label mutations. A
// replacement or a clear is refused when the item already carries a
// merge-method/* label, because it would remove it.
//
// GraphQL ref writes (createCommitOnBranch, updateRef, updateRefs, deleteRef,
// mergeBranch) and REST DELETE git/refs/heads/<branch> are held to the same
// person's-PR rule as a push. GraphQL inputs carry node ids, so the guard
// resolves them with one GraphQL nodes query and fails closed when it cannot.
//
// Ref creation (REST POST /git/refs, GraphQL createRef) writes on no
// existing branch, so it skips the person's-PR lookup — but a merge train's
// own branch is a reserved name whatever points at it: creating one mints
// the prefix the train's exemptions key on, so it is refused outright
// (hivecommons/hive#28351).
//
// So are the writes that land on a PR's branch without naming it:
// update-branch (REST PUT pulls/N/update-branch, GraphQL
// updatePullRequestBranch) merges the base into PR N's own head, so it is
// refused when a person opened PR N (#20632); merging PR N or enabling its
// auto-merge (GraphQL mergePullRequest, enablePullRequestAutoMerge, and REST
// PUT pulls/N/merge, which rules_deny.go also refuses outright) writes onto
// N's base, so it is refused when that base is a person's PR head (#20635).
// A base that is the repository's default branch is not looked up.

// mergeMethodLabelPrefix is the hive-owned label namespace lanes may not write.
const mergeMethodLabelPrefix = "merge-method/"

// laneWriteBodyLimit bounds the REST body the guard buffers. An issue body is
// at most 65536 characters, so even fully \u-escaped it fits; a larger body
// is refused rather than forwarded unchecked.
const laneWriteBodyLimit = 1 << 20

// laneLabelPage is the page of an item's current labels the guard reads. A
// full page means there may be more, so the check fails closed.
const laneLabelPage = 100

// graphQLNodesLimit is GitHub's cap on ids in one nodes query.
const graphQLNodesLimit = 100

func isMergeMethodLabel(name string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(name)), mergeMethodLabelPrefix)
}

func anyMergeMethodLabel(names []string) (string, bool) {
	for _, n := range names {
		if isMergeMethodLabel(n) {
			return strings.TrimSpace(n), true
		}
	}
	return "", false
}

// labelWriteRefusedPrefix starts every label refusal, so laneWriteDenyCode
// can tell them from the branch refusals.
const labelWriteRefusedPrefix = "label write refused: "

// laneWriteDenyCode is the deny code for a guard refusal.
func laneWriteDenyCode(reason string) string {
	if strings.HasPrefix(reason, labelWriteRefusedPrefix) {
		return DenyReasonMergeMethodLabel
	}
	return DenyReasonPushPersonPR
}

// laneLabelRefusalText is the refusal for a lane write of a merge-method label.
func laneLabelRefusalText(label string) string {
	return fmt.Sprintf(labelWriteRefusedPrefix+"%q is a %s* label, which only a maintainer or the hive's own stage pass may add or remove; it decides how a PR is merged, so a lane cannot set it for itself. Ask a maintainer if the PR needs it", label, mergeMethodLabelPrefix)
}

// laneLabelLookupFailedText is the fail-closed refusal when the guard could
// not read the labels a write would add or remove.
func laneLabelLookupFailedText(why string) string {
	return fmt.Sprintf(labelWriteRefusedPrefix+"could not confirm that this write leaves %s* labels alone (%s), so it fails closed. Retry shortly; if it keeps happening, report it to the operator as a hive fault", mergeMethodLabelPrefix, why)
}

var (
	restIssueLabelsRE = regexp.MustCompile(`(?i)^(?:/api/v3)?/repos/([^/]+/[^/]+)/issues/(\d+)/labels/?$`)
	restIssueLabelRE  = regexp.MustCompile(`(?i)^(?:/api/v3)?/repos/([^/]+/[^/]+)/issues/(\d+)/labels/(.+)$`)
	restIssueRE       = regexp.MustCompile(`(?i)^(?:/api/v3)?/repos/([^/]+/[^/]+)/issues/(\d+)/?$`)
	restIssuesRE      = regexp.MustCompile(`(?i)^(?:/api/v3)?/repos/([^/]+/[^/]+)/issues/?$`)
	restHeadRefRE     = regexp.MustCompile(`(?i)^(?:/api/v3)?/repos/([^/]+/[^/]+)/git/refs/heads/(.+)$`)
	// restPullUpdateBranchRE and restPullMergeRE match the update-branch and
	// merge paths in every form the mode table lists (GitHub, GHE, and the
	// Gitea/Forgejo /api/v1 pulls/N/update).
	restPullUpdateBranchRE = regexp.MustCompile(`(?i)^(?:/api/v3|/api/v1)?/repos/([^/]+/[^/]+)/pulls/(\d+)/update(?:-branch)?/?$`)
	restPullMergeRE        = regexp.MustCompile(`(?i)^(?:/api/v3|/api/v1)?/repos/([^/]+/[^/]+)/pulls/(\d+)/merge/?$`)
	restPullRE             = regexp.MustCompile(`(?i)^(?:/api/v3|/api/v1)?/repos/([^/]+/[^/]+)/pulls/(\d+)/?$`)
	// restGitRefsRE matches the ref-creation path in every form the mode
	// table lists (GitHub, GHE, and the Gitea/Forgejo /api/v1 spelling).
	restGitRefsRE = regexp.MustCompile(`(?i)^(?:/api/v3|/api/v1)?/repos/([^/]+/[^/]+)/git/refs/?$`)
	// forgeBranchCreateRE matches the Gitea/Forgejo branch-creation path in
	// every form the mode table lists (the /api/v1 spelling and the bare
	// one); gitlabBranchCreateRE matches GitLab's. Both are inspected for
	// the reserved train prefix on every host, not only GitHub's.
	forgeBranchCreateRE  = regexp.MustCompile(`(?i)^(?:/api/v1)?/repos/[^/]+/[^/]+/branches/?$`)
	gitlabBranchCreateRE = regexp.MustCompile(`(?i)^(?:/api/v4)?/projects/.+?/repository/branches/?$`)
	// restIssueLabelsPrefixRE matches every labels path the mode table lets
	// through (it matches issues/N/labels as a prefix), so a spelling the
	// guard does not model is refused rather than skipped.
	restIssueLabelsPrefixRE = regexp.MustCompile(`(?i)^(?:/api/v3)?/repos/[^/]+/[^/]+/issues/\d+/labels`)
)

// laneRESTWriteRefusal applies the guard to a REST write from agentName (any
// identified caller other than the hive itself). It buffers and restores the
// body it reads; closeConn is true when only a prefix was read.
func (p *GitHubProxy) laneRESTWriteRefusal(req *http.Request, agentName string) (reason string, refused, closeConn bool) {
	if req == nil || agentName == "" || agentName == internalCallerName {
		return "", false, false
	}
	path := req.URL.Path
	if req.Method != http.MethodGet && req.Method != http.MethodHead && req.Method != http.MethodOptions && restIssueLabelsPrefixRE.MatchString(path) {
		if req.URL.RawQuery != "" {
			return laneLabelLookupFailedText("a label write may not carry a query string"), true, false
		}
		if !restIssueLabelsRE.MatchString(path) && !restIssueLabelRE.MatchString(path) {
			return laneLabelLookupFailedText("unrecognised labels path " + path), true, false
		}
	}
	switch req.Method {
	case http.MethodDelete:
		if m := restIssueLabelRE.FindStringSubmatch(path); m != nil {
			if isMergeMethodLabel(m[3]) {
				return laneLabelRefusalText(m[3]), true, false
			}
			return "", false, false
		}
		if m := restIssueLabelsRE.FindStringSubmatch(path); m != nil {
			return p.laneLabelRemovalRefusal(req, agentName, unescapeSlug(m[1]), m[2])
		}
		if m := restHeadRefRE.FindStringSubmatch(path); m != nil {
			if reason := p.personPRBranchRefusal(req, agentName, "write", unescapeSlug(m[1]), m[2]); reason != "" {
				return reason, true, false
			}
		}
		return "", false, false
	case http.MethodPost, http.MethodPut:
		if m := restPullUpdateBranchRE.FindStringSubmatch(path); m != nil {
			if reason := p.laneUpdateBranchRefusal(req, agentName, unescapeSlug(m[1]), m[2]); reason != "" {
				return reason, true, false
			}
			return "", false, false
		}
		if m := restPullMergeRE.FindStringSubmatch(path); m != nil {
			if reason := p.laneStackedMergeRefusal(req, agentName, unescapeSlug(m[1]), m[2]); reason != "" {
				return reason, true, false
			}
			return "", false, false
		}
		if m := restIssueLabelsRE.FindStringSubmatch(path); m != nil {
			body, reason, refused, closeConn := bufferLaneWriteBody(req)
			if refused {
				return reason, true, closeConn
			}
			var v any
			if err := json.Unmarshal(body, &v); err != nil {
				return laneLabelLookupFailedText("unreadable label list"), true, false
			}
			if label, ok := anyMergeMethodLabel(jsonStrings(v)); ok {
				return laneLabelRefusalText(label), true, false
			}
			if req.Method == http.MethodPut { // replaces the whole set
				return p.laneLabelRemovalRefusal(req, agentName, unescapeSlug(m[1]), m[2])
			}
			return "", false, false
		}
		if req.Method == http.MethodPost && restIssuesRE.MatchString(path) {
			return laneIssueLabelsFieldRefusal(req, nil)
		}
		if req.Method == http.MethodPost && restGitRefsRE.MatchString(path) {
			// Creating a ref writes on no existing branch, so only the
			// reserved train namespace is refused; anything else needs no
			// lookup (hivecommons/hive#28351).
			body, reason, refused, closeConn := bufferLaneWriteBody(req)
			if refused {
				return reason, true, closeConn
			}
			var v struct {
				Ref string `json:"ref"`
			}
			if err := json.Unmarshal(body, &v); err != nil || strings.TrimSpace(v.Ref) == "" {
				return personPRLookupFailedText("write", "the created ref", "the ref creation body names no readable ref"), true, false
			}
			for _, b := range branchNameCandidates(v.Ref) {
				if strings.HasPrefix(b, trainPRBranchPrefix) {
					return trainBranchRefusalText("write", "refs/heads/"+b), true, false
				}
			}
		}
		return "", false, false
	case http.MethodPatch:
		if m := restPullRE.FindStringSubmatch(path); m != nil {
			return p.lanePullRetargetRefusal(req, agentName, unescapeSlug(m[1]), m[2])
		}
		if m := restIssueRE.FindStringSubmatch(path); m != nil {
			return laneIssueLabelsFieldRefusal(req, func() (string, bool, bool) {
				return p.laneLabelRemovalRefusal(req, agentName, unescapeSlug(m[1]), m[2])
			})
		}
	}
	return "", false, false
}

// laneBranchCreateTrainRefusal refuses a lane's creation of a branch in the
// reserved train namespace through the branch-creation endpoints the mode
// table allows on Gitea, Forgejo and GitLab hosts: POST
// /repos/{owner}/{repo}/branches (new_branch_name) and POST
// /projects/{id}/repository/branches (branch, as a body field or a query
// parameter). Those hosts never reach laneRESTWriteRefusal — the person's-PR
// guard is GitHub-only — so this check is name-only and needs no lookup:
// minting the prefix is what buys a train's exemptions, whatever forge holds
// the branch (hivecommons/hive#28351). It buffers and restores the body it
// reads.
func laneBranchCreateTrainRefusal(req *http.Request) (reason string, refused, closeConn bool) {
	if req == nil || req.Method != http.MethodPost {
		return "", false, false
	}
	if !forgeBranchCreateRE.MatchString(req.URL.Path) && !gitlabBranchCreateRE.MatchString(req.URL.Path) {
		return "", false, false
	}
	names := []string{req.URL.Query().Get("branch")} // GitLab takes it here too
	body, reason, refused, closeConn := bufferLaneWriteBody(req)
	if refused {
		return reason, true, closeConn
	}
	var v struct {
		Branch    string `json:"branch"`          // GitLab
		NewBranch string `json:"new_branch_name"` // Gitea / Forgejo
	}
	if err := json.Unmarshal(body, &v); err == nil {
		names = append(names, v.Branch, v.NewBranch)
	} else if form, err := url.ParseQuery(string(body)); err == nil {
		names = append(names, form.Get("branch"), form.Get("new_branch_name"))
	}
	for _, n := range names {
		for _, b := range branchNameCandidates(n) {
			if strings.HasPrefix(b, trainPRBranchPrefix) {
				return trainBranchRefusalText("write", "refs/heads/"+b), true, false
			}
		}
	}
	for _, n := range names {
		if strings.TrimSpace(n) != "" {
			return "", false, false
		}
	}
	// A body the guard cannot read a branch name from fails closed.
	return personPRLookupFailedText("write", "the created branch", "the branch creation names no readable branch"), true, false
}

// laneIssueLabelsFieldRefusal checks the labels field of an issue create or
// edit body. replaced, when set, is the check for a labels field that
// replaces the item's current set.
func laneIssueLabelsFieldRefusal(req *http.Request, replaced func() (string, bool, bool)) (string, bool, bool) {
	body, reason, refused, closeConn := bufferLaneWriteBody(req)
	if refused {
		return reason, true, closeConn
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil {
		return laneLabelLookupFailedText("unreadable issue body"), true, false
	}
	raw, ok := obj["labels"]
	if !ok {
		return "", false, false
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return laneLabelLookupFailedText("unreadable labels field"), true, false
	}
	if label, ok := anyMergeMethodLabel(jsonStrings(v)); ok {
		return laneLabelRefusalText(label), true, false
	}
	if replaced != nil {
		return replaced()
	}
	return "", false, false
}

// bufferLaneWriteBody reads the request body and puts it back for forwarding.
func bufferLaneWriteBody(req *http.Request) (body []byte, reason string, refused, closeConn bool) {
	if req.Body == nil {
		return nil, "", false, false
	}
	if enc := req.Header.Get("Content-Encoding"); enc != "" && enc != "identity" {
		return nil, laneLabelLookupFailedText("content-encoded body"), true, false
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, laneWriteBodyLimit+1))
	if err != nil || len(body) > laneWriteBodyLimit {
		req.Body = bodyReadCloser{Reader: io.MultiReader(bytes.NewReader(body), req.Body), Closer: req.Body}
		return nil, laneLabelLookupFailedText("body unreadable or too large to check"), true, true
	}
	_ = req.Body.Close()
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	return body, "", false, false
}

// jsonStrings collects every string in a decoded JSON value: a label list is
// ["a"], {"labels":["a"]} or [{"name":"a"}], and all of them name labels.
func jsonStrings(v any) []string {
	var out []string
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			out = append(out, x)
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(v)
	return out
}

// laneLabelRemovalRefusal refuses a write that replaces or clears the labels
// of repo#number when the item now carries a merge-method label.
func (p *GitHubProxy) laneLabelRemovalRefusal(req *http.Request, agentName, repo, number string) (string, bool, bool) {
	u := fmt.Sprintf("%s/repos/%s/issues/%s/labels?per_page=%d", referenceAPIBase(req), repo, number, laneLabelPage)
	body, err := p.referenceLookupOrDefault()(u, p.reviewLookupToken(req, agentName, repo))
	if err != nil {
		return laneLabelLookupFailedText("current labels lookup failed: " + err.Error()), true, false
	}
	var labels []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(body, &labels); err != nil {
		return laneLabelLookupFailedText("unreadable current labels"), true, false
	}
	if len(labels) >= laneLabelPage {
		return laneLabelLookupFailedText("the item has more labels than one page"), true, false
	}
	for _, l := range labels {
		if isMergeMethodLabel(l.Name) {
			return laneLabelRefusalText(l.Name), true, false
		}
	}
	return "", false, false
}

// graphQLTopLevelKeys are the request keys GitHub reads, spelled exactly.
var graphQLTopLevelKeys = []string{"query", "variables", "operationName"}

// graphQLBodyAmbiguity refuses a GraphQL request this proxy and GitHub could
// read differently. encoding/json matches struct keys case-insensitively and
// lets the last duplicate win, so {"query":<mutation>,"Query":<read>} looks
// like a read here while GitHub runs the mutation. Stringified variables
// decode to nothing here. A query string could carry a second document. It
// returns a refusal, or "" (an unreadable body is left to GraphQLAllowed).
func graphQLBodyAmbiguity(req *http.Request, body []byte) string {
	if req != nil && req.URL != nil && req.URL.RawQuery != "" {
		return "graphql refused: a GraphQL request may not carry a URL query string; send the document in the body"
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil {
		return ""
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return ""
	}
	seen := map[string]bool{}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return ""
		}
		key, _ := kt.(string)
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return ""
		}
		for _, canon := range graphQLTopLevelKeys {
			if !strings.EqualFold(key, canon) {
				continue
			}
			if key != canon {
				return fmt.Sprintf("graphql refused: request key %q must be spelled %q", key, canon)
			}
			if seen[key] {
				return fmt.Sprintf("graphql refused: request key %q appears more than once", key)
			}
			seen[key] = true
			if key == "variables" {
				v := bytes.TrimSpace(raw)
				if len(v) == 0 || (v[0] != '{' && string(v) != "null") {
					return "graphql refused: variables must be a JSON object"
				}
			}
		}
	}
	return ""
}

// laneGraphQLGuardedRe names the mutations the guard reads, plus anything
// spelling "label". A document that matches nothing is not parsed. Field
// names cannot be escaped in GraphQL, and an alias still spells the real
// field, so a guarded mutation always matches.
var laneGraphQLGuardedRe = regexp.MustCompile(`(?i)(label|\b(createCommitOnBranch|createRef|updateRef|updateRefs|deleteRef|mergeBranch|updatePullRequest|updatePullRequestBranch|mergePullRequest|enablePullRequestAutoMerge|enqueuePullRequest)\b)`)

// laneGraphQLGuarded reports whether the guard must parse gq. A label input
// passed as a variable (updatePullRequest(input:$in) with labelIds inside
// $in) never spells "label" in the document, so the decoded variables are
// matched too; json.Marshal writes ASCII letters unescaped.
func laneGraphQLGuarded(gq graphQLRequest) bool {
	if laneGraphQLGuardedRe.MatchString(gq.Query) {
		return true
	}
	vars, err := json.Marshal(gq.Variables)
	return err != nil || laneGraphQLGuardedRe.Match(vars)
}

// laneGraphQLTargets is what a mutation document asks the guard to check.
type laneGraphQLTargets struct {
	labelNames  []string    // label names set directly (createLabel, updateLabel)
	labelIDs    []string    // label node ids added, removed or set
	labelables  []string    // items whose current label set is replaced or cleared
	refIDs      []string    // ref node ids written
	branches    [][2]string // {repo, branch} written by name
	repoRefs    []repoRefTarget
	prHeads     []string        // PR node ids whose own head is written (update-branch)
	deleteOnly  map[string]bool // refIDs only deleteRef names (a delete adds no commit)
	prBases     []string        // PR node ids merged, or set to auto-merge, into their base
	prRetargets []repoRefTarget // PR node id and requested base branch
	createdRefs []string        // fully qualified ref names a createRef would mint
}

// repoRefTarget is a ref named under a repository node id (updateRefs,
// mergeBranch).
type repoRefTarget struct {
	repoID, ref string
}

var errGraphQLTarget = errors.New("a guarded mutation's input could not be read")

// laneGraphQLRefusal applies the guard to a GraphQL request from agentName.
func (p *GitHubProxy) laneGraphQLRefusal(req *http.Request, agentName string, body []byte) string {
	if agentName == "" || agentName == internalCallerName {
		return ""
	}
	var gq graphQLRequest
	if err := json.Unmarshal(body, &gq); err != nil {
		return "" // GraphQLAllowed refuses an unreadable body
	}
	if !isGitHubGraphQLMutation(gq.Query) || !laneGraphQLGuarded(gq) {
		return ""
	}
	g := parseScopedGraphQL(body)
	if g == nil {
		return "write refused: the GraphQL mutation could not be parsed to check its label and branch writes, so it fails closed"
	}
	if g.op.Operation != ast.Mutation {
		return ""
	}
	t, err := collectLaneGraphQLTargets(g)
	if err != nil {
		return "write refused: " + err.Error() + ", so it fails closed"
	}
	// A ref creation mints a name, not a write onto an existing branch, so
	// only the reserved train namespace is refused (hivecommons/hive#28351):
	// a lane must not be able to grant its pull request the train's
	// exemptions by naming its branch hive-train-pr/....
	for _, ref := range t.createdRefs {
		for _, b := range branchNameCandidates(ref) {
			if strings.HasPrefix(b, trainPRBranchPrefix) {
				return trainBranchRefusalText("write", "refs/heads/"+b)
			}
		}
	}
	if label, ok := anyMergeMethodLabel(t.labelNames); ok {
		return laneLabelRefusalText(label)
	}
	ids := append(append(append(append([]string(nil), t.labelIDs...), t.labelables...), t.refIDs...), repoIDs(t.repoRefs)...)
	ids = append(append(ids, t.prHeads...), t.prBases...)
	ids = append(ids, repoIDs(t.prRetargets)...)
	nodes := map[string]graphQLNode{}
	if len(ids) > 0 {
		nodes, err = p.resolveGraphQLNodes(req, agentName, ids)
		if err != nil {
			if len(t.labelIDs)+len(t.labelables) > 0 {
				return laneLabelLookupFailedText("node lookup failed: " + err.Error())
			}
			return personPRLookupFailedText("write", "the written ref", "node lookup failed: "+err.Error())
		}
	}
	for _, id := range t.labelIDs {
		if n := nodes[id]; isMergeMethodLabel(n.Name) {
			return laneLabelRefusalText(n.Name)
		}
	}
	for _, id := range t.labelables {
		n := nodes[id]
		if n.Labels == nil || n.Labels.TotalCount > len(n.Labels.Nodes) {
			return laneLabelLookupFailedText("could not read the current labels of " + id)
		}
		for _, l := range n.Labels.Nodes {
			if isMergeMethodLabel(l.Name) {
				return laneLabelRefusalText(l.Name)
			}
		}
	}
	// moves are writes that point a branch at commits the lane chose
	// (updateRef, updateRefs, mergeBranch, merging a PR into it): on an
	// exempt person's PR they could carry commits authored as the person,
	// which the merge commit keeps, so they are refused there too (#20636).
	// createCommitOnBranch is attributed to the App and a delete adds no
	// commit, so those stay on the plain rule.
	branches := append([][2]string(nil), t.branches...)
	var moves [][2]string
	for _, id := range t.refIDs {
		n := nodes[id]
		if n.Repository == nil || n.Repository.NameWithOwner == "" || n.Name == "" {
			return personPRLookupFailedText("write", id, "the ref could not be resolved")
		}
		if n.Prefix == "refs/heads/" {
			if t.deleteOnly[id] {
				branches = append(branches, [2]string{n.Repository.NameWithOwner, n.Name})
			} else {
				moves = append(moves, [2]string{n.Repository.NameWithOwner, n.Name})
			}
		}
	}
	for _, rr := range t.repoRefs {
		repo := nodes[rr.repoID].NameWithOwner
		if repo == "" {
			return personPRLookupFailedText("write", rr.ref, "the repository could not be resolved")
		}
		if strings.HasPrefix(rr.ref, "refs/") && !strings.HasPrefix(rr.ref, "refs/heads/") {
			continue // a tag or another namespace is never a PR head
		}
		for _, b := range branchNameCandidates(rr.ref) {
			moves = append(moves, [2]string{repo, b})
		}
	}
	for _, id := range t.prHeads {
		n := nodes[id]
		pr, ok := n.pullRequest()
		if !ok || n.HeadRefName == "" || n.Repository == nil || n.Repository.NameWithOwner == "" {
			return personPRLookupFailedText("write", id, "the pull request could not be resolved")
		}
		if reason := p.personPRTargetRefusal("write", "refs/heads/"+n.HeadRefName, n.Repository.NameWithOwner, pr); reason != "" {
			return reason
		}
	}
	for _, id := range t.prBases {
		n := nodes[id]
		if n.Typename != "PullRequest" || n.BaseRefName == "" || n.BaseRepository == nil || n.BaseRepository.NameWithOwner == "" {
			return personPRLookupFailedText("write", id, "the pull request's base could not be resolved")
		}
		if d := n.BaseRepository.DefaultBranchRef; d != nil && d.Name == n.BaseRefName {
			continue // the default branch is never a PR head the rule protects
		}
		moves = append(moves, [2]string{n.BaseRepository.NameWithOwner, n.BaseRefName})
	}
	for _, target := range t.prRetargets {
		n := nodes[target.repoID]
		if n.Typename != "PullRequest" || n.BaseRepository == nil || !validRepoSlug(n.BaseRepository.NameWithOwner) || n.BaseRepository.DefaultBranchRef == nil || strings.TrimSpace(n.BaseRepository.DefaultBranchRef.Name) == "" {
			return personPRLookupFailedText("write", target.ref, "the pull request's base repository or default branch could not be resolved")
		}
		for _, base := range branchNameCandidates(target.ref) {
			if strings.TrimSpace(base) == "" {
				return personPRLookupFailedText("write", target.ref, "empty base branch")
			}
			if base != n.BaseRepository.DefaultBranchRef.Name {
				branches = append(branches, [2]string{n.BaseRepository.NameWithOwner, base})
			}
		}
	}
	for _, b := range branches {
		if reason := p.personPRBranchRefusal(req, agentName, "write", b[0], b[1]); reason != "" {
			return reason
		}
	}
	for _, b := range moves {
		reason, exempt := p.personPRBranchVerdict(req, agentName, "write", b[0], b[1])
		if reason != "" {
			return reason
		}
		if exempt != nil {
			return exemptRefMoveRefusalText("refs/heads/"+b[1], *exempt)
		}
	}
	return ""
}

// branchNameCandidates is every branch a ref spelling may name: refs/heads/x
// is x; heads/x may be the branch "heads/x" or x, so both are checked.
func branchNameCandidates(ref string) []string {
	if b, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
		return []string{b}
	}
	if b, ok := strings.CutPrefix(ref, "heads/"); ok && b != "" {
		return []string{ref, b}
	}
	return []string{ref}
}

func repoIDs(rr []repoRefTarget) []string {
	out := make([]string, 0, len(rr))
	for _, r := range rr {
		out = append(out, r.repoID)
	}
	return out
}

// collectLaneGraphQLTargets reads the guarded fields of a mutation.
func collectLaneGraphQLTargets(g *scopedGraphQL) (laneGraphQLTargets, error) {
	var t laneGraphQLTargets
	for _, f := range g.fields(g.op.SelectionSet, 0) {
		input, _ := g.args(f)["input"].(map[string]any)
		str := func(key string) (string, error) {
			s, ok := input[key].(string)
			if !ok || strings.TrimSpace(s) == "" {
				return "", fmt.Errorf("%w (%s.%s)", errGraphQLTarget, f.Name, key)
			}
			return s, nil
		}
		ids := func(key string) ([]string, error) {
			list, ok := input[key].([]any)
			if !ok {
				return nil, fmt.Errorf("%w (%s.%s)", errGraphQLTarget, f.Name, key)
			}
			out := make([]string, 0, len(list))
			for _, e := range list {
				s, ok := e.(string)
				if !ok || s == "" {
					return nil, fmt.Errorf("%w (%s.%s)", errGraphQLTarget, f.Name, key)
				}
				out = append(out, s)
			}
			return out, nil
		}
		// Any argument key spelling "label" is read as label names too, so a
		// label input this guard does not model by name is still checked.
		// Node ids never start with merge-method/, so ids read this way are
		// harmless.
		t.labelNames = append(t.labelNames, labelKeyedStrings(g.args(f))...)
		var err error
		switch f.Name {
		case "addLabelsToLabelable", "removeLabelsFromLabelable":
			var l []string
			l, err = ids("labelIds")
			t.labelIDs = append(t.labelIDs, l...)
		case "clearLabelsFromLabelable":
			var id string
			id, err = str("labelableId")
			t.labelables = append(t.labelables, id)
		case "updatePullRequest", "updateIssue":
			if f.Name == "updatePullRequest" {
				if _, set := input["baseRefName"]; set {
					var id, base string
					if id, err = str("pullRequestId"); err == nil {
						base, err = str("baseRefName")
					}
					if err != nil {
						return t, err
					}
					t.prRetargets = append(t.prRetargets, repoRefTarget{id, base})
				}
			}
			if _, set := input["labelIds"]; !set {
				break
			}
			key := "pullRequestId"
			if f.Name == "updateIssue" {
				key = "id"
			}
			var l []string
			var id string
			if l, err = ids("labelIds"); err == nil {
				id, err = str(key)
			}
			t.labelIDs = append(t.labelIDs, l...)
			t.labelables = append(t.labelables, id)
		case "createIssue":
			if _, set := input["labelIds"]; set {
				var l []string
				l, err = ids("labelIds")
				t.labelIDs = append(t.labelIDs, l...)
			}
		case "createLabel":
			var name string
			name, err = str("name")
			t.labelNames = append(t.labelNames, name)
		case "updateLabel":
			var id string
			if id, err = str("id"); err == nil {
				t.labelIDs = append(t.labelIDs, id)
				if name, ok := input["name"].(string); ok {
					t.labelNames = append(t.labelNames, name)
				}
			}
		case "deleteLabel":
			var id string
			id, err = str("id")
			t.labelIDs = append(t.labelIDs, id)
		case "createCommitOnBranch":
			branch, _ := input["branch"].(map[string]any)
			repo, _ := branch["repositoryNameWithOwner"].(string)
			name, _ := branch["branchName"].(string)
			id, _ := branch["id"].(string)
			// Both spellings are checked when both are given: which one
			// GitHub honours is not ours to guess.
			if id != "" {
				t.refIDs = append(t.refIDs, id)
			}
			if repo != "" && name != "" {
				for _, b := range branchNameCandidates(name) {
					t.branches = append(t.branches, [2]string{repo, b})
				}
			}
			if id == "" && (repo == "" || name == "") {
				err = fmt.Errorf("%w (%s.branch)", errGraphQLTarget, f.Name)
			}
		case "createRef":
			// Only the ref name matters here: creating a ref writes on no
			// existing branch, so the reserved train namespace is refused in
			// laneGraphQLRefusal without a lookup, and the repositoryId the
			// mutation also needs is GitHub's to reject
			// (hivecommons/hive#28351).
			var name string
			if name, err = str("name"); err == nil {
				t.createdRefs = append(t.createdRefs, name)
			}
		case "updateRef", "deleteRef":
			var id string
			id, err = str("refId")
			t.refIDs = append(t.refIDs, id)
			if t.deleteOnly == nil {
				t.deleteOnly = map[string]bool{}
			}
			// A ref only ever deleted adds no commit; one also updated in
			// the same document is a move.
			if seen, ok := t.deleteOnly[id]; !ok || seen {
				t.deleteOnly[id] = f.Name == "deleteRef"
			}
		case "updateRefs":
			var repoID string
			if repoID, err = str("repositoryId"); err == nil {
				updates, ok := input["refUpdates"].([]any)
				if !ok {
					err = fmt.Errorf("%w (%s.refUpdates)", errGraphQLTarget, f.Name)
				}
				for _, u := range updates {
					m, _ := u.(map[string]any)
					name, _ := m["name"].(string)
					if name == "" {
						err = fmt.Errorf("%w (%s.refUpdates.name)", errGraphQLTarget, f.Name)
						break
					}
					t.repoRefs = append(t.repoRefs, repoRefTarget{repoID, name})
				}
			}
		case "updatePullRequestBranch":
			var id string
			id, err = str("pullRequestId")
			t.prHeads = append(t.prHeads, id)
		case "mergePullRequest", "enablePullRequestAutoMerge", "enqueuePullRequest":
			var id string
			id, err = str("pullRequestId")
			t.prBases = append(t.prBases, id)
		case "mergeBranch":
			var repoID, base string
			if repoID, err = str("repositoryId"); err == nil {
				if base, err = str("base"); err == nil {
					t.repoRefs = append(t.repoRefs, repoRefTarget{repoID, base})
				}
			}
		}
		if err != nil {
			return t, err
		}
	}
	return t, nil
}

// labelKeyedStrings collects the strings under every key, at any depth,
// whose name contains "label".
func labelKeyedStrings(v any) []string {
	var out []string
	var walk func(any, bool)
	walk = func(v any, labelled bool) {
		switch x := v.(type) {
		case string:
			if labelled {
				out = append(out, x)
			}
		case []any:
			for _, e := range x {
				walk(e, labelled)
			}
		case map[string]any:
			for k, e := range x {
				walk(e, labelled || strings.Contains(strings.ToLower(k), "label"))
			}
		}
	}
	walk(v, false)
	return out
}
