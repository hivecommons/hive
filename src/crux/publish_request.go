package crux

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// UserSessionPublishIssue is one issue of a session's handed-over publish
// request (crux/agent aliases it).
type UserSessionPublishIssue struct {
	Title     string `json:"title"`
	Body      string `json:"body"`
	BlockedBy []int  `json:"blocked_by,omitempty"`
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
// Kind is the output the person chose for the session: "rfc" (the default)
// files an RFC that is worked only after a maintainer approves it, and
// "feature" files one feature issue that is released at publish time. Labels
// are spektacular's configured publish.github.labels (for example a
// release-line label such as v6), put on the parent and on every child; the
// hive applies only those the repository already has, like `spektacular
// publish`.
type UserSessionPublishRequest struct {
	Kind     string                       `json:"kind,omitempty"`
	RFC      UserSessionPublishIssue      `json:"rfc"`
	Children []UserSessionPublishIssue    `json:"children,omitempty"`
	Plan     []UserSessionPublishPlanTask `json:"plan,omitempty"`
	Labels   []string                     `json:"labels,omitempty"`
}

// The publish kinds a session can hand over (hivecommons/hive#23578).
const (
	// UserSessionPublishKindRFC files an RFC whose work waits for a maintainer
	// decision. It is the default, so a hand-over written before kinds existed
	// keeps working.
	UserSessionPublishKindRFC = "rfc"
	// UserSessionPublishKindFeature files one feature issue that is released
	// at publish time: publishing is the release, so no approval step stands
	// between it and the hive.
	UserSessionPublishKindFeature = "feature"
)

// UserSessionWorkflowConfirmation is the set of changes the owner must
// approve in the HTTP request, never in the session's hand-over file. The
// hive recomputes it from the private bundle on every attempt (#27675).
type UserSessionWorkflowConfirmation struct {
	Commit string   `json:"commit"`
	Files  []string `json:"files"`
}

func (c *UserSessionWorkflowConfirmation) Error() string {
	if len(c.Files) == 0 {
		return "the branch changed while you were reviewing it, so open Publish spec again"
	}
	return "confirm the workflow files before publishing, since this push can start a workflow run before review"
}

// RequireConfirmation refuses an absent or stale approval, including when
// the head or the set of outgoing files changed while the owner was deciding.
func (c *UserSessionWorkflowConfirmation) RequireConfirmation(confirmed *UserSessionWorkflowConfirmation) error {
	if confirmed == nil && len(c.Files) == 0 {
		return nil
	}
	if confirmed == nil || confirmed.Commit != c.Commit || !slices.Equal(confirmed.Files, c.Files) {
		return c
	}
	return nil
}

// The token tiers a session branch push can use.
const (
	// UserSessionPushTierWorkflows and UserSessionPushTierContributor name
	// the token tier a pushed session branch went out with. The push log and
	// the publish audit carry one of them, so a push that changed workflow
	// files can be found afterwards (#26983).
	UserSessionPushTierWorkflows   = "workflows"
	UserSessionPushTierContributor = "contributor"
)

// NormaliseUserSessionPublishKind validates a request's kind. An absent kind
// is RFC, so every existing caller keeps working; any value other than rfc or
// feature is refused. Both the session-side parser and the hive's publish
// route call it, so the two cannot drift.
func NormaliseUserSessionPublishKind(kind string) (string, error) {
	switch k := strings.ToLower(strings.TrimSpace(kind)); k {
	case "":
		return UserSessionPublishKindRFC, nil
	case UserSessionPublishKindRFC, UserSessionPublishKindFeature:
		return k, nil
	default:
		return "", fmt.Errorf("kind %q is not supported (use %q or %q)", kind, UserSessionPublishKindRFC, UserSessionPublishKindFeature)
	}
}

// Limits of a UserSessionPublishRequest, shared by the session-side check in
// crux/agent and the hive's publish route in pkg/dashboard so the two cannot
// drift. Both sides still enforce them.
const (
	// UserSessionPublishMaxChildren bounds the child issues (or planned tasks)
	// of one request.
	UserSessionPublishMaxChildren = 20
	// UserSessionPublishMaxBlockedBy bounds the blocked_by indexes on one
	// child issue.
	UserSessionPublishMaxBlockedBy = 20
	// UserSessionPublishMaxTitleRunes bounds a title. GitHub allows 256
	// characters and the hive prefixes a filer tag.
	UserSessionPublishMaxTitleRunes = 200
	// UserSessionPublishMaxBodyBytes bounds one issue body before the hive
	// adds its requested-by note (GitHub allows 65536 characters).
	UserSessionPublishMaxBodyBytes = 48 << 10
	// UserSessionPublishMaxLabels bounds the labels of one request.
	UserSessionPublishMaxLabels = 10
	// UserSessionPublishMaxLabelRunes bounds one label name (GitHub's limit
	// is 50 characters).
	UserSessionPublishMaxLabelRunes = 50
)

// NormaliseUserSessionPublishLabels validates a request's labels and returns
// them trimmed, in order, without case-insensitive repeats: at most
// UserSessionPublishMaxLabels entries, each a non-empty single line of valid
// UTF-8 within UserSessionPublishMaxLabelRunes. No labels returns nil.
func NormaliseUserSessionPublishLabels(labels []string) ([]string, error) {
	if len(labels) > UserSessionPublishMaxLabels {
		return nil, fmt.Errorf("labels has too many entries (max %d)", UserSessionPublishMaxLabels)
	}
	if len(labels) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(labels))
	seen := make(map[string]bool, len(labels))
	for i, raw := range labels {
		label := strings.TrimSpace(raw)
		switch {
		case !utf8.ValidString(label):
			return nil, fmt.Errorf("labels[%d] must be valid UTF-8", i)
		case label == "":
			return nil, fmt.Errorf("labels[%d] is empty", i)
		case utf8.RuneCountInString(label) > UserSessionPublishMaxLabelRunes:
			return nil, fmt.Errorf("labels[%d] is longer than %d characters", i, UserSessionPublishMaxLabelRunes)
		case strings.IndexFunc(label, unicode.IsControl) >= 0:
			return nil, fmt.Errorf("labels[%d] must be one line", i)
		}
		key := strings.ToLower(label)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, label)
	}
	return out, nil
}

