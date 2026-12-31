package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// trainQueueRecorder is what the queue path wrote on pull request #7.
type trainQueueRecorder struct {
	mu      sync.Mutex
	added   []string
	removed []string
}

// trainQueueServer answers the queue path's reads for pull request #7 on
// base "main" wearing prLabels, and records the labels it adds and removes.
func trainQueueServer(t *testing.T, rec *trainQueueRecorder, prLabels ...string) *httptest.Server {
	t.Helper()
	labelObjects := func() []map[string]any {
		out := []map[string]any{}
		for _, l := range prLabels {
			out = append(out, map[string]any{"name": l})
		}
		return out
	}
	const removePrefix = "/repos/acme/widget/issues/7/labels/"
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7":
			json.NewEncoder(w).Encode(map[string]any{"number": 7, "state": "open", "head": map[string]string{"sha": "0123456789abcdef"}, "base": map[string]string{"ref": "main"}, "labels": labelObjects()})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/labels/"):
			json.NewEncoder(w).Encode(map[string]any{"name": strings.TrimPrefix(r.URL.Path, "/repos/acme/widget/labels/")})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widget/issues/7/labels":
			var names []string
			if err := json.NewDecoder(r.Body).Decode(&names); err != nil {
				t.Errorf("decode label request: %v", err)
			}
			rec.added = append(rec.added, names...)
			json.NewEncoder(w).Encode([]map[string]any{})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, removePrefix):
			rec.removed = append(rec.removed, strings.TrimPrefix(r.URL.Path, removePrefix))
			json.NewEncoder(w).Encode([]map[string]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/issues/7/labels":
			json.NewEncoder(w).Encode(labelObjects())
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/issues/7":
			json.NewEncoder(w).Encode(map[string]any{"number": 7, "state": "open", "labels": labelObjects()})
		case r.Method == http.MethodGet && r.URL.Path == "/user":
			json.NewEncoder(w).Encode(map[string]any{"login": "hive-bot", "id": 1})
		case r.Method == http.MethodGet && (strings.HasSuffix(r.URL.Path, "/comments") || strings.HasSuffix(r.URL.Path, "/reviews") || strings.HasSuffix(r.URL.Path, "/events") || strings.HasSuffix(r.URL.Path, "/timeline")):
			json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]any{"id": 1})
		default:
			json.NewEncoder(w).Encode(map[string]any{})
		}
	}))
}

func trainQueueClient(t *testing.T, rec *trainQueueRecorder, prLabels ...string) *Client {
	t.Helper()
	api := trainQueueServer(t, rec, prLabels...)
	t.Cleanup(api.Close)
	c := NewClient("token", "acme", []string{"widget"}, nil, api.URL)
	c.SetAutoMergeLabel(prowLgtmLabel)
	return c
}

// A pull request the merge engine put in line for a merge train (it wears
// the engine's hold label), on a base the engine still lands with trains,
// is not handed to Prow Tide by its approval: the queue label is written
// and `approved`, the second label Tide needs, is not. Tide merged train
// members alone on an owner's approval and voided every train
// (hivecommons/hive#27720).
func TestQueuePRAutoMergeInLineForATrainDoesNotHandThePullRequestToTide(t *testing.T) {
	rec := &trainQueueRecorder{}
	c := trainQueueClient(t, rec, TrainTideHoldLabel)
	c.SetTrainServing("acme/widget", "main", true, "", 2)

	res, err := c.QueuePRAutoMergeWithNoteResult(context.Background(), "acme/widget", 7, "alice", "")
	if err != nil {
		t.Fatalf("queue: %v", err)
	}
	if !res.LandsWithTrain {
		t.Fatal("the result does not say the pull request lands with a merge train")
	}
	if !slices.Contains(rec.added, prowLgtmLabel) || slices.Contains(rec.added, prowApprovedLabel) {
		t.Fatalf("labels added = %v, want the queue label and no %q", rec.added, prowApprovedLabel)
	}
	if len(rec.removed) != 0 {
		t.Fatalf("labels removed = %v, want the hold label left on", rec.removed)
	}
}

// A member of the open train is in line even when the hive may not label it
// (hivecommons/hive#28243).
func TestQueuePRAutoMergeOfAnOpenTrainsMemberDoesNotHandItToTide(t *testing.T) {
	rec := &trainQueueRecorder{}
	c := trainQueueClient(t, rec)
	c.SetTrainServing("acme/widget", "main", true, "", 2)
	c.SetOpenTrain("acme/widget", "main", 50, map[int]string{7: "head"})
	res, err := c.QueuePRAutoMergeWithNoteResult(context.Background(), "acme/widget", 7, "alice", "")
	if err != nil {
		t.Fatalf("queue: %v", err)
	}
	if !res.LandsWithTrain || slices.Contains(rec.added, prowApprovedLabel) {
		t.Fatalf("lands_with_train = %v added = %v, want no %q", res.LandsWithTrain, rec.added, prowApprovedLabel)
	}
}

