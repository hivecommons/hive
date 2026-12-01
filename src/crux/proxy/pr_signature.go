package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/crux/prosefilter"
	"github.com/vektah/gqlparser/v2/ast"
)

// PR signature on an agent's own PR writes. The hive signs the PRs it opens
// for an agent (hive-open-pr), but an agent edits its PR's body itself: `gh
// pr edit --body-file` (GraphQL updatePullRequest) or `gh api -X PATCH
// .../pulls/N` replace the whole body, so the hive's signature went with it
// (Danathar/appbox#121 and Danathar/exult#492 were opened signed and
// rewritten unsigned seconds later). This proxy is where those writes pass
// and the agent is known, so it ends every such body with the agent's
// current signature (prosefilter.EnsurePRSignature) the way the relays do.
//
// Direct creates reach here two ways: a GraphQL createPullRequest (gated by
// mode and write_surface.enforce, not by the REST hard deny) and a REST POST
// /pulls on an opted-in reference repo, which skips that deny
// (reference_repos.go). A managed repo's REST create is refused before this
// runs (rules_deny.go), so its PRs come from hive-open-pr, already signed.
// On a reference repo the signature is also how the remote own-item
// follow-up finds the agent to route the PR's comments to.
//
// Only a body the request actually sets is touched: a PATCH or mutation
// that changes the title or state alone is forwarded as sent, never given a
// body. An edit is signed only on a PR the hive opened (hiveAuthoredPR): a
// person's PR is theirs. A lookup that fails leaves the body as it is; this
// is attribution, not a gate. Inline GraphQL string literals are left
// alone, `gh` sends the body as a variable.

var (
	restPullCreatePathRE = regexp.MustCompile(`(?i)^(?:/api/v3)?/repos/([^/]+/[^/]+)/pulls/?$`)
	restPullEditPathRE   = regexp.MustCompile(`(?i)^(?:/api/v3)?/repos/([^/]+/[^/]+)/pulls/(\d+)/?$`)
)

// prSignatureMutations are the GraphQL mutations whose input carries a PR
// body.
var prSignatureMutations = map[string]bool{"createPullRequest": true, "updatePullRequest": true}

// ensureAgentPRSignature rewrites an agent's PR create or body edit so the
// body ends with the agent's signature. It runs after every gate and after
// the prose filter. An error means the body could not be read.
func (p *GitHubProxy) ensureAgentPRSignature(req *http.Request, agentName string) error {
	if p.prSignature == nil || agentName == "" || agentName == internalCallerName || req.Body == nil || req.Body == http.NoBody {
		return nil
	}
	if !proseContentTypeJSON(req) || contentEncoded(req) {
		return nil
	}
	path := req.URL.Path
	graphQL := req.Method == http.MethodPost && IsGraphQLPath(path)
	create := req.Method == http.MethodPost && restPullCreatePathRE.MatchString(path)
	var edit []string
	if req.Method == http.MethodPatch {
		edit = restPullEditPathRE.FindStringSubmatch(path)
	}
	if !graphQL && !create && edit == nil {
		return nil
	}
	sig := strings.TrimSpace(p.prSignature(agentName))
	if sig == "" {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, outboundProseBodyLimit+1))
	if err != nil {
		_ = req.Body.Close()
		return err
	}
	if int64(len(body)) > outboundProseBodyLimit {
		req.Body = bodyReadCloser{Reader: io.MultiReader(bytes.NewReader(body), req.Body), Closer: req.Body}
		return nil
	}
	_ = req.Body.Close()
	req.Body = io.NopCloser(bytes.NewReader(body))
	var out []byte
	switch {
	case graphQL:
		out = p.signGraphQLPRBodies(req, agentName, body, sig)
	case create:
		out = signRESTPRBody(body, sig)
	default:
		if hasRESTBodyField(body) && p.agentEditsHivePR(req, agentName, unescapeSlug(edit[1]), edit[2]) {
			out = signRESTPRBody(body, sig)
		}
	}
	if out == nil || bytes.Equal(out, body) {
		return nil
	}
	req.Body = io.NopCloser(bytes.NewReader(out))
	req.ContentLength = int64(len(out))
	req.Header.Set("Content-Length", strconv.Itoa(len(out)))
	req.TransferEncoding = nil
	if p.logger != nil {
		p.logger.Info("proxy: signed agent PR body", "agent", agentName, "method", req.Method, "path", path)
	}
	return nil
}

