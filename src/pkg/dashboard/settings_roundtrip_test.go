package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	spoke "github.com/hivecommons/hive/pkg/hub/spoke"
)

// Settings round trip (hivecommons/hive#27678).
//
// The owner turned a Settings switch on, saw "Configuration saved", and found
// it off when Settings was opened again. These tests hold every switch the
// Settings page renders to one rule: a save either reaches the config file
// the hive boots from, or it is answered as an error.
//
// The table is not written by hand. It is read from the page's own sources
// (static-src/js): every control that carries data-action="toggleConfigSwitch"
// with a literal data-section and data-key is one row, sent to the endpoint
// the footer Save sends that section to. A switch added to the page later is
// covered without touching this file.

// settingsSwitch is one switch of the Settings page.
type settingsSwitch struct {
	file    string // source module it is rendered by
	section string // data-section: the dirty section the footer Save sends
	key     string // data-key: the field inside that section
	// absentOn is how the page draws the switch when its read does not carry
	// the key: on for a control written "x !== false", off for "x ? 'on'".
	// A boolean left out of the read (omitempty) is drawn by this rule.
	absentOn bool
	// readKey is the property the control's own expression reads when that
	// is not the key it saves ("f.customersAvatars" drawn, saved as
	// "customersAvatarsEnabled"); "" when the expression names no property.
	readKey string
}

func (sw settingsSwitch) String() string { return sw.section + "." + sw.key }

// settingsSwitchReadPattern takes the first property a control's "on"
// expression reads: ${f.customersAvatars ? 'on' : ”} gives customersAvatars.
var settingsSwitchReadPattern = regexp.MustCompile(`config-toggle-switch \$\{\(*\s*[A-Za-z_]+\.([A-Za-z_0-9]+)\s*(?:\?|===|!==|\))`)

var settingsSwitchPattern = regexp.MustCompile(`data-action="toggleConfigSwitch"[^>]*?data-section="([^"$]+)"[^>]*?data-key="([^"$]+)"`)

// settingsAgentModules are the modules that render the per-agent dialog; a
// switch found there saves to /api/config/agent/<name>/<section>.
var settingsAgentModules = map[string]bool{"config-agent.js": true}

// settingsSwitchesFromSource lists the switches of the Settings page, from
// its sources, sorted and without duplicates.
func settingsSwitchesFromSource(t *testing.T) []settingsSwitch {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("static-src", "js", "*.js"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no dashboard sources found under static-src/js: %v", err)
	}
	seen := map[string]bool{}
	var out []settingsSwitch
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		text := string(data)
		for _, loc := range settingsSwitchPattern.FindAllStringSubmatchIndex(text, -1) {
			m := []string{"", text[loc[2]:loc[3]], text[loc[4]:loc[5]]}
			// The element's opening tag up to the match holds the expression
			// that decides its "on" class.
			tag := text[strings.LastIndex(text[:loc[0]], "<")+1 : loc[0]]
			sw := settingsSwitch{file: filepath.Base(f), section: m[1], key: m[2],
				absentOn: strings.Contains(tag, "!== false") || strings.Contains(tag, "=== false ? ''")}
			if read := settingsSwitchReadPattern.FindStringSubmatch(tag); read != nil && read[1] != sw.key {
				sw.readKey = read[1]
			}
			id := fmt.Sprintf("%v/%s", settingsAgentModules[sw.file], sw)
			if seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, sw)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].section != out[j].section {
			return out[i].section < out[j].section
		}
		return out[i].key < out[j].key
	})
	return out
}

const settingsTestAgent = "scanner"

// settingsRoute is where the footer Save sends one section, and where the
// page reads it back: readPath's JSON, then the holder object inside it.
type settingsRoute struct {
	method   string
	path     string
	readPath string
	holder   string
	// wrap is the dotted path the value is nested under, in the request
	// body and in the holder ("" when the key sits directly in the section).
	wrap string
}

// settingsTopLevelSections are the sections with their own endpoint, as in
// saveConfig (linear-repos-save.js). Every other section goes to
// /api/config/governor/<section>.
var settingsTopLevelSections = map[string]settingsRoute{
	"auto-merge":         {http.MethodPut, "/api/config/auto-merge", "/api/config/governor", "auto_merge", ""},
	"merge-train":        {http.MethodPut, "/api/config/auto-merge", "/api/config/governor", "auto_merge", "merge_train"},
	"native-queue":       {http.MethodPut, "/api/config/auto-merge", "/api/config/governor", "auto_merge", "native_merge_queue"},
	"train-pull-request": {http.MethodPut, "/api/config/auto-merge", "/api/config/governor", "auto_merge", "train_pull_request"},
	"merge-train-stack":  {http.MethodPut, "/api/config/auto-merge", "/api/config/governor", "auto_merge", "merge_train.stack"},
	"code-scanning":      {http.MethodPut, "/api/config/code-scanning", "/api/config/governor", "code_scanning", ""},
	"decisions-delegate": {http.MethodPut, "/api/config/decisions/delegate", "/api/config/governor", "decisions_delegate", ""},
	"review":             {http.MethodPut, "/api/config/review", "/api/config/governor", "review", ""},
	"dashboard":          {http.MethodPut, "/api/config/dashboard", "/api/config/governor", "dashboard", ""},
	"dashboard-sessions": {http.MethodPut, "/api/config/dashboard", "/api/config/governor", "dashboard", "sessions"},
	"scanner":            {http.MethodPut, "/api/config/scanner", "/api/config/governor", "scanner", ""},
	"backends":           {http.MethodPut, "/api/config/backends", "/api/config/governor", "backends", ""},
	"classifier":         {http.MethodPut, "/api/config/classifier", "/api/config/governor", "classifier", ""},
	"convergence":        {http.MethodPut, "/api/config/convergence", "/api/config/governor", "convergence", ""},
	"governor":           {http.MethodPatch, "/api/config/governor", "/api/config/governor", "", ""},
}

func settingsRouteFor(sw settingsSwitch) settingsRoute {
	if settingsAgentModules[sw.file] {
		return settingsRoute{http.MethodPut, "/api/config/agent/" + settingsTestAgent + "/" + sw.section, "/api/config/agent/" + settingsTestAgent, sw.section, ""}
	}
	if r, ok := settingsTopLevelSections[sw.section]; ok {
		return r
	}
	return settingsRoute{http.MethodPut, "/api/config/governor/" + sw.section, "/api/config/governor", strings.ReplaceAll(sw.section, "-", "_"), ""}
}

