package dashboard

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
)

// GET /api/widget/export?target=kde|gnome (#23679): Linux widget packages
// with one named key each.

type linuxExportResponse struct {
	OK       bool   `json:"ok"`
	Target   string `json:"target"`
	HiveURL  string `json:"hiveUrl"`
	Skin     string `json:"skin"`
	KeysUsed int    `json:"keysUsed"`
	KeysMax  int    `json:"keysMax"`
	Widgets  []struct {
		Widget         string             `json:"widget"`
		KeyID          string             `json:"keyId"`
		KeyName        string             `json:"keyName"`
		Token          string             `json:"token"`
		PackageName    string             `json:"packageName"`
		PackageID      string             `json:"packageId"`
		Files          []widgetExportFile `json:"files"`
		InstallCommand string             `json:"installCommand"`
	} `json:"widgets"`
}

func linuxExport(t *testing.T, s *Server, query string, owner bool) (*httptest.ResponseRecorder, linuxExportResponse) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/widget/export"+query, nil)
	req.Host = "hive.example.test"
	if owner {
		markOwnerRequest(req)
	}
	s.handleWidgetExport(rec, req)
	var body linuxExportResponse
	if rec.Code == http.StatusOK && strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode export: %v", err)
		}
	}
	return rec, body
}

func readFileOrEmpty(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

func TestLinuxWidgetExportRequiresOwnerAndCreatesNoKeyOtherwise(t *testing.T) {
	s := serverWithWidgetKeys(t)
	for _, target := range []string{"kde", "gnome"} {
		for _, role := range []string{"", "read", "readwrite"} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/widget/export?target="+target, nil)
			if role != "" {
				req.Header.Set("X-Hive-Role", role)
			}
			s.handleWidgetExport(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s role %q = %d, want 403", target, role, rec.Code)
			}
		}
	}
	if n, _ := widgetKeyCount(); n != 0 {
		t.Fatalf("a refused export created %d keys", n)
	}
}

func TestLinuxWidgetExportValidatesBeforeCreatingKeys(t *testing.T) {
	s := serverWithWidgetKeys(t)
	createTestWidgetKeys(t, 1, "kde")
	before := readFileOrEmpty(widgetKeysPath)
	for query, want := range map[string]int{
		"?target=kde&widgets=bogus":                                        http.StatusBadRequest,
		"?target=kde&widgets=,":                                            http.StatusBadRequest,
		"?target=gnome&skin=hive/no-such":                                  http.StatusNotFound,
		"?target=kde&format=tar":                                           http.StatusBadRequest,
		"?target=kde&format=zip":                                           http.StatusBadRequest,
		"?target=kde&widgets=cost,governor&format=zip":                     http.StatusBadRequest,
		"?target=kde&name=" + strings.Repeat("x", maxWidgetKeyNameRunes+1): http.StatusBadRequest,
		"?target=kde&name=a%0Ab":                                           http.StatusBadRequest,
		"?target=windows":                                                  http.StatusBadRequest,
	} {
		rec, _ := linuxExport(t, s, query, true)
		if rec.Code != want {
			t.Errorf("%s = %d, want %d: %s", query, rec.Code, want, rec.Body.String())
		}
	}
	if after := readFileOrEmpty(widgetKeysPath); after != before {
		t.Fatal("a refused export must leave the key list unchanged")
	}
}

