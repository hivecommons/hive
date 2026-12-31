package webstatic

import (
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

type acmmPreflightCall struct {
	Method string `json:"method"`
	URL    string `json:"url"`
	Body   string `json:"body"`
}

type acmmPreflightResult struct {
	Open         bool                `json:"open"`
	Clicked      bool                `json:"clicked"`
	Title        string              `json:"title"`
	Body         string              `json:"body"`
	Buttons      []string            `json:"buttons"`
	Items        []string            `json:"items"`
	SetNow       []string            `json:"setNow"`
	Injected     int                 `json:"injected"`
	Calls        []acmmPreflightCall `json:"calls"`
	Hash         string              `json:"hash"`
	DialogClosed bool                `json:"dialogClosed"`
}

// acmmPreflightScenario runs one scenario from
// testdata/acmm_preflight_scenarios.js against the shipped index.html.
func acmmPreflightScenario(t *testing.T, name string) acmmPreflightResult {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	cmd := exec.Command("node", "testdata/acmm_preflight_scenarios.js", "../static/index.html", name)
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("acmm preflight scenario %s failed: %v\n%s", name, err, raw)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	var got acmmPreflightResult
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &got); err != nil {
		t.Fatalf("acmm preflight scenario %s: bad JSON %v\n%s", name, err, raw)
	}
	if !got.Open || !got.Clicked {
		t.Fatalf("scenario %s: dialog open=%v clicked=%v\n%s", name, got.Open, got.Clicked, raw)
	}
	if !got.DialogClosed {
		t.Errorf("scenario %s: the dialog is still open after the choice", name)
	}
	return got
}

func (r acmmPreflightResult) methods() []string {
	out := make([]string, 0, len(r.Calls))
	for _, c := range r.Calls {
		out = append(out, c.Method+" "+c.URL)
	}
	return out
}

const (
	acmmPreflightGET = "GET /api/packs/5/preflight"
	acmmApplyPOST    = "POST /api/packs/5/apply"
	acmmSecurityPUT  = "PUT /api/config/governor/security"
)

// A ready preflight, or one that fails to load, keeps the existing confirm
// text and applies when it is confirmed.
func TestACMMApplyConfirmUnchangedWithoutUnmet(t *testing.T) {
	for _, name := range []string{"ready", "preflightFails"} {
		t.Run(name, func(t *testing.T) {
			got := acmmPreflightScenario(t, name)
			if got.Title != "Switch to level 5 (Semi-Autonomous)?" {
				t.Errorf("title = %q", got.Title)
			}
			if !strings.HasPrefix(got.Body, "What happens next:\n• Hive adds the 4 agents this level uses.") {
				t.Errorf("body = %q, want the existing confirm text", got.Body)
			}
			if len(got.Items) != 0 || strings.Contains(got.Body, "Switch anyway") {
				t.Errorf("confirm must not carry preflight choices: %+v", got)
			}
			if want := []string{acmmPreflightGET, acmmApplyPOST}; !slices.Equal(got.methods(), want) {
				t.Errorf("calls = %v, want %v", got.methods(), want)
			}
		})
	}
}

func TestACMMApplyPreflightShowsTierNotes(t *testing.T) {
	for _, scenario := range []string{"readyWithNotes", "unmetWithNotes"} {
		t.Run(scenario, func(t *testing.T) {
			got := acmmPreflightScenario(t, scenario)
			if !strings.Contains(got.Body, "scanner tier lacks workflows") {
				t.Fatalf("missing tier note: %q", got.Body)
			}
			if scenario == "readyWithNotes" && strings.Contains(got.Body, "needs some settings") {
				t.Fatalf("informational note presented as unmet: %q", got.Body)
			}
			if want := []string{acmmPreflightGET, acmmApplyPOST}; !slices.Equal(got.methods(), want) {
				t.Fatalf("calls = %v, want %v", got.methods(), want)
			}
		})
	}
}

