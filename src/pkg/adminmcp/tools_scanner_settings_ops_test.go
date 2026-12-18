package adminmcp

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func scannerSettingsTestProvider() *reviewSettingsProvider {
	return &reviewSettingsProvider{review: map[string]any{
		"autoscale": map[string]any{"min": 1, "max": 4},
	}}
}

func scannerSettingsPreview(t *testing.T, h *Handler, autoscale map[string]any) (WritePreview, string) {
	t.Helper()
	out, err := h.PreviewWrite(context.Background(), map[string]any{
		"operation": WriteOpScannerSettings,
		"args":      map[string]any{"autoscale": autoscale},
	})
	if err != nil {
		t.Fatal(err)
	}
	m := out.(map[string]any)
	return m["preview"].(WritePreview), m["confirmation_id"].(string)
}

func TestScannerSettingsEnablePreviewAndConfirm(t *testing.T) {
	path, err := SettingsReadPath(map[string]any{"section": "scanner"})
	if err != nil || path != "/api/config/scanner" {
		t.Fatalf("scanner settings read = %q, %v", path, err)
	}
	p := scannerSettingsTestProvider()
	p.onWrite = func(body any) {
		for key, value := range body.(map[string]any)["autoscale"].(map[string]any) {
			p.review["autoscale"].(map[string]any)[key] = value
		}
	}
	h := reviewSettingsHandler(p)
	preview, id := scannerSettingsPreview(t, h, map[string]any{"enabled": true})
	if preview.Request.Method != http.MethodPut || preview.Request.Path != path {
		t.Fatalf("request = %+v", preview.Request)
	}
	if got := compactJSON(preview.Request.Body); got != `{"autoscale":{"enabled":true}}` {
		t.Fatalf("preview body = %s", got)
	}
	if got := reviewSettingsChanges(t, preview); len(got) != 1 || got["autoscale.enabled"] != [2]string{"false", "true"} {
		t.Fatalf("changes = %v", got)
	}
	if !strings.HasPrefix(preview.WideningDisclosure, "Widening:") ||
		!strings.Contains(preview.WideningDisclosure, "This operation merges, approves and closes nothing itself.") {
		t.Fatalf("disclosure = %s", preview.WideningDisclosure)
	}
	if len(p.requests) != 0 {
		t.Fatal("preview wrote settings")
	}
	p.review["autoscale"].(map[string]any)["cooldown"] = "10m"
	out, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.requests) != 1 || compactJSON(p.requests[0].Body) != `{"autoscale":{"enabled":true}}` {
		t.Fatalf("writes = %+v", p.requests)
	}
	if got := compactJSON(out.(map[string]any)["after"]); got != `{"autoscale.enabled":true}` {
		t.Fatalf("read-back = %s", got)
	}
	if p.review["autoscale"].(map[string]any)["cooldown"] != "10m" {
		t.Fatal("confirm changed an unnamed field")
	}
}

func TestScannerSettingsMaxWidening(t *testing.T) {
	for _, tc := range []struct {
		name        string
		before, max int
		widening    bool
	}{
		{"lower ceiling", 4, 3, false},
		{"raise default ceiling", 0, 5, true},
		{"restore higher default", 3, 0, true},
		{"restore lower default", 5, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := scannerSettingsTestProvider()
			p.review["autoscale"].(map[string]any)["max"] = tc.before
			preview, _ := scannerSettingsPreview(t, reviewSettingsHandler(p), map[string]any{"max": tc.max})
			if got := strings.HasPrefix(preview.WideningDisclosure, "Widening:"); got != tc.widening {
				t.Fatalf("disclosure = %s", preview.WideningDisclosure)
			}
		})
	}
}

func TestScannerSettingsMinWideningAboveDefaultMax(t *testing.T) {
	p := scannerSettingsTestProvider()
	p.review["autoscale"].(map[string]any)["enabled"] = true
	preview, _ := scannerSettingsPreview(t, reviewSettingsHandler(p), map[string]any{"min": 5})
	if !strings.HasPrefix(preview.WideningDisclosure, "Widening:") ||
		!strings.Contains(preview.WideningDisclosure, "effective scanner ceiling rises from 4 to 5") {
		t.Fatalf("disclosure = %s", preview.WideningDisclosure)
	}
}

