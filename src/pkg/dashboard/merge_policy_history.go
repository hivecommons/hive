package dashboard

import (
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// configAutoMergeAction is the audit action every merge-settings save writes
// (PATCH/PUT /api/config/auto-merge, including the admin MCP's writes).
const configAutoMergeAction = "config_auto_merge"

// mergePolicyHistoryTTL bounds how stale the cached history may be when the
// audit log changed outside this process (another replica's save). A save
// through this process invalidates the cache at once.
const mergePolicyHistoryTTL = 5 * time.Minute

type mergePolicyHistoryCache struct {
	mu    sync.Mutex
	valid bool
	at    time.Time
	h     scheduler.MergePolicyHistory
}

// mergePolicyAuditKV names the merge-policy fields a save changed, as audit
// detail pairs: human_merge_paths and human_merge_pin_only list the changed
// owner/repo keys ("; "-separated), required_checks is "*" (hive-wide). An
// unchanged field adds nothing, so a save that touches no policy field keeps
// its plain "section=auto_merge" detail.
func mergePolicyAuditKV(prev, next config.AutoMergeConfig) []string {
	var kv []string
	if repos := changedRepoKeys(prev.HumanMergePaths, next.HumanMergePaths, func(a, b []string) bool {
		return slices.Equal(nonEmptyTrimmed(a), nonEmptyTrimmed(b))
	}); len(repos) > 0 {
		kv = append(kv, scheduler.MergePolicyHumanMergePaths, strings.Join(repos, "; "))
	}
	if repos := changedRepoKeys(prev.HumanMergePinOnly, next.HumanMergePinOnly, pinOnlyEqual); len(repos) > 0 {
		kv = append(kv, scheduler.MergePolicyHumanMergePinOnly, strings.Join(repos, "; "))
	}
	if !slices.Equal(nonEmptyTrimmed(prev.RequiredChecks), nonEmptyTrimmed(next.RequiredChecks)) {
		kv = append(kv, scheduler.MergePolicyRequiredChecks, scheduler.MergePolicyHiveWide)
	}
	return kv
}

// changedRepoKeys returns, sorted, every repo key (matched case-insensitively)
// whose value differs between prev and next, including keys added or removed.
func changedRepoKeys[V any](prev, next map[string]V, equal func(a, b V) bool) []string {
	type entry struct {
		name string
		v    V
		ok   bool
	}
	index := func(m map[string]V) map[string]entry {
		out := make(map[string]entry, len(m))
		for k, v := range m {
			name := strings.TrimSpace(k)
			out[strings.ToLower(name)] = entry{name: name, v: v, ok: true}
		}
		return out
	}
	p, n := index(prev), index(next)
	var changed []string
	seen := make(map[string]bool)
	for _, m := range []map[string]entry{n, p} {
		for key, e := range m {
			if seen[key] {
				continue
			}
			seen[key] = true
			a, b := p[key], n[key]
			if a.ok && b.ok && equal(a.v, b.v) {
				continue
			}
			changed = append(changed, e.name)
		}
	}
	sort.Strings(changed)
	return changed
}

func pinOnlyEqual(a, b config.PinOnlyException) bool {
	return a.Enabled == b.Enabled &&
		slices.Equal(nonEmptyTrimmed(a.Paths), nonEmptyTrimmed(b.Paths)) &&
		slices.Equal(nonEmptyTrimmed(a.Kinds), nonEmptyTrimmed(b.Kinds)) &&
		slices.Equal(nonEmptyTrimmed(a.TrustedAuthors), nonEmptyTrimmed(b.TrustedAuthors))
}

func nonEmptyTrimmed(values []string) []string {
	var out []string
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// MergePolicyHistory returns who last changed each repo's merge-policy
// settings and when, from the audit log's config_auto_merge entries, for the
// scheduler's merge-policy kick seam. It reads only the setting names and
// repo keys a save recorded, never the values or any credential. The saver is
// the authorized display name, else the login unless it looks like an email
// (then empty, shown as unknown). Saves from before per-field recording count
// only toward LastSave.
func (s *Server) MergePolicyHistory() scheduler.MergePolicyHistory {
	if s == nil || s.audit == nil {
		return scheduler.MergePolicyHistory{}
	}
	c := &s.mergePolicyHistory
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.valid && time.Since(c.at) < mergePolicyHistoryTTL {
		return c.h
	}
	var entries []AuditEntry
	if s.audit.HasOnDiskLog("") {
		entries = s.audit.ActionsWithPrefixSince(time.Time{}, configAutoMergeAction, "")
	} else {
		entries = s.audit.RecentWithPrefixSince(time.Time{}, configAutoMergeAction)
	}
	var h scheduler.MergePolicyHistory
	for _, e := range entries {
		if e.Action != configAutoMergeAction {
			continue
		}
		at, err := time.Parse(time.RFC3339, e.Timestamp)
		if err != nil {
			continue
		}
		// Agents cite who changed a setting on public GitHub, so an
		// email-like X-Hive-User (OAuth proxies) is never used as a name.
		by := s.authorizedDisplayName(e.User)
		if by == "" && !strings.Contains(e.User, "@") {
			by = e.User
		}
		if h.LastSave == nil || !at.Before(h.LastSave.At) {
			h.LastSave = &scheduler.MergePolicyChange{At: at, By: by}
		}
		for _, part := range strings.Split(e.Detail, ", ") {
			key, value, ok := strings.Cut(part, "=")
			if !ok {
				continue
			}
			switch key {
			case scheduler.MergePolicyHumanMergePaths, scheduler.MergePolicyHumanMergePinOnly, scheduler.MergePolicyRequiredChecks:
				for _, repo := range strings.Split(value, ";") {
					if repo = strings.TrimSpace(repo); repo != "" {
						h.Record(key, repo, at, by)
					}
				}
			}
		}
	}
	c.h, c.at, c.valid = h, time.Now(), true
	return h
}

// invalidateMergePolicyHistory drops the cached history after a merge-settings
// save, so the next kick sees the change.
func (s *Server) invalidateMergePolicyHistory() {
	c := &s.mergePolicyHistory
	c.mu.Lock()
	c.valid = false
	c.mu.Unlock()
}
