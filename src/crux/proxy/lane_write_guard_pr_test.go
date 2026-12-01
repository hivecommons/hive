package proxy

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	hiveAppLogin = "hive-app[bot]"
	// REST answers for GET pulls/7.
	pullPersonJSON = `{"number":7,"user":{"login":"andy","type":"User"},"labels":[],"head":{"ref":"andy-fix"},"base":{"ref":"main","repo":{"full_name":"o/r","default_branch":"main"}}}`
	pullExemptJSON = `{"number":7,"user":{"login":"andy","type":"User"},"labels":[{"name":"merge-method/merge"}],"head":{"ref":"andy-fix"},"base":{"ref":"main","repo":{"full_name":"o/r","default_branch":"main"}}}`
	pullHiveJSON   = `{"number":7,"user":{"login":"hive-app[bot]","type":"Bot"},"labels":[],"head":{"ref":"scanner/fix"},"base":{"ref":"main","repo":{"full_name":"o/r","default_branch":"main"}}}`
	// A hive PR stacked on the head of another PR (base "feature").
	pullStackedJSON = `{"number":7,"user":{"login":"hive-app[bot]","type":"Bot"},"labels":[],"head":{"ref":"scanner/fix"},"base":{"ref":"feature","repo":{"full_name":"o/r","default_branch":"main"}}}`
	hivePRListJSON  = `[{"number":8,"user":{"login":"hive-app[bot]","type":"Bot"},"labels":[]}]`
)

// prGuardProxy is a label-guard test proxy that knows the hive App login.
func prGuardProxy(pull, prs string, nodes func([]string) string) *labelGuardProxy {
	lp := newLabelGuardProxy(pull, prs, nodes)
	lp.SetReviewThreadGuard(ReviewThreadGuard{HiveLogins: func() []string { return []string{hiveAppLogin} }})
	return lp
}

func TestLaneRESTRetargetBase(t *testing.T) {
	for _, tc := range []struct {
		name, path, body, pull, prs string
		refused                     bool
	}{
		{"person", "/repos/o/r/pulls/7", `{"base":"feature"}`, pullHiveJSON, personPRJSON, true},
		{"qualified", "/api/v3/repos/o/r/pulls/7", `{"base":"refs/heads/feature"}`, pullHiveJSON, personPRJSON, true},
		{"ambiguous", "/api/v1/repos/o/r/pulls/7", `{"base":"heads/feature"}`, pullHiveJSON, personPRJSON, true},
		{"case varied", "/api/v1/repos/o/r/pulls/7", `{"Base":"feature"}`, pullHiveJSON, personPRJSON, true},
		{"case varied duplicate", "/api/v1/repos/o/r/pulls/7", `{"base":"main","BASE":"feature"}`, pullHiveJSON, `[]`, true},
		{"exempt", "/repos/o/r/pulls/7", `{"base":"feature"}`, pullHiveJSON, exemptPRJSON, false},
		{"hive", "/repos/o/r/pulls/7", `{"base":"feature"}`, pullHiveJSON, hivePRListJSON, false},
		{"unoccupied", "/repos/o/r/pulls/7", `{"base":"feature"}`, pullHiveJSON, `[]`, false},
		{"default", "/repos/o/r/pulls/7", `{"base":"refs/heads/main"}`, pullHiveJSON, personPRJSON, false},
		{"title only", "/repos/o/r/pulls/7", `{"title":"new"}`, `{}`, personPRJSON, false},
		{"duplicate", "/repos/o/r/pulls/7", `{"base":"feature","base":"main"}`, pullHiveJSON, `[]`, true},
		{"invalid base", "/repos/o/r/pulls/7", `{"base":null}`, pullHiveJSON, `[]`, true},
		{"missing repository", "/repos/o/r/pulls/7", `{"base":"feature"}`, `{"number":7,"user":{"login":"h"}}`, `[]`, true},
		{"invalid body", "/repos/o/r/pulls/7", `{`, pullHiveJSON, `[]`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lp := prGuardProxy(tc.pull, tc.prs, nil)
			req := restReq("PATCH", tc.path, tc.body)
			reason, refused, _ := lp.laneRESTWriteRefusal(req, "scanner")
			if refused != tc.refused {
				t.Fatalf("refused = %v (%q), want %v", refused, reason, tc.refused)
			}
			body, err := io.ReadAll(req.Body)
			if err != nil || string(body) != tc.body {
				t.Fatalf("forwarded body = %q, err = %v", body, err)
			}
			if tc.name == "default" && atomic.LoadInt32(&lp.restCalls) != 1 {
				t.Fatalf("default base made %d lookups", lp.restCalls)
			}
		})
	}
	t.Run("lookup failure", func(t *testing.T) {
		p := newTestProxy()
		p.referenceLookup = func(string, string) ([]byte, error) { return nil, errors.New("offline") }
		if reason, refused, _ := p.laneRESTWriteRefusal(restReq("PATCH", "/repos/o/r/pulls/7", `{"base":"feature"}`), "scanner"); !refused || !strings.Contains(reason, "offline") {
			t.Fatalf("got %v %q", refused, reason)
		}
	})
}

