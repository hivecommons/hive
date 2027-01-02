package dashboard

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/workflowmodel/hivedefault"
)

// streamedDefault is hive's own lifecycle with branch streams declared on
// it (hivecommons/hive#28729), naming gates hive-default already declares.
func streamedDefault() *workflowmodel.Model {
	m := hivedefault.Generate()
	m.Metadata.Name = "streamed-lifecycle"
	m.Spec.Meta.Version = "1"
	m.Spec.Streams = []workflowmodel.Stream{
		{ID: "main", Branches: []string{"main"}, MergeMethod: workflowmodel.StreamMergeSquash},
		{ID: "lts", Branches: []string{"lts"}, MergeMethod: workflowmodel.StreamMergeRebase, Gates: []string{"maintainer-approve"}},
	}
	return m
}

// A stream's merge method is judged by the target forge's adapter, the way
// a lineage assumption is (#28760): a forge that offers the method gives no
// warning, one that does not offer it gets one warning that says the merge
// is left to a person, and a model without streams reports nothing.
func TestWorkflowStreamWarnings(t *testing.T) {
	m := streamedDefault()

	// GitHub's adapter accepts every neutral merge strategy: no warning.
	if warns := workflowStreamWarnings(&config.Config{}, "repo1", m); len(warns) != 0 {
		t.Fatalf("github warnings = %+v", warns)
	}

	// A forge kind no adapter reports (an unknown kind) offers nothing:
	// one warning per stream that declares a method, never a refusal.
	cfg := &config.Config{}
	cfg.Project.Forge = "other"
	warns := workflowStreamWarnings(cfg, "repo1", m)
	if len(warns) != 2 {
		t.Fatalf("unknown-forge warnings = %+v", warns)
	}
	for i, want := range []string{"main", "lts"} {
		if warns[i].Code != CodeStreamMergeMethodUnavailable || warns[i].Subject != want || warns[i].Severity != workflowmodel.DiagWarning {
			t.Fatalf("warning[%d] = %+v", i, warns[i])
		}
	}
	for _, want := range []string{`stream "lts"`, "rebase", "this repository's forge", "left to a person"} {
		if !strings.Contains(warns[1].Detail, want) {
			t.Fatalf("warning %q misses %q", warns[1].Detail, want)
		}
	}

	// No streams declared: nothing to warn about.
	if warns := workflowStreamWarnings(cfg, "repo1", hivedefault.Generate()); len(warns) != 0 {
		t.Fatalf("streamless warnings = %+v", warns)
	}
}

// The bind response carries the stream warnings next to the lineage
// assumptions, under the same key, and never refuses the binding
// (hivecommons/hive#28729, in the #28760 style).
func TestWorkflowBindingStreamWarning(t *testing.T) {
	s := workflowTestServer(t, true)
	m := streamedDefault()
	if rec := wfReq(s, http.MethodPost, "/api/workflows", m, true); rec.Code != http.StatusCreated {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}

	bind := func(repo string) []workflowmodel.Diagnostic {
		t.Helper()
		rec := wfReq(s, http.MethodPut, "/api/workflows/bindings", map[string]string{"repo": repo, "name": m.Metadata.Name, "version": "1"}, true)
		if rec.Code != http.StatusOK {
			t.Fatalf("bind: %d %s", rec.Code, rec.Body)
		}
		var resp struct {
			Assumptions []workflowmodel.Diagnostic `json:"assumptions"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		return resp.Assumptions
	}

	streamWarns := func(ws []workflowmodel.Diagnostic) []workflowmodel.Diagnostic {
		var out []workflowmodel.Diagnostic
		for _, w := range ws {
			if w.Code == CodeStreamMergeMethodUnavailable {
				out = append(out, w)
			}
		}
		return out
	}

	// On GitHub every declared method is offered: no stream warning. (The
	// model carries no lineage block, so the lineage-missing warning is
	// expected beside them, as on any hivedefault copy.)
	warns := bind("repo1")
	if got := streamWarns(warns); len(got) != 0 {
		t.Fatalf("github bind stream warnings = %+v (all: %+v)", got, warns)
	}

	// A repo whose policy puts it on a forge no adapter reports gets the
	// warning through the same response key.
	s.deps.Config.Project.RepoPolicies = []config.RepoPolicy{{Repo: "repo1", Forge: "other"}}
	got := streamWarns(bind("repo1"))
	if len(got) != 2 || got[0].Subject != "main" || got[1].Subject != "lts" || got[1].Severity != workflowmodel.DiagWarning {
		t.Fatalf("unknown-forge bind stream warnings = %+v", got)
	}
}
