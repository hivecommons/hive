package scheduler

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// Merge-policy settings the kick reports, as named in hive.yaml under
// auto_merge and in the config_auto_merge audit detail.
const (
	MergePolicyHumanMergePaths   = "human_merge_paths"
	MergePolicyHumanMergePinOnly = "human_merge_pin_only"
	MergePolicyRequiredChecks    = "required_checks"
	// MergePolicyHiveWide is the repo key for a hive-wide setting
	// (auto_merge.required_checks).
	MergePolicyHiveWide = "*"
)

// mergePolicyKickHeader opens the seam; the seam is skipped when the kick
// already carries it.
const mergePolicyKickHeader = "MERGE POLICY (read-only"

const (
	mergePolicyMaxRepos    = 10
	mergePolicyMaxPatterns = 20
)

// MergePolicyChange is when a merge-policy setting last changed and who
// changed it (a display name when the dashboard has one, else the login; an
// email-like identity is never shown).
type MergePolicyChange struct {
	At time.Time
	By string
}

// MergePolicyHistory is the newest recorded change per setting and repo, read
// from the hive audit log's config_auto_merge entries.
type MergePolicyHistory struct {
	changes map[string]MergePolicyChange
	// LastSave is the newest merge-settings save of any kind, including saves
	// that recorded no per-field detail.
	LastSave *MergePolicyChange
}

func mergePolicyHistoryKey(setting, repo string) string {
	return setting + "\x00" + strings.ToLower(strings.TrimSpace(repo))
}

// Record notes a change to setting for repo (MergePolicyHiveWide for a
// hive-wide setting), keeping the newest. At an equal time the later call
// wins, so recording in log order keeps the last writer.
func (h *MergePolicyHistory) Record(setting, repo string, at time.Time, by string) {
	if h.changes == nil {
		h.changes = make(map[string]MergePolicyChange)
	}
	key := mergePolicyHistoryKey(setting, repo)
	if prev, ok := h.changes[key]; ok && at.Before(prev.At) {
		return
	}
	h.changes[key] = MergePolicyChange{At: at, By: by}
}

// LastChange returns the newest recorded change to setting for repo.
func (h MergePolicyHistory) LastChange(setting, repo string) (MergePolicyChange, bool) {
	c, ok := h.changes[mergePolicyHistoryKey(setting, repo)]
	return c, ok
}

// MergePolicyHistoryLookup returns the current merge-policy change history
// (dashboard Server.MergePolicyHistory).
type MergePolicyHistoryLookup func() MergePolicyHistory

// SetMergePolicyHistoryLookup installs (or with nil, removes) the history
// lookup. The merge-policy seam renders only while one is installed.
func (s *Scheduler) SetMergePolicyHistoryLookup(fn MergePolicyHistoryLookup) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mergePolicyHistory = fn
}

