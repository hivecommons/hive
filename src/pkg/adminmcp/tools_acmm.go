package adminmcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	ToolACMMEvaluation   = "acmm_evaluation_read"
	acmmFileIssuesOpName = "acmm.file_issues"
	acmmIssuePlanRead    = "acmm_issue_plan_internal"
	ACMMIssuesPath       = "/api/acmm/issues"
)

// ACMMFilingTimeout is how long a client waits for one confirmed batch of ACMM
// issues. The hive ends the batch itself, after the per-issue limit times the
// number of issues, and its answer names each issue that failed. A client that
// gives up sooner loses that answer (hivecommons/hive#28864).
const ACMMFilingTimeout = 30 * time.Minute

// ACMMIssueSelection is shared by the preview operation and its dashboard read.
type ACMMIssueSelection struct {
	Repo           string   `json:"repo"`
	CriterionIDs   []string `json:"criterion_ids,omitempty"`
	AllRecommended bool     `json:"all_recommended,omitempty"`
	Levels         []int    `json:"levels,omitempty"`
}

func (s ACMMIssueSelection) Validate() error {
	if strings.TrimSpace(s.Repo) == "" {
		return fmt.Errorf("repo is required")
	}
	if s.AllRecommended == (len(s.CriterionIDs) != 0) {
		return fmt.Errorf("choose exactly one of criterion_ids and all_recommended=true")
	}
	for _, level := range s.Levels {
		if level < 0 || level > 6 {
			return fmt.Errorf("levels must be between 0 and 6")
		}
	}
	return nil
}

// ACMMIssueBatch freezes the target and the actionable rows the owner saw.
type ACMMIssueBatch struct {
	Repo      string          `json:"repo"`
	Tracker   string          `json:"tracker"`
	Team      string          `json:"team,omitempty"`
	Items     []ACMMIssueItem `json:"items"`
	PreviewID string          `json:"preview_id,omitempty"`
}

// ACMMIssueItem is a preview decision or the outcome of an individual filing.
type ACMMIssueItem struct {
	CriterionID string `json:"criterion_id"`
	Level       int    `json:"level"`
	Title       string `json:"title,omitempty"`
	Action      string `json:"action"`
	Reason      string `json:"reason,omitempty"`
	Number      int    `json:"issue_number,omitempty"`
	URL         string `json:"issue_url,omitempty"`
	Identifier  string `json:"identifier,omitempty"`
	Error       string `json:"error,omitempty"`
	// LabelsMissing names the labels a created GitHub issue was filed
	// without because they could not be created or found (#25113). An
	// issue missing ai-fix-requested may never reach the work queue.
	LabelsMissing []string `json:"labels_missing,omitempty"`
}

// ACMMReadPath is used by both admin MCP transports. The plan read is only
// used by write_preview, not exposed as a tool.
func ACMMReadPath(tool string, args map[string]any) (path string, matched bool, err error) {
	q := url.Values{}
	switch tool {
	case ToolACMMEvaluation:
		if v, ok := args["repo"]; ok {
			repo, valid := v.(string)
			if !valid || strings.TrimSpace(repo) == "" {
				return "", true, fmt.Errorf("repo must be a non-empty repository name")
			}
			q.Set("repo", repo)
		}
		if v, ok := args["refresh"]; ok {
			refresh, valid := v.(bool)
			if !valid {
				return "", true, fmt.Errorf("refresh must be a boolean")
			}
			if refresh {
				q.Set("refresh", "1")
			}
		}
		q.Set("view", "criteria")
		return "/api/acmm/evaluation?" + q.Encode(), true, nil
	case acmmIssuePlanRead:
		selection, ok := args["selection"].(string)
		if !ok {
			return "", true, fmt.Errorf("missing ACMM issue selection")
		}
		q.Set("selection", selection)
		return ACMMIssuesPath + "?" + q.Encode(), true, nil
	default:
		return "", false, nil
	}
}

