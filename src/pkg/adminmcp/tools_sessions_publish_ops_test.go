package adminmcp

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func sessionsPublishTestProvider(saved, effective bool, source string) *reviewSettingsProvider {
	p := &reviewSettingsProvider{review: map[string]any{
		"port": 8080,
		"sessions": map[string]any{
			"enabled": true, "max_sessions": 6,
			"publish": saved, "publish_effective": effective, "publish_source": source,
		},
	}}
	p.onWrite = func(body any) {
		sessions := p.review["sessions"].(map[string]any)
		v := body.(map[string]any)["sessions"].(map[string]any)["publish"].(bool)
		sessions["publish"] = v
		if sessions["publish_source"] != "env" {
			sessions["publish_effective"], sessions["publish_source"] = v, "config"
		}
	}
	return p
}

func sessionsPublishPreview(t *testing.T, h *Handler, args map[string]any) (WritePreview, string) {
	t.Helper()
	out, err := h.PreviewWrite(context.Background(), map[string]any{"operation": WriteOpSessionsPublish, "args": args})
	if err != nil {
		t.Fatalf("preview %v: %v", args, err)
	}
	m := out.(map[string]any)
	return m["preview"].(WritePreview), m["confirmation_id"].(string)
}

func TestSessionsPublishEnablePreviewAndConfirm(t *testing.T) {
	p := sessionsPublishTestProvider(false, false, "default")
	h := reviewSettingsHandler(p)
	preview, id := sessionsPublishPreview(t, h, map[string]any{"enabled": true})
	if preview.Request.Method != http.MethodPut || preview.Request.Path != "/api/config/dashboard" {
		t.Fatalf("request = %+v", preview.Request)
	}
	if got := compactJSON(preview.Request.Body); got != `{"sessions":{"publish":true}}` {
		t.Fatalf("body = %s: only sessions.publish may be sent", got)
	}
	if !strings.HasPrefix(preview.WideningDisclosure, "Widening:") ||
		!strings.Contains(preview.WideningDisclosure, "hive's GitHub credential") {
		t.Fatalf("disclosure = %s", preview.WideningDisclosure)
	}
	// The switch also gates Hive News RFC filing (#28900); the widening text
	// shown to an operator before the write must say so.
	if !strings.Contains(preview.WideningDisclosure, "Hive News") {
		t.Fatalf("disclosure omits the Hive News RFC widening: %s", preview.WideningDisclosure)
	}
	if preview.Details["effective_after"] != true {
		t.Fatalf("details = %v", preview.Details)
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
	if got := compactJSON(out.(map[string]any)["after"]); got != `{"dashboard.sessions.publish":true,"effective":true,"source":"config"}` {
		t.Fatalf("read-back = %s", got)
	}
}

func TestSessionsPublishDisableIsNotWidening(t *testing.T) {
	p := sessionsPublishTestProvider(true, true, "config")
	preview, _ := sessionsPublishPreview(t, reviewSettingsHandler(p), map[string]any{"enabled": false})
	if !strings.HasPrefix(preview.WideningDisclosure, "No widening:") {
		t.Fatalf("disclosure = %s", preview.WideningDisclosure)
	}
	// Turning the switch off also removes starting an RFC from Hive News
	// (#28900); the off-disclosure must not claim the Publish spec… action
	// is the only thing removed.
	if !strings.Contains(preview.WideningDisclosure, "Hive News") {
		t.Fatalf("disclosure omits that Hive News RFC starting goes too: %s", preview.WideningDisclosure)
	}
	if got := compactJSON(preview.Request.Body); got != `{"sessions":{"publish":false}}` {
		t.Fatalf("body = %s", got)
	}
}

// HIVE_SESSIONS_PUBLISH decides the effective value: the preview must not
// present the saved change as taking effect.
func TestSessionsPublishEnvOverrideReported(t *testing.T) {
	p := sessionsPublishTestProvider(false, false, "env")
	h := reviewSettingsHandler(p)
	preview, id := sessionsPublishPreview(t, h, map[string]any{"enabled": true})
	if preview.Details["effective_after"] != false || preview.Details["source"] != "env" {
		t.Fatalf("details = %v", preview.Details)
	}
	effects := strings.Join(preview.Effects, "\n")
	if !strings.Contains(effects, "Effective after the write: off.") || !strings.Contains(effects, "HIVE_SESSIONS_PUBLISH is set on this hive") {
		t.Fatalf("effects = %s", effects)
	}
	if !strings.Contains(preview.ConfirmationMessage, "effective after the write: off") {
		t.Fatalf("confirmation = %s", preview.ConfirmationMessage)
	}
	if !strings.HasPrefix(preview.WideningDisclosure, "Deferred widening:") {
		t.Fatalf("disclosure = %s", preview.WideningDisclosure)
	}
	out, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id})
	if err != nil {
		t.Fatal(err)
	}
	if got := compactJSON(out.(map[string]any)["after"]); got != `{"dashboard.sessions.publish":true,"effective":false,"source":"env"}` {
		t.Fatalf("read-back = %s", got)
	}
}

func TestSessionsPublishRefusesStaleConfirm(t *testing.T) {
	p := sessionsPublishTestProvider(false, false, "default")
	h := reviewSettingsHandler(p)
	_, id := sessionsPublishPreview(t, h, map[string]any{"enabled": true})
	p.review["sessions"].(map[string]any)["publish_source"] = "env"
	if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); !errors.Is(err, ErrConfirmationStale) {
		t.Fatalf("confirm after the source changed = %v, want ErrConfirmationStale", err)
	}
	if len(p.requests) != 0 {
		t.Fatal("stale confirm wrote the setting")
	}
}

func TestSessionsPublishRefusals(t *testing.T) {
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
			p := sessionsPublishTestProvider(false, false, "default")
			_, err := reviewSettingsHandler(p).PreviewWrite(context.Background(), map[string]any{"operation": WriteOpSessionsPublish, "args": tc.args})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if len(p.requests) != 0 {
				t.Fatal("refused preview wrote")
			}
		})
	}
}

// A hive whose settings read predates publish_effective/publish_source must
// be refused rather than previewed from a guessed effective value.
func TestSessionsPublishRefusesHiveWithoutEffectiveReport(t *testing.T) {
	p := &reviewSettingsProvider{review: map[string]any{"sessions": map[string]any{"enabled": true}}}
	_, err := reviewSettingsHandler(p).PreviewWrite(context.Background(), map[string]any{"operation": WriteOpSessionsPublish, "args": map[string]any{"enabled": true}})
	if err == nil || !strings.Contains(err.Error(), "predates") {
		t.Fatalf("err = %v", err)
	}
}
