package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/adminmcp"
)

// The stdio binary posts feedback_report_prepare to the store-nothing endpoint
// and refuses bad arguments before it sends anything.
func TestFeedbackReportPreparePostsToPrepareEndpoint(t *testing.T) {
	requests := 0
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodPost || r.URL.Path != adminmcp.FeedbackPreparePath {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()
	provider := readProvider{roster: &roster{hives: []hiveConfig{{Name: "active", Address: server.URL, Token: "token"}}, timeout: time.Second}}

	if _, err := provider.Read(context.Background(), adminmcp.ToolFeedbackReportPrepare, map[string]any{"title": "T"}); err == nil || requests != 0 {
		t.Fatalf("err = %v, requests = %d", err, requests)
	}
	out, err := provider.Read(context.Background(), adminmcp.ToolFeedbackReportPrepare, map[string]any{"title": "T", "description": "D", "type": "bug"})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := out.(map[string]any); got["ok"] != true || body["request_type"] != "bug" {
		t.Fatalf("out = %#v body = %#v", out, body)
	}
}
