package adminmcp

import (
	"context"
	"fmt"
	"net/http"
	"unicode/utf8"
)

const (
	WriteOpFeedbackReport = "feedback.report"

	// ToolFeedbackReportPrepare is the read half: it returns the report and
	// the diagnostics values for the person to see, and stores nothing.
	ToolFeedbackReportPrepare = "feedback_report_prepare"

	feedbackReportPath = "/api/feedback/report"
	// FeedbackPreparePath is the store-nothing endpoint both transports post
	// ToolFeedbackReportPrepare to.
	FeedbackPreparePath = "/api/feedback/prepare"

	// feedbackReportMaxTitleRunes and feedbackReportMaxDescriptionRunes mirror
	// the limits the dashboard form's endpoint enforces (validateFeedbackRequest
	// and sanitizeFeedbackRequest in pkg/dashboard), so a preview that succeeds
	// is not silently truncated at confirmation.
	feedbackReportMaxTitleRunes       = 200
	feedbackReportMaxDescriptionRunes = 5000

	feedbackReportTypeBug     = "bug"
	feedbackReportTypeFeature = "feature"

	feedbackReportTargetHive = "hive"
	feedbackReportTargetDocs = "docs"
)

// feedbackReportDiagnosticsKeys are the hive-side fields of the diagnostics
// object ToolFeedbackReportPrepare returns. Browser-only fields (user agent,
// platform, language, screen and window size, page) are refused: a caller over
// the admin MCP has none to report.
var feedbackReportDiagnosticsKeys = []string{"version", "commit", "channel", "acmm_level", "hive_id", "hosted", "hub_linked", "agent_count", "agents", "include_project_repos"}

// feedbackReportDiagnosticsDisclosure lists the hive-side diagnostic fields a
// report can carry, with the same why the dashboard form's disclosure table
// shows.
func feedbackReportDiagnosticsDisclosure(includeProjectRepos bool) []map[string]string {
	rows := []map[string]string{
		{"field": "Version", "why": "so maintainers can reproduce on the same dashboard release build"},
		{"field": "Commit", "why": "so maintainers can inspect the exact code revision"},
		{"field": "Release channel", "why": "so maintainers know which update stream you are running"},
		{"field": "ACMM level", "why": "so maintainers can match the dashboard policy mode"},
		{"field": "Hive ID", "why": "so hub operators can correlate this report with this hive only"},
		{"field": "Hosted flag", "why": "so maintainers know whether this is a hosted or self-managed dashboard"},
		{"field": "Hub-linked flag", "why": "so maintainers can follow the same relay path"},
		{"field": "Agent count", "why": "so maintainers can spot empty or unexpectedly large agent sets"},
		{"field": "Agent names, backend, model, and state", "why": "so maintainers can reproduce the affected agent configuration"},
	}
	if includeProjectRepos {
		rows = append(rows,
			map[string]string{"field": "Project repo for each agent", "why": "so the report shows the project context you opted in to sharing"},
			map[string]string{"field": "Project org for each agent", "why": "so the report shows the project context you opted in to sharing"},
		)
	}
	return rows
}

func feedbackReportTargetRepo(target string) string {
	if target == feedbackReportTargetDocs {
		return "hivecommons/docs"
	}
	return "hivecommons/hive"
}

// feedbackReportText is what feedback.report and ToolFeedbackReportPrepare
// both take: the form's title, description, type and target.
type feedbackReportText struct {
	title, description, requestType, target string
}

func parseFeedbackReportText(args map[string]any) (feedbackReportText, error) {
	var out feedbackReportText
	var err error
	if out.title, err = requiredString(args, "title"); err != nil {
		return out, err
	}
	if utf8.RuneCountInString(out.title) > feedbackReportMaxTitleRunes {
		return out, fmt.Errorf("title must be %d characters or fewer", feedbackReportMaxTitleRunes)
	}
	if out.description, err = requiredString(args, "description"); err != nil {
		return out, err
	}
	if utf8.RuneCountInString(out.description) > feedbackReportMaxDescriptionRunes {
		return out, fmt.Errorf("description must be %d characters or fewer", feedbackReportMaxDescriptionRunes)
	}
	out.requestType = stringArg(args, "type")
	if out.requestType != feedbackReportTypeBug && out.requestType != feedbackReportTypeFeature {
		return out, fmt.Errorf("type must be %s or %s", feedbackReportTypeBug, feedbackReportTypeFeature)
	}
	out.target = stringArg(args, "target")
	if out.target == "" {
		out.target = feedbackReportTargetHive
	}
	if out.target != feedbackReportTargetHive && out.target != feedbackReportTargetDocs {
		return out, fmt.Errorf("target must be %s or %s", feedbackReportTargetHive, feedbackReportTargetDocs)
	}
	return out, nil
}

