package adminmcp

import (
	"context"
	"net/http"
	"testing"
)

func TestUpgradePauseOpsPreviewAndConfirm(t *testing.T) {
	for _, tc := range []struct {
		op, method, body string
		args             map[string]any
	}{
		{WriteOpUpgradePause, http.MethodPut, `{"minutes":120}`, map[string]any{"minutes": float64(120)}},
		{WriteOpUpgradeResume, http.MethodDelete, "null", map[string]any{}},
	} {
		p := &writeProvider{}
		h := NewHandler(p, WithWritesEnabled(true))
		preview, id := capPreview(t, h, tc.op, tc.args)
		if len(p.requests) != 0 || isWidening(preview) {
			t.Fatalf("%s: preview wrote %v, disclosure %q", tc.op, p.requests, preview.WideningDisclosure)
		}
		if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); err != nil {
			t.Fatalf("%s: confirm: %v", tc.op, err)
		}
		if len(p.requests) != 1 || p.requests[0].Method != tc.method || p.requests[0].Path != "/api/upgrade-pause" || compactJSON(p.requests[0].Body) != tc.body {
			t.Fatalf("%s: requests = %+v", tc.op, p.requests)
		}
	}
}

func TestUpgradePauseOpRefusesBadLengths(t *testing.T) {
	for _, args := range []map[string]any{{}, {"minutes": float64(0)}, {"minutes": float64(-5)}, {"minutes": float64(10081)}, {"minutes": 1.5}, {"minutes": float64(60), "hive": "other"}} {
		if _, err := (upgradePauseOp{}).Preview(context.Background(), args); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}
