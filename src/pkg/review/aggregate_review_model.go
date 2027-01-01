package review

import "github.com/hivecommons/hive/pkg/modelfamily"

// namesReviewModelBetter reports whether a report's model should replace the
// one the aggregate has so far: when it has none, or has only the "unknown"
// that an outside review which did not name its model records
// (hivecommons/hive#29378).
func namesReviewModelBetter(reported, current string) bool {
	return current == "" || (current == modelfamily.Unknown && reported != "")
}
