package knowledge

import "time"

// GitSourceSyncWarnAfter is how long a git source must fail to sync without
// a single success before it is reported by GitSourceSyncFailures. One failed
// tick is usually a transient network blip; an hour of them means the source
// is going stale.
const GitSourceSyncWarnAfter = time.Hour

// gitSourceNow is the clock the sync failure tracking reads; a var so tests
// can step time without sleeping.
var gitSourceNow = time.Now

// GitSourceSyncFailure describes a connected git source that has failed every
// sync attempt for at least GitSourceSyncWarnAfter.
type GitSourceSyncFailure struct {
	// ID is stable per URL+subpath (gitSourceID), so it can key a dashboard alert.
	ID           string
	Name         string
	URL          string
	Subpath      string
	FailingSince time.Time
}

// recordSyncResult tracks the start of the current run of consecutive sync
// failures: the first failure stamps the time, later failures keep it, and a
// successful sync clears it.
func (g *GitSource) recordSyncResult(err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err == nil {
		g.syncFailingSince = time.Time{}
		return
	}
	if g.syncFailingSince.IsZero() {
		g.syncFailingSince = gitSourceNow()
	}
}

// SyncFailingSince returns when the current run of consecutive sync failures
// began, or the zero time when the last sync succeeded (or none failed yet).
func (g *GitSource) SyncFailingSince() time.Time {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.syncFailingSince
}

// GitSourceSyncFailures lists the connected git sources that have failed to
// sync continuously for at least GitSourceSyncWarnAfter as of now. A source
// that recovers or is disconnected drops out of the list.
func (k *KnowledgeAPI) GitSourceSyncFailures(now time.Time) []GitSourceSyncFailure {
	var out []GitSourceSyncFailure
	for _, gs := range k.gitSourceSnapshot() {
		since := gs.SyncFailingSince()
		if since.IsZero() || now.Sub(since) < GitSourceSyncWarnAfter {
			continue
		}
		cfg := gs.Config()
		out = append(out, GitSourceSyncFailure{
			ID:           gitSourceID(gs),
			Name:         cfg.Name,
			URL:          cfg.URL,
			Subpath:      cfg.Subpath,
			FailingSince: since,
		})
	}
	return out
}