// addMergePolicy appends the effective merge policy for the kick's repos:
// human_merge_paths, human_merge_pin_only and required_checks, with who
// last changed each and when, so an agent does not recommend undoing an
// owner's deliberate change on inference (Danathar/goodreads-mcp#488). It
// carries only those settings and change metadata: no tokens, no other
// config. Nothing is appended when no lookup is installed or the kick names
// no repo.
func (s *Scheduler) addMergePolicy(message, repo string, issues []github.Issue, actionable *github.ActionableResult) string {
	if message == "" || strings.Contains(message, mergePolicyKickHeader) {
		return message
	}
	s.mu.RLock()
	fn := s.mergePolicyHistory
	s.mu.RUnlock()
	if fn == nil || s.cfg == nil {
		return message
	}
	repos := s.mergePolicyRepos(repo, issues, actionable)
	if len(repos) == 0 {
		return message
	}
	history := fn()
	am := s.cfg.AutoMerge

	var b strings.Builder
	b.WriteString(mergePolicyKickHeader + "; owners change it in the hive's merge settings, agents cannot):\n")
	shown := repos
	if len(shown) > mergePolicyMaxRepos {
		shown = shown[:mergePolicyMaxRepos]
	}
	for _, r := range shown {
		b.WriteString("- " + r + "\n")

		paths := "none"
		if p := am.HumanMergePathsFor(r); len(p) > 0 {
			paths = joinCapped(p, mergePolicyMaxPatterns)
		}
		b.WriteString("  " + MergePolicyHumanMergePaths + ": " + paths + "; " + mergePolicyChangeText(history, MergePolicyHumanMergePaths, r) + "\n")

		pin := "off"
		if p, ok := am.HumanMergePinOnlyFor(r); ok {
			pin = "on (paths " + joinCapped(p.Paths, mergePolicyMaxPatterns) +
				"; kinds " + joinCapped(p.Kinds, mergePolicyMaxPatterns) +
				"; trusted authors " + joinCapped(p.TrustedAuthors, mergePolicyMaxPatterns) + ")"
		}
		b.WriteString("  " + MergePolicyHumanMergePinOnly + ": " + pin + "; " + mergePolicyChangeText(history, MergePolicyHumanMergePinOnly, r) + "\n")

		var checks string
		if override, ok := am.RequiredChecksOverrideFor(r); ok {
			checks = mergePolicyChecks(override, "declared empty: no checks required") +
				" (per-repo auto_merge.repos override in hive.yaml; its history is not recorded)"
		} else {
			checks = mergePolicyChecks(am.RequiredChecks, "not declared (branch protection decides)") +
				" (hive-wide); " + mergePolicyChangeText(history, MergePolicyRequiredChecks, MergePolicyHiveWide)
		}
		b.WriteString("  " + MergePolicyRequiredChecks + ": " + checks + "\n")
	}
	if n := len(repos) - len(shown); n > 0 {
		fmt.Fprintf(&b, "(%d more repos not shown; their policy is unverified here.)\n", n)
	}
	if history.LastSave != nil {
		b.WriteString("Last merge-settings save: " + mergePolicyWhen(*history.LastSave) + ".\n")
	}
	b.WriteString("Before recommending a change to any of these settings, check its value and change history above. " +
		"If an owner changed it recently, treat that as deliberate: recommend bringing the repo's docs, CI or audit in line instead of undoing it. " +
		"A repo not listed here is unverified; do not recommend changing its policy on inference. " +
		"History comes from the hive audit log; hand edits to hive.yaml and saves older than per-field recording show as no recorded change.")
	return appendKickSection(message, b.String())
}

// mergePolicyRepos is the kick's own repo plus every repo it lists work for,
// org-qualified, de-duplicated case-insensitively and sorted.
func (s *Scheduler) mergePolicyRepos(repo string, issues []github.Issue, actionable *github.ActionableResult) []string {
	org := strings.TrimSpace(s.cfg.Project.Org)
	seen := make(map[string]bool)
	var out []string
	add := func(r string) {
		r = strings.TrimSpace(r)
		if r == "" {
			return
		}
		if !strings.Contains(r, "/") && org != "" {
			r = org + "/" + r
		}
		key := strings.ToLower(r)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, r)
	}
	add(repo)
	for _, issue := range issues {
		add(issue.Repo)
	}
	if actionable != nil {
		for _, pr := range actionable.PRs.Items {
			add(pr.Repo)
		}
	}
	first := ""
	if len(out) > 0 && strings.TrimSpace(repo) != "" {
		first, out = out[0], out[1:]
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i]) < strings.ToLower(out[j]) })
	if first != "" {
		out = append([]string{first}, out...)
	}
	return out
}

func mergePolicyChangeText(h MergePolicyHistory, setting, repo string) string {
	c, ok := h.LastChange(setting, repo)
	if !ok {
		return "no recorded change"
	}
	return "last changed " + mergePolicyWhen(c)
}

func mergePolicyWhen(c MergePolicyChange) string {
	who := mergePolicyClean(c.By)
	// Never print an email-like identity: agents quote this on public GitHub.
	if who == "" || strings.Contains(who, "@") {
		who = "unknown"
	}
	return c.At.UTC().Format(time.RFC3339) + " by " + who
}

func mergePolicyChecks(checks []string, empty string) string {
	var names []string
	for _, c := range checks {
		if c = strings.TrimSpace(c); c != "" {
			names = append(names, c)
		}
	}
	if len(names) == 0 {
		return empty
	}
	return joinCapped(names, mergePolicyMaxPatterns)
}

func joinCapped(values []string, limit int) string {
	var out []string
	for _, v := range values {
		if v = mergePolicyClean(v); v != "" {
			out = append(out, v)
		}
	}
	if len(out) > limit {
		return strings.Join(out[:limit], ", ") + fmt.Sprintf(", ... (+%d more)", len(out)-limit)
	}
	return strings.Join(out, ", ")
}

// mergePolicyClean keeps a config value on one line.
func mergePolicyClean(v string) string {
	return strings.Join(strings.Fields(v), " ")
}
