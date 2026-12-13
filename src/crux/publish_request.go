package crux

import "fmt"

// UserSessionPublishIssue is one issue of a session's handed-over publish
// request (crux/agent aliases it).
type UserSessionPublishIssue struct {
	Title     string `json:"title"`
	Body      string `json:"body"`
	BlockedBy []int  `json:"blocked_by,omitempty"`
}

// UserSessionPublishRequest is the whole content of an outbound publish
// request file. It deliberately has no repo, branch or requester field.
type UserSessionPublishRequest struct {
	RFC      UserSessionPublishIssue   `json:"rfc"`
	Children []UserSessionPublishIssue `json:"children"`
}

// Limits of a UserSessionPublishRequest, shared by the session-side check in
// crux/agent and the hive's publish route in pkg/dashboard so the two cannot
// drift. Both sides still enforce them.
const (
	// UserSessionPublishMaxChildren bounds the child issues of one request.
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
)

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
