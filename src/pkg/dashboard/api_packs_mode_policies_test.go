package dashboard

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// surgeScannerSeed returns the surge cadence the level-l pack seeds for
// scanner, skipping the test when there is none to compare against.
func surgeScannerSeed(t *testing.T, level int) string {
	t.Helper()
	pack, err := config.ACMMPackByLevel(level)
	if err != nil {
		t.Fatal(err)
	}
	seed := pack.Governor.Cadences["surge"]["scanner"]
	if seed == "" || config.Cadence(seed).IsPaused() {
		t.Skipf("L%d pack no longer seeds a running surge cadence for scanner", level)
	}
	return seed
}

// withSurgeProducesPause gives the server's config surge {produces: pause}
// and compiles it, as a load would.
func withSurgeProducesPause(t *testing.T, srv *Server) {
	t.Helper()
	mode := srv.deps.Config.Governor.Modes["surge"]
	mode.Policies = map[string]string{config.QueueEffectProduces: "pause"}
	if srv.deps.Config.Governor.Modes == nil {
		srv.deps.Config.Governor.Modes = map[string]config.ModeConfig{}
	}
	srv.deps.Config.Governor.Modes["surge"] = mode
	srv.deps.Config.CompileModePolicies()
}

// assertSurgeScannerCompiled checks scanner is paused in surge by the
// shorthand and that a save writes the active level's seed, not an older one.
func assertSurgeScannerCompiled(t *testing.T, srv *Server, wantPersisted string) {
	t.Helper()
	mode := srv.deps.Config.Governor.Modes["surge"]
	if got := mode.Cadences["scanner"]; !got.IsPaused() {
		t.Errorf("surge scanner = %q after level change, want pause from policies", got)
	}
	if !mode.CompiledFromPolicy("scanner") {
		t.Error("surge scanner should be compiled from policies after level change")
	}
	out, err := mode.MarshalYAML()
	if err != nil {
		t.Fatal(err)
	}
	if got := out.(map[string]interface{})["scanner"]; got != config.Cadence(wantPersisted) {
		t.Errorf("saved surge scanner = %v, want the new level's seed %q", got, wantPersisted)
	}
}

// TestApplyPackForceRecompilesModePolicies: an explicit pack apply rewrites
// the pack seeds, and the policies shorthand must be expanded over them again
// rather than dropped until a restart (hivecommons/hive#22460).
func TestApplyPackForceRecompilesModePolicies(t *testing.T) {
	srv := newFullServer(t)
	seed := surgeScannerSeed(t, 5)
	withSurgeProducesPause(t, srv)

	result, err := srv.ApplyPackForce(5)
	if err != nil {
		t.Fatalf("ApplyPackForce(5): %v", err)
	}
	assertSurgeScannerCompiled(t, srv, seed)
	if result.GovernorChanges != nil {
		for _, ch := range result.GovernorChanges.Cadences {
			if ch.Mode == "surge" && ch.Agent == "scanner" {
				t.Errorf("compiled surge scanner reported as a pack change: %+v", ch)
			}
		}
	}
}

// TestSetLevelRecompilesModePolicies covers the level-change rebuild in
// handlePackSetLevel, which replaces every non-operator cadence with the new
// level's seeds (hivecommons/hive#22460).
func TestSetLevelRecompilesModePolicies(t *testing.T) {
	srv := newFullServer(t)
	seed := surgeScannerSeed(t, 5)
	withSurgeProducesPause(t, srv)

	req := httptest.NewRequest("PUT", "/api/packs/level", strings.NewReader(`{"level":5}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	markOwnerRequest(req)
	srv.handlePackSetLevel(w, req)
	if w.Code != 200 {
		t.Fatalf("status = %d, body=%s", w.Code, w.Body.String())
	}
	assertSurgeScannerCompiled(t, srv, seed)
}
