package benchmarks

import (
	"strings"
	"testing"
)

func TestValidateRecordAcceptsExporterOutput(t *testing.T) {
	recs := Convert(fixtureBundles(), testOptions())
	if len(recs) == 0 {
		t.Fatal("no fixture records")
	}
	for _, r := range recs {
		if err := ValidateRecord(r); err != nil {
			t.Errorf("record %s: %v", r.ID, err)
		}
	}
}

func TestValidateRecordNamesFailingField(t *testing.T) {
	for field, breakIt := range map[string]func(*Record){
		"id":               func(r *Record) { r.ID = "short" },
		"published_at":     func(r *Record) { r.PublishedAt = "2026-10-03T12:00:00+02:00" },
		"harness":          func(r *Record) { r.Agent.Harness = "not-a-harness" },
		"sandbox_runtime":  func(r *Record) { r.SandboxRuntime = "chroot" },
		"kind":             func(r *Record) { r.Task.Kind = "juggling" },
		"basis":            func(r *Record) { r.Cost.Basis = "guess" },
		"merge_method":     func(r *Record) { r.Outcome.MergeMethod = "teleport" },
		"retries":          func(r *Record) { r.Outcome.Retries = -1 },
		"opened_at":        func(r *Record) { r.Outcome.OpenedAt = "2026-02-31T00:00:00Z" }, // matches the pattern, not a date
		"price_table_date": func(r *Record) { r.Cost.PriceTableDate = "yesterday" },
		"source":           func(r *Record) { r.Task.Repo, r.Task.RepoConsent, r.Source.Org = "", false, "acme" }, // org without consent
	} {
		t.Run(field, func(t *testing.T) {
			r := Convert(fixtureBundles(), testOptions())[0]
			breakIt(&r)
			err := ValidateRecord(r)
			if err == nil {
				t.Fatal("invalid record accepted")
			}
			if !strings.Contains(err.Error(), "/properties/"+field) {
				t.Errorf("error does not name %s: %v", field, err)
			}
		})
	}
}
