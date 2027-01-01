package main

import (
	"bytes"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/workflowmodel/hivedefault"
	wfstore "github.com/hivecommons/hive/pkg/workflowmodel/store"
)

func TestReviewPerspectiveSetForRepo(t *testing.T) {
	dir := t.TempDir()
	st := wfstore.Open(dir)

	custom := hivedefault.Model()
	custom.Metadata.Name = "custom-wf"
	custom.Spec.Meta.Provenance = workflowmodel.ProvenanceLocal
	custom.Spec.Review.Perspectives = []workflowmodel.ReviewPerspective{
		{Name: "correctness", Focus: "custom correctness focus"},
		{Name: "api-compat", Focus: "check public API backwards compatibility"},
	}
	if _, err := st.Save(custom, "test", time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}

	emptyPersp := hivedefault.Model()
	emptyPersp.Metadata.Name = "empty-persp-wf"
	emptyPersp.Spec.Meta.Provenance = workflowmodel.ProvenanceLocal
	emptyPersp.Spec.Review.Perspectives = nil
	if _, err := st.Save(emptyPersp, "test", time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		Data: config.DataConfig{WorkflowsDir: dir},
		Project: config.ProjectConfig{
			Org: "acme",
			WorkflowBindings: []config.WorkflowBinding{
				{Repo: "acme/custom", Name: "custom-wf", Version: "1"},
				{Repo: "acme/empty", Name: "empty-persp-wf", Version: "1"},
				{Repo: "acme/hive-default", Name: "hive-default", Version: "1"},
			},
		},
		Workflow: config.WorkflowConfig{Enabled: new(true)},
		Review: config.ReviewConfig{
			Perspectives: []string{"security", "style"},
		},
	}

	resolve := reviewPerspectiveSetForRepo(cfg, nil)

	// Custom workflow uses its own perspectives and focus text.
	gotCustom := resolve("acme/custom")
	if !slices.Equal(gotCustom.List(), []review.Perspective{"correctness", "api-compat"}) {
		t.Fatalf("acme/custom perspectives = %v, want [correctness api-compat]", gotCustom.List())
	}
	if got := gotCustom.Focus("api-compat"); got != "check public API backwards compatibility" {
		t.Fatalf("api-compat focus = %q", got)
	}

	// Empty list in bundle falls back to the hive's setting.
	gotEmpty := resolve("acme/empty")
	if !slices.Equal(gotEmpty.List(), []review.Perspective{"security", "style"}) {
		t.Fatalf("acme/empty perspectives = %v, want [security style]", gotEmpty.List())
	}

	// hive-default (explicitly bound or unbound) uses the hive's setting.
	gotDefault := resolve("acme/hive-default")
	if !slices.Equal(gotDefault.List(), []review.Perspective{"security", "style"}) {
		t.Fatalf("acme/hive-default perspectives = %v, want [security style]", gotDefault.List())
	}
	gotUnbound := resolve("acme/other")
	if !slices.Equal(gotUnbound.List(), []review.Perspective{"security", "style"}) {
		t.Fatalf("acme/other perspectives = %v, want [security style]", gotUnbound.List())
	}

	// Unusable workflow binding falls back to the hive setting and warns once
	// per workflow, version and repository.
	var logBuf bytes.Buffer
	warnLogger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	cfg.Project.WorkflowBindings = append(cfg.Project.WorkflowBindings, config.WorkflowBinding{
		Repo: "acme/missing", Name: "missing-wf", Version: "1",
	})
	resolveWithWarn := reviewPerspectiveSetForRepo(cfg, warnLogger)
	gotMissing := resolveWithWarn("acme/missing")
	if !slices.Equal(gotMissing.List(), []review.Perspective{"security", "style"}) {
		t.Fatalf("acme/missing perspectives = %v, want [security style]", gotMissing.List())
	}
	_ = resolveWithWarn("acme/missing")
	if got := strings.Count(logBuf.String(), "workflow binding unusable"); got != 1 {
		t.Fatalf("warning count = %d, want 1; logs=%s", got, logBuf.String())
	}
}
