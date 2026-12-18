package dashboard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Clanker-requested mode-entry state (hivecommons/hive#23935): when each
// repository last entered close or report (the "already open" boundary the
// decision compares PRs against), which open PRs have been evaluated with an
// approved author (losing approval parks them, never closes), and which PRs
// report mode has already recorded. This is hive state, not configuration:
// it never appears in hive.yaml, and it survives restarts in a small JSON
// file beside the clanker resolution ledger.

// clankerModeEntriesFileName is the state file's name under the
// contributors data directory.
const clankerModeEntriesFileName = "clanker-mode-entries.json"

// clankerModeEntriesPath overrides the state file in tests; "" means the
// contributors data directory.
var clankerModeEntriesPath = ""

// clankerModeEntry is one repository's latest mode entry.
type clankerModeEntry struct {
	Action    string    `json:"action"`
	EnteredAt time.Time `json:"entered_at"`
}

// clankerModeEntriesFile is the persisted shape.
type clankerModeEntriesFile struct {
	// Entries maps repository (qualified, lowercase) to its latest entry.
	Entries map[string]clankerModeEntry `json:"entries,omitempty"`
	// SeenApproved maps repo#number to when the open PR's author was last
	// evaluated as approved.
	SeenApproved map[string]time.Time `json:"seen_approved,omitempty"`
	// ReportedWouldClose maps repo#number to when report mode recorded it.
	ReportedWouldClose map[string]time.Time `json:"reported_would_close,omitempty"`
}

// clankerModeEntries is the state implementation behind the github package's
// ClankerModeEntries interface.
type clankerModeEntries struct {
	mu     sync.Mutex
	path   string
	now    func() time.Time
	loaded bool
	file   clankerModeEntriesFile
}

func newClankerModeEntries(path string) *clankerModeEntries {
	return &clankerModeEntries{path: path, now: time.Now}
}

func clankerModePRKey(repo string, number int) string {
	return repo + "#" + strconv.Itoa(number)
}

func (m *clankerModeEntries) loadLocked() {
	if m.loaded || m.path == "" {
		m.loaded = true
		return
	}
	m.loaded = true
	data, err := os.ReadFile(m.path)
	if err != nil {
		return
	}
	_ = json.Unmarshal(data, &m.file)
}

func (m *clankerModeEntries) persistLocked() {
	if m.path == "" {
		return
	}
	if m.file.Entries == nil {
		m.file.Entries = map[string]clankerModeEntry{}
	}
	data, err := json.MarshalIndent(m.file, "", "  ")
	if err != nil {
		return
	}
	dir := filepath.Dir(m.path)
	if dir != "" && dir != "." {
		_ = os.MkdirAll(dir, 0o755)
	}
	tmp := m.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, m.path)
}

// EnteredAt reports when the repository last entered the action.
func (m *clankerModeEntries) EnteredAt(repo string, action config.ClankerAction) (time.Time, bool) {
	if m == nil {
		return time.Time{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadLocked()
	entry, ok := m.file.Entries[clankerRepoKey(repo)]
	if !ok || entry.Action != string(action) {
		return time.Time{}, false
	}
	return entry.EnteredAt, true
}

// Reconcile records new entries whenever a repository's effective action
// changed since the last reconcile, whichever way the change came by (the
// repository's own setting, the hive-wide action or the hive-wide switch).
// Re-entering an action restarts its boundary.
func (m *clankerModeEntries) Reconcile(effective map[string]config.ClankerAction, now time.Time) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadLocked()
	if now.IsZero() {
		now = time.Now()
	}
	for repo, action := range effective {
		key := clankerRepoKey(repo)
		entry, has := m.file.Entries[key]
		if action != config.ClankerActionClose && action != config.ClankerActionReport {
			// The repository left close and report: its entry is meaningless
			// now, and re-entering later must record a fresh boundary.
			if has {
				delete(m.file.Entries, key)
			}
			continue
		}
		if has && entry.Action == string(action) {
			continue
		}
		if m.file.Entries == nil {
			m.file.Entries = map[string]clankerModeEntry{}
		}
		m.file.Entries[key] = clankerModeEntry{Action: string(action), EnteredAt: now.UTC()}
	}
	m.persistLocked()
}

// MarkSeenApproved records that an open PR's author was evaluated as
// approved.
func (m *clankerModeEntries) MarkSeenApproved(repo string, number int, at time.Time) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadLocked()
	if m.file.SeenApproved == nil {
		m.file.SeenApproved = map[string]time.Time{}
	}
	if at.IsZero() {
		at = time.Now()
	}
	m.file.SeenApproved[clankerModePRKey(clankerRepoKey(repo), number)] = at.UTC()
	m.persistLocked()
}