// Unmet items are listed with their reason and settings text, escaped, and
// the three choices are offered.
func TestACMMApplyPreflightListsUnmetAndChoices(t *testing.T) {
	got := acmmPreflightScenario(t, "unmetFailOpen")
	if len(got.Items) != 2 {
		t.Fatalf("items = %v, want both unmet entries", got.Items)
	}
	if !strings.Contains(got.Items[0], "L5 needs a model endpoint for the input classifier") || !strings.Contains(got.Items[0], "Settings → Security → Input Defense") {
		t.Errorf("classifier item = %q, want its reason and settings text", got.Items[0])
	}
	if got.Injected != 0 || !strings.Contains(got.Items[0], "<b>x</b>") {
		t.Errorf("reason text must be escaped, not rendered as markup: injected=%d item=%q", got.Injected, got.Items[0])
	}
	if want := []string{"#settings/ioscan.classifier.backend", "#settings/governor.trajectory.endpoint"}; !slices.Equal(got.SetNow, want) {
		t.Errorf("Set it now anchors = %v, want %v", got.SetNow, want)
	}
	if want := []string{"Cancel", "Switch and let text through", "Switch anyway"}; !slices.Equal(got.Buttons, want) {
		t.Errorf("buttons = %v, want %v", got.Buttons, want)
	}
	for _, s := range []string{"Set it now", "kicks that carry untrusted text are withheld", "Simple rules still clean that text first", "a second model starts checking that agents stay on task", "governor.trajectory.on_divergence", "pauses an agent"} {
		if !strings.Contains(got.Body, s) {
			t.Errorf("body missing %q: %q", s, got.Body)
		}
	}
	// Fail-open applies first, then saves only ioscan.classifier.fail_mode, leaving ioscan.fail_mode alone.
	if want := []string{acmmPreflightGET, acmmApplyPOST, acmmSecurityPUT}; !slices.Equal(got.methods(), want) {
		t.Fatalf("calls = %v, want %v", got.methods(), want)
	}
	if body := got.Calls[2].Body; body != `{"ioscanClassifierFailMode":"open"}` {
		t.Errorf("fail-open save body = %s", body)
	}
}

// The preflight dialog keeps the apply summary and, at Level 6, the
// unattended-merge warning that the plain confirm shows.
func TestACMMApplyPreflightKeepsSummaryAndL6Warning(t *testing.T) {
	got := acmmPreflightScenario(t, "level6Unmet")
	for _, s := range []string{"What happens next:\n• Hive adds the 5 agents this level uses.", "Agents this level does not use are paused.", "Paused agents this level uses start again.", "Level 6 merges unattended", "https://docs.hivecommons.dev/docs/hive/running-at-level-6"} {
		if !strings.Contains(got.Body, s) {
			t.Errorf("body missing %q: %q", s, got.Body)
		}
	}
	if want := []string{"GET /api/packs/6/preflight", "POST /api/packs/6/apply"}; !slices.Equal(got.methods(), want) {
		t.Errorf("calls = %v, want %v", got.methods(), want)
	}
	l5 := acmmPreflightScenario(t, "unmetApplyAnyway")
	if !strings.Contains(l5.Body, "What happens next:\n• Hive adds the 4 agents this level uses.") || strings.Contains(l5.Body, "Level 6 merges unattended") {
		t.Errorf("L5 preflight body = %q, want the summary without the L6 warning", l5.Body)
	}
}

func TestACMMApplyPreflightApplyAnyway(t *testing.T) {
	got := acmmPreflightScenario(t, "unmetApplyAnyway")
	if want := []string{acmmPreflightGET, acmmApplyPOST}; !slices.Equal(got.methods(), want) {
		t.Errorf("calls = %v, want %v", got.methods(), want)
	}
}

// Set it now follows the #settings/<yaml.key> field anchor the preflight
// returns, the same link the post-apply checklist renders (#20528).
func TestACMMApplyPreflightSetNowDoesNotApply(t *testing.T) {
	got := acmmPreflightScenario(t, "unmetSetNow")
	if want := []string{acmmPreflightGET}; !slices.Equal(got.methods(), want) {
		t.Errorf("calls = %v, want only the preflight", got.methods())
	}
	if got.Hash != "#settings/ioscan.classifier.backend" {
		t.Errorf("hash = %q, want the item's field anchor", got.Hash)
	}
}

func TestACMMApplyPreflightCancel(t *testing.T) {
	got := acmmPreflightScenario(t, "unmetCancel")
	if want := []string{acmmPreflightGET}; !slices.Equal(got.methods(), want) {
		t.Errorf("calls = %v, want only the preflight", got.methods())
	}
}

// The fail-open choice is only offered when the classifier is unmet.
func TestACMMApplyPreflightFailOpenOnlyForClassifier(t *testing.T) {
	got := acmmPreflightScenario(t, "reviewerOnly")
	if want := []string{"Cancel", "Switch anyway"}; !slices.Equal(got.Buttons, want) {
		t.Errorf("buttons = %v, want %v", got.Buttons, want)
	}
	if strings.Contains(got.Body, "fail-open") {
		t.Errorf("body mentions fail-open without an unmet classifier: %q", got.Body)
	}
	if want := []string{acmmPreflightGET, acmmApplyPOST}; !slices.Equal(got.methods(), want) {
		t.Errorf("calls = %v, want %v", got.methods(), want)
	}
}
