package adminmcp

import (
	"context"
	"fmt"
	"net/http"
	"unicode/utf8"
)

// The admin MCP's mirror of the dashboard's "Report an Issue" form
// (hivecommons/hive#28612). The hive never authors the issue (#1927,
// zero-scope handoff): both operations only prepare the report. The read
// tool returns the prefilled issues/new URL and the redacted diagnostics
// with nothing stored, so it works whatever the writes switch says; the
// write operation stores the diagnostic bundle on the public hive-feedback
// branch — a real write, so it goes through preview-and-confirm, the writes
// switch and the role checks like every other registered operation.
const (
	// ToolFeedbackReportPrepare prepares a report and stores nothing.
	ToolFeedbackReportPrepare = "feedback_report_prepare"
	// WriteOpFeedbackBundleStore stores the diagnostic bundle and returns
	// the prefilled issue URL that links it.
	WriteOpFeedbackBundleStore = "feedback.bundle_store"

	// FeedbackPreparePath is the endpoint feedback_report_prepare posts to:
	// the form's report handler minus everything that stores.
	FeedbackPreparePath = "/api/feedback/prepare"

	feedbackTitleMaxRunes = 200
	feedbackTypeBug       = "bug"
	feedbackTypeFeature   = "feature"
	feedbackTargetHive    = "hive"
	feedbackTargetDocs    = "docs"
)

// FeedbackReportArgs is the shared argument surface of feedback_report_prepare
// and feedback.bundle_store: what the dashboard's form collects minus the
// browser-only fields (user agent, platform, screenshots, console errors),
// which are left out rather than invented.
type FeedbackReportArgs struct {
	Title               string
	Description         string
	RequestType         string
	TargetRepo          string
	IncludeDiagnostics  bool
	IncludeProjectRepos bool
}

// FeedbackReportArgsFrom validates the arguments both feedback operations
// share. The defaults match the form: request_type bug, target_repo hive,
// diagnostics included, project org/repos not.
func FeedbackReportArgsFrom(args map[string]any) (FeedbackReportArgs, error) {
	if err := rejectUnknownKeys(args, "feedback report arguments", "title", "description", "request_type", "target_repo", "include_diagnostics", "include_project_repos"); err != nil {
		return FeedbackReportArgs{}, err
	}
	out := FeedbackReportArgs{RequestType: feedbackTypeBug, TargetRepo: feedbackTargetHive, IncludeDiagnostics: true}
	title, err := requiredString(args, "title")
	if err != nil {
		return FeedbackReportArgs{}, err
	}
	if utf8.RuneCountInString(title) > feedbackTitleMaxRunes {
		return FeedbackReportArgs{}, fmt.Errorf("title must be %d characters or fewer", feedbackTitleMaxRunes)
	}
	out.Title = title
	description, err := requiredString(args, "description")
	if err != nil {
		return FeedbackReportArgs{}, err
	}
	out.Description = description
	switch t := stringArg(args, "request_type"); t {
	case "":
	case feedbackTypeBug, feedbackTypeFeature:
		out.RequestType = t
	default:
		return FeedbackReportArgs{}, fmt.Errorf("request_type must be %s or %s", feedbackTypeBug, feedbackTypeFeature)
	}
	switch t := stringArg(args, "target_repo"); t {
	case "":
	case feedbackTargetHive, feedbackTargetDocs:
		out.TargetRepo = t
	default:
		return FeedbackReportArgs{}, fmt.Errorf("target_repo must be %s or %s", feedbackTargetHive, feedbackTargetDocs)
	}
	if v, ok := boolArg(args, "include_diagnostics"); ok {
		out.IncludeDiagnostics = v
	}
	if v, ok := boolArg(args, "include_project_repos"); ok {
		out.IncludeProjectRepos = v
	}
	return out, nil
}

// Body is the request both operations send: the same shape the dashboard's
// form posts, minus the browser-only fields. The report handler collects the
// hive-side diagnostics server-side when the request asks for them and
// supplies none, so the caller never types them.
func (a FeedbackReportArgs) Body() map[string]any {
	return map[string]any{
		"title":                 a.Title,
		"description":           a.Description,
		"request_type":          a.RequestType,
		"target_repo":           a.TargetRepo,
		"include_diagnostics":   a.IncludeDiagnostics,
		"include_project_repos": a.IncludeProjectRepos,
	}
}

