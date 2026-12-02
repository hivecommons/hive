package proxy

import (
	"bytes"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"sync"
)

// Attribution trailer on agent-written comments (hivecommons/hive#20980).
//
// A comment or review reply an agent posts with `gh pr comment`, `gh api` or
// the review-thread reply mutation reaches GitHub through this proxy, which is
// the one place that knows which agent is calling. The hive's own writers
// append the `-- hive: agent=… backend=… model=…` trailer themselves; the
// agent's did not, so a maintainer could not tell which bot wrote a
// review-feedback reply. The proxy stamps it at the seam instead of trusting
// each agent or wrapper to do it.
//
// The stamp itself (placement above the identity footer, replacing a trailer
// the agent wrote, no stacking, the dashboard toggle) is the stamper's job;
// this file only decides which requests carry a comment body and rewrites it.

// AgentCommentStamper returns body with agent's attribution trailer applied.
type AgentCommentStamper func(agent, body string) string

type agentCommentStamperHolder struct {
	mu sync.RWMutex
	fn AgentCommentStamper
}

// SetAgentCommentStamper installs the stamper applied to agent-written
// comment text. nil leaves comments as the agent wrote them.
func (p *GitHubProxy) SetAgentCommentStamper(fn AgentCommentStamper) {
	p.commentStamper.mu.Lock()
	p.commentStamper.fn = fn
	p.commentStamper.mu.Unlock()
}

func (p *GitHubProxy) agentCommentStamper() AgentCommentStamper {
	p.commentStamper.mu.RLock()
	defer p.commentStamper.mu.RUnlock()
	return p.commentStamper.fn
}

// commentWriteRESTPaths are the REST routes whose top-level `body` is a
// comment (or PR body): issue and PR conversation comments, review comments and their
// thread replies, review bodies, and edits of those comments.
var commentWriteRESTPaths = []*regexp.Regexp{
	regexp.MustCompile(`^/repos/[^/]+/[^/]+/issues/\d+/comments$`),
	regexp.MustCompile(`^/repos/[^/]+/[^/]+/issues/comments/\d+$`),
	regexp.MustCompile(`^/repos/[^/]+/[^/]+/pulls/\d+/comments$`),
	regexp.MustCompile(`^/repos/[^/]+/[^/]+/pulls/(?:\d+/)?comments/\d+/replies$`),
	regexp.MustCompile(`^/repos/[^/]+/[^/]+/pulls/comments/\d+$`),
	regexp.MustCompile(`^/repos/[^/]+/[^/]+/pulls/\d+/reviews$`),
	regexp.MustCompile(`^/repos/[^/]+/[^/]+/pulls/\d+/reviews/\d+/events$`),
	// A PR body rewrite drops the signature the hive stamped at creation
	// (hivecommons/hive#20869). A title-only update has no body and is left alone.
	regexp.MustCompile(`^/repos/[^/]+/[^/]+/pulls/\d+$`),
}

// commentGraphQLMutationRe matches the GraphQL mutations that post or edit a
// comment, review or thread reply.
var commentGraphQLMutationRe = regexp.MustCompile(`\b(addComment|updateIssueComment|addPullRequestReview|submitPullRequestReview|addPullRequestReviewComment|addPullRequestReviewThread|addPullRequestReviewThreadReply|updatePullRequestReviewComment|updatePullRequest)\b`)

// prBodyRewriteRESTRe matches REST PR body rewrite requests.
var prBodyRewriteRESTRe = regexp.MustCompile(`^/repos/[^/]+/[^/]+/pulls/\d+$`)

// isPRBodyRewriteREST reports whether req is a REST PR body rewrite.
func isPRBodyRewriteREST(req *http.Request) bool {
	return req.Method == http.MethodPatch && prBodyRewriteRESTRe.MatchString(req.URL.Path)
}

// isPRBodyRewriteGraphQL reports whether the GraphQL mutation is updatePullRequest.
func isPRBodyRewriteGraphQL(query string) bool {
	return commentGraphQLMutationRe.MatchString(query) && strings.Contains(query, "updatePullRequest")
}

