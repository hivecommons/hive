package complexity

import (
	"path/filepath"
	"sort"
	"strings"
)

// Regression kinds.
const (
	// RegressionFunction is a function over the threshold whose cyclomatic
	// complexity rose since the previous snapshot.
	RegressionFunction = "function"
	// RegressionWarnings is a static-analysis tool whose finding count rose
	// since the previous snapshot.
	RegressionWarnings = "warnings"
)

// Regression is one snapshot-over-snapshot regression (hivecommons/hive#21517).
type Regression struct {
	Kind string `json:"kind"`
	// File is the function's file; empty for a warnings regression, because
	// snapshots count warnings per tool, not per file.
	File string `json:"file,omitempty"`
	// Name is the function name, or the tool for a warnings regression.
	Name   string `json:"name"`
	Before int    `json:"before"`
	After  int    `json:"after"`
	// BeforeBound is true when the function was not in the previous
	// snapshot's hotspot list, so Before is an upper bound (the list's
	// lowest value), not a measurement.
	BeforeBound bool `json:"before_bound,omitempty"`
	Threshold   int  `json:"threshold,omitempty"`
}

// Key is the dedupe identity: the file for a function regression, so a file
// carries at most one open refactor bead, and the tool for warnings.
func (r Regression) Key() string {
	if r.Kind == RegressionWarnings {
		return RegressionWarnings + ":" + r.Name
	}
	return "file:" + r.File
}

// Delta is how much the value rose; at least 1.
func (r Regression) Delta() int {
	if d := r.After - r.Before; d > 0 {
		return d
	}
	return 1
}

// Score is the filing priority: complexity (or warning count) x churn x the
// size of the recent regression. churn below 1 counts as 1, so a file the
// churn source has not seen still ranks by its regression.
func (r Regression) Score(churn int) float64 {
	if churn < 1 {
		churn = 1
	}
	return float64(r.After) * float64(churn) * float64(r.Delta())
}

// Diff returns the regressions from prev to cur: functions in cur's hotspot
// list (the top maxHotspots by complexity, not every function) that are over
// cur's threshold and whose complexity rose (or that entered the list above
// its previous floor), and tools whose warning count rose. A function ranked
// below the list is not seen. A tool absent
// from prev is skipped, since its first count is a new analyzer, not a
// regression. Results are sorted by kind, file and name.
func Diff(prev, cur Snapshot) []Regression {
	threshold := cur.Threshold
	if threshold <= 0 {
		threshold = DefaultThreshold
	}
	before := make(map[string]int, len(prev.Hotspots))
	floor := 0
	for i, f := range prev.Hotspots {
		before[f.File+"\x00"+f.Name] = f.Cyclo
		if i == 0 || f.Cyclo < floor {
			floor = f.Cyclo
		}
	}
	listFull := len(prev.Hotspots) >= maxHotspots
	var out []Regression
	for _, f := range cur.Hotspots {
		if f.Cyclo <= threshold {
			continue
		}
		r := Regression{Kind: RegressionFunction, File: f.File, Name: f.Name, After: f.Cyclo, Threshold: threshold}
		if was, ok := before[f.File+"\x00"+f.Name]; ok {
			if f.Cyclo <= was {
				continue
			}
			r.Before = was
		} else if listFull {
			// Not listed before: it was at most the list's floor.
			if f.Cyclo <= floor {
				continue
			}
			r.Before, r.BeforeBound = floor, true
		}
		// Otherwise a short list held every function, so an unlisted one
		// is new and Before stays 0.
		out = append(out, r)
	}
	for tool, n := range cur.WarningsByTool {
		was, ok := prev.WarningsByTool[tool]
		if !ok || n <= was {
			continue
		}
		out = append(out, Regression{Kind: RegressionWarnings, Name: tool, Before: was, After: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Previous returns repo's latest snapshot from a month before month; ok is
// false when there is none.
func Previous(root, repo, month string) (Snapshot, bool, error) {
	files, err := monthFiles(root, repo)
	if err != nil {
		return Snapshot{}, false, err
	}
	for i := len(files) - 1; i >= 0; i-- {
		if strings.TrimSuffix(filepath.Base(files[i]), ".json") >= month {
			continue
		}
		s, lerr := Load(files[i])
		if lerr != nil {
			continue
		}
		return s, true, nil
	}
	return Snapshot{}, false, nil
}
