package proverlap

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultRetention is how long the store keeps a pull request it no longer
// hears about, and a merged pull request's outcome: long enough to compare
// one week of trains with the next.
const DefaultRetention = 14 * 24 * time.Hour

// Record is what the store keeps for one pull request.
type Record struct {
	// Head is the latest observation whose file list was read. Its SHA can
	// trail CurrentSHA while the read is pending.
	Head Head `json:"head"`
	// CurrentSHA is the head last listed and Heads how many distinct heads
	// were listed since the pull request was first seen. FirstHeadAt is when
	// the first was seen and SeenAt when the pull request was last listed.
	CurrentSHA  string    `json:"current_sha"`
	Heads       int       `json:"heads"`
	FirstHeadAt time.Time `json:"first_head_at"`
	SeenAt      time.Time `json:"seen_at"`
	// SiblingRebases counts the new heads that followed the merge of a pull
	// request changing the same lines. PendingCauses are the merged pull
	// requests the next new head will be attributed to.
	SiblingRebases int   `json:"sibling_rebases,omitempty"`
	PendingCauses  []int `json:"pending_causes,omitempty"`
}

// Outcome is one merged pull request, kept to measure trains over time.
type Outcome struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	// TrainID and TrainSize describe the train the pull request was in when
	// it merged; TrainID is "" for one that related to no other.
	TrainID        string    `json:"train_id,omitempty"`
	TrainSize      int       `json:"train_size,omitempty"`
	Heads          int       `json:"heads"`
	SiblingRebases int       `json:"sibling_rebases,omitempty"`
	FirstHeadAt    time.Time `json:"first_head_at"`
	MergedAt       time.Time `json:"merged_at"`
}

// Minutes is the wall-clock time from the first head to the merge.
func (o Outcome) Minutes() float64 {
	if o.FirstHeadAt.IsZero() || o.MergedAt.Before(o.FirstHeadAt) {
		return 0
	}
	return o.MergedAt.Sub(o.FirstHeadAt).Minutes()
}

// PairTrial is one measured trial merge of two heads, each already merged
// onto the base tip its key names. It is the exact answer the file-list
// levels only predict (hivecommons/hive#26264).
type PairTrial struct {
	Conflict   bool      `json:"conflict,omitempty"`
	MeasuredAt time.Time `json:"measured_at"`
}

// TrainTrial is one measured trial merge of a train's members together.
type TrainTrial struct {
	Conflict   bool      `json:"conflict,omitempty"`
	MeasuredAt time.Time `json:"measured_at"`
}

// BaseTipRecord names the base tip a repository's measurements were made
// against, and when the mirror last fetched it. A measurement is exact for
// the tip it was made against; when the tip moves, the pairs are measured
// again.
type BaseTipRecord struct {
	SHA string    `json:"sha"`
	At  time.Time `json:"at"`
}

type storeState struct {
	PRs      map[string]Record `json:"prs"`
	Outcomes []Outcome         `json:"outcomes,omitempty"`
	// BaseTips is repo and base branch to the tip last fetched;
	// Trials and TrainTrials are keyed against that tip.
	BaseTips    map[string]BaseTipRecord `json:"base_tips,omitempty"`
	Trials      map[string]PairTrial     `json:"trials,omitempty"`
	TrainTrials map[string]TrainTrial    `json:"train_trials,omitempty"`
}

// Store holds the head observations and merge outcomes, persisted as one
// JSON file. It is safe for concurrent use.
type Store struct {
	mu        sync.Mutex
	path      string
	state     storeState
	now       func() time.Time
	retention time.Duration
}

// NewStore loads the store at path (an empty store when the file does not
// exist). An empty path keeps the store in memory only.
func NewStore(path string) (*Store, error) {
	s := &Store{path: path, now: time.Now, retention: DefaultRetention}
	s.state.PRs = map[string]Record{}
	if path == "" {
		return s, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &s.state); err != nil {
		return nil, err
	}
	if s.state.PRs == nil {
		s.state.PRs = map[string]Record{}
	}
	return s, nil
}

// SetClock injects the clock (tests).
func (s *Store) SetClock(now func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = now
}

func normRepo(repo string) string { return strings.ToLower(strings.TrimSpace(repo)) }

