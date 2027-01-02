package github

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/writeback"
)

// ApplyWorkflowFollowUp executes only the compiler's four-action vocabulary.
// The stage engine has already flushed its durable journal, and every forge
// write still passes the live write-back gate.
func (c *Client) ApplyWorkflowFollowUp(ctx context.Context, req stageengine.FollowUpRequest) (stageengine.FollowUpResult, error) {
	if c == nil || c.client == nil {
		return stageengine.FollowUpResult{}, ErrNoGitHubClient
	}
	if !req.Run {
		return stageengine.FollowUpResult{}, nil
	}
	switch req.Effect.Action {
	case workflowmodel.EffectAddLabel, workflowmodel.EffectRemoveLabel:
		// The compiler refuses these too; a journal entry that got past it
		// must still not apply or lift a merge gate (#29564).
		if label := strings.TrimSpace(req.Effect.Params["label"]); stagelabels.IsMergeControl(label) {
			return stageengine.FollowUpResult{}, fmt.Errorf("workflow action %q refused: %q is a merge-control label", req.Effect.Action, label)
		}
	}
	repo := req.Ref.FullRepo()
	issue, _, err := c.client.Issues.Get(ctx, req.Ref.Owner, req.Ref.Repo, req.Ref.Number)
	if err != nil {
		return stageengine.FollowUpResult{}, err
	}
	labels := extractLabels(issue.Labels)
	item := writeback.Item{
		Number: req.Ref.Number, IsPR: issue.IsPullRequest(), Author: issue.GetUser().GetLogin(),
		Labels: labels, CreatedAt: issue.GetCreatedAt().Time, HiveAuthored: c.IsHiveAuthorLogin(issue.GetUser().GetLogin()),
	}
	preview := workflowFollowUpPreview(req.Effect)
	kind := writeback.KindGateComment
	switch req.Effect.Action {
	case workflowmodel.EffectAddLabel, workflowmodel.EffectRemoveLabel:
		kind = writeback.KindStageLabel
	case workflowmodel.EffectAssign:
		kind = writeback.KindClaimComment
	}
	if d := c.WritebackAllowed(repo, item, kind, preview); !d.Allowed {
		// Below the repository's level the action is logged and not run
		// (#28727): report the hold so the journal and the log can tell a
		// held action from one that ran.
		return stageengine.FollowUpResult{Held: true}, nil
	}
	switch req.Effect.Action {
	case workflowmodel.EffectAddLabel:
		label := strings.TrimSpace(req.Effect.Params["label"])
		changed := !slices.ContainsFunc(labels, func(have string) bool { return strings.EqualFold(have, label) })
		err := c.AddLabelsFresh(ctx, repo, req.Ref.Number, label) // writeback:gated: the transition action passed KindStageLabel above
		return stageengine.FollowUpResult{Changed: changed && err == nil}, err
	case workflowmodel.EffectRemoveLabel:
		label := strings.TrimSpace(req.Effect.Params["label"])
		changed := slices.ContainsFunc(labels, func(have string) bool { return strings.EqualFold(have, label) })
		err := c.RemoveLabelsFresh(ctx, repo, req.Ref.Number, label) // writeback:gated: the transition action passed KindStageLabel above
		return stageengine.FollowUpResult{Changed: changed && err == nil}, err
	case workflowmodel.EffectComment:
		err := c.CreateIssueComment(ctx, repo, req.Ref.Number, sanitizeFollowUpComment(req.Effect.Params["body"])) // writeback:gated: the transition action passed KindGateComment above
		return stageengine.FollowUpResult{}, err
	case workflowmodel.EffectAssign:
		login := strings.TrimSpace(req.Effect.Params["login"])
		changed := !slices.ContainsFunc(issue.Assignees, func(user *gh.User) bool {
			return strings.EqualFold(user.GetLogin(), login)
		})
		_, resp, err := c.client.Issues.AddAssignees(ctx, req.Ref.Owner, req.Ref.Repo, req.Ref.Number, []string{login}) // writeback:gated: the transition action passed KindClaimComment above
		c.noteWritebackOutcome(repo, resp, err)
		return stageengine.FollowUpResult{Changed: changed && err == nil}, err
	default:
		return stageengine.FollowUpResult{}, fmt.Errorf("uncompiled workflow action %q", req.Effect.Action)
	}
}

// followUpCommentMaxBytes bounds a comment follow-up's body at the write,
// mirroring the compiler's cap (workflowmodel maxFollowUpCommentBody); keep
// the two in sync.
const followUpCommentMaxBytes = 2000

// sanitizeFollowUpComment is the executor-side re-check of the compiler's
// comment guards, the same defense in depth as the action-name switch
// above: the compiler refuses an over-long or @-mentioning body, so one
// that reaches the forge past Compile is already suspect. An @ is
// neutralised visibly — as (at), never an invisible character — so the
// hive's credentials cannot ping a user or team a workflow author named,
// and only then is the body capped without splitting a UTF-8 rune (#28727).
func sanitizeFollowUpComment(body string) string {
	body = strings.ReplaceAll(body, "@", "(at)")
	if len(body) > followUpCommentMaxBytes {
		cut := followUpCommentMaxBytes
		for cut > 0 && !utf8.RuneStart(body[cut]) {
			cut--
		}
		body = body[:cut]
	}
	return body
}

func workflowFollowUpPreview(effect workflowmodel.Effect) string {
	switch effect.Action {
	case workflowmodel.EffectAddLabel:
		return "add " + strings.TrimSpace(effect.Params["label"])
	case workflowmodel.EffectRemoveLabel:
		return "remove " + strings.TrimSpace(effect.Params["label"])
	case workflowmodel.EffectComment:
		return effect.Params["body"]
	case workflowmodel.EffectAssign:
		return "assign @" + strings.TrimSpace(effect.Params["login"])
	default:
		return effect.Action
	}
}
