package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github/automerge"
)

// The window is folded into a fixed number of steps whatever the engine
// sampled, the words say now, min, max and the trend, and the payload stays
// small (hivecommons/hive#27656).
func TestMergeTrainHistoryOf(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	if h := mergeTrainHistoryOf(nil, 0, "acme/api", now); h != nil {
		t.Fatalf("history with no sample = %+v, want none", h)
	}
	old := []automerge.TrainLengthSample{{T: now.Add(-mergeTrainHistoryWindow - time.Minute).Unix(), N: 9}}
	if h := mergeTrainHistoryOf(old, 0, "acme/api", now); h != nil {
		t.Fatalf("history with only a sample before the window = %+v, want none", h)
	}
	// A full day at the engine's own pace: 2 for most of it, a peak of 11,
	// 5 an hour ago and 7 now.
	var samples []automerge.TrainLengthSample
	for at := now.Add(-mergeTrainHistoryWindow); !at.After(now); at = at.Add(automerge.TrainLengthSampleEvery) {
		n := 2
		switch age := now.Sub(at); {
		case age == 0:
			n = 7
		case age <= time.Hour:
			n = 5
		case age > 6*time.Hour && age <= 7*time.Hour:
			n = 11
		}
		samples = append(samples, automerge.TrainLengthSample{T: at.Unix(), N: n})
	}
	h := mergeTrainHistoryOf(samples, 12, "acme/api", now)
	if h == nil || len(h.N) != mergeTrainHistoryPoints || h.StepS*mergeTrainHistoryPoints != h.WindowS {
		t.Fatalf("history = %+v, want %d steps covering the window", h, mergeTrainHistoryPoints)
	}
	if h.Now != 7 || h.Min != 2 || h.Max != 11 || h.Trend != mergeTrainTrendRising || h.Merged != 12 {
		t.Fatalf("history = %+v, want now 7, min 2, max 11, rising, 12 merged", h)
	}
	if h.N[len(h.N)-1] != 7 {
		t.Fatalf("last step = %d, want the newest sample 7", h.N[len(h.N)-1])
	}
	if want := "Merge queue length over 24h: now 7, min 2, max 11, rising"; h.Alt != want || !strings.HasPrefix(h.Title, want) || !strings.Contains(h.Title, "12 merged in acme/api") {
		t.Fatalf("alt = %q, title = %q, want %q and the merged count", h.Alt, h.Title, want)
	}
	const mostBytesPerBase = 512
	if body, err := json.Marshal(h); err != nil || len(body) > mostBytesPerBase {
		t.Fatalf("history is %d bytes (err %v), want at most %d a base", len(body), err, mostBytesPerBase)
	}
	// Falling and flat, and a gap where the engine took no sample.
	falling := []automerge.TrainLengthSample{{T: now.Add(-2 * time.Hour).Unix(), N: 9}, {T: now.Unix(), N: 3}}
	if h := mergeTrainHistoryOf(falling, 0, "acme/api", now); h.Trend != mergeTrainTrendFalling || h.N[0] != mergeTrainHistoryNoSample {
		t.Fatalf("history = %+v, want falling with the early steps marked as no sample", h)
	}
	flat := []automerge.TrainLengthSample{{T: now.Add(-2 * time.Hour).Unix(), N: 4}, {T: now.Unix(), N: 4}}
	if h := mergeTrainHistoryOf(flat, 0, "acme/api", now); h.Trend != mergeTrainTrendFlat {
		t.Fatalf("trend = %q, want flat", h.Trend)
	}
}

// A mode gets the history of its own base only, with the merges of its
// repository inside the window.
func TestStageTrackerAttachTrainHistory(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	modes := []StageTrackerMergeTrainMode{{Repo: "acme/api", BaseRef: "v6"}, {Repo: "acme/api", BaseRef: "v5"}}
	queues := []StageTrackerPreparationQueue{{Repo: "acme/api", BaseRef: "v6", history: []automerge.TrainLengthSample{{T: now.Unix(), N: 3}}}}
	merged := []StageTrackerMerged{
		{Repo: "acme/api", Number: 1, MergedAt: now.Add(-time.Hour)},
		{Repo: "ACME/api", Number: 2, MergedAt: now.Add(-2 * time.Hour)},
		{Repo: "acme/api", Number: 3, MergedAt: now.Add(-mergeTrainHistoryWindow - time.Hour)},
		{Repo: "acme/other", Number: 4, MergedAt: now.Add(-time.Hour)},
	}
	stageTrackerAttachTrainHistory(modes, queues, merged, now)
	if modes[0].History == nil || modes[0].History.Now != 3 || modes[0].History.Merged != 2 {
		t.Fatalf("v6 history = %+v, want length 3 and 2 merged in the window", modes[0].History)
	}
	if modes[1].History != nil {
		t.Fatalf("v5 history = %+v, want none: the engine sampled no train there", modes[1].History)
	}
}