// SeenApproved reports whether that was recorded and not yet pruned.
func (m *clankerModeEntries) SeenApproved(repo string, number int) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadLocked()
	_, ok := m.file.SeenApproved[clankerModePRKey(clankerRepoKey(repo), number)]
	return ok
}

// MarkReportedWouldClose records one report-mode "would close" entry.
func (m *clankerModeEntries) MarkReportedWouldClose(repo string, number int, at time.Time) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadLocked()
	if m.file.ReportedWouldClose == nil {
		m.file.ReportedWouldClose = map[string]time.Time{}
	}
	if at.IsZero() {
		at = time.Now()
	}
	m.file.ReportedWouldClose[clankerModePRKey(clankerRepoKey(repo), number)] = at.UTC()
	m.persistLocked()
}

// ReportedWouldClose reports whether the PR was already recorded.
func (m *clankerModeEntries) ReportedWouldClose(repo string, number int) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadLocked()
	_, ok := m.file.ReportedWouldClose[clankerModePRKey(clankerRepoKey(repo), number)]
	return ok
}

// PrunePR drops a PR's per-PR records once it has closed.
func (m *clankerModeEntries) PrunePR(repo string, number int) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadLocked()
	key := clankerModePRKey(clankerRepoKey(repo), number)
	_, seen := m.file.SeenApproved[key]
	_, reported := m.file.ReportedWouldClose[key]
	if !seen && !reported {
		return
	}
	delete(m.file.SeenApproved, key)
	delete(m.file.ReportedWouldClose, key)
	m.persistLocked()
}

// clankerRepoKey lowercases the repository name so bare and qualified
// spellings of one repository share one entry.
func clankerRepoKey(repo string) string {
	return strings.ToLower(strings.TrimSpace(repo))
}

// ClankerModeEntries returns the server's mode-entry state, building it on
// first use. It implements github.ClankerModeEntries.
func (s *Server) ClankerModeEntries() *clankerModeEntries {
	if s == nil {
		return nil
	}
	s.clankerModeOnce.Do(func() {
		path := clankerModeEntriesPath
		if path == "" {
			if dir := getContributorsDir(); dir != "" {
				if _, err := os.Stat(dir); err == nil {
					path = filepath.Join(dir, clankerModeEntriesFileName)
				}
			}
		}
		s.clankerModeState = newClankerModeEntries(path)
	})
	return s.clankerModeState
}

// ClankerRequestedCloseTimes returns the recorded automatic clanker-requested
// close timestamps per repository since the given time, for boot-time
// seeding of the policy's hourly safety limit. A restart within the hour
// must not reset the count.
func (s *Server) ClankerRequestedCloseTimes(since time.Time) map[string][]time.Time {
	if s == nil || s.audit == nil {
		return nil
	}
	out := map[string][]time.Time{}
	for _, e := range s.audit.ActionsWithPrefixSince(since, github.AuditActionClankerRequestedClosed, "") {
		at, err := time.Parse(time.RFC3339, e.Timestamp)
		if err != nil {
			continue
		}
		repo := strings.TrimSpace(e.Repo)
		if repo == "" {
			continue
		}
		out[clankerRepoKey(repo)] = append(out[clankerRepoKey(repo)], at)
	}
	return out
}
