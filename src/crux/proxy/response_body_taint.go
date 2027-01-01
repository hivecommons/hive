package proxy

import (
	"io"
	"regexp"
	"strings"
	"sync"
)

// Response-body taint observation (GHSA-p6f6-3vf2-p93w follow-up, #24004).
//
// Issue, pull-request and comment bodies fetched through the proxy reached
// agents unscanned: only a sandbox reviewer's .hive/pr/N.json went through
// ioscan. Scanning every REST response inline and blocking on a finding would
// add latency to every GitHub call and would refuse legitimate code-heavy
// content, so the proxy instead hands the body of a narrow class of
// read responses to a host-supplied observer once the body has been relayed.
// The observer records a taint label on the consuming session; the existing
// observe-only taint policy then decides what the agent may do later
// (crux/sessiontaint). Nothing here can change, delay or block a response.
//
// The class is the GET routes whose JSON body carries third-party authored
// text: issue, pull and comment reads (#24004), plus pull-request file (patch
// text), pull-request commit, commit list and single-commit, and check-run and
// check-run annotation reads (#28973), single-review reads (#29307),
// combined-status and commit-status reads (#29482), and collection, search and
// release reads (#29347): issue, pull, release and repo-wide issue/pull/commit
// comment collections, commit comments (/commits/<sha>/comments), discussions
// and their comments, and issue, commit, code, repository and user search
// results (repository descriptions and user bios are third-party text too).
// Sub-routes that carry no body text (for example labels, reactions or release
// assets) stay out of the class.
//
// The same text also reaches agents over GraphQL: gh reads `issue view` and
// `pr view` through POST /graphql. A successful GraphQL query (not a mutation)
// is therefore in the class too (#29307); see isUntrustedBodyGraphQLRead.

// responseBodyTaintLimit bounds how much of a read body the observer is handed.
// It comfortably exceeds GitHub's 65536-character issue/comment maximum plus
// JSON overhead. A longer body is observed on its prefix only; the response
// itself is never truncated.
const responseBodyTaintLimit = 256 * 1024

// ResponseBodyTaint receives the relayed body of an untrusted read. agent is
// the identified caller, path the request path, contentEncoding the response's
// Content-Encoding header (the body bytes are relayed verbatim, so a compressed
// body must be decoded by the observer before scanning; an empty or "identity"
// value means plain text). It must not block and must not panic; any panics are
// absorbed by the wrapping body.
type ResponseBodyTaint func(agent, path, contentEncoding string, body []byte)

// SetResponseBodyTaint installs the host's response-body observer. Until it is
// called the proxy observes nothing and relays every body byte-for-byte as
// before. Wired once at boot, before Start(), so no lock is needed on the read
// path.
func (p *GitHubProxy) SetResponseBodyTaint(fn ResponseBodyTaint) {
	p.responseBodyTaint = fn
}

var (
	// Resource-family patterns for REST reads whose JSON body carries
	// third-party authored text. Writes are gated separately
	// (enforceIssueShapeFor); this class is the read side.
	repoPrefixRESTPathRE  = regexp.MustCompile(`^/(?:repos/[^/]+/[^/]+|repositories/\d+)/(.+)$`)
	crossRepoIssuesPathRE = regexp.MustCompile(`^/(?:issues|user/issues|orgs/[^/]+/issues)$`)
	searchUntrustedPathRE = regexp.MustCompile(`^/search/(?:issues|commits|code|repositories|users)$`)
)

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isPathRef(parts []string) bool {
	if len(parts) == 0 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
	}
	return true
}

