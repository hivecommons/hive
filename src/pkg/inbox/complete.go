package inbox

import (
	"errors"
	"strings"
)

// ErrNoIssueURL is returned by CompleteLinked without an issue URL.
var ErrNoIssueURL = errors.New("complete: no issue URL given")

// CompleteLinked marks an item processed with a link to an issue that was
// filed outside the hive (hivecommons/hive#22555): the spek_rfc route
// becomes filed with the issue URL and children (the same shape
// RecordRFCPublished writes for a hive-drafted RFC), a "knowledge only"
// dismissal is cleared (the item is accounted for by the issue now), and the
// share history gains a done rfc record pointing at the issue, so GET
// /api/inbox shows the item handled and where it went. No agent is kicked
// and nothing is created upstream. It is idempotent per issue URL: calling
// it again with the same URL adds no history entry. It returns the route
// state and whether a new share record was added.
func (s *Service) CompleteLinked(source, id string, res Result, actor string) (RouteState, bool, error) {
	res.URL = strings.TrimSpace(res.URL)
	if res.URL == "" {
		return RouteState{}, false, ErrNoIssueURL
	}
	var children []string
	seen := map[string]bool{res.URL: true}
	for _, ch := range res.Children {
		ch = strings.TrimSpace(ch)
		if ch == "" || seen[ch] {
			continue
		}
		seen[ch] = true
		children = append(children, ch)
	}
	res.Children = children
	key := Key(source, id)
	st, err := s.Store.Set(key, DestSpekRFC, StatusFiled, res, "")
	if err != nil {
		return RouteState{}, false, err
	}
	if err := s.Store.Dismiss(key, false); err != nil {
		return RouteState{}, false, err
	}
	if shareLinksIssue(s.Store.History(key), res.URL) {
		return st, false, nil
	}
	return st, true, s.recordLinkedShare(key, res, actor)
}

// shareLinksIssue reports whether one of the records already points at url.
func shareLinksIssue(hist []*ShareRecord, url string) bool {
	for _, r := range hist {
		if r.Destination == ShareDestRFC && r.Ref != nil && r.Ref.URL == url {
			return true
		}
	}
	return false
}

// recordLinkedShare completes the item's RFC share history with res: a
// delegated share still in progress is finished as done (the issue the call
// links is what that work became, exactly as RecordRFCPublished completes
// it); with none in progress a done record is appended.
func (s *Service) recordLinkedShare(key string, res Result, actor string) error {
	ref := refFromResult(Item{}, DestSpekRFC, res)
	for _, r := range s.Store.History(key) {
		if r.Destination != ShareDestRFC || r.Status == ShareDone || r.Status == ShareFailed {
			continue
		}
		return s.Store.FinishLatestShare(key, ShareDestRFC, func(rec *ShareRecord) {
			rec.Status, rec.Reason, rec.Ref = ShareDone, "", ref
			if rec.Actor == "" {
				rec.Actor = actor
			}
			t := s.now()
			rec.FinishedAt = &t
		})
	}
	t := s.now()
	_, err := s.Store.AppendShare(key, ShareRecord{
		Destination: ShareDestRFC,
		Actor:       actor,
		StartedAt:   t,
		FinishedAt:  &t,
		Status:      ShareDone,
		Ref:         ref,
	})
	return err
}