func TestLaneGraphQLRetargetBase(t *testing.T) {
	for _, tc := range []struct {
		name, query, prs string
		vars             map[string]any
		refused          bool
	}{
		{"person", `mutation{updatePullRequest(input:{pullRequestId:"PR_hive",baseRefName:"feature"}){clientMutationId}}`, personPRJSON, nil, true},
		{"variable and alias", `mutation($in:UpdatePullRequestInput!){u:updatePullRequest(input:$in){clientMutationId}}`, personPRJSON, map[string]any{"in": map[string]any{"pullRequestId": "PR_hive", "baseRefName": "refs/heads/feature"}}, true},
		{"ambiguous", `mutation{updatePullRequest(input:{pullRequestId:"PR_hive",baseRefName:"heads/feature"}){clientMutationId}}`, personPRJSON, nil, true},
		{"exempt", `mutation{updatePullRequest(input:{pullRequestId:"PR_hive",baseRefName:"feature"}){clientMutationId}}`, exemptPRJSON, nil, false},
		{"hive", `mutation{updatePullRequest(input:{pullRequestId:"PR_hive",baseRefName:"feature"}){clientMutationId}}`, hivePRListJSON, nil, false},
		{"default", `mutation{updatePullRequest(input:{pullRequestId:"PR_hive",baseRefName:"main"}){clientMutationId}}`, personPRJSON, nil, false},
		{"title", `mutation{updatePullRequest(input:{pullRequestId:"PR_hive",title:"t"}){clientMutationId}}`, personPRJSON, nil, false},
		{"unresolved", `mutation{updatePullRequest(input:{pullRequestId:"PR_gone",baseRefName:"feature"}){clientMutationId}}`, `[]`, nil, true},
		{"wrong type", `mutation{updatePullRequest(input:{pullRequestId:"LA_bug",baseRefName:"feature"}){clientMutationId}}`, `[]`, nil, true},
		{"invalid base", `mutation{updatePullRequest(input:{pullRequestId:"PR_hive",baseRefName:null}){clientMutationId}}`, `[]`, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lp := prGuardProxy(pullHiveJSON, tc.prs, nodeAnswer(prGuardNodes))
			reason := lp.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", guardGraphQLBody(tc.query, tc.vars))
			if (reason != "") != tc.refused {
				t.Fatalf("reason = %q, want refused %v", reason, tc.refused)
			}
			if tc.name == "default" && atomic.LoadInt32(&lp.restCalls) != 0 {
				t.Fatalf("default base made %d REST lookups", lp.restCalls)
			}
		})
	}
	t.Run("node lookup failure", func(t *testing.T) {
		p := newTestProxy()
		p.graphQLLookup = func(string, string, []byte) ([]byte, error) { return nil, errors.New("offline") }
		body := guardGraphQLBody(`mutation{updatePullRequest(input:{pullRequestId:"PR_hive",baseRefName:"feature"}){clientMutationId}}`, nil)
		if reason := p.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", body); !strings.Contains(reason, "offline") {
			t.Fatalf("reason = %q", reason)
		}
	})
	t.Run("missing default branch", func(t *testing.T) {
		nodes := map[string]string{"PR_no_default": `{"__typename":"PullRequest","id":"PR_no_default","baseRepository":{"nameWithOwner":"o/r"}}`}
		lp := prGuardProxy(pullHiveJSON, `[]`, nodeAnswer(nodes))
		body := guardGraphQLBody(`mutation{updatePullRequest(input:{pullRequestId:"PR_no_default",baseRefName:"feature"}){clientMutationId}}`, nil)
		if reason := lp.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", body); !strings.Contains(reason, "default branch") {
			t.Fatalf("reason = %q", reason)
		}
	})
	t.Run("branch lookup failure", func(t *testing.T) {
		lp := prGuardProxy(pullHiveJSON, `[]`, nodeAnswer(prGuardNodes))
		lp.referenceLookup = func(string, string) ([]byte, error) { return nil, errors.New("offline") }
		body := guardGraphQLBody(`mutation{updatePullRequest(input:{pullRequestId:"PR_hive",baseRefName:"feature"}){clientMutationId}}`, nil)
		if reason := lp.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", body); !strings.Contains(reason, "offline") {
			t.Fatalf("reason = %q", reason)
		}
	})
}

