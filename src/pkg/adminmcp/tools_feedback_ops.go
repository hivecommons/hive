package adminmcp

import (
	"context"
	"fmt"
	"net/http"
	"unicode/utf8"
)

const (
	WriteOpFeedbackReport = "feedback.report"

	feedbackReportPath = "/api/feedback/report"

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

// feedbackReportDiagnosticsDisclosure lists the hive-side diagnostic fields
// the hive collects itself when the report asks for diagnostics, with the
// same why the dashboard form's disclosure table shows. Browser-only fields
// (user agent, platform, language, screen and window size, page) are not
// listed because the hive does not invent them.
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

type feedbackReportOp struct{}

func (feedbackReportOp) Name() string { return WriteOpFeedbackReport }

func (feedbackReportOp) Description() string {
	return "Prepare a bug report or feature request like the dashboard's Report an Issue form, through POST " + feedbackReportPath + ". The hive stores the diagnostic bundle on the public hive-feedback branch with its GitHub App installation token and returns the prefilled GitHub issues/new link, which you open and submit as yourself; the hive never creates the issue. The hive-side diagnostics (version, commit, release channel, ACMM level, hive ID, hosted and hub-linked flags, agents with backend, model and state) are collected by the hive; browser-only fields are left out. Nothing is stored until you confirm."
}

func (feedbackReportOp) InputSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"title":       map[string]any{"type": "string", "minLength": 1, "maxLength": feedbackReportMaxTitleRunes, "description": "The report title, as the form's Title field."},
			"description": map[string]any{"type": "string", "minLength": 1, "maxLength": feedbackReportMaxDescriptionRunes, "description": "The report body, as the form's Description field."},
			"type":        map[string]any{"type": "string", "enum": []string{feedbackReportTypeBug, feedbackReportTypeFeature}, "description": "bug or feature, as the form's feedback type."},
			"target":      map[string]any{"type": "string", "enum": []string{feedbackReportTargetHive, feedbackReportTargetDocs}, "description": "hive (hivecommons/hive, the default) or docs (hivecommons/docs), as the form's target."},
			"include_diagnostics": map[string]any{
				"type":        "boolean",
				"description": "Include the hive-side diagnostics in the report (default true). Leave them out to send the title and description only.",
			},
			"include_project_repos": map[string]any{
				"type":        "boolean",
				"description": "Also include each agent's project org/repos in the diagnostics (default false), as the form's optional project context.",
			},
		},
		"required":             []string{"title", "description", "type"},
		"additionalProperties": false,
	}
}

func (op feedbackReportOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	if err := rejectUnknownKeys(args, op.Name(), "title", "description", "type", "target", "include_diagnostics", "include_project_repos"); err != nil {
		return WritePreview{}, err
	}
	title := stringArg(args, "title")
	if title == "" {
		return WritePreview{}, fmt.Errorf("title is required")
	}
	if utf8.RuneCountInString(title) > feedbackReportMaxTitleRunes {
		return WritePreview{}, fmt.Errorf("title must be %d characters or fewer", feedbackReportMaxTitleRunes)
	}
	description := stringArg(args, "description")
	if description == "" {
		return WritePreview{}, fmt.Errorf("description is required")
	}
	if utf8.RuneCountInString(description) > feedbackReportMaxDescriptionRunes {
		return WritePreview{}, fmt.Errorf("description must be %d characters or fewer", feedbackReportMaxDescriptionRunes)
	}
	requestType := stringArg(args, "type")
	if requestType != feedbackReportTypeBug && requestType != feedbackReportTypeFeature {
		return WritePreview{}, fmt.Errorf("type must be %s or %s", feedbackReportTypeBug, feedbackReportTypeFeature)
	}
	target := stringArg(args, "target")
	if target == "" {
		target = feedbackReportTargetHive
	}
	if target != feedbackReportTargetHive && target != feedbackReportTargetDocs {
		return WritePreview{}, fmt.Errorf("target must be %s or %s", feedbackReportTargetHive, feedbackReportTargetDocs)
	}
	includeDiagnostics := true
	if v, ok := boolArg(args, "include_diagnostics"); ok {
		includeDiagnostics = v
	}
	includeProjectRepos := false
	if v, ok := boolArg(args, "include_project_repos"); ok {
		includeProjectRepos = v
	}

	targetRepo := feedbackReportTargetRepo(target)
	body := map[string]any{
		"title":               title,
		"description":         description,
		"request_type":        requestType,
		"target_repo":         target,
		"include_diagnostics": includeDiagnostics,
		"collect_diagnostics": true,
	}
	details := map[string]any{
		"title":               title,
		"description":         description,
		"request_type":        requestType,
		"target_repo":         targetRepo,
		"include_diagnostics": includeDiagnostics,
	}
	effects := []string{
		"The hive stores the report as a diagnostic bundle on the public hive-feedback branch of " + targetRepo + " with its GitHub App installation token (a hub-linked hive relays it to the hub), exactly like the dashboard's Report an Issue form. When no bundle can be stored, the write returns the redacted diagnostics as bundle_markdown to paste into the issue instead.",
		"The write returns the prefilled " + targetRepo + "/issues/new link carrying the title, description, type and labels. You open it and submit the issue on GitHub as yourself; the hive never creates the issue, with any credential.",
	}
	if includeDiagnostics {
		body["diagnostics"] = map[string]any{"include_project_repos": includeProjectRepos}
		details["diagnostics_fields"] = feedbackReportDiagnosticsDisclosure(includeProjectRepos)
		projects := ""
		if includeProjectRepos {
			projects = ", plus each agent's project org/repos"
		}
		effects = append(effects, "The hive adds the hive-side diagnostics itself, without you typing them: version, commit, release channel, ACMM level, hive ID, hosted and hub-linked flags, agent count, and agents with backend, model and state"+projects+". Browser-only fields (user agent, platform, language, screen and window size, page) are left out, not invented.")
	} else {
		effects = append(effects, "No diagnostics are included: the report carries the title and description only.")
	}
	return WritePreview{
		Operation:           op.Name(),
		Summary:             fmt.Sprintf("Prepare a %s report for %s", requestType, targetRepo),
		Target:              targetRepo,
		Request:             WriteRequest{Method: http.MethodPost, Path: feedbackReportPath, Body: body},
		Effects:             effects,
		WideningDisclosure:  "No widening: this changes no repository content, setting or agent. The report text and diagnostics are stored publicly in the hive-feedback branch of " + targetRepo + ", redacted and size-limited by the same rules as the dashboard form, and the write attributes you the same way the form does (a verified login wins; an unverified one is never @-mentioned).",
		ConfirmationMessage: fmt.Sprintf("Confirm preparing the %s report %q for %s. Nothing is stored until you confirm, and you still submit the issue on GitHub as yourself.", requestType, title, targetRepo),
		Details:             details,
	}, nil
}
