package proxy

import (
	"io"
	"strings"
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