// ValidateUserSessionPublishBlockedBy validates blocked_by on the RFC and
// children: the RFC cannot declare blocked_by, each child's blocked_by has at
// most UserSessionPublishMaxBlockedBy entries, every entry is an in-range
// 0-based index into children with no self-references or cycles, and returns
// each child's deduplicated blocker indexes in order.
func ValidateUserSessionPublishBlockedBy(rfcBlockedBy []int, childBlockedBy [][]int) ([][]int, error) {
	if len(rfcBlockedBy) > 0 {
		return nil, fmt.Errorf("rfc cannot have blocked_by")
	}
	n := len(childBlockedBy)
	deduped := make([][]int, n)
	for i, raw := range childBlockedBy {
		if len(raw) > UserSessionPublishMaxBlockedBy {
			return nil, fmt.Errorf("children[%d].blocked_by has too many entries (max %d)", i, UserSessionPublishMaxBlockedBy)
		}
		if len(raw) == 0 {
			continue
		}
		seen := make(map[int]bool, len(raw))
		clean := make([]int, 0, len(raw))
		for _, b := range raw {
			if b < 0 || b >= n {
				return nil, fmt.Errorf("children[%d].blocked_by index %d is out of range", i, b)
			}
			if b == i {
				return nil, fmt.Errorf("children[%d].blocked_by cannot reference itself", i)
			}
			if seen[b] {
				continue
			}
			seen[b] = true
			clean = append(clean, b)
		}
		deduped[i] = clean
	}
	state := make([]int, n) // 0=unvisited, 1=visiting, 2=visited
	var visit func(int) error
	visit = func(u int) error {
		state[u] = 1
		for _, v := range deduped[u] {
			switch state[v] {
			case 1:
				return fmt.Errorf("children blocked_by contains a cycle involving child %d", v)
			case 0:
				if err := visit(v); err != nil {
					return err
				}
			}
		}
		state[u] = 2
		return nil
	}
	for i := 0; i < n; i++ {
		if state[i] == 0 {
			if err := visit(i); err != nil {
				return nil, err
			}
		}
	}
	return deduped, nil
}

// ValidateUserSessionPublishPlan checks a structured publish plan against the
// shared limits: at most UserSessionPublishMaxChildren tasks, unique non-empty
// ids a spek:publish marker can carry (UserSessionPublishTaskIDSafe), bounded
// UTF-8 titles/bodies/acceptance items, every depends_on naming a task in the
// plan, and an acyclic dependency graph.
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
		if !UserSessionPublishTaskIDSafe(t.ID) {
			return fmt.Errorf("plan[%d].id %q cannot be written in a spek:publish marker: use ASCII letters, digits and punctuation other than < > ! \" ' ` and no \"--\"", i, t.ID)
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

// UserSessionPublishTaskIDSafe reports whether id survives being written as
// task=<id> in a child's `<!-- spek:publish ... -->` marker and parsed back
// unchanged: printable ASCII with no space, quote, backtick, angle bracket or
// '!', and no "--" (hivecommons/hive#23701). It mirrors safeValue in
// pkg/spekmarker/format.go, which crux cannot import; keep the two in step.
func UserSessionPublishTaskIDSafe(id string) bool {
	if id == "" || strings.Contains(id, "--") {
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
