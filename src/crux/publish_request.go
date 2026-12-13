package crux

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// UserSessionPublishIssue is one issue of a session's handed-over publish
// request (crux/agent aliases it).
type UserSessionPublishIssue struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// UserSessionPublishPlanTask is one unit of work of a structured plan
// handed over with a publish request. It is the shape spektacular builds in
// internal/publish: depends_on names task ids in the same plan, and
// acceptance lists the task's acceptance criteria.
type UserSessionPublishPlanTask struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	Body       string   `json:"body"`
	DependsOn  []string `json:"depends_on,omitempty"`
	Acceptance []string `json:"acceptance,omitempty"`
}

// UserSessionPublishRequest is the whole content of an outbound publish
// request file. It deliberately has no repo, branch or requester field.
//
// Plan is the new hand-over shape (hivecommons/hive#23567): when it is
// present and Children is empty, the hive files only the RFC, carrying the
// plan in its body, and files the children itself when the RFC is released.
// A request with Children and Plan together is refused, and a request with
// Children and no Plan keeps the original publish behaviour.
type UserSessionPublishRequest struct {
	RFC      UserSessionPublishIssue      `json:"rfc"`
	Children []UserSessionPublishIssue    `json:"children,omitempty"`
	Plan     []UserSessionPublishPlanTask `json:"plan,omitempty"`
}

// Limits of a UserSessionPublishRequest, shared by the session-side check in
// crux/agent and the hive's publish route in pkg/dashboard so the two cannot
// drift. Both sides still enforce them.
const (
	// UserSessionPublishMaxChildren bounds the child issues of one request.
	UserSessionPublishMaxChildren = 20
	// UserSessionPublishMaxPlanTasks bounds the tasks of one structured
	// plan. It matches UserSessionPublishMaxChildren: a plan has at most one
	// child per task.
	UserSessionPublishMaxPlanTasks = UserSessionPublishMaxChildren
	// UserSessionPublishMaxTitleRunes bounds a title. GitHub allows 256
	// characters and the hive prefixes a filer tag.
	UserSessionPublishMaxTitleRunes = 200
	// UserSessionPublishMaxBodyBytes bounds one issue body before the hive
	// adds its requested-by note (GitHub allows 65536 characters).
	UserSessionPublishMaxBodyBytes = 48 << 10
	// UserSessionPublishMaxPlanTaskIDRunes bounds a plan task id. Ids are
	// used in the child marker's task= field, which is one bare token.
	UserSessionPublishMaxPlanTaskIDRunes = 100
)