func TestLinuxWidgetExportRefusesPastTheKeyCap(t *testing.T) {
	s := serverWithWidgetKeys(t)
	createTestWidgetKeys(t, maxWidgetKeys-2, "kde")
	before := readFileOrEmpty(widgetKeysPath)
	rec, _ := linuxExport(t, s, "?target=kde&widgets=cost,governor,activity", true)
	if rec.Code != http.StatusConflict {
		t.Fatalf("export past the cap = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "revoke an unused key") {
		t.Errorf("cap message = %s, want it to say to revoke an unused key", rec.Body.String())
	}
	if after := readFileOrEmpty(widgetKeysPath); after != before {
		t.Fatal("a refused export must leave the key list unchanged")
	}
	// Exactly up to the cap is fine.
	rec, body := linuxExport(t, s, "?target=kde&widgets=cost,governor", true)
	if rec.Code != http.StatusOK || body.KeysUsed != maxWidgetKeys || body.KeysMax != maxWidgetKeys {
		t.Fatalf("export to the cap = %d used=%d max=%d", rec.Code, body.KeysUsed, body.KeysMax)
	}
}

func TestLinuxWidgetExportDeliversTheSelectedWidgets(t *testing.T) {
	for _, target := range []string{"kde", "gnome"} {
		s := serverWithWidgetKeys(t)
		h := s.Handler()
		legacy := mintWidgetTokenAsOwner(t, s)["token"].(string)

		rec, body := linuxExport(t, s, "?target="+target+"&widgets=governor,cost,cost&skin=hive/nord&name=Desk", true)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s export = %d: %s", target, rec.Code, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("Cache-Control = %q", cc)
		}
		if body.Target != target || body.Skin != "hive/nord" || body.HiveURL != "http://hive.example.test" {
			t.Errorf("%s export header = %+v", target, body)
		}
		if len(body.Widgets) != 2 || body.Widgets[0].Widget != "cost" || body.Widgets[1].Widget != "governor" {
			t.Fatalf("%s widgets = %+v, want exactly cost and governor", target, body.Widgets)
		}
		for _, wgt := range body.Widgets {
			if wgt.KeyName != "Desk · "+wgt.Widget {
				t.Errorf("key name = %q", wgt.KeyName)
			}
			if !strings.HasPrefix(wgt.Token, widgetKeyPrefix) {
				t.Errorf("token = %q", wgt.Token)
			}
			// Each returned key authenticates a panel read.
			if code := widgetGet(h, widgetCostPath, wgt.Token); code != http.StatusOK {
				t.Errorf("%s key for %s = %d, want 200", target, wgt.Widget, code)
			}
			var cfg string
			for _, f := range wgt.Files {
				if strings.HasSuffix(f.Name, "/config.js") {
					cfg = f.Contents
				}
				if !strings.HasPrefix(f.Name, wgt.PackageName+"/") {
					t.Errorf("file %q is not under the package %q", f.Name, wgt.PackageName)
				}
			}
			for _, want := range []string{`"http://hive.example.test"`, `"hive/nord"`, `"` + wgt.Token + `"`, `"` + wgt.Widget + `"`} {
				if !strings.Contains(cfg, want) {
					t.Errorf("%s %s config.js missing %s:\n%s", target, wgt.Widget, want, cfg)
				}
			}
			if strings.Count(wgt.InstallCommand, "\n") != 0 || !strings.Contains(wgt.InstallCommand, "base64 -d") {
				t.Errorf("install command is not one self-contained line: %.80q", wgt.InstallCommand)
			}
		}
		// The macOS/iPhone token is untouched by a Linux export.
		if code := widgetGet(h, widgetSummaryPath, legacy); code != http.StatusOK {
			t.Errorf("legacy token after a %s export = %d, want 200", target, code)
		}
		recs, _ := listWidgetKeys()
		if len(recs) != 2 {
			t.Fatalf("%s export stored %d keys, want 2", target, len(recs))
		}
		for _, r := range recs {
			if r.Target != target {
				t.Errorf("key target = %q, want %q", r.Target, target)
			}
		}
	}
}

func TestLinuxWidgetExportDefaultsToAllWidgetsAndFollow(t *testing.T) {
	s := serverWithWidgetKeys(t)
	rec, body := linuxExport(t, s, "?target=gnome", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("export = %d: %s", rec.Code, rec.Body.String())
	}
	if len(body.Widgets) != 7 || body.Skin != "follow" {
		t.Fatalf("default export = %d widgets, skin %q", len(body.Widgets), body.Skin)
	}
	for _, w := range body.Widgets {
		if w.KeyName != "GNOME · "+w.Widget {
			t.Errorf("default key name = %q", w.KeyName)
		}
		if w.PackageID != "hive-ha8ac8057f5fd7280-"+w.Widget+"@hivecommons.org" {
			t.Errorf("package id = %q", w.PackageID)
		}
		if !strings.Contains(w.InstallCommand, "gnome-extensions enable "+w.PackageID) {
			t.Errorf("GNOME install command does not enable %s", w.PackageID)
		}
	}
}

func TestLinuxWidgetExportUsesCanonicalOriginForPackageID(t *testing.T) {
	s := serverWithWidgetKeys(t)
	exportID := func(label string) string {
		t.Helper()
		rec, body := linuxExport(t, s, "?target=gnome&widget=cost&label="+label, true)
		if rec.Code != http.StatusOK || len(body.Widgets) != 1 {
			t.Fatalf("export = %d: %s", rec.Code, rec.Body.String())
		}
		return body.Widgets[0].PackageID
	}

	s.deps.Config.Hub.DashboardURL = "https://first.example.test"
	first := exportID("Team")
	s.deps.Config.Dashboard.PublicURL = "https://second.example.test"
	second := exportID("Team")
	if first != "hive-h55ef20f6d7a9983b-cost@hivecommons.org" || second != "hive-h8bb66d4528abfcea-cost@hivecommons.org" {
		t.Fatalf("expected IDs from hub.dashboard_url and dashboard.public_url, got %q and %q", first, second)
	}
	if renamed := exportID("Renamed"); renamed != second {
		t.Fatalf("renaming the label changed package ID %q to %q", second, renamed)
	}
}