// settingsGuarded sends a request the way the dashboard does: through the
// security-headers layer, which is where the settings write guard sits.
func settingsGuarded(s *Server, method, path string, body any) *httptest.ResponseRecorder {
	var b bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&b).Encode(body)
	}
	req := httptest.NewRequest(method, path, &b)
	req.Header.Set("Content-Type", "application/json")
	markOwnerRequest(req)
	rec := httptest.NewRecorder()
	s.securityHeaders(s.mux).ServeHTTP(rec, req)
	return rec
}

// settingsServer is a full server whose config is saved to a temp file and
// whose request context outlives a long table.
func settingsServer(t *testing.T) *Server {
	t.Helper()
	s := newFullServer(t)
	s.deps.Ctx = context.Background()
	// A config that went through Load always has a hub URL (the default is
	// filled in). The test config is a literal, and an empty hub.url in the
	// saved file would make the next load take the "no hub configured"
	// branch, which also resets hub.is_public.
	s.deps.Config.Hub.URL = "https://hub.example.test"
	// The test config is a literal. A running hive's config has been through
	// Load, which fills defaults in; without that a field set back to its
	// (empty) literal value would look lost when the next load fills the
	// default. So the server starts from its own config, saved and loaded.
	if err := s.deps.Config.Save(); err != nil {
		t.Fatalf("save the starting config: %v", err)
	}
	loaded, err := config.Load(s.deps.Config.SourcePath)
	if err != nil {
		t.Fatalf("load the starting config: %v", err)
	}
	// The contributor hub's background loops read the config without a lock
	// while a handler writes it. These tests write settings in a tight loop
	// and, for the boot reader, replace the whole config between reads, so
	// the loops are stopped first.
	s.CloseContributeHub()
	s.deps.Config = loaded
	return s
}

// settingsBootReader is a server used only to read a config loaded from
// disk.
func settingsBootReader(t *testing.T) *Server {
	t.Helper()
	return settingsServer(t)
}

// settingsShown is what the page would draw for the switch: its value in
// the page's read, or the control's own rule when the read leaves the key
// out. ok is false when the read itself failed or holds something that is
// not a boolean under that key.
func settingsShown(s *Server, route settingsRoute, sw settingsSwitch) (val, ok bool) {
	val, present, ok := settingsReadBool(s, route, sw.key)
	if ok && !present && sw.readKey != "" {
		val, present, ok = settingsReadBool(s, route, sw.readKey)
	}
	if ok && !present {
		return sw.absentOn, true
	}
	return val, ok
}

// settingsReadBool reads the switch's value from what the page reads.
// present is false when the holder exists and does not carry the key.
func settingsReadBool(s *Server, route settingsRoute, key string) (val, present, ok bool) {
	rec := settingsGuarded(s, http.MethodGet, route.readPath, nil)
	if rec.Code != http.StatusOK {
		return false, false, false
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		return false, false, false
	}
	holder := doc
	for _, step := range append([]string{route.holder}, strings.Split(route.wrap, ".")...) {
		if step == "" {
			continue
		}
		next, isObj := holder[step].(map[string]any)
		if !isObj {
			return false, false, false
		}
		holder = next
	}
	raw, present := holder[key]
	if !present || raw == nil {
		return false, false, true
	}
	val, ok = raw.(bool)
	return val, ok, ok
}

func settingsBody(route settingsRoute, key string, val bool) map[string]any {
	body := map[string]any{key: val}
	if route.wrap == "" {
		return body
	}
	steps := strings.Split(route.wrap, ".")
	for i := len(steps) - 1; i >= 0; i-- {
		body = map[string]any{steps[i]: body}
	}
	return body
}

// settingsBootServer is a second server reading the config as the next boot
// would: loaded from the file the first one saved to.
func settingsBootServer(t *testing.T, boot *Server, saved *Server) error {
	t.Helper()
	loaded, err := config.Load(saved.deps.Config.SourcePath)
	if err != nil {
		return err
	}
	boot.deps.Config = loaded
	return nil
}

// settingsSwitchOutcome is how one switch fared.
type settingsSwitchOutcome int

const (
	settingsSwitchRoundTrips settingsSwitchOutcome = iota
	// settingsSwitchUnreadable: the page's read does not carry the key as a
	// boolean under the name it is saved by, so the page cannot be shown the
	// stored value by that name.
	settingsSwitchUnreadable
	// settingsSwitchRefused: the save was answered with an error. That is an
	// honest answer; the page shows it as "Not saved".
	settingsSwitchRefused
)

// settingsSwitchesNotRoundTripped is the complete list of switches this
// table does not carry through a round trip, each with the reason. A switch
// that stops round-tripping, or a new one that never did, fails
// TestSettingsSwitchesRoundTrip until it is fixed or listed here; an entry
// that no longer applies fails it too, so the list cannot go stale.
var settingsSwitchesNotRoundTripped = map[string]string{
	"agent:general.sandboxEnabled":       "refused with a reason until a sandbox image is configured; the page shows the refusal",
	"dashboard.github_sign_in":           "refused with a reason while the hive has no hub sign-in link: turning it off would lock everyone out",
	"features.rossoctlEnabled":           "refused with a reason until rossoctl.control_url is set in the same save",
	"native-queue.enabled":               "refused with a reason until repositories and base pairs are sent in the same save",
	"decisions-delegate.llm_enabled":     "the page does not send this key: decisionsDelegateSaveBody turns it into llm.enabled, and the handler refuses any other field by name",
	"labels.stage_enabled":               "drawn from governor.labels.stage in another block of the settings read, not from a labels object: this table cannot read it back by name",
	"labels.stage_adoption_enabled":      "as labels.stage_enabled",
	"labels.stage_nudge_enabled":         "as labels.stage_enabled",
	"labels.stage_stalled_require_quiet": "as labels.stage_enabled",
}

