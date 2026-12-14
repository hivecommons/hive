package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#23245: a contributor's no_work_needed claim citing a merged
// PR must not put the issue into verified_done / Yours to close while it waits
// on the next green run or when a later run of the issue's check still fails.

type checkRunSettleGH struct {
	mu           sync.Mutex
	number       int
	body         string
	labels       []string
	events       []map[string]any
	comments     []string
	removed      []string
	closed       bool
	runByID      map[int64]map[string]any
	workflowRuns []map[string]any
}

func (g *checkRunSettleGH) start(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		issuePrefix := "/repos/o/r/issues/" + strconv.Itoa(g.number)
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/o/r/actions/runs/"):
			raw := strings.TrimPrefix(r.URL.Path, "/repos/o/r/actions/runs/")
			id, _ := strconv.ParseInt(raw, 10, 64)
			if payload, ok := g.runByID[id]; ok {
				_ = json.NewEncoder(w).Encode(payload)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Not Found"})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/o/r/actions/workflows/") && strings.HasSuffix(r.URL.Path, "/runs"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count":   len(g.workflowRuns),
				"workflow_runs": g.workflowRuns,
			})
		case r.Method == http.MethodGet && r.URL.Path == issuePrefix:
			wireLabels := make([]map[string]any, 0, len(g.labels))
			for _, l := range g.labels {
				wireLabels = append(wireLabels, map[string]any{"name": l})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": g.number,
				"state":  "open",
				"title":  "Utah install set: (the set together) does not resolve",
				"body":   g.body,
				"labels": wireLabels,
				"user":   map[string]any{"login": "github-actions[bot]", "type": "Bot"},
			})
		case r.Method == http.MethodGet && r.URL.Path == issuePrefix+"/events":
			evs := g.events
			if evs == nil {
				evs = []map[string]any{}
			}
			_ = json.NewEncoder(w).Encode(evs)
		case r.Method == http.MethodGet && r.URL.Path == issuePrefix+"/labels":
			wireLabels := make([]map[string]any, 0, len(g.labels))
			for _, l := range g.labels {
				wireLabels = append(wireLabels, map[string]any{"name": l})
			}
			_ = json.NewEncoder(w).Encode(wireLabels)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, issuePrefix+"/labels/"):
			name := strings.TrimPrefix(r.URL.Path, issuePrefix+"/labels/")
			for i, l := range g.labels {
				if strings.EqualFold(l, name) {
					g.labels = append(g.labels[:i], g.labels[i+1:]...)
					g.removed = append(g.removed, name)
					_ = json.NewEncoder(w).Encode([]any{})
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Not Found"})
		case r.Method == http.MethodGet && r.URL.Path == issuePrefix+"/comments":
			out := make([]map[string]any, 0, len(g.comments))
			for i, body := range g.comments {
				out = append(out, map[string]any{"id": i + 1, "body": body})
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodPost && r.URL.Path == issuePrefix+"/comments":
			var payload struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			g.comments = append(g.comments, payload.Body)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": len(g.comments), "body": payload.Body})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/o/r/labels/"):
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Not Found"})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/labels":
			var payload struct {
				Name string `json:"name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"name": payload.Name})
		case r.Method == http.MethodPost && r.URL.Path == issuePrefix+"/labels":
			var payload []string
			_ = json.NewDecoder(r.Body).Decode(&payload)
			g.labels = append(g.labels, payload...)
			_ = json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodPatch && r.URL.Path == issuePrefix:
			var payload struct {
				State string `json:"state"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			if payload.State == "closed" {
				g.closed = true
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"number": g.number, "state": payload.State})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func testActionsRun(id, workflowID int64, status, conclusion string, startedAt time.Time) map[string]any {
	return map[string]any{
		"id":             id,
		"name":           "Install set check",
		"workflow_id":    workflowID,
		"head_branch":    "main",
		"status":         status,
		"conclusion":     conclusion,
		"html_url":       "https://github.com/o/r/actions/runs/" + strconv.FormatInt(id, 10),
		"created_at":     startedAt.UTC().Format(time.RFC3339),
		"run_started_at": startedAt.UTC().Format(time.RFC3339),
		"updated_at":     startedAt.Add(10 * time.Minute).UTC().Format(time.RFC3339),
	}
}

func TestNoWorkNeededMergedPRWithLaterFailingCheckNotInToCloseBand(t *testing.T) {
	mergedAt := time.Now().Add(-3 * time.Hour).UTC().Truncate(time.Second)
	dispatchedAt := mergedAt.Add(time.Hour)
	issueBody := "Utah installs does not resolve.\n\nLast seen: https://github.com/o/r/actions/runs/48706389204\n\nThis issue closes itself on the first run in which it resolves."

	ghSrv := &checkRunSettleGH{
		number: 1466,
		body:   issueBody,
		labels: []string{ghpkg.AlreadyDoneLabel},
		events: []map[string]any{{
			"event":      "labeled",
			"created_at": dispatchedAt.Add(time.Minute).UTC().Format(time.RFC3339),
			"actor":      map[string]any{"login": "hive-bot"},
			"label":      map[string]any{"name": ghpkg.AlreadyDoneLabel},
		}},
		runByID: map[int64]map[string]any{
			48706389204: testActionsRun(48706389204, 77, "completed", "failure", mergedAt.Add(-6*time.Hour)),
		},
		workflowRuns: []map[string]any{
			testActionsRun(48804119427, 77, "completed", "failure", mergedAt.Add(2*time.Hour)),
			testActionsRun(48706389204, 77, "completed", "failure", mergedAt.Add(-6*time.Hour)),
		},
	}
	hub, s := covK2Hub(t)
	srv := ghSrv.start(t)
	s.deps.GHClient = ghpkg.NewClientForTest(srv.URL, "o", []string{"r"}, hub.logger)
	s.deps.GHClient.SetHiveIdentity(ghpkg.HiveIdentity{AppLogin: "hive-bot"})
	if s.deps.Config == nil {
		s.deps.Config = &config.Config{}
	}
	fx := &settleFixture{}
	s.deps.RecordIssueClaim = fx.record
	hub.settleVerifier = fx.verifier(map[string]ghpkg.SettleVerification{
		"o/r#1464": {Settled: true, Claim: ghpkg.IssueClaim{
			Repo: "o/r", Issue: 1466, PRNumber: 1464, PRRepo: "o/r",
			PRURL: "https://github.com/o/r/pull/1464", MergedPR: true, MergedAt: mergedAt,
			Source: ghpkg.ClaimSourceVerdict,
		}},
	}, nil)

	// Record the contributor's no_work_needed completion and run settlement.
	reason := "already fixed by merged PR #1464"
	hub.markTaskCompletedVerdict("o/r", 1466, "", completionVerdictNoWorkNeeded, "j1mc", reason)
	got := hub.settleIssueFromVerdictWithEvidence("o/r", 1466, reason, verdictReasonKindAlreadyDone, &VerdictEvidence{PR: 1464}, dispatchedAt, "j1mc")
	if got != verdictDispositionAlreadyDoneCheckFailed {
		t.Fatalf("disposition = %q, want %q", got, verdictDispositionAlreadyDoneCheckFailed)
	}
	if len(fx.recorded) != 0 {
		t.Fatalf("merged claim must not be recorded while check still fails: %+v", fx.recorded)
	}
	ghSrv.mu.Lock()
	labelsAfter := append([]string(nil), ghSrv.labels...)
	removed := append([]string(nil), ghSrv.removed...)
	comments := append([]string(nil), ghSrv.comments...)
	closed := ghSrv.closed
	ghSrv.mu.Unlock()

	if closed {
		t.Fatal("issue must not be closed while a later run of its check still fails")
	}
	if len(removed) != 1 || removed[0] != ghpkg.AlreadyDoneLabel {
		t.Fatalf("removed labels = %v, want [%s]", removed, ghpkg.AlreadyDoneLabel)
	}
	if len(comments) != 1 || !strings.Contains(comments[0], "https://github.com/o/r/actions/runs/48804119427") {
		t.Fatalf("comments = %v, want explanation citing failing run 48804119427", comments)
	}
	if _, stillSuppressed := hub.noWorkVerdictRecordKey("o/r#1466"); stillSuppressed {
		t.Fatal("noWorkVerdicts entry must be cleared when a later check run still fails")
	}

	// Verify ownership and Overview card do not land in verified_done / to-close.
	own := decideIssueOwnership(issueOwnershipInput{
		repo:       "o/r",
		number:     1466,
		labels:     labelsAfter,
		actionable: true,
		band:       "ready",
		createdAt:  mergedAt.Add(-2 * time.Hour),
		updatedAt:  time.Now(),
	}, ownershipEnv{now: time.Now()})
	if own.ReasonCode == OwnershipReasonVerifiedDone {
		t.Fatalf("ownership = %+v, must not be %s", own, OwnershipReasonVerifiedDone)
	}

	s.statusMu.Lock()
	s.status = &StatusPayload{Repos: []FrontendRepo{{
		Name: "r",
		Full: "o/r",
		ActionableIssues: []any{map[string]any{
			"number":     float64(1466),
			"title":      "Utah install set: (the set together) does not resolve",
			"url":        "https://github.com/o/r/issues/1466",
			"author":     "github-actions[bot]",
			"labels":     labelsAfter,
			"updated_at": mergedAt.Add(-time.Hour).UTC().Format(time.RFC3339),
		}},
	}}}
	s.statusMu.Unlock()
	snap := hub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldAll)
	var stash *cardStash
	if item, withheld := findWithheld(snap.withheld, "o/r#1466"); withheld {
		if item.Reason == withheldReasonNoWorkNeeded || item.Reason == contributorAdmissionReasonMergedClaimStale {
			t.Fatalf("withheld reason = %q, must not be no_work_needed or merged_claim_stale", item.Reason)
		}
		stash = cardTestStash(1466, item)
	}
	band := decideIssueCard(cardIssueRow{
		repoFull:  cardTestRepo,
		issue:     cardIssue(1466, labelsAfter...),
		ownership: &own,
	}, cardTestInputs(stash))
	if band.Key == cardBandToClose {
		t.Fatalf("card band = %+v, issue with later failing check must not land in %q", band, cardBandToClose)
	}
}

func TestNoWorkNeededClosesOnNextGreenRunWaitsUntilObservedGreen(t *testing.T) {
	mergedAt := time.Now().Add(-3 * time.Hour).UTC().Truncate(time.Second)
	dispatchedAt := mergedAt.Add(time.Hour)
	issueBody := "Utah installs does not resolve.\n\nLast seen: https://github.com/o/r/actions/runs/48706389204\n\nThis issue closes itself on the first run in which it resolves."
	reason := "already fixed by merged PR #1464; this issue will close on its own after the next build"

	newHub := func(t *testing.T, ghSrv *checkRunSettleGH) (*ContributeWSHub, *Server, *settleFixture) {
		t.Helper()
		hub, s := covK2Hub(t)
		srv := ghSrv.start(t)
		s.deps.GHClient = ghpkg.NewClientForTest(srv.URL, "o", []string{"r"}, hub.logger)
		s.deps.GHClient.SetHiveIdentity(ghpkg.HiveIdentity{AppLogin: "hive-bot"})
		if s.deps.Config == nil {
			s.deps.Config = &config.Config{}
		}
		fx := &settleFixture{}
		s.deps.RecordIssueClaim = fx.record
		hub.settleVerifier = fx.verifier(map[string]ghpkg.SettleVerification{
			"o/r#1464": {Settled: true, Claim: ghpkg.IssueClaim{
				Repo: "o/r", Issue: 1466, PRNumber: 1464, PRRepo: "o/r",
				PRURL: "https://github.com/o/r/pull/1464", MergedPR: true, MergedAt: mergedAt,
				Source: ghpkg.ClaimSourceVerdict,
			}},
		}, nil)
		return hub, s, fx
	}

	t.Run("pending next run strips relay already-done and waits in waiting-on-item, not to-close", func(t *testing.T) {
		ghSrv := &checkRunSettleGH{
			number: 1466,
			body:   issueBody,
			labels: []string{ghpkg.AlreadyDoneLabel},
			events: []map[string]any{{
				"event":      "labeled",
				"created_at": dispatchedAt.Add(time.Minute).UTC().Format(time.RFC3339),
				"actor":      map[string]any{"login": "hive-bot"},
				"label":      map[string]any{"name": ghpkg.AlreadyDoneLabel},
			}},
			runByID: map[int64]map[string]any{
				48706389204: testActionsRun(48706389204, 77, "completed", "failure", mergedAt.Add(-6*time.Hour)),
			},
			workflowRuns: []map[string]any{
				testActionsRun(48706389204, 77, "completed", "failure", mergedAt.Add(-6*time.Hour)),
			},
		}
		hub, s, fx := newHub(t, ghSrv)
		hub.markTaskCompletedVerdict("o/r", 1466, "", completionVerdictNoWorkNeeded, "j1mc", reason)
		sweepCompletion(t, hub, "o/r", 1466)

		got := hub.settleIssueFromVerdictWithEvidence("o/r", 1466, reason, verdictReasonKindAlreadyDone, &VerdictEvidence{PR: 1464}, dispatchedAt, "j1mc")
		if got != verdictDispositionAlreadyDoneAwaitingRun {
			t.Fatalf("disposition = %q, want %q", got, verdictDispositionAlreadyDoneAwaitingRun)
		}
		if len(fx.recorded) != 0 {
			t.Fatalf("must not record settled claim before green run is observed: %+v", fx.recorded)
		}
		ghSrv.mu.Lock()
		labelsAfter := append([]string(nil), ghSrv.labels...)
		removed := append([]string(nil), ghSrv.removed...)
		closed := ghSrv.closed
		ghSrv.mu.Unlock()
		if closed {
			t.Fatal("must not close before green run is observed")
		}
		if len(removed) != 1 || removed[0] != ghpkg.AlreadyDoneLabel {
			t.Fatalf("relay-applied already-done label must be removed; removed=%v", removed)
		}

		s.statusMu.Lock()
		s.status = &StatusPayload{Repos: []FrontendRepo{{
			Name: "r",
			Full: "o/r",
			ActionableIssues: []any{map[string]any{
				"number":     float64(1466),
				"title":      "Utah install set",
				"url":        "https://github.com/o/r/issues/1466",
				"author":     "github-actions[bot]",
				"labels":     labelsAfter,
				"updated_at": mergedAt.Add(-time.Hour).UTC().Format(time.RFC3339),
			}},
		}}}
		s.statusMu.Unlock()

		snap := hub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldAll)
		item, ok := findWithheld(snap.withheld, "o/r#1466")
		if !ok || item.Reason != contributorAdmissionReasonClosesOnNextRun {
			t.Fatalf("withheld = (%v, %+v), want reason %q", ok, item, contributorAdmissionReasonClosesOnNextRun)
		}
		band := decideIssueCard(cardIssueRow{
			repoFull: cardTestRepo,
			issue:    cardIssue(1466, labelsAfter...),
		}, cardTestInputs(cardTestStash(1466, item)))
		if band.Key != cardBandWaitingOnItem || band.Group != cardGroupWaiting {
			t.Fatalf("card band = %+v, want %q in group %q (never %q)", band, cardBandWaitingOnItem, cardGroupWaiting, cardBandToClose)
		}

		// When a later run subsequently fails, the sweep drops the wait so the
		// issue returns to live work instead of staying withheld.
		ghSrv.mu.Lock()
		ghSrv.workflowRuns = append([]map[string]any{
			testActionsRun(48804119427, 77, "completed", "failure", mergedAt.Add(2*time.Hour)),
		}, ghSrv.workflowRuns...)
		ghSrv.mu.Unlock()

		if n := hub.sweepAwaitingNextRunVerdicts(context.Background(), time.Now()); n != 1 {
			t.Fatalf("sweepAwaitingNextRunVerdicts = %d, want 1", n)
		}
		if _, still := hub.noWorkVerdictRecordKey("o/r#1466"); still {
			t.Fatal("awaiting-next-run hold must be cleared once a later run fails")
		}
	})

	t.Run("observed green run after merge allows verified settlement", func(t *testing.T) {
		ghSrv := &checkRunSettleGH{
			number: 1466,
			body:   issueBody,
			runByID: map[int64]map[string]any{
				48706389204: testActionsRun(48706389204, 77, "completed", "failure", mergedAt.Add(-6*time.Hour)),
			},
			workflowRuns: []map[string]any{
				testActionsRun(48804119499, 77, "completed", "success", mergedAt.Add(2*time.Hour)),
				testActionsRun(48706389204, 77, "completed", "failure", mergedAt.Add(-6*time.Hour)),
			},
		}
		hub, _, fx := newHub(t, ghSrv)
		hub.issuePRClaimMarker = nil
		hub.alreadyDoneMarker = nil

		got := hub.settleIssueFromVerdictWithEvidence("o/r", 1466, reason, verdictReasonKindAlreadyDone, &VerdictEvidence{PR: 1464}, dispatchedAt, "j1mc")
		if got != verdictDispositionAlreadyDoneClosed {
			t.Fatalf("disposition = %q, want %q once a green run was observed", got, verdictDispositionAlreadyDoneClosed)
		}
		if len(fx.recorded) != 1 || fx.recorded[0].PRNumber != 1464 {
			t.Fatalf("recorded claims = %+v, want PR #1464", fx.recorded)
		}
	})
}
