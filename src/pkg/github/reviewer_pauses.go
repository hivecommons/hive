package github

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// ReviewerPauseLogFile records windows during which every configured
	// reviewer agent was paused (#24046), so PRs waiting on review in those
	// windows can be marked and excluded from time-to-merge.
	ReviewerPauseLogFile      = "reviewer-pauses.json"
	reviewerPauseLogRetention = 400 * 24 * time.Hour
	reviewerPauseMaxWindows   = 1000
)

// ReviewerPauseLogPath is where reviewer pause windows are persisted. It is a
// var so tests can redirect it to a temp directory.
var ReviewerPauseLogPath = filepath.Join(ReviewLinksDir, ReviewerPauseLogFile)

var reviewerPausesMu sync.Mutex

var errCorruptReviewerPauseLedger = errors.New("corrupt reviewer pause ledger")

// ReviewerPauseWindow is one interval during which no configured reviewer
// agent was available. End is zero while the pause is still active.
type ReviewerPauseWindow struct {
	Start  time.Time `json:"start"`
	End    time.Time `json:"end,omitzero"`
	Reason string    `json:"reason,omitempty"`
}

type reviewerPauseLedger struct {
	GeneratedAt time.Time             `json:"generated_at"`
	Windows     []ReviewerPauseWindow `json:"windows"`
}

// LoadReviewerPauses reads the persisted reviewer pause windows from path
// (defaulting to ReviewerPauseLogPath). A missing file returns an empty slice.
func LoadReviewerPauses(path string) ([]ReviewerPauseWindow, error) {
	if strings.TrimSpace(path) == "" {
		path = ReviewerPauseLogPath
	}
	reviewerPausesMu.Lock()
	defer reviewerPausesMu.Unlock()
	return loadReviewerPausesLocked(path)
}

func loadReviewerPausesLocked(path string) ([]ReviewerPauseWindow, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var ledger reviewerPauseLedger
	if err := json.Unmarshal(data, &ledger); err != nil {
		return nil, fmt.Errorf("%w: parsing %s: %w", errCorruptReviewerPauseLedger, path, err)
	}
	return ledger.Windows, nil
}

// RecordReviewerAvailability opens a pause window when available is false (if
// none is currently open) and closes the open window when available is true.
// It is idempotent so repeated state callbacks do not create duplicate entries.
func RecordReviewerAvailability(path string, available bool, reason string, at time.Time) error {
	if strings.TrimSpace(path) == "" {
		path = ReviewerPauseLogPath
	}
	if at.IsZero() {
		at = time.Now().UTC()
	} else {
		at = at.UTC()
	}
	reviewerPausesMu.Lock()
	defer reviewerPausesMu.Unlock()
	windows, err := loadReviewerPausesLocked(path)
	if err != nil {
		if !errors.Is(err, errCorruptReviewerPauseLedger) {
			return err
		}
		// Start fresh only on a corrupt JSON file rather than overwriting
		// pause history after a transient read/permission error.
		windows = nil
	}
	changed := false
	openIdx := -1
	for i := len(windows) - 1; i >= 0; i-- {
		if windows[i].End.IsZero() {
			openIdx = i
			break
		}
	}
	if !available {
		if openIdx < 0 {
			windows = append(windows, ReviewerPauseWindow{
				Start:  at,
				Reason: strings.TrimSpace(reason),
			})
			changed = true
		}
	} else if openIdx >= 0 {
		end := at
		if end.Before(windows[openIdx].Start) {
			end = windows[openIdx].Start
		}
		windows[openIdx].End = end
		changed = true
	}
	if !changed {
		return nil
	}
	cutoff := at.Add(-reviewerPauseLogRetention)
	kept := make([]ReviewerPauseWindow, 0, len(windows))
	for _, w := range windows {
		if !w.End.IsZero() && w.End.Before(cutoff) {
			continue
		}
		kept = append(kept, w)
	}
	if len(kept) > reviewerPauseMaxWindows {
		kept = kept[len(kept)-reviewerPauseMaxWindows:]
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(reviewerPauseLedger{
		GeneratedAt: at,
		Windows:     kept,
	}, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// PRDelayedByReviewerPause reports whether pr's review was delayed by a
// reviewer pause: either explicitly marked on pr.Rework.ReviewerPauseDelayed or
// because a recorded pause window overlapped pr's waiting-for-review span
// before its first review settled (or before merge when first review is
// unknown).
func PRDelayedByReviewerPause(pr PullRequest, pauses []ReviewerPauseWindow, now time.Time) bool {
	if pr.Rework.ReviewerPauseDelayed {
		return true
	}
	if len(pauses) == 0 || pr.CreatedAt.IsZero() {
		return false
	}
	end := pr.MergedAt
	if end.IsZero() {
		end = pr.ClosedAt
	}
	if end.IsZero() {
		end = now
	}
	if end.IsZero() || end.Before(pr.CreatedAt) {
		return false
	}
	for _, p := range pauses {
		if p.Start.IsZero() {
			continue
		}
		pEnd := p.End
		if pEnd.IsZero() {
			pEnd = now
		}
		if pEnd.IsZero() || pEnd.Before(p.Start) {
			continue
		}
		// Overlap check between [pr.CreatedAt, end] and [p.Start, pEnd].
		if end.Before(p.Start) || pr.CreatedAt.After(pEnd) {
			continue
		}
		// If the PR already received its first review before this pause began,
		// the pause did not delay initial review unless another signal marked it.
		if !pr.Rework.FirstReviewAt.IsZero() && pr.Rework.FirstReviewAt.Before(p.Start) {
			continue
		}
		return true
	}
	return false
}
