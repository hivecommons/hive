package dashboard

import (
	"encoding/json"
	"net/http"
	"os/exec"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// The Settings → Thresholds text boxes used to clamp every keystroke to the
// width of the gauge track, without showing it: with busy at 75, typing 200
// into Surge stored 31 while the box still read 200. Saving then either failed
// with "busy threshold (41) must be <= surge threshold (31)" about numbers the
// operator never typed, or silently stored the wrong value. These tests replay
// the typing against the shipped functions.
func TestGovernorThresholdTextInputsKeepTypedValues(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH: threshold text input validation was NOT executed by this run")
	}
	html := indexHTML(t)
	script := `
let _configState = {dirty:{}, data:{}};
const window = {_lastStatus:{governor:{issues:20, prs:6}}};
const document = {getElementById() { return null; }};
` + strings.Join([]string{
		jsConstLine(t, html, "GOVERNOR_THRESHOLD_MIN"),
		jsConstLine(t, html, "GOVERNOR_THRESHOLD_KEYS"),
		jsConstLine(t, html, "GOVERNOR_THRESHOLD_NAMES"),
		jsConstLine(t, html, "GOVERNOR_THRESHOLD_DEFAULTS"),
		jsFunc(t, html, "markDirty"),
		jsFunc(t, html, "governorTrackMax"),
		jsFunc(t, html, "governorPct"),
		jsFunc(t, html, "governorSegmentBoundaries"),
		jsFunc(t, html, "governorPressureBarBoundaries"),
		jsFunc(t, html, "governorThresholdSliderBoundaries"),
		jsFunc(t, html, "governorPressureFromStatus"),
		jsFunc(t, html, "governorParseThresholdInput"),
		jsFunc(t, html, "governorThresholdLadderError"),
		jsFunc(t, html, "governorPendingThresholds"),
		jsFunc(t, html, "governorThresholdsSaveError"),
		jsFunc(t, html, "governorShowThresholdInputError"),
		jsFunc(t, html, "updateThreshBarGradient"),
		jsFunc(t, html, "setThreshFromInput"),
	}, "\n") + `
function assertEqual(name, got, want) {
  const g = JSON.stringify(got);
  const w = JSON.stringify(want);
  if (g !== w) throw new Error(name + ': got ' + g + ', want ' + w);
}
// The live ladder from the report: quiet 34, busy 75, surge 117, all pinned,
// with 26 items of pressure. The old code clamped every keystroke to the
// gauge track's width (surge + 10, or pressure + 5), so typing 200 stored 31.
function open() {
  _configState = {
    dirty: {},
    data: {
      thresholds: {quiet: 34, busy: 75, surge: 117},
      effectiveThresholds: {quiet: 34, busy: 75, surge: 117},
      pinnedThresholds: {quiet: true, busy: true, surge: true},
      repoCount: 16, thresholdScaling: 'linear', cadenceScope: 'aggregate',
    },
  };
}
// type() replays what the browser does: one input event per character, each
// carrying the whole text so far.
function type(key, text) {
  if (text === '') { setThreshFromInput(key, '', {validity: {badInput: false}}); return; }
  for (let i = 1; i <= text.length; i++) setThreshFromInput(key, text.slice(0, i), {validity: {badInput: false}});
}
function pending() { return _configState.dirty.thresholds || {}; }

// The owner's case: a surge above busy is stored as typed and can be saved.
open(); type('surge', '200');
assertEqual('surge 200 stored as typed', pending(), {surge: 200});
assertEqual('surge 200 saves', governorThresholdsSaveError(), '');

// Every order of editing two or three boxes keeps the typed numbers.
open(); type('surge', '200'); type('busy', '150');
assertEqual('surge then busy', pending(), {surge: 200, busy: 150});
assertEqual('surge then busy saves', governorThresholdsSaveError(), '');
open(); type('busy', '150'); type('surge', '200');
assertEqual('busy then surge', pending(), {busy: 150, surge: 200});
assertEqual('busy then surge saves', governorThresholdsSaveError(), '');
open(); type('surge', '120'); type('busy', '80'); type('quiet', '40');
assertEqual('all three', pending(), {surge: 120, busy: 80, quiet: 40});
assertEqual('all three save', governorThresholdsSaveError(), '');

// A value far past the gauge track is not clamped to it.
open(); type('surge', '100000');
assertEqual('past the track', pending(), {surge: 100000});
assertEqual('past the track saves', governorThresholdsSaveError(), '');

// Ordering rules, checked against the OTHER boxes' current values (edited or
// stored), with both numbers in the message.
open(); type('surge', '60');
assertEqual('surge below busy', governorThresholdsSaveError(), 'Surge (60) must be greater than Busy (75).');
open(); type('surge', '75');
assertEqual('surge equal to busy', governorThresholdsSaveError(), 'Surge (75) must be greater than Busy (75).');
open(); type('busy', '34');
assertEqual('busy equal to quiet', governorThresholdsSaveError(), 'Busy (34) must be greater than Quiet (34).');
open(); type('quiet', '90');
assertEqual('quiet above busy', governorThresholdsSaveError(), 'Busy (75) must be greater than Quiet (90).');
open(); type('busy', '120');
assertEqual('busy above surge', governorThresholdsSaveError(), 'Surge (117) must be greater than Busy (120).');
// The complaint clears once the other box catches up.
type('surge', '130');
assertEqual('busy 120 then surge 130', governorThresholdsSaveError(), '');
assertEqual('busy 120 then surge 130 values', pending(), {busy: 120, surge: 130});

// Text that is not a whole number of 1 or more is refused, never rewritten.
const refused = [
  ['', 'Surge is empty. Enter a whole number of 1 or more.'],
  ['0', 'Surge (0) must be 1 or more.'],
  ['-5', 'Surge (-5) must be 1 or more.'],
  ['150.5', 'Surge (150.5) must be a whole number, with no decimals, units or letters.'],
  ['1e3', 'Surge (1e3) must be a whole number, with no decimals, units or letters.'],
  ['5m', 'Surge (5m) must be a whole number, with no decimals, units or letters.'],
  ['abc', 'Surge (abc) must be a whole number, with no decimals, units or letters.'],
];
for (const [text, want] of refused) {
  open(); setThreshFromInput('surge', text, {validity: {badInput: false}});
  assertEqual('refused ' + JSON.stringify(text), governorThresholdsSaveError(), want);
  assertEqual('refused ' + JSON.stringify(text) + ' stores nothing', pending(), {});
}
// A number field reports unreadable text as an empty value plus badInput.
open(); setThreshFromInput('busy', '', {validity: {badInput: true}});
assertEqual('bad input', governorThresholdsSaveError(), 'Busy must be a whole number of issues, such as 40.');
// Surrounding spaces are not an error.
assertEqual('spaces', governorParseThresholdInput('surge', ' 200 ', false), {value: 200});
assertEqual('minimum', governorParseThresholdInput('quiet', '1', false), {value: 1});
// Fixing the box clears its error.
open(); type('surge', ''); type('surge', '140');
assertEqual('fixed', governorThresholdsSaveError(), '');
assertEqual('fixed value', pending(), {surge: 140});
// An untouched ladder is never judged, even an odd stored one.
open(); _configState.data.thresholds = {quiet: 50, busy: 50, surge: 50};
assertEqual('untouched', governorThresholdsSaveError(), '');
`
	cmd := exec.Command(node, "-e", script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node threshold text input test failed: %v\n%s", err, out)
	}
}

