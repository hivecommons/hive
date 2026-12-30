package proxy

import (
	"io"
	"strings"
	"sync/atomic"
	"testing"
)

// A lane cannot mint a merge train's branch name through the ref-creation
// paths the mode table allows (REST POST /git/refs, GraphQL createRef): the
// train's exemptions key on that prefix, so a hive-authored pull request
// opened from such a branch would be shielded from CI-failure kicks,
// escalation and the work lists for good (hivecommons/hive#28351).
// Everything else about a ref creation needs no lookup.
func TestLaneRefCreationRefusesATrainBranch(t *testing.T) {
	lp := prGuardProxy(pullHiveJSON, `[]`, nil)
	req := restReq("POST", "/repos/o/r/git/refs", `{"ref":"refs/heads/hive-train-pr/v6/10","sha":"abc"}`)
	reason, refused, _ := lp.laneRESTWriteRefusal(req, "scanner")
	if !refused || !strings.Contains(reason, "merge train") {
		t.Fatalf("refused = %v (%q), want the train refusal", refused, reason)
	}
	if fwd, _ := io.ReadAll(req.Body); string(fwd) != `{"ref":"refs/heads/hive-train-pr/v6/10","sha":"abc"}` {
		t.Fatalf("body not restored: %q", fwd)
	}
	// An ordinary branch is created without a single lookup.
	req = restReq("POST", "/repos/o/r/git/refs", `{"ref":"refs/heads/fix/10","sha":"abc"}`)
	if reason, refused, _ := lp.laneRESTWriteRefusal(req, "scanner"); refused {
		t.Fatalf("ordinary ref creation refused: %q", reason)
	}
	if lp.restCalls != 0 {
		t.Fatalf("an ordinary ref creation made %d lookups", lp.restCalls)
	}
	// The Gitea/Forgejo spelling of the same path, and a name that skips the
	// refs/heads/ qualifier, are refused too.
	for _, path := range []string{"/api/v1/repos/o/r/git/refs", "/api/v3/repos/o/r/git/refs/"} {
		if reason, refused, _ := lp.laneRESTWriteRefusal(restReq("POST", path, `{"ref":"hive-train-pr/v6/10","sha":"abc"}`), "scanner"); !refused || !strings.Contains(reason, "merge train") {
			t.Fatalf("%s: refused = %v (%q), want the train refusal", path, refused, reason)
		}
	}
	// A body the guard cannot read fails closed, and the hive's own calls
	// are exempt.
	if reason, refused, _ := lp.laneRESTWriteRefusal(restReq("POST", "/repos/o/r/git/refs", `{`), "scanner"); !refused || !strings.Contains(reason, "fails closed") {
		t.Fatalf("unreadable body: refused = %v (%q), want fail-closed", refused, reason)
	}
	if _, refused, _ := lp.laneRESTWriteRefusal(restReq("POST", "/repos/o/r/git/refs", `{"ref":"refs/heads/hive-train-pr/v6/10","sha":"abc"}`), internalCallerName); refused {
		t.Fatal("the hive's own ref creation was refused")
	}
}