func recordKey(repo string, number int) string {
	return normRepo(repo) + "#" + strconv.Itoa(number)
}

// Sight records that a pull request was listed at sha and reports whether
// that head's file list is already stored. It costs a map lookup, so a
// caller sights every listed pull request on every pass; that is what
// counts a pull request's heads.
func (s *Store) Sight(repo string, number int, sha string) (known bool) {
	sha = strings.TrimSpace(sha)
	if s == nil || number <= 0 || sha == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	key := recordKey(repo, number)
	rec, ok := s.state.PRs[key]
	if !ok {
		rec = Record{FirstHeadAt: now}
	}
	changed := rec.CurrentSHA != sha
	if changed {
		if rec.CurrentSHA != "" && len(rec.PendingCauses) > 0 {
			rec.SiblingRebases++
		}
		rec.PendingCauses = nil
		rec.CurrentSHA = sha
		rec.Heads++
	}
	rec.SeenAt = now
	s.state.PRs[key] = rec
	if changed {
		s.saveLocked()
	}
	return rec.Head.SHA == sha
}

// Observe stores the file list read for one head. An observation of a head
// that is no longer the one last sighted is kept all the same: Sight
// answers "not known" for the newer head, and the read is repeated for it.
func (s *Store) Observe(h Head) {
	if s == nil || h.Number <= 0 || strings.TrimSpace(h.SHA) == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	key := recordKey(h.Repo, h.Number)
	rec, ok := s.state.PRs[key]
	if !ok {
		rec = Record{FirstHeadAt: now, CurrentSHA: h.SHA, Heads: 1, SeenAt: now}
	}
	h.Repo = normRepo(h.Repo)
	if h.ObservedAt.IsZero() {
		h.ObservedAt = now
	}
	rec.Head = h
	s.state.PRs[key] = rec
	s.saveLocked()
}