// feedbackReportSchema describes the arguments both operations accept.
func feedbackReportSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"title": map[string]any{"type": "string", "minLength": 1, "maxLength": feedbackTitleMaxRunes, "description": "The issue title, as the form's Title field."},
			"description": map[string]any{
				"type":        "string",
				"minLength":   1,
				"description": "What went wrong or what you want, as the form's Description field. Redacted like the form before anything reaches GitHub.",
			},
			"request_type": map[string]any{
				"type": "string", "enum": []string{feedbackTypeBug, feedbackTypeFeature},
				"description": fmt.Sprintf("bug or feature (default %s), as the form's Type choice.", feedbackTypeBug),
			},
			"target_repo": map[string]any{
				"type": "string", "enum": []string{feedbackTargetHive, feedbackTargetDocs},
				"description": fmt.Sprintf("hive or docs (default %s): where the issue is filed, as the form's Target choice.", feedbackTargetHive),
			},
			"include_diagnostics": map[string]any{
				"type":        "boolean",
				"description": "Include the hive-side diagnostics the form collects (version, commit, channel, ACMM level, hive ID, hosted and hub-linked flags, agents with backend, model and state), gathered server-side. Default true.",
			},
			"include_project_repos": map[string]any{
				"type":        "boolean",
				"description": "Also include each agent's project org/repos in the diagnostics, as the form's optional opt-in. Default false.",
			},
		},
		"required":             []string{"title", "description"},
		"additionalProperties": false,
	}
}

// FeedbackPrepareRequestBody validates feedback_report_prepare's arguments
// and returns the body its POST carries, so the HTTP and stdio transports
// send the same request the dashboard provider does.
func FeedbackPrepareRequestBody(args map[string]any) (map[string]any, error) {
	parsed, err := FeedbackReportArgsFrom(args)
	if err != nil {
		return nil, err
	}
	return parsed.Body(), nil
}

// feedbackBundleStoreOp stores the diagnostic bundle through the form's own
// POST /api/feedback/report. The endpoint stores the redacted bundle on the
// public hive-feedback branch of the target repository (a hub-linked hive
// relays it to the hub first) and answers with the prefilled issues/new URL
// plus the bundle link. It never creates the issue.
type feedbackBundleStoreOp struct{}

func (feedbackBundleStoreOp) Name() string { return WriteOpFeedbackBundleStore }
func (feedbackBundleStoreOp) Description() string {
	return "Store the diagnostic bundle for a bug report or feature request through POST /api/feedback/report, as the dashboard's Report an Issue form does, and return the prefilled GitHub issue URL that links it. The redacted bundle is committed to the public hive-feedback branch of hivecommons/hive or hivecommons/docs (a hub-linked hive relays it to the hub). The hive never creates the issue: you open the prefilled URL and submit it as yourself. Call feedback_report_prepare first to see exactly what the diagnostics will contain."
}
func (feedbackBundleStoreOp) InputSchema() map[string]any { return feedbackReportSchema() }

func (op feedbackBundleStoreOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	parsed, err := FeedbackReportArgsFrom(args)
	if err != nil {
		return WritePreview{}, err
	}
	target := "hivecommons/hive"
	if parsed.TargetRepo == feedbackTargetDocs {
		target = "hivecommons/docs"
	}
	diagnostics := "the hive-side diagnostics (see feedback_report_prepare for what they are)"
	if !parsed.IncludeDiagnostics {
		diagnostics = "no diagnostics"
	} else if parsed.IncludeProjectRepos {
		diagnostics = "the hive-side diagnostics including each agent's project org/repos"
	}
	return WritePreview{
		Operation: op.Name(),
		Summary:   fmt.Sprintf("Store the %s diagnostic bundle for %q and return the prefilled issue URL", parsed.RequestType, parsed.Title),
		Target:    target,
		Request:   WriteRequest{Method: http.MethodPost, Path: "/api/feedback/report", Body: parsed.Body()},
		Effects: []string{
			"The redacted diagnostic bundle (" + diagnostics + ") is committed to the public hive-feedback branch of " + target + ", or relayed to the hub first on a hub-linked hive.",
			"The answer carries the prefilled " + target + " issues/new URL with the title, description, type and a link to the stored bundle; when the bundle could not be stored it carries the redacted diagnostics to paste instead.",
			"No issue is created: the hive holds no credential that authors one (#1927). You submit the prefilled URL on GitHub as yourself.",
			"The request runs through the form's own handler, so it is attributed to you, redacted and size-capped exactly like a dashboard submission, and audited as feedback_submit.",
		},
		WideningDisclosure:  "Public disclosure: the stored bundle lands on a public branch of " + target + ". It is redacted by the same rules as the form and contains no credential material, but it does name this hive's agents, models and hive ID unless include_diagnostics is false.",
		ConfirmationMessage: fmt.Sprintf("Confirm storing the diagnostic bundle for %q (%s, target %s) on the public hive-feedback branch of %s.", parsed.Title, parsed.RequestType, parsed.TargetRepo, target),
		Details: map[string]any{
			"title":                 parsed.Title,
			"request_type":          parsed.RequestType,
			"target_repo":           parsed.TargetRepo,
			"include_diagnostics":   parsed.IncludeDiagnostics,
			"include_project_repos": parsed.IncludeProjectRepos,
			"preview_tool":          ToolFeedbackReportPrepare,
		},
	}, nil
}
