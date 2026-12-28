package proxy

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/vektah/gqlparser/v2/ast"
)

// Per-lane refusal of reads of repositories the operator did not list
// (hivecommons/hive#27484).
//
// The policies tell an agent to read only project.repos and
// project.reference_repos, but nothing enforced it for reads: a lane could
// read any public repository through the proxy, and trajectory review then
// paused the whole lane after the fact. For a lane the operator lists under
// read_surface.block_unlisted_repos the proxy refuses the REQUEST instead, so
// the agent is told why and keeps working. Whether a lane may read a
// repository is the operator's decision, made by listing it in
// project.reference_repos.
//
// Refused, for a repository in neither list:
//   - REST paths under /repos/<owner>/<repo>, whichever client sends them,
//     with or without the /api/v3 prefix of a GitHub Enterprise host;
//   - git smart HTTP (info/refs, git-upload-pack): git fetch and clone;
//   - a repo:<owner>/<repo> qualifier in GET /search/issues, /search/code or
//     /search/commits;
//   - a GraphQL `repository(owner:, name:)` field at any depth (or
//     `repository(name:)` directly under an organization or user), and a
//     GraphQL `search(query:)` whose query carries such a qualifier;
//   - a GraphQL `search` not confined to named repositories whose selection
//     goes beyond openSearchFields. The hits are in repositories the request
//     does not name, and a selection set can descend from a hit into file
//     contents, which a REST search cannot.
//
// Deliberately still allowed:
//   - a search that names no repository (keyword search), over GraphQL
//     with the fields in openSearchFields;
//   - paths that name a repository only by numeric id (/repositories/<id>),
//     GraphQL `node`/`resource` lookups, org- and user-level reads: the
//     repository is not in the request, so the proxy cannot judge it;
//   - the hive's own traffic, and a caller the proxy cannot name.
//
// The predicates are only asked for a request that names a repository, and
// the lane predicate first, so an unlisted lane pays nothing beyond the
// extraction.

var (
	// unlistedSearchPath is the REST search endpoints that take repo:
	// qualifiers.
	unlistedSearchPath = regexp.MustCompile(`(?i)^(?:/api/v3)?/search/(?:issues|code|commits)/?$`)
	// unlistedRESTRepoPath is a REST path under one repository. ExtractRepo
	// does not know the /api/v3 prefix of a GitHub Enterprise host.
	unlistedRESTRepoPath = regexp.MustCompile(`(?i)^(?:/api/v3)?/repos/([^/]+/[^/]+)`)
	// unlistedGraphQLPath is the GraphQL endpoint, /api/graphql on a GitHub
	// Enterprise host.
	unlistedGraphQLPath = regexp.MustCompile(`(?i)^(?:/api)?/graphql/?$`)
	// gitSmartHTTPNoSuffix is a git smart HTTP path without the .git suffix,
	// which github.com accepts too (`git clone https://github.com/o/r`).
	gitSmartHTTPNoSuffix = regexp.MustCompile(`^/([^/]+)/([^/]+?)(?:\.git)?/(?:info/refs|git-upload-pack)$`)
)

const (
	// unlistedGraphQLMaxDepth and unlistedGraphQLMaxFields bound the walk of
	// a GraphQL document. One that exceeds either is refused, not half read.
	unlistedGraphQLMaxDepth  = 32
	unlistedGraphQLMaxFields = 20000
)

// openSearchFields is what a GraphQL search that is not confined to named
// repositories may select: the paging fields, and roughly the metadata a REST
// keyword search returns for a hit. The names are allowed at any depth below
// the search, so none may lead to repository contents, comments or another
// list of repositories.
var openSearchFields = map[string]bool{
	// The search connection.
	"nodes": true, "edges": true, "node": true, "cursor": true,
	"pageInfo": true, "hasNextPage": true, "hasPreviousPage": true,
	"startCursor": true, "endCursor": true,
	"issueCount": true, "repositoryCount": true, "discussionCount": true,
	"userCount": true, "wikiCount": true,
	// Objects whose fields are held to this list too.
	"author": true, "owner": true, "repository": true, "labels": true,
	"primaryLanguage": true,
	// Scalars.
	"__typename": true, "id": true, "databaseId": true, "number": true,
	"title": true, "body": true, "bodyText": true, "url": true,
	"state": true, "stateReason": true, "isDraft": true, "closed": true,
	"merged": true, "createdAt": true, "updatedAt": true, "closedAt": true,
	"mergedAt": true, "pushedAt": true, "login": true, "name": true,
	"nameWithOwner": true, "description": true, "color": true,
	"homepageUrl": true, "stargazerCount": true, "forkCount": true,
	"isPrivate": true, "isFork": true, "isArchived": true,
	"visibility": true, "totalCount": true,
}

