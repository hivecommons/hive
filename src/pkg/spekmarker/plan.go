package spekmarker

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// The plan section of a Spek-published RFC (hivecommons/hive#23567) is:
//
//	<!-- hive:plan version=1 -->
//	```json
//	{"version":1,"tasks":[...]}
//	```
//	<!-- /hive:plan -->
//
// The plan is written by the hive from the structured publish hand-over, so
// the RFC body itself is the only carrier: no separate session artifact is
// read back. ParsePlan is the inverse of FormatPlan.
const (
	planStartMarker = "<!-- hive:plan version=1 -->"
	planEndMarker   = "<!-- /hive:plan -->"
	planFence       = "```json"
)

// PlanTask is one unit of work in an RFC's structured plan. It mirrors the
// shape spektacular builds in internal/publish: depends_on names task ids in
// the same plan and Acceptance lists the task's acceptance criteria.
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

// FormatPlan renders tasks as the machine-readable plan section for an RFC
// body. ok is false when the plan is empty or cannot be encoded. The JSON
// encoder escapes HTML, and backticks are escaped as \u0060, so task text
// cannot close the fence or open an HTML comment inside the RFC.
func FormatPlan(tasks []PlanTask) (string, bool) {
	if len(tasks) == 0 {
		return "", false
	}
	normalised := make([]PlanTask, len(tasks))
	for i, task := range tasks {
		normalised[i] = PlanTask{
			ID:         task.ID,
			Title:      task.Title,
			Body:       task.Body,
			DependsOn:  append([]string{}, task.DependsOn...),
			Acceptance: append([]string{}, task.Acceptance...),
		}
	}
	encoded, err := json.Marshal(planEnvelope{Version: 1, Tasks: normalised})
	if err != nil {
		return "", false
	}
	encoded = bytes.ReplaceAll(encoded, []byte("`"), []byte(`\u0060`))
	var b strings.Builder
	b.WriteString(planStartMarker)
	b.WriteByte('\n')
	b.WriteString(planFence)
	b.WriteByte('\n')
	b.Write(encoded)
	b.WriteByte('\n')
	b.WriteString("```")
	b.WriteByte('\n')
	b.WriteString(planEndMarker)
	return b.String(), true
}

// HasPlan reports whether body carries a well-formed plan section.
func HasPlan(body string) bool {
	_, ok, err := ParsePlan(body)
	return err == nil && ok
}

// ParsePlan reads the first machine-readable plan section in body. ok is
// false when there is no section. A section that is present but malformed is
// an error, so a caller never mistakes a truncated plan for a shorter one.
func ParsePlan(body string) (tasks []PlanTask, ok bool, err error) {
	start := strings.Index(body, planStartMarker)
	if start < 0 {
		return nil, false, nil
	}
	rest := body[start+len(planStartMarker):]
	end := strings.Index(rest, planEndMarker)
	if end < 0 {
		return nil, true, fmt.Errorf("plan section has no %s", planEndMarker)
	}
	block := rest[:end]
	fence := strings.Index(block, planFence)
	if fence < 0 {
		return nil, true, fmt.Errorf("plan section has no %s fence", planFence)
	}
	jsonStart := fence + len(planFence)
	jsonEnd := closingPlanFence(block[jsonStart:])
	if jsonEnd < 0 {
		return nil, true, fmt.Errorf("plan section has no closing fence")
	}
	raw := strings.TrimSpace(block[jsonStart : jsonStart+jsonEnd])
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var env planEnvelope
	if err := dec.Decode(&env); err != nil {
		return nil, true, fmt.Errorf("plan section is not valid JSON: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, true, fmt.Errorf("plan section has trailing JSON data")
	}
	if env.Version != 1 {
		return nil, true, fmt.Errorf("plan section version %d is not supported", env.Version)
	}
	seen := map[string]bool{}
	for _, task := range env.Tasks {
		if task.ID == "" || seen[task.ID] {
			return nil, true, fmt.Errorf("plan section repeats task id %q", task.ID)
		}
		seen[task.ID] = true
	}
	if len(env.Tasks) == 0 {
		return nil, true, fmt.Errorf("plan section carries no tasks")
	}
	return env.Tasks, true, nil
}

// closingPlanFence finds the newline before the closing ``` of the plan
// section. The opening fence is "```json", and the closing fence is a bare
// "```" on its own line, so task JSON that quotes a ```json code fence
// cannot be mistaken for it.
func closingPlanFence(s string) int {
	for offset := 0; ; {
		i := strings.Index(s[offset:], "\n```")
		if i < 0 {
			return -1
		}
		i += offset
		after := i + len("\n```")
		j := after
		for j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\r') {
			j++
		}
		if j == len(s) || s[j] == '\n' {
			return i
		}
		offset = after
	}
}

// PlansEqual reports whether two plans are the same sequence of tasks with
// the same fields, treating nil and empty slices alike.
func PlansEqual(a, b []PlanTask) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Title != b[i].Title || a[i].Body != b[i].Body {
			return false
		}
		if !stringSlicesEqual(a[i].DependsOn, b[i].DependsOn) {
			return false
		}
		if !stringSlicesEqual(a[i].Acceptance, b[i].Acceptance) {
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
