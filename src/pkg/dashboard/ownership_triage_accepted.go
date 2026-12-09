package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// A maintainer who accepts triage on GitHub (adds `triage/accepted`, or one
// of issue_filter.reporter_trust.untrusted_require_labels) changes the
// issue's labels at once: the webhook patch puts the new labels on the
// row. The enumeration bucket (reporter_triage) and the stage label only
// move on the hive's next poll, up to one policies.poll_interval later.
// Until then the row is not the reader's turn any more: the acceptance
// landed and the hive re-evaluates it on that pass. Reading the newer
// label over the older bucket keeps the activity monitor from showing a
// stale "needs a person" verdict as current (hivecommons/hive#22591).

// ownershipReasonTriageAccepted is the waiting reason of a reporter_triage
// row whose labels already carry a triage-accept label.
const ownershipReasonTriageAccepted = "Triage accepted; the hive re-evaluates it on its next pass"

// reporterTriageAcceptLabels is the reporter-trust gate's admission labels:
// the configured untrusted_require_labels or the default.
func reporterTriageAcceptLabels(cfg *config.Config) []string {
	var rt config.ReporterTrustConfig
	if cfg != nil {
		rt = cfg.Project.IssueFilter.ReporterTrust
	}
	return rt.EffectiveUntrustedRequireLabels()
}

// reporterTriageAccepted reports whether labels carry one of the accept
// labels, the condition the reporter-trust gate admits an untrusted
// reporter's issue on. A nil or empty accept list reads the default.
func reporterTriageAccepted(labels []string, accept []string) bool {
	if len(accept) == 0 {
		accept = config.DefaultUntrustedRequireLabels
	}
	for _, want := range accept {
		want = strings.TrimSpace(want)
		if want == "" {
			continue
		}
		for _, l := range labels {
			if strings.EqualFold(strings.TrimSpace(l), want) {
				return true
			}
		}
	}
	return false
}

// triageAcceptLabelsLive is reporterTriageAcceptLabels over the server's
// configuration.
func (s *Server) triageAcceptLabelsLive() []string {
	if s == nil || s.deps == nil {
		return reporterTriageAcceptLabels(nil)
	}
	return reporterTriageAcceptLabels(s.deps.Config)
}

// restageAcceptedTriageOwnership re-decides, on a repository a webhook
// patch just changed, every reporter_triage row whose patched labels carry
// a triage-accept label. The stored decisions were made when the snapshot
// was built, before the patch, so without this the row keeps reading
// "needs a person" until the next enumeration (hivecommons/hive#22591).
// The map is copied before it is written: the previous snapshot shares it.
// Returns the number of decisions changed.
func restageAcceptedTriageOwnership(repo *FrontendRepo, accept []string) int {
	if repo == nil || len(repo.Ownership) == 0 {
		return 0
	}
	var next map[string]Ownership
	changed := 0
	for _, raw := range repo.NonActionableIssues {
		item, ok := repoWorkIssueRow(raw)
		if !ok || item.Bucket != repoWorkBucketReporterTriage || !reporterTriageAccepted(item.Labels, accept) {
			continue
		}
		key := ownershipKey(ownershipKindIssue, item.Number)
		cur, ok := repo.Ownership[key]
		if !ok || (cur.WaitingElsewhere && cur.Reason == ownershipReasonTriageAccepted) {
			continue
		}
		if next == nil {
			next = make(map[string]Ownership, len(repo.Ownership))
			for k, v := range repo.Ownership {
				next[k] = v
			}
		}
		next[key] = waitingElsewhereFor(ownershipReasonTriageAccepted)
		changed++
	}
	if next != nil {
		repo.Ownership = next
	}
	return changed
}
