package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// TestStageTrackerProducerIndicator executes the row renderer under node with
// the producer helper loaded and pins the owner's rule on the Hive activity
// monitor: a clanker's relay work under the person's own contributor id draws
// the clanker indicator (with its session id), a dashboard action by that same
// id draws human, and an old item that recorded neither draws a visibly
// distinct unknown rather than a confident guess.
func TestStageTrackerProducerIndicator(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH - the activity monitor producer indicator was NOT executed by this run")
	}
	html := indexHTML(t)
	prelude := stageTrackerRowsPreludeJS(t, html) + jsConstLine(t, html, "STAGE_TRACKER_PRODUCER_KINDS") + jsConstLine(t, html, "STAGE_TRACKER_PRODUCER_WORDS") + jsFunc(t, html, "stageTrackerProducerKind") + jsFunc(t, html, "stageTrackerProducerTip") + jsFunc(t, html, "stageTrackerProducerBadgeHtml")
	script := prelude + stageTrackerRowsFixtureJS + `

const base = { repo: 'acme/console', number: 7, kind: 'issue', title: 'Fix it', url: 'https://x/7', stage: 20, caption: 'Claimed' };

// A relay session holding the work under the person's own contributor id.
let row = stageTrackerRowHtml(Object.assign({}, base, { author: 'clubanderson', author_kind: 'clanker', actor_kind: 'clanker', actor_session: 'claude' }), stages, ctx);
assert.ok(row.includes('ham-producer ham-producer-clanker'), 'clanker session draws the clanker indicator: ' + row);
assert.ok(row.includes('ham-producer-session">claude<'), 'the relay session id rides the indicator: ' + row);
assert.ok(!row.includes('ham-producer-human'), 'a clanker session never draws the human indicator');

// A dashboard action by the SAME id.
row = stageTrackerRowHtml(Object.assign({}, base, { author: 'clubanderson', author_kind: 'clanker', actor_kind: 'human' }), stages, ctx);
assert.ok(row.includes('ham-producer ham-producer-human'), 'a dashboard action draws the human indicator: ' + row);
assert.ok(!row.includes('ham-producer-clanker') && !row.includes('ham-producer-session'), 'no clanker mark or session id on a human action: ' + row);

// An old item: neither field on the wire.
row = stageTrackerRowHtml(Object.assign({}, base, { author: 'clubanderson', author_kind: 'clanker' }), stages, ctx);
assert.ok(row.includes('ham-producer ham-producer-unknown'), 'absent means unknown: ' + row);
assert.ok(!row.includes('ham-producer-human') && !row.includes('ham-producer-clanker'), 'unknown is visibly distinct from both: ' + row);
assert.ok(row.includes('aria-label="Producer: unknown"'), 'the unknown indicator says so in words: ' + row);

// An unrecognized label is unknown too, never echoed.
row = stageTrackerRowHtml(Object.assign({}, base, { actor_kind: 'robot', actor_session: 'x' }), stages, ctx);
assert.ok(row.includes('ham-producer ham-producer-unknown') && !row.includes('robot'), 'an unknown actor_kind degrades to unknown: ' + row);

// A nested PR's sub-row draws its own label.
row = stageTrackerRowHtml({ repo: 'acme/console', number: 8, kind: 'issue', title: 'Cover', url: 'https://x/8', stage: 40, caption: 'Covered by PR',
  linked_prs: [{ number: 9, url: 'https://x/9', title: 'fix', author: 'clubanderson', author_kind: 'clanker', actor_kind: 'clanker', actor_session: 'codex' }] }, stages, ctx);
assert.ok(row.includes('ham-producer-clanker') && row.includes('ham-producer-session">codex<'), 'the nested PR sub-row carries its relay session: ' + row);
`
	// Over stdin: the lifted fixture exceeds Linux's per-argument limit.
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("producer indicator harness failed: %v\n%s", err, strings.TrimSpace(string(out)))
	}
}
