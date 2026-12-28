package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/adminmcp"
)

// TestStdioStageTrackerReadStarred: the stdio server reads the caller's stars
// for starred, as the dashboard's own MCP endpoint does.
func TestStdioStageTrackerReadStarred(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/stars" {
			_, _ = io.WriteString(w, `{"stars":["o/r#1"]}`)
			return
		}
		_, _ = io.WriteString(w, `{"stages":[],"items":[{"repo":"O/R","number":1,"kind":"issue"},{"repo":"o/r","number":2,"kind":"pr"}]}`)
	}))
	defer server.Close()
	r := &roster{hives: []hiveConfig{{Name: "active", Address: server.URL, Token: "token"}}, active: 0, timeout: time.Second}
	got, err := (readProvider{roster: r}).Read(context.Background(), adminmcp.ToolStageTrackerRead, map[string]any{"starred": true})
	if err != nil {
		t.Fatal(err)
	}
	var nums []int
	for _, item := range got.(map[string]any)["items"].([]any) {
		nums = append(nums, int(item.(map[string]any)["number"].(float64)))
	}
	if !slices.Equal(nums, []int{1}) {
		t.Fatalf("starred: items = %v, want [1]", nums)
	}
}
