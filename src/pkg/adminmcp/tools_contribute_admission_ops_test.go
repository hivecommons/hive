package adminmcp

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// admissionProvider serves settings_read section governor (hub.*) and
// contributor_model_stats_read, and applies writes to the hub map.
type admissionProvider struct {
	hub      map[string]any
	models   []string
	statsErr error
	requests []WriteRequest
}

func newAdmissionProvider() *admissionProvider {
	return &admissionProvider{
		hub: map[string]any{
			"contribute_allow_models":          []any{},
			"contribute_model_preference":      nil,
			"contribute_accepted_model_names":  nil,
			"contribute_model_request_url":     "",
			"contribute_reject_unknown_models": false,
			"contribute_min_reasoning_effort":  "",
			"contribute_reject_unknown_effort": false,
			"contribute_suspended":             false,
		},
		models: []string{"claude-opus-4-6", "gpt-5", "qwen3-coder"},
	}
}

func (p *admissionProvider) Read(_ context.Context, tool string, args map[string]any) (any, error) {
	switch tool {
	case ToolSettingsRead:
		hub := map[string]any{}
		for k, v := range p.hub {
			hub[k] = v
		}
		return map[string]any{"hub": hub}, nil
	case ToolContributorModelStatsRead:
		if p.statsErr != nil {
			return nil, p.statsErr
		}
		rows := make([]any, 0, len(p.models))
		for _, m := range p.models {
			rows = append(rows, map[string]any{"model": m, "runs": 3})
		}
		return map[string]any{"models": rows}, nil
	}
	return map[string]any{}, nil
}

func (p *admissionProvider) ExecuteWrite(_ context.Context, req WriteRequest) (any, error) {
	p.requests = append(p.requests, req)
	for k, v := range req.Body.(map[string]any) {
		if list, ok := v.([]string); ok {
			items := make([]any, 0, len(list))
			for _, s := range list {
				items = append(items, s)
			}
			v = items
		}
		p.hub[k] = v
	}
	return map[string]any{"status": "updated"}, nil
}

func admissionPreview(t *testing.T, h *Handler, args map[string]any) (WritePreview, string) {
	t.Helper()
	out, err := h.PreviewWrite(context.Background(), map[string]any{"operation": WriteOpContributeAdmission, "args": args})
	if err != nil {
		t.Fatalf("preview %v: %v", args, err)
	}
	m := out.(map[string]any)
	return m["preview"].(WritePreview), m["confirmation_id"].(string)
}

func admissionHandler(p *admissionProvider) *Handler {
	return NewHandler(p, WithWritesEnabled(true), WithPendingStore(NewMemoryPendingStore()), WithHiveID("hive-a"))
}

func TestContributeAdmissionPreviewAndConfirmSendsOnlyNamedFields(t *testing.T) {
	p := newAdmissionProvider()
	h := admissionHandler(p)
	preview, id := admissionPreview(t, h, map[string]any{
		"allow_models":          []any{"claude-*", "gpt-5"},
		"reject_unknown_models": true,
	})
	if preview.Request.Method != http.MethodPut || preview.Request.Path != "/api/config/governor/hub" {
		t.Fatalf("request = %+v", preview.Request)
	}
	effects := strings.Join(preview.Effects, "\n")
	for _, want := range []string{
		"contribute_allow_models: [none] → [claude-*, gpt-5]",
		"contribute_reject_unknown_models: off → on",
		"rejected [qwen3-coder]",
		"next connection",
		"not disconnected",
	} {
		if !strings.Contains(effects, want) {
			t.Errorf("effects lack %q:\n%s", want, effects)
		}
	}
	if !strings.HasPrefix(preview.WideningDisclosure, "No widening") {
		t.Fatalf("disclosure = %s", preview.WideningDisclosure)
	}
	if len(p.requests) != 0 {
		t.Fatal("preview wrote settings")
	}
	out, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.requests) != 1 {
		t.Fatalf("writes = %+v", p.requests)
	}
	if got := compactJSON(p.requests[0].Body); got != `{"contribute_allow_models":["claude-*","gpt-5"],"contribute_reject_unknown_models":true}` {
		t.Fatalf("body = %s", got)
	}
	if got := compactJSON(out.(map[string]any)["after"]); got != `{"contribute_allow_models":["claude-*","gpt-5"],"contribute_reject_unknown_models":true}` {
		t.Fatalf("read-back = %s", got)
	}
}

func TestContributeAdmissionSaysAllowlistWithoutRejectHasNoEffect(t *testing.T) {
	p := newAdmissionProvider()
	preview, _ := admissionPreview(t, admissionHandler(p), map[string]any{"allow_models": []any{"claude-*"}})
	effects := strings.Join(preview.Effects, "\n")
	if !strings.Contains(effects, "rejects nobody") || !strings.Contains(effects, "rejected [none]") {
		t.Fatalf("effects = %s", effects)
	}
}

