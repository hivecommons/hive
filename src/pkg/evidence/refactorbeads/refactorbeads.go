// Package refactorbeads turns complexity and warning regressions between two
// monthly snapshots (pkg/evidence/complexity) into refactor beads on the
// quality lane (hivecommons/hive#21517, RFC #21419 mechanism M2). It is
// modeled on the merge-hotspot filer (pkg/hotspot/issue.go): at most one open
// bead per file (or per tool for warnings), a per-repo weekly cap, and the
// highest-priority regression filed first. A key is never filed twice for the
// same snapshot pair, even after its bead is closed or archived. Off unless
// evidence.complexity.refactor_beads is set.
//
// Overflow is dropped on purpose. The filer runs once per repo per month,
// when a new snapshot is written, and each run diffs only that snapshot
// against the previous one. A regression that is over the cap in that run is
// not stored or retried: next month it is reported again only if its value
// rose again. In practice the weekly cap is therefore the most beads one
// snapshot can file per repo, and the rest wait for the next rise.
package refactorbeads

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/evidence/complexity"
)

// Agent is the lane refactor beads are routed to.
const Agent = "quality"

// DefaultWeeklyCap is how many refactor beads one repo may get per rolling
// week when no cap is configured (decision recorded on #21517).
const DefaultWeeklyCap = 3

// Week is the cap window.
const Week = 7 * 24 * time.Hour

// Metadata keys on a refactor bead. Repo and key are the dedupe identity;
// filed_at drives the weekly cap.
const (
	MetaRepo     = "refactor_repo"
	MetaKey      = "refactor_key"
	MetaFiledAt  = "refactor_filed_at"
	MetaScore    = "refactor_score"
	MetaEvidence = "refactor_evidence"
)

// Filer files refactor beads into Store.
type Filer struct {
	// Store is the quality lane's bead store. A nil store files nothing.
	Store *beads.Store
	// WeeklyCap caps beads filed per repo per rolling week (<=0 means
	// DefaultWeeklyCap). Closed beads still count, so closing one early
	// does not let the filer flood the lane. Regressions over the cap are
	// dropped, not carried forward (see the package doc).
	WeeklyCap int
	// Churn returns how often file changed recently; nil or <1 counts as 1.
	Churn func(repo, file string) int
	Now   func() time.Time
	Logf  func(format string, args ...any)
}

// Outcome is what File decided for one regression.
type Outcome struct {
	Key    string
	Action string // "filed", "open", "duplicate", "capped", "error"
	BeadID string
	Score  float64
	Err    error
}

// File diffs prev against cur and files a bead for each regression, highest
// score first, skipping any whose key already has an open bead and stopping
// at the repo's weekly cap. Regressions over the cap come back as "capped"
// outcomes and are not remembered; the caller drops them. Calling it again
// for the same pair never refiles a key, whether its bead is open, closed
// ("duplicate") or archived. If the archive cannot be read, nothing is filed
// and every regression comes back as "error".
func (f *Filer) File(prev, cur complexity.Snapshot) []Outcome {
	if f.Store == nil {
		return nil
	}
	now := time.Now
	if f.Now != nil {
		now = f.Now
	}
	weeklyCap := f.WeeklyCap
	if weeklyCap <= 0 {
		weeklyCap = DefaultWeeklyCap
	}
	logf := f.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	repo := cur.Repo
	type ranked struct {
		r     complexity.Regression
		score float64
	}
	var rs []ranked
	for _, r := range complexity.Diff(prev, cur) {
		churn := 1
		if f.Churn != nil && r.File != "" {
			churn = f.Churn(repo, r.File)
		}
		rs = append(rs, ranked{r: r, score: r.Score(churn)})
	}
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].score > rs[j].score })

	open, filed, filedThisWeek, err := f.state(repo, now())
	if err != nil {
		logf("refactorbeads: %s: not filing: %v", repo, err)
	}
	evidence := evidenceID(prev, cur)
	cappedLogged := false
	var out []Outcome
	for _, x := range rs {
		key := x.r.Key()
		if err != nil {
			out = append(out, Outcome{Key: key, Action: "error", Score: x.score, Err: err})
			continue
		}
		if id, ok := open[key]; ok {
			out = append(out, Outcome{Key: key, Action: "open", BeadID: id, Score: x.score})
			continue
		}
		if id, ok := filed[filing{key, evidence}]; ok {
			out = append(out, Outcome{Key: key, Action: "duplicate", BeadID: id, Score: x.score})
			continue
		}
		if filedThisWeek >= weeklyCap {
			if !cappedLogged {
				logf("refactorbeads: %s: not filing for %s, %d bead(s) filed in the last week (cap %d)", repo, key, filedThisWeek, weeklyCap)
				cappedLogged = true
			}
			out = append(out, Outcome{Key: key, Action: "capped", Score: x.score})
			continue
		}
		id, err := f.create(repo, key, x.r, x.score, prev, cur, now())
		if err != nil {
			logf("refactorbeads: %s: file bead for %s: %v", repo, key, err)
			out = append(out, Outcome{Key: key, Action: "error", Score: x.score, Err: err})
			continue
		}
		open[key] = id
		filedThisWeek++
		logf("refactorbeads: %s: filed bead %s for %s", repo, id, key)
		out = append(out, Outcome{Key: key, Action: "filed", BeadID: id, Score: x.score})
	}
	return out
}