// optionalFeedbackBool reads one optional flag. A value that is not a boolean
// is refused, not defaulted: these flags decide what a public report carries.
func optionalFeedbackBool(args map[string]any, key string, fallback bool) (bool, error) {
	if _, present := args[key]; !present {
		return fallback, nil
	}
	v, ok := boolArg(args, key)
	if !ok {
		return false, fmt.Errorf("%s must be true or false", key)
	}
	return v, nil
}

func (t feedbackReportText) body(includeDiagnostics bool) map[string]any {
	return map[string]any{
		"title":               t.title,
		"description":         t.description,
		"request_type":        t.requestType,
		"target_repo":         t.target,
		"include_diagnostics": includeDiagnostics,
	}
}

func feedbackReportTextProperties() map[string]any {
	return map[string]any{
		"title":       map[string]any{"type": "string", "minLength": 1, "maxLength": feedbackReportMaxTitleRunes, "description": "The report title, as the form's Title field."},
		"description": map[string]any{"type": "string", "minLength": 1, "maxLength": feedbackReportMaxDescriptionRunes, "description": "The report body, as the form's Description field."},
		"type":        map[string]any{"type": "string", "enum": []string{feedbackReportTypeBug, feedbackReportTypeFeature}, "description": "bug or feature, as the form's feedback type."},
		"target":      map[string]any{"type": "string", "enum": []string{feedbackReportTargetHive, feedbackReportTargetDocs}, "description": "hive (hivecommons/hive, the default) or docs (hivecommons/docs), as the form's target."},
	}
}

func feedbackPrepareProperties() map[string]any {
	props := feedbackReportTextProperties()
	props["include_diagnostics"] = map[string]any{"type": "boolean", "description": "Include the hive-side diagnostics in the prepared report (default true)."}
	props["include_project_repos"] = map[string]any{"type": "boolean", "description": "Also include each agent's project org/repos in the diagnostics (default false), as the form's optional project context."}
	return props
}

// FeedbackPrepareBody validates ToolFeedbackReportPrepare's arguments and
// returns the body both transports post to FeedbackPreparePath.
func FeedbackPrepareBody(args map[string]any) (map[string]any, error) {
	if err := rejectUnknownKeys(args, ToolFeedbackReportPrepare, "title", "description", "type", "target", "include_diagnostics", "include_project_repos"); err != nil {
		return nil, err
	}
	text, err := parseFeedbackReportText(args)
	if err != nil {
		return nil, err
	}
	includeDiagnostics, err := optionalFeedbackBool(args, "include_diagnostics", true)
	if err != nil {
		return nil, err
	}
	includeProjectRepos, err := optionalFeedbackBool(args, "include_project_repos", false)
	if err != nil {
		return nil, err
	}
	body := text.body(includeDiagnostics)
	body["include_project_repos"] = includeProjectRepos
	return body, nil
}

// shownFeedbackDiagnostics returns the diagnostics object feedback.report will
// send, or nil when the report carries none. The object is the values
// ToolFeedbackReportPrepare returned and the person was shown; asking for
// diagnostics without it is refused, because the hive adds no value itself.
func shownFeedbackDiagnostics(args map[string]any) (map[string]any, error) {
	raw, present := args["diagnostics"]
	diagnostics, isObject := raw.(map[string]any)
	if present && !isObject {
		return nil, fmt.Errorf("diagnostics must be the object %s returned", ToolFeedbackReportPrepare)
	}
	if err := rejectUnknownKeys(diagnostics, "diagnostics", feedbackReportDiagnosticsKeys...); err != nil {
		return nil, err
	}
	hasValues := false
	for key := range diagnostics {
		hasValues = hasValues || key != "include_project_repos"
	}
	include, err := optionalFeedbackBool(args, "include_diagnostics", present)
	if err != nil {
		return nil, err
	}
	if !include {
		return nil, nil
	}
	if !hasValues {
		return nil, fmt.Errorf("diagnostics are included only when you send the values the person was shown: call %s, show them the diagnostics it returns, then pass that object as diagnostics; or leave include_diagnostics out to send the title and description only", ToolFeedbackReportPrepare)
	}
	return diagnostics, nil
}

