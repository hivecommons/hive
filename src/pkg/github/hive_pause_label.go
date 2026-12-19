package github

// Foreign `hive-pause/` holds (rows 18524, 20809, 21298 and 24964; the
// hivecommons/hive#25178 family).
// A dashboard hold is written as `hive-pause/<hive-id>` and only ever means
// something to the hive
// whose id it carries: another hive's pause label is not a hold for this one,
// and a pause label stamped by a hive id that no longer exists can never be
// released by anybody — the hive that would lift it is gone, so the item sits
// underneath it forever.
//
// The reader used to be ambiguous here. `HasHoldLabelWith` matches generic
// hold spellings by substring (`hold`, `on-hold`, `hold/review`), and a hosted
// hive id contains the literal `hold` — `hosted-available-oke-11-placeholder`
// ends in "placeHOLDer". So a stale pause label was read as a generic `hold`
// by the substring rule even though its exact spelling is not this hive's
// pause label. The item then read as held to the enumeration and as actionable
// by every label-only reader, and nothing could ever lift it.
//
// The rule now: a `hive-pause/` label gates the item only when it spells this
// hive's own pause label exactly (CanonicalHiveHoldLabel, including the
// truncation-plus-hash form it uses over GitHub's 50-character cap). Any other
// `hive-pause/` label is a stale foreign hold: it never gates, and it is
// reported once so an operator can remove it.

import (
	"log/slog"
	"strconv"
	"strings"
	"sync"
)

// staleHivePauseReportMax bounds the once-per-item report ledger. Past it the
// ledger is dropped wholesale rather than evicted piecemeal, like the hive's
// other bounded caches: a re-report after the drop costs one log line.
const staleHivePauseReportMax = 8192

// StaleHivePauseHold is one `hive-pause/` label found on an item that is not
// this hive's own pause label.
type StaleHivePauseHold struct {
	// Repo is the item's owner/name.
	Repo string
	// Number is the issue or pull request number.
	Number int
	// Label is the stale label exactly as the forge spells it.
	Label string
	// HoldLabel is this hive's own pause label, for the operator's comparison.
	HoldLabel string
}

// ForeignHivePauseLabels returns, in label order, the `hive-pause/` labels in
// labels that match no `hive-pause/` entry in holdLabels (the hold labels the
// client was configured with, which carry this hive's own pause label). An
// empty holdLabels makes every pause label foreign, which is correct: a
// reader with no hive pause label configured has no hold to honour.
func ForeignHivePauseLabels(labels, holdLabels []string) []string {
	own := make([]string, 0, 1)
	for _, label := range holdLabels {
		if trimmed := strings.TrimSpace(label); trimmed != "" && strings.HasPrefix(strings.ToLower(trimmed), HiveHoldLabelPrefix) {
			own = append(own, trimmed)
		}
	}
	var out []string
	for _, label := range labels {
		trimmed := strings.TrimSpace(label)
		lower := strings.ToLower(trimmed)
		if trimmed == "" || !strings.HasPrefix(lower, HiveHoldLabelPrefix) {
			continue
		}
		ours := false
		for _, ownLabel := range own {
			if strings.EqualFold(ownLabel, trimmed) {
				ours = true
				break
			}
		}
		if !ours {
			out = append(out, trimmed)
		}
	}
	return out
}

// staleHivePauseState is the process-wide report ledger. A stale foreign hold
// is worth one operator-visible line per item and label, not one per
// enumeration cycle: the label does not change until a person removes it.
type staleHivePauseState struct {
	mu       sync.Mutex
	reported map[string]bool
	// sink, when set, receives each newly reported hold. Tests install one; in
	// production the logger is the report.
	sink func(StaleHivePauseHold)
}

var staleHivePauses = staleHivePauseState{}

// SetStaleHivePauseSink installs a receiver for newly reported stale foreign
// pause holds (nil clears it). It is a test and dashboard seam; the logger
// always receives the same report.
func SetStaleHivePauseSink(fn func(StaleHivePauseHold)) {
	staleHivePauses.mu.Lock()
	defer staleHivePauses.mu.Unlock()
	staleHivePauses.sink = fn
}

// resetStaleHivePauseReports clears the once-per-item ledger. Tests call it so
// each case starts from "never reported".
func resetStaleHivePauseReports() {
	staleHivePauses.mu.Lock()
	defer staleHivePauses.mu.Unlock()
	staleHivePauses.reported = nil
}

// holdLabelsSnapshot returns a copy of the client's configured hold labels.
func (c *Client) holdLabelsSnapshot() []string {
	if c == nil {
		return nil
	}
	c.holdLabelsMu.RLock()
	defer c.holdLabelsMu.RUnlock()
	return append([]string(nil), c.holdLabels...)
}

// ReportStaleHivePauseHolds reports every stale foreign `hive-pause/` label on
// repo#number once per process and returns the holds newly reported this call
// (empty when all were reported before). It reads labels only and never
// writes to the forge: a foreign hold is ignored by the hold gate and named
// here so an operator can remove the label.
func (c *Client) ReportStaleHivePauseHolds(logger *slog.Logger, repo string, number int, labels []string) []StaleHivePauseHold {
	if c == nil || number <= 0 || strings.TrimSpace(repo) == "" {
		return nil
	}
	foreign := ForeignHivePauseLabels(labels, c.holdLabelsSnapshot())
	if len(foreign) == 0 {
		return nil
	}
	own := c.CanonicalHoldLabel()
	staleHivePauses.mu.Lock()
	if staleHivePauses.reported == nil || len(staleHivePauses.reported) >= staleHivePauseReportMax {
		staleHivePauses.reported = map[string]bool{}
	}
	var fresh []StaleHivePauseHold
	var sink func(StaleHivePauseHold)
	sink = staleHivePauses.sink
	for _, label := range foreign {
		key := strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number) + "|" + strings.ToLower(label)
		if staleHivePauses.reported[key] {
			continue
		}
		staleHivePauses.reported[key] = true
		fresh = append(fresh, StaleHivePauseHold{Repo: repo, Number: number, Label: label, HoldLabel: own})
	}
	staleHivePauses.mu.Unlock()
	for _, hold := range fresh {
		if logger != nil {
			logger.Warn("hold: ignoring a hive-pause label stamped with a foreign hive id; it is a stale hold this hive can never lift, so it does not gate the item. Remove the label to clean it up",
				"repo", hold.Repo, "number", hold.Number, "label", hold.Label, "hive_hold_label", hold.HoldLabel)
		}
		if sink != nil {
			sink(hold)
		}
	}
	return fresh
}