// filing identifies one key filed for one snapshot pair.
type filing struct{ key, evidence string }

func evidenceID(prev, cur complexity.Snapshot) string {
	return fmt.Sprintf("complexity/%s.json..complexity/%s.json", prev.Month, cur.Month)
}

// state returns repo's open refactor beads by key, every filing on record
// (live or archived) and how many beads were filed within the last week.
func (f *Filer) state(repo string, now time.Time) (map[string]string, map[filing]string, int, error) {
	open := map[string]string{}
	filed := map[filing]string{}
	seen := map[string]bool{}
	week := 0
	account := func(id string, b *beads.Bead) bool {
		if seen[id] || b.Meta(MetaRepo) != repo {
			return false
		}
		seen[id] = true
		filed[filing{b.Meta(MetaKey), b.Meta(MetaEvidence)}] = id
		if t, err := time.Parse(time.RFC3339, b.Meta(MetaFiledAt)); err == nil && now.Sub(t) < Week {
			week++
		}
		return true
	}
	f.Store.ReadEach(beads.ListFilter{}, func(b *beads.Bead) {
		if account(b.ID, b) && b.Status != beads.StatusClosed && b.Status != beads.StatusDone {
			open[b.Meta(MetaKey)] = b.ID
		}
	})
	// Read the archive after the live beads: archiving appends before it
	// removes, so a bead archived in between is still seen.
	err := f.Store.ReadArchive(func(a beads.ArchivedBead) {
		account(a.ID, &beads.Bead{Metadata: a.Metadata})
	})
	return open, filed, week, err
}

func (f *Filer) create(repo, key string, r complexity.Regression, score float64, prev, cur complexity.Snapshot, now time.Time) (string, error) {
	b, err := f.Store.Create(Title(repo, r), beads.TypeTask, beads.PriorityLow, Agent, "")
	if err != nil {
		return "", err
	}
	if err := f.Store.MarkHiveFiled(b.ID); err != nil {
		return b.ID, err
	}
	evidence := evidenceID(prev, cur)
	err = f.Store.Update(b.ID, func(b *beads.Bead) {
		b.Notes = Body(repo, r, score, prev, cur)
		if b.Metadata == nil {
			b.Metadata = map[string]interface{}{}
		}
		b.Metadata[MetaRepo] = repo
		b.Metadata[MetaKey] = key
		b.Metadata[MetaFiledAt] = now.UTC().Format(time.RFC3339)
		b.Metadata[MetaScore] = fmt.Sprintf("%.0f", score)
		b.Metadata[MetaEvidence] = evidence
	})
	return b.ID, err
}

// Title is the bead title for a regression.
func Title(repo string, r complexity.Regression) string {
	if r.Kind == complexity.RegressionWarnings {
		return fmt.Sprintf("refactor: %s %s warnings rose %d to %d", repo, r.Name, r.Before, r.After)
	}
	return fmt.Sprintf("refactor: %s %s %s cyclomatic complexity rose %s to %d", repo, r.File, r.Name, before(r), r.After)
}

func before(r complexity.Regression) string {
	if r.BeforeBound {
		return fmt.Sprintf("at most %d", r.Before)
	}
	return fmt.Sprintf("%d", r.Before)
}

// Body is the bead's notes: the evidence and the do-no-harm acceptance
// contract a refactor PR must meet (RFC #21419 mechanism M6).
func Body(repo string, r complexity.Regression, score float64, prev, cur complexity.Snapshot) string {
	var b strings.Builder
	if r.Kind == complexity.RegressionWarnings {
		fmt.Fprintf(&b, "%s findings in %s rose from %d to %d between the %s and %s snapshots. Fix the new findings at their cause.\n\n", r.Name, repo, r.Before, r.After, prev.Month, cur.Month)
	} else {
		fmt.Fprintf(&b, "`%s` in `%s` (%s) has cyclomatic complexity %d, over the threshold of %d; it was %s in the %s snapshot. Simplify it without changing behavior.\n\n", r.Name, r.File, repo, r.After, r.Threshold, before(r), prev.Month)
	}
	b.WriteString("Evidence:\n")
	fmt.Fprintf(&b, "- snapshots: complexity/%s.json (ref %s) and complexity/%s.json (ref %s)\n", prev.Month, refOr(prev.Ref), cur.Month, refOr(cur.Ref))
	fmt.Fprintf(&b, "- priority score (complexity x churn x regression): %.0f\n\n", score)
	b.WriteString("Acceptance (do no harm):\n")
	b.WriteString("- Tests are unchanged or increased; coverage and mutation score do not drop.\n")
	if r.Kind == complexity.RegressionWarnings {
		fmt.Fprintf(&b, "- The %s finding count falls and total warnings do not rise.\n", r.Name)
	} else {
		b.WriteString("- The target function's complexity falls and total warnings do not rise.\n")
	}
	b.WriteString("- No nolint comment, suppression config or exclusion list is added.\n")
	return b.String()
}

func refOr(ref string) string {
	if ref == "" {
		return "unknown"
	}
	return ref
}