// commentWriteRequest reports whether req writes comment text the trailer
// applies to.
func commentWriteRequest(req *http.Request) bool {
	switch req.Method {
	case http.MethodPost, http.MethodPatch, http.MethodPut:
	default:
		return false
	}
	if IsGraphQLPath(req.URL.Path) {
		return req.Method == http.MethodPost
	}
	for _, re := range commentWriteRESTPaths {
		if re.MatchString(req.URL.Path) {
			return true
		}
	}
	return false
}

// stampCommentBody returns the JSON body with the trailer applied to its
// comment text, and whether anything changed. Other fields pass through
// verbatim, and a body it does not recognise is returned as is.
// For PR body rewrites (REST PATCH /pulls/N, GraphQL updatePullRequest),
// the trailer is only applied if the PR is hive-authored.
func stampCommentBody(p *GitHubProxy, req *http.Request, body []byte, agent string, stamp AgentCommentStamper) ([]byte, bool) {
	// Check if this is a PR body rewrite and if so, verify PR authorship
	if isPRBodyRewriteREST(req) || (IsGraphQLPath(req.URL.Path) && isPRBodyRewriteGraphQLBody(body)) {
		hiveAuthored, err := p.isHiveAuthoredPR(req, agent, body)
		if err != nil || !hiveAuthored {
			// Not hive-authored or lookup failed - leave body unchanged
			return body, false
		}
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil || obj == nil {
		return body, false
	}
	if IsGraphQLPath(req.URL.Path) {
		return stampGraphQLComment(obj, body, agent, stamp)
	}
	text, changed := stampStringField(obj, "body", agent, stamp)
	if !changed {
		return body, false
	}
	obj["body"] = text
	return encodeNoEscape(obj, body)
}

// isPRBodyRewriteGraphQLBody checks if the GraphQL request body is an updatePullRequest mutation.
func isPRBodyRewriteGraphQLBody(body []byte) bool {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil {
		return false
	}
	var query string
	if json.Unmarshal(obj["query"], &query) != nil {
		return false
	}
	return isPRBodyRewriteGraphQL(query)
}

// isHiveAuthoredPR checks if the PR author is the hive app bot.
// Returns true if hive-authored, false if not, and error if lookup failed.
// The body parameter is the request body (for GraphQL PR ID extraction).
func (p *GitHubProxy) isHiveAuthoredPR(req *http.Request, agentName string, body []byte) (bool, error) {
	// Get the hive app bot login
	appBot := p.pushAppBotIdentity()
	if appBot == nil {
		return false, nil // No app bot identity configured, fail open (don't stamp)
	}
	_, hiveLogin := appBot()
	if hiveLogin == "" {
		return false, nil // No login, fail open
	}
	// Normalize hive login: GraphQL doesn't include [bot] suffix, REST does
	hiveLogin = strings.ToLower(hiveLogin)
	hiveLogin = strings.TrimSuffix(hiveLogin, "[bot]")

	var prAuthorLogin string
	var err error

	if IsGraphQLPath(req.URL.Path) {
		// For GraphQL, extract the PR ID from the body and use GraphQL lookup
		prAuthorLogin, err = p.getPRAuthorGraphQL(body, agentName)
	} else {
		// For REST, extract repo and PR number from path
		prAuthorLogin, err = p.getPRAuthorREST(req, agentName)
	}

	if err != nil || prAuthorLogin == "" {
		return false, err // Fail closed on lookup error, fail open on empty
	}

	prAuthorLogin = strings.ToLower(prAuthorLogin)
	prAuthorLogin = strings.TrimSuffix(prAuthorLogin, "[bot]")

	return prAuthorLogin == hiveLogin, nil
}

// getPRAuthorREST fetches the PR author login via REST API.
func (p *GitHubProxy) getPRAuthorREST(req *http.Request, agentName string) (string, error) {
	matches := prBodyRewriteRESTRe.FindStringSubmatch(req.URL.Path)
	if matches == nil {
		return "", nil
	}
	// Path is /repos/{owner}/{repo}/pulls/{number}
	parts := strings.Split(req.URL.Path, "/")
	if len(parts) < 5 {
		return "", nil
	}
	repo := parts[2] + "/" + parts[3]
	number := parts[5]

	lookup := p.referenceLookupOrDefault()
	url := referenceAPIBase(req) + "/repos/" + repo + "/pulls/" + number
	token := p.reviewLookupToken(req, agentName, repo)
	body, err := lookup(url, token)
	if err != nil {
		return "", err
	}

	var pr struct {
		User struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"user"`
	}
	if err := json.Unmarshal(body, &pr); err != nil {
		return "", err
	}
	return pr.User.Login, nil
}

// getPRAuthorGraphQL fetches the PR author login via GraphQL nodes query.
// The body parameter is the request body containing the PR ID in variables.
func (p *GitHubProxy) getPRAuthorGraphQL(body []byte, agentName string) (string, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil {
		return "", nil
	}

	var vars map[string]json.RawMessage
	if json.Unmarshal(obj["variables"], &vars) != nil || vars == nil {
		return "", nil
	}

	// Check for updatePullRequest input
	var input map[string]json.RawMessage
	if json.Unmarshal(vars["input"], &input) != nil || input == nil {
		return "", nil
	}

	var prID string
	if json.Unmarshal(input["pullRequestId"], &prID) != nil || prID == "" {
		return "", nil
	}

	// Use GraphQL nodes lookup - we need a dummy request for the lookup
	// Create a minimal request for the GraphQL endpoint
	dummyReq, _ := http.NewRequest(http.MethodPost, "/graphql", nil)
	nodes, err := p.resolveGraphQLNodes(dummyReq, agentName, []string{prID})
	if err != nil {
		return "", err
	}

	node, ok := nodes[prID]
	if !ok || node.Author == nil {
		return "", nil
	}

	login := node.Author.Login
	if node.Author.Typename == "Bot" && !strings.HasSuffix(strings.ToLower(login), "[bot]") {
		login += "[bot]"
	}
	return login, nil
}

// stampGraphQLComment stamps `body` in the variables of a comment mutation,
// either directly or under an `input` object.
func stampGraphQLComment(obj map[string]json.RawMessage, body []byte, agent string, stamp AgentCommentStamper) ([]byte, bool) {
	var query string
	if json.Unmarshal(obj["query"], &query) != nil || !commentGraphQLMutationRe.MatchString(query) {
		return body, false
	}
	var vars map[string]json.RawMessage
	if json.Unmarshal(obj["variables"], &vars) != nil || vars == nil {
		return body, false
	}
	changed := false
	if text, ok := stampStringField(vars, "body", agent, stamp); ok {
		vars["body"] = text
		changed = true
	}
	var input map[string]json.RawMessage
	if json.Unmarshal(vars["input"], &input) == nil && input != nil {
		if text, ok := stampStringField(input, "body", agent, stamp); ok {
			input["body"] = text
			raw, err := marshalNoEscape(input)
			if err != nil {
				return body, false
			}
			vars["input"] = raw
			changed = true
		}
	}
	if !changed {
		return body, false
	}
	raw, err := marshalNoEscape(vars)
	if err != nil {
		return body, false
	}
	obj["variables"] = raw
	return encodeNoEscape(obj, body)
}

// stampStringField stamps the string at key and returns its JSON encoding.
func stampStringField(m map[string]json.RawMessage, key, agent string, stamp AgentCommentStamper) (json.RawMessage, bool) {
	var text string
	if json.Unmarshal(m[key], &text) != nil {
		return nil, false
	}
	stamped := stamp(agent, text)
	if stamped == text {
		return nil, false
	}
	raw, err := marshalNoEscape(stamped)
	if err != nil {
		return nil, false
	}
	return raw, true
}

func marshalNoEscape(v any) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func encodeNoEscape(obj map[string]json.RawMessage, orig []byte) ([]byte, bool) {
	out, err := marshalNoEscape(obj)
	if err != nil {
		return orig, false
	}
	return out, true
}