// openSearchReason is the agent-facing directive for a GraphQL search that
// could read field from repositories the request does not name.
func openSearchReason(field string) string {
	return "this GraphQL search is not confined to named repositories and selects `" + field + "`, which could read from a repository in neither project.repos nor project.reference_repos (read_surface.block_unlisted_repos). Select only metadata such as number, title, url and repository { nameWithOwner }, or confine an issue, discussion or repository search with repo:<owner>/<repo> qualifiers for listed repositories and no OR or NOT."
}

// unlistedRepoReason is the agent-facing directive for a refused read.
func unlistedRepoReason(repo string) string {
	return "repository " + repo + " is in neither project.repos nor project.reference_repos, and this lane may read only those (read_surface.block_unlisted_repos). Do NOT retry through another client or path. If you need it, say so in your report: an operator who agrees lists it under project.reference_repos."
}

// unlistedRepoUnknownReason answers a read when a predicate failed or the
// request could not be read. It does not claim an operator setting the proxy
// could not evaluate.
const unlistedRepoUnknownReason = "the proxy could not evaluate read_surface.block_unlisted_repos for this request, so the read is refused: policy checks fail closed. Retry shortly; if it keeps happening, report it to the operator as a hive fault."

// restReadRepos returns the repositories ("owner/repo") a REST or git read
// names. A write returns nothing: writes to an unlisted repository are
// refused by the repo filter and reference_repos already. ok is false when
// a search query could not be parsed (fail closed).
func restReadRepos(method, path, rawQuery string) (repos []string, ok bool) {
	if writeMethods[method] && !gitUploadPackPath.MatchString(path) && !strings.HasSuffix(path, "/git-upload-pack") {
		return nil, true
	}
	if unlistedSearchPath.MatchString(path) {
		values, err := url.ParseQuery(rawQuery)
		if err != nil {
			return nil, false
		}
		for _, q := range values["q"] {
			r, readable := searchRepoQualifiers(q)
			if !readable {
				return nil, false
			}
			repos = append(repos, r...)
		}
		return repos, true
	}
	if m := unlistedRESTRepoPath.FindStringSubmatch(path); m != nil {
		return []string{unescapeSlug(m[1])}, true
	}
	if repo := ExtractRepo(path); repo != "" {
		return []string{repo}, true
	}
	if m := gitSmartHTTPNoSuffix.FindStringSubmatch(path); m != nil {
		return []string{unescapeSlug(m[1] + "/" + m[2])}, true
	}
	return nil, true
}

// searchRepoQualifiers returns the repositories a search query's repo:
// qualifiers name. A query with an unbalanced double quote is unreadable,
// for the same reason as searchIsLookup.
func searchRepoQualifiers(q string) ([]string, bool) {
	if strings.Count(q, `"`)%2 != 0 {
		return nil, false
	}
	var repos []string
	for _, tok := range splitSearchQuery(q) {
		if strings.HasPrefix(tok, "-") {
			continue // an exclusion reads nothing from the repository
		}
		name, value, found := strings.Cut(tok, ":")
		if !found || !strings.EqualFold(name, "repo") {
			continue
		}
		value = strings.Trim(value, `"`)
		for _, v := range strings.Split(value, ",") {
			if v = strings.TrimSpace(v); v != "" {
				repos = append(repos, v)
			}
		}
	}
	return repos, true
}

// searchConfined reports whether a GraphQL search returns only hits from the
// repositories its repo: qualifiers name (repos). OR and NOT can widen a query
// past its qualifiers, and a USER search does not honour them.
func searchConfined(searchType, q string, repos []string) bool {
	if len(repos) == 0 {
		return false
	}
	switch {
	case strings.HasPrefix(searchType, "ISSUE"), searchType == "DISCUSSION", searchType == "REPOSITORY":
	default:
		return false
	}
	for _, tok := range splitSearchQuery(q) {
		if strings.EqualFold(tok, "OR") || strings.EqualFold(tok, "NOT") {
			return false
		}
	}
	return true
}

