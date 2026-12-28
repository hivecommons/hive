package automerge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/atomicfile"
)

// How long the merge train of a base is, over time
// (hivecommons/hive#27656). The Activity Monitor's merge train header draws
// it as a sparkline, so a reader sees whether the line is growing or
// draining. The merge engine takes one sample per base on its own lane pass,
// at most one every TrainLengthSampleEvery, and keeps TrainLengthRetention of
// them. The ring is one small JSON file beside the hive's other small time
// series on its volume, so it survives restarts and upgrades.
const (
	// TrainLengthSampleEvery is the least time between two samples of a base.
	TrainLengthSampleEvery = 5 * time.Minute
	// TrainLengthRetention is how far back the ring reaches.
	TrainLengthRetention = 24 * time.Hour
	// trainLengthMaxSamples bounds a base's ring whatever the clock does.
	trainLengthMaxSamples = int(TrainLengthRetention/TrainLengthSampleEvery) + 1
	// trainLengthMaxBases bounds the file: the bases sampled least recently
	// are dropped past it.
	trainLengthMaxBases = 64
	trainLengthFile     = "merge-train-length.json"
	trainLengthFileMode = 0o644
	trainLengthVersion  = 1
)

// TrainLengthSample is the length of one base's merge train at one time.
type TrainLengthSample struct {
	// T is the sample time in Unix seconds, N the pull requests in the line.
	T int64 `json:"t"`
	N int   `json:"n"`
}

type trainLengthFileBody struct {
	V      int                            `json:"v"`
	Series map[string][]TrainLengthSample `json:"series"`
}

// trainLengthHistory is the bounded ring per base. An empty path keeps it in
// memory, for tests.
type trainLengthHistory struct {
	mu     sync.Mutex
	path   string
	loaded bool
	series map[string][]TrainLengthSample
}

// newTrainLengthHistory places the file beside the preparation directory, as
// the merge-train stacks are.
func newTrainLengthHistory(preparationDir string) *trainLengthHistory {
	h := &trainLengthHistory{series: map[string][]TrainLengthSample{}}
	if preparationDir != "" {
		h.path = filepath.Join(filepath.Dir(preparationDir), trainLengthFile)
	}
	return h
}

// trainLengths is shared by every engine that shares the preparation store.
func (s *BasePreparationStore) trainLengths() *trainLengthHistory {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lengths == nil {
		s.lengths = newTrainLengthHistory(s.dir)
	}
	return s.lengths
}

// loadLocked reads the file once. A missing or unreadable file is an empty
// ring: the series is a drawing aid, never a merge input.
func (h *trainLengthHistory) loadLocked() {
	if h.loaded {
		return
	}
	h.loaded = true
	if h.path == "" {
		return
	}
	data, err := os.ReadFile(h.path)
	if err != nil {
		return
	}
	var body trainLengthFileBody
	if json.Unmarshal(data, &body) != nil || body.V != trainLengthVersion || body.Series == nil {
		return
	}
	h.series = body.Series
}

// trimLocked drops the samples of key older than the retention and any past
// the ring's size.
func (h *trainLengthHistory) trimLocked(key string, now time.Time) []TrainLengthSample {
	s := h.series[key]
	oldest := now.Add(-TrainLengthRetention).Unix()
	for len(s) > 0 && s[0].T < oldest {
		s = s[1:]
	}
	if len(s) > trainLengthMaxSamples {
		s = s[len(s)-trainLengthMaxSamples:]
	}
	return s
}

// due reports whether key may be sampled at now.
func (h *trainLengthHistory) due(key string, now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.loadLocked()
	s := h.series[key]
	return len(s) == 0 || now.Unix()-s[len(s)-1].T >= int64(TrainLengthSampleEvery/time.Second) || now.Unix() < s[len(s)-1].T
}

// record appends one sample for key when one is due, and writes the file. It
// reports whether a sample was added; a write error leaves the sample in
// memory.
func (h *trainLengthHistory) record(key string, n int, now time.Time) (bool, error) {
	if n < 0 {
		n = 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.loadLocked()
	s := h.trimLocked(key, now)
	if len(s) > 0 {
		last := s[len(s)-1].T
		if now.Unix() < last {
			// The clock went back: start again rather than keep samples
			// from a future the ring can never reach.
			s = nil
		} else if now.Unix()-last < int64(TrainLengthSampleEvery/time.Second) {
			h.series[key] = s
			return false, nil
		}
	}
	s = append(s, TrainLengthSample{T: now.Unix(), N: n})
	if len(s) > trainLengthMaxSamples {
		s = s[len(s)-trainLengthMaxSamples:]
	}
	h.series[key] = append([]TrainLengthSample(nil), s...)
	h.dropStaleBasesLocked(now)
	return true, h.saveLocked()
}

// dropStaleBasesLocked forgets bases with no sample inside the retention,
// and the least recently sampled ones past trainLengthMaxBases.
func (h *trainLengthHistory) dropStaleBasesLocked(now time.Time) {
	oldest := now.Add(-TrainLengthRetention).Unix()
	for key, s := range h.series {
		if len(s) == 0 || s[len(s)-1].T < oldest {
			delete(h.series, key)
		}
	}
	for len(h.series) > trainLengthMaxBases {
		victim, at := "", int64(0)
		for key, s := range h.series {
			if last := s[len(s)-1].T; victim == "" || last < at || (last == at && key < victim) {
				victim, at = key, last
			}
		}
		delete(h.series, victim)
	}
}

func (h *trainLengthHistory) saveLocked() error {
	if h.path == "" {
		return nil
	}
	data, err := json.Marshal(trainLengthFileBody{V: trainLengthVersion, Series: h.series})
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(h.path, data, trainLengthFileMode)
}

// samples returns a copy of key's samples inside the retention, oldest first.
func (h *trainLengthHistory) samples(key string, now time.Time) []TrainLengthSample {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.loadLocked()
	return append([]TrainLengthSample(nil), h.trimLocked(key, now)...)
}

// recordTrainLength samples the length of owner/repo#base's merge train: the
// front and the pull requests waiting behind it, as the preparation store
// has them. It runs on the lane pass and reads the store only when a sample
// is due.
func (c *Engine) recordTrainLength(owner, repo, base string) {
	if c == nil || !c.requireCurrentBaseFor(owner+"/"+repo) {
		return
	}
	key := preparationKey(owner, repo, base)
	now := c.now()
	h := c.preparationStore().trainLengths()
	if !h.due(key, now) {
		return
	}
	snapshot, err := c.preparationStore().ownerSnapshot(key)
	if err != nil || !snapshot.Present {
		return
	}
	n := len(snapshot.Waiters)
	if snapshot.Owner.Number != 0 {
		n++
	}
	if _, err := h.record(key, n, now); err != nil {
		c.warn("merge train length history could not be saved", "repo", owner+"/"+repo, "base", base, "error", err)
	}
}
