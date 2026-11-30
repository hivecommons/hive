package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Lanes may not write merge-method/* labels (#19545 review).
//
// personPRPushRefusal lets a lane push onto a person's PR branch when the PR
// carries mergeMethodMergeLabel. The hive's stage engine writes that label
// from the control plane; an in-pod lane that could add it itself could add
// it, push, and remove it again. Lanes usually act with the same GitHub
// credential as the hive, so the label's event actor cannot tell the two
// apart: the write is refused at the proxy instead.
//
// Covered: REST POST and DELETE on /issues/N/labels, REST PATCH /issues/N
// with a labels list, and any GraphQL mutation argument named labelIds
// (addLabelsToLabelable, removeLabelsFromLabelable, updateIssue,
// updatePullRequest and the like), whose node ids are resolved to names with
// one GraphQL lookup. A body or lookup that cannot be read refuses the write
// (fail closed). DELETE /issues/N/labels (remove every label) is left alone:
// it only takes the exemption away.

// mergeMethodLabelPrefix is the label family lanes may not write.
const mergeMethodLabelPrefix = "merge-method/"

// laneLabelBodyLimit bounds the REST label body read; a label write is tiny.
const laneLabelBodyLimit = 64 * 1024

var (
	laneLabelAddPath    = regexp.MustCompile(`^(?:/api/v1)?/repos/[^/]+/[^/]+/issues/\d+/labels$`)
	laneLabelRemovePath = regexp.MustCompile(`^(?:/api/v1)?/repos/[^/]+/[^/]+/issues/\d+/labels/(.+)$`)
	laneIssueEditPath   = regexp.MustCompile(`^(?:/api/v1)?/repos/[^/]+/[^/]+/issues/\d+$`)
)

func isMergeMethodLabel(name string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(name)), mergeMethodLabelPrefix)
}

func mergeMethodLabelRefusalText(label string) string {
	return fmt.Sprintf("label write refused: %q is a merge-method label, which only the hive itself sets; it decides how a PR is merged and whether lanes may push to a person's PR. Do not add or remove merge-method/* labels; ask a maintainer if the merge method needs to change", label)
}

func mergeMethodLabelUnreadableText(why string) string {
	return "label write refused: could not confirm that this write does not touch a merge-method/* label (" + why + "), so it fails closed. Retry shortly; if it keeps happening, report it to the operator as a hive fault"
}

// laneMergeMethodLabelRESTRefusal refuses a lane's REST write of a
// merge-method/* label. The body is restored so an allowed write forwards
// unchanged.
func laneMergeMethodLabelRESTRefusal(req *http.Request, agentName string) (string, bool) {
	if req == nil || agentName == "" || agentName == internalCallerName {
		return "", false
	}
	path := req.URL.Path
	switch {
	case req.Method == http.MethodDelete && laneLabelRemovePath.MatchString(path):
		name := laneLabelRemovePath.FindStringSubmatch(path)[1]
		if isMergeMethodLabel(name) {
			return mergeMethodLabelRefusalText(name), true
		}
		return "", false
	case req.Method == http.MethodPost && laneLabelAddPath.MatchString(path),
		req.Method == http.MethodPatch && laneIssueEditPath.MatchString(path):
	default:
		return "", false
	}
	if req.Body == nil {
		return "", false
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, laneLabelBodyLimit+1))
	_ = req.Body.Close()
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	if err != nil || len(body) > laneLabelBodyLimit {
		return mergeMethodLabelUnreadableText("body unreadable or too large"), true
	}
	labels, err := restLabelNames(req.Method, body)
	if err != nil {
		return mergeMethodLabelUnreadableText(err.Error()), true
	}
	for _, l := range labels {
		if isMergeMethodLabel(l) {
			return mergeMethodLabelRefusalText(l), true
		}
	}
	return "", false
}

// restLabelNames reads the label names of a REST label write: POST
// /issues/N/labels takes {"labels":[...]} or a bare array, PATCH /issues/N an
// optional "labels" field; each entry is a name or {"name": ...}.
func restLabelNames(method string, body []byte) ([]string, error) {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, nil
	}
	var raw any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("unreadable JSON body")
	}
	var list any
	switch v := raw.(type) {
	case []any:
		if method != http.MethodPost {
			return nil, nil
		}
		list = v
	case map[string]any:
		list = v["labels"]
	default:
		return nil, nil
	}
	items, _ := list.([]any)
	names := make([]string, 0, len(items))
	for _, it := range items {
		switch it := it.(type) {
		case string:
			names = append(names, it)
		case map[string]any:
			if n, ok := it["name"].(string); ok {
				names = append(names, n)
			}
		}
	}
	return names, nil
}

// graphQLMergeMethodLabelRefusal refuses a lane's GraphQL mutation whose
// labelIds name a merge-method/* label.
func (p *GitHubProxy) graphQLMergeMethodLabelRefusal(req *http.Request, agentName string, body []byte) (string, bool) {
	if agentName == "" || agentName == internalCallerName {
		return "", false
	}
	if !bytes.Contains(body, []byte("labelIds")) {
		return "", false
	}
	g := parseScopedGraphQL(body)
	if g == nil {
		// Not a parseable single operation; GraphQLAllowedCaps and GitHub
		// decide what it is, but a label write we cannot read fails closed.
		return mergeMethodLabelUnreadableText("GraphQL request unreadable"), true
	}
	if g.op.Operation != "mutation" {
		return "", false
	}
	seen := map[string]bool{}
	var ids []string
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for key, child := range v {
				if key == "labelIds" {
					list, _ := child.([]any)
					for _, id := range list {
						if s, ok := id.(string); ok && !seen[s] {
							seen[s] = true
							ids = append(ids, s)
						}
					}
					continue
				}
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		}
	}
	for _, field := range g.fields(g.op.SelectionSet, 0) {
		walk(g.args(field))
	}
	if len(ids) == 0 {
		return "", false
	}
	names, err := p.labelNameLookupOrDefault()(graphQLEndpoint(req), p.reviewLookupToken(req, agentName, ""), ids)
	if err != nil {
		return mergeMethodLabelUnreadableText("label lookup failed: " + err.Error()), true
	}
	for _, id := range ids {
		name, ok := names[id]
		if !ok {
			return mergeMethodLabelUnreadableText("label " + id + " could not be resolved"), true
		}
		if isMergeMethodLabel(name) {
			return mergeMethodLabelRefusalText(name), true
		}
	}
	return "", false
}

// graphQLEndpoint is the GraphQL URL of the API host req targets.
func graphQLEndpoint(req *http.Request) string {
	base := referenceAPIBase(req)
	if b, ok := strings.CutSuffix(base, "/api/v3"); ok {
		return b + "/api/graphql"
	}
	return base + "/graphql"
}

// labelNameLookupFunc resolves label node ids to names (id -> name); ids that
// are not labels are absent from the result.
type labelNameLookupFunc func(endpoint, token string, ids []string) (map[string]string, error)

// labelNameLookupTimeout bounds the label lookup; a var so tests can shorten it.
var labelNameLookupTimeout = 10 * time.Second

// labelNameLookupOrDefault wraps the lookup in the policy-seam guard: a
// lookup that panics or times out answers an error (fail closed).
func (p *GitHubProxy) labelNameLookupOrDefault() labelNameLookupFunc {
	lookup := p.labelNameLookup
	if lookup == nil {
		lookup = defaultLabelNameLookup
	}
	return func(endpoint, token string, ids []string) (map[string]string, error) {
		type answer struct {
			names map[string]string
			err   error
		}
		a, ok := callPolicySeam(p, "label name lookup", labelNameLookupTimeout, func() answer {
			names, err := lookup(endpoint, token, ids)
			return answer{names, err}
		})
		if !ok {
			return nil, fmt.Errorf("label lookup failed or timed out")
		}
		return a.names, a.err
	}
}

func defaultLabelNameLookup(endpoint, token string, ids []string) (map[string]string, error) {
	q, err := json.Marshal(map[string]any{
		"query":     "query($ids:[ID!]!){nodes(ids:$ids){... on Label{id name}}}",
		"variables": map[string]any{"ids": ids},
	})
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: labelNameLookupTimeout, CheckRedirect: egressCheckRedirect()}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(q))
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
	var out struct {
		Data struct {
			Nodes []*struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"nodes"`
		} `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("unreadable label lookup answer")
	}
	if len(out.Errors) > 0 {
		return nil, fmt.Errorf("label lookup answered with errors")
	}
	names := make(map[string]string, len(out.Data.Nodes))
	for _, n := range out.Data.Nodes {
		if n != nil && n.ID != "" {
			names[n.ID] = n.Name
		}
	}
	return names, nil
}
