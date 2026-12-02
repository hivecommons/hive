package proxy

import (
	"bytes"
	"encoding/json"
	"net/http"
	"regexp"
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
func stampCommentBody(path string, body []byte, agent string, stamp AgentCommentStamper) ([]byte, bool) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil || obj == nil {
		return body, false
	}
	if IsGraphQLPath(path) {
		return stampGraphQLComment(obj, body, agent, stamp)
	}
	text, changed := stampStringField(obj, "body", agent, stamp)
	if !changed {
		return body, false
	}
	obj["body"] = text
	return encodeNoEscape(obj, body)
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
