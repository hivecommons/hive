package dashboard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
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

// priorityClassifier is the classifier every hand-out path asks: an item's
// own reasons (ownPriorityClassifier) plus, for a pull request, the reasons of
// the open issues it closes, as the last stage-tracker build worked them out
// (stageTrackerApplyPriority, hivecommons/hive#26447).
func (s *Server) priorityClassifier() *ghpkg.PriorityItemClassifier {
	classifier := s.ownPriorityClassifier()
	if !classifier.Active() {
		return classifier
	}
	reasons, opened := s.stars().inheritedIndex()
	return classifier.WithInherited(reasons).WithIssueOpened(opened)
}

// setInherited replaces what pull requests take from the open issues they
// close: the reasons, and when the oldest of them was opened. The caller must
// not change the maps afterwards.
func (st *starStore) setInherited(index map[string][]string, opened map[string]time.Time) {
	st.mu.Lock()
	st.inherited, st.issueOpened = index, opened
	st.mu.Unlock()
}

// inheritedIndex returns the indexes the last stage-tracker build stored, or
// nil. The caller must not change them.
func (st *starStore) inheritedIndex() (map[string][]string, map[string]time.Time) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.inherited, st.issueOpened
}

// ownPriorityClassifier resolves hub.priority_items against the live config,
// the label-to-priority mapping and the star store. It is cheap (no I/O
// beyond the star store's one-time load) and is built per lane build. It
// answers for an item's own star, author and labels only.
func (s *Server) ownPriorityClassifier() *ghpkg.PriorityItemClassifier {
	if s == nil {
		return nil
	}
	cfg := s.laneConfig()
	if cfg == nil {
		return nil
	}
	hub := cfg.HubView()
	policy := ghpkg.PriorityItemPolicy{
		Enabled:       hub.PriorityItemsEnabled(),
		Stars:         hub.PriorityItemsStars(),
		EndUserIssues: hub.PriorityItemsEndUserIssues(),
		Labels:        priorityItemLabels(hub),
		OrdinaryAfter: hub.PriorityItemsOrdinaryAfter(),
	}
	var starred []string
	if policy.Enabled && policy.Stars {
		starred = s.stars().KeysOf(time.Now(), func(login, seenRole string) bool {
			// A star counts only while its user holds a counted role on THIS
			// hive, resolved the way the dashboard authorizes that user's own
			// requests (liveAllowlistRole, session_live_role.go):
			//   - the access list names the user: that role, read live, so a
			//     grant, a demotion or a removal binds at once. A hub-hosted
			//     hive's list is the hub's own (owner first), delivered on
			//     every heartbeat;
			//   - no access list governs (a hub-proxied hive whose list does
			//     not name the user, or an open hive): the role the request
			//     path last established for that user - the hub's proved
			//     X-Hive-Role header, noted on the user's /api/stars calls;
			//   - the access list is enforced and the user is not on it:
			//     nobody.
			role, ok := s.liveAllowlistRole(login, seenRole)
			return ok && hub.PriorityItemsStarRoleCounts(role)
		})
	}
	return ghpkg.NewPriorityItemClassifier(policy, starred)
}

