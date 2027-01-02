package automerge

import (
	"context"
	"fmt"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// AdoptionAskMarker opens the one comment per head that puts the
// maintainer_policy: ask question on the pull request itself. The question
// has a deadline, so an owner who is not watching the activity monitor must
// hear of it too (hivecommons/hive#27329).
const AdoptionAskMarker = "<!-- hive:adoption-ask"

// adoptionAskMarkerFor is the opening of the question's comment on head.
func adoptionAskMarkerFor(head string) string {
	return AdoptionAskMarker + " head=" + head + " "
}

// askBeforeAdopting puts the maintainer_policy: ask question once per head:
// it posts the comment, and only then records the question, which starts its
// clock. A comment that fails to post leaves the question unasked, so the
// next sweep tries again and the hive never adopts what nobody was told
// about. It returns the number of comments posted.
func (c *Engine) askBeforeAdopting(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, rec stagelabels.Record, policy StageLabelPolicy, presence ContributorPresence, hasPresence bool, now time.Time) (int, error) {
	if obs.HeadSHA == "" || rec.AdoptAskedHead == obs.HeadSHA {
		return 0, nil
	}
	asked := stagelabels.Record{AdoptAskedHead: obs.HeadSHA, AdoptAskedAt: now, NudgeOnline: rec.TakeoverClock().Online}
	clock := policy.AdoptionClock()
	at, _ := AskTakeoverAt(asked, obs.HeadSHA, clock, presence, hasPresence)
	body := AdoptionAskComment(obs, at, clock.AskWait, clock.askIdle())
	existing, err := c.findOwnMarkerComment(ctx, obs.Owner, obs.Repo, obs.Number, func(b string) bool {
		return strings.HasPrefix(b, adoptionAskMarkerFor(obs.HeadSHA))
	})
	if err != nil {
		c.warn("stage labels: reading earlier adoption questions failed; not asked yet", "repo", obs.Display, "pr", obs.Number, "error", err)
		return 0, err
	}
	posted := 0
	if existing != nil {
		// The question is on this head already, but its record is gone (a
		// restart before the save, or a switch to never and back). The clock
		// starts again, so the comment is given the new time.
		err = c.editMarkerComment(ctx, obs.Owner, obs.Repo, existing.GetID(), body)
	} else {
		_, _, err = c.gh.Issues.CreateComment(ctx, obs.Owner, obs.Repo, obs.Number, &gh.IssueComment{Body: gh.Ptr(body)}) // writeback:solicited maintainer_policy: ask is the operator's request to be asked before this adoption, once per head
		posted = 1
	}
	if err != nil {
		c.warn("stage labels: adoption question failed to post; not asked yet", "repo", obs.Display, "pr", obs.Number, "error", err)
		return 0, err
	}
	store.NoteAdoptionAsked(key, obs.HeadSHA, now)
	c.info("stage labels: asked before adopting a maintainer's PR", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "takeover_at", at)
	return posted, nil
}

// AdoptionAskComment is that comment. takeover is when the hive acts with no
// answer, as it stands now. wait is AdoptionClock.AskWait: zero follows the
// author's relay, negative waits without a deadline while the relay is
// connected and making progress, and falls back to the offline wait when it
// is offline or push-held and to the idle wait when it is connected but idle
// (AskTakeoverAt, hivecommons/hive#29304, #29407). idle is that bound as
// AdoptionClock.askIdle resolves it: the wait a connected relay that pushes
// and says nothing gets, negative when adoption.ask_idle switches it off —
// the question then promises no idle takeover.
func AdoptionAskComment(obs stageObservation, takeover time.Time, wait, idle time.Duration) string {
	deadline := fmt.Sprintf("**With no answer, the hive adopts it after %s.**", takeover.UTC().Format(markerHistoryTimeLayout))
	keep := "push a new head, or add the `hold` label. The hold works only while the label is on: if it comes off after that time, the hive adopts this head without asking again."
	switch {
	case wait < 0:
		// No deadline while the relay is connected and the author is making
		// progress; an offline or push-held relay gets the offline wait, and
		// a connected relay that pushes and says nothing gets the idle wait
		// unless ask_idle switches it off (AskTakeoverAt,
		// hivecommons/hive#29304, #29407).
		connected := "a connected relay that pushes nothing and says nothing here is not progress, and the hive adopts this head after the idle wait (`adoption.ask_idle`, the online grace by default)"
		if idle <= 0 {
			connected = "a connected relay that pushes and says nothing here keeps the question open however long (`adoption.ask_idle` is `0`)"
		}
		deadline = "**The hive waits for your answer while your relay is connected and you are making progress: `adoption.ask_wait` is `0`.** If your relay is offline or push-held from this repository, the hive adopts this head after the offline wait (`adoption.after_offline`); " + connected + "."
		if !takeover.IsZero() {
			deadline += fmt.Sprintf(" As things stand, the hive adopts this head after %s.", takeover.UTC().Format(markerHistoryTimeLayout))
		}
		keep = "keep pushing or keep the conversation here, push a new head, or add the `hold` label."
	case wait == 0:
		deadline += " That time can move if your relay connects or disconnects."
	}
	return fmt.Sprintf("%s-->\n@%s this pull request is waiting on its author, and the hive can adopt it and finish it. "+
		"This repository asks before the hive adopts a maintainer's pull request (`maintainer_policy: ask`).\n\n"+
		"%s\n\n"+
		"- **Keep it:** %s\n"+
		"- **Hand it over now:** choose **Adopt now** on its row in the activity monitor.\n"+
		"- **Give it to a worker:** choose **Release to the fix queue** on the same row.",
		adoptionAskMarkerFor(obs.HeadSHA), obs.Author, deadline, keep)
}

// askWentUnanswered reports a maintainer's PR whose maintainer_policy: ask
// question stood on this head for its whole wait with no answer: ask means
// "tell me first", not "wait for me forever", so the hive adopts it as it
// would any contributor's (hivecommons/hive#27329).
//
// When the ask_wait "0" idle bound is what ran out — the author's relay is
// connected but has pushed nothing — the author's words on the PR are read
// first: a comment or review newer than the question (or than the last word
// noted) is progress the bound counts from instead
// (askAuthorProgressNotes, hivecommons/hive#29407).
func (c *Engine) askWentUnanswered(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, rec stagelabels.Record, policy StageLabelPolicy, presence ContributorPresence, hasPresence bool, now time.Time) bool {
	if policy.maintainerPolicy() != config.AdoptionMaintainerPolicyAsk {
		return false
	}
	at, ok := AskTakeoverAt(rec, obs.HeadSHA, policy.AdoptionClock(), presence, hasPresence)
	if !ok || now.Before(at) {
		return false
	}
	if policy.AdoptAskWait < 0 && askRelayConnected(presence, hasPresence) && policy.AdoptionClock().askIdle() > 0 {
		if c.askAuthorProgressNotes(ctx, store, key, obs, rec) {
			return false
		}
	}
	c.info("stage labels: the owner did not answer whether to adopt a maintainer's PR; adopting", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "asked_at", rec.AdoptAskedAt)
	return true
}

// askAuthorProgressNotes records the author's last word on obs's pull request
// while the ask question stands, when it is newer than the word the record
// carries: a comment, a review or a review-thread comment by the author
// (authorReplyAfter) is progress an ask_wait "0" question's idle bound counts
// from (hivecommons/hive#29407). The words are read only once the bound ran
// out, the same shape as the reply read before an adoption
// (adoptionAwaitsAuthorReply). true when the author said something the record
// did not know, or the words could not be read: the adoption waits — it
// cannot be undone, and a read that failed must not read as silence.
func (c *Engine) askAuthorProgressNotes(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, rec stagelabels.Record) bool {
	since, ok := rec.AdoptionAskSince(obs.HeadSHA)
	if !ok || since.IsZero() {
		return false
	}
	at, _, replied, err := c.authorReplyAfter(ctx, obs, since, rec.AdoptAskProgressAt, true)
	if err != nil {
		c.warn("stage labels: reading the author's words on an asked maintainer's PR failed; not adopting this pass", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "error", err)
		return true
	}
	if !replied {
		return false
	}
	store.NoteAdoptionAskProgress(key, at)
	c.info("stage labels: the author spoke on an asked maintainer's PR; the idle takeover clock counts from that word", "repo", obs.Display, "pr", obs.Number, "author", obs.Author, "head", obs.HeadSHA, "at", at)
	return true
}