// graphQLReadRepos returns the repositories a GraphQL document names: every
// `repository(owner:, name:)` field at any depth of the operation GitHub
// runs, and every repo: qualifier in a `search(query:)` argument. openField is
// a field outside openSearchFields selected under a search that is not
// confined to such repositories, or "". ok is false when the body cannot be
// read or a repository argument is not a literal the proxy can resolve (fail
// closed).
func graphQLReadRepos(body []byte) (repos []string, openField string, ok bool) {
	g := parseScopedGraphQL(body)
	if g == nil {
		return nil, "", false
	}
	ok = true
	visited := 0
	// owner is the login of the organization or user the set is selected
	// on, and open whether the set is under an unconfined search.
	var walk func(set ast.SelectionSet, depth int, owner string, open bool)
	walk = func(set ast.SelectionSet, depth int, owner string, open bool) {
		if len(set) == 0 || !ok {
			return
		}
		if depth > unlistedGraphQLMaxDepth {
			ok = false
			return
		}
		for _, f := range g.fields(set, 0) {
			if visited++; visited > unlistedGraphQLMaxFields {
				ok = false
			}
			if !ok {
				return
			}
			if open && openField == "" && !openSearchFields[f.Name] {
				openField = f.Name
			}
			childOwner, childOpen := "", open
			switch f.Name {
			case "organization", "user", "repositoryOwner":
				childOwner, _ = g.args(f)["login"].(string)
			case "repository":
				// Query.repository takes owner and name;
				// RepositoryOwner.repository takes only name, and the
				// enclosing field names the owner. A `repository`
				// sub-selection of an issue or pull request carries no
				// arguments and names the parent's repository, which the
				// query reached some other way.
				if len(f.Arguments) == 0 {
					break
				}
				args := g.args(f)
				repoOwner := owner
				if v, has := args["owner"]; has {
					repoOwner, _ = v.(string)
				}
				name, _ := args["name"].(string)
				if !validGraphQLRepo(repoOwner + "/" + name) {
					ok = false
					return
				}
				repos = append(repos, repoOwner+"/"+name)
			case "search":
				args := g.args(f)
				q, _ := args["query"].(string)
				searchType, _ := args["type"].(string)
				named, readable := searchRepoQualifiers(q)
				if !readable {
					ok = false
					return
				}
				repos = append(repos, named...)
				childOpen = open || !searchConfined(searchType, q, named)
			}
			walk(f.SelectionSet, depth+1, childOwner, childOpen)
		}
	}
	walk(g.op.SelectionSet, 0, "", false)
	return repos, openField, ok
}

// repoListedForReads reports whether repo may be read by a lane under
// read_surface.block_unlisted_repos: an entry of project.repos or
// project.reference_repos (the hive's live predicate), or the hive owner's
// fork of a reference repo, which reference_repos already lets a lane push
// to. With no predicate installed the proxy falls back to the repos it was
// built with.
func (p *GitHubProxy) repoListedForReads(listed func(string) bool, repo string) (bool, bool) {
	if _, isRef := p.referenceRepoFor("/repos/" + repo); isRef {
		return true, true
	}
	if listed == nil {
		for allowed := range p.allowedRepos {
			if strings.EqualFold(allowed, repo) {
				return true, true
			}
		}
		return false, true
	}
	v, ok := p.callPolicyPredicate("read_surface.block_unlisted_repos", func() bool { return listed(repo) })
	return v, ok
}

// unlistedRepoLane reports whether agent's lane is under
// read_surface.block_unlisted_repos. ok is false when the predicate panicked
// or timed out.
func (p *GitHubProxy) unlistedRepoLane(agent string) (listed, ok bool) {
	p.unlistedRepoMu.RLock()
	blocked := p.unlistedRepoBlocked
	p.unlistedRepoMu.RUnlock()
	if blocked == nil || agent == "" || agent == internalCallerName {
		return false, true
	}
	return p.callPolicyPredicate("read_surface.block_unlisted_repos", func() bool { return blocked(agent) })
}

