package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

// TestApprovalsRequests pins each approvals call's method, path and body
// against the routes in src/pkg/dashboard/api_approvals.go, and that the
// response decodes, including a bulk 200 that reports a per-id failure.
func TestApprovalsRequests(t *testing.T) {
	tests := []struct {
		name     string
		call     func(*Client) (any, error)
		method   string
		path     string
		body     string
		response string
		want     any
	}{
		{
			name:   "list",
			call:   func(c *Client) (any, error) { return c.Approvals(context.Background()) },
			method: http.MethodGet,
			path:   "/api/approvals",
			response: `{"enabled":true,"count":1,"items":[{"id":"ap-1","kind":"agent-tool","tool":"gh-merge",` +
				`"agent":"fixer","repo":"acme/app","number":42,"title":"Merge PR","rationale":"merge needs review",` +
				`"queued_at":"2026-12-12T10:00:00Z","expires_at":"2026-12-13T10:00:00Z","acmm_level":6,` +
				`"rule":"deps","rule_action":"approve","policy_bug":true}],"rule_chips":["deps"],"policy_bug_count":1,"acmm_level":6}`,
			want: Approvals{Enabled: true, Count: 1, Items: []ApprovalRow{{
				ID: "ap-1", Kind: "agent-tool", Tool: "gh-merge", Agent: "fixer", Repo: "acme/app", Number: 42,
				Title: "Merge PR", Rationale: "merge needs review", QueuedAt: "2026-12-12T10:00:00Z",
				ExpiresAt: "2026-12-13T10:00:00Z", ACMMLevel: 6, Rule: "deps", RuleAction: "approve", PolicyBug: true,
			}}, RuleChips: []string{"deps"}, PolicyBugCount: 1, ACMMLevel: 6},
		},
		{
			name:     "resolve one",
			call:     func(c *Client) (any, error) { return c.ResolveApproval(context.Background(), "ap-1", false) },
			method:   http.MethodPost,
			path:     "/api/approvals/resolve",
			body:     `{"id":"ap-1","approved":false}`,
			response: `{"ok":true,"id":"ap-1","approved":false,"resolved_at":"2026-12-12T11:00:00Z","pending":0}`,
			want:     ApprovalResolution{OK: true, ID: "ap-1", ResolvedAt: "2026-12-12T11:00:00Z"},
		},
		{
			name: "resolve many",
			call: func(c *Client) (any, error) {
				return c.ResolveApprovals(context.Background(), []string{"ap-1", "ap-2"}, true)
			},
			method:   http.MethodPost,
			path:     "/api/approvals/bulk",
			body:     `{"ids":["ap-1","ap-2"],"approved":true}`,
			response: `{"ok":true,"results":[{"id":"ap-1","ok":true},{"id":"ap-2","ok":false,"error":"already resolved"}],"resolved":1,"pending":3}`,
			want: ApprovalBulkResult{Results: []ApprovalItemResult{
				{ID: "ap-1", OK: true}, {ID: "ap-2", Error: "already resolved"},
			}, Resolved: 1, Pending: 3},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotMethod, gotPath, gotBody string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod, gotPath = r.Method, r.URL.Path
				raw, _ := io.ReadAll(r.Body)
				gotBody = string(raw)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tt.response)
			}))
			defer server.Close()

			got, err := tt.call(newTestClient(t, server, "tok"))
			if err != nil {
				t.Fatalf("call = %v, want nil", err)
			}
			if gotMethod != tt.method || gotPath != tt.path {
				t.Errorf("request = %s %s, want %s %s", gotMethod, gotPath, tt.method, tt.path)
			}
			if gotBody != tt.body {
				t.Errorf("body = %q, want %q", gotBody, tt.body)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("result = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestApprovalsRejectsRequestsTheServerWouldRefuse: an empty or over-limit
// resolve fails before anything is sent.
func TestApprovalsRejectsRequestsTheServerWouldRefuse(t *testing.T) {
	var sent atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { sent.Add(1) }))
	defer server.Close()
	c := newTestClient(t, server, "tok")

	if _, err := c.ResolveApproval(context.Background(), "", true); err == nil {
		t.Error("ResolveApproval with no id returned nil")
	}
	if _, err := c.ResolveApprovals(context.Background(), nil, true); err == nil {
		t.Error("ResolveApprovals with no ids returned nil")
	}
	tooMany := make([]string, MaxBulkApprovals+1)
	for i := range tooMany {
		tooMany[i] = "id"
	}
	if _, err := c.ResolveApprovals(context.Background(), tooMany, true); err == nil {
		t.Errorf("ResolveApprovals with %d ids returned nil", len(tooMany))
	}
	if n := sent.Load(); n != 0 {
		t.Errorf("%d requests sent for calls that should fail locally", n)
	}
}

// TestApprovalErrorText: each status the approvals handlers give a meaning to
// is named; anything else falls back to the error itself.
func TestApprovalErrorText(t *testing.T) {
	apiErr := func(code int) error {
		return &APIError{StatusCode: code, Method: http.MethodPost, Path: approvalResolvePath}
	}
	tests := []struct {
		err  error
		want string
	}{
		{apiErr(http.StatusForbidden), "owner access required"},
		{apiErr(http.StatusNotFound), "not pending (unknown request, or the approval desk is disabled)"},
		{apiErr(http.StatusConflict), "already resolved"},
		{apiErr(http.StatusGone), "expired"},
		{apiErr(http.StatusBadGateway), "POST /api/approvals/resolve: Bad Gateway"},
		{errors.New("dial tcp: refused"), "dial tcp: refused"},
	}
	for _, tt := range tests {
		if got := ApprovalErrorText(tt.err); got != tt.want {
			t.Errorf("ApprovalErrorText(%v) = %q, want %q", tt.err, got, tt.want)
		}
	}

	// The status survives the real request path, not only a hand-built error.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"already resolved"}`, http.StatusConflict)
	}))
	defer server.Close()
	_, err := newTestClient(t, server, "tok").ResolveApproval(context.Background(), "ap-1", true)
	if got := ApprovalErrorText(err); !strings.Contains(got, "already resolved") {
		t.Errorf("409 from the server phrased as %q", got)
	}
}