// roundTripSettingsSwitch flips one switch through the page's save path and
// checks it at every step. A returned problem is a broken promise: the save
// answered 2xx and the value is not what was sent.
func roundTripSettingsSwitch(t *testing.T, s, boot *Server, sw settingsSwitch) (outcome settingsSwitchOutcome, detail string, problems []string) {
	t.Helper()
	route := settingsRouteFor(sw)
	start, ok := settingsShown(s, route, sw)
	if !ok {
		return settingsSwitchUnreadable, "GET " + route.readPath + " has no " + route.holder + " object, or " + sw.key + " in it is not a boolean", nil
	}
	// Away from the starting value, then back to it. The second leg is the
	// one a key dropped by omitempty fails: true to false, or a value back
	// to its default.
	for i, want := range []bool{!start, start} {
		leg := []string{"changed", "set back"}[i]
		rec := settingsGuarded(s, route.method, route.path, settingsBody(route, sw.key, want))
		if rec.Code < http.StatusOK || rec.Code >= http.StatusMultipleChoices {
			if i == 0 {
				return settingsSwitchRefused, fmt.Sprintf("%s %s answered %d: %s", route.method, route.path, rec.Code, strings.TrimSpace(rec.Body.String())), nil
			}
			problems = append(problems, fmt.Sprintf("%s: could be %s to %v but not back: %s %s answered %d: %s", sw, "changed", !start, route.method, route.path, rec.Code, strings.TrimSpace(rec.Body.String())))
			return settingsSwitchRoundTrips, "", problems
		}
		if unapplied := rec.Header().Get(settingsUnappliedHeader); unapplied != "" {
			problems = append(problems, fmt.Sprintf("%s (%s): the handler does not know the field the page sends (unapplied: %s)", sw, leg, unapplied))
		}
		if got, ok := settingsShown(s, route, sw); !ok || got != want {
			problems = append(problems, fmt.Sprintf("%s (%s): saved %v with a %d answer, the page would show %v", sw, leg, want, rec.Code, got))
			continue
		}
		if err := settingsBootServer(t, boot, s); err != nil {
			problems = append(problems, fmt.Sprintf("%s (%s): the saved config does not load: %v", sw, leg, err))
			continue
		}
		if got, ok := settingsShown(boot, route, sw); !ok || got != want {
			problems = append(problems, fmt.Sprintf("%s (%s): saved %v and read back %v, but a hive booted from the saved file shows %v", sw, leg, want, want, got))
		}
	}
	return settingsSwitchRoundTrips, "", problems
}

func TestSettingsSwitchesRoundTrip(t *testing.T) {
	switches := settingsSwitchesFromSource(t)
	const minSwitches = 60
	if len(switches) < minSwitches {
		t.Fatalf("found %d switches in static-src/js, expected at least %d: the pattern no longer matches the page", len(switches), minSwitches)
	}
	s := settingsServer(t)
	boot := settingsBootReader(t)

	notRoundTripped := map[string]string{}
	var problems []string
	for _, sw := range switches {
		outcome, detail, found := roundTripSettingsSwitch(t, s, boot, sw)
		problems = append(problems, found...)
		id := sw.String()
		if settingsAgentModules[sw.file] {
			id = "agent:" + id
		}
		if outcome != settingsSwitchRoundTrips {
			notRoundTripped[id] = detail
		}
	}
	for _, p := range problems {
		t.Errorf("save answered as saved, value not stored: %s", p)
	}
	for id, detail := range notRoundTripped {
		if _, listed := settingsSwitchesNotRoundTripped[id]; !listed {
			t.Errorf("switch %s is not carried through a round trip and is not listed in settingsSwitchesNotRoundTripped: %s", id, detail)
		}
	}
	for id := range settingsSwitchesNotRoundTripped {
		if _, still := notRoundTripped[id]; !still {
			t.Errorf("switch %s is listed in settingsSwitchesNotRoundTripped but now round-trips (or is gone from the page): remove the entry", id)
		}
	}
	t.Logf("settings switches: %d on the page, %d round-tripped, %d listed as not round-tripped", len(switches), len(switches)-len(notRoundTripped), len(notRoundTripped))
}

