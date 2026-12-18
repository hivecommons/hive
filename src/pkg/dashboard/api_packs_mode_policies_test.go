package dashboard

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// surgeProducerSeed returns the surge cadence the level-l pack seeds for the
// strategist produce lane, skipping the test when there is none to compare
// against. The scanner is a drain lane, so a produces:pause shorthand must not
// touch it.
func surgeProducerSeed(t *testing.T, level int) string {
	t.Helper()
	pack, err := config.ACMMPackByLevel(level)
	if err != nil {
		t.Fatal(err)
	}
	seed := pack.Governor.Cadences["surge"]["strategist"]
	if seed == "" || config.Cadence(seed).IsPaused() {
		t.Skipf("L%d pack no longer seeds a running surge cadence for strategist", level)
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

// assertSurgeProducerCompiled checks the strategist is paused in surge by the
// shorthand and that a save writes the active level's seed, not an older one.
func assertSurgeProducerCompiled(t *testing.T, srv *Server, wantPersisted string) {
	t.Helper()
	mode := srv.deps.Config.Governor.Modes["surge"]
	if got := mode.Cadences["strategist"]; !got.IsPaused() {
		t.Errorf("surge strategist = %q after level change, want pause from policies", got)
	}
	if !mode.CompiledFromPolicy("strategist") {
		t.Error("surge strategist should be compiled from policies after level change")
	}
	out, err := mode.MarshalYAML()
	if err != nil {
		t.Fatal(err)
	}
	if got := out.(map[string]interface{})["strategist"]; got != config.Cadence(wantPersisted) {
		t.Errorf("saved surge strategist = %v, want the new level's seed %q", got, wantPersisted)
	}
}

// TestApplyPackForceRecompilesModePolicies: an explicit pack apply rewrites
// the pack seeds, and the policies shorthand must be expanded over them again
// rather than dropped until a restart (hivecommons/hive#22460).
func TestApplyPackForceRecompilesModePolicies(t *testing.T) {
	srv := newFullServer(t)
	seed := surgeProducerSeed(t, 5)
	withSurgeProducesPause(t, srv)

	result, err := srv.ApplyPackForce(5)
	if err != nil {
		t.Fatalf("ApplyPackForce(5): %v", err)
	}
	assertSurgeProducerCompiled(t, srv, seed)
	if result.GovernorChanges != nil {
		for _, ch := range result.GovernorChanges.Cadences {
			// The pack genuinely seeds strategist, so its seed may appear as a
			// change; the compiled shorthand value must not be attributed to the
			// pack.
			if ch.Mode == "surge" && ch.Agent == "strategist" && ch.To == "pause" {
				t.Errorf("compiled surge strategist reported as a pack change: %+v", ch)
			}
		}
	}
}

// TestSetLevelRecompilesModePolicies covers the level-change rebuild in
// handlePackSetLevel, which replaces every non-operator cadence with the new
// level's seeds (hivecommons/hive#22460).
func TestSetLevelRecompilesModePolicies(t *testing.T) {
	srv := newFullServer(t)
	seed := surgeProducerSeed(t, 5)
	withSurgeProducesPause(t, srv)

	req := httptest.NewRequest("PUT", "/api/packs/level", strings.NewReader(`{"level":5}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	markOwnerRequest(req)
	srv.handlePackSetLevel(w, req)
	if w.Code != 200 {
		t.Fatalf("status = %d, body=%s", w.Code, w.Body.String())
	}
	assertSurgeProducerCompiled(t, srv, seed)
}