// isUntrustedBodyRESTRead reports whether a (method, path) is a GET of a
// route whose JSON body carries third-party authored text an agent will
// read: issue, pull, comment, review, PR-file, commit, commit-comment,
// check-run, commit-status, release, discussion, collection or search (issues,
// commits, code, repositories, users) text. It classifies by resource shape
// rather than enumerating individual endpoints, while keeping sub-routes that
// carry no body text (for example labels, reactions or release assets)
// unobserved.
func isUntrustedBodyRESTRead(method, path string) bool {
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	if method != "GET" {
		return false
	}
	path = strings.TrimPrefix(path, "/api/v3")
	if len(path) > 1 {
		path = strings.TrimRight(path, "/")
	}
	if crossRepoIssuesPathRE.MatchString(path) || searchUntrustedPathRE.MatchString(path) {
		return true
	}
	m := repoPrefixRESTPathRE.FindStringSubmatch(path)
	if m == nil {
		return false
	}
	parts := strings.Split(m[1], "/")
	switch parts[0] {
	case "issues":
		switch len(parts) {
		case 1:
			return true
		case 2:
			return isDigits(parts[1]) || parts[1] == "comments"
		case 3:
			return (isDigits(parts[1]) && parts[2] == "comments") ||
				(parts[1] == "comments" && isDigits(parts[2]))
		}
	case "pulls":
		switch len(parts) {
		case 1:
			return true
		case 2:
			return isDigits(parts[1]) || parts[1] == "comments"
		case 3:
			if parts[1] == "comments" && isDigits(parts[2]) {
				return true
			}
			if isDigits(parts[1]) {
				switch parts[2] {
				case "comments", "reviews", "files", "commits":
					return true
				}
			}
		case 4:
			return isDigits(parts[1]) && parts[2] == "reviews" && isDigits(parts[3])
		case 5:
			return isDigits(parts[1]) && parts[2] == "reviews" && isDigits(parts[3]) && parts[4] == "comments"
		}
	case "commits":
		if len(parts) == 1 {
			return true
		}
		return isPathRef(parts[1:]) && parts[len(parts)-1] != "summary"
	case "statuses":
		return isPathRef(parts[1:]) && parts[len(parts)-1] != "summary"
	case "comments":
		switch len(parts) {
		case 1:
			return true
		case 2:
			return isDigits(parts[1])
		}
	case "check-runs":
		switch len(parts) {
		case 2:
			return isDigits(parts[1])
		case 3:
			return isDigits(parts[1]) && parts[2] == "annotations"
		}
	case "releases":
		switch len(parts) {
		case 1:
			return true
		case 2:
			return isDigits(parts[1]) || parts[1] == "latest"
		case 3:
			return parts[1] == "tags" && parts[2] != ""
		}
	case "discussions":
		switch len(parts) {
		case 1:
			return true
		case 2:
			return isDigits(parts[1])
		case 3:
			return isDigits(parts[1]) && parts[2] == "comments"
		}
	}
	return false
}

// isUntrustedBodyGraphQLRead reports whether a (method, path) is a GraphQL
// read whose response may carry third-party authored text: a POST to /graphql
// whose parsed document is not a mutation (#29307). The class is the transport,
// not a list of queries: any issue, pull, comment, review or commit text an
// agent reads over GraphQL arrives through this route. Mutation responses stay
// out of the class, as REST writes do; the write side is gated separately.
func isUntrustedBodyGraphQLRead(method, path string, mutation bool) bool {
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	return method == "POST" && IsGraphQLPath(path) && !mutation
}

// responseBodyTaintRead wraps rc so the first responseBodyTaintLimit bytes the
// relay reads are handed to observe exactly once, at EOF or Close, whichever
// comes first. Reads and errors pass through unchanged, so an unflagged
// response is byte-identical to an unwrapped one.
func responseBodyTaintRead(rc io.ReadCloser, agent, path, contentEncoding string, observe ResponseBodyTaint) io.ReadCloser {
	if rc == nil || observe == nil || agent == "" {
		return rc
	}
	return &taintTeeBody{
		ReadCloser:      rc,
		agent:           agent,
		path:            path,
		contentEncoding: contentEncoding,
		observe:         observe,
	}
}

// taintTeeBody is the observe-only ReadCloser above.
type taintTeeBody struct {
	io.ReadCloser
	agent           string
	path            string
	contentEncoding string
	observe         ResponseBodyTaint

	buf  []byte
	once sync.Once
}

func (t *taintTeeBody) Read(p []byte) (int, error) {
	n, err := t.ReadCloser.Read(p)
	if n > 0 && len(t.buf) < responseBodyTaintLimit {
		room := responseBodyTaintLimit - len(t.buf)
		if n < room {
			room = n
		}
		t.buf = append(t.buf, p[:room]...)
	}
	if err != nil {
		// io.EOF or a relay error: the consumer has seen everything it will
		// see, so the observation can run now.
		t.flush()
	}
	return n, err
}

func (t *taintTeeBody) Close() error {
	t.flush()
	return t.ReadCloser.Close()
}

// flush delivers the buffered prefix once. A panic in the host observer is
// absorbed so an observation can never break the relay.
func (t *taintTeeBody) flush() {
	t.once.Do(func() {
		if len(t.buf) == 0 {
			return
		}
		defer func() { _ = recover() }()
		t.observe(t.agent, t.path, t.contentEncoding, t.buf)
	})
}
