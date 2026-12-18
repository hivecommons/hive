package adminmcp

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// claimProvider answers claims_list for one issue with the claim it holds.
type claimProvider struct {
	claim map[string]any
	args  map[string]any
}

func (p *claimProvider) Read(_ context.Context, tool string, args map[string]any) (any, error) {
	if tool != ToolClaimsList {
		return nil, nil
	}
	p.args = args
	if p.claim == nil {
		return map[string]any{"held": false}, nil
	}
	return map[string]any{"held": true, "claim": p.claim}, nil
}

func claimReleaseArgs() map[string]any {
	return map[string]any{"owner": "hivecommons", "repo": "hive", "number": 24407, "reason": "work merged in #24520"}
}

// hivecommons/hive#24823: the preview names the current holder, kind, since
// and expiry, and sends the forced DELETE the dashboard and hivectl send.
func TestItemClaimReleasePreviewNamesHolder(t *testing.T) {
	if _, ok := DefaultWriteRegistry().Get(WriteOpRepositoryItemClaimRelease); !ok {
		t.Fatalf("%s not registered", WriteOpRepositoryItemClaimRelease)
	}
	p := &claimProvider{claim: map[string]any{"repo": "hivecommons/hive", "issue": float64(24407), "holder": "kellyaa", "holder_id": "c-ee340f0fe05a", "kind": "contributor", "claimed_at": "2026-12-16T16:21:00Z", "expires_at": "2026-12-17T19:20:00Z"}}
	op := itemClaimReleaseOp{}
	pv, err := op.PreviewWithProvider(context.Background(), claimReleaseArgs(), p)
	if err != nil {
		t.Fatal(err)
	}
	if p.args["owner"] != "hivecommons" || p.args["repo"] != "hive" || p.args["number"] != 24407 {
		t.Fatalf("claims_list read args = %v, want the one issue", p.args)
	}
	if pv.Request.Method != http.MethodDelete || pv.Request.Path != "/api/claims/hivecommons/hive/24407" {
		t.Fatalf("request = %+v", pv.Request)
	}
	body, _ := pv.Request.Body.(map[string]any)
	if body["force"] != true || body["reason"] != "work merged in #24520" {
		t.Fatalf("request body = %v, want force with the reason", pv.Request.Body)
	}
	if pv.Details["holder"] != "kellyaa" || pv.Details["kind"] != "contributor" || pv.Details["since"] != "2026-12-16T16:21:00Z" || pv.Details["expires_at"] != "2026-12-17T19:20:00Z" {
		t.Fatalf("details = %v, want holder, kind, since and expiry", pv.Details)
	}
	if !strings.Contains(pv.Summary, "kellyaa") || !strings.Contains(strings.Join(pv.Effects, " "), "2026-12-17T19:20:00Z") {
		t.Fatalf("summary %q / effects %q do not name the holder and expiry", pv.Summary, pv.Effects)
	}

	// write_confirm refuses when the claim changed hands after the preview.
	before, err := op.ConfirmGuard(context.Background(), claimReleaseArgs(), p)
	if err != nil || before != pv.StateFingerprint {
		t.Fatalf("ConfirmGuard on an unchanged claim = %q, %v; want %q", before, err, pv.StateFingerprint)
	}
	p.claim = map[string]any{"holder": "andy", "kind": "human", "claimed_at": "2026-12-17T13:30:00Z", "expires_at": "2026-12-17T17:30:00Z"}
	if after, err := op.ConfirmGuard(context.Background(), claimReleaseArgs(), p); err != nil || after == pv.StateFingerprint {
		t.Fatalf("ConfirmGuard after a takeover = %q, %v; want a different fingerprint", after, err)
	}
	p.claim = nil
	if _, err := op.ConfirmGuard(context.Background(), claimReleaseArgs(), p); err == nil {
		t.Fatal("ConfirmGuard with no claim left must refuse")
	}
}

func TestItemClaimReleaseRefusesBadArgs(t *testing.T) {
	op := itemClaimReleaseOp{}
	p := &claimProvider{}
	if _, err := op.PreviewWithProvider(context.Background(), claimReleaseArgs(), p); err == nil || !strings.Contains(err.Error(), "nothing to release") {
		t.Fatalf("preview with no claim = %v, want nothing to release", err)
	}
	args := claimReleaseArgs()
	delete(args, "reason")
	if _, err := op.PreviewWithProvider(context.Background(), args, p); err == nil {
		t.Fatal("preview without a reason must refuse")
	}
	if _, err := ClaimsListReadPath(map[string]any{"owner": "o", "repo": "r"}); err == nil {
		t.Fatal("claims_list with owner and repo but no number must refuse")
	}
	if path, err := ClaimsListReadPath(map[string]any{"owner": "o", "repo": "r", "number": 7}); err != nil || path != "/api/claims/o/r/7" {
		t.Fatalf("claims_list one-claim path = %q, %v", path, err)
	}
	if path, err := ClaimsListReadPath(map[string]any{"limit": 5}); err != nil || !strings.HasPrefix(path, "/api/claims?") {
		t.Fatalf("claims_list list path = %q, %v", path, err)
	}
}
