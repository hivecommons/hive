package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/workflowmodel/hivedefault"
	wfstore "github.com/hivecommons/hive/pkg/workflowmodel/store"
)

// The ingest writes the lineage block: the real forge kind and host, the
// commit, every file it used, and its own version (hivecommons/hive#28760).
func TestWorkflowIngestWritesLineage(t *testing.T) {
	s := workflowTestServer(t, true)
	s.deps.WorkflowRepoFiles = func(_ context.Context, repo string) (map[string][]byte, string, string, error) {
		return map[string][]byte{
			".github/workflows/ci.yml": []byte(ingestCIYAML),
			"CODEOWNERS":               []byte("* @acme/team\n"),
		}, "main", "0123abc456", nil
	}
	rec := wfReq(s, http.MethodPost, "/api/workflows/ingest", map[string]any{"repo": "acme/widgets"}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var resp struct {
		Commit string              `json:"commit"`
		Model  workflowmodel.Model `json:"model"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	l := resp.Model.Metadata.Lineage
	if l == nil {
		t.Fatal("ingest wrote no lineage block")
	}
	if l.Forge != (workflowmodel.LineageForge{Kind: "github", Host: "github.com"}) {
		t.Fatalf("forge = %+v, want github on the configured host", l.Forge)
	}
	if l.Repository != "acme/widgets" || l.Commit != "0123abc456" || l.ReadAt == "" {
		t.Fatalf("lineage = %+v", l)
	}
	if resp.Commit != "0123abc456" {
		t.Fatalf("response commit = %q", resp.Commit)
	}
	kinds := map[string]bool{}
	for _, d := range l.DerivedFrom {
		kinds[d.Kind+"/"+d.Path] = true
	}
	if !kinds["github-actions/.github/workflows/ci.yml"] || !kinds["codeowners/CODEOWNERS"] {
		t.Fatalf("derivedFrom = %+v, want the CI file and the ownership file", l.DerivedFrom)
	}
	if l.Made == nil || l.Made.How != workflowmodel.LineageHowIngested || l.Made.Tool != "workflow-ingest" || l.Made.Version == "" {
		t.Fatalf("made = %+v", l.Made)
	}

	// The pasted-files ingest has no source repository and read through no
	// forge: the block says so by leaving both empty.
	rec = wfReq(s, http.MethodPost, "/api/workflows/ingest", map[string]any{"files": map[string]string{".github/workflows/ci.yml": ingestCIYAML}}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	resp = struct {
		Commit string              `json:"commit"`
		Model  workflowmodel.Model `json:"model"`
	}{}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if l := resp.Model.Metadata.Lineage; l == nil || l.Forge.Kind != "" || l.Repository != "" || l.Commit != "" {
		t.Fatalf("pasted lineage = %+v", l)
	}
}

// Copying a workflow records what it was copied from and inherits its
// assumptions; a fresh copy is not yet edited (#28760). hive-default is the
// source bluefin-default is copied from (#28642).
func TestWorkflowDuplicateRecordsForkedFrom(t *testing.T) {
	s := workflowTestServer(t, true)
	m := hivedefault.Generate()
	m.Metadata.Name = "acme-lifecycle"
	m.Spec.Meta.Version = "7"
	m.Metadata.Lineage = &workflowmodel.Lineage{
		Forge:       workflowmodel.LineageForge{Kind: "github", Host: "github.com"},
		Assumptions: []workflowmodel.LineageAssumption{{ID: "approvals-from-code-owners", Fact: "approvals by role", Text: "Approvals are counted from code-owner reviews", NativeOn: []string{"github"}, Elsewhere: "List the people of the role in the workflow"}},
	}
	if rec := wfReq(s, http.MethodPost, "/api/workflows", m, true); rec.Code != http.StatusCreated {
		t.Fatalf("save source: %d %s", rec.Code, rec.Body)
	}
	rec := wfReq(s, http.MethodPost, "/api/workflows/acme-lifecycle/7/duplicate", map[string]string{"name": "bluefin-clone"}, true)
	if rec.Code != http.StatusCreated {
		t.Fatalf("duplicate: %d %s", rec.Code, rec.Body)
	}
	var resp struct {
		Entry wfstore.Entry `json:"entry"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Entry.Key() != "bluefin-clone@1" || resp.Entry.Provenance != workflowmodel.ProvenanceLocal {
		t.Fatalf("entry = %+v", resp.Entry)
	}
	got, _, err := s.deps.WorkflowStore.Get("bluefin-clone", "1")
	if err != nil {
		t.Fatal(err)
	}
	l := got.Metadata.Lineage
	if l == nil || l.ForkedFrom == nil || l.ForkedFrom.Name != "acme-lifecycle" || l.ForkedFrom.Version != "7" {
		t.Fatalf("forkedFrom = %+v", l)
	}
	if len(l.Assumptions) != 1 || l.Assumptions[0].ID != "approvals-from-code-owners" || l.Forge.Kind != "github" {
		t.Fatalf("copy must inherit the source's forge and assumptions: %+v", l)
	}
	if l.Made == nil || l.Made.How != workflowmodel.LineageHowForked || l.Made.Tool != "workflow-duplicate" {
		t.Fatalf("made = %+v", l.Made)
	}
	if l.EditedSince {
		t.Fatal("a fresh copy must not be marked edited")
	}

	// A target whose version 1 already exists is never overwritten: the
	// copy lands at the next free version and the existing model stays.
	occupied := hivedefault.Generate()
	occupied.Metadata.Name = "occupied"
	occupied.Spec.Meta.Version = "1"
	occupied.Spec.Meta.Description = "the workflow that was already there"
	if rec := wfReq(s, http.MethodPost, "/api/workflows", occupied, true); rec.Code != http.StatusCreated {
		t.Fatalf("save occupied @1: %d %s", rec.Code, rec.Body)
	}
	rec = wfReq(s, http.MethodPost, "/api/workflows/acme-lifecycle/7/duplicate", map[string]string{"name": "occupied"}, true)
	if rec.Code != http.StatusCreated {
		t.Fatalf("duplicate onto occupied @1: %d %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Entry.Key() != "occupied@2" {
		t.Fatalf("copy over an occupied @1 must take the next free version, got %s", resp.Entry.Key())
	}
	got, _, err = s.deps.WorkflowStore.Get("occupied", "1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Spec.Meta.Description != "the workflow that was already there" {
		t.Fatalf("occupied @1 was overwritten: %q", got.Spec.Meta.Description)
	}
	got, _, err = s.deps.WorkflowStore.Get("occupied", "2")
	if err != nil {
		t.Fatal(err)
	}
	if l := got.Metadata.Lineage; l == nil || l.ForkedFrom == nil || l.ForkedFrom.Name != "acme-lifecycle" {
		t.Fatalf("allocated copy must still record its origin: %+v", got.Metadata.Lineage)
	}

	// Duplicating hive-default, the bluefin-default shape: the copy
	// records where it was copied from and inherits what hive-default assumes.
	rec = wfReq(s, http.MethodPost, "/api/workflows/hive-default/1/duplicate", map[string]string{"name": "bluefin-default"}, true)
	if rec.Code != http.StatusCreated {
		t.Fatalf("duplicate hive-default: %d %s", rec.Code, rec.Body)
	}
	got, _, err = s.deps.WorkflowStore.Get("bluefin-default", "1")
	if err != nil {
		t.Fatal(err)
	}
	if l := got.Metadata.Lineage; l == nil || l.ForkedFrom == nil || l.ForkedFrom.Name != hivedefault.Name || l.ForkedFrom.Version != hivedefault.Version || len(l.Assumptions) == 0 {
		t.Fatalf("bluefin lineage = %+v", l)
	}

	// Guards: owner role, a name, a different name, an existing source.
	if rec := wfReq(s, http.MethodPost, "/api/workflows/hive-default/1/duplicate", map[string]string{"name": "x2"}, false); rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner: %d", rec.Code)
	}
	guards := []struct {
		body map[string]string
		path string
		want int
	}{
		{nil, "/api/workflows/hive-default/1/duplicate", http.StatusBadRequest},
		{map[string]string{"name": "hive-default"}, "/api/workflows/hive-default/1/duplicate", http.StatusBadRequest},
		{map[string]string{"name": "x3"}, "/api/workflows/missing/1/duplicate", http.StatusNotFound},
	}
	for _, c := range guards {
		if rec := wfReq(s, http.MethodPost, c.path, c.body, true); rec.Code != c.want {
			t.Fatalf("%v %s: %d %s", c.body, c.path, rec.Code, rec.Body)
		}
	}
}

// Editing a workflow that carries a lineage block sets editedSince; a first
// save, an ingest and an import do not (#28760).
func TestWorkflowSaveEditSetsEditedSince(t *testing.T) {
	s := workflowTestServer(t, true)
	m := hivedefault.Generate()
	m.Metadata.Name = "edited-lifecycle"
	m.Spec.Meta.Version = "1"
	m.Metadata.Lineage = &workflowmodel.Lineage{Repository: "acme/widgets"}
	if rec := wfReq(s, http.MethodPost, "/api/workflows", m, true); rec.Code != http.StatusCreated {
		t.Fatalf("first save: %d %s", rec.Code, rec.Body)
	}
	got, _, err := s.deps.WorkflowStore.Get("edited-lifecycle", "1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Metadata.Lineage.EditedSince {
		t.Fatal("the first save of a name must not mark it edited")
	}
	// An editor save of the same name, as the next version.
	m.Spec.Meta.Version = ""
	rec := wfReq(s, http.MethodPost, "/api/workflows", m, true)
	if rec.Code != http.StatusCreated {
		t.Fatalf("edit save: %d %s", rec.Code, rec.Body)
	}
	var resp struct {
		Entry wfstore.Entry `json:"entry"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	got, _, err = s.deps.WorkflowStore.Get("edited-lifecycle", resp.Entry.Version)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Metadata.Lineage.EditedSince {
		t.Fatal("a hand edit of an existing workflow must set editedSince")
	}
	// A model without a lineage block does not grow one on edit.
	plain := hivedefault.Generate()
	plain.Metadata.Name = "plain-lifecycle"
	plain.Spec.Meta.Version = "1"
	if rec := wfReq(s, http.MethodPost, "/api/workflows", plain, true); rec.Code != http.StatusCreated {
		t.Fatalf("plain save: %d %s", rec.Code, rec.Body)
	}
	if rec := wfReq(s, http.MethodPost, "/api/workflows", plain, true); rec.Code != http.StatusCreated {
		t.Fatalf("plain edit: %d %s", rec.Code, rec.Body)
	}
	got, _, err = s.deps.WorkflowStore.Get("plain-lifecycle", "1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Metadata.Lineage != nil {
		t.Fatal("a model without a lineage block must not grow one")
	}
}

// Binding a workflow whose assumption does not hold on the repository's
// forge gives the warning; on a forge that has it there is none. A model
// without the block gets "source and assumptions not recorded", not
// silence (#28760).
func TestWorkflowBindingAssumptionWarning(t *testing.T) {
	s := workflowTestServer(t, true)
	m := hivedefault.Generate()
	m.Metadata.Name = "assumed-lifecycle"
	m.Spec.Meta.Version = "1"
	m.Metadata.Lineage = &workflowmodel.Lineage{
		Forge: workflowmodel.LineageForge{Kind: "github", Host: "github.com"},
		Assumptions: []workflowmodel.LineageAssumption{{
			ID: "approvals-from-code-owners", Fact: "approvals by role",
			Text: "approvals from code owners", Elsewhere: "list the people of the role in the workflow",
		}},
	}
	if rec := wfReq(s, http.MethodPost, "/api/workflows", m, true); rec.Code != http.StatusCreated {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	plain := hivedefault.Generate()
	plain.Metadata.Name = "silent-lifecycle"
	plain.Spec.Meta.Version = "1"
	if rec := wfReq(s, http.MethodPost, "/api/workflows", plain, true); rec.Code != http.StatusCreated {
		t.Fatalf("save plain: %d %s", rec.Code, rec.Body)
	}

	bind := func(repo, name string) []workflowmodel.Diagnostic {
		t.Helper()
		rec := wfReq(s, http.MethodPut, "/api/workflows/bindings", map[string]string{"repo": repo, "name": name, "version": "1"}, true)
		if rec.Code != http.StatusOK {
			t.Fatalf("bind %s: %d %s", name, rec.Code, rec.Body)
		}
		var resp struct {
			Assumptions []workflowmodel.Diagnostic `json:"assumptions"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		return resp.Assumptions
	}

	// A fake forge that is not GitHub does not report approvals by role.
	s.deps.Config.Project.Forge = config.ForgeGitea
	warns := bind("repo1", "assumed-lifecycle")
	if len(warns) != 1 || warns[0].Code != workflowmodel.CodeAssumptionNotAvailable || warns[0].Subject != "approvals-from-code-owners" || warns[0].Severity != workflowmodel.DiagWarning {
		t.Fatalf("gitea warnings = %+v", warns)
	}
	for _, want := range []string{"approvals from code owners", "gitea", "does not report", "list the people of the role in the workflow"} {
		if !strings.Contains(warns[0].Detail, want) {
			t.Fatalf("warning %q misses %q", warns[0].Detail, want)
		}
	}
	// A model with no lineage block is not silent about it.
	warns = bind("repo1", "silent-lifecycle")
	if len(warns) != 1 || warns[0].Code != workflowmodel.CodeLineageMissing || warns[0].Detail != "source and assumptions not recorded" {
		t.Fatalf("missing-block warnings = %+v", warns)
	}
	// On GitHub the assumption holds: no warning.
	s.deps.Config.Project.Forge = ""
	warns = bind("repo1", "assumed-lifecycle")
	if len(warns) != 0 {
		t.Fatalf("github warnings = %+v", warns)
	}
	warns = bind("repo1", "silent-lifecycle")
	if len(warns) != 1 || warns[0].Code != workflowmodel.CodeLineageMissing {
		t.Fatalf("missing-block warnings on github = %+v", warns)
	}
}
