package dashboard

import (
	"encoding/json"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

func TestPRTransitionAttributesMergedPathAndMergedBy(t *testing.T) {
	tests := []struct {
		name         string
		path         string
		actor        string
		wantPath     string
		wantMergedBy string
	}{
		{name: "sweep", path: github.PRAuditPathSweep, wantPath: github.PRAuditPathSweep, wantMergedBy: MergedByHive},
		{name: "queue", path: github.PRAuditPathQueue, wantPath: github.PRAuditPathQueue, wantMergedBy: MergedByHive},
		{name: "relay", path: github.PRAuditPathRelay, wantPath: github.PRAuditPathRelay, wantMergedBy: MergedByHive},
		{name: "forge", path: github.PRAuditPathForge, wantPath: github.PRAuditPathForge, wantMergedBy: MergedByHive},
		{name: "external human", path: "human", actor: "alice", wantPath: prHookMergePathExternal, wantMergedBy: "alice"},
		{name: "external other automation", path: "other_automation", actor: "renovate[bot]", wantPath: prHookMergePathExternal, wantMergedBy: "renovate[bot]"},
		{name: "external hive", path: "hive", actor: "hive-app[bot]", wantPath: prHookMergePathExternal, wantMergedBy: MergedByHive},
		{name: "external unknown", path: "unknown", wantPath: prHookMergePathExternal, wantMergedBy: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &Server{}
			e := AuditEntry{
				Timestamp: "2026-12-18T12:00:00Z",
				Action:    github.AuditActionPRMerged,
				Detail:    "repo=acme/widgets, number=7, path=" + tt.path + ", actor=" + tt.actor,
				Repo:      "acme/widgets",
				Target:    7,
			}
			facts, ok := s.PRTransitionAttributes(e)
			if !ok {
				t.Fatal("PRTransitionAttributes refused a valid pr_merged entry")
			}
			if facts.Repo != "acme/widgets" {
				t.Errorf("Repo = %q", facts.Repo)
			}
			if got := facts.Attrs["merge_path"]; got != tt.wantPath {
				t.Errorf("merge_path = %q, want %q", got, tt.wantPath)
			}
			if got := facts.Attrs["merged_by"]; got != tt.wantMergedBy {
				t.Errorf("merged_by = %q, want %q", got, tt.wantMergedBy)
			}
			if got := facts.Attrs["number"]; got != "7" {
				t.Errorf("number = %q, want 7", got)
			}
			if got := facts.Attrs["observed_at"]; got != "2026-12-18T12:00:00Z" {
				t.Errorf("observed_at = %q", got)
			}
		})
	}
}

// TestPRTransitionAttributesDashboardOperator pins the two ways a dashboard
// merge's operator is found: the repo_item_decision_merge row the
// rebase-then-merge path writes before merging, and the note the direct
// merge path records just before its merge call.
func TestPRTransitionAttributesDashboardOperator(t *testing.T) {
	t.Run("from decision audit", func(t *testing.T) {
		audit := &AuditLog{}
		s := &Server{audit: audit}
		audit.LogRecord("alice", auditRepoItemDecisionMerge,
			"repo=acme/widgets, number=7, type=pr, status=rebase-queued", "", "acme/widgets", 7)

		facts, ok := s.PRTransitionAttributes(AuditEntry{
			Timestamp: "2026-12-18T12:00:00Z",
			Action:    github.AuditActionPRMerged,
			Detail:    "repo=acme/widgets, number=7, path=dashboard, actor=",
			Repo:      "acme/widgets",
			Target:    7,
		})
		if !ok {
			t.Fatal("PRTransitionAttributes refused the entry")
		}
		if got := facts.Attrs["merge_path"]; got != github.PRAuditPathDashboard {
			t.Errorf("merge_path = %q, want dashboard", got)
		}
		if got := facts.Attrs["merged_by"]; got != "alice" {
			t.Errorf("merged_by = %q, want alice", got)
		}
	})

	t.Run("from pre-merge note", func(t *testing.T) {
		s := &Server{}
		s.NoteDashboardMergeOperator("acme/widgets", 8, "bob")

		facts, ok := s.PRTransitionAttributes(AuditEntry{
			Timestamp: "2026-12-18T12:00:00Z",
			Action:    github.AuditActionPRMerged,
			Detail:    "repo=acme/widgets, number=8, path=dashboard",
			Repo:      "acme/widgets",
			Target:    8,
		})
		if !ok {
			t.Fatal("PRTransitionAttributes refused the entry")
		}
		if got := facts.Attrs["merged_by"]; got != "bob" {
			t.Errorf("merged_by = %q, want bob", got)
		}
	})
}

// TestPRTransitionAttributesClosedFillsFromTracker pins that a closed PR's
// missing title, URL and author come from the last stage-tracker body, with
// the tracker's author kind (or its helper's classification) carried through.
func TestPRTransitionAttributesClosedFillsFromTracker(t *testing.T) {
	body, err := json.Marshal(map[string]any{
		"items": []map[string]any{{
			"repo":        "acme/widgets",
			"number":      9,
			"kind":        "pr",
			"title":       "Fix the widget",
			"url":         "https://github.com/acme/widgets/pull/9",
			"author":      "carol",
			"author_kind": "clanker",
			"labels":      []string{"author/clanker"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{}
	s.stageTrackerCache.body = body
	var seeded struct {
		Items []StageTrackerItem `json:"items"`
	}
	if err := json.Unmarshal(body, &seeded); err != nil {
		t.Fatal(err)
	}
	s.stageTrackerCache.items = seeded.Items

	facts, ok := s.PRTransitionAttributes(AuditEntry{
		Timestamp: "2026-12-18T12:00:00Z",
		Action:    github.AuditActionPRClosed,
		Detail:    "repo=acme/widgets, number=9, path=human, reason=observed_closed, actor=carol",
		Repo:      "acme/widgets",
		Target:    9,
	})
	if !ok {
		t.Fatal("PRTransitionAttributes refused the entry")
	}
	want := map[string]string{
		"title":       "Fix the widget",
		"url":         "https://github.com/acme/widgets/pull/9",
		"author":      "carol",
		"author_kind": "clanker",
		"closed_by":   "carol",
		"number":      "9",
	}
	for key, value := range want {
		if got := facts.Attrs[key]; got != value {
			t.Errorf("attrs[%q] = %q, want %q", key, got, value)
		}
	}
	if _, ok := facts.Attrs["merged_by"]; ok {
		t.Error("a pr_closed entry must not carry merged_by")
	}
}

// TestPRTransitionAttributesClosedByHivePath pins that a hive close names the
// hive, not an empty actor.
func TestPRTransitionAttributesClosedByHivePath(t *testing.T) {
	s := &Server{}
	facts, ok := s.PRTransitionAttributes(AuditEntry{
		Timestamp: "2026-12-18T12:00:00Z",
		Action:    github.AuditActionPRClosed,
		Detail:    "repo=acme/widgets, number=10, path=relay",
		Repo:      "acme/widgets",
		Target:    10,
	})
	if !ok {
		t.Fatal("PRTransitionAttributes refused the entry")
	}
	if got := facts.Attrs["closed_by"]; got != MergedByHive {
		t.Errorf("closed_by = %q, want %q", got, MergedByHive)
	}
}
