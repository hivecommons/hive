package askpolicy

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// The guard that keeps the one rule from regressing (hivecommons/hive#27691).
//
// A label that parks an item on a person may be written only by code that
// asked the rule first. This test walks every non-test Go file under
// src/{pkg,cmd,internal} and fails when a line adds such a label and the
// enclosing function did not go through the park gate (ParkForPerson,
// WithParkIntent) or mark the write as a person's own request
// (PersonParkContext) or a migration (MigrationParkContext) above that line.
//
// It reads source text, so it sees a label named on the line that writes it.
// A label that reaches a write through a variable is caught at run time
// instead: Client.AddLabels drops a park label whose write carries no grant.
//
// To add a producer: build askpolicy.Facts, call ParkForPerson, and write
// only when it admits. Do not add a file to parkWriteAllowed for a new
// producer; the list is for code that copies a park that already stands.

var (
	labelAddRe = regexp.MustCompile(`\.(AddLabels|AddLabelsToIssue|AddLabelsFresh|AddIssueLabels|AddLabel)\(`)
	// The names the park labels go by in the source.
	parkLabelNameRe = regexp.MustCompile(`NeedsHumanLabel\b|issueNeedsHumanLabel\b|WorkflowHandoffParkLabel\b|"needs-human"|"needs-decision"|settings\.HumanLabel\b|issueNeedsDecisionLabel\b|issueNeedsDirectionLabel\b|"stage/045-needs-decision"|"stage/085-needs-decision"`)
	parkGateRe      = regexp.MustCompile(`ParkForPerson\(|WithParkIntent\(|PersonParkContext\(|MigrationParkContext\(`)
	funcStartRe     = regexp.MustCompile(`^func `)
)

// parkWriteAllowed are the files that may name a park label on a label write
// without the gate, each with the reason.
var parkWriteAllowed = map[string]string{
	"pkg/github/park_for_person.go": "the park gate itself",
}

func guardSrcRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// ungatedParkWrites returns "path:line" for every park label write in src
// that no gate call precedes in its function.
func ungatedParkWrites(src string) []int {
	lines := strings.Split(src, "\n")
	var out []int
	for i, line := range lines {
		if !labelAddRe.MatchString(line) || !parkLabelNameRe.MatchString(line) {
			continue
		}
		gated := false
		for j := i; j >= 0; j-- {
			if parkGateRe.MatchString(lines[j]) {
				gated = true
				break
			}
			if funcStartRe.MatchString(lines[j]) {
				break
			}
		}
		if !gated {
			out = append(out, i+1)
		}
	}
	return out
}

