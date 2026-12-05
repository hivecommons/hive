package github

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/evidence"
	"github.com/hivecommons/hive/pkg/evidence/complexity"
)

// Per-PR complexity delta (hivecommons/hive#21516, RFC #21419 mechanism M1).
// The monthly snapshot measures a repo's default branch; this measures the
// same go/ast cyclomatic complexity (and, when evidence.complexity
// static_analysis is on, the same go vet / staticcheck findings) on a PR's
// merge base and head, restricted to the Go files the PR touches. The delta
// lands in the head's review evidence bundle and in the reviewer and author
// kicks. Advisory only: nothing reads it back into a merge decision.

const (
	// reviewComplexityMaxFiles bounds how many touched Go files are fetched
	// and measured per head.
	reviewComplexityMaxFiles = 50
	// reviewComplexityCompareLimit is the file count at which GitHub's
	// compare response stops listing files.
	reviewComplexityCompareLimit = 300
	// reviewComplexityTimeout caps one head's measurement, analyzers
	// included.
	reviewComplexityTimeout = 20 * time.Minute
	// reviewComplexityCacheMax bounds the in-process cache; it is cleared
	// when full; the bundle on disk still answers for a measured head.
	reviewComplexityCacheMax = 1024
)

var reviewComplexityState = struct {
	sync.Mutex
	done    map[string]*evidence.ComplexityDelta
	running map[string]bool
}{done: map[string]*evidence.ComplexityDelta{}, running: map[string]bool{}}

// reviewComplexitySlot admits one measurement at a time: a cycle with many
// review kicks must not fetch many trees, or run many analyzer builds, at
// once.
var reviewComplexitySlot = make(chan struct{}, 1)

// reviewComplexityMeasure and reviewComplexityGo are vars so tests can stub
// the forge measurement and run it synchronously.
var (
	reviewComplexityMeasure = (*Client).measureReviewComplexity
	reviewComplexityGo      = func(f func()) { go f() }
)

// ReviewComplexityDelta returns the advisory complexity delta for
// repo#number@head that the reviewer and author kicks show: from this
// process's cache, else from the head's evidence bundle. When neither has it
// the measurement starts in the background and nil is returned, so a kick
// never waits on the forge; a later kick for the same head carries it. Nil
// when evidence or the complexity snapshot is off.
func (c *Client) ReviewComplexityDelta(repo string, number int, head string) *complexity.Delta {
	head = strings.TrimSpace(head)
	if c == nil || number <= 0 || head == "" {
		return nil
	}
	repo = c.qualifiedRepo(repo)
	settings, ok := c.reviewEvidenceSettings(repo)
	if !ok || !settings.Complexity {
		return nil
	}
	key := evidence.BundleID(repo, number, head)
	st := &reviewComplexityState
	st.Lock()
	if d, ok := st.done[key]; ok {
		st.Unlock()
		return complexityDeltaFromEvidence(d)
	}
	if st.running[key] {
		st.Unlock()
		return nil
	}
	st.running[key] = true
	st.Unlock()

	if b, err := LoadReviewEvidence(ReviewEvidencePath("", repo, number, head)); err == nil && b.ComplexityDelta != nil {
		finishReviewComplexity(key, b.ComplexityDelta)
		return complexityDeltaFromEvidence(b.ComplexityDelta)
	}
	reviewComplexityGo(func() {
		reviewComplexitySlot <- struct{}{}
		defer func() { <-reviewComplexitySlot }()
		d, pr := reviewComplexityMeasure(c, repo, number, head, settings.StaticAnalysis)
		// A failed measurement is cached as nil so it is not retried every
		// cycle; the kick simply goes without the section.
		finishReviewComplexity(key, d)
		if d != nil {
			c.recordReviewComplexity(repo, number, head, d, pr, settings)
		}
	})
	return nil
}

func finishReviewComplexity(key string, d *evidence.ComplexityDelta) {
	st := &reviewComplexityState
	st.Lock()
	defer st.Unlock()
	delete(st.running, key)
	if len(st.done) >= reviewComplexityCacheMax {
		st.done = map[string]*evidence.ComplexityDelta{}
	}
	st.done[key] = d
}

// recordReviewComplexity adds d to the head's evidence bundle, starting the
// bundle from pr when none exists yet, like StartReviewEvidence.
func (c *Client) recordReviewComplexity(repo string, number int, head string, d *evidence.ComplexityDelta, pr *gh.PullRequest, settings ReviewEvidenceSettings) {
	key, err := evidence.LoadSigningKey(settings.SigningKeyFile)
	if err != nil {
		c.logger.Warn("review evidence: signing key unusable, writing complexity delta unsigned",
			slog.String("error", err.Error()))
		key = nil
	}
	c.upsertReviewEvidence(repo, number, head, reviewEvidenceUpdate{complexity: d}, settings.Policy, key,
		func() *gh.PullRequest { return pr }, time.Now().UTC())
}

