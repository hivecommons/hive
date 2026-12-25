package config

import (
	"regexp/syntax"
	"strings"
)

const (
	// maxListedModelsPerPattern bounds the names listed for one /regex/. A
	// pattern that stands for more is not a list a contributor can read.
	maxListedModelsPerPattern = 24
	// maxListedClassSize is the largest character class spelled out. The regex
	// parser turns (4|5) into the class [4-5], so small classes must work, but
	// \d (10) and wider mean "any", not a list.
	maxListedClassSize = 8
)

// contributeListedModels returns the allowlist as contributors can read it
// (hivecommons/hive#24561): simple entries as written, and each /regex/ as the
// names it spells out, without the ones that do not exist yet. A regex itself
// is never returned.
//
// complete is false when an accepted model may be missing from models, and
// hidden is true when at least one entry contributed nothing at all.
func (h HubConfig) contributeListedModels() (models []string, complete, hidden bool) {
	complete = true
	seen := make(map[string]bool)
	for _, pattern := range h.ContributeAllowModels {
		if !isContributeModelRegex(pattern) {
			models = append(models, pattern)
			continue
		}
		names, all := expandContributeModelRegex(pattern)
		listed, dropped := existingContributeModels(names, seen)
		models = append(models, listed...)
		complete = complete && all && !dropped
		hidden = hidden || len(names) == 0 || (dropped && len(listed) == 0)
	}
	return NormalizeContributeAcceptedModelNames(models), complete, hidden
}

// expandContributeModelRegex lists the model names a /regex/ entry spells out.
// Every returned name is one the entry accepts. complete is false when the
// entry also accepts models that are not listed, such as the versions matched
// by an optional (\.\d+)?. An entry that cannot be listed returns no names.
func expandContributeModelRegex(pattern string) (names []string, complete bool) {
	pattern = strings.TrimSpace(pattern)
	if len(pattern) < 2 {
		return nil, false
	}
	re, err := syntax.Parse(pattern[1:len(pattern)-1], syntax.Perl)
	if err != nil {
		return nil, false
	}
	expanded, complete := expandModelExpr(re)
	for _, name := range expanded {
		// The admission check has the last word: never list a name it refuses.
		// "*" stands for .*, which also matches nothing.
		if name == "" || !WildcardMatch(strings.ReplaceAll(name, "*", ""), pattern) {
			complete = false
			continue
		}
		names = append(names, name)
	}
	return names, complete && len(names) > 0
}

// expandModelExpr returns the strings re spells out, or nil when it does not
// spell out a short list. complete is false when re matches other strings too.
func expandModelExpr(re *syntax.Regexp) (out []string, complete bool) {
	switch re.Op {
	case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine,
		syntax.OpBeginText, syntax.OpEndText, syntax.OpWordBoundary:
		return []string{""}, true
	case syntax.OpLiteral:
		return []string{string(re.Rune)}, true
	case syntax.OpCharClass:
		return expandModelClass(re.Rune)
	case syntax.OpCapture:
		return expandModelExpr(re.Sub[0])
	case syntax.OpStar:
		if op := re.Sub[0].Op; op == syntax.OpAnyChar || op == syntax.OpAnyCharNotNL {
			return []string{"*"}, true
		}
		return []string{""}, false
	case syntax.OpQuest:
		names, all := expandModelExpr(re.Sub[0])
		return append([]string{""}, names...), all
	case syntax.OpRepeat:
		if re.Min == 0 {
			return []string{""}, false
		}
		return nil, false
	case syntax.OpConcat:
		return expandModelConcat(re.Sub)
	case syntax.OpAlternate:
		complete = true
		for _, sub := range re.Sub {
			names, all := expandModelExpr(sub)
			out = append(out, names...)
			complete = complete && all
		}
		if len(out) > maxListedModelsPerPattern {
			return nil, false
		}
		return out, complete
	default:
		return nil, false
	}
}

// expandModelClass spells out a small character class, given as rune ranges.
func expandModelClass(ranges []rune) (out []string, complete bool) {
	for i := 0; i+1 < len(ranges); i += 2 {
		for r := ranges[i]; r <= ranges[i+1]; r++ {
			if len(out) == maxListedClassSize {
				return nil, false
			}
			out = append(out, string(r))
		}
	}
	return out, len(out) > 0
}

// expandModelConcat joins every combination of its parts, in order.
func expandModelConcat(subs []*syntax.Regexp) (out []string, complete bool) {
	out, complete = []string{""}, true
	for _, sub := range subs {
		names, all := expandModelExpr(sub)
		if len(names) == 0 || len(out)*len(names) > maxListedModelsPerPattern {
			return nil, false
		}
		joined := make([]string, 0, len(out)*len(names))
		for _, prefix := range out {
			for _, name := range names {
				joined = append(joined, prefix+name)
			}
		}
		out, complete = joined, complete && all
	}
	return out, complete
}
