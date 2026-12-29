package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/cruxtest"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/review/autoscale"
	"github.com/hivecommons/hive/pkg/rotation"
)

// hivecommons/hive#26668: Claude's weekly limit for one model (Fable) must not
// make the whole provider look used up. The readings come from the real
// ClaudeProber, given a reply with 29% of the plan and 0% of Fable left.
const (
	fableUsedUp   = `{"limits":[{"kind":"weekly_all","percent":71},{"kind":"weekly_scoped","percent":100,"scope":{"model":{"id":null,"display_name":"Fable"}}}]}`
	planUsedUp    = `{"limits":[{"kind":"weekly_all","percent":95},{"kind":"weekly_scoped","percent":10,"scope":{"model":{"id":null,"display_name":"Fable"}}}]}`
	unnamedUsedUp = `{"limits":[{"kind":"weekly_all","percent":71},{"kind":"weekly_scoped","percent":100,"scope":null}]}`
)

func claudeReading(t *testing.T, reply string) rotation.Headroom {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, reply) }))
	t.Cleanup(srv.Close)
	creds := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(creds, []byte(`{"claudeAiOauth":{"accessToken":"test-token"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h := rotation.ClaudeProber{ThresholdPct: 85, BaseURL: srv.URL, CredentialsPath: creds}.Probe(context.Background())
	if h.ProbeErr != nil {
		t.Fatalf("probe: %v", h.ProbeErr)
	}
	h.CapturedAt = time.Now()
	return h
}

func TestRotationCheckHonoursOneModelLimit(t *testing.T) {
	codexFree := rotation.Headroom{Provider: "openai", Available: true, PctRemaining: 90}
	codexSpent := rotation.Headroom{Provider: "openai", Available: false}
	muse := []config.RotationFallbackTarget{{Backend: "muse", Model: "muse-spark"}}
	for _, tc := range []struct {
		name         string
		model        string
		reply        string
		codex        rotation.Headroom
		start        string // "", "stranded", "codex" or "ladder"
		ladder       []config.RotationFallbackTarget
		want         string // the backend override afterwards
		wantStranded bool
	}{
		{name: "Opus stays on Claude", model: "claude-opus-4-6", reply: fableUsedUp, codex: codexFree},
		{name: "Sonnet is not stranded", model: "claude-sonnet-4-6", reply: fableUsedUp, codex: codexSpent},
		{name: "a stranded Opus agent resumes", model: "opus", reply: fableUsedUp, codex: codexSpent, start: "stranded"},
		{name: "Opus moves back to Claude", model: "claude-opus-4-6", reply: fableUsedUp, codex: codexSpent, start: "codex", want: "claude"},
		{name: "no model set stays on Claude", reply: fableUsedUp, codex: codexFree},
		{name: "Fable moves away", model: "claude-fable-5", reply: fableUsedUp, codex: codexFree, want: "codex"},
		{name: "Fable is stranded", model: "fable", reply: fableUsedUp, codex: codexSpent, wantStranded: true},
		{name: "a stranded Fable agent waits", model: "claude-fable-5", reply: fableUsedUp, codex: codexSpent, start: "stranded", wantStranded: true},
		{name: "Fable does not move back to Claude", model: "claude-fable-5", reply: fableUsedUp, codex: codexSpent, start: "codex", want: "codex", wantStranded: true},
		{name: "Fable skips a Fable rung", model: "claude-fable-5", reply: fableUsedUp, codex: codexSpent, start: "codex", ladder: []config.RotationFallbackTarget{{Backend: "claude", Model: "claude-fable-5"}, muse[0]}, want: "muse"},
		{name: "Fable stays on the ladder", model: "claude-fable-5", reply: fableUsedUp, codex: codexSpent, start: "ladder", ladder: muse, want: "muse"},
		{name: "a used-up plan still moves Opus", model: "claude-opus-4-6", reply: planUsedUp, codex: codexFree, want: "codex"},
		{name: "a scoped limit without a name still counts", model: "claude-opus-4-6", reply: unnamedUsedUp, codex: codexFree, want: "codex"},
	} {
		cfg := rotationTestConfig()
		cfg.Governor.Rotation.FallbackLadder = tc.ladder
		cfg.Governor.Rotation.FallbackHoldS = 1
		rotMgr := rotation.NewManager(cfg.Governor.Rotation)
		rotMgr.SetHeadroom(claudeReading(t, tc.reply))
		rotMgr.SetHeadroom(tc.codex)
		rec := cruxtest.NewRecorder()
		proc := rec.Add("quality", "quality", crux.StateIdle)
		proc.Config.Model = tc.model
		switch tc.start {
		case "stranded":
			proc.Paused, proc.PausedTrigger = true, rotationTrigger
		case "codex":
			proc.BackendOverride = "codex"
		case "ladder":
			proc.BackendOverride, proc.ModelOverride = "muse", "muse-spark"
			rotMgr.RecordFallback("quality", 0, "claude", "", "")
			time.Sleep(1100 * time.Millisecond) // past the one-second hold
		}

		runRotationCheck(context.Background(), cfg, rotMgr, governor.New(config.GovernorConfig{}, cfg.Agents, rotationTestLogger()), rec, rotationTestLogger())

		got := rec.AllStatuses()["quality"]
		if got.BackendOverride != tc.want || got.Paused != tc.wantStranded {
			t.Errorf("%s: backend override %q, stranded %v; want %q, %v", tc.name, got.BackendOverride, got.Paused, tc.want, tc.wantStranded)
		}
	}
}

func TestScannerLaneHonoursOneModelLimit(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	items := make([]github.Issue, 0, 6)
	for n := 1; n <= 6; n++ {
		items = append(items, github.Issue{Repo: "o/r", Number: n})
	}
	actionable := &github.ActionableResult{Issues: github.IssueResult{Items: items}}
	for _, tc := range []struct {
		model, reply string
		want         int // scanners after two busy cycles
	}{
		{"claude-sonnet-4-6", fableUsedUp, 2},
		{"", fableUsedUp, 2},
		{"claude-fable-5", fableUsedUp, 1},
		{"claude-sonnet-4-6", planUsedUp, 1},
	} {
		cfg := &config.Config{}
		cfg.Agents = map[string]config.AgentConfig{"scanner": {Role: "scanner", Enabled: true, Backend: "claude", Model: tc.model}}
		cfg.Scanner.Autoscale = scannerTestBand(3)
		rt := &scannerAutoscaleRuntime{lane: autoscale.Lane{Name: "scanner"}}
		rt.SetHeadroomReporter(fixedHeadroomReporter{rotation.HeadroomResponse{Providers: []rotation.Headroom{claudeReading(t, tc.reply)}}})
		for i := 0; i < 2; i++ {
			rt.RunScanner(context.Background(), cfg, actionable, nil, nil, slog.New(slog.DiscardHandler), now.Add(time.Duration(i)*time.Minute))
		}
		if cfg.ScannerAutoscaleActive != tc.want {
			t.Errorf("model %q: %d scanners, want %d (last decision: %v)", tc.model, cfg.ScannerAutoscaleActive, tc.want, rt.Status().LastDecision)
		}
	}
}

func TestReviewDispatchHonoursOneModelLimit(t *testing.T) {
	for _, tc := range []struct {
		model, reply string
		want         int // reviews of a PR whose CI is still running
	}{
		{"claude-opus-4-6", fableUsedUp, 1},
		{"claude-fable-5", fableUsedUp, 0},
		{"claude-opus-4-6", planUsedUp, 0},
	} {
		t.Run(tc.model+" "+strconv.Itoa(tc.want), func(t *testing.T) {
			redirectReviewPaths(t)
			t.Cleanup(func() { reviewerAutoscaler.SetHeadroomReporter(nil) })
			reviewerAutoscaler.SetHeadroomReporter(fixedHeadroomReporter{rotation.HeadroomResponse{Providers: []rotation.Headroom{claudeReading(t, tc.reply)}}})
			cfg := reviewSwarmConfig()
			cfg.Review.SpareCIPending = config.SpareCIPendingAlways
			cfg.Agents["reviewer"] = config.AgentConfig{Enabled: true, Role: "review specialist", Backend: "claude", Model: tc.model}
			actionable := actionableWithPR("hive-bot")
			actionable.PRs.Items[0].CIStatus = "pending"
			actionable.PRs.Items[0].CIChecksRunning = true

			plan := planReviewDispatchWith(context.Background(), cfg, actionable, nil, nil, &fakeChangedFilesLister{}, nil, restoreTestLogger())

			if len(plan.ReviewKicks) != tc.want {
				t.Errorf("reviewer model %q: %d reviews of a PR whose CI is running, want %d", tc.model, len(plan.ReviewKicks), tc.want)
			}
		})
	}
}