// Heads returns the stored observation of every pull request in want whose
// stored head is the wanted SHA, and how many of want have none yet.
func (s *Store) Heads(repo string, want map[int]string) (heads []Head, pending int) {
	if s == nil {
		return nil, len(want)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	numbers := make([]int, 0, len(want))
	for n := range want {
		numbers = append(numbers, n)
	}
	sort.Ints(numbers)
	for _, n := range numbers {
		rec, ok := s.state.PRs[recordKey(repo, n)]
		if !ok || rec.Head.SHA == "" || rec.Head.SHA != strings.TrimSpace(want[n]) {
			pending++
			continue
		}
		heads = append(heads, rec.Head)
	}
	return heads, pending
}

// CurrentHeads returns the stored observation of every pull request of repo
// whose observed file list is the head last sighted: the heads a trial-merge
// pass can measure. A pull request whose file list is being re-read is left
// for a later pass.
func (s *Store) CurrentHeads(repo string) []Head {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.currentHeadsLocked(repo)
}

// currentHeadsLocked is CurrentHeads with s.mu held.
func (s *Store) currentHeadsLocked(repo string) []Head {
	prefix := normRepo(repo) + "#"
	type numbered struct {
		number int
		rec    Record
	}
	var found []numbered
	for k, rec := range s.state.PRs {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		n, err := strconv.Atoi(strings.TrimPrefix(k, prefix))
		if err != nil || n <= 0 {
			continue
		}
		found = append(found, numbered{n, rec})
	}
	sort.Slice(found, func(i, j int) bool { return found[i].number < found[j].number })
	var heads []Head
	for _, f := range found {
		if f.rec.Head.SHA != "" && f.rec.Head.SHA == f.rec.CurrentSHA {
			heads = append(heads, f.rec.Head)
		}
	}
	return heads
}

// baseTipKey keys BaseTips: repository and base branch.
func baseTipKey(repo, base string) string {
	return normRepo(repo) + "\x00" + strings.TrimSpace(base)
}

// pairTrialKey keys Trials: repository, the base tip measured against, and
// the two head SHAs in order.
func pairTrialKey(repo, tip, a, b string) string {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if a > b {
		a, b = b, a
	}
	return normRepo(repo) + "\x00" + strings.TrimSpace(tip) + "\x00" + a + "\x00" + b
}

// trainTrialKey keys TrainTrials: repository, the base tip measured against,
// and the members as number@sha, sorted.
func trainTrialKey(repo, tip string, members map[int]string) string {
	parts := make([]string, 0, len(members))
	for n, sha := range members {
		parts = append(parts, strconv.Itoa(n)+"@"+strings.TrimSpace(sha))
	}
	sort.Strings(parts)
	return normRepo(repo) + "\x00" + strings.TrimSpace(tip) + "\x00" + strings.Join(parts, ",")
}

// RecordBaseTip notes the base tip the mirror last fetched for repo's base
// branch; measurements are keyed against it.
func (s *Store) RecordBaseTip(repo, base, sha string) {
	if s == nil || strings.TrimSpace(sha) == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.BaseTips == nil {
		s.state.BaseTips = map[string]BaseTipRecord{}
	}
	s.state.BaseTips[baseTipKey(repo, base)] = BaseTipRecord{SHA: strings.TrimSpace(sha), At: s.now()}
	s.saveLocked()
}

// BaseTip returns the base tip last recorded for repo's base branch.
func (s *Store) BaseTip(repo, base string) (BaseTipRecord, bool) {
	if s == nil {
		return BaseTipRecord{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.state.BaseTips[baseTipKey(repo, base)]
	return rec, ok
}

// RecordPairTrial stores one measured pair trial, made against tip.
func (s *Store) RecordPairTrial(repo, tip, a, b string, conflict bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Trials == nil {
		s.state.Trials = map[string]PairTrial{}
	}
	s.state.Trials[pairTrialKey(repo, tip, a, b)] = PairTrial{Conflict: conflict, MeasuredAt: s.now()}
	s.saveLocked()
}

// PairTrial returns the measurement for two heads against tip.
func (s *Store) PairTrial(repo, tip, a, b string) (PairTrial, bool) {
	if s == nil {
		return PairTrial{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.state.Trials[pairTrialKey(repo, tip, a, b)]
	return t, ok
}

// RecordTrainTrial stores one measured trial of a train's members together,
// made against tip.
func (s *Store) RecordTrainTrial(repo, tip string, members map[int]string, conflict bool) {
	if s == nil || len(members) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.TrainTrials == nil {
		s.state.TrainTrials = map[string]TrainTrial{}
	}
	s.state.TrainTrials[trainTrialKey(repo, tip, members)] = TrainTrial{Conflict: conflict, MeasuredAt: s.now()}
	s.saveLocked()
}

// TrainTrial returns the measurement for a train's members against tip.
func (s *Store) TrainTrial(repo, tip string, members map[int]string) (TrainTrial, bool) {
	if s == nil || len(members) == 0 {
		return TrainTrial{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.state.TrainTrials[trainTrialKey(repo, tip, members)]
	return t, ok
}

// Record returns what the store keeps for one pull request.
func (s *Store) Record(repo string, number int) (Record, bool) {
	if s == nil {
		return Record{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.state.PRs[recordKey(repo, number)]
	return rec, ok
}

// Merged closes a pull request's record into an Outcome. The pull requests
// that change the same lines — or that a trial merge measured as conflicting
// — as the stored heads relate them under opts, are marked so that their
// next new head counts as a rebase this merge caused. A pull request the
// store never saw is ignored, and one whose merge is already recorded is
// not recorded twice.
func (s *Store) Merged(repo string, number int, mergedAt time.Time, opts Options) {
	if s == nil || number <= 0 {
		return
	}
	key := recordKey(repo, number)

	s.mu.Lock()
	rec, ok := s.state.PRs[key]
	if !ok {
		s.mu.Unlock()
		return
	}
	if s.outcomeRecordedLocked(repo, number) {
		// Listed once more after its merge was recorded: one outcome
		// per pull request.
		delete(s.state.PRs, key)
		s.saveLocked()
		s.mu.Unlock()
		return
	}
	if mergedAt.IsZero() {
		mergedAt = s.now()
	}
	heads := s.currentHeadsLocked(repo)
	s.mu.Unlock()

	// Analyze runs without the store lock: opts.TrialMerge and
	// opts.TrainTrial read the store (BaseTip, PairTrial, TrainTrial), and
	// those take the lock themselves.
	opts.Standing = nil
	pr := Analyze(heads, opts).PRs[number]

	s.mu.Lock()
	defer s.mu.Unlock()
	// The lock was released: another caller may have closed this pull
	// request in the meantime.
	if _, ok := s.state.PRs[key]; !ok || s.outcomeRecordedLocked(repo, number) {
		return
	}
	out := Outcome{Repo: normRepo(repo), Number: number, Heads: rec.Heads, SiblingRebases: rec.SiblingRebases, FirstHeadAt: rec.FirstHeadAt, MergedAt: mergedAt}
	if pr != nil {
		if pr.Train != nil {
			out.TrainID, out.TrainSize = pr.Train.ID, pr.Train.Size
		}
		for _, p := range pr.Overlaps {
			if p.Level != LevelLines && p.Level != LevelConflict {
				continue
			}
			sibling := s.state.PRs[recordKey(repo, p.With)]
			sibling.PendingCauses = append(sibling.PendingCauses, number)
			s.state.PRs[recordKey(repo, p.With)] = sibling
		}
	}
	delete(s.state.PRs, key)
	s.state.Outcomes = append(s.state.Outcomes, out)
	s.pruneLocked()
	s.saveLocked()
}

func (s *Store) outcomeRecordedLocked(repo string, number int) bool {
	for _, o := range s.state.Outcomes {
		if o.Repo == normRepo(repo) && o.Number == number {
			return true
		}
	}
	return false
}

// Outcomes returns the merged pull requests of repo within the retention
// window, oldest first.
func (s *Store) Outcomes(repo string) []Outcome {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Outcome
	for _, o := range s.state.Outcomes {
		if o.Repo == normRepo(repo) {
			out = append(out, o)
		}
	}
	return out
}

// Prune drops the records of pull requests not listed for longer than the
// retention window, and outcomes older than it.
func (s *Store) Prune() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pruneLocked() {
		s.saveLocked()
	}
}

func (s *Store) pruneLocked() (changed bool) {
	cutoff := s.now().Add(-s.retention)
	for k, rec := range s.state.PRs {
		if rec.SeenAt.Before(cutoff) {
			delete(s.state.PRs, k)
			changed = true
		}
	}
	kept := s.state.Outcomes[:0]
	for _, o := range s.state.Outcomes {
		if o.MergedAt.Before(cutoff) {
			changed = true
			continue
		}
		kept = append(kept, o)
	}
	s.state.Outcomes = kept
	// Trial measurements age out with everything else: a pair the mirror
	// has not re-measured within the retention window is a prediction
	// again on the next comparison.
	for k, t := range s.state.Trials {
		if t.MeasuredAt.Before(cutoff) {
			delete(s.state.Trials, k)
			changed = true
		}
	}
	for k, t := range s.state.TrainTrials {
		if t.MeasuredAt.Before(cutoff) {
			delete(s.state.TrainTrials, k)
			changed = true
		}
	}
	return changed
}

func (s *Store) saveLocked() {
	if s.path == "" {
		return
	}
	data, err := json.Marshal(s.state)
	if err != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(s.path), 0o755) != nil {
		return
	}
	tmp := s.path + ".tmp"
	if os.WriteFile(tmp, data, 0o644) != nil {
		return
	}
	_ = os.Rename(tmp, s.path)
}

// Summary aggregates outcomes: how many pull requests merged, their mean
// heads, the rebases sibling merges caused and the mean minutes from first
// head to merge.
type Summary struct {
	Merged         int     `json:"merged"`
	HeadsPerPR     float64 `json:"heads_per_pr"`
	SiblingRebases int     `json:"sibling_rebases"`
	MinutesPerPR   float64 `json:"minutes_first_head_to_merge"`
}

// Summarize splits outcomes into those merged out of a train and the rest.
func Summarize(outcomes []Outcome) (inTrain, solo Summary) {
	add := func(s *Summary, o Outcome) {
		s.Merged++
		s.HeadsPerPR += float64(o.Heads)
		s.SiblingRebases += o.SiblingRebases
		s.MinutesPerPR += o.Minutes()
	}
	for _, o := range outcomes {
		if o.TrainID != "" {
			add(&inTrain, o)
		} else {
			add(&solo, o)
		}
	}
	for _, s := range []*Summary{&inTrain, &solo} {
		if s.Merged > 0 {
			s.HeadsPerPR /= float64(s.Merged)
			s.MinutesPerPR /= float64(s.Merged)
		}
	}
	return inTrain, solo
}
