package proxy

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// Per-lane refusal of open pull request enumeration (hivecommons/hive#27104).
//
// block_issue_listing (#26696) left pull request listings open precisely
// because hive-baseline-check.sh, which kicks mandate before a failed check
// is retried, reads GET /repos/{o}/{r}/pulls?state=open. Trajectory review
// kept pausing lanes that listed open PRs to find work, so this gate closes
// that read the same way, for a lane the operator lists under
// read_surface.block_pr_listing.
//
// Refused: the REST pulls collections unless state=closed, an issue search
// that names nothing to search for and is not confined to issues or closed
// items, and a GraphQL query selecting a `pullRequests` connection or
// `search`.
//
// Deliberately still allowed:
//   - one pull request by number, and its comments, reviews and files;
//   - closed pull requests (state=closed, is:merged, is:closed): history,
//     not a work queue;
//   - a lookup by head ref (`?head=<user>:<branch>`): at most one result;
//   - the exact lookup hive-baseline-check.sh makes, so the mandatory
//     baseline triage keeps working: GET on a pulls collection whose whole
//     query is state=open and per_page=100. The proxy cannot tell the script
//     from an agent, so this is a shape, not a trust boundary: an agent can
//     send the same request. The gate holds a lane to its policy, not a
//     hostile adversary;
//   - REST search with search terms: the duplicate lookup several policies
//     require before filing.
//
// The search classification shares its token walk with the issue gate
// (issue_listing.go): a query confined to pull requests is an issue-gate
// lookup but a PR-gate listing, and a query confined to issues is the
// reverse.

var prCollectionPath = regexp.MustCompile(`(?i)^(?:/api/v3)?/(?:repos/[^/]+/[^/]+/pulls|repositories/[0-9]+/pulls)/?$`)

// prListingReason is the agent-facing directive for a refused listing.
const prListingReason = "open pull request listing is refused for this lane (read_surface.block_pr_listing): the kick message is the work list. Do NOT retry through another client. Reads that still work: `gh pr view <n>`, closed pull requests with `gh api \"repos/<owner/repo>/pulls?state=closed\"`, and `gh search prs --repo <owner/repo> \"<key terms>\"` to check for a duplicate."

// prListingUnknownReason answers a listing when the predicate failed. It
// does not claim an operator setting the proxy could not read.
const prListingUnknownReason = "the proxy could not evaluate read_surface.block_pr_listing for this request, so the pull request listing is refused: policy checks fail closed. Retry shortly; if it keeps happening, report it to the operator as a hive fault."

// The whole query string hive-baseline-check.sh sends for its sibling-PR
// lookup: state=open and per_page=100, and nothing else. Repeated parameters
// must all carry the helper's values, so a forgotten flag cannot widen the
// exemption.
const (
	baselineCheckPRState   = "open"
	baselineCheckPRPerPage = "100"
)

// restListsOpenPRs reports whether a REST request enumerates open pull
// requests. path is the canonical gate path (repoScopePath).
func restListsOpenPRs(method, path, rawQuery string) bool {
	if method != http.MethodGet {
		return false
	}
	collection := prCollectionPath.MatchString(path)
	if !collection && !issueSearchPath.MatchString(path) {
		return false
	}
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		// The forge may read a query this parser rejects.
		return true
	}
	if collection {
		return restPullsCollectionListsOpenPRs(values)
	}
	return !allValues(values["q"], prSearchIsLookup)
}

// restPullsCollectionListsOpenPRs reports whether a GET on a pulls
// collection enumerates open pull requests. The caller parsed the query.
func restPullsCollectionListsOpenPRs(values url.Values) bool {
	// A head-ref lookup returns at most the one pull request for that
	// branch, like a read by number. An empty value names no branch, so it
	// must not widen into the collection.
	if allValues(values["head"], func(v string) bool { return v != "" }) {
		return false
	}
	// hive-baseline-check.sh's sibling-PR lookup, exactly as the script
	// sends it (see the file comment).
	if len(values) == 2 &&
		allValues(values["state"], func(v string) bool { return strings.EqualFold(v, baselineCheckPRState) }) &&
		allValues(values["per_page"], func(v string) bool { return v == baselineCheckPRPerPage }) {
		return false
	}
	return !allValues(values["state"], func(v string) bool { return strings.EqualFold(v, "closed") })
}

