package dashboard

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#25040: the operator's alternative to a forced takeover.
// "Release to the fix queue" clears the adoption request and any claim a
// lane holds on the PR and enqueues it holder-less, so any relay, hive lane
// or person may pick it up. It is offered on the same surfaces as Adopt,
// under the same eligibility gate (stage_tracker_adopt_offer_gate_test.go
// pins the held shapes there).

func TestRepoItemReleaseQueueEnqueuesHolderless(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true, prLabels: []string{delegatedecision.LabelAdoptSupersede}}
	srv, store := takeoverServer(t, mock)
	hub := srv.contributeHub
	now := time.Now()
	key := stagelabels.Key("testorg/testrepo", 8)
	head := "feedfacefeedfacefeedfacefeedfacefeedface"
	store.Observe(key, stagelabels.ReturnedToContributor, "check-failing:lint")
	// A queued Adopt now and a pending reroute: both claims must go.
	store.NoteAdoptionForced(key, "writer", now)
	store.NoteReroute(key, head, "bee2", "writer", "prior reason", now.Add(time.Minute))
	// A nudge's queued fix the author's lane holds: the fresh holder-less
	// copy replaces it, or two lanes could work the same PR.
	hub.fixQueue().Enqueue("someone", fixqueue.Item{Repo: "testorg/testrepo", Number: 8, HeadSHA: head, Author: "someone"})
	hub.rememberFixOwner("someone", fixqueue.Key("testorg/testrepo", 8))

	w := postRepoItemDecision(t, srv, 8, "writer", `{"decision":"release-queue","type":"pr","comment":"anyone may take it"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("release: code=%d body=%s", w.Code, w.Body.String())
	}
	out := decodeDecision(t, w.Body.String())
	if out.Status != "released-to-queue" || out.Result == nil || out.Result.Action != rowActionReleasedToQueue {
		t.Fatalf("response = %+v", out)
	}
	// The adoption request label was removed from the PR.
	if !slices.ContainsFunc(mock.removed, func(l string) bool { return strings.Contains(l, "supersede") }) {
		t.Fatalf("labels removed = %v", mock.removed)
	}
	// The queued Adopt now and the pending reroute are gone.
	rec, _ := store.Get(key)
	if _, forced := rec.AdoptionForced(); forced || rec.Rerouted(head) != "" {
		t.Fatalf("record after release = %+v", rec)
	}
	// The attributed note carries the marker.
	if len(mock.comments) != 1 || !strings.HasPrefix(mock.comments[0], "<!-- hive:released-to-queue by=writer -->") || !strings.Contains(mock.comments[0], "@someone: @writer has released") {
		t.Fatalf("comment = %q", mock.comments)
	}
	// One holder-less queued item: no Owner, no author-direction cause, the
	// prompt facts say whose PR it is.
	queued := hub.fixQueue().Queued("")
	var item *fixqueue.Item
	for i := range queued {
		if queued[i].Repo == "testorg/testrepo" && queued[i].Number == 8 {
			if item != nil {
				t.Fatalf("two queued copies: %+v", queued)
			}
			item = &queued[i]
		}
	}
	if item == nil {
		t.Fatalf("nothing queued after release: %+v", queued)
	}
	if item.Owner != "" || !item.ReleasedToQueue || item.RerouteFrom != "someone" || item.Author != "someone" {
		t.Fatalf("queued item = %+v", item)
	}
	if item.Cause.Signature == authorDirectionReason || item.Cause.Check != "lint" {
		t.Fatalf("queued cause = %+v", item.Cause)
	}
	if !slices.Contains(decisionAuditActions(srv), auditRepoItemDecisionReleaseQueue) {
		t.Fatalf("audit = %v", decisionAuditActions(srv))
	}
}

// The released item is offerable to a lane that did not author it: the
// next dispatch hands the fix-pr task to another contributor's relay, the
// same way a reroute would reach its target.
func TestRepoItemReleaseQueueOfferableToAnotherLane(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true}
	srv, store := takeoverServer(t, mock)
	hub := srv.contributeHub
	key := stagelabels.Key("testorg/testrepo", 8)
	store.Observe(key, stagelabels.ReturnedToContributor, "check-failing:lint")
	// bee2 is online and fix-pr-capable; the author ("someone") is not.
	bee2 := fixConn(hub, "bee2", fixCaps(capFixPRInterrupt), time.Now())
	got := captureFixDispatch(hub)

	w := postRepoItemDecision(t, srv, 8, "writer", `{"decision":"release-queue","type":"pr"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("release: code=%d body=%s", w.Code, w.Body.String())
	}
	// The release interrupts nobody: the item waits in the queue for the
	// next free lane rather than being pushed at one.
	if len(*got) != 0 {
		t.Fatalf("the release dispatched straight to a relay: %+v", *got)
	}
	// A lane that did not author the PR may take it: bee2's dispatch is
	// served from the queue.
	hub.dispatchFixes([]*ContributorConnection{bee2}, false)
	if len(*got) != 1 || (*got)[0].Kind != taskKindFixPR || len((*got)[0].FixPRs) != 1 {
		t.Fatalf("dispatched = %+v", *got)
	}
	fp := (*got)[0].FixPRs[0]
	if fp.Repo != "testorg/testrepo" || fp.Number != 8 || fp.RerouteFrom != "someone" || !fp.ReleasedToQueue || fp.Author != "someone" {
		t.Fatalf("fix-pr = %+v", fp)
	}
	if !slices.Equal(fp.FailingChecks, []string{"lint"}) {
		t.Fatalf("failing checks = %v", fp.FailingChecks)
	}
	// The prompt words the hand-off as unclaimed work, not a reroute to
	// the taking relay.
	if !strings.Contains((*got)[0].Prompt, "released its follow-up work to the unclaimed fix queue") || strings.Contains((*got)[0].Prompt, "rerouted the follow-up work to you") {
		t.Fatalf("prompt = %q", (*got)[0].Prompt)
	}
}

