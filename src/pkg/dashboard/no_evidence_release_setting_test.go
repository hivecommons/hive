package dashboard

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// governor.claims.no_evidence_release_s was only settable in hive.yaml. The
// owner sets it from the Features PUT, and the release rule reads it at once.
func TestNoEvidenceReleaseIsAFeaturesSetting(t *testing.T) {
	s := covApiServer(t)
	hub := &ContributeWSHub{server: s}
	claimsCfg := &s.deps.Config.Governor.Claims
	put := func(v string) int {
		t.Helper()
		return doPut(s, "/api/config/governor/features", map[string]any{"claimsNoEvidenceRelease": v}).Code
	}
	type view struct {
		Features struct {
			Value   string `json:"claimsNoEvidenceRelease"`
			Default string `json:"claimsNoEvidenceDefault"`
		} `json:"features"`
	}
	get := func() view {
		t.Helper()
		rec := doOwnerGet(s, "/api/config/governor")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET governor config: %d — %s", rec.Code, rec.Body.String())
		}
		var v view
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatalf("decoding governor payload: %v", err)
		}
		return v
	}

	if code := put("45m"); code != http.StatusOK {
		t.Fatalf("PUT 45m: status %d, want 200", code)
	}
	if claimsCfg.NoEvidenceReleaseS != 2700 {
		t.Fatalf("no_evidence_release_s = %d after saving 45m, want 2700", claimsCfg.NoEvidenceReleaseS)
	}
	if got := hub.claimNoEvidenceWindow(); got != 45*time.Minute {
		t.Fatalf("the release rule uses %s after saving 45m, want 45m0s", got)
	}
	if v := get().Features; v.Value != "45m0s" || v.Default != "30m0s" {
		t.Fatalf("features response = %+v, want 45m0s with default 30m0s", v)
	}

	for _, bad := range []string{"-10m", "4m59s", "24h1s", "soon", "45"} {
		if code := put(bad); code != http.StatusBadRequest {
			t.Fatalf("PUT %q: status %d, want 400", bad, code)
		}
		if claimsCfg.NoEvidenceReleaseS != 2700 {
			t.Fatalf("a refused PUT %q changed no_evidence_release_s to %d", bad, claimsCfg.NoEvidenceReleaseS)
		}
	}

	if code := put(" OFF "); code != http.StatusOK || claimsCfg.NoEvidenceReleaseS != -1 {
		t.Fatalf("PUT off: status %d, no_evidence_release_s = %d, want 200 and -1", code, claimsCfg.NoEvidenceReleaseS)
	}
	if got := hub.claimNoEvidenceWindow(); got != 0 {
		t.Fatalf("the release rule uses %s after off, want 0s", got)
	}
	if v := get().Features; v.Value != "off" {
		t.Fatalf("features response after off = %+v, want off", v)
	}

	if code := put(""); code != http.StatusOK || claimsCfg.NoEvidenceReleaseS != 0 {
		t.Fatalf("PUT blank: status %d, no_evidence_release_s = %d, want 200 and 0", code, claimsCfg.NoEvidenceReleaseS)
	}
	if v := get().Features; v.Value != "" {
		t.Fatalf("features response after blank = %+v, want an empty value", v)
	}
}

// The Features tab has the control, and the settings search finds it.
func TestNoEvidenceReleaseHasAFeaturesControl(t *testing.T) {
	raw, err := staticFS.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	features := extractJSFunction(t, html, "renderGovFeatures")
	for _, want := range []string{
		"yamlHint('governor.claims.no_evidence_release_s')",
		`data-arg1="claimsNoEvidenceRelease" data-arg-types="s,s,s"`,
	} {
		if !strings.Contains(features, want) {
			t.Fatalf("the Features tab has no control for governor.claims.no_evidence_release_s (missing %s)", want)
		}
	}
	if !strings.Contains(html, "key: 'governor.claims.no_evidence_release_s'") {
		t.Fatal("the settings search has no entry for governor.claims.no_evidence_release_s")
	}
}
