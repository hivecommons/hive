package adminmcp

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

const dedupeFindingsOp = "scanner.dedupe_findings"

func dedupeFindingsProvider(on bool) *reviewSettingsProvider {
	p := &reviewSettingsProvider{review: map[string]any{
		"autoscale": map[string]any{}, "act_on_dedupe_findings": on,
	}}
	p.onWrite = func(body any) {
		p.review["act_on_dedupe_findings"] = body.(map[string]any)["act_on_dedupe_findings"]
	}
	return p
}

func TestScannerDedupeFindingsPreviewAndConfirm(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		p := dedupeFindingsProvider(!enabled)
		h := reviewSettingsHandler(p)
		preview, id := capPreview(t, h, dedupeFindingsOp, map[string]any{"enabled": enabled})
		if preview.Request.Method != http.MethodPut || preview.Request.Path != "/api/config/scanner" {
			t.Fatalf("request = %+v", preview.Request)
		}
		if got := strings.HasPrefix(preview.WideningDisclosure, "Widening:"); got != enabled {
			t.Fatalf("enabled=%v disclosure = %s", enabled, preview.WideningDisclosure)
		}
		if len(p.requests) != 0 {
			t.Fatal("preview wrote the setting")
		}
		out, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id})
		if err != nil {
			t.Fatal(err)
		}
		if len(p.requests) != 1 || compactJSON(p.requests[0].Body) != compactJSON(map[string]any{"act_on_dedupe_findings": enabled}) {
			t.Fatalf("writes = %+v", p.requests)
		}
		if got := compactJSON(out.(map[string]any)["after"]); got != compactJSON(map[string]any{"act_on_dedupe_findings": enabled}) {
			t.Fatalf("read-back = %s", got)
		}
	}
}

func TestScannerDedupeFindingsRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		args map[string]any
		want string
	}{
		"missing":     {map[string]any{}, "must be true or false"},
		"not a bool":  {map[string]any{"enabled": "yes"}, "must be true or false"},
		"unknown key": {map[string]any{"enabled": true, "path": "x"}, "unsupported field"},
		"no change":   {map[string]any{"enabled": false}, "no change"},
	} {
		p := dedupeFindingsProvider(false)
		_, err := reviewSettingsHandler(p).PreviewWrite(context.Background(), map[string]any{"operation": dedupeFindingsOp, "args": tc.args})
		if err == nil || !strings.Contains(err.Error(), tc.want) || len(p.requests) != 0 {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}

func TestScannerDedupeFindingsRefusesStalePreview(t *testing.T) {
	p := dedupeFindingsProvider(false)
	h := reviewSettingsHandler(p)
	_, id := capPreview(t, h, dedupeFindingsOp, map[string]any{"enabled": true})
	p.review["act_on_dedupe_findings"] = true
	if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); !errors.Is(err, ErrConfirmationStale) || len(p.requests) != 0 {
		t.Fatalf("stale confirm: err = %v, writes = %+v", err, p.requests)
	}
}