func TestScannerSettingsSkipsUnchangedFields(t *testing.T) {
	p := scannerSettingsTestProvider()
	h := reviewSettingsHandler(p)
	preview, _ := scannerSettingsPreview(t, h, map[string]any{"enabled": true, "max": 4})
	if got := compactJSON(preview.Request.Body); got != `{"autoscale":{"enabled":true}}` {
		t.Fatalf("body = %s", got)
	}
	if !strings.Contains(strings.Join(preview.Effects, "\n"), "No change") {
		t.Fatalf("unchanged field not explained: %v", preview.Effects)
	}
	if got := compactJSON(preview.Details["unchanged"]); got != `["autoscale.max"]` {
		t.Fatalf("unchanged = %s", got)
	}
	_, err := h.PreviewWrite(context.Background(), map[string]any{
		"operation": WriteOpScannerSettings,
		"args":      map[string]any{"autoscale": map[string]any{"max": 4}},
	})
	if err == nil || !strings.Contains(err.Error(), "no change") {
		t.Fatalf("no-op preview error = %v", err)
	}
}

func TestScannerSettingsRefusesStaleNamedFields(t *testing.T) {
	for _, field := range []string{"enabled", "max"} {
		t.Run(field, func(t *testing.T) {
			p := scannerSettingsTestProvider()
			h := reviewSettingsHandler(p)
			_, id := scannerSettingsPreview(t, h, map[string]any{"enabled": true, "max": 4})
			if field == "enabled" {
				p.review["autoscale"].(map[string]any)[field] = true
			} else {
				p.review["autoscale"].(map[string]any)[field] = 3
			}
			_, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id})
			if !errors.Is(err, ErrConfirmationStale) {
				t.Fatalf("confirm error = %v", err)
			}
			if len(p.requests) != 0 {
				t.Fatal("stale confirmation wrote settings")
			}
		})
	}
}

func TestScannerSettingsRefusesUnknownAndInvalidFields(t *testing.T) {
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"top-level typo", map[string]any{"autoscales": true}, `unsupported field "autoscales"`},
		{"nested typo", map[string]any{"autoscale": map[string]any{"maxx": 2}}, `unsupported field "maxx"`},
		{"null", map[string]any{"autoscale": map[string]any{"enabled": nil}}, "null is not accepted"},
		{"fractional max", map[string]any{"autoscale": map[string]any{"max": 1.5}}, "whole number"},
		{"empty", map[string]any{"autoscale": map[string]any{}}, "at least one"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := scannerSettingsTestProvider()
			_, err := reviewSettingsHandler(p).PreviewWrite(context.Background(), map[string]any{
				"operation": WriteOpScannerSettings,
				"args":      tc.args,
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("preview error = %v, want %q", err, tc.want)
			}
			if strings.Contains(tc.name, "typo") {
				allowed := []string{"autoscale"}
				if tc.name == "nested typo" {
					allowed = []string{"enabled", "min", "max", "target_backlog_per_scanner", "scale_up_cycles", "scale_down_cycles", "cooldown", "cpu_per_scanner", "mem_per_scanner_mb"}
				}
				for _, field := range allowed {
					if !strings.Contains(err.Error(), field) {
						t.Fatalf("refusal does not list %s: %v", field, err)
					}
				}
			}
			if p.reads != 0 || len(p.requests) != 0 {
				t.Fatal("invalid arguments reached the provider")
			}
		})
	}
}

func TestScannerSettingsPassesEveryField(t *testing.T) {
	p := scannerSettingsTestProvider()
	fields := map[string]any{
		"enabled": true, "min": 2, "max": 5, "target_backlog_per_scanner": 3,
		"scale_up_cycles": 4, "scale_down_cycles": 6, "cooldown": "10m",
		"cpu_per_scanner": 0.5, "mem_per_scanner_mb": 1024,
	}
	preview, _ := scannerSettingsPreview(t, reviewSettingsHandler(p), fields)
	if got, want := compactJSON(preview.Request.Body), compactJSON(map[string]any{"autoscale": fields}); got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
}