// The mode table also allows branch and ref creation on Gitea, Forgejo and
// GitLab hosts, which never reach the GitHub-only lane write guard: the
// reserved train prefix is refused there by name alone, in every spelling
// those forges take the new branch's or ref's name in — including the forge
// /git/refs route and GitLab's commits endpoint, which mints the named
// branch (hivecommons/hive#28351).
func TestLaneForgeBranchCreationRefusesATrainBranch(t *testing.T) {
	lp := prGuardProxy(pullHiveJSON, `[]`, nil)
	refused := func(t *testing.T, method, path, body string) (string, bool) {
		t.Helper()
		reason, refused, _ := laneBranchCreateTrainRefusal(restReq(method, path, body))
		return reason, refused
	}
	for _, tc := range []struct {
		name, method, path, body string
	}{
		{"gitea json", "POST", "/api/v1/repos/o/r/branches", `{"new_branch_name":"hive-train-pr/v6/10","old_ref_name":"main"}`},
		{"bare spelling", "POST", "/repos/o/r/branches", `{"new_branch_name":"hive-train-pr/v6/10"}`},
		{"gitlab json", "POST", "/api/v4/projects/123/repository/branches", `{"branch":"hive-train-pr/v6/10","ref":"main"}`},
		{"gitlab query parameter", "POST", "/api/v4/projects/group%2Fproj/repository/branches?branch=hive-train-pr/v6/10", `{"ref":"main"}`},
		{"gitlab form body", "POST", "/api/v4/projects/123/repository/branches", `branch=hive-train-pr/v6/10&ref=main`},
		{"gitea form body", "POST", "/api/v1/repos/o/r/branches", `new_branch_name=hive-train-pr/v6/10`},
		// The forge spelling of the ref-creation path: the GitHub-only lane
		// write guard never runs on a non-GitHub host, so this guard must
		// take the /git/refs route itself (hivecommons/hive#28351).
		{"forge ref creation", "POST", "/api/v1/repos/o/r/git/refs", `{"ref":"refs/heads/hive-train-pr/v6/10","sha":"abc"}`},
		{"forge ref creation, bare spelling", "POST", "/repos/o/r/git/refs", `{"ref":"hive-train-pr/v6/10","sha":"abc"}`},
		// GitLab mints the named branch on its commits endpoint when it does
		// not exist yet (branch + start_branch).
		{"gitlab commits mint", "POST", "/api/v4/projects/123/repository/commits", `{"branch":"hive-train-pr/v6/10","start_branch":"main"}`},
	} {
		if reason, ok := refused(t, tc.method, tc.path, tc.body); !ok || !strings.Contains(reason, "merge train") {
			t.Fatalf("%s: refused = %v (%q), want the train refusal", tc.name, ok, reason)
		}
	}
	// The body the guard reads is restored, so the write forwards unchanged.
	req := restReq("POST", "/api/v1/repos/o/r/branches", `{"new_branch_name":"hive-train-pr/v6/10","old_ref_name":"main"}`)
	if _, ok, _ := laneBranchCreateTrainRefusal(req); !ok {
		t.Fatal("the train branch creation was not refused")
	}
	if fwd, _ := io.ReadAll(req.Body); string(fwd) != `{"new_branch_name":"hive-train-pr/v6/10","old_ref_name":"main"}` {
		t.Fatalf("body not restored: %q", fwd)
	}
	// An ordinary branch is created without a single lookup, on either
	// forge, and a read or another path is not the guard's to judge. The
	// branch-creation routes' ref field names the source the new branch is
	// cut from, not the name being minted, so even a train-named source
	// with an ordinary minted name is left alone — and a body that names
	// no branch at all fails closed rather than passing on its ref.
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/api/v1/repos/o/r/branches", `{"new_branch_name":"fix/10","old_ref_name":"main"}`},
		{"POST", "/api/v4/projects/123/repository/branches", `{"branch":"fix/10","ref":"main"}`},
		{"POST", "/api/v4/projects/123/repository/branches", `{"branch":"fix/10","ref":"hive-train-pr/v6/10"}`},
		{"POST", "/api/v1/repos/o/r/git/refs", `{"ref":"refs/heads/fix/10","sha":"abc"}`},
		{"POST", "/api/v4/projects/123/repository/commits", `{"branch":"fix/10","start_branch":"main"}`},
		{"GET", "/api/v1/repos/o/r/branches", ""},
		{"POST", "/api/v1/repos/o/r/branches/main", `{"new_branch_name":"hive-train-pr/v6/10"}`},
	} {
		if reason, ok := refused(t, tc.method, tc.path, tc.body); ok {
			t.Fatalf("%s %s: refused with %q, want it left alone", tc.method, tc.path, reason)
		}
	}
	if got := atomic.LoadInt32(&lp.restCalls); got != 0 {
		t.Fatalf("an ordinary branch creation made %d lookups", got)
	}
	// A body the guard cannot read a branch name from fails closed.
	if reason, ok := refused(t, "POST", "/api/v1/repos/o/r/branches", `{`); !ok || !strings.Contains(reason, "fails closed") {
		t.Fatalf("unreadable body: refused = %v (%q), want fail-closed", ok, reason)
	}
	if reason, ok := refused(t, "POST", "/api/v4/projects/123/repository/branches", `{"ref":"main"}`); !ok || !strings.Contains(reason, "fails closed") {
		t.Fatalf("nameless body: refused = %v (%q), want fail-closed", ok, reason)
	}
}

// The same refusal on the GraphQL createRef path, direct or through
// variables, with no lookup for an ordinary name (hivecommons/hive#28351).
func TestLaneGraphQLCreateRefRefusesATrainBranch(t *testing.T) {
	lp := prGuardProxy(pullHiveJSON, `[]`, nodeAnswer(prGuardNodes))
	train := `mutation{createRef(input:{repositoryId:"R_o_r",name:"refs/heads/hive-train-pr/v6/10",oid:"abc"}){clientMutationId}}`
	if reason := lp.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", guardGraphQLBody(train, nil)); !strings.Contains(reason, "merge train") {
		t.Fatalf("createRef of a train branch = %q, want it refused", reason)
	}
	aliased := `mutation($in:CreateRefInput!){c:createRef(input:$in){clientMutationId}}`
	vars := map[string]any{"in": map[string]any{"repositoryId": "R_o_r", "name": "hive-train-pr/v6/10", "oid": "abc"}}
	if reason := lp.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", guardGraphQLBody(aliased, vars)); !strings.Contains(reason, "merge train") {
		t.Fatalf("createRef of a train branch via variables = %q, want it refused", reason)
	}
	ordinary := `mutation{createRef(input:{repositoryId:"R_o_r",name:"refs/heads/fix/10",oid:"abc"}){clientMutationId}}`
	if reason := lp.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", guardGraphQLBody(ordinary, nil)); reason != "" {
		t.Fatalf("createRef of an ordinary branch = %q, want it allowed", reason)
	}
	if lp.restCalls != 0 || lp.graphQLCalls != 0 {
		t.Fatalf("an ordinary createRef made lookups: rest=%d graphql=%d", lp.restCalls, lp.graphQLCalls)
	}
	// A createRef whose name cannot be read fails closed.
	unreadable := `mutation{createRef(input:{repositoryId:"R_o_r",oid:"abc"}){clientMutationId}}`
	if reason := lp.laneGraphQLRefusal(restReq("POST", "/graphql", ""), "scanner", guardGraphQLBody(unreadable, nil)); !strings.Contains(reason, "fails closed") {
		t.Fatalf("createRef without a name = %q, want fail-closed", reason)
	}
	// The hive's own calls are exempt.
	if reason := lp.laneGraphQLRefusal(restReq("POST", "/graphql", ""), internalCallerName, guardGraphQLBody(train, nil)); reason != "" {
		t.Fatalf("the hive's own createRef was refused: %q", reason)
	}
}
