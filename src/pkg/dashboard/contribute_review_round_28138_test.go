package dashboard

import (
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"
)

// hivecommons/hive#28138: a relay running its own PR review round holds no task
// of this hub's, so the contributor card showed it as idle for the whole round.

func TestServerCapabilities_AdvertisesReviewRound(t *testing.T) {
	if !testContainsString(serverCapabilities(), capReviewRoundV1) {
		t.Fatalf("serverCapabilities() = %v, missing %q", serverCapabilities(), capReviewRoundV1)
	}
}

func TestReviewRoundInFleetSnapshot(t *testing.T) {
	hub, _, _ := reworkHub(t)
	now := time.Now()
	c := fixConn(hub, "alice", nil, now)
	c.lastIdleReason = taskUnavailableNoMatchingWork
	sess := &wsSession{h: hub, contributor: c}

	if fc := snapshotFor(t, hub, "alice"); fc.ReviewRound || fc.ReviewRoundStartedAt != "" || fc.IdleReason == "" {
		t.Fatalf("a relay that reports nothing must read as before: %+v", fc)
	}

	since := now.Add(-20 * time.Minute).UTC().Truncate(time.Second)
	sess.handleReviewRound(WSMessage{Type: "review_round", State: "active", Since: since.Format(time.RFC3339)})
	fc := snapshotFor(t, hub, "alice")
	if !fc.ReviewRound || fc.ReviewRoundStartedAt != since.Format(time.RFC3339) {
		t.Fatalf("review round not on the snapshot: round=%v started=%q", fc.ReviewRound, fc.ReviewRoundStartedAt)
	}
	if fc.IdleReason != "" {
		t.Fatalf("a reviewing relay has no idle reason, got %q", fc.IdleReason)
	}
	if fc.CurrentTask != nil || len(fc.InFlight) != 0 || c.currentTask != nil {
		t.Fatalf("the round must not become a hub task: %+v", fc)
	}

	// A relay that stopped answering heartbeats is not shown as reviewing.
	c.mu.Lock()
	c.lastPong = now.Add(-2 * wsHeartbeatTimeout)
	c.mu.Unlock()
	if fc := snapshotFor(t, hub, "alice"); fc.ReviewRound {
		t.Fatal("a stale relay must not be shown as reviewing")
	}
	c.mu.Lock()
	c.lastPong = now
	c.mu.Unlock()

	sess.handleReviewRound(WSMessage{Type: "review_round", State: "clear"})
	if fc := snapshotFor(t, hub, "alice"); fc.ReviewRound || fc.ReviewRoundStartedAt != "" || fc.IdleReason == "" {
		t.Fatalf("after the round ended: %+v", fc)
	}
}

// Since comes from the relay: a missing, malformed or future value is replaced
// by the time the hub heard about the round.
func TestReviewRoundSinceIsBounded(t *testing.T) {
	hub, _, _ := reworkHub(t)
	for name, since := range map[string]string{
		"missing":   "",
		"malformed": "yesterday",
		"future":    time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	} {
		c := fixConn(hub, name, nil, time.Now())
		before := time.Now()
		(&wsSession{h: hub, contributor: c}).handleReviewRound(WSMessage{Type: "review_round", State: "active", Since: since})
		if c.reviewRoundAt.Before(before) || c.reviewRoundAt.After(time.Now()) {
			t.Errorf("%s since: started at %v, want the time of receipt", name, c.reviewRoundAt)
		}
	}
}

// The report is display only: coverage reads the same during a round, and the
// relay's next ready ends a round whose "clear" was lost.
func TestReviewRoundLeavesCoverageAndReadyClearsIt(t *testing.T) {
	hub, _, relay, sess, read := noWorkRelay(t)
	before := coverageAt(hub, relay, time.Now())
	sess.handleReviewRound(WSMessage{Type: "review_round", State: "active"})
	if got := coverageAt(hub, relay, time.Now()); !reflect.DeepEqual(got, before) {
		t.Fatalf("a review round changed RoleCoverage: %+v, want %+v", got, before)
	}

	sendReady(t, sess, read)
	relay.mu.Lock()
	active := relay.reviewRound
	relay.mu.Unlock()
	if active {
		t.Fatal("a ready must clear the review round")
	}
}

