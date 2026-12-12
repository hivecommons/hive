package client

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const plansListFixture = `{"ok":true,"plans":[
  {"epicId":"epic-design","epicTitle":"Design first","planStatus":"","designStatus":"requested","runKey":"hivecommons/hive#1","state":"design"},
  {"epicId":"epic-draft","epicTitle":"Draft plan","planStatus":"draft","designStatus":"approved","state":"draft"},
  {"epicId":"epic-done","epicTitle":"Approved plan","planStatus":"approved","designStatus":"approved","state":"approved"}
]}`

const draftPlanFixture = `{"ok":true,"plan":{"epicId":"epic-draft","epicTitle":"Draft plan","planStatus":"draft","approved":false,"designStatus":"approved","children":[
  {"id":"child-human","title":"Human task","execution":"human_required","planRef":"T1","status":"open"},
  {"id":"child-agent","title":"Agent task","execution":"agent_suitable","planRef":"T2","status":"open"},
  {"id":"child-closed","title":"Closed task","execution":"human_required","planRef":"T3","status":"closed"}
]}}`

func TestPlanGatesListsDesignAndChildGates(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.EscapedPath())
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/plans":
			_, _ = io.WriteString(w, plansListFixture)
		case "/api/plan/epic-draft":
			_, _ = io.WriteString(w, draftPlanFixture)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	gates, err := newTestClient(t, server, "tok").PlanGates(context.Background())
	if err != nil {
		t.Fatalf("PlanGates() = %v", err)
	}
	if len(gates) != 2 {
		t.Fatalf("PlanGates() returned %d gates, want 2: %+v", len(gates), gates)
	}
	design, child := gates[0], gates[1]
	if design.Kind != PlanGateDesign || design.EpicID != "epic-design" || design.EpicTitle != "Design first" || design.RunKey != "hivecommons/hive#1" || design.ChildID != "" {
		t.Errorf("design gate = %+v", design)
	}
	if child.Kind != PlanGateChild || child.EpicID != "epic-draft" || child.ChildID != "child-human" || child.ChildTitle != "Human task" || child.ChildRef != "T1" {
		t.Errorf("child gate = %+v", child)
	}
	want := []string{"GET /api/plans", "GET /api/plan/epic-draft"}
	if strings.Join(paths, ",") != strings.Join(want, ",") {
		t.Errorf("paths = %v, want %v (only draft plans need their tree)", paths, want)
	}
}

func TestPlanTreePendingTracksGateState(t *testing.T) {
	var body struct {
		Plan PlanTree `json:"plan"`
	}
	if err := json.Unmarshal([]byte(draftPlanFixture), &body); err != nil {
		t.Fatal(err)
	}
	tree := body.Plan
	if !tree.Pending(PlanGate{Kind: PlanGateChild, EpicID: "epic-draft", ChildID: "child-human"}) {
		t.Error("open human_required child in a draft plan is not pending")
	}
	if tree.Pending(PlanGate{Kind: PlanGateChild, EpicID: "epic-draft", ChildID: "child-agent"}) {
		t.Error("agent_suitable child reported as pending")
	}
	if tree.Pending(PlanGate{Kind: PlanGateDesign, EpicID: "epic-draft"}) {
		t.Error("approved design reported as pending")
	}
	tree.Approved, tree.PlanStatus = true, "approved"
	if tree.Pending(PlanGate{Kind: PlanGateChild, EpicID: "epic-draft", ChildID: "child-human"}) {
		t.Error("child of an approved plan reported as pending")
	}
}

func TestApproveDesignAndChildUseGateRoutes(t *testing.T) {
	var paths, bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.EscapedPath())
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/plan/epic 1/design/approve":
			_, _ = io.WriteString(w, `{"ok":true,"status":"approved"}`)
		case "/api/plan/epic 1/child/child/2":
			_, _ = io.WriteString(w, `{"ok":true,"plan":{}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	c := newTestClient(t, server, "tok")

	design, err := c.ApproveDesign(context.Background(), "epic 1")
	if err != nil || !design.OK || design.Status != "approved" {
		t.Fatalf("ApproveDesign() = %+v, %v", design, err)
	}
	child, err := c.ApproveChild(context.Background(), "epic 1", "child/2")
	if err != nil || !child.OK || child.Status == "" {
		t.Fatalf("ApproveChild() = %+v, %v", child, err)
	}
	want := []string{"POST /api/plan/epic%201/design/approve", "POST /api/plan/epic%201/child/child%2F2"}
	if strings.Join(paths, ",") != strings.Join(want, ",") {
		t.Fatalf("paths = %v, want %v", paths, want)
	}
	if bodies[0] != "" {
		t.Errorf("design approve sent a body %q", bodies[0])
	}
	var sent map[string]string
	if err := json.Unmarshal([]byte(bodies[1]), &sent); err != nil || sent["action"] != "retag" || sent["execution"] != "agent_suitable" || len(sent) != 2 {
		t.Errorf("child approve body = %q (%v)", bodies[1], err)
	}
}

func TestApproveChildSurfacesForbidden(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":"owner role required"}`)
	}))
	defer server.Close()
	_, err := newTestClient(t, server, "tok").ApproveChild(context.Background(), "epic-1", "child-1")
	if !IsForbidden(err) {
		t.Fatalf("ApproveChild() err = %v, want forbidden", err)
	}
}