// Every other pull request keeps the path it had, both labels: one the
// engine did not put in line (not ready, a person's merge, not the hive's
// to label) even on a train-served base, so it is never left with an
// approval nothing acts on.
func TestQueuePRAutoMergeNotInLineKeepsTheOrdinaryPath(t *testing.T) {
	for name, serve := range map[string]func(*Client){
		"a train-served base, but the engine did not put it in line": func(c *Client) { c.SetTrainServing("acme/widget", "main", true, "", 2) },
		"the engine never reported":                                  func(*Client) {},
		"the engine does not serve the base": func(c *Client) {
			c.SetTrainServing("acme/widget", "main", false, "not in auto_merge.train_pull_request", 2)
		},
	} {
		t.Run(name, func(t *testing.T) {
			rec := &trainQueueRecorder{}
			c := trainQueueClient(t, rec)
			serve(c)
			res, err := c.QueuePRAutoMergeWithNoteResult(context.Background(), "acme/widget", 7, "alice", "")
			if err != nil {
				t.Fatalf("queue: %v", err)
			}
			if res.LandsWithTrain || slices.Contains(rec.added, TrainTideHoldLabel) {
				t.Fatalf("lands_with_train = %v added = %v, want the ordinary path and no hold label written by the approval", res.LandsWithTrain, rec.added)
			}
			if !slices.Contains(rec.added, prowLgtmLabel) || !slices.Contains(rec.added, prowApprovedLabel) {
				t.Fatalf("labels added = %v, want both of Tide's labels", rec.added)
			}
		})
	}
}

// A hold label left on a pull request whose base is no longer landed by
// trains (the setting went off, the lanes stopped, the hive restarted and
// has not passed yet) comes off on approval, and the approval labels for
// Tide: an approval always frees the pull request for the merger that will
// land it.
func TestQueuePRAutoMergeTakesAStaleHoldLabelOffAndLabelsForTide(t *testing.T) {
	for name, serve := range map[string]func(*Client){
		"no report since the restart": func(*Client) {},
		"the engine stopped serving":  func(c *Client) { c.SetTrainServing("acme/widget", "main", false, "cooling down", 2) },
		"the lanes stopped: the last report is old": func(c *Client) {
			c.SetTrainServing("acme/widget", "main", true, "", 2)
			at := time.Now().Add(TrainServingTTL + time.Minute)
			trainServingNow = func() time.Time { return at }
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Cleanup(func() { trainServingNow = time.Now })
			rec := &trainQueueRecorder{}
			c := trainQueueClient(t, rec, TrainTideHoldLabel)
			serve(c)
			res, err := c.QueuePRAutoMergeWithNoteResult(context.Background(), "acme/widget", 7, "alice", "")
			if err != nil {
				t.Fatalf("queue: %v", err)
			}
			if res.LandsWithTrain {
				t.Fatal("the result says it lands with a merge train on a base no train lands")
			}
			if !slices.Contains(rec.removed, TrainTideHoldLabel) {
				t.Fatalf("labels removed = %v, want the hold label taken off", rec.removed)
			}
			if !slices.Contains(rec.added, prowLgtmLabel) || !slices.Contains(rec.added, prowApprovedLabel) {
				t.Fatalf("labels added = %v, want both of Tide's labels", rec.added)
			}
		})
	}
}

// The engine's word on a base is believed only while it is recent.
func TestTrainLandsBase(t *testing.T) {
	t.Cleanup(func() { trainServingNow = time.Now })
	c := NewClient("token", "acme", []string{"widget"}, nil, "")
	if c.TrainLandsBase("acme/widget", "main") {
		t.Fatal("a base the engine never reported on is landed by trains")
	}
	c.SetTrainServing("acme/widget", "main", true, "", 2)
	if !c.TrainLandsBase("acme/widget", "main") || c.TrainLandsBase("acme/widget", "dev") || c.TrainLandsBase("acme/widget", "") {
		t.Fatal("want main landed by trains, and neither dev nor an unnamed base")
	}
	c.SetOpenTrain("acme/widget", "main", 90, map[int]string{7: "h7"})
	reported := time.Now()
	trainServingNow = func() time.Time { return reported.Add(TrainServingTTL + time.Minute) }
	live := c.TrainLive("acme/widget", "main")
	if !live.Stale || live.Served || live.NotServedWhy == "" || live.Train != 90 {
		t.Fatalf("live after the report aged = %+v, want stale, not served with a reason, the open train still named", live)
	}
	if c.TrainLandsBase("acme/widget", "main") {
		t.Fatal("a base whose lanes stopped is still landed by trains, with a train left open")
	}
	trainServingNow = time.Now
	c.SetTrainServing("acme/widget", "main", false, "cooling down", 2)
	if !c.TrainLandsBase("acme/widget", "main") {
		t.Fatal("a base with an open train and a recent report is not landed by trains")
	}
	c.SetOpenTrain("acme/widget", "main", 0, nil)
	if c.TrainLandsBase("acme/widget", "main") {
		t.Fatal("a base the engine does not serve, with no train open, is landed by trains")
	}
}

// An approval asks the merge engine first: once the pull request stands in line
// it wears the hold label, and both labels record the approval without handing
// it to Tide (hivecommons/hive#28920).
func TestQueuePRAutoMergeAsksForAPlaceInTheTrainLineFirst(t *testing.T) {
	rec := &trainQueueRecorder{}
	c := trainQueueClient(t, rec)
	c.SetTrainServing("acme/widget", "main", true, "", 2)
	labelledBefore := -1
	c.SetTrainAdmission(func(_ context.Context, repo string, number int) bool {
		labelledBefore = len(rec.added)
		return repo == "acme/widget" && number == 7
	})
	res, err := c.QueuePRAutoMergeWithNoteResult(context.Background(), "acme/widget", 7, "alice", "")
	if err != nil {
		t.Fatalf("queue: %v", err)
	}
	if !res.LandsWithTrain || labelledBefore != 0 {
		t.Fatalf("lands_with_train = %v, labels written before the engine was asked = %d, want it in line first", res.LandsWithTrain, labelledBefore)
	}
	if !slices.Contains(rec.added, prowLgtmLabel) || !slices.Contains(rec.added, prowApprovedLabel) {
		t.Fatalf("labels added = %v, want the approval recorded", rec.added)
	}
}
