package adminmcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

type producerHoldTestProvider struct {
	state    map[string]any
	readErr  error
	requests []WriteRequest
}

func (p *producerHoldTestProvider) Read(_ context.Context, tool string, args map[string]any) (any, error) {
	if tool == ToolSettingsRead && args["section"] == governorProducerHoldSection {
		if p.readErr != nil {
			return nil, p.readErr
		}
		data, err := json.Marshal(p.state)
		if err != nil {
			return nil, err
		}
		var out map[string]any
		err = json.Unmarshal(data, &out)
		return out, err
	}
	return map[string]any{}, nil
}

func (p *producerHoldTestProvider) ExecuteWrite(_ context.Context, req WriteRequest) (any, error) {
	p.requests = append(p.requests, req)
	return map[string]any{"engaged": true}, nil
}

func TestGovernorProducerHoldOpRegisteredAndSectionMapped(t *testing.T) {
	op, ok := DefaultWriteRegistry().Get(WriteOpGovernorProducerHold)
	if !ok {
		t.Fatalf("%s is not registered", WriteOpGovernorProducerHold)
	}
	if !strings.Contains(op.Description(), governorProducerHoldPath) || !strings.Contains(op.Description(), "Owner only") {
		t.Fatalf("description = %q, want path and owner-only note", op.Description())
	}
	path, err := SettingsReadPath(map[string]any{"section": governorProducerHoldSection})
	if err != nil || path != governorProducerHoldPath {
		t.Fatalf("SettingsReadPath(producer_hold) = %q, %v; want %q", path, err, governorProducerHoldPath)
	}
}

func TestGovernorProducerHoldPreviewAndConfirmNamesProducers(t *testing.T) {
	provider := &producerHoldTestProvider{
		state: map[string]any{
			"engaged":     false,
			"saved_count": 0,
			"producers":   []string{"strategist", "architect"},
		},
	}
	h := NewHandler(provider, WithWritesEnabled(true), WithPendingStore(NewMemoryPendingStore()), WithHiveID("hive-a"))

	res, err := h.PreviewWrite(context.Background(), map[string]any{
		"operation": WriteOpGovernorProducerHold,
		"args": map[string]any{
			"action": "hold",
			"for_s":  28800,
			"reason": "overnight drain",
		},
	})
	if err != nil {
		t.Fatalf("preview hold: %v", err)
	}
	envelope := res.(map[string]any)
	preview := envelope["preview"].(WritePreview)
	if preview.Request.Method != http.MethodPost || preview.Request.Path != governorProducerHoldPath {
		t.Fatalf("request = %#v", preview.Request)
	}
	body, _ := preview.Request.Body.(map[string]any)
	if body["action"] != "hold" || body["for_s"] != 28800 || body["reason"] != "overnight drain" || body["via"] != "admin-mcp" {
		t.Fatalf("body = %#v", body)
	}
	if !strings.Contains(preview.Summary, "architect") || !strings.Contains(preview.Summary, "strategist") {
		t.Fatalf("hold preview summary does not name producers: %q", preview.Summary)
	}

	id, _ := envelope["confirmation_id"].(string)
	if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); err != nil {
		t.Fatalf("confirm hold: %v", err)
	}
	if len(provider.requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(provider.requests))
	}
	sentBody, _ := provider.requests[0].Body.(map[string]any)
	if sentBody["via"] != "admin-mcp" || sentBody["action"] != "hold" {
		t.Fatalf("confirmed request body = %#v", sentBody)
	}

	// Extending while already engaged mentions update and preserves producers.
	provider.state = map[string]any{
		"engaged":     true,
		"until":       time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339),
		"reason":      "overnight drain",
		"saved_count": 8,
		"set_by":      "alice",
		"set_at":      time.Now().UTC().Format(time.RFC3339),
		"producers":   []string{"architect", "strategist"},
	}
	extRes, err := h.PreviewWrite(context.Background(), map[string]any{
		"operation": WriteOpGovernorProducerHold,
		"args": map[string]any{
			"action": "hold",
			"for_s":  28800,
		},
	})
	if err != nil {
		t.Fatalf("preview extend: %v", err)
	}
	extPreview := extRes.(map[string]any)["preview"].(WritePreview)
	if !strings.Contains(extPreview.Summary, "Update Drain mode") || !strings.Contains(extPreview.Summary, "architect") || !strings.Contains(extPreview.Summary, "strategist") {
		t.Fatalf("extend summary = %q", extPreview.Summary)
	}

	// Release names the producers to restore and discloses widening.
	relRes, err := h.PreviewWrite(context.Background(), map[string]any{
		"operation": WriteOpGovernorProducerHold,
		"args":      map[string]any{"action": "release"},
	})
	if err != nil {
		t.Fatalf("preview release: %v", err)
	}
	relEnvelope := relRes.(map[string]any)
	relPreview := relEnvelope["preview"].(WritePreview)
	if !strings.Contains(relPreview.Summary, "architect") || !strings.Contains(relPreview.Summary, "strategist") {
		t.Fatalf("release summary does not name producers: %q", relPreview.Summary)
	}
	if !strings.Contains(relPreview.WideningDisclosure, "Widening") {
		t.Fatalf("release widening disclosure = %q", relPreview.WideningDisclosure)
	}
	relBody, _ := relPreview.Request.Body.(map[string]any)
	if relBody["action"] != "release" || relBody["via"] != "admin-mcp" {
		t.Fatalf("release body = %#v", relBody)
	}
}