// Every status on the contributor card agrees: the totals, the filter and sort,
// the busy count per person and the pill.
func TestReviewRoundOnContributorCard(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is required")
	}
	body := opsPageBody(t)
	script := `
const assert = require('node:assert/strict');
var clankerFilter = {q: '', who: '', status: '', sort: 'oldest', allWho: false}, CLANKER_WHO_MAX = 8;
var clankerLastList = [], ccKnownClankers = {}, adminEnabled = false, ccOpenPanes = {};
var CLANKER_REWORK_POINTER_TITLE = '';
const els = {};
const document = { getElementById(id) { return els[id] || (els[id] = {}); } };
function renderClankers() {}
function rel() { return '5m ago'; }
function tierBadge() { return ''; }
function ccAdvisorLabel() { return ''; }
function ccPrewalkLabel() { return ''; }
function capabilityLine() { return ''; }
function protocolLine() { return ''; }
function knowledgeLine() { return ''; }
function clankerInterestsLine() { return ''; }
function clankerFailureLine() { return ''; }
function clankerPaneBlock() { return ''; }
function clankerReworkDetailLine() { return ''; }
function ccIssueLinkHTML(item, label) { return '<a>' + label + '</a>'; }
` + jsFunc(t, body, "esc") + "\n" + clankerFilterJS(t, body)
	for _, name := range []string{
		"ccUpdateArmy", "idleReasonLabel", "clankerCapacityLine", "clankerWorkRef", "workRepairLabel",
		"clankerInFlightLines", "clankerIdleLine", "clankerPendingReworkLine",
		"ccPersonName", "clankerBodySections", "clankerCardHTML",
	} {
		script += jsFunc(t, body, name) + "\n"
	}
	script += `
const round = {github_username: 'Alice', connected_at: '2026-12-29T10:00:00Z', review_round: true, review_round_started_at: '2026-12-29T14:31:33Z'};
const idle = {github_username: 'Alice', connected_at: '2026-12-29T11:00:00Z', idle_reason: 'no_matching_work'};
const busy = {github_username: 'Alice', connected_at: '2026-12-29T12:00:00Z', current_task: {repo: 'o/r', number: 1, title: 'x'}};
const fleet = [idle, round, busy];

ccUpdateArmy(fleet);
assert.deepEqual(['working', 'reviewing', 'idle'].map(s => els['cc-army-' + s].textContent), [1, 1, 1], 'totals');
clankerFilter.status = 'reviewing';
assert.deepEqual(clankerView(fleet), [round], 'reviewing filter');
clankerFilter.status = 'idle';
assert.deepEqual(clankerView(fleet), [idle], 'idle filter');
clankerFilter.status = ''; clankerFilter.sort = 'status';
assert.deepEqual(clankerView(fleet), [busy, round, idle], 'status sort');
assert.match(clankerWhoHTML(fleet), /3 relays open, 2 busy/, 'busy count per person');

const html = clankerCardHTML(round);
assert.match(html, /class="clanker-status reviewing">reviewing</, 'pill');
assert.match(html, /reviewing its own pull requests, started 5m ago/, 'Now block');
assert.match(clankerCardHTML(idle), /class="clanker-status idle">idle</, 'a relay that reports nothing is unchanged');
assert.doesNotMatch(clankerCardHTML(idle), /reviewing/);
// The hub's own task decides while the relay holds one.
assert.match(clankerCardHTML(Object.assign({review_round: true}, busy)), /class="clanker-status working">/, 'hub task first');
assert.equal(clankerStatus(Object.assign({review_round: true}, busy)), 'working');
`
	if out, err := exec.Command("node", "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("contributor card during a review round: %v\n%s", err, strings.TrimSpace(string(out)))
	}
}