// A lane update-branch on a PR a person opened is refused; on the hive's
// own PR or an exempt one it passes (#20632).
func TestLaneRESTUpdateBranchPersonPR(t *testing.T) {
	cases := []struct {
		name, path, pull string
		refused          bool
	}{
		{"person's PR", "/repos/o/r/pulls/7/update-branch", pullPersonJSON, true},
		{"person's PR, GHE path", "/api/v3/repos/o/r/pulls/7/update-branch", pullPersonJSON, true},
		{"person's PR, /api/v1 path", "/api/v1/repos/o/r/pulls/7/update-branch", pullPersonJSON, true},
		{"exempt person's PR", "/repos/o/r/pulls/7/update-branch", pullExemptJSON, false},
		{"hive's PR", "/repos/o/r/pulls/7/update-branch", pullHiveJSON, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lp := prGuardProxy(tc.pull, `[]`, nil)
			reason, refused, _ := lp.laneRESTWriteRefusal(restReq("PUT", tc.path, `{"expected_head_sha":"abc"}`), "scanner")
			if refused != tc.refused {
				t.Fatalf("refused = %v (%q), want %v", refused, reason, tc.refused)
			}
			if refused && (laneWriteDenyCode(reason) != DenyReasonPushPersonPR || !strings.Contains(reason, "#7") || !strings.Contains(reason, "refs/heads/andy-fix")) {
				t.Fatalf("reason = %q, want a push_person_pr refusal naming #7 and its head", reason)
			}
			if _, refused, _ := lp.laneRESTWriteRefusal(restReq("PUT", tc.path, ""), internalCallerName); refused {
				t.Fatal("the hive's own update-branch must not be refused")
			}
		})
	}
	for name, lookup := range map[string]func(string, string) ([]byte, error){
		"error":      func(string, string) ([]byte, error) { return nil, errors.New("GitHub answered 502") },
		"unreadable": func(string, string) ([]byte, error) { return []byte(`{`), nil },
		"no author":  func(string, string) ([]byte, error) { return []byte(`{"number":7}`), nil },
	} {
		t.Run("lookup "+name, func(t *testing.T) {
			p := newTestProxy()
			p.referenceLookup = lookup
			reason, refused, _ := p.laneRESTWriteRefusal(restReq("PUT", "/repos/o/r/pulls/7/update-branch", ""), "scanner")
			if !refused || !strings.Contains(reason, "could not confirm") || laneWriteDenyCode(reason) != DenyReasonPushPersonPR {
				t.Fatalf("got %v %q, want a fail-closed refusal", refused, reason)
			}
		})
	}
}

