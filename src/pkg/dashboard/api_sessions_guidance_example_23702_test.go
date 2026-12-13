package dashboard

import (
	"encoding/json"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/spekmarker"
)

// checkHandoverExample decodes example the way a publish request is read
// (unknown fields refused) and validates it with the production rules, as
// written and with each kind (hivecommons/hive#23702).
func checkHandoverExample(t *testing.T, where, example string) {
	t.Helper()
	for _, kind := range []string{"", crux.UserSessionPublishKindRFC, crux.UserSessionPublishKindFeature} {
		var body sessionPublishBody
		dec := json.NewDecoder(strings.NewReader(example))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil {
			t.Fatalf("%s: the hand-off example is not a valid publish request: %v\n%s", where, err, example)
		}
		if kind != "" {
			body.Kind = kind
		}
		plan, err := validateSessionPublish(body, func(string) string { return "" })
		if err != nil {
			t.Fatalf("%s: kind %q: validateSessionPublish refused the hand-off example: %v", where, kind, err)
		}
		if len(plan.Tasks) < 2 {
			t.Errorf("%s: the example plan has %d tasks, want two with a dependency", where, len(plan.Tasks))
		}
		m, ok := spekmarker.Parse(plan.RFC.Body)
		if !ok || !m.IsUmbrella() || m.Target != spekmarker.TargetGitHub {
			t.Errorf("%s: the example rfc.body has no GitHub umbrella spek:publish marker (%+v, %v)", where, m, ok)
		}
	}
}

// The example the session guidance and the publish-guidance Send show is a
// request the hive accepts as written.
func TestSessionGuidanceHandoverExampleIsAValidRequest(t *testing.T) {
	exampleRE := regexp.MustCompile("for example `([^`]*)`")
	for where, text := range map[string]string{
		"session guidance":      sessionGuidance("acme/widgets", "abc123", true, crux.UserSessionPublishKindRFC),
		"publish-guidance Send": strings.TrimSpace(sessionGuidancePublishOn),
	} {
		m := exampleRE.FindStringSubmatch(text)
		if m == nil {
			t.Fatalf("%s has no `for example` JSON:\n%s", where, text)
		}
		checkHandoverExample(t, where, m[1])
	}
}

// The Publish spec… dialog shows the same example, read from the shipped
// JavaScript literal.
func TestSessionPublishDialogHandoverExampleIsAValidRequest(t *testing.T) {
	src, err := os.ReadFile("static-src/js/sessions.js")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`const SESSIONS_PUBLISH_HANDOVER_SCHEMA = '((?:[^'\\]|\\.)*)';`).FindSubmatch(src)
	if m == nil {
		t.Fatal("SESSIONS_PUBLISH_HANDOVER_SCHEMA not found in static-src/js/sessions.js")
	}
	// The literal uses only escapes JavaScript and Go read alike (\\, \uXXXX).
	example, err := strconv.Unquote(`"` + strings.ReplaceAll(string(m[1]), `"`, `\"`) + `"`)
	if err != nil {
		t.Fatalf("reading the JavaScript literal: %v", err)
	}
	checkHandoverExample(t, "Publish spec… dialog", example)
	if example != sessionPublishHandoverExample {
		t.Errorf("the dialog example differs from the guidance example:\ndialog:   %s\nguidance: %s", example, sessionPublishHandoverExample)
	}
}