// The Save button must refuse a bad ladder before any section is sent.
func TestGovernorThresholdSaveGateRunsBeforeAnyRequest(t *testing.T) {
	save := jsFunc(t, indexHTML(t), "saveConfig")
	gate := strings.Index(save, "governorThresholdsSaveError()")
	if gate < 0 {
		t.Fatal("saveConfig does not check governorThresholdsSaveError()")
	}
	// An empty or unreadable box stages no change, so the check has to come
	// before the "No changes to save" exit as well as before the first request.
	for _, later := range []string{"'No changes to save'", "for (const [section, values] of Object.entries(dirty))"} {
		at := strings.LastIndex(save, later)
		if at < 0 {
			t.Fatalf("saveConfig no longer contains %s", later)
		}
		if gate > at {
			t.Errorf("saveConfig checks the thresholds after %s", later)
		}
	}
}

// The text boxes must not carry the gauge track's width as a max attribute:
// that was the limit the old handler silently clamped to.
func TestGovernorThresholdTextInputsAreNotCappedAtTrackWidth(t *testing.T) {
	render := jsFunc(t, indexHTML(t), "renderGovThresholds")
	for _, key := range []string{"quiet", "busy", "surge"} {
		at := strings.Index(render, `id="thresh-in-`+key+`"`)
		if at < 0 {
			t.Fatalf("threshold input %s not rendered", key)
		}
		start := strings.LastIndex(render[:at], "<input")
		end := strings.Index(render[at:], ">") + at
		tag := render[start:end]
		if strings.Contains(tag, "max=") {
			t.Errorf("threshold input %s still has a max attribute: %s", key, tag)
		}
		if !strings.Contains(tag, `data-arg-types="s,v,t"`) {
			t.Errorf("threshold input %s does not pass its element to setThreshFromInput: %s", key, tag)
		}
	}
	if !strings.Contains(render, `id="thresh-input-error"`) {
		t.Error("thresholds tab has no inline error slot")
	}
}

