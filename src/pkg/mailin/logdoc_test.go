package mailin

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// logDocPath is the operator reference for hive-mx's log lines, the
// "What hive-mx logs" table.
const logDocPath = "../../docs/meetings.md"

// logSourceDirs are the trees whose log calls the table must cover, relative
// to this package (src/pkg/mailin).
var logSourceDirs = []string{".", "../../cmd/hive-mx"}

// logCallRe matches an Info, Warn or Error slog call whose message is a
// "hive-mx: ..." literal. Debug is left out: cmd/hive-mx logs through a
// slog.JSONHandler with no options, whose level is Info, so a Debug line
// never reaches the operator. A message built by concatenation
// ("hive-mx: message "+outcome) yields its literal part, which the table
// still has to contain.
var logCallRe = regexp.MustCompile(`\.(?:Info|Warn|Error)\(\s*"(hive-mx: [^"]*)"`)

// hiveMXLogMessages returns every "hive-mx: ..." message logged by the
// non-test Go files in dirs, keyed by message with one file:line each.
func hiveMXLogMessages(t *testing.T, dirs []string) map[string]string {
	t.Helper()
	found := map[string]string{}
	for _, dir := range dirs {
		paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range paths {
			if strings.HasSuffix(p, "_test.go") {
				continue
			}
			src, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range logCallRe.FindAllSubmatchIndex(src, -1) {
				msg := strings.TrimSpace(string(src[m[2]:m[3]]))
				if _, ok := found[msg]; !ok {
					found[msg] = p
				}
			}
		}
	}
	return found
}

// undocumentedLogMessages lists the messages the doc text does not quote.
// The doc may shorten a line that shares the "hive-mx: " prefix with the one
// before it, as in "`hive-mx: message accepted` / `message rejected`", so a
// message also counts as documented when its text after the prefix appears
// in backticks on its own, so a field name such as `smtp` does not count.
func undocumentedLogMessages(doc string, msgs map[string]string) []string {
	var missing []string
	for msg, where := range msgs {
		short := strings.TrimPrefix(msg, "hive-mx: ")
		if strings.Contains(doc, "`"+msg) || strings.Contains(doc, "`"+short+"`") {
			continue
		}
		missing = append(missing, msg+" ("+where+")")
	}
	return missing
}

// TestLogDocCoversEveryLogLine keeps the "What hive-mx logs" table in
// meetings.md complete. An operator reading hive-mx's log matches lines
// against that table; a line missing from it is one they cannot act on. The
// stale-host-list warning was such a line: while it repeats, mail to a hive
// registered since the last good refresh is refused 550 for good.
func TestLogDocCoversEveryLogLine(t *testing.T) {
	doc, err := os.ReadFile(logDocPath)
	if err != nil {
		t.Fatal(err)
	}
	msgs := hiveMXLogMessages(t, logSourceDirs)
	if len(msgs) < 10 {
		t.Fatalf("found only %d hive-mx log messages; the scan is broken: %v", len(msgs), msgs)
	}
	if missing := undocumentedLogMessages(string(doc), msgs); len(missing) > 0 {
		t.Fatalf("%s's \"What hive-mx logs\" table does not list these log lines; add a row saying when each is logged and what it carries:\n  %s",
			logDocPath, strings.Join(missing, "\n  "))
	}
}

// TestUndocumentedLogMessages checks the matcher itself.
func TestUndocumentedLogMessages(t *testing.T) {
	doc := "| `hive-mx: message accepted` / `message rejected` | x |\n| `hive-mx: listening` | `stopped_at` |"
	msgs := map[string]string{
		"hive-mx: message accepted": "a.go",
		"hive-mx: message rejected": "a.go",
		"hive-mx: listening":        "b.go",
		"hive-mx: stopped":          "c.go",
	}
	got := undocumentedLogMessages(doc, msgs)
	if len(got) != 1 || got[0] != "hive-mx: stopped (c.go)" {
		t.Fatalf("undocumentedLogMessages = %v, want only hive-mx: stopped", got)
	}
}
