package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/crux/prosefilter"
)

// Outbound prose filter for agent-originated writes (hivecommons/hive#19103).
//
// Hive's own forge writes pass their text through prosefilter before they are
// sent (#18970), but an agent that posts with `gh api`, `gh pr comment` or
// `gh pr create` talks to GitHub through this proxy, and the relay forwarded
// those bodies verbatim. This is the boundary for that traffic: an allowed
// agent write's text fields get the same rewrite hive's own writes get, and
// nothing else in the request changes.
//
// Scope, deliberately narrow:
//
//   - Only JSON bodies. A body that is not a JSON document, or that declares a
//     non-JSON Content-Type (a release asset upload, a form), is forwarded
//     byte-for-byte.
//   - Only the text fields: REST `body`, `title` and `message` at any depth
//     (a review's `comments[].body` included); GraphQL `body`/`title` (and
//     Linear `description`) values inside the variables of a mutation
//     document. Every other field, and the GraphQL query text itself, is left
//     alone. A literal string inlined in the query text is not rewritten.
//   - Never git smart-HTTP or LFS traffic: commit messages inside pushed
//     objects cannot be rewritten in transit without changing object ids.
//     The push broker covers the HEAD commit message instead
//     (src/crux/pushbroker/commit_message.go).
//   - Never the hive's own control-plane traffic, whose text is already
//     filtered (or deliberately left as rendered) before it reaches here.
//
// The switch is prosefilter.AgentWritesEnv (default on).
//
// The same fields also lose AI tool attribution (hivecommons/hive#20620): a
// `Co-authored-by:` naming Claude, Copilot or another AI tool, and a
// "Generated with Claude Code" style footer, are removed from a PR body (and
// from issue, comment and REST commit `message` text) while a human
// co-author and every Signed-off-by stay. Its switch is
// prosefilter.AIAttributionEnv (default on). Rewriting is the right posture
// here, as for dashes: the text is the agent's own and the write is
// otherwise allowed, so refusing it would only cost a retry.
//
// Lines shaped like a bot slash command are escaped in the same writes, with
// no switch and a stricter scope (outbound_slash_commands.go,
// hivecommons/hive#20584).

// outboundProseBodyLimit bounds the body the filter buffers. A larger body is
// forwarded unchanged rather than truncated: GitHub caps a comment body at
// 65536 characters, so a legitimate text write is far below this.
const outboundProseBodyLimit = 1 << 20

// restProseKeys are the REST JSON fields that carry prose. `message` is the
// commit message of the contents and git-data APIs.
var restProseKeys = prosefilter.Keys{"body": prosefilter.Prose, "title": prosefilter.Title, "message": prosefilter.Prose}

// graphQLProseKeys are the variable keys whose values are prose in a GitHub
// mutation.
var graphQLProseKeys = prosefilter.Keys{"body": prosefilter.Prose, "title": prosefilter.Title}

// linearProseKeys are the same for Linear, where an issue's text is
// `description`.
var linearProseKeys = prosefilter.Keys{"body": prosefilter.Prose, "title": prosefilter.Title, "description": prosefilter.Prose}

// graphQLProseMutations are the GitHub mutations whose inputs carry comment,
// review, PR or issue text. A mutation document selecting at least one of
// them has its `body` and `title` variables filtered.
var graphQLProseMutations = map[string]bool{
	"addComment":                      true,
	"addDiscussionComment":            true,
	"addPullRequestReview":            true,
	"addPullRequestReviewComment":     true,
	"addPullRequestReviewThread":      true,
	"addPullRequestReviewThreadReply": true,
	"submitPullRequestReview":         true,
	"updateIssueComment":              true,
	"updatePullRequestReview":         true,
	"updatePullRequestReviewComment":  true,
	"createDiscussion":                true,
	"updateDiscussion":                true,
	"updateDiscussionComment":         true,
	"createPullRequest":               true,
	"revertPullRequest":               true,
	"addProjectV2DraftIssue":          true,
	"updateProjectV2DraftIssue":       true,
	"updatePullRequest":               true,
	"createIssue":                     true,
	"updateIssue":                     true,
}

