package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandleGovernorAddAgent_ReservedName(t *testing.T) {
	for _, name := range []string{"launch", "transcribe", "human", "Human", "agent"} {
		srv := newFullServer(t)
		req := httptest.NewRequest("POST", "/api/governor/agents", strings.NewReader(`{"name":"`+name+`"}`))
		req.Header.Set("Content-Type", "application/json")
		markOwnerRequest(req)
		w := httptest.NewRecorder()
		srv.handleGovernorAddAgent(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("add %q: code = %d, want 400", name, w.Code)
		}
		if _, ok := srv.deps.Config.Agents[name]; ok {
			t.Errorf("add %q: agent was added", name)
		}

		req = httptest.NewRequest("POST", "/api/agents", strings.NewReader(`{"name":"`+name+`","agent":{"backend":"claude"}}`))
		markOwnerRequest(req)
		w = httptest.NewRecorder()
		srv.handleAgentCreate(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("create %q: code = %d, want 400", name, w.Code)
		}
		if status, err := srv.checkNewAgentName(name); err == nil || status != http.StatusBadRequest {
			t.Errorf("checkNewAgentName(%q) = %d, %v, want 400", name, status, err)
		}
	}
}
