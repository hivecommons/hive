package proxy

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Per-Job repository scope for the sandbox read relay (#24623).
//
// Every Job reads GitHub with one read token that covers all of the hive's
// project repositories, so without a scope any enrolled Job could read any
// private project repo. A scoped kick may read a repository only when it is in
// the kick's own scope (the repo the kick works on) or the repository is
// public. Everything else is refused before it reaches GitHub, and the check
// runs before the response cache is consulted, so a cached private response is
// never served to a Job without access.
//
// Scope is by repository, derived from what the request names:
// /repos/OWNER/REPO and /repositories/ID on the API and OWNER/REPO on
// github.com, codeload and raw hosts. Requests that cannot be tied to one
// repository (search, org listings) are refused for scoped kicks, and so is
// GraphQL outright (#356, option A): a selection under an in-scope or public
// repository can walk to any other repository the shared read token sees, and
// the relay cannot prove a document does not. Scoped Jobs read GitHub over
// REST.
const (
	sandboxReadVisibilityTTL     = 10 * time.Minute
	sandboxReadVisibilityMissTTL = time.Minute
	sandboxReadVisibilityMax     = 4096
	sandboxReadVisibilityBody    = 64 << 10
	sandboxReadVisibilityTimeout = 15 * time.Second
)

// sandboxReadRepoFree are API paths that name no repository and expose no
// repository data.
var sandboxReadRepoFree = map[string]bool{
	"rate_limit": true, "meta": true, "zen": true, "octocat": true, "versions": true, "emojis": true,
}

var errSandboxReadScopeUnresolved = errors.New("the request cannot be tied to one repository")
var errSandboxReadCredentialUnavailable = errors.New(sandboxReadCredentialUnavailable)

// sandboxReadRepoRef names one repository, by owner/name or by numeric id.
type sandboxReadRepoRef struct {
	owner, name, id string
}

func (r sandboxReadRepoRef) fullName() string { return strings.ToLower(r.owner + "/" + r.name) }

func (r sandboxReadRepoRef) apiPath() string {
	if r.id != "" {
		return "/repositories/" + r.id
	}
	return "/repos/" + r.owner + "/" + r.name
}

func (r sandboxReadRepoRef) String() string {
	if r.id != "" {
		return "repository " + r.id
	}
	return r.owner + "/" + r.name
}

func sandboxReadNameOK(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > 100 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

func sandboxReadOwnerNameRef(owner, name string) (sandboxReadRepoRef, bool) {
	name = strings.TrimSuffix(name, ".git")
	if !sandboxReadNameOK(owner) || !sandboxReadNameOK(name) {
		return sandboxReadRepoRef{}, false
	}
	return sandboxReadRepoRef{owner: owner, name: name}, true
}

// sandboxReadScopeRefs returns the repositories a credentialed request names.
// An empty result with a nil error means the request names none and is
// allowed (a repo-free API path); an error means it must be refused.
func sandboxReadScopeRefs(host string, req *http.Request) ([]sandboxReadRepoRef, error) {
	segs := strings.Split(strings.Trim(req.URL.EscapedPath(), "/"), "/")
	switch host {
	case sandboxReadAPIHost:
		if sandboxReadIsGraphQL(host, req) {
			// GraphQL is refused outright for scoped kicks (#356, option A):
			// scopeDecision answers it before this runs, and a document never
			// names the request's repositories here.
			return nil, errSandboxReadScopeUnresolved
		}
		switch {
		case segs[0] == "repos" && len(segs) >= 3:
			if ref, ok := sandboxReadOwnerNameRef(segs[1], segs[2]); ok {
				return []sandboxReadRepoRef{ref}, nil
			}
		case segs[0] == "repositories" && len(segs) >= 2 && sandboxReadNameOK(segs[1]) && strings.Trim(segs[1], "0123456789") == "":
			return []sandboxReadRepoRef{{id: segs[1]}}, nil
		case len(segs) == 1 && sandboxReadRepoFree[segs[0]]:
			return nil, nil
		}
	default:
		// github.com (git smart-HTTP), codeload and raw: /OWNER/REPO/...
		if len(segs) >= 2 {
			if ref, ok := sandboxReadOwnerNameRef(segs[0], segs[1]); ok {
				return []sandboxReadRepoRef{ref}, nil
			}
		}
	}
	return nil, errSandboxReadScopeUnresolved
}

// sandboxReadVisibility remembers whether a repository is public.
type sandboxReadVisibility struct {
	mu    sync.Mutex
	items map[string]sandboxReadVisibilityEntry
}

type sandboxReadVisibilityEntry struct {
	public   bool
	fullName string
	at       time.Time
}

func (v *sandboxReadVisibility) get(key string, now time.Time) (sandboxReadVisibilityEntry, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	e, ok := v.items[key]
	if !ok {
		return e, false
	}
	ttl := sandboxReadVisibilityMissTTL
	if e.public {
		ttl = sandboxReadVisibilityTTL
	}
	if now.Sub(e.at) >= ttl {
		delete(v.items, key)
		return e, false
	}
	return e, true
}

func (v *sandboxReadVisibility) put(key string, e sandboxReadVisibilityEntry) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.items == nil || len(v.items) >= sandboxReadVisibilityMax {
		v.items = map[string]sandboxReadVisibilityEntry{}
	}
	v.items[key] = e
}

// repoAllowed reports whether a scoped kick may read ref: it is in the kick's
// scope or it is public. public is true only when the repository is known to
// be public, so the caller can tell content that must be revalidated with
// GitHub from content anyone may read. A lookup that cannot be answered is an
// error, never an allow.
func (r *SandboxReadRelay) repoAllowed(kick *sandboxReadKick, ref sandboxReadRepoRef) (allowed, public bool, err error) {
	key := ref.apiPath()
	if ref.id == "" && kick.scope[ref.fullName()] {
		e, ok := r.visibility.get(key, r.now())
		return true, ok && e.public, nil
	}
	e, ok := r.visibility.get(key, r.now())
	if !ok {
		if e, err = r.lookupVisibility(ref); err != nil {
			return false, false, err
		}
		r.visibility.put(key, e)
	}
	return e.public || kick.scope[e.fullName], e.public, nil
}

// lookupVisibility asks GitHub, with the read token, whether ref is public.
// 404 means not public and not readable, so the kick is refused; a rate limit,
// a bad token or any other failure is an error, never a cached "private".
func (r *SandboxReadRelay) lookupVisibility(ref sandboxReadRepoRef) (sandboxReadVisibilityEntry, error) {
	e := sandboxReadVisibilityEntry{at: r.now()}
	tok := r.readToken()
	if tok == "" && r.opts.Token != nil {
		return e, errSandboxReadCredentialUnavailable
	}
	conn, err := r.dialUpstream(sandboxReadAPIHost)
	if err != nil {
		return e, fmt.Errorf("visibility lookup: %w", err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(sandboxReadVisibilityTimeout))
	req, err := http.NewRequest(http.MethodGet, "https://"+sandboxReadAPIHost+ref.apiPath(), nil)
	if err != nil {
		return e, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "hive-sandbox-read-relay")
	req.Header.Set("Connection", "close")
	if tok != "" {
		req.Header.Set("Authorization", "token "+tok)
	}
	if err := req.Write(conn); err != nil {
		return e, fmt.Errorf("visibility lookup: %w", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		return e, fmt.Errorf("visibility lookup: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnavailableForLegalReasons:
		return e, nil
	case resp.StatusCode != http.StatusOK:
		return e, fmt.Errorf("visibility lookup: status %d", resp.StatusCode)
	}
	var meta struct {
		Private  *bool  `json:"private"`
		FullName string `json:"full_name"`
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, sandboxReadVisibilityBody))
	if err != nil || json.Unmarshal(body, &meta) != nil || meta.Private == nil {
		return e, errors.New("visibility lookup: unreadable answer")
	}
	e.public = !*meta.Private
	e.fullName = strings.ToLower(meta.FullName)
	return e, nil
}

// sandboxReadSearchHint is the refusal text for requests that name no single
// repository. Search results are not limited to the Job's repository: GitHub
// ranks across every repository the shared read token can see, private
// project repositories included, so search stays refused and the agent is
// pointed at reads on a known repository.
const sandboxReadSearchHint = "the sandbox read relay serves a scoped Job only requests that name one repository, so search and org listings are refused because they could return private repositories outside this Job's scope; use `gh api repos/OWNER/REPO/issues`, `gh api repos/OWNER/REPO/pulls` or `gh api repos/OWNER/REPO/...` on a known repository, or grep the checkout"

// sandboxReadGraphQLRefusal is the refusal text for GraphQL from a scoped Job
// (#356, option A). A selection under an in-scope or public repository can
// walk to any other repository the shared read token can see, and the relay
// cannot prove a document does not, so scoped Jobs read GitHub over REST.
const sandboxReadGraphQLRefusal = "the sandbox read relay refuses GraphQL for a scoped Job because a selection can reach private repositories outside this Job's scope; use REST reads such as `gh api repos/OWNER/REPO/pulls`, `gh api repos/OWNER/REPO/issues` or `gh api repos/OWNER/REPO/...` on a known repository"

// scopeDecision applies a scoped kick's repository scope to an allowed,
// credentialed request. It returns a refusal reason, or retry=true when the
// answer could not be determined and the Job should try again. revalidate is
// true when any named repository is not known to be public: a cached copy of
// it must be checked with GitHub before it is served, so a revoked grant
// cannot outlive the cache's freshness window.
func (r *SandboxReadRelay) scopeDecision(kick *sandboxReadKick, host string, req *http.Request) (reason string, retry, revalidate bool) {
	if !kick.scoped {
		return "", false, false
	}
	if sandboxReadIsGraphQL(host, req) {
		// Refused outright (#356, option A): only the root fields of a
		// document could be tied to repositories, and a nested selection can
		// still walk to any repository the shared read token sees.
		return sandboxReadGraphQLRefusal, false, false
	}
	refs, err := sandboxReadScopeRefs(host, req)
	if err != nil {
		return sandboxReadSearchHint, false, false
	}
	for _, ref := range refs {
		ok, public, lerr := r.repoAllowed(kick, ref)
		if errors.Is(lerr, errSandboxReadCredentialUnavailable) {
			return sandboxReadCredentialUnavailable, true, false
		}
		if lerr != nil {
			r.p.logger.Warn("sandbox read relay: cannot determine repository visibility", "agent", kick.agent, "error", lerr)
			return "could not determine whether " + ref.String() + " is readable; retry shortly", true, false
		}
		if !ok {
			return ref.String() + " is outside this Job's repository scope and is not public", false, false
		}
		revalidate = revalidate || !public
	}
	return "", false, revalidate
}
