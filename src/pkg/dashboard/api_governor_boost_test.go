package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/governor"
)

func boostRequest(s *Server, method, body, user string, owner bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/governor/boost", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if owner {
		markOwnerRequest(req)
	} else {
		req.Header.Set("X-Hive-Role", "read-write")
	}
	if user != "" {
		req.Header.Set("X-Hive-User", user)
	}
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	return rec
}

func decodeBoost(t *testing.T, rec *httptest.ResponseRecorder) governorBoostPayload {
	t.Helper()
	var p governorBoostPayload
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return p
}

func boostServer(t *testing.T) *Server {
	s := newFullServer(t)
	s.deps.Governor.SetBoostObserver(s.AuditBoostEvent)
	return s
}

func boostAuditEntries(s *Server, action string) []AuditEntry {
	var out []AuditEntry
	for _, e := range s.audit.Recent(0) {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

func TestGovernorBoostRoutesAreOwnerOnly(t *testing.T) {
	s := boostServer(t)
	before := len(s.audit.Recent(0))
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		if rec := boostRequest(s, method, `{}`, "mallory", false); rec.Code != http.StatusForbidden {
			t.Errorf("%s as non-owner = %d, want 403", method, rec.Code)
		}
	}
	if s.deps.Governor.GetState().Boost != nil {
		t.Fatal("a refused request started a boost")
	}
	if len(s.audit.Recent(0)) != before {
		t.Fatalf("a refused request was audited: %+v", s.audit.Recent(0))
	}
}

func TestGovernorBoostStartReadStopAndAuditWho(t *testing.T) {
	s := boostServer(t)

	if got := decodeBoost(t, boostRequest(s, http.MethodGet, "", "alice", true)); got.Active {
		t.Fatalf("fresh hive reports a boost: %+v", got)
	}

	rec := boostRequest(s, http.MethodPost, `{"duration":"2h","agents":["scanner"]}`, "alice", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("start = %d %s", rec.Code, rec.Body)
	}
	started := decodeBoost(t, rec)
	if !started.Active || started.StartedBy != "alice" || started.ExpiresAt == "" || len(started.Agents) != 1 {
		t.Fatalf("start payload = %+v", started)
	}
	if got := decodeBoost(t, boostRequest(s, http.MethodGet, "", "bob", true)); got.ExpiresAt != started.ExpiresAt || got.StartedBy != "alice" {
		t.Fatalf("read payload = %+v, want the boost alice started", got)
	}

	s.deps.Governor.RecordKick("scanner")
	if got := decodeBoost(t, boostRequest(s, http.MethodGet, "", "bob", true)); got.IssuesTaken != 1 {
		t.Fatalf("issuesTaken = %d, want 1", got.IssuesTaken)
	}

	if got := decodeBoost(t, boostRequest(s, http.MethodDelete, "", "bob", true)); got.Active {
		t.Fatalf("stop left the boost active: %+v", got)
	}
	if got := decodeBoost(t, boostRequest(s, http.MethodDelete, "", "bob", true)); got.Active {
		t.Fatalf("stopping an absent boost must be a no-op: %+v", got)
	}

	starts := boostAuditEntries(s, auditGovernorBoostStarted)
	if len(starts) != 1 || starts[0].User != "alice" || !strings.Contains(starts[0].Detail, "started_by=alice") {
		t.Fatalf("start audit = %+v", starts)
	}
	stops := boostAuditEntries(s, auditGovernorBoostStopped)
	if len(stops) != 1 || stops[0].User != "bob" ||
		!strings.Contains(stops[0].Detail, "started_by=alice") ||
		!strings.Contains(stops[0].Detail, "reason=operator") ||
		!strings.Contains(stops[0].Detail, "issues_taken=1") {
		t.Fatalf("stop audit = %+v", stops)
	}
}

func TestGovernorBoostStartRejectsBadInput(t *testing.T) {
	s := boostServer(t)
	before := len(s.audit.Recent(0))
	for name, body := range map[string]string{
		"malformed":        `{not json`,
		"unparseable":      `{"duration":"soon"}`,
		"below minimum":    `{"duration":"30m"}`,
		"above maximum":    `{"duration":"73h"}`,
		"unknown agent":    `{"duration":"2h","agents":["nobody"]}`,
		"whitespace agent": `{"duration":"2h","agents":[" scanner"]}`,
	} {
		if rec := boostRequest(s, http.MethodPost, body, "alice", true); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, rec.Code)
		}
	}
	if s.deps.Governor.GetState().Boost != nil || len(s.audit.Recent(0)) != before {
		t.Fatal("a rejected start changed the boost or the audit log")
	}
}

func TestGovernorBoostEmptyDurationUsesDefault(t *testing.T) {
	s := boostServer(t)
	if rec := boostRequest(s, http.MethodPost, `{}`, "alice", true); rec.Code != http.StatusOK {
		t.Fatalf("start = %d %s", rec.Code, rec.Body)
	}
	b := s.deps.Governor.GetState().Boost
	if b == nil || b.ExpiresAt.Sub(b.StartedAt) != governor.DefaultBoostDuration {
		t.Fatalf("boost = %+v, want the default duration", b)
	}
}

func TestAuditBoostEventAttributesAutomaticEndToSystem(t *testing.T) {
	s := newTestServer()
	boost := governor.BoostState{StartedBy: "alice", IssuesTaken: 4}
	for _, tc := range []struct {
		kind   governor.BoostEventKind
		action string
		reason string
	}{
		{governor.BoostEventExpired, auditGovernorBoostExpired, ""},
		{governor.BoostEventQueueEmpty, auditGovernorBoostStopped, "reason=queue_empty"},
		{governor.BoostEventBudget, auditGovernorBoostStopped, "reason=budget"},
	} {
		s.AuditBoostEvent(governor.BoostEvent{Kind: tc.kind, Boost: boost})
		got := boostAuditEntries(s, tc.action)
		last := got[0]
		if last.User != "system" || !strings.Contains(last.Detail, "started_by=alice") ||
			!strings.Contains(last.Detail, "issues_taken=4") || !strings.Contains(last.Detail, tc.reason) {
			t.Errorf("%s audit = %+v", tc.kind, last)
		}
	}
}
