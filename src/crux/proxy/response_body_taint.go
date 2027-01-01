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
// check-run annotation reads (#28973), and the single-review read (#29307).
// Sub-routes that carry no body text (for example labels or reactions) stay
// out of the class.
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
	// The read routes whose bodies carry attacker-authored text. Writes are
	// gated separately (enforceIssueShapeFor); this class is the read side.
	issueReadRESTPathRE       = regexp.MustCompile(`^/repos/[^/]+/[^/]+/issues/\d+$`)
	issueCommentsReadRESTPath = regexp.MustCompile(`^/repos/[^/]+/[^/]+/issues/\d+/comments$`)
	issueCommentReadRESTPath  = regexp.MustCompile(`^/repos/[^/]+/[^/]+/issues/comments/\d+$`)
	pullReadRESTPathRE        = regexp.MustCompile(`^/repos/[^/]+/[^/]+/pulls/\d+$`)
	pullCommentsReadRESTPath  = regexp.MustCompile(`^/repos/[^/]+/[^/]+/pulls/\d+/comments$`)
	pullReviewsReadRESTPath   = regexp.MustCompile(`^/repos/[^/]+/[^/]+/pulls/\d+/reviews$`)
	pullReviewReadRESTPath    = regexp.MustCompile(`^/repos/[^/]+/[^/]+/pulls/\d+/reviews/\d+$`)
	pullReviewCommentPathRE   = regexp.MustCompile(`^/repos/[^/]+/[^/]+/pulls/\d+/reviews/\d+/comments$`)
	// Pull-request patch text, commit messages and check-run output: authored
	// by an outside contributor or a CI job they control (#28973).
	pullFilesReadRESTPath           = regexp.MustCompile(`^/repos/[^/]+/[^/]+/pulls/\d+/files$`)
	pullCommitsReadRESTPath         = regexp.MustCompile(`^/repos/[^/]+/[^/]+/pulls/\d+/commits$`)
	commitListReadRESTPath          = regexp.MustCompile(`^/repos/[^/]+/[^/]+/commits$`)
	commitReadRESTPath              = regexp.MustCompile(`^/repos/[^/]+/[^/]+/commits/[^/]+$`)
	commitCheckRunsReadRESTPath     = regexp.MustCompile(`^/repos/[^/]+/[^/]+/commits/[^/]+/check-runs$`)
	checkRunReadRESTPath            = regexp.MustCompile(`^/repos/[^/]+/[^/]+/check-runs/\d+$`)
	checkRunAnnotationsReadRESTPath = regexp.MustCompile(`^/repos/[^/]+/[^/]+/check-runs/\d+/annotations$`)
)

// isUntrustedBodyRESTRead reports whether a (method, path) is a GET of a
// route whose JSON body carries third-party authored text an agent will
// read: issue, pull, comment, PR-file, commit or check-run text. It is
// deliberately precise: sub-routes that carry no body text (for example
// labels or reactions) are not observed.
func isUntrustedBodyRESTRead(method, path string) bool {
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	if method != "GET" {
		return false
	}
	return issueReadRESTPathRE.MatchString(path) ||
		issueCommentsReadRESTPath.MatchString(path) ||
		issueCommentReadRESTPath.MatchString(path) ||
		pullReadRESTPathRE.MatchString(path) ||
		pullCommentsReadRESTPath.MatchString(path) ||
		pullReviewsReadRESTPath.MatchString(path) ||
		pullReviewReadRESTPath.MatchString(path) ||
		pullReviewCommentPathRE.MatchString(path) ||
		pullFilesReadRESTPath.MatchString(path) ||
		pullCommitsReadRESTPath.MatchString(path) ||
		commitListReadRESTPath.MatchString(path) ||
		commitReadRESTPath.MatchString(path) ||
		commitCheckRunsReadRESTPath.MatchString(path) ||
		checkRunReadRESTPath.MatchString(path) ||
		checkRunAnnotationsReadRESTPath.MatchString(path)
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