// REST PUT pulls/N/merge (refused outright by rules_deny.go too) refuses a
// PR whose base is a person's PR head; a default-branch base is not looked
// up (#20635).
func TestLaneRESTMergeStackedOnPersonPR(t *testing.T) {
	cases := []struct {
		name, pull, prs string
		refused         bool
		lookups         int32
	}{
		{"default-branch base", pullPersonJSON, personPRJSON, false, 1},
		// The PR, the base repository (canonical slug, #20629), its PR list.
		{"base is a person's PR head", pullStackedJSON, personPRJSON, true, 3},
		{"base is a hive PR head", pullStackedJSON, hivePRListJSON, false, 3},
		{"base is a branch with no PR", pullStackedJSON, `[]`, false, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lp := prGuardProxy(tc.pull, tc.prs, nil)
			reason, refused, _ := lp.laneRESTWriteRefusal(restReq("PUT", "/repos/o/r/pulls/7/merge", `{}`), "scanner")
			if refused != tc.refused {
				t.Fatalf("refused = %v (%q), want %v", refused, reason, tc.refused)
			}
			if refused && (laneWriteDenyCode(reason) != DenyReasonPushPersonPR || !strings.Contains(reason, "refs/heads/feature") || !strings.Contains(reason, "#42")) {
				t.Fatalf("reason = %q, want a refusal naming the base and #42", reason)
			}
			if got := atomic.LoadInt32(&lp.restCalls); got != tc.lookups {
				t.Fatalf("lookups = %d, want %d", got, tc.lookups)
			}
		})
	}
	t.Run("PR without a default branch fails closed", func(t *testing.T) {
		lp := prGuardProxy(`{"number":7,"user":{"login":"x","type":"User"},"base":{"ref":"feature","repo":{"full_name":"o/r"}}}`, `[]`, nil)
		if reason, refused, _ := lp.laneRESTWriteRefusal(restReq("PUT", "/repos/o/r/pulls/7/merge", ""), "scanner"); !refused || !strings.Contains(reason, "could not confirm") {
			t.Fatalf("got %v %q, want a fail-closed refusal", refused, reason)
		}
	})
	t.Run("PR lookup fails", func(t *testing.T) {
		p := newTestProxy()
		p.referenceLookup = func(string, string) ([]byte, error) { return nil, errors.New("GitHub answered 502") }
		if reason, refused, _ := p.laneRESTWriteRefusal(restReq("PUT", "/repos/o/r/pulls/7/merge", ""), "scanner"); !refused || !strings.Contains(reason, "502") {
			t.Fatalf("got %v %q, want a fail-closed refusal", refused, reason)
		}
	})
}

var prGuardNodes = map[string]string{
	"PR_person":  `{"__typename":"PullRequest","id":"PR_person","number":7,"author":{"__typename":"User","login":"andy"},"headRefName":"andy-fix","baseRefName":"main","repository":{"nameWithOwner":"o/r"},"baseRepository":{"nameWithOwner":"o/r","defaultBranchRef":{"name":"main"}},"labels":{"totalCount":0,"nodes":[]}}`,
	"PR_exempt":  `{"__typename":"PullRequest","id":"PR_exempt","number":7,"author":{"__typename":"User","login":"andy"},"headRefName":"andy-fix","baseRefName":"main","repository":{"nameWithOwner":"o/r"},"baseRepository":{"nameWithOwner":"o/r","defaultBranchRef":{"name":"main"}},"labels":{"totalCount":1,"nodes":[{"name":"merge-method/merge"}]}}`,
	"PR_hive":    `{"__typename":"PullRequest","id":"PR_hive","number":9,"author":{"__typename":"Bot","login":"hive-app"},"headRefName":"scanner/fix","baseRefName":"main","repository":{"nameWithOwner":"o/r"},"baseRepository":{"nameWithOwner":"o/r","defaultBranchRef":{"name":"main"}},"labels":{"totalCount":0,"nodes":[]}}`,
	"PR_stacked": `{"__typename":"PullRequest","id":"PR_stacked","number":9,"author":{"__typename":"Bot","login":"hive-app"},"headRefName":"scanner/fix","baseRefName":"feature","repository":{"nameWithOwner":"o/r"},"baseRepository":{"nameWithOwner":"o/r","defaultBranchRef":{"name":"main"}},"labels":{"totalCount":0,"nodes":[]}}`,
	"PR_many":    `{"__typename":"PullRequest","id":"PR_many","number":7,"author":{"__typename":"User","login":"andy"},"headRefName":"andy-fix","baseRefName":"main","repository":{"nameWithOwner":"o/r"},"baseRepository":{"nameWithOwner":"o/r","defaultBranchRef":{"name":"main"}},"labels":{"totalCount":101,"nodes":[]}}`,
	"PR_ghost":   `{"__typename":"PullRequest","id":"PR_ghost","number":7,"author":null,"headRefName":"andy-fix","baseRefName":"main","repository":{"nameWithOwner":"o/r"},"baseRepository":{"nameWithOwner":"o/r","defaultBranchRef":{"name":"main"}},"labels":{"totalCount":0,"nodes":[]}}`,
	"LA_bug":     `{"__typename":"Label","id":"LA_bug","name":"kind/bug"}`,
}

