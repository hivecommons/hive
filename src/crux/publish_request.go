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
	Title     string `json:"title"`
	Body      string `json:"body"`
	BlockedBy []int  `json:"blocked_by,omitempty"`
}

// UserSessionPublishRequest is the whole content of an outbound publish
// request file. It deliberately has no repo, branch or requester field.
// Labels are spektacular's configured publish.github.labels (for example a
// release-line label such as v6), put on the RFC and on every child; the hive
// applies only those the repository already has, like `spektacular publish`.
type UserSessionPublishRequest struct {
	RFC      UserSessionPublishIssue   `json:"rfc"`
	Children []UserSessionPublishIssue `json:"children"`
	Labels   []string                  `json:"labels,omitempty"`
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
