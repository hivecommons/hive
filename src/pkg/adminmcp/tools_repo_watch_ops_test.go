package adminmcp

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

type repoWatchProvider struct {
	governor map[string]any
	watch    map[string]any
	requests []WriteRequest
	denied   bool
}

func (p *repoWatchProvider) Read(_ context.Context, _ string, args map[string]any) (any, error) {
	if args["section"] == "upstream_watch" {
		return p.watch, nil
	}
	if args["section"] == "project" {
		return map[string]any{"org": "acme"}, nil
	}
	return p.governor, nil
}
func (p *repoWatchProvider) ExecuteWrite(_ context.Context, req WriteRequest) (any, error) {
	p.requests = append(p.requests, req)
	if p.denied && req.Path == "/api/config/governor/repos/check-access" {
		return nil, errors.New("access denied")
	}
	return map[string]any{"status": "ok"}, nil
}
func repoWatchFixture() *repoWatchProvider {
	return &repoWatchProvider{governor: map[string]any{"repos": []string{"acme/old"}, "primaryRepo": "acme/old"}, watch: map[string]any{"enabled": false, "project_repos": []string{"old"}}}
}
func TestProjectReposPreviewConfirmAccess(t *testing.T) {
	for _, denied := range []bool{false, true} {
		p := repoWatchFixture()
		p.denied = denied
		h := NewHandler(p, WithWritesEnabled(true), WithPendingStore(NewMemoryPendingStore()), WithHiveID("hive-a"))
		preview, id := capPreview(t, h, "project.repos", map[string]any{"add": []any{"acme/new"}})
		if len(p.requests) != 0 {
			t.Fatal("preview performed writes")
		}
		if preview.Request.Method != http.MethodPut || bodyJSON(t, preview.Request.Body) != `{"repos":["acme/old","acme/new"]}` {
			t.Fatalf("preview request: %+v", preview.Request)
		}
		_, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id})
		if (err != nil) != denied {
			t.Fatalf("confirm error = %v", err)
		}
		if len(p.requests) == 0 || p.requests[0].Path != "/api/config/governor/repos/check-access" {
			t.Fatalf("requests: %+v", p.requests)
		}
		if denied && len(p.requests) != 1 || !denied && (len(p.requests) != 2 || p.requests[1].Path != "/api/config/governor/repos") {
			t.Fatalf("requests: %+v", p.requests)
		}
	}
}

func TestProjectReposRemovalAndStalePreview(t *testing.T) {
	p := repoWatchFixture()
	p.governor["repos"] = []string{"acme/old", "acme/other"}
	h := NewHandler(p, WithWritesEnabled(true), WithPendingStore(NewMemoryPendingStore()), WithHiveID("hive-a"))
	preview, id := capPreview(t, h, "project.repos", map[string]any{"remove": []any{"other"}})
	if bodyJSON(t, preview.Request.Body) != `{"repos":["acme/old"]}` {
		t.Fatalf("removal body = %v", preview.Request.Body)
	}
	p.governor["repos"] = []string{"acme/old", "acme/other", "acme/new"}
	if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); err == nil {
		t.Fatal("confirmed stale repository list")
	}
	if len(p.requests) != 0 {
		t.Fatalf("stale confirmation wrote: %+v", p.requests)
	}
	if _, err := h.PreviewWrite(context.Background(), map[string]any{"operation": "project.repos", "args": map[string]any{"remove": []any{"old"}}}); err == nil {
		t.Fatal("allowed removing the primary repository")
	}
}
func TestUpstreamWatchPreviewConfirm(t *testing.T) {
	p := repoWatchFixture()
	h := NewHandler(p, WithWritesEnabled(true), WithPendingStore(NewMemoryPendingStore()), WithHiveID("hive-a"))
	args := map[string]any{"enabled": true, "interval": "6h", "repos": map[string]any{"old": map[string]any{"upstream": "upstream/old", "sources": []any{"commits"}, "branch": "NetHack-5.0", "start_from": "2026-01-01", "exclude_paths": []any{" macos/** ", ".github/workflows/macos-*"}, "candidates": true, "candidates_since": "2026-02-01"}}}
	preview, id := capPreview(t, h, "upstream_watch", args)

	if preview.Request.Path != "/api/config/upstream-watch" || bodyJSON(t, preview.Request.Body) != bodyJSON(t, args) {
		t.Fatalf("request: %+v", preview.Request)
	}
	if effects := strings.Join(preview.Effects, "\n"); !strings.Contains(effects, "ExcludePaths:[macos/** .github/workflows/macos-*]") {
		t.Fatalf("preview effects do not show the trimmed exclude_paths:\n%s", effects)
	}
	if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); err != nil {
		t.Fatal(err)
	}
	if len(p.requests) != 1 || p.requests[0].Path != "/api/config/upstream-watch" {
		t.Fatalf("requests: %+v", p.requests)
	}
}
func TestUpstreamWatchRejectsInvalidAndStale(t *testing.T) {
	for _, args := range []map[string]any{
		{"repos": map[string]any{"missing": map[string]any{"upstream": "upstream/old"}}},
		{"interval": "-1h"},
		{"repos": map[string]any{"old": map[string]any{"start_from": "not-a-date"}}},
		{"repos": map[string]any{"old": map[string]any{"candidates": true, "candidates_since": "not-a-date"}}},
		{"repos": map[string]any{"old": map[string]any{"candidates": "yes"}}},
		{"repos": map[string]any{"old": map[string]any{"sources": []any{"unknown"}}}},
		{"repos": map[string]any{"old": map[string]any{"sources": []any{"commits"}, "branch": "bad..branch"}}},
		{"repos": map[string]any{"old": map[string]any{"exclude_paths": []any{"macos/["}}}},
		{"repos": map[string]any{"old": map[string]any{"exclude_paths": "macos/**"}}},
	} {
		p := repoWatchFixture()
		h := NewHandler(p, WithWritesEnabled(true), WithPendingStore(NewMemoryPendingStore()), WithHiveID("hive-a"))
		if _, err := h.PreviewWrite(context.Background(), map[string]any{"operation": "upstream_watch", "args": args}); err == nil {
			t.Fatalf("accepted invalid arguments %v", args)
		}
	}
	p := repoWatchFixture()
	h := NewHandler(p, WithWritesEnabled(true), WithPendingStore(NewMemoryPendingStore()), WithHiveID("hive-a"))
	_, id := capPreview(t, h, "upstream_watch", map[string]any{"enabled": true})
	p.watch["enabled"] = true
	if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); err == nil {
		t.Fatal("confirmed stale preview")
	}
	if len(p.requests) != 0 {
		t.Fatalf("stale confirmation wrote: %+v", p.requests)
	}
}
