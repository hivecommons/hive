package adminmcp

import (
	"context"
	"strings"
	"testing"
)

func clankerGrantProvider() *admissionProvider {
	p := newAdmissionProvider()
	p.hub["clanker_agent_roles"] = []any{"scanner"}
	p.hub["clanker_agent_grants"] = []any{
		map[string]any{"login": "alice", "role": "scanner", "max_runners": float64(2)},
		map[string]any{"login": "bob", "role": "scanner"},
	}
	return p
}

func TestClankerGrantPreviewMergesOneGrant(t *testing.T) {
	for _, tc := range []struct {
		name, body, disclosure string
		args                   map[string]any
	}{
		{"new grant", `{"clanker_agent_grants":[{"login":"alice","role":"scanner","max_runners":2},{"login":"bob","role":"scanner"},{"login":"carol","role":"scanner","max_runners":1}]}`, "Widening: carol may run",
			map[string]any{"login": " Carol ", "role": "Scanner", "granted": true, "max_runners": float64(1)}},
		{"raise a cap", `{"clanker_agent_grants":[{"login":"bob","role":"scanner"},{"login":"alice","role":"scanner","max_runners":3}]}`, "more scanner runners",
			map[string]any{"login": "alice", "role": "scanner", "granted": true, "max_runners": float64(3)}},
		{"add a cap", `{"clanker_agent_grants":[{"login":"alice","role":"scanner","max_runners":2},{"login":"bob","role":"scanner","max_runners":1}]}`, "No widening",
			map[string]any{"login": "bob", "role": "scanner", "granted": true, "max_runners": float64(1)}},
		{"remove", `{"clanker_agent_grants":[{"login":"bob","role":"scanner"}]}`, "No widening",
			map[string]any{"login": "alice", "role": "scanner", "granted": false}},
		{"permit a role", `{"clanker_agent_grants":[{"login":"alice","role":"scanner","max_runners":2},{"login":"bob","role":"scanner"},{"login":"alice","role":"quality"}],"clanker_agent_roles":["scanner","quality"]}`, "Widening: alice may run",
			map[string]any{"login": "alice", "role": "quality", "granted": true, "permit_role": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			preview, err := clankerGrantOp{}.PreviewWithProvider(context.Background(), tc.args, clankerGrantProvider())
			if err != nil {
				t.Fatal(err)
			}
			if got := compactJSON(preview.Request.Body); got != tc.body {
				t.Errorf("body = %s\nwant   %s", got, tc.body)
			}
			if !strings.Contains(preview.WideningDisclosure, tc.disclosure) {
				t.Errorf("disclosure = %q, want it to contain %q", preview.WideningDisclosure, tc.disclosure)
			}
		})
	}
}

func TestClankerGrantRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		args map[string]any
		want string
	}{
		"role not permitted": {map[string]any{"login": "alice", "role": "quality", "granted": true}, "permit_role"},
		"supervisor":         {map[string]any{"login": "alice", "role": "supervisor", "granted": true, "permit_role": true}, "never runnable"},
		"no change":          {map[string]any{"login": "alice", "role": "scanner", "granted": true}, "changes nothing"},
		"nothing to remove":  {map[string]any{"login": "carol", "role": "scanner", "granted": false}, "changes nothing"},
		"negative cap":       {map[string]any{"login": "alice", "role": "scanner", "granted": true, "max_runners": float64(-1)}, "max_runners"},
		"granted missing":    {map[string]any{"login": "alice", "role": "scanner"}, "granted must be"},
	} {
		_, err := clankerGrantOp{}.PreviewWithProvider(context.Background(), tc.args, clankerGrantProvider())
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}

func TestClankerGrantGuardSeesAChangedGrant(t *testing.T) {
	p := clankerGrantProvider()
	args := map[string]any{"login": "bob", "role": "scanner", "granted": false}
	preview, err := clankerGrantOp{}.PreviewWithProvider(context.Background(), args, p)
	if err != nil {
		t.Fatal(err)
	}
	same, err := clankerGrantOp{}.ConfirmGuard(context.Background(), args, p)
	if err != nil || same != preview.StateFingerprint {
		t.Fatalf("guard = %q, %v; want the preview's fingerprint", same, err)
	}
	p.hub["clanker_agent_grants"] = []any{}
	if moved, err := (clankerGrantOp{}).ConfirmGuard(context.Background(), args, p); err != nil || moved == same {
		t.Fatalf("guard = %q, %v; want a new fingerprint after the grants changed", moved, err)
	}
}
