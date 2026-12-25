package dashboard

import (
	"net/http"
	"slices"
	"testing"
)

// A publish may push .github/workflows/ changes only when the person asking
// is a hive owner. Both publish routes follow the same rule.
func TestSessionPublishPushesWorkflowsOnlyForOwner(t *testing.T) {
	for _, tc := range []struct {
		caller sessionCaller
		want   []bool
	}{
		{callerOwner, []bool{true}},
		{callerRW, []bool{false}},
	} {
		e, _, p := newPushTestEnv(t, publishOn())
		id := e.create(t, tc.caller, "spec")
		if rec := e.publishReq(t, tc.caller, id, pushOnlyBody(), nil); rec.Code != http.StatusCreated {
			t.Fatalf("/publish by %s = %d %s, want 201", tc.caller.user, rec.Code, rec.Body.String())
		}
		if !slices.Equal(p.workflows, tc.want) {
			t.Errorf("/publish by %s: workflows = %v, want %v", tc.caller.user, p.workflows, tc.want)
		}

		e2, _, rt := newPublishRequestEnv(t, publishOn())
		id = e2.create(t, tc.caller, "spec")
		if rec := e2.publishRequestReq(t, tc.caller, id, `{"name":"plan"}`); rec.Code != http.StatusCreated {
			t.Fatalf("/publish-request by %s = %d %s, want 201", tc.caller.user, rec.Code, rec.Body.String())
		}
		if !slices.Equal(rt.workflows, tc.want) {
			t.Errorf("/publish-request by %s: workflows = %v, want %v", tc.caller.user, rt.workflows, tc.want)
		}
	}
}
