package workflowmodel

import (
	"strings"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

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
			if strings.TrimSpace(effect.Params["body"]) == "" {
				c.errorf(CodeBadAction, effect.Action, "bookkeeping %q needs params.body", effect.Action)
			}
		case EffectAssign:
			allowed["login"] = true
			if strings.TrimSpace(effect.Params["login"]) == "" {
				c.errorf(CodeBadAction, effect.Action, "bookkeeping %q needs params.login", effect.Action)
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
