package workflowmodel

import (
	"regexp"
	"strings"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// maxFollowUpCommentBody bounds a comment follow-up's body in bytes. The
// compiler refuses a longer one, and pkg/github's executor re-checks the
// same cap at write time (github/workflow_followups.go,
// sanitizeFollowUpComment); keep the two in sync.
const maxFollowUpCommentBody = 2000

// bookkeepingLoginRe matches a GitHub account login the way the forge
// adapter's reviewer pattern does (pkg/github githubLoginPattern):
// alphanumerics and single hyphens, no leading hyphen, at most 39
// characters, with a bot login's `[bot]` suffix kept. It is spelled out
// here because workflowmodel cannot import pkg/github — the forge adapter
// imports this package.
var bookkeepingLoginRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})(?:\[bot\])?$`)

func (c *compiler) bookkeeping() {
	ownedLabels := map[string]bool{}
	for _, entry := range c.m.Spec.Labels.Entries {
		ownedLabels[entry.Name] = true
	}
	for _, effect := range c.m.Spec.Bookkeeping {
		allowed := map[string]bool{"source": true}
		switch effect.Action {
		case EffectAddLabel, EffectRemoveLabel:
			allowed["label"] = true
			label := strings.TrimSpace(effect.Params["label"])
			if label == "" {
				c.errorf(CodeBadAction, effect.Action, "bookkeeping %q needs params.label", effect.Action)
			} else if stagelabels.IsMergeControl(label) {
				// Checked before ownership: declaring lgtm or hold as the
				// workflow's own label must not let it decide a merge with
				// the hive's credentials. pkg/github's executor refuses the
				// same set again (hivecommons/hive#29564).
				c.errorf(CodeBadAction, effect.Action, "bookkeeping %q label %q is a merge-control label; a follow-up must not change it", effect.Action, label)
			} else if !ownedLabels[label] {
				c.errorf(CodeBadAction, effect.Action, "bookkeeping %q label %q is not owned by this workflow", effect.Action, label)
			} else if c.guardedLabel(label) {
				// Mirrors the engine's label guard (stageengine
				// modelDesired): a GuardedLabels pattern marks a
				// human-gated event input, so a follow-up must not apply
				// or lift it with the hive's own credentials.
				c.errorf(CodeBadAction, effect.Action, "bookkeeping %q label %q is human-gated; a follow-up must not change it", effect.Action, label)
			} else if stagelabels.IsStageLabel(label) {
				// Mirrors the forge adapter's label guard (AddLabelsFresh
				// refuses stage labels): an item's stage is the stage
				// engine's to write, so a follow-up must neither add nor
				// strip one — the remove side had no guard at all
				// (hivecommons/hive#28727).
				c.errorf(CodeBadAction, effect.Action, "bookkeeping %q label %q is a stage label; a follow-up must not change it", effect.Action, label)
			}
		case EffectComment:
			allowed["body"] = true
			body := strings.TrimSpace(effect.Params["body"])
			if body == "" {
				c.errorf(CodeBadAction, effect.Action, "bookkeeping %q needs params.body", effect.Action)
			} else if len(body) > maxFollowUpCommentBody {
				c.errorf(CodeBadAction, effect.Action, "bookkeeping %q body is longer than %d bytes", effect.Action, maxFollowUpCommentBody)
			} else if strings.Contains(body, "@") {
				// The body is static workflow-authored text posted with the
				// hive's credentials: a model — including an ingested one —
				// must not ping an arbitrary user or team (#28727).
				c.errorf(CodeBadAction, effect.Action, "bookkeeping %q body must not contain an @-mention", effect.Action)
			}
		case EffectAssign:
			allowed["login"] = true
			login := strings.TrimSpace(effect.Params["login"])
			if login == "" {
				c.errorf(CodeBadAction, effect.Action, "bookkeeping %q needs params.login", effect.Action)
			} else if !bookkeepingLoginRe.MatchString(login) {
				// The hive assigns with its own credentials: a model —
				// including an ingested one — must not name an arbitrary
				// string as the assignee (#28727).
				c.errorf(CodeBadAction, effect.Action, "bookkeeping %q login %q is not a valid GitHub login", effect.Action, login)
			}
		default:
			c.errorf(CodeBadAction, effect.Action, "bookkeeping action %q is not in the safe list", effect.Action)
		}
		for key := range effect.Params {
			if !allowed[key] {
				c.errorf(CodeBadAction, effect.Action, "bookkeeping %q does not accept params.%s", effect.Action, key)
			}
		}
	}
}

// guardedLabel reports whether label matches one of the model's
// GuardedLabels patterns, the same match the engine's label guard
// (stageengine modelDesired) uses: exact (case-insensitive) or a trailing
// `*` prefix glob.
func (c *compiler) guardedLabel(label string) bool {
	name := strings.ToLower(strings.TrimSpace(label))
	for _, pattern := range c.p.GuardedLabels {
		pattern = strings.ToLower(strings.TrimSpace(pattern))
		if name == pattern || (strings.HasSuffix(pattern, "*") && strings.HasPrefix(name, strings.TrimSuffix(pattern, "*"))) {
			return true
		}
	}
	return false
}