// measureReviewComplexity measures the touched Go files at the PR's merge
// base and at head. Without static analysis only those files are fetched;
// with it both trees are downloaded so the analyzers can build them. It
// returns nil on any forge failure.
func (c *Client) measureReviewComplexity(repo string, number int, head string, staticAnalysis bool) (*evidence.ComplexityDelta, *gh.PullRequest) {
	if c.client == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(WithRESTCaller(context.Background(), "hive:review_complexity"), reviewComplexityTimeout)
	defer cancel()
	owner, name := c.splitRepo(repo)
	warn := func(step string, err error) {
		c.logger.Warn("review complexity delta skipped", slog.String("repo", repo), slog.Int("number", number),
			slog.String("head", head), slog.String("step", step), slog.String("error", err.Error()))
	}
	pr, _, err := c.client.PullRequests.Get(ctx, owner, name, number)
	if err != nil {
		warn("pull request", err)
		return nil, nil
	}
	cmp, _, err := c.client.Repositories.CompareCommits(ctx, owner, name, pr.GetBase().GetSHA(), head, &gh.ListOptions{PerPage: 1})
	if err != nil {
		warn("compare", err)
		return nil, pr
	}
	base := cmp.GetMergeBaseCommit().GetSHA()
	if base == "" {
		base = pr.GetBase().GetSHA()
	}
	touched, renamedFrom := reviewComplexityPaths(cmp.Files)
	truncated := len(cmp.Files) >= reviewComplexityCompareLimit || len(touched) > reviewComplexityMaxFiles
	if len(touched) > reviewComplexityMaxFiles {
		touched = touched[:reviewComplexityMaxFiles]
	}
	if len(touched) == 0 {
		return nil, pr
	}

	var d complexity.Delta
	if staticAnalysis {
		baseCo, err := c.fetchTreeAt(ctx, owner, name, base)
		if err != nil {
			warn("base tree", err)
			return nil, pr
		}
		defer baseCo.Cleanup()
		headCo, err := c.fetchTreeAt(ctx, owner, name, head)
		if err != nil {
			warn("head tree", err)
			return nil, pr
		}
		defer headCo.Cleanup()
		// The head is unmerged, possibly from a fork: the analyzers get
		// a scrubbed environment and an empty HOME.
		home, err := os.MkdirTemp("", "hive-review-complexity-home-")
		if err != nil {
			warn("temp home", err)
			return nil, pr
		}
		defer os.RemoveAll(home)
		d = complexity.ComputeRenamedDelta(ctx, baseCo.Dir, headCo.Dir, touched, renamedFrom, 0, complexity.UntrustedAnalyzers(home))
	} else {
		dir, err := os.MkdirTemp("", "hive-review-complexity-")
		if err != nil {
			warn("temp dir", err)
			return nil, pr
		}
		defer os.RemoveAll(dir)
		baseDir, headDir := filepath.Join(dir, "base"), filepath.Join(dir, "head")
		for _, p := range touched {
			// A file missing on one side (added or removed by the PR)
			// simply measures as empty there.
			basePath := p
			if old := renamedFrom[p]; old != "" {
				basePath = old
			}
			if err := c.writeRefFile(ctx, owner, name, basePath, base, baseDir); err != nil {
				warn("base file", err)
				return nil, pr
			}
			if err := c.writeRefFile(ctx, owner, name, p, head, headDir); err != nil {
				warn("head file", err)
				return nil, pr
			}
		}
		d = complexity.ComputeRenamedDelta(ctx, baseDir, headDir, touched, renamedFrom, 0, nil)
	}
	d.Truncated = truncated
	return complexityDeltaToEvidence(d), pr
}

// reviewComplexityPaths returns the touched Go files of a compare's files
// and, for renames, each head path's base path. A file renamed away from a
// measured path (to a test file, say) counts as removed from it.
func reviewComplexityPaths(files []*gh.CommitFile) ([]string, map[string]string) {
	paths := make([]string, 0, len(files))
	renamedFrom := map[string]string{}
	for _, f := range files {
		name, old := f.GetFilename(), f.GetPreviousFilename()
		if len(complexity.TouchedGoFiles([]string{old})) == 0 {
			paths = append(paths, name)
		} else if len(complexity.TouchedGoFiles([]string{name})) == 0 {
			paths = append(paths, old)
		} else {
			paths = append(paths, name)
			renamedFrom[name] = old
		}
	}
	return complexity.TouchedGoFiles(paths), renamedFrom
}

// writeRefFile writes owner/name:p at ref under dir. A 404 leaves the file
// absent; any other failure is returned.
func (c *Client) writeRefFile(ctx context.Context, owner, name, p, ref, dir string) error {
	content, err := c.GetFileContentRef(ctx, owner, name, p, ref)
	if err != nil {
		var apiErr *gh.ErrorResponse
		if errors.As(err, &apiErr) && apiErr.Response != nil && apiErr.Response.StatusCode == http.StatusNotFound {
			return nil
		}
		return err
	}
	dst := filepath.Join(dir, filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return os.WriteFile(dst, []byte(content), 0o600)
}

// complexity.Delta and evidence.ComplexityDelta share one JSON shape (both
// packages are stdlib-only, so neither imports the other); convert through
// it.
func complexityDeltaToEvidence(d complexity.Delta) *evidence.ComplexityDelta {
	var out evidence.ComplexityDelta
	if raw, err := json.Marshal(d); err != nil || json.Unmarshal(raw, &out) != nil {
		return nil
	}
	return &out
}

func complexityDeltaFromEvidence(d *evidence.ComplexityDelta) *complexity.Delta {
	if d == nil {
		return nil
	}
	var out complexity.Delta
	if raw, err := json.Marshal(d); err != nil || json.Unmarshal(raw, &out) != nil {
		return nil
	}
	return &out
}