// GraphQL updatePullRequestBranch is held to the rule on the PR itself
// (#20632); mergePullRequest and enablePullRequestAutoMerge on the PR's
// base (#20635). Node ids are resolved, and an unresolved one refuses.
func TestLaneGraphQLPRBranchWrites(t *testing.T) {
	cases := []struct {
		name  string
		query string
		vars  map[string]any
		prs   string // the PR list for the base branch
		code  string // "" = allowed
	}{
		{"update-branch on a person's PR", `mutation{updatePullRequestBranch(input:{pullRequestId:"PR_person"}){clientMutationId}}`, nil, `[]`, DenyReasonPushPersonPR},
		{"update-branch via variables", `mutation($in:UpdatePullRequestBranchInput!){updatePullRequestBranch(input:$in){clientMutationId}}`,
			map[string]any{"in": map[string]any{"pullRequestId": "PR_person", "updateMethod": "MERGE"}}, `[]`, DenyReasonPushPersonPR},
		{"aliased update-branch", `mutation{u: updatePullRequestBranch(input:{pullRequestId:"PR_person"}){clientMutationId}}`, nil, `[]`, DenyReasonPushPersonPR},
		{"update-branch on an exempt PR", `mutation{updatePullRequestBranch(input:{pullRequestId:"PR_exempt"}){clientMutationId}}`, nil, `[]`, ""},
		{"update-branch on the hive's PR", `mutation{updatePullRequestBranch(input:{pullRequestId:"PR_hive"}){clientMutationId}}`, nil, `[]`, ""},
		{"update-branch, too many labels to read", `mutation{updatePullRequestBranch(input:{pullRequestId:"PR_many"}){clientMutationId}}`, nil, `[]`, DenyReasonPushPersonPR},
		{"update-branch, author unreadable", `mutation{updatePullRequestBranch(input:{pullRequestId:"PR_ghost"}){clientMutationId}}`, nil, `[]`, DenyReasonPushPersonPR},
		{"update-branch, not a PR", `mutation{updatePullRequestBranch(input:{pullRequestId:"LA_bug"}){clientMutationId}}`, nil, `[]`, DenyReasonPushPersonPR},
		{"update-branch, unresolved", `mutation{updatePullRequestBranch(input:{pullRequestId:"PR_gone"}){clientMutationId}}`, nil, `[]`, DenyReasonPushPersonPR},
		{"update-branch without an id", `mutation{updatePullRequestBranch(input:{}){clientMutationId}}`, nil, `[]`, DenyReasonPushPersonPR},
		{"merge stacked on a person's PR", `mutation{mergePullRequest(input:{pullRequestId:"PR_stacked"}){clientMutationId}}`, nil, personPRJSON, DenyReasonPushPersonPR},
		{"auto-merge stacked on a person's PR", `mutation{enablePullRequestAutoMerge(input:{pullRequestId:"PR_stacked"}){clientMutationId}}`, nil, personPRJSON, DenyReasonPushPersonPR},
		{"merge via variables", `mutation($in:MergePullRequestInput!){mergePullRequest(input:$in){clientMutationId}}`,
			map[string]any{"in": map[string]any{"pullRequestId": "PR_stacked"}}, personPRJSON, DenyReasonPushPersonPR},
		{"merge stacked on a hive PR", `mutation{mergePullRequest(input:{pullRequestId:"PR_stacked"}){clientMutationId}}`, nil, hivePRListJSON, ""},
		{"merge into the default branch", `mutation{mergePullRequest(input:{pullRequestId:"PR_person"}){clientMutationId}}`, nil, personPRJSON, ""},
		{"merge, base unresolved", `mutation{mergePullRequest(input:{pullRequestId:"LA_bug"}){clientMutationId}}`, nil, `[]`, DenyReasonPushPersonPR},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lp := prGuardProxy(`[]`, tc.prs, nodeAnswer(prGuardNodes))
			reason := lp.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", guardGraphQLBody(tc.query, tc.vars))
			got := ""
			if reason != "" {
				got = laneWriteDenyCode(reason)
			}
			if got != tc.code {
				t.Fatalf("code = %q (%q), want %q", got, reason, tc.code)
			}
			if tc.code == "" && strings.Contains(tc.name, "default branch") && atomic.LoadInt32(&lp.restCalls) != 0 {
				t.Fatalf("a default-branch base made %d PR lookups", lp.restCalls)
			}
			if lp.laneGraphQLRefusal(restReq("POST", "/graphql", ""), internalCallerName, guardGraphQLBody(tc.query, tc.vars)) != "" {
				t.Fatal("the hive's own mutation must not be refused")
			}
		})
	}
	t.Run("node lookup fails", func(t *testing.T) {
		p := newTestProxy()
		p.graphQLLookup = func(string, string, []byte) ([]byte, error) { return nil, errors.New("GitHub answered 502") }
		body := guardGraphQLBody(`mutation{mergePullRequest(input:{pullRequestId:"PR_stacked"}){clientMutationId}}`, nil)
		if reason := p.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", body); !strings.Contains(reason, "could not confirm") || !strings.Contains(reason, "502") {
			t.Fatalf("reason = %q, want a fail-closed refusal", reason)
		}
	})
	t.Run("PR list lookup fails", func(t *testing.T) {
		lp := prGuardProxy(`[]`, `[]`, nodeAnswer(prGuardNodes))
		lp.referenceLookup = func(string, string) ([]byte, error) { return nil, errors.New("GitHub answered 502") }
		body := guardGraphQLBody(`mutation{enablePullRequestAutoMerge(input:{pullRequestId:"PR_stacked"}){clientMutationId}}`, nil)
		if reason := lp.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", body); !strings.Contains(reason, "could not confirm") {
			t.Fatalf("reason = %q, want a fail-closed refusal", reason)
		}
	})
}

