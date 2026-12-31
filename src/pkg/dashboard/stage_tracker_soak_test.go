package dashboard

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// TestStageTrackerSoakPayload: the `soak` clock a PR row carries wherever
// the lane holds its head for the soak window — the record's own soak
// (NoteSoak) at 060 and 095, the 095 reason fallback for records written
// before it existed, the head the soak was measured on, and nothing off
// the gate.
func TestStageTrackerSoakPayload(t *testing.T) {
	now := time.Date(2026, 10, 28, 20, 30, 0, 0, time.UTC)
	started := now.Add(-18 * time.Minute)
	window := 30 * time.Minute
	rec := func(stage stagelabels.Stage, reason string) stagelabels.Record {
		return stagelabels.Record{Stage: stage, Reason: reason, LastSeen: now.Add(-2 * time.Minute)}
	}
	withSoak := func(r stagelabels.Record, head string) stagelabels.Record {
		r.SoakHead, r.SoakStartedAt, r.SoakWindowSeconds = head, started, int64(window/time.Second)
		return r
	}

	// 095 with the record's soak: the clock is the record's.
	got := stageTrackerSoakFrom(withSoak(rec(stagelabels.PreMergeSoak, "contributor-lane:soaking(remaining=12m0s)"), "abc1234def"), true, "abc1234def", window, now)
	if got == nil || !got.StartedAt.Equal(started) || !got.Until.Equal(started.Add(window)) || got.WindowSeconds != 1800 || got.HeadSHA != "abc1234def" {
		t.Fatalf("095 soak: %+v", got)
	}
	// 060 reviewed while trust blocks the head: the same clock.
	got = stageTrackerSoakFrom(withSoak(rec(stagelabels.Reviewed, "contributor-lane:claim-tier-untrusted"), "abc1234def"), true, "abc1234def", window, now)
	if got == nil || got.WindowSeconds != 1800 || !got.Until.Equal(started.Add(window)) {
		t.Fatalf("060 soak: %+v", got)
	}
	// A new head pushed since: the clock still names the soaked head so
	// the SPA can say the soak restarted.
	got = stageTrackerSoakFrom(withSoak(rec(stagelabels.PreMergeSoak, "contributor-lane:soaking(remaining=12m0s)"), "abc1234def"), true, "fff9999", window, now)
	if got == nil || got.HeadSHA != "abc1234def" {
		t.Fatalf("new head keeps the soaked head: %+v", got)
	}
	// Legacy 095 record (no NoteSoak): the reason's remaining, aged from
	// the sweep, with the configured window.
	got = stageTrackerSoakFrom(rec(stagelabels.PreMergeSoak, "contributor-lane:soaking(remaining=12m0s)"), true, "abc1234def", window, now)
	if got == nil || !got.Until.Equal(now.Add(10*time.Minute)) || got.WindowSeconds != 1800 || !got.StartedAt.Equal(now.Add(10*time.Minute-window)) || got.HeadSHA != "abc1234def" {
		t.Fatalf("legacy 095: %+v", got)
	}
	// No window configured: the window is what is known — the reason's remaining.
	if got = stageTrackerSoakFrom(rec(stagelabels.PreMergeSoak, "contributor-lane:soaking(remaining=12m0s)"), true, "abc", 0, now); got == nil || got.WindowSeconds != 720 {
		t.Fatalf("legacy 095 without config: %+v", got)
	}
	// A legacy record the sweep never stamped (no LastSeen): there is no
	// anchor to place the deadline on, so no clock — a now-derived one
	// would move the payload, and its ETag, on every rebuild
	// (hivecommons/hive#28840).
	if got = stageTrackerSoakFrom(stagelabels.Record{Stage: stagelabels.PreMergeSoak, Reason: "contributor-lane:soaking(remaining=12m0s)"}, true, "abc", window, now); got != nil {
		t.Fatalf("legacy 095 without LastSeen must ship no clock: %+v", got)
	}
	// Off the gate, or no soak recorded at 060: nothing.
	for _, st := range []stagelabels.Stage{stagelabels.ReviewPending, stagelabels.Fixing, stagelabels.MergeQueue, stagelabels.ReadyForHumanMerge} {
		if got = stageTrackerSoakFrom(withSoak(rec(st, ""), "abc"), true, "abc", window, now); got != nil {
			t.Errorf("%v must carry no soak: %+v", st, got)
		}
	}
	if got = stageTrackerSoakFrom(rec(stagelabels.Reviewed, "check-pending"), true, "abc", window, now); got != nil {
		t.Errorf("060 without a soak: %+v", got)
	}
	if got = stageTrackerSoakFrom(stagelabels.Record{}, false, "abc", window, now); got != nil {
		t.Errorf("no record: %+v", got)
	}
}

