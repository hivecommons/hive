package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#28611 part 2: a 095 record with no soak clock is still
// soaking. The merge gate tells a clock that ran out (soak_over) from no clock
// at all, and the Simple row says "Soaking" unless the soak is known to be
// over.
func TestStageTrackerSoakWithoutClock28611(t *testing.T) {
	now := time.Date(2026, 12, 30, 13, 43, 0, 0, time.UTC)
	idle := automerge.SweepState{}
	noClock := stagelabels.Record{Stage: stagelabels.PreMergeSoak, Reason: "reviewer-verdict:requires_human:human-approved@Danathar", LastSeen: now.Add(-time.Minute)}
	mg := stageTrackerMergeGate("projectbluefin/documentation", 2070, stagelabels.PreMergeSoak, noClock, true, idle, now)
	if mg == nil || mg.State != MergeGateStateSoaking || mg.SoakUntil != nil || mg.SoakOver {
		t.Fatalf("095 with no clock: %+v, want soaking with no time and not over", mg)
	}
	over := noClock
	over.SoakHead, over.SoakStartedAt, over.SoakWindowSeconds = "f04c0c9b", now.Add(-time.Hour), 30*60
	if mg = stageTrackerMergeGate("projectbluefin/documentation", 2070, stagelabels.PreMergeSoak, over, true, idle, now); mg == nil || !mg.SoakOver || mg.SoakUntil != nil {
		t.Fatalf("095 whose clock ran out: %+v, want soak_over", mg)
	}
	running := over
	running.SoakStartedAt = now.Add(-10 * time.Minute)
	// #28881: the payload ships the soak's end, never seconds left, so a
	// rebuild that changed nothing keeps its ETag; the page works the
	// countdown out from the end time.
	if mg = stageTrackerMergeGate("projectbluefin/documentation", 2070, stagelabels.PreMergeSoak, running, true, idle, now); mg == nil || mg.SoakOver || mg.SoakUntil == nil || !mg.SoakUntil.Equal(now.Add(20*time.Minute)) {
		t.Fatalf("095 soaking with 20m left: %+v, want soak_until now+20m and not over", mg)
	}

	var src strings.Builder
	for _, f := range []string{"static-src/js/tracker-words-core.js", "static-src/js/tracker-words-stage.js", "static-src/js/tracker-row-simple.js"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src.Write(b)
		src.WriteString("\n")
	}
	// The three tracker files together outrun the kernel's per-argument limit
	// for `node -e` (128 KiB, MAX_ARG_STRLEN: fork/exec fails with "argument
	// list too long"), so the script goes through a file, like the package's
	// other big node scripts (acmm_merge_queue_test.go).
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — the soak-word behaviour was NOT executed by this run")
	}
	path := filepath.Join(t.TempDir(), "soak-words.js")
	if err := os.WriteFile(path, []byte(src.String()+`
const assert = require('assert');
const merge = { stage: 'Merge queue', fact: '' };
assert.strictEqual(stageTrackerSimpleWords(merge, { stage: 95, merge_gate: { state: 'soaking' } }, 0), 'Soaking', 'no clock: still soaking');
assert.strictEqual(stageTrackerSimpleWords(merge, { stage: 95, merge_gate: { state: 'soaking', soak_until: new Date(Date.now() + 600000).toISOString() } }, 0), 'Soaking · 10m left');
assert.strictEqual(stageTrackerSimpleWords(merge, { stage: 95, merge_gate: { state: 'soaking', soak_over: true } }, 2), 'Merge queue · 2nd', 'a soak that is over leaves the row its place');
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path).CombinedOutput(); err != nil {
		t.Fatalf("soak-word behaviour check failed:\n%s", strings.TrimSpace(string(out)))
	}
}

// hivecommons/hive#28611 part 3: the "Why you" line is the warning yellow
// each skin sets, its links still read as links, and the other lines that
// share .ham-simple-why keep their color. The why-you declarations ride the
// externalized main script — stageTrackerSimpleWhyStyles mounts them —
// because the served shell is capped at 1 MiB (#23619) and had no bytes
// left for them; they must not move back into tracker.css.
func TestStageTrackerWhyYouIsYellow28611(t *testing.T) {
	css, err := os.ReadFile("static-src/css/tracker.css")
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`\.ham-simple-why-you`).Match(css) {
		t.Fatal("tracker.css: the why-you rules must ride the externalized main script (the served shell is capped at 1 MiB, #23619), not the shell")
	}
	if !regexp.MustCompile(`\.ham-simple-why \{[^}]*color: var\(--text\);`).Match(css) {
		t.Fatal("tracker.css: the shared .ham-simple-why lines must keep --text")
	}
	src, err := os.ReadFile("static-src/js/tracker-row-simple.js")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`\.ham-simple-why-you \{ color: var\(--status-warn\); \}`).Match(src) {
		t.Fatal("tracker-row-simple.js: .ham-simple-why-you must use var(--status-warn)")
	}
	if !regexp.MustCompile(`\.ham-simple-why-you \.ham-ref \{ color: inherit; text-decoration: underline; \}`).Match(src) {
		t.Fatal("tracker-row-simple.js: links in the Why you line must keep the line's color and an underline")
	}
	runNodeScript(t, `
const esc = v => String(v == null ? '' : v).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
const stageTrackerRefOf = it => it.repo + '#' + it.number;
global.window = { _hiveGitHubLogin: 'ann' };
let whyStyle = null;
const document = {
  head: { appendChild: el => { whyStyle = el; } },
  getElementById: id => (id === 'ham-simple-why-style' ? whyStyle : null),
  createElement: () => ({ id: '', textContent: '' }),
};
`+string(src)+`
const assert = require('assert');
const pr = { kind: 'pr', repo: 'acme/api', number: 7, url: 'https://github.com/acme/api/pull/7' };
const ask = extra => Object.assign({ stage: 'Review', fact: 'passed', needs_decision: true, approve: 'decide:approve', why: 'A security flag stands on this pull request: it needs your security sign-off. See #5.' }, extra);
const classes = html => [...html.matchAll(/<p class="([^"]*)"/g)].map(m => m[1]);
assert.deepStrictEqual(classes(stageTrackerSimpleWhyHtml(pr, ask())), ['ham-simple-why ham-simple-why-you']);
assert.deepStrictEqual(classes(stageTrackerSimpleWhyHtml(pr, ask({ facts: 'CI green.' }))), ['ham-simple-why ham-simple-why-you', 'ham-simple-why'], 'the facts line under it keeps its color');
assert.deepStrictEqual(classes(stageTrackerSimpleWhyHtml(pr, ask({ waits_for: 'sam' }))), ['ham-simple-why'], 'a row that waits for somebody else keeps its color');
assert.ok(stageTrackerSimpleWhyHtml(pr, ask()).includes('<a class="ham-ref" href="https://github.com/acme/api/issues/5"'), 'links stay links');
assert.ok(whyStyle, 'the why-you styles mount one style element in the document head');
assert.match(whyStyle.textContent, /\.ham-simple-why-you \{ color: var\(--status-warn\); \}/);
assert.match(whyStyle.textContent, /\.ham-simple-why-you \.ham-ref \{ color: inherit; text-decoration: underline; \}/);
`)
}
