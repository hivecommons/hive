package scheduler

import (
	"strconv"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

type bundleAuditRow struct{ action, detail, agent string }

// captureBundleAudits wires s's audit sink and returns the consolidator
// bundling rows it receives.
func captureBundleAudits(s *Scheduler) *[]bundleAuditRow {
	var rows []bundleAuditRow
	s.SetAuditFunc(func(action, detail, agent string) {
		if action == github.AuditActionConsolidatorBundleGrouped || action == github.AuditActionConsolidatorBundleSkipped {
			rows = append(rows, bundleAuditRow{action, detail, agent})
		}
	})
	return &rows
}

// hivecommons/hive#25157: a grouping decision is audited once, with the
// root, the child set, the file evidence and an event_key, and the next kick
// repeating the same decision writes nothing more.
func TestBundleWorkPackages_GroupedDecisionAuditedOnce(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	rows := captureBundleAudits(s)
	issues := bundleFamily(t, "",
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(102, 10, "rows split in "+bundleFamilyFile),
	)

	s.bundleWorkPackages(issues)
	s.bundleWorkPackages(issues)
	if len(*rows) != 1 {
		t.Fatalf("two kicks with one decision wrote %d rows, want 1: %+v", len(*rows), *rows)
	}
	row := (*rows)[0]
	if row.action != github.AuditActionConsolidatorBundleGrouped || row.agent != "consolidator" {
		t.Fatalf("row = %+v, want consolidator_bundle_grouped by consolidator", row)
	}
	for _, want := range []string{
		"repo=test-org/console", "number=100", "decision=grouped",
		"event_key=bundle-grouped:test-org/console#100:", bundleFamilyFile,
	} {
		if !strings.Contains(row.detail, want) {
			t.Errorf("row detail lacks %q: %s", want, row.detail)
		}
	}
	children := detailValue(row.detail, "children")
	if !strings.Contains(children, "101") || !strings.Contains(children, "102") {
		t.Errorf("children = %q, want #101 and #102", children)
	}

	// A third child joining the family changes the decision: one new row.
	more := append(issues, bundleFamily(t, "", bundleChild(103, 5, "cache in "+bundleFamilyFile))[1])
	s.bundleWorkPackages(more)
	if len(*rows) != 2 {
		t.Fatalf("a changed child set wrote %d rows total, want 2", len(*rows))
	}
	if detailValue((*rows)[0].detail, "event_key") == detailValue((*rows)[1].detail, "event_key") {
		t.Fatal("a different child set reused the first decision's event_key")
	}
}

// A separate directive is audited as a skipped decision, once.
func TestBundleWorkPackages_SeparateDecisionAuditedAsSkipped(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	rows := captureBundleAudits(s)
	issues := bundleFamily(t, github.BundleDirectiveSeparate,
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(102, 10, "rows split in "+bundleFamilyFile),
	)
	s.bundleWorkPackages(issues)
	s.bundleWorkPackages(issues)
	if len(*rows) != 1 || (*rows)[0].action != github.AuditActionConsolidatorBundleSkipped ||
		!strings.Contains((*rows)[0].detail, "decision="+bundleDecisionSeparate) {
		t.Fatalf("rows = %+v, want one consolidator_bundle_skipped directive_separate row", *rows)
	}
}

// Paths that decide nothing write nothing: children with no overlap, a lone
// child, and issues with no family.
func TestBundleWorkPackages_NoDecisionNoAudit(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	rows := captureBundleAudits(s)
	s.bundleWorkPackages(bundleFamily(t, "",
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(103, 15, "widget fix in src/pkg/other/widget.go"),
	))
	s.bundleWorkPackages(bundleFamily(t, "", bundleChild(101, 20, "only child in "+bundleFamilyFile)))
	s.bundleWorkPackages([]github.Issue{{Repo: "test-org/console", Number: 7, Title: "plain"}})
	if len(*rows) != 0 {
		t.Fatalf("decision-free kicks wrote rows: %+v", *rows)
	}
}

// detailValue reads key's value from an audit detail "k=v, k=v" string.
func detailValue(detail, key string) string {
	for _, part := range strings.Split(detail, ", ") {
		if k, v, ok := strings.Cut(part, "="); ok && k == key {
			return v
		}
	}
	return ""
}

// hivecommons/hive#25181 review: the per-process key set is bounded.
func TestMarkBundleAudited_Bounded(t *testing.T) {
	s := &Scheduler{}
	for i := 0; i < bundleAuditedCap*2+3; i++ {
		if !s.markBundleAudited("k" + strconv.Itoa(i)) {
			t.Fatalf("key %d reported as already audited", i)
		}
		if len(s.bundleAudited) > bundleAuditedCap {
			t.Fatalf("remembered keys = %d, want at most %d", len(s.bundleAudited), bundleAuditedCap)
		}
	}
	last := "k" + strconv.Itoa(bundleAuditedCap*2+2)
	if s.markBundleAudited(last) {
		t.Fatal("a key just recorded was reported as new")
	}
}
