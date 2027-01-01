package github

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/hivecommons/hive/pkg/modelfamily"
	"github.com/hivecommons/hive/pkg/review"
)

// The model behind an outside review (hivecommons/hive#29378). It is what the
// reviewer reports: shown and counted, never used to decide anything.

// externalReviewModelMaxLen bounds a recorded model name.
const externalReviewModelMaxLen = 128

// externalReviewModelPattern is a plain model id after modelfamily.Normalize:
// up to two provider prefixes, the id, and a ":variant". The name is posted in
// public, so the shapes that carry private detail do not fit it: an ARN (an
// account number), a URL or host (an internal endpoint), a file path.
var externalReviewModelPattern = regexp.MustCompile(`^([a-z0-9][a-z0-9_-]*/){0,2}[a-z][a-z0-9._@+-]*(:[a-z0-9._-]+)?$`)

// externalReviewModel cleans a reported model name. A missing or malformed
// one is modelfamily.Unknown.
func externalReviewModel(reported string) string {
	model := modelfamily.Normalize(reported)
	if len(model) > externalReviewModelMaxLen || !externalReviewModelPattern.MatchString(model) {
		return modelfamily.Unknown
	}
	return model
}

// recordedReviewModel is the model recorded with an outside report: the one
// the hive itself knows the reviewer runs (a connected relay's), else the one
// the report names. It is never empty: every later fallback for an empty model
// names the hive's own reviewer.
func recordedReviewModel(known, reported string) string {
	if model := externalReviewModel(known); model != modelfamily.Unknown {
		return model
	}
	return externalReviewModel(reported)
}

// externalReviewModelNote is the footer sentence naming the model behind the
// reports, per perspective when they differ. It cleans each name again: an
// aggregated comment also covers reports this route did not write.
func externalReviewModelNote(reports []review.PerspectiveReport) string {
	named := make([]string, 0, len(reports))
	models := map[string]bool{}
	for _, report := range reports {
		model := externalReviewModel(report.ReviewModel)
		models[model] = true
		if model == modelfamily.Unknown {
			named = append(named, fmt.Sprintf("`%s` not reported", report.Perspective))
			continue
		}
		named = append(named, fmt.Sprintf("`%s` by `%s`", report.Perspective, model))
	}
	if len(models) > 1 {
		return " Review models, as reported: " + strings.Join(named, ", ") + "."
	}
	for model := range models {
		if model != modelfamily.Unknown {
			return fmt.Sprintf(" Review model, as reported: `%s`.", model)
		}
	}
	return " Review model: not reported."
}
