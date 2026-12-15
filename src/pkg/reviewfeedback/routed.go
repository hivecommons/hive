package reviewfeedback

import (
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// The agent a kick was routed to (hivecommons/hive#22880). When the agent that
// opened a PR is not available, the sweep hands the review to a fallback
// fixer; the proxy's review-thread gate reads this record so that fallback may
// answer the threads it was handed, on that PR only, while the kick is
// current.

// RoutedReplyWindow is how long after a kick the agent it was routed to may
// still reply in the PR's review threads when it did not open the PR. A later
// kick replaces the record.
const RoutedReplyWindow = 24 * time.Hour

// RecordKickRouted is RecordKickHead that also remembers which agent the kick
// went to, so the review-thread gate lets that agent answer the threads it
// was handed even when another agent opened the PR (hivecommons/hive#22880).
// An empty agent clears the record.
func (s *Store) RecordKickRouted(key string, items []github.FeedbackItem, head, agent string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.get(key)
	for _, it := range items {
		st.Handled[it.ID] = now
	}
	st.LastKick = now
	st.KickTimes = append(st.KickTimes, now)
	st.LastKickIDs = feedbackIDs(items)
	sort.Strings(st.LastKickIDs)
	st.LastKickHead = head
	st.RoutedAgent, st.RoutedAt = strings.TrimSpace(agent), now
	if st.RoutedAgent == "" {
		st.RoutedAt = time.Time{}
	}
	if st.RetryPending {
		st.Retries++
	} else {
		st.Retries = 0
	}
	st.RetryPending, st.StrandedClosed = false, false
	return s.saveLocked(now)
}

// RoutedAgentFor returns the agent the sweep last routed repo#number's review
// feedback to, while that kick is younger than window. The PR is matched
// case-insensitively, since the proxy reads it from a request path. A record
// dated in the future (clock trouble) does not count.
func (s *Store) RoutedAgentFor(repo string, number int, now time.Time, window time.Duration) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := Key(repo, number)
	st := s.PRs[key]
	if st == nil {
		for k, v := range s.PRs {
			if strings.EqualFold(k, key) {
				st = v
				break
			}
		}
	}
	if st == nil || st.RoutedAgent == "" || st.RoutedAt.IsZero() {
		return "", false
	}
	if age := now.Sub(st.RoutedAt); age < 0 || age >= window {
		return "", false
	}
	return st.RoutedAgent, true
}
