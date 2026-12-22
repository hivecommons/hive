package dashboard

import (
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

type githubWriteHealthBody struct {
	Status string               `json:"status"`
	Pacing *github.PacingHealth `json:"github_pacing"`
	Ledger *struct {
		Entries    int   `json:"entries"`
		Waiters    int   `json:"waiters"`
		LastCallMs int64 `json:"last_call_ms"`
		Slow       bool  `json:"slow"`
	} `json:"mutation_ledger"`
}

func readGitHubWriteHealth(t *testing.T, s *Server) githubWriteHealthBody {
	t.Helper()
	rec := httptest.NewRecorder()
	s.handleHealth(rec, httptest.NewRequest("GET", "/api/health", nil))
	var body githubWriteHealthBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decoding %s: %v", rec.Body.String(), err)
	}
	return body
}

// /api/health says whether the request pacer or the mutation claim ledger is
// what GitHub writes are waiting on (hivecommons/hive#26208): the pacer block
// is always there, the ledger block once the boundary is wired.
func TestHealthReportsGitHubPacingAndMutationLedger(t *testing.T) {
	s := NewServer(0, slog.Default())
	s.statusMu.Lock()
	s.ready = true
	s.statusMu.Unlock()

	body := readGitHubWriteHealth(t, s)
	if body.Status != "ok" || body.Pacing == nil || body.Pacing.Mode != github.PacingModeNormal || body.Pacing.QueueETAMs != 0 {
		t.Fatalf("health with an idle pacer = %+v pacing %+v", body, body.Pacing)
	}
	if body.Ledger != nil {
		t.Fatalf("no ledger is wired, yet health reports %+v", body.Ledger)
	}

	// A func that has nothing to report omits the block as well.
	s.SetMutationLedgerStats(func() any { return nil })
	if body = readGitHubWriteHealth(t, s); body.Ledger != nil {
		t.Fatalf("a nil ledger report must be omitted, got %+v", body.Ledger)
	}

	s.SetMutationLedgerStats(func() any {
		return map[string]any{"entries": 4096, "waiters": 95, "last_call_ms": 7200, "slow": true}
	})
	t.Cleanup(github.EngageRateLimitCautionForTest(4*time.Second, time.Millisecond))
	body = readGitHubWriteHealth(t, s)
	if body.Ledger == nil || body.Ledger.Entries != 4096 || body.Ledger.Waiters != 95 || body.Ledger.LastCallMs != 7200 || !body.Ledger.Slow {
		t.Fatalf("ledger block = %+v", body.Ledger)
	}
	if body.Pacing == nil || body.Pacing.Mode != github.PacingModeCautious || body.Pacing.QueueETAMs < 3000 || body.Pacing.GapMs != 1 || body.Pacing.CautionUntil.IsZero() {
		t.Fatalf("pacing block in a caution window = %+v", body.Pacing)
	}

	var nilServer *Server
	nilServer.SetMutationLedgerStats(func() any { return 1 })
	nilBody := map[string]any{}
	nilServer.addGitHubWriteHealth(nilBody)
	if _, ok := nilBody[healthKeyMutationLedger]; ok {
		t.Fatal("a nil server must not report a ledger")
	}
	if _, ok := nilBody[healthKeyGitHubPacing]; !ok {
		t.Fatal("the pacer block does not depend on the server")
	}
}
