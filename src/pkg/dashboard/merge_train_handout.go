package dashboard

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Outside merge trains first (hivecommons/hive#26263).
//
// The owner's rule: prioritize the pull requests in no merge train, get that
// throughput out of the way, and work on the trains when things quiet down.
// The rule itself is ghpkg.DecideMergeTrainHandout and ghpkg.ArrangeMergeTrainHandout. This
// file gives them the facts and applies their answer at the hand-out points
// the dashboard owns:
//
//   - the tracker build works out, for every member of an early merge train,
//     whether it is the front, whether its only problem is its base, how many
//     pull requests outside trains are waiting in its repository and since
//     when it waits (stageTrackerApplyTrainHandout), writes the answer on the
//     row and keeps the facts in memory;
//   - the role-work lanes ask arrangeLaneTrains;
//   - the relay's fix selection asks withoutTrainWaitingFixes.
//
// All three read the same facts, so they cannot disagree. They change order
// and add one withhold reason; they never offer an item a lane's own
// admission refused.

// withheldReasonMergeTrainWaits is the lane's code for a train member that
// is not the front and whose only problem is its base.
// Its label, Held back tag and short phrase are beside the rest of the
// vocabulary (contribute_withheld.go, contribute_offerability.go).
const withheldReasonMergeTrainWaits = ghpkg.MergeTrainHandoutWaitsForFront

// mergeTrainHandoutMaxAge bounds how old the tracker's train facts may be
// before a hand-out point stops using them. Past it the points hand out as
// if no pull request were in a train. A hive whose tracker is rebuilt less
// often keeps them for mergeTrainHandoutMaxBuilds cache lifetimes instead, so
// a long cache_ttl_s or eval interval does not switch the rule off.
const (
	mergeTrainHandoutMaxAge    = 10 * time.Minute
	mergeTrainHandoutMaxBuilds = 2
)

// mergeTrainHandoutFactsAge is how long this hive uses the facts of one build.
func (s *Server) mergeTrainHandoutFactsAge() time.Duration {
	return max(mergeTrainHandoutMaxAge, mergeTrainHandoutMaxBuilds*s.stageTrackerCacheTTL())
}

// StageTrackerHeadOverlapHandout says, on a train member's row, how the
// hand-out treats it.
type StageTrackerHeadOverlapHandout struct {
	// Front is true for the member at position 1 of its train.
	Front bool `json:"front"`
	// BaseOnly is true when the row's only problem is its base: behind or
	// conflicting, no failing check of its own, no changes requested.
	BaseOnly bool `json:"base_only"`
	// OutsideWaiting is how many pull requests outside trains are ready or
	// reworkable in this repository.
	OutsideWaiting int `json:"outside_waiting"`
	// Waiting is why the row is not handed out now:
	// merge_train_waits_for_front or merge_train_after_outside; "" when it
	// is handed out as usual. NoRebase is true when it may be worked on but
	// its branch must not be rebased or updated before its turn.
	Waiting  string `json:"waiting,omitempty"`
	NoRebase bool   `json:"no_rebase,omitempty"`
	// Starved is true once the row waited past the mode's maximum wait
	// (HandoutPolicy.MaxWait) and is handed out
	// like a pull request outside trains.
	Starved bool `json:"starved,omitempty"`
	// Note is the line a row shows.
	Note string `json:"note,omitempty"`
}

// MergeTrainRepoCounts is one repository's entry in the merge_trains block
// of /api/status.
type MergeTrainRepoCounts struct {
	Repo string `json:"repo"`
	// Trains is how many merge trains the open pull requests form; InTrains
	// how many pull requests are members; OutsideTrains how many compared
	// pull requests are in none; Uncompared how many heads are not compared
	// yet.
	Trains        int `json:"trains"`
	InTrains      int `json:"in_trains"`
	OutsideTrains int `json:"outside_trains"`
	Uncompared    int `json:"uncompared"`
	// OutsideWaiting is how many pull requests outside trains are ready or
	// reworkable now; Withheld how many train members wait for the front and
	// Deferred how many are handed out after the others.
	OutsideWaiting int `json:"outside_waiting"`
	Withheld       int `json:"withheld"`
	Deferred       int `json:"deferred"`
}

// MergeTrainStatus is the merge_trains block of /api/status.
type MergeTrainStatus struct {
	// OutsideTrainsFirst, OutsideTrainsThreshold and
	// TrainMemberMaxWaitMinutes repeat the effective settings.
	OutsideTrainsFirst        bool                   `json:"enabled"`
	OutsideTrainsThreshold    int                    `json:"threshold"`
	TrainMemberMaxWaitMinutes int                    `json:"max_wait_minutes"`
	GeneratedAt               time.Time              `json:"generated_at"`
	Repos                     []MergeTrainRepoCounts `json:"repos"`
}

// mergeTrainHandoutState is what the tracker build leaves for the hand-out
// points (Server.mergeTrains embeds it through headOverlapState).
type mergeTrainHandoutState struct {
	handoutAt    time.Time
	handoutFacts map[string]ghpkg.MergeTrainHandoutFacts
	// handoutFirstSeen is mergeTrainFirstSeen's answer for the last build.
	handoutFirstSeen map[string]time.Time
	handoutCounts    []MergeTrainRepoCounts
}

// handoutPolicy is the live auto_merge.pr_overlap hand-out mode.
func (s *Server) handoutPolicy() ghpkg.MergeTrainHandoutPolicy {
	cfg := s.laneConfig()
	if cfg == nil {
		return ghpkg.MergeTrainHandoutPolicy{}
	}
	p := cfg.AutoMerge.PROverlap
	return ghpkg.MergeTrainHandoutPolicy{Enabled: p.OutsideTrainsFirstEnabled(), OutsideThreshold: p.EffectiveOutsideTrainsThreshold(), MaxWait: p.EffectiveTrainMemberMaxWait()}
}

// mergeTrainConflictReasons are the lane reasons that say a pull request's
// problem is its base.
var mergeTrainConflictReasons = []string{"conflicting", "not-mergeable", "label:needs-rebase", "behind"}

// mergeTrainReasonOnlyStage is no stage at all: it asks
// stageTrackerTrainUnderRepair about the reason alone, because a member at a
// repair stage may still have nothing but its base to fix.
const mergeTrainReasonOnlyStage = 0

// stageTrackerBaseOnly reports whether a row's only problem is its base: it
// is behind or conflicting, and it has no failing check of its own and no
// changes requested.
func stageTrackerBaseOnly(it *StageTrackerItem) bool {
	reason := strings.ToLower(strings.TrimSpace(it.Reason))
	if it.ciRed || stageReasonChangesRequested(reason) || strings.HasPrefix(reason, reworkReasonOptionalCheckPrefix) || stageTrackerTrainUnderRepair(mergeTrainReasonOnlyStage, reason) != "" {
		return false
	}
	if slices.Contains(mergeTrainConflictReasons, reason) || slices.Contains(it.Modifiers, modNeedsRebase) {
		return true
	}
	return slices.ContainsFunc(it.Labels, func(l string) bool { return strings.EqualFold(strings.TrimSpace(l), modNeedsRebase) })
}

// stageTrackerOutsideWaiting reports whether a row counts as a pull request
// outside trains that is waiting: in no train, and ready to merge or up for
// rework.
func stageTrackerOutsideWaiting(it *StageTrackerItem) bool {
	if it.Kind != "pr" || (it.HeadOverlap != nil && it.HeadOverlap.Train != nil) {
		return false
	}
	return stageTrackerHeadOverlapReady(it) || it.Stage == stagelabels.Fixing.Number() || stageTrackerAuthorOwnedLaneStage(it.Stage)
}

// mergeTrainHandoutKey keys the facts: the lane's item key.
func mergeTrainHandoutKey(repo string, number int) string {
	return authorOwnedLaneItemKey(repo, number)
}

// stageTrackerOrdinal prints 1st, 2nd, 3rd, 4th.
func stageTrackerOrdinal(n int) string {
	suffix := "th"
	if tens := n % 100; tens < 11 || tens > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return strconv.Itoa(n) + suffix
}

// mergeTrainHandoutNote words a decision for a row.
func mergeTrainHandoutNote(f ghpkg.MergeTrainHandoutFacts, d ghpkg.MergeTrainHandoutDecision) string {
	seat := "merge train · " + stageTrackerOrdinal(f.Position) + " of " + strconv.Itoa(f.Size)
	switch {
	case d.Reason == ghpkg.MergeTrainHandoutWaitsForFront:
		return seat + " · rebased when it reaches the front"
	case d.Reason == ghpkg.MergeTrainHandoutAfterOutside:
		noun := " pull requests"
		if f.OutsideWaiting == 1 {
			noun = " pull request"
		}
		return "merge train · worked after " + strconv.Itoa(f.OutsideWaiting) + noun + " outside trains"
	case d.Starved:
		return seat + " · waited past the limit, handed out now"
	case d.NoRebase:
		return seat + " · may be fixed, not rebased before its turn"
	}
	return ""
}

// stageTrackerApplyTrainHandout writes head_overlap.handout on every train
// member's row and keeps the facts and the per-repository counts for the
// hand-out points and /api/status. It runs after head_overlap and the
// priority reasons are on the rows.
func (s *Server) stageTrackerApplyTrainHandout(resp *StageTrackerResponse, qualify func(string) string, now time.Time) {
	if s == nil || resp == nil || resp.HeadOverlap == nil {
		return
	}
	policy := s.handoutPolicy()
	counts := map[string]*MergeTrainRepoCounts{}
	var repos []string
	count := func(repo string) *MergeTrainRepoCounts {
		c, ok := counts[repo]
		if !ok {
			c = &MergeTrainRepoCounts{Repo: repo}
			counts[repo] = c
			repos = append(repos, repo)
		}
		return c
	}
	for _, summary := range resp.HeadOverlap.Repos {
		count(summary.Repo).Trains = len(summary.Trains)
	}
	for i := range resp.Items {
		it := &resp.Items[i]
		if it.Kind != "pr" {
			continue
		}
		c := count(qualify(it.Repo))
		switch {
		case it.HeadOverlap == nil:
			c.Uncompared++
		case it.HeadOverlap.Train != nil:
			c.InTrains++
		default:
			c.OutsideTrains++
		}
		if stageTrackerOutsideWaiting(it) {
			c.OutsideWaiting++
		}
	}
	firstSeen := s.mergeTrainFirstSeen(resp.Items, qualify, now)
	facts := map[string]ghpkg.MergeTrainHandoutFacts{}
	for i := range resp.Items {
		it := &resp.Items[i]
		if it.Kind != "pr" || it.HeadOverlap == nil || it.HeadOverlap.Train == nil {
			continue
		}
		repo := qualify(it.Repo)
		c := count(repo)
		seat := it.HeadOverlap.Train
		f := ghpkg.MergeTrainHandoutFacts{Priority: len(it.PriorityReasons) > 0, InTrain: true, Front: seat.Position == 1, Position: seat.Position, Size: seat.Size,
			BaseOnly: stageTrackerBaseOnly(it), OutsideWaiting: c.OutsideWaiting}
		if it.StageSince != nil {
			f.WaitingSince = *it.StageSince
		} else {
			f.WaitingSince = firstSeen[mergeTrainHandoutKey(repo, it.Number)]
		}
		facts[mergeTrainHandoutKey(repo, it.Number)] = f
		d := ghpkg.DecideMergeTrainHandout(f, policy, now)
		switch {
		case d.Withhold:
			c.Withheld++
		case d.Deferred:
			c.Deferred++
		}
		it.HeadOverlap.Handout = &StageTrackerHeadOverlapHandout{Front: f.Front, BaseOnly: f.BaseOnly, OutsideWaiting: f.OutsideWaiting,
			Waiting: d.Reason, NoRebase: d.NoRebase, Starved: d.Starved, Note: mergeTrainHandoutNote(f, d)}
	}
	list := make([]MergeTrainRepoCounts, 0, len(repos))
	for _, repo := range repos {
		list = append(list, *counts[repo])
	}
	s.mergeTrains.headOverlapMu.Lock()
	s.mergeTrains.handoutAt, s.mergeTrains.handoutFacts, s.mergeTrains.handoutCounts, s.mergeTrains.handoutFirstSeen = now, facts, list, firstSeen
	s.mergeTrains.headOverlapMu.Unlock()
}

// mergeTrainFirstSeen is when the hive first saw each train member that has no
// stage record, and so no time it entered its stage: its wait is counted from
// then, so that it is bounded too. An entry is kept while the pull request is
// on the board without a record, also through a build in which it is in no
// train. It lives in memory, so a restart starts the count again.
func (s *Server) mergeTrainFirstSeen(items []StageTrackerItem, qualify func(string) string, now time.Time) map[string]time.Time {
	s.mergeTrains.headOverlapMu.RLock()
	previous := s.mergeTrains.handoutFirstSeen
	s.mergeTrains.headOverlapMu.RUnlock()
	seen := map[string]time.Time{}
	for i := range items {
		it := &items[i]
		if it.Kind != "pr" || it.StageSince != nil {
			continue
		}
		key := mergeTrainHandoutKey(qualify(it.Repo), it.Number)
		if at, ok := previous[key]; ok {
			seen[key] = at
		} else if it.HeadOverlap != nil && it.HeadOverlap.Train != nil {
			seen[key] = now
		}
	}
	return seen
}

// mergeTrainHandoutFacts returns the facts the last tracker build left, nil
// when the mode is off or they are older than mergeTrainHandoutFactsAge.
func (s *Server) mergeTrainHandoutFacts(now time.Time) map[string]ghpkg.MergeTrainHandoutFacts {
	if s == nil || !s.handoutPolicy().Enabled {
		return nil
	}
	s.mergeTrains.headOverlapMu.RLock()
	defer s.mergeTrains.headOverlapMu.RUnlock()
	if s.mergeTrains.handoutAt.IsZero() || now.Sub(s.mergeTrains.handoutAt) > s.mergeTrainHandoutFactsAge() {
		return nil
	}
	return s.mergeTrains.handoutFacts
}

// MergeTrainStatusBlock is the merge_trains block of /api/status; nil before
// the first tracker build with the comparison on.
func (s *Server) MergeTrainStatusBlock() *MergeTrainStatus {
	if s == nil {
		return nil
	}
	s.mergeTrains.headOverlapMu.RLock()
	at, counts := s.mergeTrains.handoutAt, slices.Clone(s.mergeTrains.handoutCounts)
	s.mergeTrains.headOverlapMu.RUnlock()
	if at.IsZero() {
		return nil
	}
	policy := s.handoutPolicy()
	if counts == nil {
		counts = []MergeTrainRepoCounts{}
	}
	return &MergeTrainStatus{OutsideTrainsFirst: policy.Enabled, OutsideTrainsThreshold: policy.OutsideThreshold,
		TrainMemberMaxWaitMinutes: int(policy.MaxWait / time.Minute), GeneratedAt: at, Repos: counts}
}

// arrangeLaneTrains applies the hand-out rule to a role-work lane: a train
// member that waits for the front with nothing but its base to fix moves to
// the withheld rows, and train members come after the other items while
// pull requests outside trains are waiting. withholdBaseOnly is false for a
// lane that does no rework (the reviewer lane): there the rule only orders.
func (s *Server) arrangeLaneTrains(items []clankerRoleWorkItem, withheld []clankerRoleWorkWithheld, withholdBaseOnly bool, now time.Time) ([]clankerRoleWorkItem, []clankerRoleWorkWithheld) {
	facts := s.mergeTrainHandoutFacts(now)
	if len(facts) == 0 || len(items) == 0 {
		return items, withheld
	}
	policy := s.handoutPolicy()
	decisions := make(map[string]ghpkg.MergeTrainHandoutDecision, len(items))
	notes := map[string]string{}
	offered, held := ghpkg.ArrangeMergeTrainHandout(items, func(it clankerRoleWorkItem) ghpkg.MergeTrainHandoutDecision {
		key := mergeTrainHandoutKey(s.canonicalLaneRepo(it.Repo), it.Number)
		f, ok := facts[key]
		if !ok || !laneItemIsPullRequest(it) {
			return ghpkg.MergeTrainHandoutDecision{}
		}
		f.Priority = f.Priority || it.Priority
		if !withholdBaseOnly {
			f.BaseOnly = false
		}
		d := ghpkg.DecideMergeTrainHandout(f, policy, now)
		decisions[key], notes[key] = d, mergeTrainHandoutNote(f, d)
		return d
	})
	for _, it := range held {
		key := mergeTrainHandoutKey(s.canonicalLaneRepo(it.Repo), it.Number)
		withheld = append(withheld, clankerRoleWorkWithheld{Repo: it.Repo, Number: it.Number, Title: it.Title, URL: it.URL,
			Reason: withheldReasonMergeTrainWaits, Filtered: filterExcluded, Short: notes[key], Detail: withheldReasonLabels[withheldReasonMergeTrainWaits]})
	}
	for i := range offered {
		key := mergeTrainHandoutKey(s.canonicalLaneRepo(offered[i].Repo), offered[i].Number)
		if d, ok := decisions[key]; ok {
			offered[i].MergeTrainNoRebase, offered[i].MergeTrainNote = d.NoRebase, notes[key]
		}
	}
	if offered == nil {
		offered = []clankerRoleWorkItem{}
	}
	return offered, withheld
}

// laneItemIsPullRequest reports whether a lane item is a pull request (a
// fix-queue row, an author-owned rework row or a review-queue head) rather
// than an issue, which is in no train.
func laneItemIsPullRequest(it clankerRoleWorkItem) bool {
	return it.HeadSHA != "" || it.PriorityTier == prPriorityTier || it.Source == string(clankerLaneReviewQueue)
}

// withoutTrainWaitingFixes applies the same rule to the relay's fix
// selection: of the queued fixes this relay could take, the train members
// that wait for the front with nothing but their base to fix are left out,
// and while any other takeable fix remains the train members that come
// after the others are left out too. now is the caller's clock.
func (h *ContributeWSHub) withoutTrainWaitingFixes(takeable map[string]fixTake, queued []fixqueue.Item, now time.Time) map[string]fixTake {
	if h == nil || h.server == nil || len(takeable) == 0 {
		return takeable
	}
	facts := h.server.mergeTrainHandoutFacts(now)
	if len(facts) == 0 {
		return takeable
	}
	policy := h.server.handoutPolicy()
	var deferred []string
	for _, it := range queued {
		if _, ok := takeable[it.Key()]; !ok {
			continue
		}
		f, ok := facts[mergeTrainHandoutKey(h.server.canonicalLaneRepo(it.Repo), it.Number)]
		if !ok {
			continue
		}
		if it.HumanChangesRequested {
			f.BaseOnly = false
		}
		switch d := ghpkg.DecideMergeTrainHandout(f, policy, now); {
		case d.Withhold:
			delete(takeable, it.Key())
		case d.Deferred:
			deferred = append(deferred, it.Key())
		}
	}
	if len(deferred) < len(takeable) {
		for _, key := range deferred {
			delete(takeable, key)
		}
	}
	return takeable
}
