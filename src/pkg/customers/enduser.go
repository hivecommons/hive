package customers

import (
	"strings"
)

// botLoginSuffix is the GitHub App bot suffix. A GitHub App acts as
// "<app>[bot]"; no such login is a person, so it can never be an end user
// however the store was fed.
const botLoginSuffix = "[bot]"

// IsEndUser reports whether a GitHub login belongs to a customer whose
// end-user tag is on. This is the hive's own definition of an end user: the
// `end-user` tag (TagEndUser), which the sweep sets for a person whose only
// work is reporting an issue (RuleReportedIssue) and which a person may also
// set or clear by hand. A manual value wins, so an operator who marks
// someone an end user, or clears the tag, is honoured here without a second
// rule.
//
// Every other case answers false and claims nothing:
//   - a login the store does not hold is unknown, not a non-end-user;
//   - a login whose profile was forgotten resolves through the tombstone
//     check in Store.Lookup and is gone, so the mark and its priority
//     disappear on the next resolution;
//   - a login merged into another profile resolves to the surviving person,
//     whose tags are the answer;
//   - a bot or app login is never an end user.
//
// The answer is a single derived bit about one login; it exposes no name,
// goal or history, so it needs no viewer.
func (s *Service) IsEndUser(login string) bool {
	return isEndUser(s.store, login)
}

// IsEndUser is the store-level form for callers that hold no Service.
func (s *Store) IsEndUser(login string) bool {
	return isEndUser(s, login)
}

func isEndUser(store *Store, login string) bool {
	if store == nil {
		return false
	}
	login = strings.TrimSpace(strings.TrimPrefix(login, "@"))
	if login == "" || strings.HasSuffix(strings.ToLower(login), botLoginSuffix) {
		return false
	}
	p, ok := store.Lookup(KindGitHub, login)
	if !ok {
		return false
	}
	return p.HasTag(TagEndUser)
}
