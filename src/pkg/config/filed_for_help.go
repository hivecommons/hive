package config

import (
	"strings"
	"time"
)

// FiledForHelpReleaseOff is the project.filed_for_help_release_after value
// that turns the filed-for-help binding off (hivecommons/hive#23105).
const FiledForHelpReleaseOff = "off"

// EffectiveFiledForHelpRelease reads project.filed_for_help_release_after.
// off is true for "off": the watcher writes no filed-for-help marker and a
// marker already on an issue binds nobody. Otherwise after is how old a
// filed-for-help issue must be before its filer may claim it; 0 (empty, an
// unparsable value, or a non-positive duration) keeps today's behaviour, so
// the binding holds until a maintainer removes the marker.
func (p ProjectConfig) EffectiveFiledForHelpRelease() (off bool, after time.Duration) {
	v := strings.TrimSpace(p.FiledForHelpReleaseAfter)
	if v == "" {
		return false, 0
	}
	if strings.EqualFold(v, FiledForHelpReleaseOff) {
		return true, 0
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return false, 0
	}
	return false, d
}

// ValidateFiledForHelpReleaseAfter reports whether v is a value
// project.filed_for_help_release_after accepts: empty, "off", or a positive
// Go duration.
func ValidateFiledForHelpReleaseAfter(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" || strings.EqualFold(v, FiledForHelpReleaseOff) {
		return true
	}
	d, err := time.ParseDuration(v)
	return err == nil && d > 0
}
