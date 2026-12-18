package dashboard

import (
	"fmt"
	"time"

	"github.com/hivecommons/hive/pkg/knowledge"
)

// knowledgeGitSyncAlertPrefix keys the per-source "git source has not synced
// for an hour" dashboard warning (#20470).
const knowledgeGitSyncAlertPrefix = "knowledge-git-sync-failed:"

// knowledgeGitSyncNow is the clock the git sync warning reconciles against; a
// var so tests can step time.
var knowledgeGitSyncNow = time.Now

// reconcileKnowledgeGitSyncAlerts raises a warning for every connected
// knowledge git source that has failed to sync continuously for
// knowledge.GitSourceSyncWarnAfter, and clears the warning for any source
// that synced again or was disconnected since the last pass.
func (s *Server) reconcileKnowledgeGitSyncAlerts() {
	var failures []knowledge.GitSourceSyncFailure
	if s.deps != nil && s.deps.Knowledge != nil {
		failures = s.deps.Knowledge.GitSourceSyncFailures(knowledgeGitSyncNow())
	}
	s.applyKnowledgeGitSyncAlerts(failures)
}

// applyKnowledgeGitSyncAlerts is the level-triggered half of
// reconcileKnowledgeGitSyncAlerts: failures is the complete current set, so
// any previously raised git sync warning not in it is cleared.
func (s *Server) applyKnowledgeGitSyncAlerts(failures []knowledge.GitSourceSyncFailure) {
	keep := make(map[string]struct{}, len(failures))
	for _, f := range failures {
		id := knowledgeGitSyncAlertPrefix + f.ID
		keep[id] = struct{}{}
		name := f.Name
		if name == "" {
			name = f.URL
		}
		// The git error text is left to the log: it can echo the remote URL,
		// and the dashboard banner is wider-read than the hive's logs.
		s.AddSystemAlert(id, "warning", fmt.Sprintf(
			"Knowledge git source %q has failed to sync since %s; its pages are going stale. See the hive log (\"git source sync failed\") for the error.",
			name, f.FailingSince.UTC().Format(time.RFC3339)))
	}
	s.ClearSystemAlertsExcept(knowledgeGitSyncAlertPrefix, keep)
}