// TestStageTrackerSoakInPayload: buildStageTracker stamps `soak` on the PR
// row (from the record's NoteSoak, with the configured window) and mirrors
// it onto the issue's nested linked PR; the JSON shape is the one the SPA
// reads.
func TestStageTrackerSoakInPayload(t *testing.T) {
	now := time.Date(2026, 10, 28, 20, 30, 0, 0, time.UTC)
	s, store := stageTrackerFixture(t, now)
	s.sweepState = func() automerge.SweepState { return automerge.SweepState{NextFloorAt: now.Add(90 * time.Second)} }
	if s.deps == nil {
		s.deps = &Dependencies{}
	}
	s.deps.Config = &config.Config{}
	s.deps.Config.AutoMerge.ContributorLane.SoakMinutes = 45

	// A 095 record written before NoteSoak existed (the countdown in its
	// reason, no clock): the reason fallback with the 45m window.
	store.ClearSoak(stagelabels.Key("acme/console", 102))
	store.Observe(stagelabels.Key("acme/console", 102), stagelabels.PreMergeSoak, "contributor-lane:soaking(remaining=7m0s)")
	pr := trackerItem(t, s.buildStageTracker(s.status, store, now), "pr", 102)
	if pr.Soak == nil || pr.Soak.WindowSeconds != 45*60 || !pr.Soak.Until.Equal(now.Add(7*time.Minute)) {
		t.Fatalf("PR 102 soak from reason: %+v", pr.Soak)
	}
	// The pass records the soak: the record's clock wins.
	started := now.Add(-20 * time.Minute)
	store.Observe(stagelabels.Key("acme/console", 102), stagelabels.PreMergeSoak, "contributor-lane:soaking")
	store.NoteSoak(stagelabels.Key("acme/console", 102), "abc1234def", started, 30*time.Minute)
	resp := s.buildStageTracker(s.status, store, now)
	pr = trackerItem(t, resp, "pr", 102)
	if pr.Soak == nil || !pr.Soak.StartedAt.Equal(started) || !pr.Soak.Until.Equal(started.Add(30*time.Minute)) || pr.Soak.WindowSeconds != 1800 || pr.Soak.HeadSHA != "abc1234def" {
		t.Fatalf("PR 102 soak: %+v", pr.Soak)
	}
	raw, err := json.Marshal(pr)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"soak":{`, `"started_at":"2026-10-28T20:10:00Z"`, `"until":"2026-10-28T20:40:00Z"`, `"window_s":1800`, `"head_sha":"abc1234def"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("PR 102 json missing %s: %s", want, raw)
		}
	}
	// Issue 7 mirrors PR 102.
	issue := trackerItem(t, resp, "issue", 7)
	var lp *StageTrackerLinkedPR
	for i := range issue.LinkedPRs {
		if issue.LinkedPRs[i].Number == 102 {
			lp = &issue.LinkedPRs[i]
		}
	}
	if lp == nil || lp.Soak == nil || lp.Soak.HeadSHA != "abc1234def" {
		t.Fatalf("nested PR 102 must mirror soak: %+v", issue.LinkedPRs)
	}
	// Off the gate: no soak.
	if off := trackerItem(t, resp, "pr", 103); off.Soak != nil {
		t.Errorf("PR 103 (050) must carry no soak: %+v", off.Soak)
	}
	// A 060 record the pass marked soaking (trust blocks the head) carries
	// the clock too.
	store.Observe(stagelabels.Key("acme/console", 103), stagelabels.Reviewed, "contributor-lane:claim-tier-untrusted")
	store.NoteSoak(stagelabels.Key("acme/console", 103), "0123456789", started, 30*time.Minute)
	s.status.Repos[0].OpenPrs[2] = FrontendPR{PullRequest: github.PullRequest{Number: 103, Title: "Relay PR", Author: "zoe", HiveAttributed: true, HeadSHA: "0123456789", Labels: []string{"stage/060-reviewed"}}}
	s.UpdateStatus(s.status)
	pr = trackerItem(t, s.buildStageTracker(s.status, store, now), "pr", 103)
	if pr.Stage != 60 || pr.Soak == nil || pr.Soak.HeadSHA != "0123456789" || pr.Soak.WindowSeconds != 1800 {
		t.Fatalf("PR 103 at 060 soak: stage=%d soak=%+v", pr.Stage, pr.Soak)
	}
}

