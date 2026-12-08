package dashboard

import (
	"strings"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Difficulty buckets for one PR (hivecommons/hive#22314). The bucket is
// computed at read time, so the thresholds can change without a migration.
const (
	difficultyEasy    = "easy"
	difficultyMedium  = "medium"
	difficultyHard    = "hard"
	difficultyUnknown = "unknown"

	// A PR is easy at or under both limits, hard at or over either.
	difficultyEasyMaxFiles = 2
	difficultyEasyMaxLines = 50
	difficultyHardMinFiles = 8
	difficultyHardMinLines = 400
)

// effectiveDifficultyBuckets are the known buckets, in display order.
var effectiveDifficultyBuckets = []string{difficultyEasy, difficultyMedium, difficultyHard}

// effectiveDifficultyMix counts a row's merged PRs per difficulty bucket. The
// four counts sum to the row's merged PRs.
type effectiveDifficultyMix struct {
	Easy    int `json:"easy"`
	Medium  int `json:"medium"`
	Hard    int `json:"hard"`
	Unknown int `json:"unknown"`
}

func (m *effectiveDifficultyMix) add(bucket string) {
	switch bucket {
	case difficultyEasy:
		m.Easy++
	case difficultyMedium:
		m.Medium++
	case difficultyHard:
		m.Hard++
	default:
		m.Unknown++
	}
}

// difficultyLabelBuckets are labels that state a PR's size or complexity
// outright. They win over everything else.
var difficultyLabelBuckets = map[string]string{
	"complexity/simple":  difficultyEasy,
	"complexity/medium":  difficultyMedium,
	"complexity/complex": difficultyHard,
	"size/xs":            difficultyEasy,
	"size/s":             difficultyEasy,
	"size/m":             difficultyMedium,
	"size/l":             difficultyHard,
	"size/xl":            difficultyHard,
	"size/xxl":           difficultyHard,
}

// difficultyKindLean are issue-type labels that only suggest a bucket. They
// are used when neither an explicit label nor the diff size is known.
var difficultyKindLean = map[string]string{
	"kind/docs":          difficultyEasy,
	"kind/doc":           difficultyEasy,
	"kind/documentation": difficultyEasy,
	"documentation":      difficultyEasy,
	"kind/typo":          difficultyEasy,
	"kind/dependency":    difficultyEasy,
	"kind/dependencies":  difficultyEasy,
	"dependencies":       difficultyEasy,
	"kind/feature":       difficultyHard,
	"kind/refactor":      difficultyHard,
	"kind/epic":          difficultyHard,
	"kind/design":        difficultyHard,
}

// prDifficultyBucket estimates how hard a PR's task was, in this order:
// an explicit size or complexity label, then the measured diff size (files
// and lines changed), then an issue-type label that leans one way. A PR with
// none of these is unknown.
func prDifficultyBucket(pr ghpkg.PullRequest) string {
	if b := difficultyFromLabels(pr.Labels, difficultyLabelBuckets); b != "" {
		return b
	}
	if pr.DiffSizeKnown {
		return difficultyFromDiff(pr.DiffChangedFiles, pr.DiffAdditions+pr.DiffDeletions)
	}
	if b := difficultyFromLabels(pr.Labels, difficultyKindLean); b != "" {
		return b
	}
	return difficultyUnknown
}

// difficultyFromLabels returns the hardest bucket any label maps to, so a PR
// labelled both easy and hard counts as hard.
func difficultyFromLabels(labels []string, table map[string]string) string {
	best := ""
	for _, l := range labels {
		b := table[strings.ToLower(strings.TrimSpace(l))]
		if difficultyRank(b) > difficultyRank(best) {
			best = b
		}
	}
	return best
}

func difficultyRank(bucket string) int {
	switch bucket {
	case difficultyEasy:
		return 1
	case difficultyMedium:
		return 2
	case difficultyHard:
		return 3
	default:
		return 0
	}
}

func difficultyFromDiff(files, lines int) string {
	switch {
	case files >= difficultyHardMinFiles || lines >= difficultyHardMinLines:
		return difficultyHard
	case files <= difficultyEasyMaxFiles && lines <= difficultyEasyMaxLines:
		return difficultyEasy
	default:
		return difficultyMedium
	}
}
