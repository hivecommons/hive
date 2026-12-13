package agent

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux"
)

const testPlanPublishPayload = `{"rfc":{"title":"RFC: thing","body":"why\n\n<!-- spek:publish name=thing artifact_id=hive/spec/thing target=github -->"},"plan":[{"id":"t1","title":"one","body":"do one","acceptance":["done"]},{"id":"t2","title":"two","body":"do two","acceptance":["done"],"depends_on":["t1"]}]}`

// TestStoreAndReadPublishRequestWithPlan pins the #23567 hand-over shape:
// a plan is stored canonically and survives the read back. The plan is
// data only; it never names a repo, branch or requester.
func TestStoreAndReadPublishRequestWithPlan(t *testing.T) {
	r, _, p := startedRuntime(t)
	p.calls = nil
	p.handler = realShellHandler
	if _, err := r.StorePublishRequest(testSessionID, "", testPublishName, []byte(testPlanPublishPayload), true); err != nil {
		t.Fatal(err)
	}
	req, err := r.ReadPublishRequest(testSessionID, "", testPublishName)
	if err != nil {
		t.Fatal(err)
	}
	if req.RFC.Title != "RFC: thing" || len(req.Children) != 0 || len(req.Plan) != 2 {
		t.Fatalf("read back %+v", req)
	}
	if req.Plan[0].ID != "t1" || req.Plan[0].Acceptance[0] != "done" ||
		req.Plan[1].DependsOn[0] != "t1" {
		t.Errorf("plan = %+v", req.Plan)
	}
}

// TestPublishRequestPlanAndChildrenAreRefused: the hand-over carries one
// shape or the other, never both, and structural plan errors are refused
// session-side before the file is written.
func TestPublishRequestPlanAndChildrenAreRefused(t *testing.T) {
	r, _, p := startedRuntime(t)
	p.handler = realShellHandler
	both := `{"rfc":{"title":"t","body":"b"},"children":[{"title":"c","body":"b"}],"plan":[{"id":"t1","title":"one","body":"b"}]}`
	if _, err := r.StorePublishRequest(testSessionID, "", testPublishName, []byte(both), true); err == nil ||
		!strings.Contains(err.Error(), "not both") {
		t.Errorf("plan plus children: %v", err)
	}
	for name, plan := range map[string]string{
		"duplicate id": `{"rfc":{"title":"t","body":"b"},"plan":[{"id":"t1","title":"one","body":"b","acceptance":["d"]},{"id":"t1","title":"two","body":"b","acceptance":["d"]}]}`,
		"dangling":     `{"rfc":{"title":"t","body":"b"},"plan":[{"id":"t1","title":"one","body":"b","acceptance":["d"],"depends_on":["nope"]}]}`,
		"cycle":        `{"rfc":{"title":"t","body":"b"},"plan":[{"id":"t1","title":"one","body":"b","acceptance":["d"],"depends_on":["t2"]},{"id":"t2","title":"two","body":"b","acceptance":["d"],"depends_on":["t1"]}]}`,
		"too many":     `{"rfc":{"title":"t","body":"b"},"plan":[` + strings.Repeat(`{"id":"t1","title":"one","body":"b","acceptance":["d"]},`, crux.UserSessionPublishMaxPlanTasks) + `{"id":"last","title":"last","body":"b","acceptance":["d"]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := r.StorePublishRequest(testSessionID, "", testPublishName, []byte(plan), true); err == nil {
				t.Errorf("invalid plan accepted")
			}
		})
	}
	if len(p.calls) != 0 {
		t.Errorf("a refused plan write reached the session shell: %+v", p.calls)
	}
}
