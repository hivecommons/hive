package knowledge

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

// An entry scoped to a path the kick touches is primed even when nothing in
// the query shares a word with it (hivecommons/hive#24804).
func TestPrimeForKick_PathScopedEntryLoadsOnScopeAlone(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("cli-rule.md", "---\ntitle: Check calls against the real binary\ntype: gotcha\nlayer: project\nstate: approved\nscope:\n  paths: [crates/core/src/hive/**]\n---\nA stand-in that answers differently is a blocker.")
	write("draft-rule.md", "---\ntitle: Draft path rule\ntype: gotcha\nlayer: project\nstate: draft\nscope:\n  paths: [crates/core/src/hive/**]\n---\nNot yet approved.")
	write("unscoped.md", "---\ntitle: Zebra migration notes\ntype: reference\nlayer: project\n---\nZebras migrate in winter.")

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	store, err := NewFileStore(dir, "repo-knowledge", logger)
	if err != nil {
		t.Fatal(err)
	}
	if got := store.PathScopedFacts(nil); len(got) != 0 {
		t.Fatalf("PathScopedFacts(nil) = %+v, want none", got)
	}
	p := NewPrimer(nil, PrimerConfig{}, logger)
	p.AddFileStore("repo-knowledge", store, LayerProject)
	has := func(pk *PrimedKnowledge, slug string) bool {
		for _, f := range pk.Facts {
			if f.Slug == slug {
				return true
			}
		}
		return false
	}

	pk := p.PrimeForKick(t.Context(), nil, KickContext{Lane: "reviewer", Paths: []string{"crates/core/src/hive/zzqx.rs"}}, []string{"zebra"})
	if !has(pk, "cli-rule") {
		t.Fatalf("path-scoped entry not primed for a matching path; got %+v", pk.Facts)
	}
	if has(pk, "draft-rule") {
		t.Fatal("path scope bypassed the lifecycle filter")
	}
	pk = p.PrimeForKick(t.Context(), nil, KickContext{Lane: "reviewer", Paths: []string{"docs/zzqx.md"}}, []string{"zebra"})
	if has(pk, "cli-rule") {
		t.Fatal("path-scoped entry primed for a path outside its scope")
	}
}
