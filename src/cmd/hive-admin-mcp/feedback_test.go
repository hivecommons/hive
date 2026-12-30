package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/adminmcp"
)

// feedback_report_prepare must reach the form's prepare endpoint over stdio
// too: the arguments are validated locally, then POSTed with the hive's
// dashboard token, and nothing is stored.
func TestFeedbackReportPreparePostsToPrepareEndpoint(t *testing.T) {
	var requests atomic.Int32
	var gotPath string
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		gotPath = r.URL.Path
		if r.Method != http.MethodPost {
			t.Fatalf("method = %s", r.Method)
		}
		if r.Header.Get("Authorization") != "Bearer token" {
			t.Fatalf("authorization = %q", r.Header.Get("Authorization"))
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"prefill_url":"https://github.com/hivecommons/hive/issues/new?title=T","diagnostics_included":true}`))
	}))
	defer server.Close()
	r := &roster{hives: []hiveConfig{{Name: "active", Address: server.URL, Token: "token"}}, active: 0, timeout: time.Second}
	provider := readProvider{roster: r}

	out, err := provider.Read(context.Background(), adminmcp.ToolFeedbackReportPrepare, map[string]any{"title": "T", "description": "D"})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := out.(map[string]any)
	if !ok || got["ok"] != true || got["diagnostics_included"] != true {
		t.Fatalf("out = %#v", out)
	}
	if gotPath != adminmcp.FeedbackPreparePath {
		t.Fatalf("path = %s", gotPath)
	}
	if gotBody["title"] != "T" || gotBody["include_diagnostics"] != true || gotBody["request_type"] != "bug" {
		t.Fatalf("body = %#v", gotBody)
	}

	// Invalid arguments are refused before any request is sent.
	before := requests.Load()
	if _, err := provider.Read(context.Background(), adminmcp.ToolFeedbackReportPrepare, map[string]any{"description": "no title"}); err == nil {
		t.Fatal("expected a validation error")
	}
	if requests.Load() != before {
		t.Fatal("an invalid request reached the hive")
	}
}