// ValidateUserSessionPublishPlan checks the structural rules of a
// structured plan: at most UserSessionPublishMaxPlanTasks tasks, unique
// non-empty ids, titles and bodies within the shared limits, every
// depends_on naming a task in the plan, and no dependency cycle.
//
// The rules live here so the session-side parser and the hive's publish
// route enforce exactly the same plan.
func ValidateUserSessionPublishPlan(plan []UserSessionPublishPlanTask) error {
	if len(plan) == 0 {
		return nil
	}
	if len(plan) > UserSessionPublishMaxPlanTasks {
		return fmt.Errorf("a publish plan has at most %d tasks", UserSessionPublishMaxPlanTasks)
	}
	byID := make(map[string]int, len(plan))
	for i, task := range plan {
		id := strings.TrimSpace(task.ID)
		switch {
		case id == "":
			return fmt.Errorf("plan task %d has no id", i+1)
		case id != task.ID:
			return fmt.Errorf("plan task %d id has leading or trailing whitespace", i+1)
		case utf8.RuneCountInString(id) > UserSessionPublishMaxPlanTaskIDRunes:
			return fmt.Errorf("plan task %d id is longer than %d characters", i+1, UserSessionPublishMaxPlanTaskIDRunes)
		case !validUserSessionPublishTaskID(id):
			return fmt.Errorf("plan task %d id %q is not a bare token", i+1, task.ID)
		case !validMarkerTaskID(id):
			return fmt.Errorf("plan task %d id %q is not a bare token", i+1, task.ID)
		}
		if _, dup := byID[id]; dup {
			return fmt.Errorf("plan task id %q is used twice", id)
		}
		byID[id] = i
		if !utf8.ValidString(task.ID) || !utf8.ValidString(task.Title) || !utf8.ValidString(task.Body) {
			return fmt.Errorf("plan task %q id, title and body must be valid UTF-8", id)
		}
		if strings.TrimSpace(task.Title) == "" {
			return fmt.Errorf("plan task %q has no title", id)
		}
		if utf8.RuneCountInString(task.Title) > UserSessionPublishMaxTitleRunes {
			return fmt.Errorf("plan task %q title is longer than %d characters", id, UserSessionPublishMaxTitleRunes)
		}
		if len(task.Body) > UserSessionPublishMaxBodyBytes {
			return fmt.Errorf("plan task %q body is larger than %d bytes", id, UserSessionPublishMaxBodyBytes)
		}
		for _, criterion := range task.Acceptance {
			if !utf8.ValidString(criterion) {
				return fmt.Errorf("plan task %q acceptance criterion must be valid UTF-8", id)
			}
		}
		for _, dep := range task.DependsOn {
			switch {
			case strings.TrimSpace(dep) == "":
				return fmt.Errorf("plan task %q has an empty dependency", id)
			case strings.TrimSpace(dep) != dep:
				return fmt.Errorf("plan task %q dependency %q has leading or trailing whitespace", id, dep)
			case !utf8.ValidString(dep):
				return fmt.Errorf("plan task %q dependency must be valid UTF-8", id)
			}
		}
	}
	for _, task := range plan {
		seen := map[string]bool{}
		for _, dep := range task.DependsOn {
			if _, ok := byID[dep]; !ok {
				return fmt.Errorf("plan task %q depends on unknown task %q", task.ID, dep)
			}
			if seen[dep] {
				return fmt.Errorf("plan task %q depends on %q twice", task.ID, dep)
			}
			seen[dep] = true
		}
	}
	if cycle := userSessionPublishPlanCycle(plan, byID); len(cycle) > 0 {
		return fmt.Errorf("plan dependency cycle: %s", strings.Join(cycle, " -> "))
	}
	return nil
}

// validUserSessionPublishTaskID reports whether id can be carried as the
// task= value of a spek:publish marker: printable ASCII with no whitespace,
// quote, angle bracket or '!' and no "--", matching the marker rules.
func validUserSessionPublishTaskID(id string) bool {
	if strings.Contains(id, "--") {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if c <= ' ' || c > '~' {
			return false
		}
		switch c {
		case '<', '>', '!', '"', '\'', '`':
			return false
		}
	}
	return true
}

// validMarkerTaskID reports whether id survives a spek:publish marker
// round trip as the same task token. spekmarker.Parse takes the value up to
// the first "=" inside a token, so an id containing "=" would come back
// truncated and could collide with another task's marker.
func validMarkerTaskID(id string) bool {
	return !strings.Contains(id, "=")
}

// userSessionPublishPlanCycle returns one dependency cycle as task ids, or
// nil when the plan is acyclic. It walks ids in plan order so the message is
// stable.
func userSessionPublishPlanCycle(plan []UserSessionPublishPlanTask, byID map[string]int) []string {
	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	state := make([]int, len(plan))
	stack := make([]string, 0, len(plan))
	var visit func(i int) []string
	visit = func(i int) []string {
		switch state[i] {
		case visiting:
			start := 0
			for start < len(stack) && stack[start] != plan[i].ID {
				start++
			}
			cycle := append([]string{}, stack[start:]...)
			return append(cycle, plan[i].ID)
		case visited:
			return nil
		}
		state[i] = visiting
		stack = append(stack, plan[i].ID)
		for _, dep := range plan[i].DependsOn {
			if cycle := visit(byID[dep]); len(cycle) > 0 {
				return cycle
			}
		}
		stack = stack[:len(stack)-1]
		state[i] = visited
		return nil
	}
	for i := range plan {
		if state[i] == unvisited {
			if cycle := visit(i); len(cycle) > 0 {
				return cycle
			}
		}
	}
	return nil
}