// sanitizeAgentWriteProse applies the shared prose filter, and the bot slash
// command escape, to an allowed agent write just before it is forwarded. It
// replaces req.Body (and the length) only when a text field changed. A
// non-nil error means the body could not be read, or is one the command
// escape must read and cannot (errSlashCommandUncheckable); the caller
// refuses it or drops the exchange, as the other body gates do.
func (p *GitHubProxy) sanitizeAgentWriteProse(req *http.Request, agentName string, isLinear bool) error {
	if agentName == internalCallerName || req.Body == nil || req.Body == http.NoBody || !proseWriteRequest(req) {
		return nil
	}
	jsonBody := proseContentTypeJSON(req)
	dashes := !p.proseFilterOff && jsonBody
	attribution := !p.aiAttributionFilterOff && jsonBody
	var commands, strict bool
	if !isLinear {
		commands, strict = slashCommandEscapeApplies(req, jsonBody)
	}
	stamp := p.agentCommentStamper()
	if stamp != nil && (!jsonBody || !commentWriteRequest(req)) {
		stamp = nil
	}
	if !dashes && !attribution && !commands && stamp == nil {
		return nil
	}
	if strict && contentEncoded(req) {
		return errSlashCommandEncoded
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, outboundProseBodyLimit+1))
	if err != nil {
		_ = req.Body.Close()
		return err
	}
	if int64(len(body)) > outboundProseBodyLimit {
		req.Body = bodyReadCloser{Reader: io.MultiReader(bytes.NewReader(body), req.Body), Closer: req.Body}
		if strict {
			return errSlashCommandTooLarge
		}
		return nil
	}
	_ = req.Body.Close()
	// A body GitHub might read more leniently than Go (a comment, a BOM,
	// trailing bytes) cannot be checked, so it is not forwarded on a strict
	// path.
	if strict && mayHoldSlashCommandJSON(body) && !json.Valid(body) {
		return errSlashCommandNotJSON
	}
	out := body
	var st, attr, cmd prosefilter.Stats
	if dashes {
		out, st = sanitizeProseBody(req.URL.Path, out, isLinear)
	}
	if attribution {
		out, attr = stripAttributionProseBody(req.URL.Path, out, isLinear)
	}
	var stamped bool
	if stamp != nil {
		out, stamped = stampCommentBody(req.URL.Path, out, agentName, stamp)
	}
	// Last, so no other rewrite can reintroduce a command-shaped line.
	if commands {
		out, cmd = neutralizeSlashCommandBody(req.URL.Path, out)
	}
	req.Body = io.NopCloser(bytes.NewReader(out))
	if st.Fields == 0 && attr.Fields == 0 && cmd.Fields == 0 && !stamped {
		return nil
	}
	req.ContentLength = int64(len(out))
	req.Header.Set("Content-Length", strconv.Itoa(len(out)))
	// A chunked request is now a fixed-length one.
	req.TransferEncoding = nil
	if p.logger != nil && st.Fields > 0 {
		p.logger.Debug("proxy: rewrote dashes in agent write text", "agent", agentName,
			"method", req.Method, "path", req.URL.Path, "fields", st.Fields, "dashes", st.Dashes)
	}
	if p.logger != nil && attr.Fields > 0 {
		p.logger.Info("proxy: removed AI tool attribution from agent write text", "agent", agentName,
			"method", req.Method, "path", req.URL.Path, "fields", attr.Fields, "lines", attr.Attributions)
	}
	if p.logger != nil && cmd.Fields > 0 {
		p.logger.Info("proxy: escaped bot slash commands in agent write text", "agent", agentName,
			"method", req.Method, "path", req.URL.Path, "fields", cmd.Fields, "lines", cmd.SlashCommands)
	}
	return nil
}

// proseWriteRequest reports a write method that is not git or LFS traffic.
func proseWriteRequest(req *http.Request) bool {
	switch req.Method {
	case http.MethodPost, http.MethodPatch, http.MethodPut:
	default:
		return false
	}
	return !isGitPath(req.URL.Path) && !strings.Contains(req.URL.Path, ".git/")
}

// proseContentTypeJSON reports a Content-Type that is JSON or absent.
func proseContentTypeJSON(req *http.Request) bool {
	ct := strings.ToLower(req.Header.Get("Content-Type"))
	return ct == "" || strings.Contains(ct, "json")
}

// sanitizeProseBody returns body with its text fields filtered, and what
// changed. A body it does not recognise is returned as is.
func sanitizeProseBody(path string, body []byte, isLinear bool) ([]byte, prosefilter.Stats) {
	return rewriteProseBody(path, body, isLinear, prosefilter.SanitizeJSON)
}

// stripAttributionProseBody returns body with AI tool attribution removed
// from its text fields, and what changed (hivecommons/hive#20620).
func stripAttributionProseBody(path string, body []byte, isLinear bool) ([]byte, prosefilter.Stats) {
	return rewriteProseBody(path, body, isLinear, prosefilter.StripAIAttributionJSON)
}

// proseRewrite rewrites the string values under keys in a JSON document.
type proseRewrite func(body []byte, keys prosefilter.Keys) ([]byte, prosefilter.Stats)

// rewriteProseBody applies rewrite to the text fields of a REST body, or to
// the variables of a GraphQL (or Linear) mutation.
func rewriteProseBody(path string, body []byte, isLinear bool, rewrite proseRewrite) ([]byte, prosefilter.Stats) {
	if isLinear || IsGraphQLPath(path) {
		return rewriteGraphQLProse(body, isLinear, rewrite)
	}
	return rewrite(body, restProseKeys)
}

// rewriteGraphQLProse applies rewrite to the variables of a mutation
// document, never its query text.
func rewriteGraphQLProse(body []byte, isLinear bool, rewrite proseRewrite) ([]byte, prosefilter.Stats) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil || obj == nil {
		return body, prosefilter.Stats{}
	}
	var query string
	if json.Unmarshal(obj["query"], &query) != nil || !isGitHubGraphQLMutation(query) {
		return body, prosefilter.Stats{}
	}
	keys := linearProseKeys
	if !isLinear {
		if !selectsProseMutation(query) {
			return body, prosefilter.Stats{}
		}
		keys = graphQLProseKeys
	}
	rawVars, ok := obj["variables"]
	if !ok {
		return body, prosefilter.Stats{}
	}
	vars, st := rewrite(rawVars, keys)
	if st.Fields == 0 {
		return body, prosefilter.Stats{}
	}
	obj["variables"] = vars
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(obj); err != nil {
		return body, prosefilter.Stats{}
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), st
}

// graphQLProseMutationRe matches any name in graphQLProseMutations as a whole
// word. A substring test is the right posture here, unlike for a permission
// grant: a batched document that also does something else still carries the
// text, and rewriting a dash is never a widening.
var graphQLProseMutationRe = regexp.MustCompile(`\b(` + strings.Join(sortedKeys(graphQLProseMutations), "|") + `)\b`)

// selectsProseMutation reports whether a GitHub mutation document names a
// mutation in graphQLProseMutations.
func selectsProseMutation(query string) bool {
	return graphQLProseMutationRe.MatchString(query)
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
