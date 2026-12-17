package adminmcp

import (
	"context"
	"net/http"
	"testing"
)

type effectiveModelsTestProvider struct{ reviewSettingsProvider }

func (p *effectiveModelsTestProvider) Read(ctx context.Context, tool string, args map[string]any) (any, error) {
	if tool == EffectiveModelsImpactRead {
		return map[string]any{"effective_models": p.review["effective_models"], "effects": []any{}}, nil
	}
	return p.reviewSettingsProvider.Read(ctx, tool, args)
}

func TestEffectiveModelsConfirmSendsOnlyNamedFields(t *testing.T) {
	current := map[string]any{"min_merged_prs": 5, "min_runs": 2, "half_life_days": 14}
	p := &effectiveModelsTestProvider{reviewSettingsProvider{review: map[string]any{"effective_models": current}}}
	p.onWrite = func(body any) {
		for k, v := range body.(map[string]any)["effective_models"].(map[string]any) {
			current[k] = v
		}
	}
	h := NewHandler(p, WithWritesEnabled(true), WithPendingStore(NewMemoryPendingStore()))
	ctx := context.Background()
	for _, args := range []map[string]any{
		{}, {"min_merged_prs": 1.5}, {"min_merged_prs": "10"}, {"min_runs": nil},
		{"min_runs": -1}, {"min_merged_prs": 1001}, {"half_life_days": 366}, {"port": 8080},
	} {
		if _, err := h.PreviewWrite(ctx, map[string]any{"operation": WriteOpEffectiveModels, "args": args}); err == nil {
			t.Errorf("invalid args accepted: %v", args)
		}
	}
	out, err := h.PreviewWrite(ctx, map[string]any{"operation": WriteOpEffectiveModels, "args": map[string]any{"min_runs": 0}})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.requests) != 0 {
		t.Fatal("preview executed a write")
	}
	_, err = h.ConfirmWrite(ctx, map[string]any{"confirmation_id": out.(map[string]any)["confirmation_id"]})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.requests) != 1 {
		t.Fatalf("writes = %+v", p.requests)
	}
	req := p.requests[0]
	if req.Method != http.MethodPut || req.Path != "/api/config/dashboard" || compactJSON(req.Body) != `{"effective_models":{"min_runs":0}}` {
		t.Fatalf("write = %+v, body = %s", req, compactJSON(req.Body))
	}
}