// A dispatch already in flight keeps its claim: the handler re-checks the
// offering gate's in-flight leg server-side, so a row rendered before the
// dispatch started, a second operator or a direct POST cannot recall
// mid-run work and hand the same PR to a second lane.
func TestRepoItemReleaseQueueRefusedWhileFixInFlight(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true}
	srv, store := takeoverServer(t, mock)
	hub := srv.contributeHub
	key := stagelabels.Key("testorg/testrepo", 8)
	store.Observe(key, stagelabels.ReturnedToContributor, "check-failing:lint")
	// bee2 is online and fix-pr-capable; the author ("someone") is not.
	bee2 := fixConn(hub, "bee2", fixCaps(capFixPRInterrupt), time.Now())
	got := captureFixDispatch(hub)
	// Release once, then let a lane take the item.
	if w := postRepoItemDecision(t, srv, 8, "writer", `{"decision":"release-queue","type":"pr"}`); w.Code != http.StatusOK {
		t.Fatalf("release: code=%d body=%s", w.Code, w.Body.String())
	}
	hub.dispatchFixes([]*ContributorConnection{bee2}, false)
	if len(*got) != 1 || len((*got)[0].FixPRs) != 1 || (*got)[0].FixPRs[0].Number != 8 {
		t.Fatalf("dispatched = %+v", *got)
	}
	// The second release is refused while the dispatch runs, and nothing
	// is written: no note, and the running lane keeps its task.
	notes := len(mock.comments)
	w := postRepoItemDecision(t, srv, 8, "writer", `{"decision":"release-queue","type":"pr"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("in-flight release: code=%d body=%s", w.Code, w.Body.String())
	}
	if len(mock.comments) != notes {
		t.Fatalf("a refused release still posted a note: %q", mock.comments)
	}
	inflight := hub.fixQueue().InFlight("")
	if len(inflight) != 1 || len(inflight[0].Items) != 1 || inflight[0].Items[0].Number != 8 {
		t.Fatalf("in-flight dispatch after the refusal = %+v", inflight)
	}
	// The refusal queued no second copy for another lane to take.
	if queued := hub.fixQueue().Queued(""); len(queued) != 0 {
		t.Fatalf("the refusal left a queued copy: %+v", queued)
	}
}

// A failed note post clears nothing: the claims a retry must release are
// still standing, so a failed attempt stays retryable rather than leaving
// the PR in a limbo nothing re-offers.
func TestRepoItemReleaseQueueFailedNoteKeepsClaims(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true, prLabels: []string{delegatedecision.LabelAdoptSupersede}, commentError: http.StatusBadGateway}
	srv, store := takeoverServer(t, mock)
	hub := srv.contributeHub
	now := time.Now()
	key := stagelabels.Key("testorg/testrepo", 8)
	head := "feedfacefeedfacefeedfacefeedfacefeedface"
	store.Observe(key, stagelabels.ReturnedToContributor, "check-failing:lint")
	store.NoteAdoptionForced(key, "writer", now)
	store.NoteReroute(key, head, "bee2", "writer", "prior reason", now.Add(time.Minute))

	if w := postRepoItemDecision(t, srv, 8, "writer", `{"decision":"release-queue","type":"pr"}`); w.Code != http.StatusBadGateway {
		t.Fatalf("failed note: code=%d body=%s", w.Code, w.Body.String())
	}
	// The adoption request label, the queued Adopt now and the pending
	// reroute all survive the failed attempt.
	rec, _ := store.Get(key)
	if _, forced := rec.AdoptionForced(); !forced {
		t.Fatalf("a failed note post still cleared the forced mark: %+v", rec)
	}
	if rec.Rerouted(head) != "bee2" {
		t.Fatalf("a failed note post still cleared the reroute: %+v", rec)
	}
	if len(mock.removed) != 0 {
		t.Fatalf("a failed note post still removed labels: %v", mock.removed)
	}
	if queued := hub.fixQueue().Queued(""); len(queued) != 0 {
		t.Fatalf("a failed note post still enqueued: %+v", queued)
	}
	// The marker names the operator when there is one and omits the by=
	// leg when there is not, rather than posting an empty value.
	if got := renderRepoItemReleaseQueueComment("someone", " writer ", ""); !strings.HasPrefix(got, repoItemReleaseQueueMarker+" by=writer -->") {
		t.Fatalf("marker = %q", got)
	}
	if got := renderRepoItemReleaseQueueComment("someone", "", ""); !strings.HasPrefix(got, repoItemReleaseQueueMarker+" -->") || !strings.Contains(got, "an operator has released") {
		t.Fatalf("anonymous note = %q", got)
	}
}

func TestRepoItemReleaseQueueGuards(t *testing.T) {
	// A reader cannot release.
	srv, _ := takeoverServer(t, &repoItemDecisionMock{prForeign: true})
	if w := postRepoItemDecision(t, srv, 8, "reader", `{"decision":"release-queue","type":"pr"}`); w.Code != http.StatusForbidden {
		t.Fatalf("reader: code=%d body=%s", w.Code, w.Body.String())
	}
	// The hive's own PR is never released to the queue.
	srv, _ = takeoverServer(t, &repoItemDecisionMock{})
	if w := postRepoItemDecision(t, srv, 8, "writer", `{"decision":"release-queue","type":"pr"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("hive-authored: code=%d body=%s", w.Code, w.Body.String())
	}
	// An adopted head is the hive's own work now: a no-op, not a release.
	mock := &repoItemDecisionMock{prForeign: true}
	srv, store := takeoverServer(t, mock)
	head := "feedfacefeedfacefeedfacefeedfacefeedface"
	key := stagelabels.Key("testorg/testrepo", 8)
	store.Observe(key, stagelabels.ReturnedToContributor, "check-failing:lint")
	store.MarkAdopted(key, head, 90, time.Now())
	w := postRepoItemDecision(t, srv, 8, "writer", `{"decision":"release-queue","type":"pr"}`)
	out := decodeDecision(t, w.Body.String())
	if w.Code != http.StatusOK || out.Status != "already-adopted" || out.Result.Action != rowActionNoop {
		t.Fatalf("adopted: code=%d out=%+v", w.Code, out)
	}
	// No contribute hub, no fix queue to release to.
	mock = &repoItemDecisionMock{prForeign: true}
	srv, _ = takeoverServer(t, mock)
	srv.contributeHub = nil
	if w := postRepoItemDecision(t, srv, 8, "writer", `{"decision":"release-queue","type":"pr"}`); w.Code != http.StatusConflict {
		t.Fatalf("no hub: code=%d body=%s", w.Code, w.Body.String())
	}
	// The verb applies to pull requests only.
	srv, _ = takeoverServer(t, &repoItemDecisionMock{prForeign: true})
	if w := postRepoItemDecision(t, srv, 8, "writer", `{"decision":"release-queue","type":"issue"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("issue: code=%d body=%s", w.Code, w.Body.String())
	}
}

// The SPA wiring: the row menu offers the release wherever the adoption
// field offers Adopt, the takeover block lists it between Adopt now and
// Reroute, and the acting/toast words name it.
func TestStageTrackerReleaseQueueMenuWiring(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		`'decide:release-queue': 'Release to the fix queue (any lane may take it)'`,
		`'decide:release-queue': 'Releasing to the queue…'`,
		`'released-to-queue': 'released to the fix queue (unclaimed)'`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html lacks %q", want)
		}
	}
	runStageTrackerRowActionsScript(t, stageTrackerRowActionsPreamble(t, html)+
		jsFunc(t, html, "stageTrackerAdoptOffered")+
		jsFunc(t, html, "stageTrackerReleaseOffered")+`
const ctx = { user: true, canHold: true, canHuman: true };
const offered = { repo: 'o/r', kind: 'pr', number: 5, stage: 72, modifiers: [], adoption: { due: true, action: 'decide:adopt', release_action: 'decide:release-queue' } };
let acts = stageTrackerRowActions(offered, ctx);
assert.ok(acts.some(a => a.id === 'decide:adopt' && a.enabled), 'adopt offered');
assert.ok(acts.some(a => a.id === 'decide:release-queue' && a.enabled), 'release offered next to adopt');
// No affordance on the row, no menu item: the two are one offering.
acts = stageTrackerRowActions({ repo: 'o/r', kind: 'pr', number: 6, stage: 72, modifiers: [], adoption: { due: true } }, ctx);
assert.ok(!acts.some(a => a.id === 'decide:release-queue'), 'no release without the affordance');
// The takeover block: release sits between Adopt now and Reroute, enabled
// with the server's say-so, and an old payload without the field is left
// as it was.
acts = stageTrackerTakeoverActions({ repo: 'o/r', kind: 'pr', number: 7, takeover: { author: 'x', adopt_now: true, release: true, reroute: true, clankers: [] } }, ctx);
assert.deepStrictEqual(acts.map(a => a.id), ['decide:adopt-now', 'decide:release-queue', 'decide:reroute']);
assert.strictEqual(acts[1].enabled, true);
assert.ok(acts[1].note.indexOf('unclaimed fix queue') > 0, acts[1].note);
acts = stageTrackerTakeoverActions({ repo: 'o/r', kind: 'pr', number: 8, takeover: { author: 'x', adopt_now: true, release: false, release_reason: 'CI is still running', clankers: [] } }, ctx);
assert.strictEqual(acts[1].enabled, false);
assert.strictEqual(acts[1].why, 'CI is still running');
assert.deepStrictEqual(stageTrackerTakeoverActions({ repo: 'o/r', kind: 'pr', number: 9, takeover: { author: 'x', adopt_now: true, clankers: [] } }, ctx).map(a => a.id), ['decide:adopt-now', 'decide:reroute'], 'an old payload lists no release');
// The acting caption and the toast word.
assert.strictEqual(stageTrackerActingCaption('decide:release-queue'), 'Releasing to the queue…');
assert.strictEqual(STAGE_TRACKER_ACTION_WORDS['released-to-queue'], 'released to the fix queue (unclaimed)');
// The request posts the decision verb.
const req = stageTrackerActionRequest(offered, 'decide:release-queue', { comment: 'go' });
assert.strictEqual(req.url, '/api/repos/o/r/items/5/decision');
assert.deepStrictEqual(req.body, { decision: 'release-queue', comment: 'go', type: 'pr' });
console.log('release queue menu ok');
`)
}

// hivecommons/hive#27407: releasing to the fix queue answers a standing
// maintainer_policy: ask question, so its clock cannot take the head back.
func TestRepoItemReleaseQueueAnswersTheAdoptionQuestion(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true}
	srv, store := takeoverServer(t, mock)
	key := stagelabels.Key("testorg/testrepo", 8)
	head := "feedfacefeedfacefeedfacefeedfacefeedface"
	store.Observe(key, stagelabels.ReturnedToContributor, "check-failing:lint")
	store.NoteAdoptionAsked(key, head, time.Now())

	if w := postRepoItemDecision(t, srv, 8, "writer", `{"decision":"release-queue","type":"pr"}`); w.Code != http.StatusOK {
		t.Fatalf("release: code=%d body=%s", w.Code, w.Body.String())
	}
	rec, _ := store.Get(key)
	if _, open := rec.AdoptionAskOpen(head); open || !rec.AdoptAskAnswered {
		t.Fatalf("question still open after release: %+v", rec)
	}
}
