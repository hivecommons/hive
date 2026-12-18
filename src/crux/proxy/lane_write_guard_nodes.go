package proxy

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// GraphQL node resolution for the lane write guard (lane_write_guard.go):
// the guard reads label, ref, repository, issue and PR node ids with one
// nodes query and fails closed when GitHub does not resolve every one.

// graphQLNode is the slice of a resolved node the guard reads.
type graphQLNode struct {
	Typename      string `json:"__typename"`
	ID            string `json:"id"`
	Name          string `json:"name"`
	Prefix        string `json:"prefix"`
	NameWithOwner string `json:"nameWithOwner"`
	Repository    *struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
	Labels *struct {
		TotalCount int `json:"totalCount"`
		Nodes      []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	} `json:"labels"`
	// The PullRequest fields the update-branch and merge checks read.
	Number int `json:"number"`
	Author *struct {
		Typename string `json:"__typename"`
		Login    string `json:"login"`
	} `json:"author"`
	HeadRefName    string `json:"headRefName"`
	BaseRefName    string `json:"baseRefName"`
	BaseRepository *struct {
		NameWithOwner    string `json:"nameWithOwner"`
		DefaultBranchRef *struct {
			Name string `json:"name"`
		} `json:"defaultBranchRef"`
	} `json:"baseRepository"`
}

// graphQLNodesQuery resolves label, ref, repository, issue and PR node ids;
// a PR also answers its author, head and base for the update-branch and
// merge checks.
const graphQLNodesQuery = `query($ids:[ID!]!){nodes(ids:$ids){__typename ... on Label{id name} ... on Ref{id name prefix repository{nameWithOwner}} ... on Repository{id nameWithOwner} ... on Issue{id labels(first:100){totalCount nodes{name}}} ... on PullRequest{id number author{__typename login} headRefName baseRefName repository{nameWithOwner} baseRepository{nameWithOwner defaultBranchRef{name}} labels(first:100){totalCount nodes{name}}}}}`

// resolveGraphQLNodes looks ids up in one nodes query. Any id GitHub does not
// resolve is an error: the guard cannot vouch for it.
func (p *GitHubProxy) resolveGraphQLNodes(req *http.Request, agentName string, ids []string) (map[string]graphQLNode, error) {
	uniq := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			uniq = append(uniq, id)
		}
	}
	if len(uniq) > graphQLNodesLimit {
		return nil, fmt.Errorf("more than %d node ids", graphQLNodesLimit)
	}
	q, err := json.Marshal(map[string]any{"query": graphQLNodesQuery, "variables": map[string]any{"ids": uniq}})
	if err != nil {
		return nil, err
	}
	body, err := p.graphQLLookupOrDefault()(graphQLEndpoint(req), p.reviewLookupToken(req, agentName, ""), q)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Data struct {
			Nodes []*graphQLNode `json:"nodes"`
		} `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("unreadable nodes answer")
	}
	if len(resp.Errors) > 0 || len(resp.Data.Nodes) != len(uniq) {
		return nil, fmt.Errorf("GitHub did not resolve every node id")
	}
	out := make(map[string]graphQLNode, len(uniq))
	for i, n := range resp.Data.Nodes {
		if n == nil || !sameGraphQLNode(uniq[i], *n) {
			return nil, fmt.Errorf("GitHub did not resolve node %s", uniq[i])
		}
		out[uniq[i]] = *n
	}
	return out, nil
}

// sameGraphQLNode reports whether n, the answer at sent's position, is the
// node sent names. GitHub answers nodes(ids:) positionally, and answers a
// legacy-format id (base64 of "<len>:<Type><key>") with the object's
// next-format id, so the ids differ only by format; that answer is accepted
// when its __typename is the type the legacy id encodes. Any other
// mismatch is not.
func sameGraphQLNode(sent string, n graphQLNode) bool {
	if n.ID == sent {
		return true
	}
	typ, ok := legacyNodeType(sent)
	return ok && n.ID != "" && n.Typename == typ
}

// legacyNodeType decodes a legacy-format GraphQL node id, base64 of
// "<len>:<Type><key>" where <len> is the length of <Type> (for example
// "010:Repository1296269"), and returns <Type>.
func legacyNodeType(id string) (string, bool) {
	raw, err := base64.StdEncoding.DecodeString(id)
	if err != nil {
		if raw, err = base64.RawStdEncoding.DecodeString(id); err != nil {
			return "", false
		}
	}
	lenText, rest, ok := strings.Cut(string(raw), ":")
	if !ok || lenText == "" {
		return "", false
	}
	n, err := strconv.Atoi(lenText)
	if err != nil || n <= 0 || n >= len(rest) {
		return "", false
	}
	typ := rest[:n]
	for _, r := range typ {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z') {
			return "", false
		}
	}
	return typ, true
}

// graphQLEndpoint is the GraphQL URL for the forge host a request is bound
// for: api.github.com/graphql, or <host>/api/graphql on GHE.
func graphQLEndpoint(req *http.Request) string {
	base := referenceAPIBase(req)
	if b, ok := strings.CutSuffix(base, "/api/v3"); ok {
		return b + "/api/graphql"
	}
	return base + "/graphql"
}

// graphQLLookupFunc is the POST the guard's node lookup uses. Tests swap it.
type graphQLLookupFunc func(url, token string, body []byte) ([]byte, error)

// graphQLLookupTimeout is the client timeout of the default GraphQL lookup.
const graphQLLookupTimeout = 10 * time.Second

func defaultGraphQLLookup(url, token string, payload []byte) ([]byte, error) {
	client := &http.Client{Timeout: graphQLLookupTimeout, CheckRedirect: egressCheckRedirect()}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, referenceLookupLimit))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("GitHub answered %d", resp.StatusCode)
	}
	return body, nil
}

// graphQLLookupOrDefault is the GraphQL lookup behind the policy-seam guard:
// a panic or a lookup that outlives referenceLookupTimeout is an error.
func (p *GitHubProxy) graphQLLookupOrDefault() graphQLLookupFunc {
	lookup := p.graphQLLookup
	if lookup == nil {
		lookup = defaultGraphQLLookup
	}
	return func(url, token string, payload []byte) ([]byte, error) {
		type answer struct {
			body []byte
			err  error
		}
		a, ok := callPolicySeam(p, "GraphQL node lookup", referenceLookupTimeout, func() answer {
			body, err := lookup(url, token, payload)
			return answer{body, err}
		})
		if !ok {
			return nil, errReferenceLookupFailed
		}
		return a.body, a.err
	}
}
