package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

// Approvals desk (hivecommons/hive#23378): the operator-lane inbox of tool and
// agent requests the approval policy queued for a human decision. One read and
// two writes on the dashboard API (src/pkg/dashboard/api_approvals.go), all
// gated by requireOwnerRole: a non-owner gets an APIError carrying 403 on the
// read as well as on both writes.

const (
	approvalsPath       = "/api/approvals"
	approvalResolvePath = "/api/approvals/resolve"
	approvalBulkPath    = "/api/approvals/bulk"

	// MaxBulkApprovals is the server's per-request cap on a bulk resolve
	// (maxBulkApprovalsPerRequest in src/pkg/dashboard/api_approvals.go). A
	// larger request is refused whole with a 400, so callers check it first.
	MaxBulkApprovals = 200
)

// ApprovalRow is one pending request, per dashboard/openapi.json and the
// server's ApprovalRow.
type ApprovalRow struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Tool      string `json:"tool"`
	Agent     string `json:"agent"`
	Repo      string `json:"repo,omitempty"`
	Number    int    `json:"number,omitempty"`
	Title     string `json:"title,omitempty"`
	Rationale string `json:"rationale"`
	QueuedAt  string `json:"queued_at"`
	// ExpiresAt is empty when the inbox has no TTL.
	ExpiresAt string `json:"expires_at,omitempty"`
	ACMMLevel int    `json:"acmm_level"`
	// Rule and RuleAction name the operator rule that would resolve this item
	// under the CURRENT rule set; both are empty when no rule matches.
	Rule       string `json:"rule,omitempty"`
	RuleAction string `json:"rule_action,omitempty"`
	// PolicyBug marks an item queued on a hive at ACMM L6+, which the server
	// treats as a misconfiguration signal rather than a normal wait.
	PolicyBug bool `json:"policy_bug,omitempty"`
}

// Approvals is the GET /api/approvals body. Enabled is false, with no items,
// when the approval desk is not configured on the hive.
type Approvals struct {
	Enabled        bool          `json:"enabled"`
	Count          int           `json:"count"`
	Items          []ApprovalRow `json:"items"`
	RuleChips      []string      `json:"rule_chips"`
	PolicyBugCount int           `json:"policy_bug_count"`
	ACMMLevel      int           `json:"acmm_level"`
}

// ApprovalResolution is the 200 body of POST /api/approvals/resolve.
type ApprovalResolution struct {
	OK         bool   `json:"ok"`
	ID         string `json:"id"`
	Approved   bool   `json:"approved"`
	ResolvedAt string `json:"resolved_at"`
	Pending    int    `json:"pending"`
}

// ApprovalItemResult is the outcome of one id in a bulk resolve.
type ApprovalItemResult struct {
	ID    string `json:"id"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// ApprovalBulkResult is the 200 body of POST /api/approvals/bulk.
//
// A 200 is NOT success for every id: the server resolves each id on its own and
// reports partial failure (an id another operator resolved first, or one that
// expired) per item, with the top-level ok still true. Read Results.
type ApprovalBulkResult struct {
	Results  []ApprovalItemResult `json:"results"`
	Resolved int                  `json:"resolved"`
	Pending  int                  `json:"pending"`
}

type approvalResolveRequest struct {
	ID       string `json:"id"`
	Approved bool   `json:"approved"`
}

type approvalBulkRequest struct {
	IDs      []string `json:"ids"`
	Approved bool     `json:"approved"`
}

// Approvals reads the pending approvals via GET /api/approvals. Owner-only.
func (c *Client) Approvals(ctx context.Context) (Approvals, error) {
	var out Approvals
	if err := c.getJSON(ctx, approvalsPath, &out); err != nil {
		return Approvals{}, err
	}
	return out, nil
}

// ResolveApproval approves (approved=true) or denies one pending request via
// POST /api/approvals/resolve. Owner-only. Besides 403, the server answers 404
// for an unknown id or a disabled desk, 409 for an id already resolved and 410
// for one that expired; ApprovalErrorText phrases each.
func (c *Client) ResolveApproval(ctx context.Context, id string, approved bool) (ApprovalResolution, error) {
	if id == "" {
		return ApprovalResolution{}, fmt.Errorf("POST %s: id is required", approvalResolvePath)
	}
	var out ApprovalResolution
	if err := c.postJSON(ctx, approvalResolvePath, approvalResolveRequest{ID: id, Approved: approved}, &out); err != nil {
		return ApprovalResolution{}, err
	}
	return out, nil
}

// ResolveApprovals approves or denies several pending requests in one
// POST /api/approvals/bulk. Owner-only. The returned error covers the request as
// a whole; per-id failures are in the result (see ApprovalBulkResult).
func (c *Client) ResolveApprovals(ctx context.Context, ids []string, approved bool) (ApprovalBulkResult, error) {
	if len(ids) == 0 {
		return ApprovalBulkResult{}, fmt.Errorf("POST %s: at least one id is required", approvalBulkPath)
	}
	if len(ids) > MaxBulkApprovals {
		return ApprovalBulkResult{}, fmt.Errorf("POST %s: %d ids exceeds the server's limit of %d", approvalBulkPath, len(ids), MaxBulkApprovals)
	}
	var out ApprovalBulkResult
	if err := c.postJSON(ctx, approvalBulkPath, approvalBulkRequest{IDs: ids, Approved: approved}, &out); err != nil {
		return ApprovalBulkResult{}, err
	}
	return out, nil
}

// ApprovalErrorText phrases a failed approvals call for an operator, naming the
// status codes the approvals handlers give a meaning to and falling back to the
// error itself for anything else.
func ApprovalErrorText(err error) string {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return err.Error()
	}
	switch apiErr.StatusCode {
	case http.StatusForbidden:
		return "owner access required"
	case http.StatusNotFound:
		return "not pending (unknown request, or the approval desk is disabled)"
	case http.StatusConflict:
		return "already resolved"
	case http.StatusGone:
		return "expired"
	}
	return err.Error()
}
