package proxy

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// Per-lane refusal of issue enumeration (hivecommons/hive#26696).
//
// The policy files tell an agent to work only the items its kick lists. The gh
// wrapper refuses `gh issue list`, but it matches a command, so `gh api
// repos/o/r/issues` and curl did the same listing unchecked. For a lane the
// operator has listed under read_surface.block_issue_listing the proxy refuses
// the REQUEST instead, whichever client sent it.
//
// Refused: the REST issue collections, an issue search that names nothing to
// search for, and a GraphQL query selecting an `issues` connection or `search`.
//
// Deliberately still allowed:
//   - one issue by number, and its comments, events and timeline;
//   - closed items (state=closed, is:closed): history, not a work queue;
//   - pull request listings: hive-baseline-check.sh, which kicks mandate, reads
//     GET /repos/{o}/{r}/pulls?state=open;
//   - REST issue search with search terms: the duplicate lookup several
//     policies require before filing.

var (
	issueCollectionPath = regexp.MustCompile(`(?i)^(?:/api/v3)?/(?:issues|user/issues|orgs/[^/]+/issues|repos/[^/]+/[^/]+/issues|repositories/[0-9]+/issues)/?$`)
	issueSearchPath     = regexp.MustCompile(`(?i)^(?:/api/v3)?/search/issues/?$`)
	searchQualifier     = regexp.MustCompile(`^[A-Za-z][A-Za-z-]*:`)
	searchWordChar      = regexp.MustCompile(`[\p{L}\p{N}]`)
)

// issueListingReason is the agent-facing directive for a refused listing.
const issueListingReason = "issue listing is refused for this lane (read_surface.block_issue_listing): the kick message is the work list. Do NOT retry through another client. Reads that still work: `gh issue view <n>`, closed issues with `gh api \"repos/<owner/repo>/issues?state=closed\"`, and `gh search issues --repo <owner/repo> \"<key terms>\"` to check for a duplicate."

// issueListingUnknownReason answers a listing when the predicate failed. It
// does not claim an operator setting the proxy could not read.
const issueListingUnknownReason = "the proxy could not evaluate read_surface.block_issue_listing for this request, so the issue listing is refused: policy checks fail closed. Retry shortly; if it keeps happening, report it to the operator as a hive fault."

// restListsOpenIssues reports whether a REST request enumerates open issues.
// path is the canonical gate path (repoScopePath).
func restListsOpenIssues(method, path, rawQuery string) bool {
	if method != http.MethodGet {
		return false
	}
	collection := issueCollectionPath.MatchString(path)
	if !collection && !issueSearchPath.MatchString(path) {
		return false
	}
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		// The forge may read a query this parser rejects.
		return true
	}
	if collection {
		return !allValues(values["state"], func(v string) bool { return strings.EqualFold(v, "closed") })
	}
	return !allValues(values["q"], searchIsLookup)
}

// allValues reports whether vals is non-empty and every value satisfies ok. A
// repeated parameter must pass each time: the forge picks one of them.
func allValues(vals []string, ok func(string) bool) bool {
	for _, v := range vals {
		if !ok(v) {
			return false
		}
	}
	return len(vals) > 0
}

// searchIsLookup reports whether an issue-search query looks something up
// rather than enumerating open issues: it carries at least one search term, or
// it is confined to pull requests or closed items. A query with an unbalanced
// double quote is no lookup (fail closed): the forge may split it differently,
// so what looks like a term here could be qualifiers there.
func searchIsLookup(q string) bool {
	if strings.Count(q, `"`)%2 != 0 {
		return false
	}
	var term, pr, issue, closed, open, boolean bool
	for _, tok := range splitSearchQuery(q) {
		switch {
		case tok == "OR" || tok == "NOT":
			boolean = true
			continue
		case tok == "AND" || strings.HasPrefix(tok, "-"):
			continue // an operator or an exclusion names nothing
		case !searchQualifier.MatchString(tok):
			term = term || searchWordChar.MatchString(tok)
			continue
		}
		switch strings.ToLower(strings.ReplaceAll(tok, `"`, "")) {
		case "is:pr", "type:pr", "is:pull-request", "type:pull-request":
			pr = true
		case "is:issue", "type:issue":
			issue = true
		case "is:closed", "state:closed", "is:merged":
			closed = true
		case "is:open", "state:open":
			open = true
		}
	}
	if term {
		return true
	}
	// With OR or NOT a qualifier no longer confines the whole result.
	return !boolean && ((pr && !issue) || (closed && !open))
}

// splitSearchQuery splits a search query on spaces and parentheses outside
// double quotes, keeping the quotes.
func splitSearchQuery(q string) []string {
	var toks []string
	start, quoted := 0, false
	for i, r := range q {
		if r == '"' {
			quoted = !quoted
		}
		if quoted || !strings.ContainsRune(" \t\r\n()", r) {
			continue
		}
		if i > start {
			toks = append(toks, q[start:i])
		}
		start = i + 1 // every separator is one byte
	}
	if start < len(q) {
		toks = append(toks, q[start:])
	}
	return toks
}

// graphQLListsIssues reports whether a GraphQL body selects an `issues`
// connection or `search`. It does not read arguments: they can arrive through
// variables, and REST covers the allowed lookups. A body or document that
// cannot be read is reported as a listing (fail closed).
func graphQLListsIssues(body []byte) bool {
	var req graphQLRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return true
	}
	listing := false
	readable := scanGraphQLTokensAt(req.Query, func(name string, depth, off int) bool {
		if depth == 0 || (name != "issues" && name != "search") {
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

// issueListingRefusal reports whether agent's lane may not enumerate issues.
// Callers ask it only for a request already classified as a listing, so no
// other read depends on the predicate. A predicate that panics or times out
// refuses, like every other gate (policy_callback_guard.go).
func (p *GitHubProxy) issueListingRefusal(agent string) (string, bool) {
	p.issueListingMu.RLock()
	blocked := p.issueListingBlocked
	p.issueListingMu.RUnlock()
	if blocked == nil || agent == "" || agent == internalCallerName {
		return "", false
	}
	refused, ok := p.callPolicyPredicate("read_surface.block_issue_listing", func() bool { return blocked(agent) })
	if !ok {
		return issueListingUnknownReason, true
	}
	if !refused {
		return "", false
	}
	return issueListingReason, true
}

// SetIssueListingBlockedFunc installs the per-lane
// read_surface.block_issue_listing predicate. The hive passes config's
// IssueListingBlocked, so a lane listed in config is held on the next request.
// Nil (the default) refuses nothing.
func (p *GitHubProxy) SetIssueListingBlockedFunc(fn func(agent string) bool) {
	p.issueListingMu.Lock()
	p.issueListingBlocked = fn
	p.issueListingMu.Unlock()
}