// A PUT naming one mode is validated against the stored thresholds of the
// others; before, only the supplied keys were compared, so busy alone could be
// stored above surge.
func TestHandleGovernorThresholdsValidatesAgainstStoredLadder(t *testing.T) {
	cases := []struct {
		name     string
		body     map[string]int
		wantCode int
		wantMsg  string
	}{
		{"surge alone above stored busy", map[string]int{"surge": 200}, http.StatusOK, ""},
		{"busy and surge raised together", map[string]int{"busy": 150, "surge": 200}, http.StatusOK, ""},
		{"busy alone above stored surge", map[string]int{"busy": 120}, http.StatusBadRequest, "busy threshold (120) must be <= surge threshold (20)"},
		{"surge alone below stored busy", map[string]int{"surge": 5}, http.StatusBadRequest, "busy threshold (10) must be <= surge threshold (5)"},
		{"quiet alone above stored busy", map[string]int{"quiet": 15}, http.StatusBadRequest, "quiet threshold (15) must be <= busy threshold (10)"},
		{"zero still unsets a mode", map[string]int{"surge": 0}, http.StatusOK, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, deps := apiServer(t) // stored ladder: quiet 2, busy 10, surge 20
			rec := doPut(s, "/api/config/governor/thresholds", tc.body)
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tc.wantCode, rec.Body.String())
			}
			if tc.wantMsg != "" {
				// Decode rather than search the raw body: the JSON encoder
				// writes "<" as \u003c.
				var resp struct {
					Error string `json:"error"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
					t.Fatalf("decoding error body %s: %v", rec.Body.String(), err)
				}
				if resp.Error != tc.wantMsg {
					t.Errorf("error = %q, want %q", resp.Error, tc.wantMsg)
				}
			}
			if tc.wantCode != http.StatusOK {
				got := deps.Config.Governor.Modes
				if got["quiet"].Threshold != 2 || got["busy"].Threshold != 10 || got["surge"].Threshold != 20 {
					t.Errorf("rejected update changed the stored thresholds: %+v", got)
				}
			}
		})
	}
}

func TestGovernorThresholdLadderFillsUnsuppliedModesFromStored(t *testing.T) {
	stored := map[string]config.ModeConfig{
		"idle":  {Threshold: 0},
		"quiet": {Threshold: 34},
		"busy":  {Threshold: 75},
		"surge": {Threshold: 0},
	}
	got := governorThresholdLadder(map[string]int{"busy": 90, "quiet": 0}, stored)
	if len(got) != 1 || got["busy"] != 90 {
		t.Errorf("ladder = %v, want only busy=90 (supplied 0 and stored 0 are unset)", got)
	}
	got = governorThresholdLadder(map[string]int{"surge": 200}, stored)
	if got["quiet"] != 34 || got["busy"] != 75 || got["surge"] != 200 || len(got) != 3 {
		t.Errorf("ladder = %v, want quiet=34 busy=75 surge=200", got)
	}
}
