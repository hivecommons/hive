package automerge

import (
	"context"
	"fmt"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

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
	at, _ := AskTakeoverAt(asked, obs.HeadSHA, policy.AdoptionClock(), presence, hasPresence)
	body := AdoptionAskComment(obs, at, policy.AdoptionClock())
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
// answer, as it stands now. clock.AskWait zero follows the author's relay;
// negative waits without a deadline while the relay is connected, bounded by
// clock.AskIdle with no push, comment or review (hivecommons/hive#29407), and
// falls back to the offline wait when it is offline or push-held.
func AdoptionAskComment(obs stageObservation, takeover time.Time, clock AdoptionClock) string {
	deadline := fmt.Sprintf("**With no answer, the hive adopts it after %s.**", takeover.UTC().Format(markerHistoryTimeLayout))
	keep := "push a new head, or add the `hold` label. The hold works only while the label is on: if it comes off after that time, the hive adopts this head without asking again."
	switch {
	case clock.AskWait < 0:
		// No deadline while the relay is connected and active; an offline or
		// push-held relay gets the offline wait (AskTakeoverAt,
		// hivecommons/hive#29304, #29407).
		deadline = "**The hive waits for your answer while your relay is connected and can push: `adoption.ask_wait` is `0`.**"
		keep = "do nothing while your relay is connected and can push, push a new head, or add the `hold` label."
		if clock.AskIdle >= 0 {
			deadline += fmt.Sprintf(" Connected is not enough on its own: with no push, comment or review from you for %s (`adoption.ask_idle`), the hive adopts this head.", askIdleWords(durationOr(clock.AskIdle, clock.graceOnline())))
			keep = "push a new head, comment or review here (either restarts the idle wait), or add the `hold` label."
		}
		deadline += " If your relay is offline or push-held from this repository, the hive adopts this head after the offline wait (`adoption.after_offline`)."
		if !takeover.IsZero() {
			deadline += fmt.Sprintf(" As things stand, with no answer the hive adopts it after %s.", takeover.UTC().Format(markerHistoryTimeLayout))
		}
	case clock.AskWait == 0:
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

// askIdleWords renders the ask_idle bound: whole hours or days as
// durationWords does, a shorter bound in minutes.
func askIdleWords(d time.Duration) string {
	if d >= time.Hour {
		return durationWords(d)
	}
	if m := int(d / time.Minute); m > 1 {
		return fmt.Sprintf("%d minutes", m)
	}
	return "1 minute"
}
