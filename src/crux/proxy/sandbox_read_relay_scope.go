package proxy

import (
	"bufio"
	"bytes"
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
// /repos/OWNER/REPO and /repositories/ID on the API, OWNER/REPO on github.com,
// codeload and raw hosts, and repository(owner:, name:) in GraphQL. Requests
// that cannot be tied to one repository (search, org listings, GraphQL roots
// other than repository) are refused for scoped kicks.
const (
	sandboxReadVisibilityTTL     = 10 * time.Minute
	sandboxReadVisibilityMissTTL = time.Minute
	sandboxReadVisibilityMax     = 4096
	sandboxReadVisibilityBody    = 64 << 10
	sandboxReadVisibilityTimeout = 15 * time.Second
	sandboxReadGraphQLRepoField  = "repository"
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
			return sandboxReadGraphQLRepoRefs(req)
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

// sandboxReadGraphQLRepoRefs reads the request body (restoring it) and returns
// the repositories its root repository(owner:, name:) fields name. Any other
// root field except rateLimit is refused, as is any spread at the root.
func sandboxReadGraphQLRepoRefs(req *http.Request) ([]sandboxReadRepoRef, error) {
	body, err := io.ReadAll(io.LimitReader(req.Body, sandboxReadGraphQLMaxBytes+1))
	if err != nil {
		return nil, err
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	var doc struct {
		Query     string                     `json:"query"`
		Variables map[string]json.RawMessage `json:"variables"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, errSandboxReadScopeUnresolved
	}
	toks, ok := graphQLTokens(doc.Query)
	if !ok {
		return nil, errSandboxReadScopeUnresolved
	}
	pairs, ok := graphQLRootRepositoryArgs(toks)
	if !ok {
		return nil, errSandboxReadScopeUnresolved
	}
	resolve := func(t graphQLToken) (string, bool) {
		if t.kind == gqlString {
			return t.text, true
		}
		if t.kind == gqlVar {
			var s string
			if raw, found := doc.Variables[t.text]; found && json.Unmarshal(raw, &s) == nil {
				return s, true
			}
		}
		return "", false
	}
	var refs []sandboxReadRepoRef
	for _, p := range pairs {
		owner, ok1 := resolve(p.owner)
		name, ok2 := resolve(p.name)
		if !ok1 || !ok2 {
			return nil, errSandboxReadScopeUnresolved
		}
		ref, ok := sandboxReadOwnerNameRef(owner, name)
		if !ok {
			return nil, errSandboxReadScopeUnresolved
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

type graphQLTokenKind int

const (
	gqlName graphQLTokenKind = iota
	gqlString
	gqlVar
	gqlPunct
)

type graphQLToken struct {
	kind graphQLTokenKind
	text string
}

// graphQLTokens splits a document into names, plain strings, $variables and
// single punctuation tokens. Block strings and anything unrecognized fail.
func graphQLTokens(doc string) ([]graphQLToken, bool) {
	var toks []graphQLToken
	for i := 0; i < len(doc); {
		c := doc[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ',':
			i++
		case c == '#':
			for i < len(doc) && doc[i] != '\n' && doc[i] != '\r' {
				i++
			}
		case c == '"':
			if strings.HasPrefix(doc[i:], `"""`) {
				return nil, false
			}
			end, ok := graphQLSkipString(doc, i)
			if !ok {
				return nil, false
			}
			var s string
			if json.Unmarshal([]byte(doc[i:end]), &s) != nil {
				return nil, false
			}
			toks = append(toks, graphQLToken{gqlString, s})
			i = end
		case c == '$':
			j := i + 1
			for j < len(doc) && graphQLNameChar(doc[j]) {
				j++
			}
			toks = append(toks, graphQLToken{gqlVar, doc[i+1 : j]})
			i = j
		case graphQLNameStart(c):
			j := i
			for j < len(doc) && graphQLNameChar(doc[j]) {
				j++
			}
			toks = append(toks, graphQLToken{gqlName, doc[i:j]})
			i = j
		case c == '.' && strings.HasPrefix(doc[i:], "..."):
			toks = append(toks, graphQLToken{gqlPunct, "..."})
			i += 3
		default:
			toks = append(toks, graphQLToken{gqlPunct, string(c)})
			i++
		}
	}
	return toks, true
}

type graphQLRepoArgs struct{ owner, name graphQLToken }

// graphQLRootRepositoryArgs walks the one operation's root selection set. It
// accepts only repository(owner:, name:) and rateLimit fields and returns the
// owner/name argument tokens of each repository field.
func graphQLRootRepositoryArgs(toks []graphQLToken) ([]graphQLRepoArgs, bool) {
	i := 0
	skipBalanced := func(open, closer string) bool {
		depth := 0
		for ; i < len(toks); i++ {
			if toks[i].kind != gqlPunct {
				continue
			}
			switch toks[i].text {
			case open:
				depth++
			case closer:
				depth--
				if depth == 0 {
					i++
					return true
				}
			}
		}
		return false
	}
	var out []graphQLRepoArgs
	sawOp := false
	for i < len(toks) {
		t := toks[i]
		switch {
		case t.kind == gqlName && t.text == "fragment":
			for i < len(toks) && !(toks[i].kind == gqlPunct && toks[i].text == "{") {
				i++
			}
			if !skipBalanced("{", "}") {
				return nil, false
			}
		case t.kind == gqlName && t.text == "query" || t.kind == gqlPunct && t.text == "{":
			if sawOp {
				return nil, false
			}
			sawOp = true
			for i < len(toks) && !(toks[i].kind == gqlPunct && toks[i].text == "{") {
				if toks[i].kind == gqlPunct && toks[i].text == "(" {
					if !skipBalanced("(", ")") {
						return nil, false
					}
					continue
				}
				i++
			}
			i++ // root "{"
			for i < len(toks) && !(toks[i].kind == gqlPunct && toks[i].text == "}") {
				if toks[i].kind != gqlName {
					return nil, false // "...", "@" or stray punctuation at the root
				}
				field := toks[i].text
				i++
				if i < len(toks) && toks[i].kind == gqlPunct && toks[i].text == ":" {
					i++
					if i >= len(toks) || toks[i].kind != gqlName {
						return nil, false
					}
					field = toks[i].text
					i++
				}
				var args graphQLRepoArgs
				var haveOwner, haveName bool
				if i < len(toks) && toks[i].kind == gqlPunct && toks[i].text == "(" {
					start := i
					if !skipBalanced("(", ")") {
						return nil, false
					}
					for j := start + 1; j+2 < i; j++ {
						if toks[j].kind == gqlName && toks[j+1].kind == gqlPunct && toks[j+1].text == ":" {
							switch toks[j].text {
							case "owner":
								args.owner, haveOwner = toks[j+2], true
							case "name":
								args.name, haveName = toks[j+2], true
							}
						}
					}
				}
				switch field {
				case sandboxReadGraphQLRepoField:
					if !haveOwner || !haveName {
						return nil, false
					}
					out = append(out, args)
				case "rateLimit", "__typename":
				default:
					return nil, false
				}
				if i < len(toks) && toks[i].kind == gqlPunct && toks[i].text == "@" {
					return nil, false
				}
				if i < len(toks) && toks[i].kind == gqlPunct && toks[i].text == "{" {
					if !skipBalanced("{", "}") {
						return nil, false
					}
				}
			}
			if i >= len(toks) {
				return nil, false
			}
			i++ // root "}"
		default:
			i++
		}
	}
	return out, sawOp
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
const sandboxReadSearchHint = "the sandbox read relay serves a scoped Job only requests that name one repository, so search, org listings and cross-repo GraphQL are refused because they could return private repositories outside this Job's scope; use `gh issue list -R OWNER/REPO`, `gh pr list -R OWNER/REPO`, `gh pr view N -R OWNER/REPO` or `gh api repos/OWNER/REPO/...` on a known repository, or grep the checkout"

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
