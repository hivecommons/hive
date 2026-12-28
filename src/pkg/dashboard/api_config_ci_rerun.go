package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// updateCIRerunSettings applies the auto_merge.ci_rerun fields of a
// merge-settings save to the current block. A nil field stays as it is; 0 and
// an empty grace go back to the defaults. The result is validated.
func updateCIRerunSettings(current config.CIRerunConfig, enabled *bool, maxPerHead *int, grace *string) (config.CIRerunConfig, error) {
	next := current
	if enabled != nil {
		v := *enabled
		next.Enabled = &v
	}
	if maxPerHead != nil {
		next.MaxPerHead = *maxPerHead
	}
	if grace != nil {
		next.RequiredCheckReportGrace = strings.TrimSpace(*grace)
	}
	return next, next.Validate()
}

// changedCIRerunKeys lists the auto_merge.ci_rerun keys whose value in effect
// differs between two blocks.
func changedCIRerunKeys(prev, next config.CIRerunConfig) []string {
	var keys []string
	if prev.IsEnabled() != next.IsEnabled() || prev.AnswersWorkerReport() != next.AnswersWorkerReport() {
		keys = append(keys, "enabled")
	}
	if prev.EffectiveMaxPerHead() != next.EffectiveMaxPerHead() {
		keys = append(keys, "max_per_head")
	}
	if prev.EffectiveRequiredCheckReportGrace() != next.EffectiveRequiredCheckReportGrace() {
		keys = append(keys, "required_check_report_grace")
	}
	return keys
}