func TestContributeAdmissionDisclosesLoosening(t *testing.T) {
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"clear list", map[string]any{"allow_models": []any{}}, "allowlist is cleared"},
		{"reject off", map[string]any{"reject_unknown_models": false}, "reject_unknown_models turns off"},
		{"add pattern", map[string]any{"allow_models": []any{"claude-*", "qwen*"}}, "gains qwen*"},
		{"lower floor", map[string]any{"min_reasoning_effort": "low"}, "drops from high to low"},
		{"clear floor", map[string]any{"min_reasoning_effort": ""}, "drops from high to no floor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newAdmissionProvider()
			p.hub["contribute_allow_models"] = []any{"claude-*"}
			p.hub["contribute_reject_unknown_models"] = true
			p.hub["contribute_min_reasoning_effort"] = "high"
			preview, _ := admissionPreview(t, admissionHandler(p), tc.args)
			if !strings.HasPrefix(preview.WideningDisclosure, "Widening:") || !strings.Contains(preview.WideningDisclosure, tc.want) {
				t.Fatalf("disclosure = %s", preview.WideningDisclosure)
			}
		})
	}
	p := newAdmissionProvider()
	preview, _ := admissionPreview(t, admissionHandler(p), map[string]any{"min_reasoning_effort": "HIGH"})
	if !strings.HasPrefix(preview.WideningDisclosure, "No widening") || compactJSON(preview.Request.Body) != `{"contribute_min_reasoning_effort":"high"}` {
		t.Fatalf("raising floor: %s %s", preview.WideningDisclosure, compactJSON(preview.Request.Body))
	}
}

func TestContributeAdmissionRefusesBadAndNoOpAndStale(t *testing.T) {
	p := newAdmissionProvider()
	h := admissionHandler(p)
	for _, args := range []map[string]any{
		{},
		{"min_reasoning_effort": "extreme"},
		{"allow_models": "claude"},
		{"accepted_model_names": "Claude Opus 5"},
		{"accepted_model_names": []any{5}},
		{"model_request_url": false},
		{"model_request_url": "/requests"},
		{"model_request_url": "ftp://example.com/requests"},
		{"suspended": true},
		{"reject_unknown_models": false},
	} {
		if _, err := h.PreviewWrite(context.Background(), map[string]any{"operation": WriteOpContributeAdmission, "args": args}); err == nil {
			t.Errorf("preview %v was accepted", args)
		}
	}
	_, id := admissionPreview(t, h, map[string]any{"reject_unknown_models": true})
	p.hub["contribute_reject_unknown_models"] = true
	if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); !errors.Is(err, ErrConfirmationStale) {
		t.Fatalf("confirm error = %v", err)
	}
	if len(p.requests) != 0 {
		t.Fatal("stale confirmation wrote settings")
	}
}

func TestContributeAdmissionUnreadableStatsStillPreviews(t *testing.T) {
	p := newAdmissionProvider()
	p.statsErr = errors.New("task-run log unreadable")
	preview, _ := admissionPreview(t, admissionHandler(p), map[string]any{"reject_unknown_models": true, "allow_models": []any{"gpt-*"}})
	if !strings.Contains(strings.Join(preview.Effects, "\n"), "could not be read") {
		t.Fatalf("effects = %v", preview.Effects)
	}
}

func TestContributeAdmissionRefusesStaleModelNoticeSettings(t *testing.T) {
	for _, tc := range []struct {
		arg, key      string
		want, changed any
	}{
		{"accepted_model_names", "contribute_accepted_model_names", []any{"Claude Opus 5"}, []any{"GPT 5"}},
		{"model_request_url", "contribute_model_request_url", "https://example.com/models", "https://example.org/models"},
	} {
		t.Run(tc.arg, func(t *testing.T) {
			p := newAdmissionProvider()
			h := admissionHandler(p)
			_, id := admissionPreview(t, h, map[string]any{tc.arg: tc.want})
			p.hub[tc.key] = tc.changed
			if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); !errors.Is(err, ErrConfirmationStale) {
				t.Fatalf("confirm error = %v", err)
			}
			if len(p.requests) != 0 {
				t.Fatal("stale confirmation wrote settings")
			}
		})
	}
}

func TestContributeAdmissionMatchesBareModelName(t *testing.T) {
	p := newAdmissionProvider()
	p.models = []string{"opencode-go/deepseek-v4.1-flash", "gpt-5"}
	h := admissionHandler(p)
	preview, _ := admissionPreview(t, h, map[string]any{
		"allow_models":          []any{"/^deepseek-v4\\.1/"},
		"reject_unknown_models": true,
	})
	effects := strings.Join(preview.Effects, "\n")
	if !strings.Contains(effects, "admitted [opencode-go/deepseek-v4.1-flash]") {
		t.Errorf("prefixed model should be admitted:\n%s", effects)
	}
}
