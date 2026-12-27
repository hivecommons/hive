package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// Settings lists are edited one entry per line in a text box, and the page
// fills those boxes through esc(). A lost line break shows two entries as one,
// and the next edit of the box saves them as one.
func TestSettingsTextBoxKeepsLineBreaks(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable: the settings text box was not rendered")
	}
	html := indexHTML(t)
	script := jsFunc(t, html, "esc") + "\n" + jsFunc(t, html, "setContributeModelPreferenceFromText") + `
const _configState = { data: { hub: {} } };
let saved = null;
function markDirty(section, key, value) { saved = value; }
setContributeModelPreferenceFromText(esc(["claude-opus-5* gpt-6*-sol*", "claude-fable-5*"].join("\n")));
console.log(JSON.stringify(saved));
console.log(JSON.stringify(esc("a\r\nb\nc")));
console.log(esc("<b> & \"q\" \u0027s\u0027 \u0060t\u0060"));
`
	out, err := exec.Command(node, "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("node failed: %v\n%s", err, out)
	}
	got := strings.Split(strings.TrimSpace(string(out)), "\n")
	want := []string{
		`["claude-opus-5* gpt-6*-sol*","claude-fable-5*"]`,
		`"a\nb\nc"`,
		"&lt;b&gt; &amp; &quot;q&quot; &#39;s&#39; &#96;t&#96;",
	}
	if len(got) != len(want) {
		t.Fatalf("node printed %d lines, want %d:\n%s", len(got), len(want), out)
	}
	for i, what := range []string{"two lines, shown and saved again", "line breaks in the box", "escaped characters"} {
		if got[i] != want[i] {
			t.Errorf("%s = %s, want %s", what, got[i], want[i])
		}
	}
}
