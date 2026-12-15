package adminmcp

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// project.filed_for_help_release_after (hivecommons/hive#23105, #23288): how
// long an issue an agent filed for outside help stays closed to the filing
// agent's own claim. Settings -> Labels saves it through PUT
// /api/config/governor/labels (owner only), and so does this operation, so the
// endpoint's validation and audit apply unchanged.

const WriteOpProjectFiledForHelpRelease = "project.filed_for_help_release"

type filedForHelpReleaseOp struct{}

func (filedForHelpReleaseOp) Name() string { return WriteOpProjectFiledForHelpRelease }

func (filedForHelpReleaseOp) Description() string {
	return "Set project.filed_for_help_release_after through PUT /api/config/governor/labels (owner only): a positive Go duration such as 24h hands an issue the hive filed for outside help back to its filer once it is that old, \"off\" never marks self-filed issues, and an empty string keeps the marker until a maintainer removes it."
}

func (filedForHelpReleaseOp) InputSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{
		"release_after": map[string]any{"type": "string", "description": "A positive Go duration such as \"24h\", \"off\", or \"\" for the default (keep the marker)."},
	}, "required": []string{"release_after"}, "additionalProperties": false}
}

func (filedForHelpReleaseOp) Preview(_ context.Context, args map[string]any) (WritePreview, error) {
	if err := rejectUnknownKeys(args, WriteOpProjectFiledForHelpRelease, "release_after"); err != nil {
		return WritePreview{}, err
	}
	raw, ok := args["release_after"].(string)
	if !ok {
		return WritePreview{}, fmt.Errorf("%s.release_after must be a string: a Go duration such as \"24h\", \"off\", or \"\"", WriteOpProjectFiledForHelpRelease)
	}
	v := strings.TrimSpace(raw)
	if !config.ValidateFiledForHelpReleaseAfter(v) {
		return WritePreview{}, fmt.Errorf("%s.release_after %q must be empty, \"off\", or a positive Go duration such as \"24h\"", WriteOpProjectFiledForHelpRelease, v)
	}
	label := v
	switch {
	case v == "":
		label = "unset (keep the filed-for-help marker)"
	case strings.EqualFold(v, config.FiledForHelpReleaseOff):
		label = "off (self-filed issues are never marked)"
	}
	return WritePreview{
		Operation: WriteOpProjectFiledForHelpRelease,
		Summary:   "Set project.filed_for_help_release_after to " + label,
		Target:    "project.filed_for_help_release_after",
		Request:   WriteRequest{Method: http.MethodPut, Path: "/api/config/governor/labels", Body: map[string]any{"filed_for_help_release_after": v}},
		Effects: []string{
			"Hive writes project.filed_for_help_release_after through the Labels settings and saves it to hive.yaml and the dashboard overlay.",
		},
		WideningDisclosure:  "A duration or \"off\" lets the agent that filed an issue claim it itself, which the filed-for-help marker otherwise refuses.",
		ConfirmationMessage: "Confirm setting project.filed_for_help_release_after to " + label + ".",
		Details:             map[string]any{"release_after": v},
	}, nil
}
