package adminmcp

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestGovernorBoostOpRegistered(t *testing.T) {
	if _, ok := DefaultWriteRegistry().Get(WriteOpGovernorBoost); !ok {
		t.Fatalf("%s is not registered", WriteOpGovernorBoost)
	}
}

func TestGovernorBoostPreviewStart(t *testing.T) {
	preview, err := governorBoostOp{}.Preview(context.Background(), map[string]any{
		"duration": "2h",
		"agents":   []any{"scanner", "reviewer"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Request.Method != http.MethodPost || preview.Request.Path != governorBoostPath {
		t.Fatalf("request = %#v", preview.Request)
	}
	body, ok := preview.Request.Body.(map[string]any)
	if !ok || body["duration"] != "2h" {
		t.Fatalf("body = %#v", preview.Request.Body)
	}
	agents, ok := body["agents"].([]string)
	if !ok || len(agents) != 2 || agents[0] != "scanner" || agents[1] != "reviewer" {
		t.Fatalf("agents = %#v", body["agents"])
	}
	if !strings.Contains(preview.Summary, "2h") {
		t.Fatalf("summary = %q", preview.Summary)
	}
}

func TestGovernorBoostPreviewDefaults(t *testing.T) {
	preview, err := governorBoostOp{}.Preview(context.Background(), map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	body, ok := preview.Request.Body.(map[string]any)
	if !ok || body["duration"] != governorBoostDefault {
		t.Fatalf("body = %#v", preview.Request.Body)
	}
	if _, has := body["agents"]; has {
		t.Fatalf("default boost must omit agents, got %#v", body)
	}
}

func TestGovernorBoostPreviewStop(t *testing.T) {
	preview, err := governorBoostOp{}.Preview(context.Background(), map[string]any{"stop": true})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Request.Method != http.MethodDelete || preview.Request.Path != governorBoostPath {
		t.Fatalf("request = %#v", preview.Request)
	}
}

func TestGovernorBoostPreviewRefusesBadArgs(t *testing.T) {
	tests := []struct {
		name string
		args map[string]any
		want string
	}{
		{name: "not a duration", args: map[string]any{"duration": "soon"}, want: "not a duration"},
		{name: "too short", args: map[string]any{"duration": "30m"}, want: "between"},
		{name: "too long", args: map[string]any{"duration": "100h"}, want: "between"},
		{name: "stop plus duration", args: map[string]any{"stop": true, "duration": "2h"}, want: "stop cannot be combined"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := governorBoostOp{}.Preview(context.Background(), tc.args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one containing %q", err, tc.want)
			}
		})
	}
}
