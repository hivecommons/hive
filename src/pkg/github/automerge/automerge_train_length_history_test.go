package automerge

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The ring takes at most one sample per interval, forgets what is older than
// the retention, and never grows past its size (hivecommons/hive#27656).
func TestTrainLengthHistoryBounds(t *testing.T) {
	h := newTrainLengthHistory("")
	start := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	const key = "acme/widget:main"
	if !h.due(key, start) {
		t.Fatal("a base with no sample is not due")
	}
	if added, err := h.record(key, 3, start); !added || err != nil {
		t.Fatalf("first sample: added %v, err %v", added, err)
	}
	if h.due(key, start.Add(TrainLengthSampleEvery-time.Second)) {
		t.Fatal("due again inside the sample interval")
	}
	if added, _ := h.record(key, 9, start.Add(TrainLengthSampleEvery-time.Second)); added {
		t.Fatal("a second sample inside the interval was added")
	}
	// Two days at the sampling pace: the ring holds one retention of them.
	last := start
	for i := 1; i <= 2*trainLengthMaxSamples; i++ {
		last = start.Add(time.Duration(i) * TrainLengthSampleEvery)
		if added, err := h.record(key, i, last); !added || err != nil {
			t.Fatalf("sample %d: added %v, err %v", i, added, err)
		}
	}
	got := h.samples(key, last)
	if len(got) != trainLengthMaxSamples {
		t.Fatalf("ring holds %d samples, want %d", len(got), trainLengthMaxSamples)
	}
	if oldest := last.Add(-TrainLengthRetention).Unix(); got[0].T < oldest || got[len(got)-1].T != last.Unix() || got[len(got)-1].N != 2*trainLengthMaxSamples {
		t.Fatalf("ring spans %d..%d, want the last retention ending at the newest sample", got[0].T, got[len(got)-1].T)
	}
	// Read a day later with nothing new: everything aged out.
	if late := h.samples(key, last.Add(TrainLengthRetention+time.Minute)); len(late) != 0 {
		t.Fatalf("samples a retention later = %d, want none", len(late))
	}
	// A negative length is recorded as an empty line, never below zero.
	h.record("acme/widget:dev", -4, last)
	if s := h.samples("acme/widget:dev", last); len(s) != 1 || s[0].N != 0 {
		t.Fatalf("negative length sample = %+v, want one sample of 0", s)
	}
	// Past the base limit the least recently sampled bases go.
	many := newTrainLengthHistory("")
	for i := 0; i < trainLengthMaxBases+5; i++ {
		many.record(filepath.Join("acme", "r", string(rune('a'+i%26)), time.Duration(i).String()), 1, start.Add(time.Duration(i)*time.Second))
	}
	if len(many.series) != trainLengthMaxBases {
		t.Fatalf("bases kept = %d, want %d", len(many.series), trainLengthMaxBases)
	}
}

// The ring is on the hive's volume beside the preparation directory: a new
// process reads back what the last one sampled, and a damaged file is an
// empty ring, not an error.
func TestTrainLengthHistorySurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	prep := filepath.Join(dir, "base-preparation")
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	const key = "acme/widget:main"
	first := NewBasePreparationStore(prep).trainLengths()
	first.record(key, 4, now.Add(-2*TrainLengthSampleEvery))
	first.record(key, 6, now.Add(-TrainLengthSampleEvery))
	if _, err := os.Stat(filepath.Join(dir, trainLengthFile)); err != nil {
		t.Fatalf("the ring was not written beside the preparation directory: %v", err)
	}
	second := NewBasePreparationStore(prep).trainLengths()
	got := second.samples(key, now)
	if len(got) != 2 || got[0].N != 4 || got[1].N != 6 {
		t.Fatalf("samples after a restart = %+v, want the two the last process took", got)
	}
	if second.due(key, now.Add(-time.Minute)) {
		t.Fatal("a restarted process samples again inside the interval")
	}
	if added, err := second.record(key, 7, now); !added || err != nil {
		t.Fatalf("sample after a restart: added %v, err %v", added, err)
	}
	if err := os.WriteFile(filepath.Join(dir, trainLengthFile), []byte("{not json"), trainLengthFileMode); err != nil {
		t.Fatal(err)
	}
	third := NewBasePreparationStore(prep).trainLengths()
	if got := third.samples(key, now); len(got) != 0 {
		t.Fatalf("samples from a damaged file = %+v, want none", got)
	}
	if added, err := third.record(key, 2, now); !added || err != nil {
		t.Fatalf("sample over a damaged file: added %v, err %v", added, err)
	}
}
