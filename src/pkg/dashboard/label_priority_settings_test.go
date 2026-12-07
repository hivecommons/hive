package dashboard

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// governor.labels.priority (hivecommons/hive#22215) round-trips through
// PUT /api/config/governor/labels: valid mappings are saved and applied
// process-wide at once, invalid ones are rejected without changing
// anything, and an explicit empty list turns the ranking off.
func TestHandleGovernorLabels_LabelPriorityRoundTrip(t *testing.T) {
	github.SetLabelPriorityMapping(nil)
	t.Cleanup(func() { github.SetLabelPriorityMapping(nil) })
	srv := newFullServer(t)

	w := httptest.NewRecorder()
	srv.handleGovernorLabels(w, ownerPUT(t, "/api/config/governor/labels",
		`{"label_priority":[{"label":"sev1","priority":"urgent"},{"label":"kind/bug","priority":"none"}]}`))
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, body = %s", w.Code, w.Body.String())
	}
	entries := srv.deps.Config.Governor.Labels.Priority
	if len(entries) != 2 || entries[0].Label != "sev1" || entries[0].Priority != "urgent" {
		t.Fatalf("saved mapping = %+v, want sev1=urgent + kind/bug=none", entries)
	}
	// Applied process-wide: no restart needed.
	mapping := github.LabelPriorityMapping()
	if len(mapping) != 2 || mapping[0].Label != "sev1" || mapping[0].Priority != github.PriorityUrgent {
		t.Fatalf("process-wide mapping = %+v, want sev1=urgent first", mapping)
	}
	payload := decodeGovernorConfigGet(t, srv)
	got, ok := payload["labelPriority"].([]interface{})
	if !ok || len(got) != 2 {
		t.Fatalf("GET labelPriority = %v, want the saved 2 entries", payload["labelPriority"])
	}
	if defaults, ok := payload["labelPriorityDefaults"].([]interface{}); !ok || len(defaults) == 0 {
		t.Fatalf("GET labelPriorityDefaults = %v, want the default mapping", payload["labelPriorityDefaults"])
	}

	// Invalid mappings are rejected without mutating anything.
	for _, bad := range []string{
		`{"label_priority":[{"label":"  ","priority":"urgent"}]}`,
		`{"label_priority":[{"label":"hold","priority":"urgent"}]}`,
		`{"label_priority":[{"label":"a","priority":"urgent"},{"label":"A","priority":"low"}]}`,
		`{"label_priority":[{"label":"a","priority":"extreme"}]}`,
	} {
		w := httptest.NewRecorder()
		srv.handleGovernorLabels(w, ownerPUT(t, "/api/config/governor/labels", bad))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: code = %d, want 400; body = %s", bad, w.Code, w.Body.String())
		}
		if len(srv.deps.Config.Governor.Labels.Priority) != 2 {
			t.Fatalf("rejected save mutated the mapping to %+v", srv.deps.Config.Governor.Labels.Priority)
		}
	}

	// An explicit empty list turns the ranking off (priority: []).
	w = httptest.NewRecorder()
	srv.handleGovernorLabels(w, ownerPUT(t, "/api/config/governor/labels", `{"label_priority":[]}`))
	if w.Code != http.StatusOK {
		t.Fatalf("empty list: code = %d, body = %s", w.Code, w.Body.String())
	}
	if entries := srv.deps.Config.Governor.Labels.Priority; entries == nil || len(entries) != 0 {
		t.Fatalf("empty list saved as %v, want non-nil empty", entries)
	}
	if order := github.ActionablePriorityOrder(); len(order) != 0 {
		t.Fatalf("empty mapping left ranking on: %v", order)
	}
}

// The dashboard issue band carries the resolved label priority so the pill
// can show it (hivecommons/hive#22215).
func TestIssueBand_ShowsResolvedLabelPriority(t *testing.T) {
	github.SetLabelPriorityMapping(nil)
	t.Cleanup(func() { github.SetLabelPriorityMapping(nil) })
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	urgent := github.Issue{Repo: "org/repo", Number: 1, Author: "alice", AuthorIsHuman: true, Labels: []string{"bug", "priority/critical-urgent"}}
	info := IssueBand(urgent, false, config.DashboardIssueBandsConfig{}, now)
	if info.Priority != github.PriorityUrgent {
		t.Fatalf("band priority = %q, want %q", info.Priority, github.PriorityUrgent)
	}
	unranked := github.Issue{Repo: "org/repo", Number: 2, Author: "bob", AuthorIsHuman: true, Labels: []string{"kind/bug"}}
	info = IssueBand(unranked, false, config.DashboardIssueBandsConfig{}, now)
	if info.Priority != "" {
		t.Fatalf("unranked band priority = %q, want empty", info.Priority)
	}
}
