package proxy

import (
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
//   - REST paths under /repos/<owner>/<repo>, whichever client sends them;
//   - git smart HTTP (info/refs, git-upload-pack): git fetch and clone;
//   - a repo:<owner>/<repo> qualifier in GET /search/issues, /search/code or
//     /search/commits;
//   - a GraphQL `repository(owner:, name:)` field at any depth, and a
//     GraphQL `search(query:)` whose query carries such a qualifier.
//
// Deliberately still allowed:
//   - a search that names no repository (keyword search; the duplicate
//     lookup docs/policy-enforcement.md keeps);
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
	// gitSmartHTTPNoSuffix is a git smart HTTP path without the .git suffix,
	// which github.com accepts too (`git clone https://github.com/o/r`).
	gitSmartHTTPNoSuffix = regexp.MustCompile(`^/([^/]+)/([^/]+?)(?:\.git)?/(?:info/refs|git-upload-pack)$`)
)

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

// graphQLReadRepos returns the repositories a GraphQL document names: every
// `repository(owner:, name:)` field at any depth of the operation GitHub
// runs, and every repo: qualifier in a `search(query:)` argument. ok is false
// when the body cannot be read or a repository argument is not a literal
// the proxy can resolve (fail closed).
func graphQLReadRepos(body []byte) (repos []string, ok bool) {
	g := parseScopedGraphQL(body)
	if g == nil {
		return nil, false
	}
	ok = true
	var walk func(ast.SelectionSet, int)
	walk = func(set ast.SelectionSet, depth int) {
		if depth > 32 || !ok {
			return
		}
		for _, f := range g.fields(set, 0) {
			switch f.Name {
			case "repository":
				// Only Query.repository takes owner and name; a
				// `repository` sub-selection of an issue or pull request
				// carries no arguments and names the parent's repository,
				// which the query reached some other way.
				if len(f.Arguments) == 0 {
					break
				}
				args := g.args(f)
				owner, _ := args["owner"].(string)
				name, _ := args["name"].(string)
				if !validGraphQLRepo(owner + "/" + name) {
					ok = false
					return
				}
				repos = append(repos, owner+"/"+name)
			case "search":
				if q, isString := g.args(f)["query"].(string); isString {
					r, readable := searchRepoQualifiers(q)
					if !readable {
						ok = false
						return
					}
					repos = append(repos, r...)
				}
			}
			walk(f.SelectionSet, depth+1)
		}
	}
	walk(g.op.SelectionSet, 0)
	return repos, ok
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

// unlistedRepoReadRefusal reports whether agent's lane may not make a read
// that names repos (readable false: the request could not be read). The
// lane predicate is asked first; a lane not listed is never refused, also
// for an unreadable request. A predicate that panics or times out refuses,
// like every other gate (policy_callback_guard.go).
func (p *GitHubProxy) unlistedRepoReadRefusal(agent string, repos []string, readable bool) (string, bool) {
	if readable && len(repos) == 0 {
		return "", false
	}
	p.unlistedRepoMu.RLock()
	blocked, listed := p.unlistedRepoBlocked, p.unlistedRepoListed
	p.unlistedRepoMu.RUnlock()
	if blocked == nil || agent == "" || agent == internalCallerName {
		return "", false
	}
	refused, ok := p.callPolicyPredicate("read_surface.block_unlisted_repos", func() bool { return blocked(agent) })
	if !ok {
		return unlistedRepoUnknownReason, true
	}
	if !refused {
		return "", false
	}
	if !readable {
		return unlistedRepoUnknownReason, true
	}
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
// body. The document is parsed only for a listed lane.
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
	repos, readable := graphQLReadRepos(body)
	return p.unlistedRepoReadRefusal(agent, repos, readable)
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