var installB64 = regexp.MustCompile(`printf '%s' '([A-Za-z0-9+/=]+)'`)

func TestLinuxWidgetExportZipMatchesTheTextView(t *testing.T) {
	for target, ext := range map[string]string{"kde": ".plasmoid", "gnome": ".zip"} {
		s := serverWithWidgetKeys(t)
		rec, _ := linuxExport(t, s, "?target="+target+"&widgets=cost&format=zip", true)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s zip = %d: %s", target, rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/zip" {
			t.Errorf("Content-Type = %q", ct)
		}
		cd := rec.Header().Get("Content-Disposition")
		if !strings.HasPrefix(cd, "attachment;") || !strings.Contains(cd, ext+`"`) {
			t.Errorf("Content-Disposition = %q, want an attachment ending %s", cd, ext)
		}
		zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
		if err != nil {
			t.Fatalf("%s: archive does not open: %v", target, err)
		}
		files := map[string]string{}
		for _, f := range zr.File {
			rc, _ := f.Open()
			b, _ := io.ReadAll(rc)
			rc.Close()
			files[f.Name] = string(b)
		}
		if _, ok := files["metadata.json"]; !ok {
			t.Errorf("%s: metadata.json must be at the archive root", target)
		}
		recs, _ := listWidgetKeys()
		if len(recs) != 1 {
			t.Fatalf("%s zip created %d keys, want 1", target, len(recs))
		}

		// The JSON view of the same widget carries the same file set, and its
		// install command decodes to an archive with the same layout.
		rec2, body := linuxExport(t, s, "?target="+target+"&widgets=cost", true)
		if rec2.Code != http.StatusOK || len(body.Widgets) != 1 {
			t.Fatalf("%s json = %d", target, rec2.Code)
		}
		w := body.Widgets[0]
		if len(w.Files) != len(files) {
			t.Errorf("%s: text view has %d files, archive %d", target, len(w.Files), len(files))
		}
		for _, f := range w.Files {
			name := strings.TrimPrefix(f.Name, w.PackageName+"/")
			got, ok := files[name]
			if !ok {
				t.Errorf("%s: %s is in the text view but not the archive", target, name)
				continue
			}
			if !strings.HasSuffix(name, "config.js") && got != f.Contents {
				t.Errorf("%s: %s differs between archive and text view", target, name)
			}
		}
		m := installB64.FindStringSubmatch(w.InstallCommand)
		if m == nil {
			t.Fatalf("%s: install command carries no archive", target)
		}
		raw, err := base64.StdEncoding.DecodeString(m[1])
		if err != nil {
			t.Fatal(err)
		}
		zr2, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
		if err != nil {
			t.Fatalf("%s: install command archive does not open: %v", target, err)
		}
		if len(zr2.File) != len(w.Files) {
			t.Errorf("%s: install archive has %d files, text view %d", target, len(zr2.File), len(w.Files))
		}
	}
}

func TestWidgetExportWithoutTargetStillRotatesTheMacOSToken(t *testing.T) {
	s := serverWithWidgetKeys(t)
	keys := createTestWidgetKeys(t, 2, "kde")
	for _, query := range []string{"", "?target=ubersicht"} {
		first := mintWidgetTokenAsOwner(t, s)["token"].(string)
		rec, body := widgetExportGet(s, query, true)
		if rec.Code != http.StatusOK {
			t.Fatalf("macOS export %q = %d", query, rec.Code)
		}
		if body["rotated"] != true || validWidgetToken(first) {
			t.Errorf("macOS export %q must still rotate the single widget token", query)
		}
		files, _ := body["files"].([]any)
		if len(files) != 1 || files[0].(map[string]any)["name"] != "hive-status.widget/hive-status.widget.jsx" {
			t.Errorf("macOS export %q files = %v", query, body["files"])
		}
	}
	// ...and never touches the Linux keys.
	h := s.Handler()
	for _, k := range keys {
		if code := widgetGet(h, widgetCostPath, k.Token); code != http.StatusOK {
			t.Errorf("Linux key after a macOS export = %d, want 200", code)
		}
	}
	if n, _ := widgetKeyCount(); n != 2 {
		t.Errorf("macOS export changed the Linux key count to %d", n)
	}
}
