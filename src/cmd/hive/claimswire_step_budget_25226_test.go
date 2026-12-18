package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine"
)

// recordingClaimSink is a FactSink that records the context each Claimed
// submission arrives with; every other fact is unused by the test.
type recordingClaimSink struct {
	stageengine.FactSink
	mu       sync.Mutex
	deadline time.Time
	hasDL    bool
	entered  time.Time
	done     chan struct{}
}

func (s *recordingClaimSink) Claimed(ctx context.Context, _ stageengine.Ref, _ stageengine.ClaimFact) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entered = time.Now()
	s.deadline, s.hasDL = ctx.Deadline()
	close(s.done)
	return nil
}

// The stage write of a claim gets a claimsGitHubTimeout budget of its own,
// not what the claimed-by label write left of a shared one: with one budget
// over both, a slow label write under paced GitHub traffic ran the stage
// write out of time on every attempt (hivecommons/hive#25226).
func TestClaimHooks_StageWriteBudgetIsNotSpentByLabelWrite_25226(t *testing.T) {
	const labelDelay = 300 * time.Millisecond
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/widgets/issues/7", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"number":7,"state":"open","labels":[{"name":"stage/010-actionable"}]}`))
	})
	mux.HandleFunc("/repos/acme/widgets/issues/7/labels", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var add []string
			_ = json.NewDecoder(r.Body).Decode(&add)
			// The claimed-by label write is slow, as behind the pacer. A
			// timer rather than a sleep so the stall ends with the request
			// if the client gives up first.
			select {
			case <-time.After(labelDelay):
			case <-r.Context().Done():
			}
		}
		_, _ = w.Write([]byte(`[]`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	gh := github.NewClientForTest(srv.URL, "acme", []string{"widgets"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	sink := &recordingClaimSink{done: make(chan struct{})}
	gh.SetStageFactSink(sink)
	cfg := &config.Config{}
	cfg.Governor.Claims.Label = boolPtr(true)
	cfg.Governor.Claims.Comment = boolPtr(false)
	hooks := githubClaimHooks(context.Background(), cfg, func() *github.Client { return gh }, nil)
	hooks.OnClaimed(claims.Claim{Repo: "acme/widgets", Issue: 7, Holder: "ann", Kind: claims.KindContributor}, claims.OutcomeClaimed)

	select {
	case <-sink.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the claim's stage fact was never submitted")
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if !sink.hasDL {
		t.Fatal("the stage write ran with no deadline; each GitHub step must be budgeted")
	}
	// A budget shared with the label write would already be labelDelay
	// (plus the label read) short when the stage write starts.
	remaining := sink.deadline.Sub(sink.entered)
	if remaining < claimsGitHubTimeout-labelDelay/2 {
		t.Fatalf("stage write started with %v of budget left, want a full claimsGitHubTimeout (%v) not shared with the %v label write", remaining, claimsGitHubTimeout, labelDelay)
	}
}