// TestSettingsDependencyBotAdoptSurvivesRestart is the owner's report: the
// switch is turned on through the request the page sends, read back through
// the request the page reads, and is still on in a hive booted from the saved
// file. Turning it off again must stick too.
func TestSettingsDependencyBotAdoptSurvivesRestart(t *testing.T) {
	s := settingsServer(t)
	boot := settingsBootReader(t)
	sw := settingsSwitch{file: "config-features.js", section: "auto-merge", key: "dependency_bot_adopt_enabled"}
	outcome, detail, problems := roundTripSettingsSwitch(t, s, boot, sw)
	if outcome != settingsSwitchRoundTrips {
		t.Fatalf("auto_merge.dependency_bot_adopt.enabled was not carried through a round trip: %s", detail)
	}
	for _, p := range problems {
		t.Error(p)
	}
	rec := settingsGuarded(s, http.MethodPut, "/api/config/auto-merge", map[string]any{"dependency_bot_adopt_enabled": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("turning it on: %d %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get(settingsSavedHeader); got != settingsSavedDurable {
		t.Errorf("%s = %q, want %q: the answer must say the save was read back from the boot source", settingsSavedHeader, got, settingsSavedDurable)
	}
	raw, err := os.ReadFile(s.deps.Config.SourcePath)
	if err != nil {
		t.Fatalf("read saved config: %v", err)
	}
	if !regexp.MustCompile(`(?m)^\s+dependency_bot_adopt:\n\s+enabled: true$`).Match(raw) {
		t.Errorf("the saved file does not carry auto_merge.dependency_bot_adopt.enabled: true")
	}
}

// TestSettingsSaveInOneSectionKeepsAnother covers a save that rewrites the
// whole file from a stale copy: a switch saved through one section must
// still be set after a save through another section moments later, in memory
// and in a hive booted from the file.
func TestSettingsSaveInOneSectionKeepsAnother(t *testing.T) {
	s := settingsServer(t)
	boot := settingsBootReader(t)
	first := settingsSwitch{file: "config-features.js", section: "auto-merge", key: "dependency_bot_adopt_enabled"}
	second := settingsSwitch{file: "config-features.js", section: "review", key: "shadow"}
	third := settingsSwitch{file: "config-features.js", section: "features", key: "planMatchEnabled"}
	want := map[string]bool{}
	for _, sw := range []settingsSwitch{first, second, third} {
		route := settingsRouteFor(sw)
		start, ok := settingsShown(s, route, sw)
		if !ok {
			t.Fatalf("%s is not readable from %s", sw, route.readPath)
		}
		want[sw.String()] = !start
		if rec := settingsGuarded(s, route.method, route.path, settingsBody(route, sw.key, !start)); rec.Code != http.StatusOK {
			t.Fatalf("saving %s: %d %s", sw, rec.Code, rec.Body.String())
		}
	}
	if err := settingsBootServer(t, boot, s); err != nil {
		t.Fatalf("the saved config does not load: %v", err)
	}
	for _, sw := range []settingsSwitch{first, second, third} {
		route := settingsRouteFor(sw)
		for name, srv := range map[string]*Server{"the running hive": s, "a hive booted from the saved file": boot} {
			if got, ok := settingsShown(srv, route, sw); !ok || got != want[sw.String()] {
				t.Errorf("%s: %s shows %v after saves in other sections, want %v", sw, name, got, want[sw.String()])
			}
		}
	}
}

// settingsWriteRoutePattern matches the settings write routes that take no
// path parameter: the section endpoints the Settings page saves to.
var settingsWriteRoutePattern = regexp.MustCompile(`"(PUT|PATCH) (/api/config/[^"{]+)"`)

const settingsUnknownField = "zz_not_a_setting"

// settingsRoutesUnknownFieldNotReported is the complete list of settings
// write routes that answer 2xx to a body holding only an unknown field
// without reporting it, each with the reason. Like the switch list above it
// is checked both ways.
var settingsRoutesUnknownFieldNotReported = map[string]string{
	"PUT /api/config/sidebar": "the body is the sidebar layout, a free-form document stored as it is sent: it has no fields to be unknown",
}

// TestSettingsWritesReportUnknownFields sends every settings write route a
// body whose only field no handler knows. The answer must be an error, or
// name the field in the unapplied header: a field name that differs between
// the page and the handler can then never be shown as saved.
func TestSettingsWritesReportUnknownFields(t *testing.T) {
	src, err := os.ReadFile("api.go")
	if err != nil {
		t.Fatalf("read api.go: %v", err)
	}
	seen := map[string]bool{}
	var silent []string
	checked := 0
	for _, m := range settingsWriteRoutePattern.FindAllStringSubmatch(string(src), -1) {
		id := m[1] + " " + m[2]
		if seen[id] {
			continue
		}
		seen[id] = true
		checked++
		// A fresh server per route: an empty update may still reset a list.
		s := settingsServer(t)
		rec := settingsGuarded(s, m[1], m[2], map[string]any{settingsUnknownField: true})
		reported := strings.Contains(rec.Header().Get(settingsUnappliedHeader), settingsUnknownField)
		refused := rec.Code >= http.StatusBadRequest
		if !reported && !refused {
			silent = append(silent, id)
		}
	}
	const minRoutes = 40
	if checked < minRoutes {
		t.Fatalf("found %d settings write routes in api.go, expected at least %d: the pattern no longer matches", checked, minRoutes)
	}
	silentSet := map[string]bool{}
	for _, id := range silent {
		silentSet[id] = true
		if _, listed := settingsRoutesUnknownFieldNotReported[id]; !listed {
			t.Errorf("%s answers 2xx to a body with only the unknown field %q and does not report it", id, settingsUnknownField)
		}
	}
	for id := range settingsRoutesUnknownFieldNotReported {
		if !silentSet[id] {
			t.Errorf("%s is listed in settingsRoutesUnknownFieldNotReported but now reports or refuses the field (or is gone): remove the entry", id)
		}
	}
}

func TestUnknownJSONFields(t *testing.T) {
	type inner struct {
		Enabled *bool `json:"enabled"`
	}
	type embedded struct {
		Shared string `json:"shared"`
	}
	type body struct {
		embedded
		Name    string           `json:"name"`
		Nested  *inner           `json:"nested"`
		List    []inner          `json:"list"`
		ByRepo  map[string]inner `json:"by_repo"`
		Free    map[string]any   `json:"free"`
		Raw     json.RawMessage  `json:"raw"`
		Hidden  string           `json:"-"`
		NoTag   int
		private int
	}
	_ = body{}.private
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"all known", `{"name":"a","nested":{"enabled":true},"shared":"s","NoTag":1}`, nil},
		{"case-insensitive like encoding/json", `{"NAME":"a","notag":2}`, nil},
		{"unknown at the top", `{"name":"a","zz_other":"b"}`, []string{"zz_other"}},
		{"unknown in a nested object", `{"nested":{"enabled":true,"zz_on":true}}`, []string{"nested.zz_on"}},
		{"unknown in a list element", `{"list":[{"enabled":true},{"on":true}]}`, []string{"list.on"}},
		{"unknown in a map value", `{"by_repo":{"o/r":{"on":true}}}`, []string{"by_repo.o/r.on"}},
		{"free-form values accept anything", `{"free":{"x":{"y":1}},"raw":{"z":1}}`, nil},
		{"a field hidden from JSON is unknown", `{"Hidden":"x"}`, []string{"Hidden"}},
		{"not an object", `[1,2]`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var target body
			got := unknownJSONFields([]byte(tc.in), reflect.TypeOf(&target))
			sort.Strings(got)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("unknownJSONFields(%s) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func settingsErrorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("error body is not JSON: %q", rec.Body.String())
	}
	if body.OK || body.Error == "" {
		t.Errorf("error body = %s, want ok=false and a message", rec.Body.String())
	}
	return body.Code
}

// TestSettingsWriteRefusedWhileShuttingDown: an instance that has been told
// to stop must not accept a save, and the page's read says so.
func TestSettingsWriteRefusedWhileShuttingDown(t *testing.T) {
	s := settingsServer(t)
	if st := s.settingsWriteStatus(); !st.Writable {
		t.Fatalf("a running hive reports settings as not writable: %+v", st)
	}
	s.MarkShuttingDown()
	rec := settingsGuarded(s, http.MethodPut, "/api/config/auto-merge", map[string]any{"dependency_bot_adopt_enabled": true})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("save on a stopping instance: %d %s, want 503", rec.Code, rec.Body.String())
	}
	if code := settingsErrorCode(t, rec); code != settingsCodeRestarting {
		t.Errorf("code = %q, want %q", code, settingsCodeRestarting)
	}
	if s.deps.Config.AutoMerge.DependencyBotAdopt.Enabled {
		t.Error("a refused save changed the config in memory")
	}
	st := s.settingsWriteStatus()
	if st.Writable || st.Code != settingsCodeRestarting || st.Message != settingsRestartingMessage {
		t.Errorf("settings_write on a stopping instance = %+v", st)
	}
	// Reads are still served.
	if rec := settingsGuarded(s, http.MethodGet, "/api/config/auto-merge", nil); rec.Code != http.StatusOK {
		t.Errorf("read on a stopping instance: %d", rec.Code)
	}
}

// TestSettingsWriteRefusedWhileAnotherInstanceRuns: during a rolling restart
// two instances share one data directory. The one that sees the other must
// not accept a save.
func TestSettingsWriteRefusedWhileAnotherInstanceRuns(t *testing.T) {
	s := settingsServer(t)
	logPath := filepath.Join(t.TempDir(), "audit.jsonl")
	const me, other = "this-instance", "other-instance"
	s.audit.mu.Lock()
	s.audit.logPath, s.audit.writerID = logPath, me
	s.audit.mu.Unlock()
	now := time.Now()

	if id, alive := s.audit.otherInstance(now); alive {
		t.Fatalf("no lease and no spill, yet another instance %q is reported", id)
	}
	if err := writeAuditLease(auditLeasePath(logPath), me, now); err != nil {
		t.Fatal(err)
	}
	if id, alive := s.audit.otherInstance(now); alive {
		t.Fatalf("our own lease reported as another instance %q", id)
	}

	// A fresh lease held by someone else.
	if err := writeAuditLease(auditLeasePath(logPath), other, now); err != nil {
		t.Fatal(err)
	}
	if _, alive := s.audit.otherInstance(now); !alive {
		t.Fatal("a fresh lease held by another instance is not seen")
	}
	rec := settingsGuarded(s, http.MethodPut, "/api/config/auto-merge", map[string]any{"dependency_bot_adopt_enabled": true})
	if rec.Code != http.StatusServiceUnavailable || settingsErrorCode(t, rec) != settingsCodeRestarting {
		t.Errorf("save while another instance holds the lease: %d %s", rec.Code, rec.Body.String())
	}
	if s.deps.Config.AutoMerge.DependencyBotAdopt.Enabled {
		t.Error("a refused save changed the config in memory")
	}
	// The same lease, gone stale: the other instance is no longer running.
	if _, alive := s.audit.otherInstance(now.Add(auditLeaseTTL + time.Second)); alive {
		t.Error("a stale lease still counts as a running instance")
	}

	// We hold the lease; the other instance is alive through its spill file.
	if err := writeAuditLease(auditLeasePath(logPath), me, now); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(auditSpillPath(logPath, other), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, alive := s.audit.otherInstance(time.Now()); !alive {
		t.Error("a fresh spill file of another instance is not seen")
	}
	if err := os.WriteFile(auditSpillPath(logPath, me), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(auditSpillPath(logPath, other)); err != nil {
		t.Fatal(err)
	}
	if id, alive := s.audit.otherInstance(time.Now()); alive {
		t.Errorf("our own spill file reported as another instance %q", id)
	}
	if rec := settingsGuarded(s, http.MethodPut, "/api/config/auto-merge", map[string]any{"dependency_bot_adopt_enabled": true}); rec.Code != http.StatusOK {
		t.Errorf("save once the other instance is gone: %d %s", rec.Code, rec.Body.String())
	}
}

// TestSettingsWriteNotSavedIsAnError: a handler that only logs a failed save
// used to answer 200 with the in-memory value. The guard answers it as not
// saved.
func TestSettingsWriteNotSavedIsAnError(t *testing.T) {
	s := settingsServer(t)
	// A directory where the config file should be: every write fails.
	s.deps.Config.SourcePath = t.TempDir()
	reloads := 0
	s.deps.ReloadConfigFromDiskFunc = func() error { reloads++; return nil }

	for _, tc := range []struct {
		path string
		body map[string]any
	}{
		{"/api/config/auto-merge", map[string]any{"dependency_bot_adopt_enabled": true}},
		{"/api/config/review", map[string]any{"shadow": true}},
		{"/api/config/governor/features", map[string]any{"planMatchEnabled": true}},
	} {
		rec := settingsGuarded(s, http.MethodPut, tc.path, tc.body)
		if rec.Code < http.StatusBadRequest {
			t.Errorf("PUT %s with an unwritable config answered %d %s: a save that did not land must be an error", tc.path, rec.Code, rec.Body.String())
			continue
		}
		if got := rec.Header().Get(settingsSavedHeader); got != "" {
			t.Errorf("PUT %s: %s = %q on a failed save", tc.path, settingsSavedHeader, got)
		}
	}
	if s.deps.Config.AutoMerge.DependencyBotAdopt.Enabled {
		t.Error("the auto-merge handler left the unsaved value in memory")
	}
	if reloads == 0 {
		t.Error("the config was never re-read from disk after a save that did not land")
	}
}

// TestSettingsWriteRefusedWhenFileChangedOnDisk: the config file rewritten by
// someone else (another instance, a hand edit) since this instance read it.
// The save is refused before anything changes in memory.
func TestSettingsWriteRefusedWhenFileChangedOnDisk(t *testing.T) {
	s := settingsServer(t)
	if rec := settingsGuarded(s, http.MethodPut, "/api/config/auto-merge", map[string]any{"dependency_bot_red_issue_enabled": true}); rec.Code != http.StatusOK {
		t.Fatalf("first save: %d %s", rec.Code, rec.Body.String())
	}
	path := s.deps.Config.SourcePath
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, []byte("\n# edited by another instance\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := settingsGuarded(s, http.MethodPut, "/api/config/auto-merge", map[string]any{"dependency_bot_adopt_enabled": true})
	if rec.Code != http.StatusConflict {
		t.Fatalf("save over a file changed on disk: %d %s, want 409", rec.Code, rec.Body.String())
	}
	if code := settingsErrorCode(t, rec); code != settingsCodeChangedOnDisk {
		t.Errorf("code = %q, want %q", code, settingsCodeChangedOnDisk)
	}
	if s.deps.Config.AutoMerge.DependencyBotAdopt.Enabled {
		t.Error("a refused save changed the config in memory")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, append(raw, []byte("\n# edited by another instance\n")...)) {
		t.Error("the refused save rewrote the file that was changed on disk")
	}
}

// TestSettingsGovernorReadCarriesWriteStatus: the page learns from its own
// read whether a save can be accepted.
func TestSettingsGovernorReadCarriesWriteStatus(t *testing.T) {
	s := settingsServer(t)
	read := func() settingsWriteStatus {
		rec := settingsGuarded(s, http.MethodGet, "/api/config/governor", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/config/governor: %d", rec.Code)
		}
		var doc struct {
			SettingsWrite *settingsWriteStatus `json:"settings_write"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || doc.SettingsWrite == nil {
			t.Fatalf("GET /api/config/governor carries no settings_write block (%v)", err)
		}
		return *doc.SettingsWrite
	}
	if st := read(); !st.Writable || st.ReadOnly == nil {
		t.Errorf("settings_write on a running hive = %+v, want writable with a read_only list", st)
	}
	t.Setenv(config.DiscordRFCChannelIDEnvVar, "1234567890")
	st := read()
	if len(st.ReadOnly) != 1 || st.ReadOnly[0].Section != "notifications" || st.ReadOnly[0].Key != "discordRfcChannelId" || !strings.Contains(st.ReadOnly[0].Reason, config.DiscordRFCChannelIDEnvVar) {
		t.Errorf("read_only with %s set = %+v", config.DiscordRFCChannelIDEnvVar, st.ReadOnly)
	}
	s.MarkShuttingDown()
	if st := read(); st.Writable || st.Message != settingsRestartingMessage {
		t.Errorf("settings_write on a stopping hive = %+v", st)
	}
}

// TestSettingsPageUsesTheSharedSaveHelper pins the page's side of the
// contract: every section's request goes through settingsSaveFetch, the
// success message waits for settingsVerifySaved, and Save is off while the
// hive cannot store a change.
func TestSettingsPageUsesTheSharedSaveHelper(t *testing.T) {
	html := indexHTML(t)
	save := jsFunctionBody(t, html, "async function saveConfig()")
	for _, want := range []string{
		"settingsWriteBlockedMessage()",
		"settingsSaveBegin()",
		"const fetch = typeof settingsSaveFetch === 'function' ? settingsSaveFetch(section) : globalThis.fetch;",
		"settingsSaveSectionFailed(section, err)",
		"await settingsSaveFailed()",
		"!(await settingsVerifySaved(dirty))",
		"settingsNoteRestartRequired(dirty)",
	} {
		if !strings.Contains(save, want) {
			t.Errorf("saveConfig is missing %q", want)
		}
	}
	verify := strings.Index(save, "settingsVerifySaved(dirty)")
	toast := strings.Index(save, "settingsSavedMessage(dirty) : 'Configuration saved'")
	cleared := strings.Index(save, "settingsClearSaveErrors()")
	if verify < 0 || toast < 0 || toast < verify {
		t.Error("saveConfig says what was saved only after the stored values were read back and compared")
	}
	if cleared < 0 || cleared > toast {
		t.Error("saveConfig must take down earlier failure messages beside the saved message")
	}
	for _, want := range []string{
		"function settingsSaveFetch(section)",
		"async function settingsVerifySaved(dirty)",
		"function settingsDecorateControls()",
		"function settingsSavedMessage(dirty)",
		"function settingsClearSaveErrors()",
		"function settingsRememberLabels()",
		"'Not saved: ' + labels.join(', ')",
		"'The hive is restarting. Changes cannot be saved right now.'",
		"'Saved, takes effect after restart'",
		"if (typeof settingsNoteLoaded === 'function') settingsNoteLoaded(type, data);",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html is missing %q", want)
		}
	}
}

// TestSettingsWriteRefusedWhileUpgradeInProgress: a running instance cannot
// see a replacement that is still starting, but it does know when a roll has
// been announced to it. From then on a save may be lost to the restart, so
// it is refused and the page's read says why.
func TestSettingsWriteRefusedWhileUpgradeInProgress(t *testing.T) {
	s := settingsServer(t)
	if st := s.settingsWriteStatus(); !st.Writable {
		t.Fatalf("before any upgrade: %+v", st)
	}
	s.AnnounceUpgrade(spoke.UpgradeAnnounce{Target: "abc1234", Source: spoke.UpgradeSourceHub, Reason: "test"}, time.Now())
	st := s.settingsWriteStatus()
	if st.Writable || st.Code != settingsCodeRestarting || st.Message != settingsUpgradingMessage {
		t.Fatalf("settings_write with a roll announced = %+v", st)
	}
	rec := settingsGuarded(s, http.MethodPut, "/api/config/auto-merge", map[string]any{"dependency_bot_adopt_enabled": true})
	if rec.Code != http.StatusServiceUnavailable || settingsErrorCode(t, rec) != settingsCodeRestarting {
		t.Errorf("save with a roll announced: %d %s", rec.Code, rec.Body.String())
	}
	if s.deps.Config.AutoMerge.DependencyBotAdopt.Enabled {
		t.Error("a refused save changed the config in memory")
	}
}

func TestUpgradeBlocksSettings(t *testing.T) {
	now := time.Now()
	at := func(d time.Duration) string { return now.Add(-d).UTC().Format(time.RFC3339) }
	cases := []struct {
		name string
		p    *spoke.UpgradeProgress
		want bool
	}{
		{"no upgrade", nil, false},
		{"scheduled, nothing in flight", &spoke.UpgradeProgress{State: spoke.UpgradeStateScheduled}, false},
		{"draining", &spoke.UpgradeProgress{State: spoke.UpgradeStateDraining, StartedAt: at(time.Minute)}, true},
		{"pulling", &spoke.UpgradeProgress{State: spoke.UpgradeStatePulling, StartedAt: at(2 * time.Minute)}, true},
		{"rolling", &spoke.UpgradeProgress{State: spoke.UpgradeStateRolling}, true},
		{"back on the target", &spoke.UpgradeProgress{State: spoke.UpgradeStateVerifying}, false},
		{"done", &spoke.UpgradeProgress{State: spoke.UpgradeStateDone}, false},
		{"missed", &spoke.UpgradeProgress{State: spoke.UpgradeStateMissed}, false},
		{"stalled past the bound", &spoke.UpgradeProgress{State: spoke.UpgradeStatePulling, StartedAt: at(settingsUpgradeBlockMax + time.Minute)}, false},
	}
	for _, tc := range cases {
		if got := upgradeBlocksSettings(tc.p, now); got != tc.want {
			t.Errorf("%s: upgradeBlocksSettings = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestSettingsWritePathsAreGuarded: the guard covers the settings saved
// outside /api/config/ and leaves the routes that only check or run
// something alone.
func TestSettingsWritePathsAreGuarded(t *testing.T) {
	cases := []struct {
		method, path string
		want         bool
	}{
		{http.MethodPut, "/api/config/auto-merge", true},
		{http.MethodGet, "/api/config/auto-merge", false},
		{http.MethodPut, "/api/hive-id", true},
		{http.MethodPut, "/api/workflows/my-flow", true},
		{http.MethodPost, "/api/workflows", true},
		{http.MethodPost, "/api/workflows/compile", false},
		{http.MethodPost, "/api/workflows/simulate", false},
		// The hand-off retry values are a setting, not an action.
		{http.MethodPut, "/api/workflows/dispatch/retry", true},
		{http.MethodPut, "/api/workflows/dispatch/profiles", true},
		{http.MethodPut, "/api/workflows/bindings", true},
		{http.MethodPut, "/api/task-workflows/settings", true},
		{http.MethodPut, "/api/task-workflows/nightly", true},
		{http.MethodDelete, "/api/task-workflows/nightly", true},
		{http.MethodPost, "/api/task-workflows/validate", false},
		// Routes that run something are never settings writes: a refusal or
		// a replaced answer would make a retrying caller run it twice.
		{http.MethodPost, "/api/workflows/dispatch", false},
		{http.MethodPost, "/api/workflows/ingest", false},
		{http.MethodPost, "/api/workflows/ingest/cluster", false},
		{http.MethodPost, "/api/workflows/ingest/spec", false},
		{http.MethodPost, "/api/workflows/import", false},
		{http.MethodPost, "/api/workflows/yaml", false},
		{http.MethodPost, "/api/workflows/my-flow/3/simulate", false},
		{http.MethodPost, "/api/task-workflows/nightly/runs", false},
		{http.MethodPost, "/api/task-workflows/nightly/runs/r1/cancel", false},
		{http.MethodPost, "/api/task-workflows/nightly/runs/r1/rerun", false},
		{http.MethodPost, "/api/task-workflows/nightly/runs/r1/resume", false},
		{http.MethodPost, "/api/task-workflows/nightly/runs/r1/steps/build/approve", false},
		{http.MethodPost, "/api/task-workflows/hooks/nightly/runs", false},
		{http.MethodPost, "/api/task-workflows/hooks/nightly/runs/r1/steps/build/complete", false},
		{http.MethodPost, "/api/meetings/settings", true},
		{http.MethodPost, "/api/meetings/improve", false},
		{http.MethodPost, "/api/inbox/settings", true},
		{http.MethodPut, "/api/notifications/pr-prefs", true},
		{http.MethodPost, "/api/agents/scanner/kick", false},
		{http.MethodPut, "/api/workflowsx", false},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		if got := isSettingsWrite(req); got != tc.want {
			t.Errorf("isSettingsWrite(%s %s) = %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
	// The page's helper carries the same list.
	html := indexHTML(t)
	for _, p := range settingsWritePaths {
		if !strings.Contains(html, "'"+p+"'") {
			t.Errorf("the page's SETTINGS_WRITE_PATHS does not carry %q", p)
		}
	}
}

// TestAgentGeneralRefusesUnknownKeys: the agent General handler decodes a
// free-form map; a key it does not read is refused by name and nothing is
// saved.
func TestAgentGeneralRefusesUnknownKeys(t *testing.T) {
	s := settingsServer(t)
	path := "/api/config/agent/" + settingsTestAgent + "/general"
	before := s.deps.Config.Agents[settingsTestAgent].DisplayName
	rec := settingsGuarded(s, http.MethodPut, path, map[string]any{"displayName": "Changed", "displayNme": "typo"})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "displayNme") {
		t.Fatalf("unknown key: %d %s, want 400 naming the key", rec.Code, rec.Body.String())
	}
	if got := s.deps.Config.Agents[settingsTestAgent].DisplayName; got != before {
		t.Errorf("a refused save changed the display name to %q", got)
	}
	if rec := settingsGuarded(s, http.MethodPut, path, map[string]any{"displayName": "Changed"}); rec.Code != http.StatusOK {
		t.Errorf("known key: %d %s", rec.Code, rec.Body.String())
	}
	// Cadences: the handler already names an unknown mode.
	rec = settingsGuarded(s, http.MethodPut, "/api/config/agent/"+settingsTestAgent+"/cadences", map[string]any{"not-a-mode": 60})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "not-a-mode") {
		t.Errorf("unknown cadence mode: %d %s, want 400 naming it", rec.Code, rec.Body.String())
	}
}

var agentGeneralBodyKeyPattern = regexp.MustCompile(`body\["([A-Za-z_]+)"\]|\(body, "([A-Za-z_]+)"\)`)

// TestAgentGeneralKeysCoverTheHandler reads the handler's source: every key
// it takes from the body, and every key the page stages for the agent
// General section, must be in the allow-list. Without this a field added to
// the handler or the page would be refused by the handler's own list.
func TestAgentGeneralKeysCoverTheHandler(t *testing.T) {
	src, err := os.ReadFile("api_agent_config.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	start := strings.Index(text, "func (s *Server) handleAgentConfigGeneral(")
	if start < 0 {
		t.Fatal("handleAgentConfigGeneral not found")
	}
	end := strings.Index(text[start:], "\n}\n")
	if end < 0 {
		t.Fatal("end of handleAgentConfigGeneral not found")
	}
	found := 0
	for _, m := range agentGeneralBodyKeyPattern.FindAllStringSubmatch(text[start:start+end], -1) {
		key := m[1] + m[2]
		found++
		if !agentGeneralKeys[key] {
			t.Errorf("handleAgentConfigGeneral reads %q, which agentGeneralKeys does not list: the handler would refuse its own field", key)
		}
	}
	const minKeys = 30
	if found < minKeys {
		t.Fatalf("found %d body keys in handleAgentConfigGeneral, expected at least %d: the pattern no longer matches", found, minKeys)
	}
	for _, sw := range settingsSwitchesFromSource(t) {
		if settingsAgentModules[sw.file] && sw.section == "general" && !agentGeneralKeys[sw.key] {
			t.Errorf("the agent dialog saves general.%s, which agentGeneralKeys does not list", sw.key)
		}
	}
	for _, f := range settingsFieldsFromSource(t) {
		if settingsAgentModules[f.file] && f.section == "general" && !agentGeneralKeys[f.key] {
			t.Errorf("the agent dialog saves general.%s, which agentGeneralKeys does not list", f.key)
		}
	}
}

// TestSettingsSaveFailureBelongsToItsOwnRequest: a config save that fails in
// another request, or in a background persist, must not turn this request's
// answer into "not saved". A save is recorded only against the request whose
// goroutine made it.
func TestSettingsSaveFailureBelongsToItsOwnRequest(t *testing.T) {
	s := settingsServer(t)
	rt := s.settingsWriteRuntime()
	mine := &settingsWriteState{goroutine: currentGoroutineID()}
	if mine.goroutine == 0 {
		t.Fatal("the goroutine id could not be read")
	}
	rt.begin(mine)
	defer rt.end(mine)

	done := make(chan uint64)
	go func() {
		_ = s.noteSettingsSave(errors.New("some other request's save failed"))
		done <- currentGoroutineID()
	}()
	if other := <-done; other == mine.goroutine {
		t.Fatal("two goroutines reported one id")
	}
	if saves, err, _ := mine.snapshot(); saves != 0 || err != nil {
		t.Fatalf("a save made on another goroutine was recorded against this request: saves=%d err=%v", saves, err)
	}
	_ = s.noteSettingsSave(errors.New("this request's save failed"))
	if saves, err, _ := mine.snapshot(); saves != 1 || err == nil {
		t.Fatalf("this request's own failed save was not recorded: saves=%d err=%v", saves, err)
	}
}

// TestUpgradeRefusalIsBoundedWithoutAStartTime: an announced roll carries no
// start time the cap can use, so the cap also runs from when this process
// first saw it.
func TestUpgradeRefusalIsBoundedWithoutAStartTime(t *testing.T) {
	s := settingsServer(t)
	now := time.Now()
	s.AnnounceUpgrade(spoke.UpgradeAnnounce{Target: "abc1234", Source: spoke.UpgradeSourceHub}, now)
	if !s.upgradeBlocksSettingsNow(now) {
		t.Fatal("an announced roll does not block settings")
	}
	rt := s.settingsWriteRuntime()
	rt.mu.Lock()
	rt.upgradeSeenAt = now.Add(-settingsUpgradeBlockMax - time.Minute)
	rt.mu.Unlock()
	if s.upgradeBlocksSettingsNow(now) {
		t.Error("a roll seen in progress for longer than the bound still blocks settings")
	}
}

// TestHubSaveFailureRestoresTheBlock: a hub save that cannot be written
// leaves nothing in memory that is not in the file.
func TestHubSaveFailureRestoresTheBlock(t *testing.T) {
	s := settingsServer(t)
	before := s.deps.Config.Hub.IsContributeCooldownEnabled()
	s.deps.Config.SourcePath = t.TempDir() // a directory: every write fails
	rec := settingsGuarded(s, http.MethodPut, "/api/config/governor/hub", map[string]any{"contribute_cooldown_enabled": !before})
	if rec.Code < http.StatusBadRequest {
		t.Fatalf("a hub save that cannot be written answered %d %s", rec.Code, rec.Body.String())
	}
	if got := s.deps.Config.Hub.IsContributeCooldownEnabled(); got != before {
		t.Errorf("the unsaved value %v was left in memory", got)
	}
	beforeFixes := s.deps.Config.Contribute.MaxParallelFixes
	rec = settingsGuarded(s, http.MethodPut, "/api/config/governor/hub", map[string]any{"contribute_max_parallel_fixes": beforeFixes + 1})
	if rec.Code < http.StatusBadRequest {
		t.Fatalf("a hub save that cannot be written answered %d %s", rec.Code, rec.Body.String())
	}
	if got := s.deps.Config.Contribute.MaxParallelFixes; got != beforeFixes {
		t.Errorf("contribute.max_parallel_fixes was left at the unsaved value %d", got)
	}
}

// TestSettingsSaveFromASpawnedGoroutineIsUnverified: a save is tied to its
// request by goroutine. A handler that saves from a goroutine it started is
// outside that, so the guard does not claim the save was read back.
func TestSettingsSaveFromASpawnedGoroutineIsUnverified(t *testing.T) {
	s := settingsServer(t)
	run := func(spawn bool) string {
		h := s.guardSettingsWrites(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if spawn {
				done := make(chan struct{})
				go func() {
					defer close(done)
					_ = s.saveConfig()
				}()
				<-done
			} else {
				_ = s.saveConfig()
			}
			jsonResponse(w, map[string]any{"ok": true})
		}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/config/test-only", strings.NewReader("{}")))
		if rec.Code != http.StatusOK {
			t.Fatalf("spawn=%v: %d %s", spawn, rec.Code, rec.Body.String())
		}
		return rec.Header().Get(settingsSavedHeader)
	}
	if got := run(false); got != settingsSavedDurable {
		t.Errorf("a save on the handler's goroutine: %s = %q, want %q", settingsSavedHeader, got, settingsSavedDurable)
	}
	if got := run(true); got != settingsSavedUnverified {
		t.Errorf("a save on a spawned goroutine: %s = %q, want %q", settingsSavedHeader, got, settingsSavedUnverified)
	}
}

// TestUpgradeRefusalBoundStartsAgainForANewUpgrade: the bound belongs to one
// upgrade. A second upgrade, long after the first was first seen, blocks.
func TestUpgradeRefusalBoundStartsAgainForANewUpgrade(t *testing.T) {
	s := settingsServer(t)
	now := time.Now()
	s.AnnounceUpgrade(spoke.UpgradeAnnounce{Target: "aaa1111", Source: spoke.UpgradeSourceHub}, now)
	if !s.upgradeBlocksSettingsNow(now) {
		t.Fatal("the first upgrade does not block settings")
	}
	rt := s.settingsWriteRuntime()
	rt.mu.Lock()
	rt.upgradeSeenAt = now.Add(-settingsUpgradeBlockMax - time.Minute)
	rt.mu.Unlock()
	if s.upgradeBlocksSettingsNow(now) {
		t.Fatal("the first upgrade still blocks past its bound")
	}
	s.AnnounceUpgrade(spoke.UpgradeAnnounce{Target: "bbb2222", Source: spoke.UpgradeSourceHub}, now)
	if !s.upgradeBlocksSettingsNow(now) {
		t.Error("a second upgrade does not block: the bound of the first was carried over")
	}
}
