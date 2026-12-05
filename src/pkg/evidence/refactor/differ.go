// Package refactor identifies advisory refactoring candidates from complexity
// snapshots. Snapshots measure Go code only and do not locate vet warnings.
package refactor

import (
	"sort"
	"time"

	"github.com/hivecommons/hive/pkg/evidence/complexity"
	"github.com/hivecommons/hive/pkg/hotspot"
)

// Candidate is an observed increase in one function's cyclomatic complexity.
// Churn is the number of PRs touching its file in the supplied hotspot window;
// zero means no churn was reported, not necessarily that the file never changed.
type Candidate struct {
	Repo, File, Function                              string
	PreviousComplexity, Complexity, Regression, Churn int
	Score                                             int64
	EvidenceIDs                                       []string
}

type functionKey struct{ file, name string }

// Diff compares snapshots of the same repo, oldest first. Only functions present
// in both snapshots, whose complexity increased and is now above the current
// threshold, are candidates. Old snapshots contain only their ten largest
// hotspots, so absence from those snapshots is not evidence of a regression.
// Duplicate file/name identities are ambiguous and are excluded. The score is
// current complexity times observed file PR count times the increase; missing
// churn scores zero. EvidenceIDs identify the two repo-relative snapshot files.
func Diff(previous, current complexity.Snapshot, hotspots []hotspot.Hotspot) []Candidate {
	if previous.Repo == "" || previous.Repo != current.Repo {
		return nil
	}
	before, err := time.Parse("2006-01", previous.Month)
	if err != nil {
		return nil
	}
	after, err := time.Parse("2006-01", current.Month)
	if err != nil || !after.After(before) {
		return nil
	}

	functions := func(s complexity.Snapshot) []complexity.Function {
		if s.FunctionMeasurements != nil {
			return s.FunctionMeasurements
		}
		return s.Hotspots
	}
	index := func(fs []complexity.Function) map[functionKey]complexity.Function {
		m := make(map[functionKey]complexity.Function, len(fs))
		for _, f := range fs {
			key := functionKey{f.File, f.Name}
			if _, exists := m[key]; exists {
				m[key] = complexity.Function{} // ambiguous, including subsequent duplicates
			} else {
				m[key] = f
			}
		}
		return m
	}
	old, now := index(functions(previous)), index(functions(current))
	churn := make(map[string]int, len(hotspots))
	for _, h := range hotspots {
		if h.Repo == current.Repo && h.PRs > churn[h.File] {
			churn[h.File] = h.PRs
		}
	}
	threshold := current.Threshold
	if threshold <= 0 {
		threshold = complexity.DefaultThreshold
	}
	var result []Candidate
	for key, f := range now {
		p, ok := old[key]
		if !ok || key.file == "" || key.name == "" || f.Name == "" || p.Name == "" || f.Cyclo <= threshold || f.Cyclo <= p.Cyclo {
			continue
		}
		delta := f.Cyclo - p.Cyclo
		c := Candidate{
			Repo: current.Repo, File: key.file, Function: key.name,
			PreviousComplexity: p.Cyclo, Complexity: f.Cyclo, Regression: delta,
			Churn:       churn[key.file],
			EvidenceIDs: []string{"complexity/" + previous.Month + ".json", "complexity/" + current.Month + ".json"},
		}
		c.Score = int64(c.Complexity) * int64(c.Churn) * int64(c.Regression)
		result = append(result, c)
	}
	sort.Slice(result, func(i, j int) bool {
		a, b := result[i], result[j]
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Function < b.Function
	})
	return result
}