// priorityItemLabels is the set of labels that count as high priority:
// the labels setting plus every label governor.labels.priority maps
// at or above the min_label_priority setting.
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
// every group of ordinary_after priority items, so a long list of
// stars cannot starve the rest. With the rule off, or nothing marked, the
// list is returned as it came — except a rework row on offer past its limit,
// which is handed out first whatever the priority-items rule says: its take
// is due, and overdue is never a resting state (hivecommons/hive#27710).
func (s *Server) arrangeLanePriority(items []clankerRoleWorkItem) []clankerRoleWorkItem {
	classifier := s.priorityClassifier()
	if len(items) == 0 {
		return items
	}
	if classifier.Active() {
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
	}
	// Stamped after the classifier's own reasons, so the overdue mark is
	// added to them, not written over them.
	overdue := false
	for i := range items {
		if !items[i].offerOverdue {
			continue
		}
		items[i].PriorityReasons = append(items[i].PriorityReasons, ghpkg.PriorityReasonOfferPastLimit)
		items[i].Priority = true
		overdue = true
	}
	if !overdue && !classifier.Active() {
		return items
	}
	return ghpkg.ArrangePriorityItems(items, func(it clankerRoleWorkItem) bool { return it.Priority }, classifier.OrdinaryAfter())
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
//
// A pull request row also takes the reasons of the open issues it closes
// (hivecommons/hive#26447). Only a closing link counts (Via is empty),
// and only to an issue that has a row in items, which means it is open and in
// the same repository. The result is written on the row and stored for
// priorityClassifier under the row's spelling of the repository; the lanes
// and the round-robin ask with their own spelling and the canonical one, so
// they find it. It is worked out again on every build from the issues' own
// reasons (ownPriorityClassifier), never from the stored index, so a pull
// request loses the mark when its issue does.
//
// An item a blocked row waits for is a priority item too, and so is the pull
// request that closes it (stageTrackerWaitedFor).
func (s *Server) stageTrackerApplyPriority(items []StageTrackerItem) {
	classifier := s.ownPriorityClassifier()
	if !classifier.Active() {
		if s != nil {
			s.stars().setInherited(nil, nil)
		}
		return
	}
	issueReasons := map[string][]string{}
	issueOpened := map[string]time.Time{}
	inherited, opened := map[string][]string{}, map[string]time.Time{}
	waitedFor := stageTrackerWaitedFor(items)
	for i := range items {
		items[i].PriorityReasons = classifier.Reasons(items[i].Number, items[i].Labels, items[i].EndUserIssue, items[i].Repo)
		if key := ghpkg.PriorityItemKey(items[i].Repo, items[i].Number); waitedFor[key] {
			inherited[key] = []string{ghpkg.PriorityReasonUnblocks}
			items[i].PriorityReasons = ghpkg.MergePriorityReasons(items[i].PriorityReasons, inherited[key])
		}
		if items[i].Kind == "issue" && items[i].CreatedAt != nil && !items[i].CreatedAt.IsZero() {
			issueOpened[ghpkg.PriorityItemKey(items[i].Repo, items[i].Number)] = *items[i].CreatedAt
		}
		if items[i].Kind == "issue" && len(items[i].PriorityReasons) > 0 {
			issueReasons[ghpkg.PriorityItemKey(items[i].Repo, items[i].Number)] = items[i].PriorityReasons
		}
	}
	for i := range items {
		if items[i].Kind != "pr" {
			continue
		}
		var taken []string
		for _, li := range items[i].LinkedIssues {
			if li.Via != "" {
				continue
			}
			taken = ghpkg.MergePriorityReasons(taken, issueReasons[ghpkg.PriorityItemKey(items[i].Repo, li.Number)])
			key := ghpkg.PriorityItemKey(items[i].Repo, items[i].Number)
			if at, ok := issueOpened[ghpkg.PriorityItemKey(items[i].Repo, li.Number)]; ok && (opened[key].IsZero() || at.Before(opened[key])) {
				opened[key] = at
			}
		}
		if len(taken) == 0 {
			continue
		}
		items[i].PriorityReasons = ghpkg.MergePriorityReasons(items[i].PriorityReasons, taken)
		key := ghpkg.PriorityItemKey(items[i].Repo, items[i].Number)
		inherited[key] = ghpkg.MergePriorityReasons(inherited[key], taken)
	}
	s.stars().setInherited(inherited, opened)
}

// stageTrackerWaitedFor lists, by ghpkg.PriorityItemKey, every open item that a
// blocked row waits for. A block used to be looked at only for whether its
// blocker had closed, and nothing made the blocker move (hivecommons/hive#29179).
// A chain needs no walk: a blocker that is blocked itself is a blocked row, and
// marks its own blocker. A row on hold marks nothing: a person stopped it.
func stageTrackerWaitedFor(items []StageTrackerItem) map[string]bool {
	out := map[string]bool{}
	for _, it := range items {
		if it.OnHold || !stageTrackerIssueBlocked(it) {
			continue
		}
		for _, ref := range stageTrackerBlockedRefs(it) {
			resolved := ref.In(it.Repo)
			if strings.EqualFold(resolved.Repo, it.Repo) && resolved.Number == it.Number {
				continue
			}
			out[ghpkg.PriorityItemKey(resolved.Repo, resolved.Number)] = true
		}
	}
	return out
}

// starRoleMaxAge bounds how long a role noted from a request stands in for a
// user the access list does not name: the lifetime of a dashboard session, so
// it is trusted exactly as long as the session role liveAllowlistRole would
// otherwise fall back to. A user who has not opened the board for longer no
// longer reorders the hive's work through an old role.
const starRoleMaxAge = sessionTTL

// starRoleRefresh is how often an unchanged role is written again, so a
// board that polls /api/stars does not rewrite the file on every poll.
const starRoleRefresh = time.Hour

// starRoleSeen is the role the dashboard's request path last established for
// a starring user, and when.
type starRoleSeen struct {
	Role   string    `json:"role"`
	SeenAt time.Time `json:"seen_at"`
}

// rolesPath is the sidecar file the noted roles persist in. The stars file
// keeps its shape (login to keys), so an older hive reads it unchanged.
func (st *starStore) rolesPath() string {
	if st.path == "" {
		return ""
	}
	return strings.TrimSuffix(st.path, filepath.Ext(st.path)) + "-roles.json"
}

func (st *starStore) loadRoles() {
	if st.rolesLoaded {
		return
	}
	st.rolesLoaded = true
	st.roles = map[string]starRoleSeen{}
	path := st.rolesPath()
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var roles map[string]starRoleSeen
	if json.Unmarshal(data, &roles) == nil && roles != nil {
		st.roles = roles
	}
}

// NoteRole records the role the request path established for login (the
// live session role, or the hub's proved X-Hive-Role header). An empty role
// records nothing and leaves an earlier one to age out. The write is best
// effort: a role that could not be saved is still held in memory, and a
// star is never refused for it.
func (st *starStore) NoteRole(login, role string, now time.Time) {
	login = strings.ToLower(strings.TrimSpace(login))
	role = strings.ToLower(strings.TrimSpace(role))
	if login == "" || role == "" {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.loadRoles()
	if have, ok := st.roles[login]; ok && have.Role == role && now.Sub(have.SeenAt) < starRoleRefresh {
		return
	}
	st.roles[login] = starRoleSeen{Role: role, SeenAt: now.UTC()}
	path := st.rolesPath()
	if path == "" {
		return
	}
	data, err := json.MarshalIndent(st.roles, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

// seenRoleLocked is the noted role for login, or "" when none was noted or
// it is older than starRoleMaxAge.
func (st *starStore) seenRoleLocked(login string, now time.Time) string {
	st.loadRoles()
	seen, ok := st.roles[strings.ToLower(login)]
	if !ok || now.Sub(seen.SeenAt) >= starRoleMaxAge {
		return ""
	}
	return seen.Role
}

// KeysOf returns the star keys of every user counts accepts, without
// duplicates. It is the hive-wide reading of the per-user store: the store
// stays per user (a star is still each person's own pin on the board), and
// the caller says whose stars reorder the hive's work. counts is given the
// login and the role last noted for it ("" when none is fresh).
func (st *starStore) KeysOf(now time.Time, counts func(login, seenRole string) bool) []string {
	st.mu.Lock()
	defer st.mu.Unlock()
	_ = st.load() // load logged it: nobody has a star yet, and the next call reads again
	seen := map[string]struct{}{}
	var out []string
	for login, keys := range st.items {
		if !counts(login, st.seenRoleLocked(login, now)) {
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

// PriorityItemClassifier is priorityClassifier for callers outside this
// package: the hive installs it as the source of its own issue order
// (github.SetPriorityItemSource), and the merge train reads it for its
// order (automerge.Options.PriorityItems, hivecommons/hive#26438). Safe on
// a nil Server, which answers nil.
func (s *Server) PriorityItemClassifier() *ghpkg.PriorityItemClassifier {
	return s.priorityClassifier()
}