type acmmFileIssuesOp struct{}

func (acmmFileIssuesOp) Name() string { return acmmFileIssuesOpName }
func (acmmFileIssuesOp) Description() string {
	return "File ACMM gap issues on the configured tracker. Verified owner only. Choose criterion_ids or all_recommended=true, with optional levels (0–6). Preview is read-only; confirmed GitHub issues normally carry ai-fix-requested."
}
func (acmmFileIssuesOp) InputSchema() map[string]any {
	return map[string]any{
		"type": "object", "required": []string{"repo"}, "additionalProperties": false,
		"properties": map[string]any{
			"repo":            map[string]any{"type": "string", "description": "One evaluated repository, as name or owner/name."},
			"criterion_ids":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1},
			"all_recommended": map[string]any{"type": "boolean", "description": "Select only failing criteria with a recommend verdict."},
			"levels":          map[string]any{"type": "array", "items": map[string]any{"type": "integer", "minimum": 0, "maximum": 6}},
		},
	}
}

func (acmmFileIssuesOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	for key := range args {
		switch key {
		case "repo", "criterion_ids", "all_recommended", "levels":
			if args[key] != nil {
				continue
			}
			return WritePreview{}, fmt.Errorf("%s cannot be null", key)
		default:
			return WritePreview{}, fmt.Errorf("unknown ACMM issue argument %q", key)
		}
	}
	var selection ACMMIssueSelection
	if err := copyACMMJSON(args, &selection); err != nil {
		return WritePreview{}, fmt.Errorf("invalid ACMM issue selection: %w", err)
	}
	if err := selection.Validate(); err != nil {
		return WritePreview{}, err
	}
	return WritePreview{Operation: acmmFileIssuesOpName, Request: WriteRequest{Method: http.MethodPost, Path: ACMMIssuesPath}}, nil
}

func (op acmmFileIssuesOp) PreviewWithProvider(ctx context.Context, args map[string]any, provider Provider) (WritePreview, error) {
	preview, err := op.Preview(ctx, args)
	if err != nil {
		return WritePreview{}, err
	}
	if provider == nil {
		return WritePreview{}, fmt.Errorf("ACMM issue preview requires a hive connection")
	}
	selection, err := json.Marshal(args)
	if err != nil {
		return WritePreview{}, err
	}
	data, err := provider.Read(ctx, acmmIssuePlanRead, map[string]any{"selection": string(selection)})
	if err != nil {
		return WritePreview{}, err
	}
	details, ok := data.(map[string]any)
	if !ok {
		return WritePreview{}, fmt.Errorf("hive did not return an ACMM issue plan")
	}
	var plan ACMMIssueBatch
	if err := copyACMMJSON(details, &plan); err != nil {
		return WritePreview{}, err
	}
	if plan.Repo == "" || plan.Tracker == "" || plan.Items == nil || plan.PreviewID == "" {
		return WritePreview{}, fmt.Errorf("hive did not return an ACMM issue plan")
	}
	preview.Target = plan.Repo + " (" + plan.Tracker + ")"
	preview.Summary = "File or reuse ACMM gap issues for " + plan.Repo
	preview.Request.Body = map[string]any{"preview_id": plan.PreviewID}
	// Use the original decoded JSON values so the shared MCP scrubber
	// traverses all fields and never persists a credential-shaped value.
	preview.Details = details
	preview.Effects = []string{"Only the listed create and reuse decisions are confirmed; skips are not filed.", "GitHub may add a consolidation comment when it reuses a matching issue, including one opened since preview.", "The result reports each filing or failure separately."}
	preview.WideningDisclosure = "New GitHub gap issues normally carry ai-fix-requested, so agents may start on them immediately. Linear issues and personal-account merge-queue guidance do not get that GitHub label."
	preview.ConfirmationMessage = "Confirm filing or reusing the listed ACMM gap issues?"
	return preview, nil
}

func copyACMMJSON(data any, dst any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}
