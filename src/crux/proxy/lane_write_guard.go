package proxy

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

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
	// merge paths in every form the mode table lists (GitHub, GHE, /api/v1).
	restPullUpdateBranchRE = regexp.MustCompile(`(?i)^(?:/api/v3|/api/v1)?/repos/([^/]+/[^/]+)/pulls/(\d+)/update-branch/?$`)
	restPullMergeRE        = regexp.MustCompile(`(?i)^(?:/api/v3|/api/v1)?/repos/([^/]+/[^/]+)/pulls/(\d+)/merge/?$`)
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
		return "", false, false
	case http.MethodPatch:
		if m := restIssueRE.FindStringSubmatch(path); m != nil {
			return laneIssueLabelsFieldRefusal(req, func() (string, bool, bool) {
				return p.laneLabelRemovalRefusal(req, agentName, unescapeSlug(m[1]), m[2])
			})
		}
	}
	return "", false, false
}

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
	if strings.EqualFold(pr.Base.Ref, pr.Base.Repo.DefaultBranch) {
		return ""
	}
	return p.personPRBranchRefusal(req, agentName, "write", baseRepo, pr.Base.Ref)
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
var laneGraphQLGuardedRe = regexp.MustCompile(`(?i)(label|\b(createCommitOnBranch|updateRef|updateRefs|deleteRef|mergeBranch|updatePullRequestBranch|mergePullRequest|enablePullRequestAutoMerge)\b)`)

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
	labelNames []string    // label names set directly (createLabel, updateLabel)
	labelIDs   []string    // label node ids added, removed or set
	labelables []string    // items whose current label set is replaced or cleared
	refIDs     []string    // ref node ids written
	branches   [][2]string // {repo, branch} written by name
	repoRefs   []repoRefTarget
	prHeads    []string // PR node ids whose own head is written (update-branch)
	prBases    []string // PR node ids merged, or set to auto-merge, into their base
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
	if label, ok := anyMergeMethodLabel(t.labelNames); ok {
		return laneLabelRefusalText(label)
	}
	ids := append(append(append(append([]string(nil), t.labelIDs...), t.labelables...), t.refIDs...), repoIDs(t.repoRefs)...)
	ids = append(append(ids, t.prHeads...), t.prBases...)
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
	branches := append([][2]string(nil), t.branches...)
	for _, id := range t.refIDs {
		n := nodes[id]
		if n.Repository == nil || n.Repository.NameWithOwner == "" || n.Name == "" {
			return personPRLookupFailedText("write", id, "the ref could not be resolved")
		}
		if n.Prefix == "refs/heads/" {
			branches = append(branches, [2]string{n.Repository.NameWithOwner, n.Name})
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
			branches = append(branches, [2]string{repo, b})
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
		if d := n.BaseRepository.DefaultBranchRef; d != nil && strings.EqualFold(d.Name, n.BaseRefName) {
			continue // the default branch is never a PR head the rule protects
		}
		branches = append(branches, [2]string{n.BaseRepository.NameWithOwner, n.BaseRefName})
	}
	for _, b := range branches {
		if reason := p.personPRBranchRefusal(req, agentName, "write", b[0], b[1]); reason != "" {
			return reason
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
		case "updateRef", "deleteRef":
			var id string
			id, err = str("refId")
			t.refIDs = append(t.refIDs, id)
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
		case "mergePullRequest", "enablePullRequestAutoMerge":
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

// graphQLNode is the slice of a resolved node the guard reads.
type graphQLNode struct {
	Typename      string `json:"__typename"`
	ID            string `json:"id"`
	Name          string `json:"name"`
	Prefix        string `json:"prefix"`
	NameWithOwner string `json:"nameWithOwner"`
	Repository    *struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
	Labels *struct {
		TotalCount int `json:"totalCount"`
		Nodes      []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	} `json:"labels"`
	// The PullRequest fields the update-branch and merge checks read.
	Number int `json:"number"`
	Author *struct {
		Typename string `json:"__typename"`
		Login    string `json:"login"`
	} `json:"author"`
	HeadRefName    string `json:"headRefName"`
	BaseRefName    string `json:"baseRefName"`
	BaseRepository *struct {
		NameWithOwner    string `json:"nameWithOwner"`
		DefaultBranchRef *struct {
			Name string `json:"name"`
		} `json:"defaultBranchRef"`
	} `json:"baseRepository"`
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

// graphQLNodesQuery resolves label, ref, repository, issue and PR node ids;
// a PR also answers its author, head and base for the update-branch and
// merge checks.
const graphQLNodesQuery = `query($ids:[ID!]!){nodes(ids:$ids){__typename ... on Label{id name} ... on Ref{id name prefix repository{nameWithOwner}} ... on Repository{id nameWithOwner} ... on Issue{id labels(first:100){totalCount nodes{name}}} ... on PullRequest{id number author{__typename login} headRefName baseRefName repository{nameWithOwner} baseRepository{nameWithOwner defaultBranchRef{name}} labels(first:100){totalCount nodes{name}}}}}`

// resolveGraphQLNodes looks ids up in one nodes query. Any id GitHub does not
// resolve is an error: the guard cannot vouch for it.
func (p *GitHubProxy) resolveGraphQLNodes(req *http.Request, agentName string, ids []string) (map[string]graphQLNode, error) {
	uniq := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			uniq = append(uniq, id)
		}
	}
	if len(uniq) > graphQLNodesLimit {
		return nil, fmt.Errorf("more than %d node ids", graphQLNodesLimit)
	}
	q, err := json.Marshal(map[string]any{"query": graphQLNodesQuery, "variables": map[string]any{"ids": uniq}})
	if err != nil {
		return nil, err
	}
	body, err := p.graphQLLookupOrDefault()(graphQLEndpoint(req), p.reviewLookupToken(req, agentName, ""), q)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Data struct {
			Nodes []*graphQLNode `json:"nodes"`
		} `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("unreadable nodes answer")
	}
	if len(resp.Errors) > 0 || len(resp.Data.Nodes) != len(uniq) {
		return nil, fmt.Errorf("GitHub did not resolve every node id")
	}
	out := make(map[string]graphQLNode, len(uniq))
	for i, n := range resp.Data.Nodes {
		if n == nil || !sameGraphQLNode(uniq[i], *n) {
			return nil, fmt.Errorf("GitHub did not resolve node %s", uniq[i])
		}
		out[uniq[i]] = *n
	}
	return out, nil
}

// sameGraphQLNode reports whether n, the answer at sent's position, is the
// node sent names. GitHub answers nodes(ids:) positionally, and answers a
// legacy-format id (base64 of "<len>:<Type><key>") with the object's
// next-format id, so the ids differ only by format; that answer is accepted
// when its __typename is the type the legacy id encodes. Any other
// mismatch is not.
func sameGraphQLNode(sent string, n graphQLNode) bool {
	if n.ID == sent {
		return true
	}
	typ, ok := legacyNodeType(sent)
	return ok && n.ID != "" && n.Typename == typ
}

// legacyNodeType decodes a legacy-format GraphQL node id, base64 of
// "<len>:<Type><key>" where <len> is the length of <Type> (for example
// "010:Repository1296269"), and returns <Type>.
func legacyNodeType(id string) (string, bool) {
	raw, err := base64.StdEncoding.DecodeString(id)
	if err != nil {
		if raw, err = base64.RawStdEncoding.DecodeString(id); err != nil {
			return "", false
		}
	}
	lenText, rest, ok := strings.Cut(string(raw), ":")
	if !ok || lenText == "" {
		return "", false
	}
	n, err := strconv.Atoi(lenText)
	if err != nil || n <= 0 || n >= len(rest) {
		return "", false
	}
	typ := rest[:n]
	for _, r := range typ {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z') {
			return "", false
		}
	}
	return typ, true
}

// graphQLEndpoint is the GraphQL URL for the forge host a request is bound
// for: api.github.com/graphql, or <host>/api/graphql on GHE.
func graphQLEndpoint(req *http.Request) string {
	base := referenceAPIBase(req)
	if b, ok := strings.CutSuffix(base, "/api/v3"); ok {
		return b + "/api/graphql"
	}
	return base + "/graphql"
}

// graphQLLookupFunc is the POST the guard's node lookup uses. Tests swap it.
type graphQLLookupFunc func(url, token string, body []byte) ([]byte, error)

// graphQLLookupTimeout is the client timeout of the default GraphQL lookup.
const graphQLLookupTimeout = 10 * time.Second

func defaultGraphQLLookup(url, token string, payload []byte) ([]byte, error) {
	client := &http.Client{Timeout: graphQLLookupTimeout, CheckRedirect: egressCheckRedirect()}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, referenceLookupLimit))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("GitHub answered %d", resp.StatusCode)
	}
	return body, nil
}

// graphQLLookupOrDefault is the GraphQL lookup behind the policy-seam guard:
// a panic or a lookup that outlives referenceLookupTimeout is an error.
func (p *GitHubProxy) graphQLLookupOrDefault() graphQLLookupFunc {
	lookup := p.graphQLLookup
	if lookup == nil {
		lookup = defaultGraphQLLookup
	}
	return func(url, token string, payload []byte) ([]byte, error) {
		type answer struct {
			body []byte
			err  error
		}
		a, ok := callPolicySeam(p, "GraphQL node lookup", referenceLookupTimeout, func() answer {
			body, err := lookup(url, token, payload)
			return answer{body, err}
		})
		if !ok {
			return nil, errReferenceLookupFailed
		}
		return a.body, a.err
	}
}