// unlistedRepoReadRefusal reports whether agent's lane may not make a read
// that names repos (readable false: the request could not be read). The
// lane predicate is asked first; a lane not listed is never refused, also
// for an unreadable request. A predicate that panics or times out refuses,
// like every other gate (policy_callback_guard.go).
func (p *GitHubProxy) unlistedRepoReadRefusal(agent string, repos []string, readable bool) (string, bool) {
	if readable && len(repos) == 0 {
		return "", false
	}
	refused, ok := p.unlistedRepoLane(agent)
	if !ok {
		return unlistedRepoUnknownReason, true
	}
	if !refused {
		return "", false
	}
	if !readable {
		return unlistedRepoUnknownReason, true
	}
	p.unlistedRepoMu.RLock()
	listed := p.unlistedRepoListed
	p.unlistedRepoMu.RUnlock()
	sorted := append([]string(nil), repos...)
	sort.Strings(sorted)
	for _, repo := range sorted {
		isListed, ok := p.repoListedForReads(listed, repo)
		if !ok {
			return unlistedRepoUnknownReason, true
		}
		if !isListed {
			return unlistedRepoReason(repo), true
		}
	}
	return "", false
}

// restUnlistedRepoReadRefusal is unlistedRepoReadRefusal for a REST or git
// request.
func (p *GitHubProxy) restUnlistedRepoReadRefusal(agent string, req *http.Request) (string, bool) {
	if agent == "" || agent == internalCallerName {
		return "", false
	}
	repos, readable := restReadRepos(req.Method, repoScopePath(req), req.URL.RawQuery)
	return p.unlistedRepoReadRefusal(agent, repos, readable)
}

// graphQLUnlistedRepoReadRefusal is unlistedRepoReadRefusal for a GraphQL
// body, and also refuses a search that could read from repositories the
// document does not name. The document is parsed only when the policy is
// installed.
func (p *GitHubProxy) graphQLUnlistedRepoReadRefusal(agent string, body []byte) (string, bool) {
	if agent == "" || agent == internalCallerName {
		return "", false
	}
	p.unlistedRepoMu.RLock()
	installed := p.unlistedRepoBlocked != nil
	p.unlistedRepoMu.RUnlock()
	if !installed {
		return "", false
	}
	repos, openField, readable := graphQLReadRepos(body)
	if reason, refused := p.unlistedRepoReadRefusal(agent, repos, readable); refused {
		return reason, true
	}
	if openField == "" {
		return "", false
	}
	lane, ok := p.unlistedRepoLane(agent)
	if !ok {
		return unlistedRepoUnknownReason, true
	}
	if !lane {
		return "", false
	}
	return openSearchReason(openField), true
}

// requestUnlistedRepoReadRefusal is the gate for a request whose GraphQL body
// no other gate has read: every request in relayLanePushGuarded, which on a
// GitHub Enterprise host carries the API too, and in the full chain every
// request but a POST to /graphql, whose branch does not match a GitHub
// Enterprise host's /api/graphql. The body of a GraphQL request is buffered
// and restored for a listed lane only; one over graphQLBodyLimit is refused.
func (p *GitHubProxy) requestUnlistedRepoReadRefusal(agent string, req *http.Request) (string, bool) {
	if req.Method != http.MethodPost || req.Body == nil || !unlistedGraphQLPath.MatchString(repoScopePath(req)) {
		return p.restUnlistedRepoReadRefusal(agent, req)
	}
	lane, ok := p.unlistedRepoLane(agent)
	if !ok {
		return unlistedRepoUnknownReason, true
	}
	if !lane {
		return "", false
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, graphQLBodyLimit+1))
	if err != nil || len(body) > graphQLBodyLimit {
		return unlistedRepoUnknownReason, true
	}
	if reason := graphQLBodyAmbiguity(req, body); reason != "" {
		return reason, true
	}
	_ = req.Body.Close()
	req.Body = io.NopCloser(bytes.NewReader(body))
	return p.graphQLUnlistedRepoReadRefusal(agent, body)
}

// SetUnlistedRepoReadPolicy installs read_surface.block_unlisted_repos
// (#27484): blocked reports whether a lane is listed, listed whether a
// repository ("owner/repo") is in project.repos or project.reference_repos.
// The hive passes config's UnlistedRepoReadsBlocked and RepoListedForReads,
// so a config change holds on the next request. A nil blocked (the default)
// refuses nothing.
func (p *GitHubProxy) SetUnlistedRepoReadPolicy(blocked func(agent string) bool, listed func(repo string) bool) {
	p.unlistedRepoMu.Lock()
	p.unlistedRepoBlocked = blocked
	p.unlistedRepoListed = listed
	p.unlistedRepoMu.Unlock()
}
