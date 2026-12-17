package config

import (
	"fmt"
	"regexp/syntax"
	"strings"
)

const (
	DefaultModelExceptionDays = 14
	ModelExceptionNoFloor     = "none"
)

// NormalizeModelExceptionRules validates the admission rules shared by the
// dashboard endpoint and the admin MCP preview.
func NormalizeModelExceptionRules(patterns []string, effort string) ([]string, string, error) {
	var models []string
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		if strings.Trim(pattern, "*") == "" {
			return nil, "", fmt.Errorf("model pattern must name a model, not match every model")
		}
		if strings.HasPrefix(pattern, "/") && strings.HasSuffix(pattern, "/") {
			if len(pattern) == 1 {
				return nil, "", fmt.Errorf("model regex must be enclosed in two slashes")
			}
			expr := pattern[1 : len(pattern)-1]
			parsed, err := syntax.Parse(expr, syntax.Perl)
			if err != nil {
				return nil, "", fmt.Errorf("invalid model regex: %w", err)
			}
			if !modelExceptionNamesPart(parsed) {
				return nil, "", fmt.Errorf("model regex must name a model, not match every model")
			}
		}
		models = append(models, pattern)
	}
	effort = strings.ToLower(strings.TrimSpace(effort))
	if effort != "" && effort != ModelExceptionNoFloor {
		var err error
		if effort, err = NormalizeContributeMinReasoningEffort(effort); err != nil {
			return nil, "", err
		}
	}
	if len(models) == 0 && effort == "" {
		return nil, "", fmt.Errorf("an exception needs at least one model pattern or an effort floor")
	}
	return models, effort, nil
}

// modelExceptionNamesPart requires every alternative to consume some
// constrained text. Anchors and unrestricted wildcards do not name a model.
func modelExceptionNamesPart(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpLiteral, syntax.OpCharClass:
		return true
	case syntax.OpCapture, syntax.OpPlus:
		return modelExceptionNamesPart(re.Sub[0])
	case syntax.OpRepeat:
		return re.Min > 0 && modelExceptionNamesPart(re.Sub[0])
	case syntax.OpConcat:
		for _, part := range re.Sub {
			if modelExceptionNamesPart(part) {
				return true
			}
		}
	case syntax.OpAlternate:
		for _, part := range re.Sub {
			if !modelExceptionNamesPart(part) {
				return false
			}
		}
		return true
	}
	return false
}

func NormalizeModelExceptionNote(note string) string {
	note = strings.TrimSpace(note)
	if len(note) > 500 {
		note = note[:500]
	}
	return note
}