func TestOnlyTheParkGateWritesParkLabels(t *testing.T) {
	root := guardSrcRoot(t)
	var found []string
	for _, dir := range []string{"pkg", "cmd", "internal"} {
		base := filepath.Join(root, dir)
		if _, err := os.Stat(base); err != nil {
			continue
		}
		err := filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			if _, ok := parkWriteAllowed[rel]; ok {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, line := range ungatedParkWrites(string(data)) {
				found = append(found, rel+":"+itoa(line))
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	sort.Strings(found)
	if len(found) > 0 {
		t.Fatalf("these lines add a label that parks an item on a person without asking the one rule first:\n  %s\n"+
			"State the item's facts and call github.Client.ParkForPerson (or github.WithParkIntent when the write goes through a wrapper), and write only when it admits. "+
			"See src/docs/one-decision-rule.md.", strings.Join(found, "\n  "))
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

// TestGuardSeesAnUngatedWrite proves the guard would fail on the code it is
// there to stop, and passes the shapes the gate offers.
func TestGuardSeesAnUngatedWrite(t *testing.T) {
	ungated := "package x\n\nfunc park() {\n\tgh.AddLabels(ctx, repo, n, []string{escalation.NeedsHumanLabel})\n}\n"
	if got := ungatedParkWrites(ungated); len(got) != 1 || got[0] != 4 {
		t.Fatalf("an ungated park write was not seen: %v", got)
	}
	gated := "package x\n\nfunc park() {\n\tctx, _, ok := gh.ParkForPerson(ctx, repo, n, intent)\n\tif !ok {\n\t\treturn\n\t}\n\tgh.AddLabels(ctx, repo, n, []string{escalation.NeedsHumanLabel})\n}\n"
	if got := ungatedParkWrites(gated); len(got) != 0 {
		t.Fatalf("a gated park write was reported: %v", got)
	}
	// A gate call in an earlier function does not cover a later one.
	other := "package x\n\nfunc a() {\n\tctx = github.WithParkIntent(ctx, intent)\n}\n\nfunc b() {\n\tgh.AddLabels(ctx, repo, n, []string{\"needs-human\"})\n}\n"
	if got := ungatedParkWrites(other); len(got) != 1 || got[0] != 8 {
		t.Fatalf("a gate call in another function must not cover the write: %v", got)
	}
	// Any other label is nobody's business here.
	plain := "package x\n\nfunc label() {\n\tgh.AddLabels(ctx, repo, n, []string{\"kind/bug\"})\n}\n"
	if got := ungatedParkWrites(plain); len(got) != 0 {
		t.Fatalf("an ordinary label write was reported: %v", got)
	}
}

// TestDashboardMenuOffersOnlyTheRowActions: the page's row menu is built by
// one function (stageTrackerSurfaceMenu in tracker-health.js) from the
// entries the server lists. Every action identifier that function can send is
// one RowActions allows, every menu verb is handled, and no deprecated
// identifier appears in it.
func TestDashboardMenuOffersOnlyTheRowActions(t *testing.T) {
	path := filepath.Join(guardSrcRoot(t), "pkg", "dashboard", "static-src", "js", "tracker-health.js")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading the page's menu source: %v", err)
	}
	src := string(data)
	start := strings.Index(src, "function stageTrackerSurfaceMenu(")
	if start < 0 {
		t.Fatal("stageTrackerSurfaceMenu not found in tracker-health.js")
	}
	body := src[start:]
	if end := strings.Index(body, "\n    }\n"); end > 0 {
		body = body[:end]
	}
	// The approval is a menu entry in one case only: "Unblock" on a blocked
	// issue. Every other set keeps it as a button.
	for _, kind := range []ItemKind{KindPR, KindIssue} {
		for _, entry := range RowActions(kind, false).Menu {
			if entry.Verb == VerbApprove {
				t.Errorf("a %s that is not blocked has the approval in its menu, as %q", kind, entry.Label)
			}
		}
	}
	menu := RowActions(KindIssue, false).WithUnblock().Menu
	if menu[0].Verb != VerbApprove || menu[0].Label != LabelUnblock {
		t.Errorf("a blocked issue's menu opens with %+v, want %q", menu[0], LabelUnblock)
	}
	for _, entry := range menu {
		if !strings.Contains(body, "entry.verb === '"+string(entry.Verb)+"'") {
			t.Errorf("the page's menu does not handle the %q entry", entry.Verb)
		}
	}
	idRe := regexp.MustCompile(`'((?:decide|gate|claim|blocker|wf)[:-][a-z:-]+|hold|release|accept-triage|retry|needs-human)'`)
	seen := 0
	for _, m := range idRe.FindAllStringSubmatch(body, -1) {
		seen++
		verb, ok := VerbOf(m[1])
		if !ok {
			t.Errorf("the page's menu can send %q, which is not one of the row actions", m[1])
			continue
		}
		offered := false
		for _, entry := range menu {
			if entry.Verb == verb {
				offered = true
			}
		}
		if !offered {
			t.Errorf("the page's menu can send %q (%s), which is a button, not a menu entry", m[1], verb)
		}
	}
	if seen == 0 {
		t.Fatal("no action identifiers found in stageTrackerSurfaceMenu: the guard is reading the wrong text")
	}
	for _, id := range DeprecatedRowActions {
		if strings.Contains(body, "'"+id+"'") {
			t.Errorf("the page's menu still offers the deprecated action %q", id)
		}
	}
}

// TestChevronVocabularyIsTheSmallSet: the page's quiet chevron may say only
// the words ChevronWords lists, and the two lists are the same list.
func TestChevronVocabularyIsTheSmallSet(t *testing.T) {
	path := filepath.Join(guardSrcRoot(t), "pkg", "dashboard", "static-src", "js", "tracker-health.js")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading the page's chevron source: %v", err)
	}
	src := string(data)
	m := regexp.MustCompile(`const STAGE_TRACKER_QUIET_WORDS = \[([^\]]*)\];`).FindStringSubmatch(src)
	if m == nil {
		t.Fatal("STAGE_TRACKER_QUIET_WORDS not found in tracker-health.js")
	}
	var page []string
	for _, w := range regexp.MustCompile(`'([^']+)'`).FindAllStringSubmatch(m[1], -1) {
		page = append(page, w[1])
	}
	if strings.Join(page, ",") != strings.Join(ChevronWords, ",") {
		t.Fatalf("the page's chevron words %v differ from askpolicy.ChevronWords %v", page, ChevronWords)
	}
	start := strings.Index(src, "function stageTrackerQuietLabel(")
	if start < 0 {
		t.Fatal("stageTrackerQuietLabel not found in tracker-health.js")
	}
	body := src[start:]
	if end := strings.Index(body, "\n    }\n"); end > 0 {
		body = body[:end]
	}
	allowed := map[string]bool{}
	for _, w := range ChevronWords {
		allowed[w] = true
	}
	for _, w := range regexp.MustCompile(`said = '([^']*)'`).FindAllStringSubmatch(body, -1) {
		if w[1] != "" && !allowed[w[1]] {
			t.Errorf("the quiet chevron can say %q, which is not in ChevronWords", w[1])
		}
	}
	for _, banned := range []string{"wait_until", "updated", "takes it", "waiting for"} {
		if strings.Contains(body, banned) {
			t.Errorf("the quiet chevron reads %q: it must print no time, no name and no reason", banned)
		}
	}
}

// The classes the simple view's lit chevron may carry besides "ham-seg
// active": the merge queue's colour and the worker mark's state. Both set the
// chevron's background; neither is derived from a fact or a suffix word.
var chevronStateClasses = []string{"ham-simple-go", "ham-work-"}

// chevronTextColourRules are the only colour declarations allowed on a simple
// view chevron beyond the standard active and inactive ones, each paired with
// a background of its own that needs it to stay readable.
var chevronTextColourRules = map[string]string{
	".ham-simple .ham-seg.active.ham-work-waiting": "var(--text)",
}

// chevronWordClassRE matches a class named after a chevron word or fact.
var chevronWordClassRE = regexp.MustCompile(`ham-simple-(stuck|hold|blocked|passed|checking|overdue|count|fact|said|red|conflicts)\b`)

// TestChevronTextHasOneColour: every chevron label, its one-word suffix
// included, is drawn in the standard chevron text colour of its state (lit or
// not). Meaning comes from the word, never from a colour: no class is added
// to a chevron for a fact, an outcome or a suffix, and no style sheet rule
// colours chevron text for one.
func TestChevronTextHasOneColour(t *testing.T) {
	root := filepath.Join(guardSrcRoot(t), "pkg", "dashboard", "static-src")
	js, err := os.ReadFile(filepath.Join(root, "js", "tracker-row-simple.js"))
	if err != nil {
		t.Fatalf("reading the row script: %v", err)
	}
	lit := regexp.MustCompile("return `<li class=\"ham-seg active([^\"]*)\"[^\n]*").FindSubmatch(js)
	if lit == nil {
		t.Fatal("the lit chevron's template was not found in tracker-row-simple.js")
	}
	classes := string(lit[1])
	for _, name := range regexp.MustCompile(`'\s*(ham-[a-z-]+)`).FindAllStringSubmatch(classes, -1) {
		allowed := false
		for _, ok := range chevronStateClasses {
			allowed = allowed || name[1] == ok
		}
		if !allowed {
			t.Errorf("the lit chevron can carry the class %q: only %v are allowed, and none may colour its text", name[1], chevronStateClasses)
		}
	}
	for _, source := range []string{"state.fact", "state.outcome", "said", "state.marker"} {
		if strings.Contains(classes, source) {
			t.Errorf("the lit chevron's classes are derived from %s: a fact or suffix must not style the chevron", source)
		}
	}
	if !regexp.MustCompile(`<span class="ham-chevron-copy"><span class="ham-seg-t">\$\{esc\(words\)\}</span></span>`).Match(lit[0]) {
		t.Error("the lit chevron's label is no longer one plain span: the stage and its suffix must share one unstyled label")
	}
	if m := chevronWordClassRE.Find(js); m != nil {
		t.Errorf("the row script names the class %q after a chevron word", m)
	}

	sheets, err := filepath.Glob(filepath.Join(root, "css", "*.css"))
	if err != nil || len(sheets) == 0 {
		t.Fatalf("no style sheets found: %v", err)
	}
	rule := regexp.MustCompile(`([^{}]+)\{([^{}]*)\}`)
	colour := regexp.MustCompile(`(?:^|;)\s*color\s*:\s*([^;]+)`)
	comment := regexp.MustCompile(`(?s)/\*.*?\*/`)
	seen := map[string]bool{}
	for _, sheet := range sheets {
		data, err := os.ReadFile(sheet)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range rule.FindAllStringSubmatch(comment.ReplaceAllString(string(data), ""), -1) {
			value := colour.FindStringSubmatch(m[2])
			for _, selector := range strings.Split(m[1], ",") {
				selector = strings.TrimSpace(selector)
				word := chevronWordClassRE.MatchString(selector)
				simple := strings.Contains(selector, ".ham-simple") && (strings.Contains(selector, ".ham-seg") || strings.Contains(selector, ".ham-chevron-copy"))
				if !word && !simple {
					continue
				}
				if word {
					t.Errorf("%s: the selector %q styles a chevron by its word or fact", filepath.Base(sheet), selector)
					continue
				}
				if value == nil {
					continue
				}
				got := strings.TrimSpace(value[1])
				if want, ok := chevronTextColourRules[selector]; !ok || got != want {
					t.Errorf("%s: %q sets the chevron text colour to %q: chevron text has one colour per state", filepath.Base(sheet), selector, got)
				}
				seen[selector] = true
			}
		}
	}
	for selector := range chevronTextColourRules {
		if !seen[selector] {
			t.Errorf("%q no longer sets a colour: remove it from chevronTextColourRules", selector)
		}
	}
}
