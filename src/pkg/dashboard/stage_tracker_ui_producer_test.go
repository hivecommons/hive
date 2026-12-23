package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// TestStageTrackerProducerText pins the owner's rule on the Hive activity
// monitor: a clanker's relay work under the person's own contributor id says a
// clanker session (with its session id), a dashboard action by that same id
// says a person, and an old item that recorded neither says nothing: no
// confident guess, and no "?" (hivecommons/hive#26485). The words ride the
// row's hover; the row draws no glyph.
func TestStageTrackerProducerText(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH - the activity monitor producer text was NOT executed by this run")
	}
	html := indexHTML(t)
	prelude := stageTrackerRowsPreludeJS(t, html) + jsConstLine(t, html, "STAGE_TRACKER_PRODUCER_KINDS") + jsFunc(t, html, "stageTrackerProducerKind") + jsFunc(t, html, "stageTrackerProducerTip")
	script := prelude + stageTrackerRowsFixtureJS + `

const base = { repo: 'acme/console', number: 7, kind: 'issue', title: 'Fix it', url: 'https://x/7', stage: 20, caption: 'Claimed' };

const item = (over) => Object.assign({}, base, { author: 'clubanderson', author_kind: 'clanker' }, over);

// A relay session holding the work under the person's own contributor id.
const session = item({ actor_kind: 'clanker', actor_session: 'claude' });
assert.strictEqual(stageTrackerProducerTip(session), 'Produced by a clanker session (claude) under this contributor id');
assert.ok(!stageTrackerRowHtml(session, stages, ctx).includes('ham-producer'), 'the row draws no producer glyph');

// A dashboard action by the SAME id.
assert.strictEqual(stageTrackerProducerTip(item({ actor_kind: 'human' })), 'Produced by a person acting in the dashboard under this contributor id');

// An old item recorded neither, and an unrecognized label is never echoed.
assert.strictEqual(stageTrackerProducerTip(item()), '');
assert.strictEqual(stageTrackerProducerTip(item({ actor_kind: 'robot', actor_session: 'x' })), '');
`
	// Over stdin: the lifted fixture exceeds Linux's per-argument limit.
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("producer text harness failed: %v\n%s", err, strings.TrimSpace(string(out)))
	}
}
