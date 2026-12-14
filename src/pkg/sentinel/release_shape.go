package sentinel

import (
	"path"
)

// Release-feedback change shapes (hivecommons/hive#22233, #22246).
//
// When a maintainer releases a sentinel hold as reviewed-benign, the sweep
// records the (path, change-shape) pair of every refinable flagged path:
// the shape names which part of a sensitive file the change touched, so
// the Security tab can propose "do not alert on <shape> under <path>" as a
// rule refinement a maintainer confirms or dismisses (#22247). Two shape
// kinds exist today, for the two path kinds whose risk lives in a specific
// part of the file:
//
//   - package.json: every changed line is a plain entry in the top-level
//     scripts block (no lifecycle hook, no fetch-and-run body) yields
//     ShapePackageJSONScriptsOnly.
//   - .github/workflows/*: every changed line sits under jobs and touches
//     no permissions, secrets, triggers, actions, runners or egress yields
//     ShapeWorkflowNonPermission.
//
// Every other change, and anything the hunk-aware classifier cannot read
// with confidence (an added, removed or renamed file, a missing or
// truncated patch, a hunk whose structure is not visible), yields "": not
// refinable, never recorded, never offered. Behavior-class detections
// (credential paths, privilege escalation, secret exposure, remote code
// execution) have no shape and are never refinable.
//
// The shape is derived with the same hunk classifier the alert decision
// uses (hunks.go, hivecommons/hive#22243): a change whose shape is
// refinable is one sensitiveChangeIsBenign already keeps quiet, so a
// confirmed refinement is the maintainer-signed record of that fact for
// the exact path, while the classifier covers every path of its kind.
// Recording itself changes no alert decision: it only observes.

// Normalized change shapes the release-feedback loop may record. Stable
// strings: they are stored in the release records, offered on the Security
// tab and written into sentinel config when a refinement is confirmed.
const (
	ShapePackageJSONScriptsOnly = "package.json scripts-only"
	ShapeWorkflowNonPermission  = "workflow non-permission hunks"
)

// RefinableShapes lists every shape the feedback loop may record, so config
// validation and the dashboard can check a shape name without duplicating
// the list.
var RefinableShapes = []string{
	ShapePackageJSONScriptsOnly,
	ShapeWorkflowNonPermission,
}

// ReleaseShape returns the normalized change shape of a sensitive-path
// file, or "" when the change is not refinable. It reads only the file's
// own path, status and patch; the same patch always yields the same shape,
// so a shape recorded at release time matches the shape computed while
// evaluating a later change to the same path.
func ReleaseShape(f File) string {
	if f.Status != "modified" {
		return ""
	}
	hunks, ok := parseHunks(f.Patch)
	if !ok {
		return ""
	}
	var shape string
	var benign func(hunk) bool
	switch {
	case path.Base(f.Path) == "package.json":
		shape, benign = ShapePackageJSONScriptsOnly, packageJSONHunkIsBenign
	case isWorkflowFile(f.Path):
		shape, benign = ShapeWorkflowNonPermission, workflowHunkIsBenign
	default:
		return ""
	}
	for _, h := range hunks {
		if !benign(h) {
			return ""
		}
	}
	return shape
}
