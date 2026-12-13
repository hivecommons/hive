package spekmarker

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	planPrefix        = "<!-- spek:plan"
	planSuffix        = "-->"
	planFormatVersion = 1
)

// PlanTask is one task of a structured spek publish plan embedded in an RFC
// issue body (hivecommons/hive#23567).
type PlanTask struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	Body       string   `json:"body"`
	DependsOn  []string `json:"depends_on,omitempty"`
	Acceptance []string `json:"acceptance,omitempty"`
}

type planEnvelope struct {
	Version int        `json:"version"`
	Tasks   []PlanTask `json:"tasks"`
}

// FormatPlan renders tasks as a machine-readable HTML comment block for the
// RFC body. json.Marshal escapes `<`, `>` and `&`, so task content cannot
// close or nest the comment delimiter.
func FormatPlan(tasks []PlanTask) (string, error) {
	if len(tasks) == 0 {
		return "", errors.New("spek:plan requires at least one task")
	}
	raw, err := json.Marshal(planEnvelope{
		Version: planFormatVersion,
		Tasks:   tasks,
	})
	if err != nil {
		return "", fmt.Errorf("encoding spek:plan: %w", err)
	}
	return planPrefix + "\n" + string(raw) + "\n" + planSuffix, nil
}

// ParsePlan extracts the structured plan block from an RFC body. found is
// false when no `<!-- spek:plan ... -->` block is present; found is true and
// err is non-nil when a block is present but malformed.
func ParsePlan(body string) ([]PlanTask, bool, error) {
	rest := body
	for {
		start := strings.Index(rest, planPrefix)
		if start < 0 {
			return nil, false, nil
		}
		rest = rest[start+len(planPrefix):]
		if rest == "" || !isSpace(rest[0]) {
			continue
		}
		end := strings.Index(rest, planSuffix)
		if end < 0 {
			return nil, true, errors.New("unterminated spek:plan block")
		}
		payload := strings.TrimSpace(rest[:end])
		var env planEnvelope
		dec := json.NewDecoder(strings.NewReader(payload))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&env); err != nil {
			return nil, true, fmt.Errorf("decoding spek:plan: %w", err)
		}
		if _, err := dec.Token(); !errors.Is(err, io.EOF) {
			return nil, true, errors.New("decoding spek:plan: trailing data")
		}
		if env.Version != planFormatVersion {
			return nil, true, fmt.Errorf("unsupported spek:plan version %d", env.Version)
		}
		if len(env.Tasks) == 0 {
			return nil, true, errors.New("spek:plan has no tasks")
		}
		return env.Tasks, true, nil
	}
}

// PlansEqual reports whether two plans have identical tasks in the same order,
// treating nil and empty slices for depends_on/acceptance as equal.
func PlansEqual(a, b []PlanTask) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Title != b[i].Title || a[i].Body != b[i].Body {
			return false
		}
		if !stringSlicesEqual(a[i].DependsOn, b[i].DependsOn) || !stringSlicesEqual(a[i].Acceptance, b[i].Acceptance) {
			return false
		}
	}
	return true
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
