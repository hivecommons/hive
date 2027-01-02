package workflowmodel

import (
	"slices"
	"strings"
)

// streams checks the declared branch streams (#28729) and compiles them
// onto the profile: unique ids, at least one branch each, well-formed
// patterns that are not a catch-all, a merge method from the neutral
// vocabulary, gates the model declares, and no branch or pattern claimed
// by two streams. A stream may not name or raise an ACMM level — the field
// does not exist and a strict reader refuses it; a stream can only be
// stricter than the level, never looser.
func (c *compiler) streams() {
	m := c.m
	if len(m.Spec.Streams) == 0 {
		return
	}
	gates := map[string]bool{}
	for _, g := range m.Spec.Gates {
		gates[g.ID] = true
	}
	ids := map[string]bool{}
	// branchOwner maps every literal branch and every pattern to the
	// stream that declared it, so an overlap two streams create is
	// refused where it is visible: in the declaration.
	branchOwner := map[string]string{}
	for _, s := range m.Spec.Streams {
		if s.ID == "" {
			c.errorf(CodeStreamEmptyID, "", "a stream has an empty id")
			continue
		}
		if ids[s.ID] {
			c.errorf(CodeStreamDuplicate, s.ID, "duplicate stream id %q", s.ID)
			continue
		}
		ids[s.ID] = true
		if len(s.Branches) == 0 {
			c.errorf(CodeStreamNoBranches, s.ID, "stream %q declares no branch", s.ID)
		}
		for _, b := range s.Branches {
			subject := s.ID + " " + b
			if strings.TrimSpace(b) == "" {
				c.errorf(CodeStreamBadBranch, subject, "stream %q declares a blank branch", s.ID)
				continue
			}
			if b == "*" {
				c.errorf(CodeStreamBadBranch, subject, "stream %q declares the catch-all %q; a branch that matches no stream follows the strictest rules in the workflow", s.ID, b)
				continue
			}
			if prev, dup := branchOwner[b]; dup {
				c.errorf(CodeStreamBranchOverlap, subject, "branch %q belongs to streams %q and %q", b, prev, s.ID)
				continue
			}
			branchOwner[b] = s.ID
		}
		if s.MergeMethod != "" && !slices.Contains(MergeMethods, s.MergeMethod) {
			c.errorf(CodeStreamBadMethod, s.ID, "stream %q merge method %q is not one of %s", s.ID, s.MergeMethod, strings.Join(MergeMethods, ", "))
		}
		for _, g := range s.Gates {
			if !gates[g] {
				c.errorf(CodeStreamUnknownGate, s.ID, "stream %q needs unknown gate %q", s.ID, g)
			}
		}
	}
	// The declared order is kept and each stream's gates are deduplicated,
	// so StreamFor's strictest union is stable for the same model.
	out := make([]Stream, 0, len(m.Spec.Streams))
	for _, s := range m.Spec.Streams {
		s.Gates = dedupStreamGates(s.Gates)
		out = append(out, s)
	}
	c.p.Streams = out
	// The honest warning, in the gate-not-enforced style (#28682): the
	// resolution is computed and reported, but the evaluator does not
	// read stream merge rules yet (#28660), so merging follows the
	// hive-wide settings, which the ACMM level caps.
	for _, s := range out {
		if s.MergeMethod == "" && len(s.Gates) == 0 {
			continue
		}
		c.warnf(CodeStreamNotEnforced, s.ID, "stream %q declares merge rules the hive does not enforce yet; the stream an item follows is resolved and reported, and merging follows the hive-wide auto_merge and review settings", s.ID)
	}
}