type feedbackReportOp struct{}

func (feedbackReportOp) Name() string { return WriteOpFeedbackReport }

func (feedbackReportOp) Description() string {
	return "Store a bug report or feature request like the dashboard's Report an Issue form, through POST " + feedbackReportPath + ". The hive stores the diagnostic bundle on the public hive-feedback branch with its GitHub App installation token and returns the prefilled GitHub issues/new link, which you open and submit as yourself; the hive never creates the issue. The bundle carries only the diagnostics you pass: call " + ToolFeedbackReportPrepare + " first, show the person its diagnostics object, and pass that object as diagnostics. Without it the report has no diagnostics. Nothing is stored until you confirm."
}

func (feedbackReportOp) InputSchema() map[string]any {
	props := feedbackReportTextProperties()
	props["diagnostics"] = map[string]any{"type": "object", "description": "The diagnostics object " + ToolFeedbackReportPrepare + " returned, after the person saw it and agreed to share it publicly. Leave it out to send no diagnostics."}
	props["include_diagnostics"] = map[string]any{"type": "boolean", "description": "Defaults to true when diagnostics is given and false when it is not. true without diagnostics is refused."}
	return map[string]any{
		"type":                 "object",
		"properties":           props,
		"required":             []string{"title", "description", "type"},
		"additionalProperties": false,
	}
}

func (op feedbackReportOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	if err := rejectUnknownKeys(args, op.Name(), "title", "description", "type", "target", "diagnostics", "include_diagnostics"); err != nil {
		return WritePreview{}, err
	}
	text, err := parseFeedbackReportText(args)
	if err != nil {
		return WritePreview{}, err
	}
	diagnostics, err := shownFeedbackDiagnostics(args)
	if err != nil {
		return WritePreview{}, err
	}

	targetRepo := feedbackReportTargetRepo(text.target)
	body := text.body(diagnostics != nil)
	details := map[string]any{
		"title":               text.title,
		"description":         text.description,
		"request_type":        text.requestType,
		"target_repo":         targetRepo,
		"include_diagnostics": diagnostics != nil,
	}
	effects := []string{
		"The hive stores the report as a diagnostic bundle on the public hive-feedback branch of " + targetRepo + " with its GitHub App installation token (a hub-linked hive relays it to the hub), exactly like the dashboard's Report an Issue form. When no bundle can be stored, the write returns the redacted report as bundle_markdown to paste into the issue instead.",
		"The write returns the prefilled " + targetRepo + "/issues/new link carrying the title, description, type and labels. You open it and submit the issue on GitHub as yourself; the hive never creates the issue, with any credential.",
		"As in the dashboard form, the report's attribution line names you, this hive's ID and its hub.",
	}
	if diagnostics != nil {
		body["diagnostics"] = diagnostics
		includeProjectRepos, _ := boolArg(diagnostics, "include_project_repos")
		details["diagnostics"] = diagnostics
		details["diagnostics_fields"] = feedbackReportDiagnosticsDisclosure(includeProjectRepos)
		effects = append(effects, "The report carries exactly the diagnostics values shown in details.diagnostics, after redaction and size limits. The hive adds no others.")
	} else {
		effects = append(effects, "No diagnostics are included: the report carries the title and description only.")
	}
	return WritePreview{
		Operation:           op.Name(),
		Summary:             fmt.Sprintf("Prepare a %s report for %s", text.requestType, targetRepo),
		Target:              targetRepo,
		Request:             WriteRequest{Method: http.MethodPost, Path: feedbackReportPath, Body: body},
		Effects:             effects,
		WideningDisclosure:  "No widening: this changes no repository content, setting or agent. The report text and diagnostics are stored publicly in the hive-feedback branch of " + targetRepo + ", redacted and size-limited by the same rules as the dashboard form, and the write attributes you the same way the form does (a verified login wins; an unverified one is never @-mentioned).",
		ConfirmationMessage: fmt.Sprintf("Confirm preparing the %s report %q for %s. Nothing is stored until you confirm, and you still submit the issue on GitHub as yourself.", text.requestType, text.title, targetRepo),
		Details:             details,
	}, nil
}