// A GraphQL Bot author answers without REST's "[bot]" suffix; the guard
// adds it so the hive's App login matches either way.
func TestGraphQLNodePullRequestBotLogin(t *testing.T) {
	for raw, want := range map[string]string{
		`{"__typename":"PullRequest","number":1,"author":{"__typename":"Bot","login":"hive-app"},"labels":{"totalCount":0,"nodes":[]}}`:      "hive-app[bot]",
		`{"__typename":"PullRequest","number":1,"author":{"__typename":"Bot","login":"hive-app[bot]"},"labels":{"totalCount":0,"nodes":[]}}`: "hive-app[bot]",
		`{"__typename":"PullRequest","number":1,"author":{"__typename":"User","login":"andy"},"labels":{"totalCount":0,"nodes":[]}}`:         "andy",
	} {
		var n graphQLNode
		if err := json.Unmarshal([]byte(raw), &n); err != nil {
			t.Fatal(err)
		}
		pr, ok := n.pullRequest()
		if !ok || pr.User.Login != want {
			t.Errorf("pullRequest(%s) = %+v, %v; want login %q", raw, pr, ok, want)
		}
	}
}

// On an exempt person's PR head, a lane may add commits only by a checked
// push or createCommitOnBranch: GraphQL ref moves and merges into it could
// point it at commits authored as the person, so they are refused; a delete
// adds no commit and passes (#20636).
func TestLaneGraphQLRefMovesOntoExemptPersonPR(t *testing.T) {
	nodes := map[string]string{}
	for k, v := range guardNodes {
		nodes[k] = v
	}
	for k, v := range prGuardNodes {
		nodes[k] = v
	}
	// PR_stacked's base is "feature"; serve the exempt list for every head.
	cases := []struct {
		name    string
		query   string
		refused bool
	}{
		{"updateRef", `mutation{updateRef(input:{refId:"REF_x",oid:"abc"}){clientMutationId}}`, true},
		{"updateRefs", `mutation{updateRefs(input:{repositoryId:"R_o_r",refUpdates:[{name:"refs/heads/x",afterOid:"abc"}]}){clientMutationId}}`, true},
		{"mergeBranch into it", `mutation{mergeBranch(input:{repositoryId:"R_o_r",base:"x",head:"forged"}){clientMutationId}}`, true},
		{"mergePullRequest into it", `mutation{mergePullRequest(input:{pullRequestId:"PR_stacked"}){clientMutationId}}`, true},
		{"enqueuePullRequest into it", `mutation{enqueuePullRequest(input:{pullRequestId:"PR_stacked"}){clientMutationId}}`, true},
		{"deleteRef then updateRef of the same ref", `mutation{a: deleteRef(input:{refId:"REF_x"}){clientMutationId} b: updateRef(input:{refId:"REF_x",oid:"abc"}){clientMutationId}}`, true},
		{"deleteRef", `mutation{deleteRef(input:{refId:"REF_x"}){clientMutationId}}`, false},
		{"createCommitOnBranch", `mutation{createCommitOnBranch(input:{branch:{repositoryNameWithOwner:"o/r",branchName:"x"},expectedHeadOid:"abc",message:{headline:"h"}}){clientMutationId}}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lp := prGuardProxy(`[]`, exemptPRJSON, nodeAnswer(nodes))
			reason := lp.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", guardGraphQLBody(tc.query, nil))
			if (reason != "") != tc.refused {
				t.Fatalf("reason = %q, refused want %v", reason, tc.refused)
			}
			if tc.refused && (laneWriteDenyCode(reason) != DenyReasonPushPersonPR || !strings.Contains(reason, "#42") || !strings.Contains(reason, mergeMethodMergeLabel)) {
				t.Fatalf("reason = %q, want a push_person_pr refusal naming #42 and the label", reason)
			}
		})
	}
	// The same moves onto a hive PR's head pass.
	lp := prGuardProxy(`[]`, hivePRListJSON, nodeAnswer(nodes))
	if reason := lp.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", guardGraphQLBody(`mutation{updateRef(input:{refId:"REF_x",oid:"abc"}){clientMutationId}}`, nil)); reason != "" {
		t.Fatalf("updateRef onto a hive PR head refused: %q", reason)
	}
}

// update-branch has a Gitea/Forgejo spelling, POST pulls/N/update.
func TestLaneRESTUpdateBranchForgeSpelling(t *testing.T) {
	lp := prGuardProxy(pullPersonJSON, `[]`, nil)
	for _, path := range []string{"/repos/o/r/pulls/7/update", "/api/v1/repos/o/r/pulls/7/update", "/api/v1/repos/o/r/pulls/7/update-branch"} {
		if reason, refused, _ := lp.laneRESTWriteRefusal(restReq("POST", path, ""), "scanner"); !refused || !strings.Contains(reason, "#7") {
			t.Fatalf("POST %s: got %v %q, want a refusal naming #7", path, refused, reason)
		}
	}
}
