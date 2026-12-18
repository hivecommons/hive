package automerge

import (
	"context"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/prstatus"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// retireLeftStageNotes takes down the notes of a stage the PR has left, so
// the thread never says one stage while the label says another
// (projectbluefin/server#653: at 090 the status card still said "held at
// stage/071-needs-author" and the 085 comment still said "Needs a decision,
// not a merge"). Whichever path moved the PR on, once the record's stage is
// no longer:
//
//   - 071: the trusted human's 071 note is dropped from the status card and
//     any comment of its own (normal mode) is rewritten as superseded;
//   - 085: the 085 entry comment is rewritten as superseded, not deleted,
//     the way a withdrawn 072 nudge is (withdrawNudge), so the thread keeps
//     the comment and a return to 085 rewrites it in place again.
//
// Each note is retired once per stage visit (Record.Human071NoteRetired,
// Record.DecisionCommentRetired); a record from before those fields is
// recognised by its 071 nudge head or an 085 hop in its history, so a PR
// already past the stage is cleaned on the next pass. Best effort, as the
// nudge withdrawal is: a failed read or edit is logged, leaves the mark
// unset and is retried on the next pass.
func (c *Engine) retireLeftStageNotes(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, now time.Time) {
	rec, ok := store.Get(key)
	if !ok || rec.Stage == stagelabels.None {
		return
	}
	human071 := rec.Stage != stagelabels.NeedsAuthor && rec.NudgeHead != "" && !rec.Human071NoteRetired && obs.AuthorKind != authorkind.Clanker
	decision := rec.Stage != stagelabels.NeedsDecision && !rec.DecisionCommentRetired && rec.VisitedNeedsDecision()
	if !human071 && !decision {
		return
	}
	f := &engineStatusForge{e: c, owner: obs.Owner, repo: obs.Repo, number: obs.Number}
	comments, err := f.ListComments(ctx)
	if err != nil {
		c.warn("stage labels: could not list comments to retire notes of a stage the PR left", "repo", obs.Display, "pr", obs.Number, "stage", rec.Stage.String(), "error", err)
		return
	}
	if human071 {
		if err := c.retireHuman071Note(ctx, f, obs, comments, rec.Stage); err != nil {
			c.warn("stage labels: retiring the 071 note failed", "repo", obs.Display, "pr", obs.Number, "stage", rec.Stage.String(), "error", err)
		} else {
			store.MarkHuman071NoteRetired(key, true)
		}
	}
	if decision {
		edited := 0
		var derr error
		for _, cm := range comments {
			if !cm.Own || prstatus.IsStatusComment(cm.Body) || !strings.Contains(cm.Body, stagelabels.DecisionCommentMarker) || strings.Contains(cm.Body, stagelabels.DecisionSupersededMarker) {
				continue
			}
			// Rewrites the hive's own 085 comment; an edit notifies nobody.
			if derr = f.EditComment(ctx, cm.ID, stagelabels.SupersededDecisionComment(rec.Stage, now)); derr != nil {
				break
			}
			edited++
		}
		if derr != nil {
			c.warn("stage labels: marking the 085 comment superseded failed", "repo", obs.Display, "pr", obs.Number, "stage", rec.Stage.String(), "error", derr)
		} else {
			store.MarkDecisionCommentRetired(key, true)
			if edited > 0 {
				c.info("stage labels: 085 comment marked superseded", "repo", obs.Display, "pr", obs.Number, "stage", rec.Stage.String(), "comments_edited", edited)
			}
		}
	}
}

// retireHuman071Note drops the human-071-note section from the hive's
// status comment and rewrites the hive's own 071 note comments as
// superseded. comments is the PR's comment list, read once by the caller.
func (c *Engine) retireHuman071Note(ctx context.Context, f *engineStatusForge, obs stageObservation, comments []prstatus.Comment, stage stagelabels.Stage) error {
	edited, section := 0, false
	for _, cm := range comments {
		if !cm.Own {
			continue
		}
		if prstatus.IsStatusComment(cm.Body) {
			if _, ok := prstatus.Get(cm.Body, prstatus.KeyHuman071Note); ok {
				section = true
			}
			continue
		}
		if !strings.HasPrefix(cm.Body, TrustedHuman071MarkerPrefix) || strings.Contains(cm.Body, human071SupersededMarker) {
			continue
		}
		if err := f.EditComment(ctx, cm.ID, SupersededHuman071Comment(cm.Body, stage)); err != nil {
			return err
		}
		edited++
	}
	if section {
		if _, err := c.writeStatusSectionWith(ctx, obs.Owner, obs.Repo, obs.Number, prstatus.KeyHuman071Note, "", prstatus.Write); err != nil {
			return err
		}
	}
	if section || edited > 0 {
		c.info("stage labels: 071 note retired", "repo", obs.Display, "pr", obs.Number, "stage", stage.String(), "card_section", section, "comments_edited", edited)
	}
	return nil
}
