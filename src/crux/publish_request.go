package crux

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// UserSessionPublishIssue is one issue of a session's handed-over publish
// request (crux/agent aliases it).
type UserSessionPublishIssue struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// UserSessionPublishPlanTask is one task of a session's handed-over structured
// plan (crux/agent aliases it).
type UserSessionPublishPlanTask struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	Body       string   `json:"body"`
	DependsOn  []string `json:"depends_on,omitempty"`
	Acceptance []string `json:"acceptance,omitempty"`
}

// UserSessionPublishRequest is the whole content of an outbound publish
// request file. It deliberately has no repo, branch or requester field.
type UserSessionPublishRequest struct {
	RFC      UserSessionPublishIssue      `json:"rfc"`
	Children []UserSessionPublishIssue    `json:"children,omitempty"`
	Plan     []UserSessionPublishPlanTask `json:"plan,omitempty"`
}

// Limits of a UserSessionPublishRequest, shared by the session-side check in
// crux/agent and the hive's publish route in pkg/dashboard so the two cannot
// drift. Both sides still enforce them.
const (
	// UserSessionPublishMaxChildren bounds the child issues (or planned tasks)
	// of one request.
	UserSessionPublishMaxChildren = 20
	// UserSessionPublishMaxTitleRunes bounds a title. GitHub allows 256
	// characters and the hive prefixes a filer tag.
	UserSessionPublishMaxTitleRunes = 200
	// UserSessionPublishMaxBodyBytes bounds one issue body before the hive
	// adds its requested-by note (GitHub allows 65536 characters).
	UserSessionPublishMaxBodyBytes = 48 << 10
)

// ValidateUserSessionPublishPlan checks a structured publish plan against the
// shared limits: at most UserSessionPublishMaxChildren tasks, unique non-empty
// whitespace-free ids, bounded UTF-8 titles/bodies/acceptance items, every
// depends_on naming a task in the plan, and an acyclic dependency graph.
func ValidateUserSessionPublishPlan(plan []UserSessionPublishPlanTask) error {
	if len(plan) > UserSessionPublishMaxChildren {
		return fmt.Errorf("plan has too many tasks (max %d)", UserSessionPublishMaxChildren)
	}
	indexByID := make(map[string]int, len(plan))
	for i, t := range plan {
		if !utf8.ValidString(t.ID) {
			return fmt.Errorf("plan[%d]: id must be valid UTF-8", i)
		}
		if t.ID == "" {
			return fmt.Errorf("plan[%d].id is required", i)
		}
		for _, r := range t.ID {
			if unicode.IsSpace(r) || unicode.IsControl(r) {
				return fmt.Errorf("plan[%d].id must not contain whitespace or control characters", i)
			}
		}
		if utf8.RuneCountInString(t.ID) > UserSessionPublishMaxTitleRunes {
			return fmt.Errorf("plan[%d].id is longer than %d characters", i, UserSessionPublishMaxTitleRunes)
		}
		if prev, dup := indexByID[t.ID]; dup {
			return fmt.Errorf("plan[%d]: duplicate task id %q (already used at plan[%d])", i, t.ID, prev)
		}
		indexByID[t.ID] = i

		if !utf8.ValidString(t.Title) || !utf8.ValidString(t.Body) {
			return fmt.Errorf("plan[%d]: title and body must be valid UTF-8", i)
		}
		title := strings.TrimSpace(t.Title)
		if title == "" {
			return fmt.Errorf("plan[%d].title is required", i)
		}
		if utf8.RuneCountInString(title) > UserSessionPublishMaxTitleRunes {
			return fmt.Errorf("plan[%d].title is longer than %d characters", i, UserSessionPublishMaxTitleRunes)
		}
		if len(t.Body) > UserSessionPublishMaxBodyBytes {
			return fmt.Errorf("plan[%d].body is larger than %d bytes", i, UserSessionPublishMaxBodyBytes)
		}
		for j, acc := range t.Acceptance {
			if !utf8.ValidString(acc) {
				return fmt.Errorf("plan[%d].acceptance[%d] must be valid UTF-8", i, j)
			}
			if len(acc) > UserSessionPublishMaxBodyBytes {
				return fmt.Errorf("plan[%d].acceptance[%d] is larger than %d bytes", i, j, UserSessionPublishMaxBodyBytes)
			}
		}
	}

	for i, t := range plan {
		for _, dep := range t.DependsOn {
			if !utf8.ValidString(dep) {
				return fmt.Errorf("plan[%d] (%s): depends_on must be valid UTF-8", i, t.ID)
			}
			if _, ok := indexByID[dep]; !ok {
				return fmt.Errorf("plan[%d] (%s): depends_on references unknown task %q", i, t.ID, dep)
			}
		}
	}

	// 3-color DFS detects self-loops and multi-node cycles.
	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	state := make([]uint8, len(plan))
	var visit func(idx int) error
	visit = func(idx int) error {
		switch state[idx] {
		case visiting:
			return fmt.Errorf("plan has a dependency cycle involving task %q", plan[idx].ID)
		case visited:
			return nil
		}
		state[idx] = visiting
		for _, dep := range plan[idx].DependsOn {
			if err := visit(indexByID[dep]); err != nil {
				return err
			}
		}
		state[idx] = visited
		return nil
	}
	for i := range plan {
		if state[i] == unvisited {
			if err := visit(i); err != nil {
				return err
			}
		}
	}
	return nil
}
