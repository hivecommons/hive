package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/priorityitems"
)

// Priority items (hivecommons/hive#26224).
//
// The owner's rule: an item with a star, an issue an end-user customer
// opened, or an item marked high priority is worked on first. Before this
// file the three signals lived apart - a star was a per-user view preference
// nothing but the Activity Monitor read, the end-user mark ordered issues
// only, and a PR carried no priority at all - so a starred PR waiting for
// rework or review queued behind every newer item of its class.
//
// priorityClassifier is the ONE place the three signals meet. Every surface
// that orders work asks it, so they cannot disagree:
//
//   - the issue lane's unclaimed set (issues, fix-queue PRs, returned
//     author-owned PRs) and the reviewer lane (arrangeLanePriority), and
//   - the stage tracker row (stageTrackerApplyPriority), which names the
//     reasons so the board can show them.
//
// It decides order, never eligibility: the lanes call it on the items they
// have ALREADY decided to offer.

// priorityClassifier resolves hub.priority_items against the live config,
// the label-to-priority mapping and the star store. It is cheap (no I/O
// beyond the star store's one-time load) and is built per lane build.
func (s *Server) priorityClassifier() *priorityitems.Classifier {
	if s == nil {
		return nil
	}
	cfg := s.laneConfig()
	if cfg == nil {
		return nil
	}
	hub := cfg.Hub
	policy := priorityitems.Policy{
		Enabled:       hub.PriorityItemsEnabled(),
		Stars:         hub.PriorityItemsStars(),
		EndUserIssues: hub.PriorityItemsEndUserIssues(),
		Labels:        priorityItemLabels(hub),
		OrdinaryAfter: hub.PriorityItemsOrdinaryAfter(),
	}
	var starred []string
	if policy.Enabled && policy.Stars {
		starred = s.stars().KeysOf(func(login string) bool {
			// A star counts only while its user holds a counted role on THIS
			// hive right now: the live allowlist, the same source a session's
			// role is read from, so a revoked or demoted user's stars stop
			// counting at once. A login the allowlist does not name counts
			// for nothing.
			role, ok := cfg.Dashboard.AuthorizedRole(login)
			return ok && hub.PriorityItemsStarRoleCounts(role)
		})
	}
	return priorityitems.New(policy, starred)
}

// priorityItemLabels is the set of labels that count as high priority:
// hub.priority_items.labels plus every label governor.labels.priority maps
// at or above hub.priority_items.min_label_priority.
func priorityItemLabels(hub config.HubConfig) []string {
	labels := hub.PriorityItemsLabels()
	level := hub.PriorityItemsMinLabelPriority()
	if level == config.PriorityItemsLabelPriorityOff {
		return labels
	}
	floor := ghpkg.BeadPriority(ghpkg.NormalizePriority(level))
	for _, entry := range ghpkg.LabelPriorityMapping() {
		priority := ghpkg.NormalizePriority(entry.Priority)
		if priority == ghpkg.PriorityNone || ghpkg.BeadPriority(priority) > floor {
			continue
		}
		labels = append(labels, entry.Label)
	}
	return labels
}

// arrangeLanePriority stamps priority / priority_reasons on a lane's
// offerable items and moves the priority items ahead, keeping each class in
// the order it arrived in and leaving one slot for an ordinary item after
// every hub.priority_items.ordinary_after priority items so a long list of
// stars cannot starve the rest. With the rule off, or nothing marked, the
// list is returned as it came.
func (s *Server) arrangeLanePriority(items []clankerRoleWorkItem) []clankerRoleWorkItem {
	classifier := s.priorityClassifier()
	if !classifier.Active() || len(items) == 0 {
		return items
	}
	canonical := map[string]string{}
	for i := range items {
		repo := items[i].Repo
		full, seen := canonical[repo]
		if !seen {
			full = s.canonicalLaneRepo(repo)
			canonical[repo] = full
		}
		items[i].PriorityReasons = classifier.Reasons(items[i].Number, items[i].priorityLabels, items[i].EndUser, repo, full)
		items[i].Priority = len(items[i].PriorityReasons) > 0
	}
	return priorityitems.Arrange(items, func(it clankerRoleWorkItem) bool { return it.Priority }, classifier.OrdinaryAfter())
}

// trackerPRLabels indexes the tracker's pull requests by the lane's item key
// so a fix-queue PR, which carries no labels of its own, can be classified.
func (s *Server) trackerPRLabels(items []StageTrackerItem) map[string][]string {
	out := map[string][]string{}
	for _, it := range items {
		if it.Kind != "pr" || len(it.Labels) == 0 {
			continue
		}
		out[authorOwnedLaneItemKey(s.canonicalLaneRepo(it.Repo), it.Number)] = it.Labels
	}
	return out
}

// stageTrackerApplyPriority names, on every tracker row, why the hive hands
// the item out first (priority_reasons), so the board shows the same answer
// the lanes order by. A row with no reason carries none.
func (s *Server) stageTrackerApplyPriority(items []StageTrackerItem) {
	classifier := s.priorityClassifier()
	if !classifier.Active() {
		return
	}
	for i := range items {
		items[i].PriorityReasons = classifier.Reasons(items[i].Number, items[i].Labels, items[i].EndUserIssue, items[i].Repo)
	}
}

// KeysOf returns the star keys of every user counts accepts, without
// duplicates. It is the hive-wide reading of the per-user store: the store
// stays per user (a star is still each person's own pin on the board), and
// the caller says whose stars reorder the hive's work.
func (st *starStore) KeysOf(counts func(login string) bool) []string {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.load()
	seen := map[string]struct{}{}
	var out []string
	for login, keys := range st.items {
		if !counts(login) {
			continue
		}
		for _, key := range keys {
			key = strings.ToLower(strings.TrimSpace(key))
			if _, dup := seen[key]; dup || key == "" {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, key)
		}
	}
	return out
}
