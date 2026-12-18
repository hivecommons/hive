package dashboard

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

func TestSkinLayoutCompilesDefaultToIdentity(t *testing.T) {
	s := govServer(t)
	s.deps.Config.Dashboard.Theme = "nord"
	rec := doGet(s, "/api/skin/layout")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/skin/layout = %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Skin struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"skin"`
		LockLayout bool `json:"lock_layout"`
		Snapshot   struct {
			V      int `json:"v"`
			Layout struct {
				Main []string `json:"main"`
			} `json:"layout"`
			Hidden    map[string]bool `json:"hidden"`
			Collapsed map[string]bool `json:"collapsed"`
		} `json:"snapshot"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.Skin.ID != "hive/nord" {
		t.Fatalf("skin id = %q", payload.Skin.ID)
	}
	// A theme preset carries no layout, so the default compile is the
	// identity snapshot: template order, nothing moved (gate G1).
	if len(payload.Snapshot.Layout.Main) != len(skin.SectionTemplate) {
		t.Fatalf("identity snapshot must keep the template order (%d sections), got %d",
			len(skin.SectionTemplate), len(payload.Snapshot.Layout.Main))
	}
	if len(payload.Snapshot.Hidden) != 0 || len(payload.Snapshot.Collapsed) != 0 {
		t.Fatalf("identity snapshot must hide and collapse nothing: %+v", payload.Snapshot)
	}
	if payload.LockLayout {
		t.Fatal("lock_layout defaults to false")
	}
}

func TestSkinLayoutAppliesLayoutsAndPolicy(t *testing.T) {
	s := libraryServer(t)
	s.deps.Config.Dashboard.Skins.LockLayout = true
	// Import a skin with a spoke layout through the library so the endpoint
	// resolves it end to end.
	doc := librarySkin("clubanderson/honey-amp", "1.2.0", "nord")
	doc.Spec.Layouts = skin.Layouts{
		"spoke": {
			"base": skin.Layout{
				Order:   []string{"overview-section", "agents-section", "runs-section", "repos-section"},
				Hide:    []string{"cost-panel"},
				Spans:   map[string]string{"agents-section": "half", "runs-section": "half", "repos-section": "half"},
				Regions: map[string][]string{"aside": {"token-panel"}},
				Widgets: map[string]skin.Widget{"throughput.trend": {Chart: "bars"}},
			},
			"phone": skin.Layout{
				Order: []string{"overview-section"},
				Only:  true,
			},
		},
	}
	rec := postSkin(t, s, "/api/skins/import", doc, true)
	if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
		t.Fatalf("import skin = %d: %s", rec.Code, rec.Body.String())
	}

	rec = doGet(s, "/api/skin/layout?skin=clubanderson/honey-amp&surface=spoke")
	if rec.Code != http.StatusOK {
		t.Fatalf("layout for imported skin = %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		LockLayout bool `json:"lock_layout"`
		Snapshot   skin.LayoutSnapshot
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !payload.LockLayout {
		t.Fatal("lock_layout policy must come through")
	}
	snap := payload.Snapshot
	if snap.Layout.Main[0] != "overview-section" || snap.Layout.Main[1] != "agents-section" {
		t.Fatalf("order = %v", snap.Layout.Main)
	}
	if !snap.Hidden["cost-panel"] {
		t.Fatalf("cost-panel must be hidden: %v", snap.Hidden)
	}
	// agents-section is reserved full width whatever the skin asks, while an
	// explicit span on a non-reserved id still applies when its row is filled
	// (runs + repos are two halves; a lone half would be promoted).
	if snap.Spans["agents-section"] != "full" {
		t.Fatalf("agents-section span = %q, want full (reserved width): %v", snap.Spans["agents-section"], snap.Spans)
	}
	if snap.Spans["runs-section"] != "half" || snap.Spans["repos-section"] != "half" {
		t.Fatalf("explicit half spans on non-reserved ids = %v, want half/half", snap.Spans)
	}
	if len(snap.Regions["aside"]) != 1 || snap.Regions["aside"][0] != "token-panel" {
		t.Fatalf("regions = %v", snap.Regions)
	}
	if snap.Widgets["throughput.trend"].Chart != "bars" {
		t.Fatalf("widgets = %v", snap.Widgets)
	}

	// The phone block overlays base: only the listed section shows.
	rec = doGet(s, "/api/skin/layout?skin=clubanderson/honey-amp&surface=spoke&ff=phone")
	_ = json.Unmarshal(rec.Body.Bytes(), &payload)
	if !payload.Snapshot.Only || payload.Snapshot.Hidden["repos-section"] != true || payload.Snapshot.Hidden["overview-section"] {
		t.Fatalf("phone snapshot must be only:true with unlisted sections hidden: %+v", payload.Snapshot)
	}

	// An unknown form factor falls back to base instead of failing.
	rec = doGet(s, "/api/skin/layout?skin=clubanderson/honey-amp&ff=watch")
	if rec.Code != http.StatusOK {
		t.Fatalf("unknown ff must fall back to base, got %d", rec.Code)
	}

	// Safe mode compiles the safe built-in, and an unknown skin 404s.
	rec = doGet(s, "/api/skin/layout?skin=off")
	if rec.Code != http.StatusOK {
		t.Fatalf("safe mode layout = %d", rec.Code)
	}
	rec = doGet(s, "/api/skin/layout?skin=no-such-owner/no-such-skin")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown skin must 404, got %d", rec.Code)
	}
}

func TestSkinLayoutRouteIsPublic(t *testing.T) {
	s := govServer(t)
	if rec := doGet(s, "/api/skin/layout"); rec.Code != http.StatusOK {
		t.Fatalf("public GET /api/skin/layout = %d", rec.Code)
	}
}

func TestSkinsListCarriesLockLayout(t *testing.T) {
	s := govServer(t)
	s.deps.Config.Dashboard.Skins.LockLayout = true
	rec := doGet(s, "/api/skins")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/skins = %d", rec.Code)
	}
	var payload struct {
		LockLayout bool `json:"lock_layout"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !payload.LockLayout {
		t.Fatal("/api/skins must carry lock_layout: true")
	}
}
