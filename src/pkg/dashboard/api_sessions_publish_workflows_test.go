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

// A shared session never gets the Workflows tier, even when the owner who
// created it publishes: every read-write user may type into it, so its branch
// is not the owner's word alone. Unsharing it before publishing does not
// change what could have been written while it was shared (#26983).
func TestSessionPublishNeverPushesWorkflowsForASharedSession(t *testing.T) {
	for _, tc := range []struct {
		name    string
		unshare bool
	}{
		{"shared", false},
		{"unshared before publishing", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _, p := newPushTestEnv(t, publishOn())
			id := e.createShared(t, callerOwner, "spec")
			if tc.unshare {
				e.do(t, callerOwner, "PATCH", "/api/sessions/"+id, map[string]any{"shared": false})
			}
			if rec := e.publishReq(t, callerOwner, id, pushOnlyBody(), nil); rec.Code != http.StatusCreated {
				t.Fatalf("/publish by the owner = %d %s, want 201", rec.Code, rec.Body.String())
			}
			if !slices.Equal(p.workflows, []bool{false}) {
				t.Errorf("/publish on a %s session: workflows = %v, want [false]", tc.name, p.workflows)
			}

			e2, _, rt := newPublishRequestEnv(t, publishOn())
			id = e2.createShared(t, callerOwner, "spec")
			if tc.unshare {
				e2.do(t, callerOwner, "PATCH", "/api/sessions/"+id, map[string]any{"shared": false})
			}
			if rec := e2.publishRequestReq(t, callerOwner, id, `{"name":"plan"}`); rec.Code != http.StatusCreated {
				t.Fatalf("/publish-request by the owner = %d %s, want 201", rec.Code, rec.Body.String())
			}
			if !slices.Equal(rt.workflows, []bool{false}) {
				t.Errorf("/publish-request on a %s session: workflows = %v, want [false]", tc.name, rt.workflows)
			}
		})
	}
}