// TestStageTrackerSoakNode: the SPA's soak clock — "Soaking · 12m left"
// counting down in place, "Soaking · complete" past the window and
// "Mergeable · merging now" once the lane's pass is on the soaked head,
// "Soak restarted · new head" when the row's head is not the soaked one,
// the 060 variant keeping its own word with "soak 12m left", the hover
// sentence with the rule, the live time left and the end time, and the
// tick swapping that sentence into the row's titles. The sweep being on
// the PR never hides the clock; the glyph spins only for "Mergeable".
func TestStageTrackerSoakNode(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		`data-ham-soak="1"`, `data-ham-soak-tip="${esc(info.soak)}"`,
		`if (n.getAttribute('data-ham-soak') === '1') { stageTrackerSoakTick(n, nowMs); continue; }`,
		`const clock = stageTrackerSoakClock(src, item, nowMs);`,
		// The 095 caption gets its countdown back where the payload arrives,
		// before any reader of item.caption (#28840).
		`typeof stageTrackerSoakCaptionsLive === 'function') stageTrackerSoakCaptionsLive(data);`,
		// ... and the cue tick keeps those words moving while the poll
		// answers 304 (no body, no re-render).
		`if (typeof stageTrackerSoakCaptionSync === 'function') stageTrackerSoakCaptionSync(el, nowMs);`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html missing soak-clock wiring %q", want)
		}
	}
	// No new spinner markup: the soak words set a cue, the glyph owns the spin.
	if strings.Contains(jsFunc(t, html, "stageTrackerSoakWords"), "cue-spin") || strings.Contains(jsFunc(t, html, "stageTrackerSoakTick"), "cue-spin") {
		t.Error("the soak clock must not add its own spinning glyph")
	}
	// The owner's words (hivecommons/hive#15575): never "sweep" on a soaking row.
	if src := jsFunc(t, html, "stageTrackerSoakWords"); strings.Contains(src, "sweep ") || strings.Contains(src, "ready —") {
		t.Error("stageTrackerSoakWords must not say \"merge sweep\" or \"ready —\"")
	}
	runStageTrackerRowActionsScript(t, "function esc(s) { return String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/\"/g, '&quot;'); }\n"+
		jsConstLine(t, html, "STAGE_TRACKER_TERMINAL")+"\n"+
		jsConstLine(t, html, "STAGE_TRACKER_PRE_MERGE_SOAK")+"\n"+
		jsConstLine(t, html, "STAGE_TRACKER_MERGE_GATE_WORD")+"\n"+
		jsConstBlock(t, html, "STAGE_TRACKER_GATE_REASON_WORDS")+"\n"+
		jsConstBlock(t, html, "STAGE_TRACKER_ICONS")+"\n"+
		jsFunc(t, html, "stageTrackerIcon")+"\n"+
		jsFunc(t, html, "stageTrackerAgoText")+"\n"+
		jsFunc(t, html, "stageTrackerMergeGateStateOf")+"\n"+
		jsFunc(t, html, "stageTrackerShortLeft")+"\n"+
		jsFunc(t, html, "stageTrackerGateReasonText")+"\n"+
		stageTrackerMergeGateInfoJS(t, html)+"\n"+
		jsFunc(t, html, "stageTrackerMergeGateWordHtml")+"\n"+
		jsFunc(t, html, "stageTrackerGateCueHtml")+"\n"+
		jsFunc(t, html, "stageTrackerGateCountdownSync")+"\n"+
		jsConstLine(t, html, "STAGE_TRACKER_SOAK_CAPTION")+"\n"+
		jsFunc(t, html, "stageTrackerSoakLeft")+"\n"+
		jsFunc(t, html, "stageTrackerSoakTailOf")+"\n"+
		jsFunc(t, html, "stageTrackerSoakCaptionLive")+"\n"+
		jsFunc(t, html, "stageTrackerSoakCaptionsLive")+"\n"+
		jsFunc(t, html, "stageTrackerSoakCaptionSync")+"\n"+
		jsFunc(t, html, "stageTrackerSoakSwapText")+"\n"+`
const assert = require('assert');
var stageTrackerItemKey = it => (it.repo || '') + '/' + (it.kind || '') + '#' + (Number(it.number) || 0);
var _stageTracker = null;
const now = Date.parse('2026-10-28T20:30:00Z');
const iso = ms => new Date(ms).toISOString();
const ends = stageTrackerClockText(now + 12 * 60000 + 30000);
assert.ok(/\d:\d\d/.test(ends), 'clock text: ' + ends);

// #15174 at 095: admitted, the sweep is on it now, 12m30s of the 30m window left.
const soaking = { repo: 'hivecommons/hive', number: 15174, kind: 'pr', stage: 95, head: 'abc1234def0',
  soak: { started_at: iso(now - 17.5 * 60000), until: iso(now + 12.5 * 60000), window_s: 1800, head_sha: 'abc1234def0' },
  merge_gate: { state: 'soaking', sweep_running: true, last_sweep_at: iso(now - 20000) } };
let info = stageTrackerMergeGateInfo(soaking, now);
assert.strictEqual(info.word, 'Soaking'); assert.strictEqual(info.detail, '13m left', 'the sweep running never hides the clock');
assert.strictEqual(info.cue, 'soaking');
assert.strictEqual(info.tip, 'Head abc1234 must sit 30 minutes without new commits before the hive merges it · 12m 30s left · soak ends ' + ends + ' Last checked 20s ago.');
assert.strictEqual(info.until, now + 12.5 * 60000);
const cue = stageTrackerGateCueHtml(soaking, now);
assert.ok(!cue.includes('cue-spin') && cue.includes('data-gate-cue="soaking"'), 'static glyph: ' + cue);
let html = stageTrackerMergeGateWordHtml(soaking, now);
assert.ok(html.includes('data-ham-soak="1" data-ham-until="' + (now + 12.5 * 60000) + '" data-ham-until-kind="soaking" data-ham-soak-window="1800" data-ham-soak-head="abc1234def0" data-ham-soak-restarted="0"'), html);
assert.ok(html.endsWith('>· 13m left</span></span>'), html);

// Past the window and the lane's pass has not come: "Soaking · complete"; the next pass is hover-only.
const soaked = Object.assign({}, soaking, { soak: Object.assign({}, soaking.soak, { until: iso(now - 60000) }), merge_gate: { state: 'soaking', last_sweep_at: iso(now - 20000), next_sweep_at: iso(now + 3 * 60000) } });
info = stageTrackerMergeGateInfo(soaked, now);
assert.strictEqual(info.word, 'Soaking'); assert.strictEqual(info.detail, 'complete'); assert.strictEqual(info.cue, 'soaking');
assert.strictEqual(info.until, now - 60000, 'the clock stays on the node so the tick can keep the next-sweep words fresh');
assert.ok(info.tip.startsWith('Head abc1234 sat 30 minutes without new commits — soaked since ' + stageTrackerClockText(now - 60000) + '. Soak complete — merges on the next pass (next pass in 3m).'), info.tip);
// The lane's pass on a soaked head: Mergeable, spinning, "merging now".
const mergeable = stageTrackerMergeGateInfo(Object.assign({}, soaked, { merge_gate: { state: 'soaking', sweep_running: true } }), now);
assert.strictEqual(mergeable.word, 'Mergeable'); assert.strictEqual(mergeable.detail, 'merging now'); assert.strictEqual(mergeable.cue, 'running');
assert.ok(mergeable.tip.endsWith('. Mergeable — merging now.'), mergeable.tip);
assert.ok(stageTrackerGateCueHtml(Object.assign({}, soaked, { merge_gate: { state: 'soaking', sweep_running: true } }), now).includes('cue-spin'));
assert.ok(stageTrackerMergeGateWordHtml(Object.assign({}, soaked, { merge_gate: { state: 'soaking', sweep_running: true } }), now).startsWith('<span class="ham-seg-t">Mergeable <span class="ham-gate-detail"'));
assert.strictEqual(stageTrackerMergeGateInfo(Object.assign({}, soaked, { merge_gate: { state: 'soaking' } }), now).detail, 'complete');
assert.ok(stageTrackerMergeGateInfo(Object.assign({}, soaked, { merge_gate: { state: 'soaking' } }), now).tip.includes('Soak complete — merges on the next pass.'));

// A push since the soak was measured: the soak restarted on the new head.
const pushed = Object.assign({}, soaking, { head: 'ffff0000aaaa' });
info = stageTrackerMergeGateInfo(pushed, now);
assert.strictEqual(info.word, 'Soak restarted'); assert.strictEqual(info.detail, 'new head'); assert.strictEqual(info.until, 0);
assert.ok(info.tip.startsWith('Head abc1234 was replaced by a new push, so the soak starts over on the new head: it must sit 30 minutes without new commits before the hive merges it.'), info.tip);
assert.ok(stageTrackerMergeGateWordHtml(pushed, now).startsWith('<span class="ham-seg-t">Soak restarted <span class="ham-gate-detail" data-ham-soak="1"'));

// 060 reviewed while trust blocks the head (RouteHuman "soak Nm remaining"): the
// stage keeps its word, the detail is the same clock.
const blocked = { repo: 'hivecommons/hive', number: 15180, kind: 'pr', stage: 60, head: '0123456789a', reason: 'contributor-lane:claim-tier-untrusted',
  soak: { started_at: iso(now - 5 * 60000), until: iso(now + 25 * 60000), window_s: 1800, head_sha: '0123456789a' },
  merge_gate: { state: 'gate-pending', reason: 'contributor-lane:claim-tier-untrusted', next_sweep_at: iso(now + 42000) } };
info = stageTrackerMergeGateInfo(blocked, now);
assert.strictEqual(info.word, 'Review passed'); assert.strictEqual(info.detail, 'soak 25m left'); assert.strictEqual(info.cue, 'soaking');
assert.ok(info.tip.startsWith('Head 0123456 must sit 30 minutes without new commits before the hive merges it · 25m left · soak ends '), info.tip);
assert.strictEqual(stageTrackerMergeGateInfo(Object.assign({}, blocked, { soak: Object.assign({}, blocked.soak, { until: iso(now - 1000) }) }), now).detail, 'soak complete');
// Without a soak clock a 060 row reads as before.
assert.strictEqual(stageTrackerMergeGateInfo(Object.assign({}, blocked, { soak: undefined }), now).detail, 'contributor-lane:claim-tier-untrusted');

// An issue row mirrors its covering PR's clock.
const issue = { repo: 'hivecommons/hive', number: 9, kind: 'issue', stage: 95, reason: 'open PR #15174 covers it (PR at 095-pre-merge-soak)', linked_prs: [soaking] };
assert.strictEqual(stageTrackerMergeGateInfo(issue, now).detail, '13m left');

// The tick: the words and the hover follow the clock, in place, no re-render.
const attrsOf = h => { const o = {}; h.replace(/ (data-[a-z-]+)="([^"]*)"/g, (m, k, v) => { o[k] = v.replace(/&quot;/g, '"').replace(/&lt;/g, '<').replace(/&amp;/g, '&'); }); return o; };
const node = (h, li) => ({ attrs: attrsOf(h), textContent: '', getAttribute(k) { return this.attrs[k] === undefined ? null : this.attrs[k]; }, setAttribute(k, v) { this.attrs[k] = v; }, closest() { return li; } });
const tip0 = stageTrackerMergeGateInfo(soaking, now).tip.replace(' Last checked 20s ago.', '');
const glyph = { attrs: { title: tip0, 'aria-label': tip0 }, getAttribute(k) { return this.attrs[k] === undefined ? null : this.attrs[k]; }, setAttribute(k, v) { this.attrs[k] = v; } };
const li = { attrs: { title: 'Soaking — ' + tip0 + ' Last checked 20s ago.' }, getAttribute(k) { return this.attrs[k] === undefined ? null : this.attrs[k]; }, setAttribute(k, v) { this.attrs[k] = v; }, querySelectorAll() { return [glyph]; } };
const n = node(stageTrackerMergeGateWordHtml(soaking, now), li);
assert.strictEqual(n.attrs['data-ham-soak-tip'], tip0);
stageTrackerGateCountdownSync({ querySelectorAll: () => [n] }, now + 5 * 60000);
assert.strictEqual(n.textContent, '· 8m left');
const tip5 = 'Head abc1234 must sit 30 minutes without new commits before the hive merges it · 7m 30s left · soak ends ' + ends;
assert.strictEqual(li.attrs.title, 'Soaking — ' + tip5 + ' Last checked 20s ago.', 'the chevron hover carries the live time left');
assert.strictEqual(glyph.attrs.title, tip5); assert.strictEqual(glyph.attrs['aria-label'], tip5);
assert.strictEqual(n.attrs['data-ham-soak-tip'], tip5);
// Past the window the pill flips to Mergeable (the pass was on it) without a payload — the word too.
const wordNode = { nodeType: 3, textContent: 'Soaking ' };
n.previousSibling = wordNode;
stageTrackerGateCountdownSync({ querySelectorAll: () => [n] }, now + 13 * 60000);
assert.strictEqual(n.textContent, '· merging now');
assert.strictEqual(wordNode.textContent, 'Mergeable ');
assert.ok(li.attrs.title.startsWith('Soaking — Head abc1234 sat 30 minutes without new commits — soaked since ' + ends + '. Mergeable — merging now.'), li.attrs.title);
// Short / long forms.
assert.deepStrictEqual([stageTrackerSoakLeftText(45000), stageTrackerSoakLeftText(750000), stageTrackerSoakLeftText(3900000), stageTrackerSoakLeftText(0)], ['45s', '12m 30s', '1h 05m', '']);

// The 095 caption's countdown is the page's, not the payload's (#28840):
// the server ships the countdown-free constant, the page appends the time
// left from the same end time the headline uses — for the PR row, the
// issue caption that embeds it and the nested linked_prs copy.
assert.strictEqual(STAGE_TRACKER_SOAK_CAPTION, 'Admitted by the automerge lane; soaking');
const soakCap = { repo: 'hivecommons/hive', number: 15174, kind: 'pr', stage: 95, caption: 'Admitted by the automerge lane; soaking', soak: soaking.soak, merge_gate: soaking.merge_gate };
assert.strictEqual(stageTrackerSoakCaptionLive(soakCap, now), 'Admitted by the automerge lane; soaking — 13m left');
// Past the window the server's sentence already says so; no append, and
// a caption from an older server (countdown shipped) is left alone.
const doneCap = Object.assign({}, soakCap, { caption: 'Admitted by the automerge lane; soak complete — merges on the next pass', soak: Object.assign({}, soaking.soak, { until: iso(now - 60000) }) });
assert.strictEqual(stageTrackerSoakCaptionLive(doneCap, now), 'Admitted by the automerge lane; soak complete — merges on the next pass');
assert.strictEqual(stageTrackerSoakCaptionLive(Object.assign({}, soakCap, { caption: 'Admitted by the automerge lane; soaking — 12m left' }), now), 'Admitted by the automerge lane; soaking — 12m left');
// An unrelated caption never gains a tail.
assert.strictEqual(stageTrackerSoakCaptionLive({ caption: 'Covered by PR #5 — soaking' }, now), 'Covered by PR #5 — soaking');
// An issue row carries no clock of its own; its covering PR's serves.
const issueCap = { repo: 'hivecommons/hive', number: 9, kind: 'issue', stage: 95, caption: 'Covered by PR #15174 — Admitted by the automerge lane; soaking', linked_prs: [soakCap] };
assert.strictEqual(stageTrackerSoakCaptionLive(issueCap, now), 'Covered by PR #15174 — Admitted by the automerge lane; soaking — 13m left');
// The payload pass walks rows and their nested linked_prs, once.
const board = { items: [Object.assign({}, soakCap), Object.assign({}, issueCap, { linked_prs: [Object.assign({}, soakCap)] }), { caption: 'Covered by PR #5 — soaking' }] };
stageTrackerSoakCaptionsLive(board, now);
assert.strictEqual(board.items[0].caption, 'Admitted by the automerge lane; soaking — 13m left');
assert.strictEqual(board.items[1].caption, 'Covered by PR #15174 — Admitted by the automerge lane; soaking — 13m left');
assert.strictEqual(board.items[1].linked_prs[0].caption, 'Admitted by the automerge lane; soaking — 13m left');
assert.strictEqual(board.items[2].caption, 'Covered by PR #5 — soaking');
// The cue tick keeps those words moving while the poll answers 304
// (#28840): no body arrives, so nothing re-renders; the tick re-derives
// each tailed caption's tail from the same end time and swaps it through
// the row's text nodes and title / aria-label attributes, in place.
_stageTracker = board;
const txt = v => ({ nodeType: 3, nodeValue: v });
const el = (attrs, children) => ({ attrs: attrs || {}, childNodes: children || [], getAttribute(k) { return this.attrs[k] === undefined ? null : this.attrs[k]; }, setAttribute(k, v) { this.attrs[k] = v; } });
const noteIcon = el({ title: 'Hive note: Admitted by the automerge lane; soaking — 13m left', 'aria-label': 'Hive note: Admitted by the automerge lane; soaking — 13m left' });
const row = el({ 'data-ham-key': 'hivecommons/hive/pr#15174', title: 'Pre-merge soak — 13m left · Admitted by the automerge lane; soaking — 13m left' },
  [txt('Pre-merge soak — 13m left'), el({ 'class': 'ham-current-stage' }, [txt('Admitted by the automerge lane; soaking — 13m left')]), noteIcon]);
const panel = { querySelectorAll: () => [row] };
// 5 minutes on, no payload: the words follow the clock.
stageTrackerSoakCaptionSync(panel, now + 5 * 60000);
assert.strictEqual(board.items[0].caption, 'Admitted by the automerge lane; soaking — 8m left');
// The same PR is also the issue row's nested linked_prs entry: one key,
// two objects, both re-tailed.
assert.strictEqual(board.items[1].linked_prs[0].caption, 'Admitted by the automerge lane; soaking — 8m left');
assert.strictEqual(row.childNodes[0].nodeValue, 'Pre-merge soak — 8m left');
assert.strictEqual(row.attrs.title, 'Pre-merge soak — 8m left · Admitted by the automerge lane; soaking — 8m left');
assert.strictEqual(row.childNodes[1].childNodes[0].nodeValue, 'Admitted by the automerge lane; soaking — 8m left');
assert.strictEqual(noteIcon.attrs.title, 'Hive note: Admitted by the automerge lane; soaking — 8m left');
assert.strictEqual(noteIcon.attrs['aria-label'], 'Hive note: Admitted by the automerge lane; soaking — 8m left');
// A row the panel no longer draws keeps its payload caption for the next
// full render; nothing throws.
assert.strictEqual(board.items[1].caption, 'Covered by PR #15174 — Admitted by the automerge lane; soaking — 13m left');
// Past the window the tail leaves — no frozen countdown under a 304.
stageTrackerSoakCaptionSync(panel, now + 13 * 60000);
assert.strictEqual(board.items[0].caption, 'Admitted by the automerge lane; soaking');
assert.strictEqual(row.childNodes[0].nodeValue, 'Pre-merge soak');
assert.strictEqual(row.attrs.title, 'Pre-merge soak · Admitted by the automerge lane; soaking');
console.log('soak clock ok');
`)
}