// agentEditsHivePR reports whether repo#number is a PR the hive opened.
func (p *GitHubProxy) agentEditsHivePR(req *http.Request, agentName, repo, number string) bool {
	pr, err := p.lanePull(req, agentName, repo, number)
	if err != nil {
		return false
	}
	owned, err := p.hiveAuthoredPR(repo, pr.pushHeadPR)
	return err == nil && owned
}

// decodeJSONObject decodes body as one JSON object, numbers kept verbatim.
func decodeJSONObject(body []byte) map[string]any {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var m map[string]any
	if dec.Decode(&m) != nil || m == nil {
		return nil
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil
	}
	return m
}

func encodeJSON(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return nil
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

func hasRESTBodyField(body []byte) bool {
	m := decodeJSONObject(body)
	_, ok := m["body"].(string)
	return ok
}

// signRESTPRBody signs the "body" string of a REST pulls request, nil when
// it has none or it is already signed.
func signRESTPRBody(body []byte, sig string) []byte {
	m := decodeJSONObject(body)
	text, ok := m["body"].(string)
	if !ok {
		return nil
	}
	signed := prosefilter.EnsurePRSignature(text, sig)
	if signed == text {
		return nil
	}
	m["body"] = signed
	return encodeJSON(m)
}

// signGraphQLPRBodies signs the body of every createPullRequest, and every
// updatePullRequest on a hive-opened PR, that the operation GitHub will run
// sets through a variable. nil when nothing changed.
func (p *GitHubProxy) signGraphQLPRBodies(req *http.Request, agentName string, body []byte, sig string) []byte {
	if !bytes.Contains(body, []byte("PullRequest")) {
		return nil
	}
	g := parseScopedGraphQL(body)
	if g == nil || g.op.Operation != ast.Mutation {
		return nil
	}
	raw := decodeJSONObject(body)
	vars, _ := raw["variables"].(map[string]any)
	if vars == nil {
		return nil
	}
	changed := false
	for _, f := range g.fields(g.op.SelectionSet, 0) {
		if !prSignatureMutations[f.Name] {
			continue
		}
		input := f.Arguments.ForName("input")
		if input == nil || input.Value == nil {
			continue
		}
		var text string
		var ok bool
		var set func(string)
		switch input.Value.Kind {
		case ast.Variable:
			obj, _ := vars[input.Value.Raw].(map[string]any)
			if obj == nil {
				continue
			}
			text, ok = obj["body"].(string)
			set = func(s string) { obj["body"] = s }
		case ast.ObjectValue:
			v := input.Value.Children.ForName("body")
			if v == nil || v.Kind != ast.Variable {
				continue
			}
			name := v.Raw
			text, ok = vars[name].(string)
			set = func(s string) { vars[name] = s }
		}
		if !ok {
			continue
		}
		signed := prosefilter.EnsurePRSignature(text, sig)
		if signed == text {
			continue
		}
		if f.Name == "updatePullRequest" && !p.graphQLHivePR(req, agentName, g.args(f)) {
			continue
		}
		set(signed)
		changed = true
	}
	if !changed {
		return nil
	}
	return encodeJSON(raw)
}

// graphQLHivePR reports whether the pullRequestId of an updatePullRequest's
// arguments names a PR the hive opened.
func (p *GitHubProxy) graphQLHivePR(req *http.Request, agentName string, args map[string]any) bool {
	input, _ := args["input"].(map[string]any)
	id, _ := input["pullRequestId"].(string)
	if id == "" {
		return false
	}
	nodes, err := p.resolveGraphQLNodes(req, agentName, []string{id})
	if err != nil {
		return false
	}
	n := nodes[id]
	pr, ok := n.pullRequest()
	if !ok || n.Repository == nil || n.Repository.NameWithOwner == "" {
		return false
	}
	owned, err := p.hiveAuthoredPR(n.Repository.NameWithOwner, pr)
	return err == nil && owned
}
