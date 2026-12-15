package dashboard

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/dashboard/linuxwidget"
	"github.com/hivecommons/hive/pkg/dashboard/ubersichtwidget"
)

// GET /api/widget/export?widget=<name>: one named widget per host. The
// macOS path answers one Übersicht file; the Linux path answers one package
// and one key. Both resolve names against the packages' shipped allowlists,
// never a list of their own.

func TestWidgetExportNamedWidgets(t *testing.T) {
	names := ubersichtwidget.Names()
	if len(names) == 0 {
		t.Fatal("ubersichtwidget.Names() is empty")
	}
	for _, name := range names {
		s := serverWithWidgetToken(t)
		rec, body := widgetExportGet(s, "?widget="+name+"&skin=hive/nord", true)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: export = %d: %s", name, rec.Code, rec.Body.String())
		}
		files, _ := body["files"].([]any)
		if len(files) != 1 {
			t.Fatalf("%s: files = %v, want exactly one", name, body["files"])
		}
		file := files[0].(map[string]any)
		wantName := name + ".widget/" + name + ".widget.jsx"
		if file["name"] != wantName {
			t.Errorf("%s: file name = %v, want %s", name, file["name"], wantName)
		}
		contents, _ := file["contents"].(string)
		token, _ := body["token"].(string)
		for _, want := range []string{
			`const HIVE_URL = "http://example.com";`,
			`const WIDGET_TOKEN = "` + token + `";`,
			`const SKIN_MODE = "hive/nord";`,
			ubersichtwidget.DigestLine(name),
		} {
			if !strings.Contains(contents, want) {
				t.Errorf("%s: exported widget missing %q", name, want)
			}
		}
		if name != "hive-status" && strings.Contains(contents, "const PANELS = ") {
			t.Errorf("%s: focused widget gained a PANELS line", name)
		}
	}
}

func TestWidgetExportRejectsUnknownWidget(t *testing.T) {
	s := serverWithWidgetToken(t)
	before, _ := loadWidgetTokenRecord()
	rec, _ := widgetExportGet(s, "?widget=bogus", true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown widget = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	msg, _ := body["error"].(string)
	if !strings.Contains(msg, `unknown widget "bogus"`) {
		t.Errorf("message %q does not name the rejected widget", msg)
	}
	if !strings.Contains(msg, "activity-detail") {
		t.Errorf("message %q does not list the shipped names", msg)
	}
	// A rejected request must not rotate (or create) the widget token.
	after, _ := loadWidgetTokenRecord()
	switch {
	case before == nil && after != nil:
		t.Error("a rejected per-widget export minted a token")
	case before != nil && (after == nil || after.Hash != before.Hash):
		t.Error("a rejected per-widget export rotated the token")
	}
}

func TestWidgetExportWidgetConflictsWithPerPanelAndFocusedPanels(t *testing.T) {
	s := serverWithWidgetToken(t)
	for query, want := range map[string]string{
		"?widget=activity&per_panel=1":   "per_panel cannot be combined with widget",
		"?widget=activity&panels=agents": "panels applies to the combined hive-status widget only",
	} {
		rec, _ := widgetExportGet(s, query, true)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", query, rec.Code)
			continue
		}
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s message = %q, want it to mention %q", query, rec.Body.String(), want)
		}
	}
}

func TestWidgetExportNamedHiveStatusKeepsPanels(t *testing.T) {
	s := serverWithWidgetToken(t)
	rec, body := widgetExportGet(s, "?widget=hive-status&panels=agents", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("hive-status export = %d: %s", rec.Code, rec.Body.String())
	}
	files, _ := body["files"].([]any)
	if len(files) != 1 {
		t.Fatalf("files = %v, want one combined widget", body["files"])
	}
	contents, _ := files[0].(map[string]any)["contents"].(string)
	if !strings.Contains(contents, `const PANELS = ["agents"];`) {
		t.Errorf("hive-status export did not pin panels=agents:\n%s", contents)
	}
}

func TestLinuxWidgetExportWidgetSelector(t *testing.T) {
	for _, target := range []string{"kde", "gnome"} {
		for _, suffix := range []string{"", "&format=zip"} {
			s := serverWithWidgetKeys(t)
			rec, body := linuxExport(t, s, "?target="+target+"&widget=cost"+suffix, true)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s%s: export = %d: %s", target, suffix, rec.Code, rec.Body.String())
			}
			if suffix == "&format=zip" {
				if ct := rec.Header().Get("Content-Type"); ct != "application/zip" {
					t.Errorf("%s: Content-Type = %q", target, ct)
				}
				continue
			}
			if len(body.Widgets) != 1 || body.Widgets[0].Widget != "cost" {
				t.Fatalf("%s: widgets = %+v, want exactly cost", target, body.Widgets)
			}
			w := body.Widgets[0]
			if w.PackageName == "" || len(w.Files) == 0 || w.InstallCommand == "" {
				t.Errorf("%s: incomplete package %+v", target, w)
			}
			for _, f := range w.Files {
				if !strings.HasPrefix(f.Name, w.PackageName+"/") {
					t.Errorf("%s: file %q is not under %q", target, f.Name, w.PackageName)
				}
			}
			if recs, _ := listWidgetKeys(); len(recs) != 1 || recs[0].Widget != "cost" || recs[0].Target != target {
				t.Errorf("%s: keys = %+v, want exactly cost", target, recs)
			}
		}
	}
}

func TestLinuxWidgetExportWidgetSelectorValidation(t *testing.T) {
	s := serverWithWidgetKeys(t)
	before := readFileOrEmpty(widgetKeysPath)
	for query := range map[string]struct{}{
		"?target=kde&widget=bogus":                   {},
		"?target=kde&widget=all":                     {},
		"?target=kde&widget=cost,governor":           {},
		"?target=gnome&widget=cost&widgets=governor": {},
	} {
		rec, _ := linuxExport(t, s, query, true)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400: %s", query, rec.Code, rec.Body.String())
		}
	}
	if after := readFileOrEmpty(widgetKeysPath); after != before {
		t.Fatal("a refused per-widget export must leave the key list unchanged")
	}
}

// TestWidgetAllowlistSharedAcrossHosts pins that both export paths resolve
// widget names against the shipped packages (ubersichtwidget and
// linuxwidget) and that the two sets are identical: the seven widgets are
// downloadable on every supported host, and neither path keeps its own list.
func TestWidgetAllowlistSharedAcrossHosts(t *testing.T) {
	mac := append([]string(nil), ubersichtwidget.Names()...)
	linux := append([]string(nil), linuxwidget.WidgetIDs()...)
	slices.Sort(mac)
	slices.Sort(linux)
	if !slices.Equal(mac, linux) {
		t.Fatalf("macOS widgets %v and Linux widgets %v disagree", mac, linux)
	}
}
