package adminmcp

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

type modelExceptionProvider struct {
	*admissionProvider
	current  map[string]any
	writeErr error
}

func (p *modelExceptionProvider) Read(ctx context.Context, tool string, args map[string]any) (any, error) {
	switch tool {
	case "contributor_model_exception_state":
		var exception any
		if p.current != nil {
			exception = p.current
		}
		return map[string]any{"github_username": "alice", "model_exception": exception, "revision": compactJSON(exception)}, nil
	case "contributor_model_exception_runs":
		if args["username"] != "alice" {
			return nil, errors.New("expected one contributor's runs")
		}
		return map[string]any{"runs": []any{
			map[string]any{"model": "vendor/trial-already-allowed"},
			map[string]any{"model": "trial-rejected"},
			map[string]any{"model": "trial-rejected"},
			map[string]any{"model": "other-rejected"},
		}}, nil
	default:
		return p.admissionProvider.Read(ctx, tool, args)
	}
}

func (p *modelExceptionProvider) ExecuteWrite(_ context.Context, req WriteRequest) (any, error) {
	p.requests = append(p.requests, req)
	if p.writeErr != nil {
		return nil, p.writeErr
	}
	p.current = nil
	if req.Method == http.MethodPut {
		p.current = map[string]any{"models": []any{"trial-*"}, "granted_at": "2026-12-16T00:00:00Z"}
	}
	return map[string]any{"ok": true}, nil
}

func previewModelException(t *testing.T, h *Handler, op string, args map[string]any) (WritePreview, string) {
	t.Helper()
	out, err := h.PreviewWrite(context.Background(), map[string]any{"operation": op, "args": args})
	if err != nil {
		t.Fatal(err)
	}
	m := out.(map[string]any)
	return m["preview"].(WritePreview), m["confirmation_id"].(string)
}

func TestContributorModelExceptionGrant(t *testing.T) {
	p := &modelExceptionProvider{admissionProvider: newAdmissionProvider()}
	p.hub["contribute_allow_models"] = []any{"trial-already-allowed"}
	h := NewHandler(p, WithWritesEnabled(true), WithPendingStore(NewMemoryPendingStore()))
	args := map[string]any{"contributor_id": "alice", "models": []any{"*trial-*"}}
	preview, id := previewModelException(t, h, "contributor.model_exception", args)
	if preview.Details["before"] != nil || !strings.Contains(compactJSON(preview.Details["after"]), `"models":["*trial-*"]`) {
		t.Fatalf("before/after = %+v", preview.Details)
	}
	for _, want := range []string{"14 days", "Reject Unknown Models is off"} {
		if !strings.Contains(strings.Join(preview.Effects, "\n"), want) {
			t.Errorf("effects lack %q: %v", want, preview.Effects)
		}
	}
	if !strings.HasPrefix(preview.WideningDisclosure, "Widening") || len(p.requests) != 0 {
		t.Fatalf("disclosure = %q, writes = %+v", preview.WideningDisclosure, p.requests)
	}
	p.hub["contribute_reject_unknown_models"] = true
	preview, impactID := previewModelException(t, h, "contributor.model_exception", args)
	if got := compactJSON(preview.Details["recent_models_admitted_by_exception"]); got != `["trial-rejected"]` {
		t.Fatalf("recent models = %s", got)
	}
	out, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": impactID})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.requests) != 1 || p.requests[0].Method != http.MethodPut || p.requests[0].Path != "/api/contributors/alice/model-exception" || p.requests[0].IfMatch != "null" || compactJSON(p.requests[0].Body) != `{"models":["*trial-*"]}` {
		t.Fatalf("requests = %+v", p.requests)
	}
	if got := compactJSON(out.(map[string]any)["after"]); got != compactJSON(p.current) {
		t.Fatalf("read-back = %s", got)
	}
	if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); !errors.Is(err, ErrConfirmationStale) || len(p.requests) != 1 {
		t.Fatalf("stale grant: err = %v, writes = %+v", err, p.requests)
	}
}

func TestContributorModelExceptionClear(t *testing.T) {
	p := &modelExceptionProvider{admissionProvider: newAdmissionProvider(), current: map[string]any{"models": []any{"trial-*"}}}
	h := NewHandler(p, WithWritesEnabled(true), WithPendingStore(NewMemoryPendingStore()))
	args := map[string]any{"contributor_id": "alice"}
	preview, id := previewModelException(t, h, "contributor.model_exception_clear", args)
	_, staleID := previewModelException(t, h, "contributor.model_exception_clear", args)
	if preview.Details["before"] == nil || preview.Details["after"] != nil {
		t.Fatalf("before/after = %+v", preview.Details)
	}
	out, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.requests) != 1 || p.requests[0].Method != http.MethodDelete || p.requests[0].Path != "/api/contributors/alice/model-exception" || p.requests[0].Body != nil {
		t.Fatalf("requests = %+v", p.requests)
	}
	if after, ok := out.(map[string]any)["after"]; !ok || after != nil {
		t.Fatalf("clear read-back = %+v", out)
	}
	if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": staleID}); !errors.Is(err, ErrConfirmationStale) || len(p.requests) != 1 {
		t.Fatalf("stale clear: err = %v, writes = %+v", err, p.requests)
	}
}

func TestContributorModelExceptionRejectsUnsafeGrant(t *testing.T) {
	p := &modelExceptionProvider{admissionProvider: newAdmissionProvider()}
	h := NewHandler(p, WithWritesEnabled(true), WithPendingStore(NewMemoryPendingStore()))
	for _, args := range []map[string]any{
		{"contributor_id": "alice"},
		{"contributor_id": "alice", "models": []any{"**"}},
		{"contributor_id": "alice", "models": []any{"/.*/"}},
		{"contributor_id": "alice", "models": []any{"/^.+$/"}},
		{"contributor_id": "alice", "models": []any{"trial"}, "expires_in_days": 366},
		{"contributor_id": "alice", "models": []any{"trial"}, "expires_in_days": 1.5},
	} {
		_, err := h.PreviewWrite(context.Background(), map[string]any{"operation": WriteOpContributorModelException, "args": args})
		if err == nil {
			t.Errorf("accepted grant with %v", args)
		}
	}
	if AllowedTool(ContributorModelExceptionStateRead) || AllowedTool(ContributorModelExceptionRunsRead) {
		t.Error("an internal preview read is callable as a standalone tool")
	}
	if len(p.requests) != 0 {
		t.Fatalf("preview wrote: %+v", p.requests)
	}
}

func TestContributorModelExceptionRefusesChangeBetweenConfirmReadAndWrite(t *testing.T) {
	p := &modelExceptionProvider{
		admissionProvider: newAdmissionProvider(),
		writeErr:          &HiveRefusalError{StatusCode: http.StatusPreconditionFailed},
	}
	h := NewHandler(p, WithWritesEnabled(true), WithPendingStore(NewMemoryPendingStore()))
	preview, id := previewModelException(t, h, WriteOpContributorModelException, map[string]any{
		"contributor_id": "alice", "min_reasoning_effort": "none", "no_expiry": true, "note": "trial",
	})
	if got := compactJSON(preview.Details["after"]); got != `{"min_reasoning_effort":"none","no_expiry":true,"note":"trial"}` {
		t.Fatalf("preview = %s", got)
	}
	if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); !errors.Is(err, ErrConfirmationStale) {
		t.Fatalf("precondition failure = %v", err)
	}
}