// prSearchIsLookup reports whether an issue-search query looks something up
// rather than enumerating open pull requests: it carries at least one search
// term, or it is confined to issues or closed items. A query with an
// unbalanced double quote is no lookup (fail closed), for the same reason as
// searchIsLookup.
func prSearchIsLookup(q string) bool {
	s := parseSearchShape(q)
	if s.term {
		return true
	}
	// With OR or NOT a qualifier no longer confines the whole result.
	return !s.boolean && ((s.issue && !s.pr) || (s.closed && !s.open))
}

// searchShape is what a search query's tokens say about its result, shared
// by the issue and pull request listing gates.
type searchShape struct {
	term    bool // a bare word names something to search for
	pr      bool // confined to pull requests (is:pr, type:pr, ...)
	issue   bool // confined to issues (is:issue, type:issue)
	closed  bool // confined to closed items (is:closed, state:closed, is:merged)
	open    bool // confined to open items (is:open, state:open)
	boolean bool // an OR or NOT breaks every confinement above
}

// parseSearchShape walks a search query the way searchIsLookup did before
// the pull request gate needed the same walk (#27104): splitSearchQuery
// tokens, an unbalanced double quote making the shape unreadable (every
// field false, so both gates fail closed).
func parseSearchShape(q string) searchShape {
	if strings.Count(q, `"`)%2 != 0 {
		return searchShape{}
	}
	var s searchShape
	for _, tok := range splitSearchQuery(q) {
		switch {
		case tok == "OR" || tok == "NOT":
			s.boolean = true
			continue
		case tok == "AND" || strings.HasPrefix(tok, "-"):
			continue // an operator or an exclusion names nothing
		case !searchQualifier.MatchString(tok):
			s.term = s.term || searchWordChar.MatchString(tok)
			continue
		}
		switch strings.ToLower(strings.ReplaceAll(tok, `"`, "")) {
		case "is:pr", "type:pr", "is:pull-request", "type:pull-request":
			s.pr = true
		case "is:issue", "type:issue":
			s.issue = true
		case "is:closed", "state:closed", "is:merged":
			s.closed = true
		case "is:open", "state:open":
			s.open = true
		}
	}
	return s
}

// graphQLListsPRs reports whether a GraphQL body selects a `pullRequests`
// connection or `search`. It does not read arguments, for the same reason as
// graphQLListsIssues: they can arrive through variables, and REST covers the
// allowed lookups. A body or document that cannot be read is reported as a
// listing (fail closed).
func graphQLListsPRs(body []byte) bool {
	var req graphQLRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return true
	}
	listing := false
	readable := scanGraphQLTokensAt(req.Query, func(name string, depth, off int) bool {
		if depth == 0 || (name != "pullRequests" && name != "search") {
			return true
		}
		if off > 0 && req.Query[off-1] == '$' {
			return true // a variable
		}
		next := skipGraphQLSpace(req.Query, off+len(name))
		if next < len(req.Query) && req.Query[next] == ':' {
			return true // an alias or an argument name; the real field follows
		}
		listing = true
		return false
	})
	return listing || !readable
}

// prListingRefusal reports whether agent's lane may not enumerate open pull
// requests. Callers ask it only for a request already classified as a
// listing, so no other read depends on the predicate. A predicate that
// panics or times out refuses, like every other gate (policy_callback_guard.go).
func (p *GitHubProxy) prListingRefusal(agent string) (string, bool) {
	p.prListingMu.RLock()
	blocked := p.prListingBlocked
	p.prListingMu.RUnlock()
	if blocked == nil || agent == "" || agent == internalCallerName {
		return "", false
	}
	refused, ok := p.callPolicyPredicate("read_surface.block_pr_listing", func() bool { return blocked(agent) })
	if !ok {
		return prListingUnknownReason, true
	}
	if !refused {
		return "", false
	}
	return prListingReason, true
}

// SetPRListingBlockedFunc installs the per-lane
// read_surface.block_pr_listing predicate. The hive passes config's
// PRListingBlocked, so a lane listed in config is held on the next request.
// Nil (the default) refuses nothing.
func (p *GitHubProxy) SetPRListingBlockedFunc(fn func(agent string) bool) {
	p.prListingMu.Lock()
	p.prListingBlocked = fn
	p.prListingMu.Unlock()
}