// TestStageTrackerSoakCaptionMatchesJS: the page appends its countdown only
// to a caption that ends with STAGE_TRACKER_SOAK_CAPTION
// (stageTrackerSoakCaptionLive's endsWith check), so the JS sentence must
// stay byte-for-byte the server's stageTrackerSoakCaptionSoaking — in the
// source and in the built page — or the tail silently stops showing while
// each side's own tests still pass. The reserved-pod-keys guard shape
// (TestSandboxReservedPodKeysMatchJS).
func TestStageTrackerSoakCaptionMatchesJS(t *testing.T) {
	want := "const STAGE_TRACKER_SOAK_CAPTION = '" + stageTrackerSoakCaptionSoaking + "';"
	for _, name := range []string{"static-src/js/tracker-words-stage.js", "static/index.html"} {
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(src), want) {
			t.Errorf("%s is missing %q", name, want)
		}
	}
}

// TestStageTrackerSoakCaptionFromDeadline (hivecommons/hive#15729): the
// 095 caption is worked out from the record's soak deadline — a sweep
// that re-reads the same reason moves nothing — and never says "0s left".
// While the window runs it is the countdown-free constant (the page
// appends " — Xm left" from the same deadline, stageTrackerSoakCaptionLive,
// so the serialized body keeps its ETag, hivecommons/hive#28840); past it,
// "soak complete — merges on the next pass". The note's age is the stage
// entry while soaking and the deadline once the soak is complete. A
// record written before the deadline existed still reads its
// `soaking(remaining=…)` reason aged from the sweep that wrote it.
func TestStageTrackerSoakCaptionFromDeadline(t *testing.T) {
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	entered := now.Add(-40 * time.Minute)
	rec := stagelabels.Record{Stage: stagelabels.PreMergeSoak, Reason: "contributor-lane:soaking", EnteredAt: entered, ReasonChangedAt: entered, LastSeen: now.Add(-30 * time.Second),
		SoakHead: "abc", SoakStartedAt: now.Add(-20 * time.Minute), SoakWindowSeconds: 1800}
	if got := stageTrackerSoakCaption(rec, now); got != "Admitted by the automerge lane; soaking" {
		t.Fatalf("caption = %q", got)
	}
	if until, ok := stageTrackerSoakUntil(rec); !ok || !until.Equal(now.Add(10*time.Minute)) {
		t.Fatalf("deadline = %v ok=%v, want 10m from now", until, ok)
	}
	if at := stageTrackerNoteChangedAt(rec, now); !at.Equal(entered) {
		t.Fatalf("note changed at %v, want stage entry %v", at, entered)
	}
	// A later sweep re-reads the reason: LastSeen moves, nothing else does.
	later := rec
	later.LastSeen = now
	if a, b := stageTrackerNoteChangedAt(rec, now), stageTrackerNoteChangedAt(later, now); !a.Equal(b) {
		t.Fatalf("a re-read moved the note's age: %v → %v", a, b)
	}
	// A minute later the caption is the same stable sentence: the countdown
	// lives in the page, not in the serialized body.
	if got := stageTrackerSoakCaption(later, now.Add(time.Minute)); got != "Admitted by the automerge lane; soaking" {
		t.Fatalf("a minute later: %q", got)
	}
	// At and past the deadline: the sentence flips, once; the note changed at the deadline.
	deadline := rec.SoakStartedAt.Add(30 * time.Minute)
	for _, at := range []time.Time{deadline, deadline.Add(90 * time.Second)} {
		if got := stageTrackerSoakCaption(rec, at); got != "Admitted by the automerge lane; soak complete — merges on the next pass" {
			t.Fatalf("at %v: %q", at, got)
		}
		if until, ok := stageTrackerSoakUntil(rec); !ok || !until.Equal(deadline) {
			t.Fatalf("at %v: deadline = %v ok=%v, want %v", at, until, ok, deadline)
		}
		if got := stageTrackerNoteChangedAt(rec, at); !got.Equal(deadline) {
			t.Fatalf("at %v: note changed at %v, want the deadline %v", at, got, deadline)
		}
	}
	// A new reason class at the same stage dates the note from then.
	held := rec
	held.Reason, held.ReasonChangedAt = "release-hold", now.Add(-time.Minute)
	if at := stageTrackerNoteChangedAt(held, now); !at.Equal(now.Add(-time.Minute)) {
		t.Fatalf("note changed at %v", at)
	}
	// No clock yet (the pass that admitted the head has not written one):
	// the generic caption stands.
	bare := stagelabels.Record{Stage: stagelabels.PreMergeSoak, Reason: "contributor-lane:soaking", EnteredAt: entered}
	if got := stageTrackerSoakCaption(bare, now); got != "" {
		t.Fatalf("no clock: %q", got)
	}
	if at := stageTrackerNoteChangedAt(bare, now); !at.Equal(entered) {
		t.Fatalf("no ReasonChangedAt falls back to EnteredAt: %v", at)
	}
	// Legacy record: the remaining in the reason, aged from the sweep.
	legacy := stagelabels.Record{Stage: stagelabels.PreMergeSoak, Reason: "contributor-lane:soaking(remaining=12m0s)", EnteredAt: entered, LastSeen: now.Add(-5 * time.Minute)}
	if got := stageTrackerSoakCaption(legacy, now); got != "Admitted by the automerge lane; soaking" {
		t.Fatalf("legacy caption = %q", got)
	}
	if got := stageTrackerSoakCaption(legacy, now.Add(8*time.Minute)); got != "Admitted by the automerge lane; soak complete — merges on the next pass" {
		t.Fatalf("legacy past deadline = %q", got)
	}
	// A note never dates from the future.
	if at := stageTrackerNoteChangedAt(stagelabels.Record{Stage: stagelabels.Reviewed, EnteredAt: now.Add(time.Hour)}, now); !at.Equal(now) {
		t.Fatalf("future entry clamped: %v", at)
	}
}
