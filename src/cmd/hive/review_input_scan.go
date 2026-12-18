package main

import (
	"github.com/hivecommons/hive/pkg/ioscan"
)

// reviewInputScan is crux.ProjectContext.ReviewInputScan for the in-process
// runtime (GHSA-p6f6-3vf2-p93w): it scans one field of the PR file a sandboxed
// reviewer is about to read, under the same input policy the kick path
// applies. field is "pr_body" (the PR's own title, body, labels and diff) or
// "review" (comment bodies). It reads the live config, so a policy saved in
// the dashboard reaches the next review kick without a restart. With ioscan
// off it is never consulted; the executor treats a nil scanner as a
// passthrough.
func (b *boot) reviewInputScan(field, text string) (string, bool) {
	if b == nil || b.cfg == nil || !b.cfg.Ioscan.IsEnabled() {
		return text, false
	}
	p, err := b.cfg.Ioscan.Policy()
	if err != nil {
		p = ioscan.DefaultPolicy()
	}
	surface := ioscan.SurfaceReview
	if field == "pr_body" {
		surface = ioscan.SurfacePRBody
	}
	sanitized, v := ioscan.EnforceInputFrom(text, ioscan.Source{Surface: surface}, p)
	return sanitized, v.Blocked
}
