package adminmcp

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func foragerLaunchTestProvider(on bool) *reviewSettingsProvider {
	p := &reviewSettingsProvider{review: map[string]any{"port": 8080, "forager_launch": on}}
	p.onWrite = func(body any) {
		p.review["forager_launch"] = body.(map[string]any)["forager_launch"].(bool)
	}
	return p
}

func foragerLaunchPreview(t *testing.T, h *Handler, args map[string]any) (WritePreview, string) {
	t.Helper()
	out, err := h.PreviewWrite(context.Background(), map[string]any{"operation": WriteOpDashboardForagerLaunch, "args": args})
	if err != nil {
		t.Fatalf("preview %v: %v", args, err)
	}
	m := out.(map[string]any)
	return m["preview"].(WritePreview), m["confirmation_id"].(string)
}

func TestForagerLaunchOpRegistered(t *testing.T) {
	if _, ok := DefaultWriteRegistry().Get(WriteOpDashboardForagerLaunch); !ok {
		t.Fatalf("%s is not registered", WriteOpDashboardForagerLaunch)
	}
	desc := foragerLaunchOp{}.Description()
	for _, want := range []string{"/api/config/dashboard", "Off (the default)", "installer skips pre-releases", "full Forager release with forager-web"} {
		if !strings.Contains(desc, want) {
			t.Errorf("description lacks %q", want)
		}
	}
}

func TestForagerLaunchEnablePreviewAndConfirm(t *testing.T) {
	p := foragerLaunchTestProvider(false)
	h := reviewSettingsHandler(p)
	preview, id := foragerLaunchPreview(t, h, map[string]any{"enabled": true})
	if preview.Request.Method != http.MethodPut || preview.Request.Path != "/api/config/dashboard" {
		t.Fatalf("request = %+v", preview.Request)
	}
	if got := compactJSON(preview.Request.Body); got != `{"forager_launch":true}` {
		t.Fatalf("body = %s: only forager_launch may be sent", got)
	}
	effects := strings.Join(preview.Effects, "\n")
	for _, want := range []string{"dashboard.forager_launch: off → on", "Or use a terminal", "names only this hive", "installer skips pre-releases", "config_dashboard_settings audit entry"} {
		if !strings.Contains(effects, want) {
			t.Errorf("effects lack %q:\n%s", want, effects)
		}
	}
	if isWidening(preview) {
		t.Errorf("disclosure = %s", preview.WideningDisclosure)
	}
	if len(p.requests) != 0 {
		t.Fatal("preview wrote the setting")
	}
	out, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.requests) != 1 {
		t.Fatalf("writes = %+v", p.requests)
	}
	if got := compactJSON(out.(map[string]any)["after"]); got != `{"dashboard.forager_launch":true}` {
		t.Fatalf("read-back = %s", got)
	}
}

func TestForagerLaunchDisable(t *testing.T) {
	p := foragerLaunchTestProvider(true)
	preview, _ := foragerLaunchPreview(t, reviewSettingsHandler(p), map[string]any{"enabled": false})
	if got := compactJSON(preview.Request.Body); got != `{"forager_launch":false}` {
		t.Fatalf("body = %s", got)
	}
	if !strings.HasPrefix(preview.WideningDisclosure, "No widening:") || !strings.Contains(strings.Join(preview.Effects, "\n"), "How it works") {
		t.Fatalf("preview = %+v", preview)
	}
}

func TestForagerLaunchRefusesStaleConfirm(t *testing.T) {
	p := foragerLaunchTestProvider(false)
	h := reviewSettingsHandler(p)
	_, id := foragerLaunchPreview(t, h, map[string]any{"enabled": true})
	p.review["forager_launch"] = true
	if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); !errors.Is(err, ErrConfirmationStale) {
		t.Fatalf("confirm after the setting changed = %v, want ErrConfirmationStale", err)
	}
	if len(p.requests) != 0 {
		t.Fatal("stale confirm wrote the setting")
	}
}

func TestForagerLaunchRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"missing", map[string]any{}, "must be true or false"},
		{"not bool", map[string]any{"enabled": "yes"}, "must be true or false"},
		{"unknown key", map[string]any{"enabled": true, "repo": "acme/x"}, "repo"},
		{"no change", map[string]any{"enabled": false}, "no change"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := foragerLaunchTestProvider(false)
			_, err := reviewSettingsHandler(p).PreviewWrite(context.Background(), map[string]any{"operation": WriteOpDashboardForagerLaunch, "args": tc.args})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if len(p.requests) != 0 {
				t.Fatal("refused preview wrote")
			}
		})
	}
	// A hive whose dashboard settings predate the field is refused.
	p := &reviewSettingsProvider{review: map[string]any{"port": 8080}}
	if _, err := reviewSettingsHandler(p).PreviewWrite(context.Background(), map[string]any{"operation": WriteOpDashboardForagerLaunch, "args": map[string]any{"enabled": true}}); err == nil || !strings.Contains(err.Error(), "predates") {
		t.Fatalf("err = %v", err)
	}
}