func TestGovernorProducerHoldPreviewRefusesBadArgs(t *testing.T) {
	future := time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339)
	past := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	tests := []struct {
		name string
		args map[string]any
		want string
	}{
		{name: "missing action", args: map[string]any{}, want: `action must be "hold" or "release"`},
		{name: "bad action", args: map[string]any{"action": "pause"}, want: `action must be "hold" or "release"`},
		{name: "unknown field", args: map[string]any{"action": "hold", "duration": "8h"}, want: "unsupported field"},
		{name: "negative for_s", args: map[string]any{"action": "hold", "for_s": -10}, want: "for_s must not be negative"},
		{name: "float for_s", args: map[string]any{"action": "hold", "for_s": 1.5}, want: "must be an integer"},
		{name: "bad until", args: map[string]any{"action": "hold", "until": "tomorrow"}, want: "RFC3339"},
		{name: "past until", args: map[string]any{"action": "hold", "until": past}, want: "in the future"},
		{name: "both for_s and until", args: map[string]any{"action": "hold", "for_s": 3600, "until": future}, want: "at most one of for_s or until"},
		{name: "release with for_s", args: map[string]any{"action": "release", "for_s": 3600}, want: `cannot be combined with "for_s"`},
		{name: "release with until", args: map[string]any{"action": "release", "until": future}, want: `cannot be combined with "until"`},
		{name: "release with reason", args: map[string]any{"action": "release", "reason": "done"}, want: `cannot be combined with "reason"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := governorProducerHoldOp{}.Preview(context.Background(), tc.args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Preview(%v) err = %v, want %q", tc.args, err, tc.want)
			}
		})
	}
}

func TestGovernorProducerHoldPreviewPropagatesOwnerReadError(t *testing.T) {
	provider := &producerHoldTestProvider{readErr: errors.New("Hive API returned HTTP 403: owner access required")}
	h := NewHandler(provider, WithWritesEnabled(true), WithPendingStore(NewMemoryPendingStore()), WithHiveID("hive-a"))
	_, err := h.PreviewWrite(context.Background(), map[string]any{
		"operation": WriteOpGovernorProducerHold,
		"args":      map[string]any{"action": "hold", "for_s": 7200},
	})
	if err == nil || !strings.Contains(err.Error(), "owner access required") {
		t.Fatalf("err = %v, want owner access required", err)
	}
}
