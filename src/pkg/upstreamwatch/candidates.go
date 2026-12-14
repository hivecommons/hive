package upstreamwatch

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/patchid"
)

// DefaultCandidateChecksPerRun caps the apply checks one candidates pass runs
// when max_issues_per_run is unset. Each check reads the PR's files and the
// upstream copy of every code file it touches.
const DefaultCandidateChecksPerRun = 20

// candidateRecheckAfter is how long a labelled candidate goes unchecked
// before a pass checks it against the upstream again.
const candidateRecheckAfter = 24 * time.Hour

// Hidden markers on the comments the candidates pass leaves on fork PRs.
const (
	candidateMarker        = "<!-- hive:upstream-candidate -->"
	candidateRemovedMarker = "<!-- hive:upstream-candidate-removed -->"
)

// CandidateStatus is the outcome of one fork PR's candidate check.
type CandidateStatus string

const (
	// CandidateOpen means the code-only diff applies cleanly upstream and
	// the PR carries the upstream-candidate label.
	CandidateOpen CandidateStatus = "candidate"
	// CandidateUpstream means the upstream already carries the change.
	CandidateUpstream CandidateStatus = "upstream"
	// CandidateSent means a pull request from the fork already offers the
	// change to the upstream.
	CandidateSent CandidateStatus = "sent"
	// CandidateNotApplicable means the code-only diff does not apply to the
	// upstream default branch.
	CandidateNotApplicable CandidateStatus = "does_not_apply"
	// CandidateNoCode means the PR changed only docs, tests or the fork's
	// own CI.
	CandidateNoCode CandidateStatus = "no_code"
)

// ForkPR is one merged pull request of the fork.
type ForkPR struct {
	Number   int
	Title    string
	URL      string
	Body     string
	Author   string
	Labels   []string
	MergedAt time.Time
}

// MergedListing is the fork's merged PRs in a window, oldest merge first.
type MergedListing struct {
	// PRs are every PR merged at or after the requested time and at or
	// before Through.
	PRs []ForkPR
	// Through is where the listing ends. A PR merged later is listed by a
	// later pass.
	Through time.Time
}

// UpstreamHead is the upstream default branch and the commit it points at.
type UpstreamHead struct {
	Branch string
	SHA    string
}

// UpstreamPR is a pull request in the upstream opened from the fork.
type UpstreamPR struct {
	Number int
	Title  string
	Body   string
	Merged bool
	// Files are its code changes, for matching by patch id.
	Files []ChangedFile
}

// CandidateSource is the read side of the candidates pass. It reads the fork
// and the upstream and never writes. The GitHub implementation is
// GitHubSource.
type CandidateSource interface {
	// ForkPoint is the fork's last commit in common with the upstream.
	ForkPoint(ctx context.Context) (time.Time, error)
	// MergedForkPRs lists the fork's PRs merged at or after since.
	MergedForkPRs(ctx context.Context, since time.Time) (MergedListing, error)
	// ForkPRFiles returns the files a fork PR changed.
	ForkPRFiles(ctx context.Context, number int) ([]ChangedFile, error)
	// UpstreamHead returns the upstream default branch and its head commit.
	UpstreamHead(ctx context.Context) (UpstreamHead, error)
	// UpstreamFile returns a file of the upstream at sha; found is false
	// when the path does not exist there.
	UpstreamFile(ctx context.Context, sha, path string) (content string, found bool, err error)
	// ForkOriginPRs returns recent open and merged upstream PRs opened from
	// the fork.
	ForkOriginPRs(ctx context.Context) ([]UpstreamPR, error)
}

// CandidateLabeler is the write side of the candidates pass. It writes to
// fork PRs only, never to the upstream.
type CandidateLabeler interface {
	AddLabel(ctx context.Context, number int, label string) error
	RemoveLabel(ctx context.Context, number int, label string) error
	Comment(ctx context.Context, number int, body string) error
}

// CandidateOptions configures one repo's candidates pass.
type CandidateOptions struct {
	// Repo is the upstream_watch.repos key the state is stored under.
	Repo string
	// Fork and Upstream are owner/repo.
	Fork     string
	Upstream string
	// Since is candidates_since; StartFrom is start_from. With both zero
	// the scan starts at the fork point.
	Since     time.Time
	StartFrom time.Time
	// MaxChecksPerRun caps new checks and rechecks per pass, each. Zero or
	// less means DefaultCandidateChecksPerRun.
	MaxChecksPerRun int
	// AppLogin, HiveID, AuthorLabels and IsHiveLogin decide whether a PR
	// is hive-authored (see authorkind).
	AppLogin     string
	HiveID       string
	AuthorLabels authorkind.Names
	IsHiveLogin  func(login string) bool
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

func (o CandidateOptions) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

func (o CandidateOptions) cap() int {
	if o.MaxChecksPerRun > 0 {
		return o.MaxChecksPerRun
	}
	return DefaultCandidateChecksPerRun
}

// CandidateResult reports what one candidates pass did, by fork PR number.
type CandidateResult struct {
	// Labeled are PRs newly labelled upstream-candidate.
	Labeled []int
	// Checked are PRs checked and left unlabelled.
	Checked []int
	// Unlabeled are candidates whose label this pass removed.
	Unlabeled []int
	// Rechecked counts labelled candidates checked again.
	Rechecked int
	// Capped is true when the per-pass cap stopped the scan; Remaining
	// counts the hive fix PRs left for later passes.
	Capped    bool
	Remaining int
	// Start is where this pass's scan started; Backfilling is true while
	// the scan is still behind the time the setting was turned on.
	Start       time.Time
	Backfilling bool
}

// Candidates is the candidates pass for one fork repo (hivecommons/hive#23142):
// it checks merged hive-authored fix PRs against the upstream default branch,
// labels the ones the upstream still lacks, and removes the label once the
// change reaches the upstream or stops applying.
type Candidates struct {
	opts   CandidateOptions
	source CandidateSource
	store  Store
	writer CandidateLabeler

	head    *UpstreamHead
	files   map[string]upstreamFile
	origins []UpstreamPR
	loaded  bool
}

// NewCandidates returns a candidates pass.
func NewCandidates(opts CandidateOptions, source CandidateSource, store Store, writer CandidateLabeler) *Candidates {
	return &Candidates{opts: opts, source: source, store: store, writer: writer}
}

// Run performs one pass: it scans the fork's PRs merged since the cursor,
// oldest first, checks each hive-authored fix PR not checked before, and then
// rechecks the labelled candidates due for it. The state is saved even when
// the pass stops early; the cursor never moves past a PR that was not
// handled.
func (c *Candidates) Run(ctx context.Context) (CandidateResult, error) {
	var res CandidateResult
	c.head, c.files, c.origins, c.loaded = nil, nil, nil, false
	state, err := c.store.Load()
	if err != nil {
		return res, fmt.Errorf("load upstream watch state: %w", err)
	}
	rs := state.Repo(c.opts.Repo)
	if c.opts.Upstream != "" {
		rs.Upstream = c.opts.Upstream
	}
	cs := rs.candidateState()
	now := c.opts.now()
	cs.LastRunAt = now
	if cs.EnabledAt.IsZero() {
		cs.EnabledAt = now
	}
	checked := map[int]bool{}
	runErr := c.scan(ctx, cs, &res, checked)
	if ctx.Err() == nil {
		if err := c.recheck(ctx, cs, &res, checked); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("recheck upstream candidates: %w", err))
		}
	}
	res.Backfilling = cs.Cursor.Before(cs.EnabledAt)
	if err := c.store.Save(state); err != nil {
		return res, errors.Join(runErr, fmt.Errorf("save upstream watch state: %w", err))
	}
	return res, runErr
}

// scan checks the PRs merged since the cursor.
func (c *Candidates) scan(ctx context.Context, cs *CandidateState, res *CandidateResult, checked map[int]bool) error {
	if since := c.opts.Since; !since.IsZero() && !since.Equal(cs.Since) {
		cs.Since, cs.Cursor = since, since
	}
	if cs.Since.IsZero() {
		start := c.opts.StartFrom
		if start.IsZero() {
			fp, err := c.source.ForkPoint(ctx)
			if err != nil {
				return fmt.Errorf("find fork point: %w", err)
			}
			if fp.IsZero() {
				return errors.New("find fork point: no commit date for the merge base")
			}
			start = fp
		}
		cs.Since, cs.Cursor = start, start
	}
	if cs.Cursor.IsZero() {
		cs.Cursor = cs.Since
	}
	res.Start = cs.Cursor
	listing, err := c.source.MergedForkPRs(ctx, cs.Cursor)
	if err != nil {
		return fmt.Errorf("list merged fork PRs: %w", err)
	}
	limit := c.opts.cap()
	done := 0
	for i, pr := range listing.PRs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if cs.Records[pr.Number] != nil || !c.wanted(pr) {
			cs.advance(pr.MergedAt)
			continue
		}
		if done >= limit {
			res.Capped = true
			for _, rest := range listing.PRs[i:] {
				if cs.Records[rest.Number] == nil && c.wanted(rest) {
					res.Remaining++
				}
			}
			return nil
		}
		done++
		rec, err := c.checkNew(ctx, pr, cs.EnabledAt)
		if err != nil {
			return fmt.Errorf("fork PR #%d: %w", pr.Number, err)
		}
		cs.put(rec)
		checked[pr.Number] = true
		if rec.Status == CandidateOpen {
			res.Labeled = append(res.Labeled, pr.Number)
		} else {
			res.Checked = append(res.Checked, pr.Number)
		}
		cs.advance(pr.MergedAt)
	}
	cs.advance(listing.Through)
	return nil
}

// wanted reports whether pr is a hive-authored fix.
func (c *Candidates) wanted(pr ForkPR) bool {
	return isFixTitle(pr.Title) && c.hiveAuthored(pr)
}

// hiveAuthored reports whether pr was written by this hive or a
// contributor's hive.
func (c *Candidates) hiveAuthored(pr ForkPR) bool {
	if c.opts.IsHiveLogin != nil && c.opts.IsHiveLogin(pr.Author) {
		return true
	}
	switch authorkind.FromLabels(pr.Labels, c.opts.AuthorLabels) {
	case authorkind.Hive, authorkind.Clanker:
		return true
	}
	switch authorkind.Detect(authorkind.Input{Author: pr.Author, AppLogin: c.opts.AppLogin, HiveID: c.opts.HiveID, Labels: pr.Labels, Body: pr.Body, PRURL: pr.URL}) {
	case authorkind.Hive, authorkind.Clanker:
		return true
	}
	return false
}

// checkNew checks a PR not checked before and labels it when it is a
// candidate. Nothing is recorded when a write fails, so the next pass tries
// again.
func (c *Candidates) checkNew(ctx context.Context, pr ForkPR, enabledAt time.Time) (*CandidateRecord, error) {
	v, err := c.check(ctx, pr.Number)
	if err != nil {
		return nil, err
	}
	rec := &CandidateRecord{
		PR:          pr.Number,
		Title:       pr.Title,
		URL:         pr.URL,
		Issue:       linkedIssue(pr.Body, c.opts.Fork),
		MergedAt:    pr.MergedAt,
		Backfill:    pr.MergedAt.Before(enabledAt),
		Status:      v.status,
		Reason:      v.reason,
		UpstreamSHA: v.head.SHA,
		Branch:      v.head.Branch,
		Files:       v.files,
		UpstreamPR:  v.upstreamPR,
		CheckedAt:   c.opts.now(),
	}
	if v.status != CandidateOpen {
		return rec, nil
	}
	if err := c.writer.AddLabel(ctx, pr.Number, config.UpstreamCandidateLabel); err != nil { // writeback:solicited the operator opted this fork into upstream_watch candidates; the hive's own merged fork PR
		return nil, fmt.Errorf("add %s label: %w", config.UpstreamCandidateLabel, err)
	}
	if err := c.writer.Comment(ctx, pr.Number, c.candidateComment(v)); err != nil { // writeback:solicited the operator opted this fork into upstream_watch candidates; the hive's own merged fork PR
		return nil, fmt.Errorf("comment: %w", err)
	}
	rec.Labeled = true
	return rec, nil
}

// recheck checks the labelled candidates due for it, least recently checked
// first, and removes the label from the ones the upstream no longer needs.
func (c *Candidates) recheck(ctx context.Context, cs *CandidateState, res *CandidateResult, checked map[int]bool) error {
	now := c.opts.now()
	var due []*CandidateRecord
	for _, rec := range cs.Records {
		if rec.Status == CandidateOpen && rec.Labeled && !checked[rec.PR] && !now.Before(rec.CheckedAt.Add(candidateRecheckAfter)) {
			due = append(due, rec)
		}
	}
	sort.Slice(due, func(i, j int) bool {
		if due[i].CheckedAt.Equal(due[j].CheckedAt) {
			return due[i].PR < due[j].PR
		}
		return due[i].CheckedAt.Before(due[j].CheckedAt)
	})
	if limit := c.opts.cap(); len(due) > limit {
		due = due[:limit]
	}
	for _, rec := range due {
		if err := ctx.Err(); err != nil {
			return err
		}
		v, err := c.check(ctx, rec.PR)
		if err != nil {
			return fmt.Errorf("fork PR #%d: %w", rec.PR, err)
		}
		res.Rechecked++
		if v.status != CandidateOpen {
			if err := c.writer.RemoveLabel(ctx, rec.PR, config.UpstreamCandidateLabel); err != nil { // writeback:solicited the operator opted this fork into upstream_watch candidates; the hive's own merged fork PR
				return fmt.Errorf("fork PR #%d: remove %s label: %w", rec.PR, config.UpstreamCandidateLabel, err)
			}
			if err := c.writer.Comment(ctx, rec.PR, c.removedComment(v)); err != nil { // writeback:solicited the operator opted this fork into upstream_watch candidates; the hive's own merged fork PR
				return fmt.Errorf("fork PR #%d: comment: %w", rec.PR, err)
			}
			rec.Labeled = false
			rec.UnlabeledAt = now
			res.Unlabeled = append(res.Unlabeled, rec.PR)
		}
		rec.Status, rec.Reason = v.status, v.reason
		rec.UpstreamSHA, rec.Branch = v.head.SHA, v.head.Branch
		rec.Files, rec.UpstreamPR = v.files, v.upstreamPR
		rec.CheckedAt = now
	}
	return nil
}

// verdict is one PR's check result.
type verdict struct {
	status     CandidateStatus
	reason     string
	head       UpstreamHead
	files      []string
	upstreamPR int
	merged     bool
}

// check runs the candidate check of one fork PR against the upstream head:
// its code-only diff is applied to the upstream in both directions.
func (c *Candidates) check(ctx context.Context, number int) (verdict, error) {
	var v verdict
	files, err := c.source.ForkPRFiles(ctx, number)
	if err != nil {
		return v, fmt.Errorf("list files: %w", err)
	}
	code := codeOnly(files)
	for _, f := range code {
		v.files = append(v.files, f.Path)
	}
	if len(code) == 0 {
		v.status, v.reason = CandidateNoCode, "no code changes: only docs, tests or the fork's own CI"
		return v, nil
	}
	if c.head == nil {
		head, err := c.source.UpstreamHead(ctx)
		if err != nil {
			return v, fmt.Errorf("read upstream head: %w", err)
		}
		c.head = &head
	}
	v.head = *c.head
	read := func(p string) (upstreamFile, error) {
		if f, ok := c.files[p]; ok {
			return f, nil
		}
		content, found, err := c.source.UpstreamFile(ctx, v.head.SHA, p)
		if err != nil {
			return upstreamFile{}, fmt.Errorf("read upstream %s: %w", p, err)
		}
		if c.files == nil {
			c.files = map[string]upstreamFile{}
		}
		f := upstreamFile{content: content, exists: found}
		c.files[p] = f
		return f, nil
	}
	forward, reverse := true, true
	var why string
	for _, f := range code {
		fv, err := checkFile(f, read)
		if errors.Is(err, errUncheckablePath) {
			fv, err = fileVerdict{why: err.Error()}, nil
		}
		if err != nil {
			return v, err
		}
		forward = forward && fv.forward
		reverse = reverse && fv.reverse
		if !fv.forward && why == "" {
			why = fv.why
		}
	}
	if !forward && !reverse {
		v.status, v.reason = CandidateNotApplicable, "does not apply upstream: "+why
		return v, nil
	}
	origin, ok, err := c.forkOrigin(ctx, number, code)
	if err != nil {
		return v, err
	}
	if ok {
		v.upstreamPR, v.merged = origin.Number, origin.Merged
	}
	switch {
	case reverse && ok && origin.Merged:
		v.status = CandidateUpstream
		v.reason = fmt.Sprintf("reached upstream through %s#%d, a pull request from the fork", c.opts.Upstream, origin.Number)
	case reverse:
		v.status, v.reason = CandidateUpstream, "upstream already carries the change"
	case ok:
		v.status, v.reason = CandidateSent, fmt.Sprintf("sent upstream as %s#%d", c.opts.Upstream, origin.Number)
		if !origin.Merged {
			v.reason += " (open)"
		}
	default:
		v.status, v.reason = CandidateOpen, "applies cleanly upstream"
	}
	return v, nil
}

// forkOrigin returns the upstream PR from the fork that carries fork PR
// number: the same code-only patch id, or a body or title naming the fork PR.
// The upstream PRs are read once per pass.
func (c *Candidates) forkOrigin(ctx context.Context, number int, code []ChangedFile) (UpstreamPR, bool, error) {
	if !c.loaded {
		origins, err := c.source.ForkOriginPRs(ctx)
		if err != nil {
			return UpstreamPR{}, false, fmt.Errorf("list upstream PRs from the fork: %w", err)
		}
		c.origins, c.loaded = origins, true
	}
	id, idOK := patchid.FromFiles(commitFiles(code))
	ref := fmt.Sprintf("%s#%d", c.opts.Fork, number)
	url := fmt.Sprintf("github.com/%s/pull/%d", c.opts.Fork, number)
	for _, up := range c.origins {
		if upCode := codeOnly(up.Files); idOK && len(upCode) > 0 {
			if upID, ok := patchid.FromFiles(commitFiles(upCode)); ok && upID == id {
				return up, true, nil
			}
		}
		text := strings.ToLower(up.Title + "\n" + up.Body)
		if c.opts.Fork != "" && (mentionsRef(text, strings.ToLower(ref)) || mentionsRef(text, strings.ToLower(url))) {
			return up, true, nil
		}
	}
	return UpstreamPR{}, false, nil
}

// mentionsRef reports whether text names ref ("owner/repo#12" or
// "github.com/owner/repo/pull/12") as a whole: not a longer number that starts
// with it ("#123") nor a longer owner that ends with it ("xowner/repo#12").
func mentionsRef(text, ref string) bool {
	for i := 0; ; {
		j := strings.Index(text[i:], ref)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(ref)
		if (start == 0 || !isRefByte(text[start-1])) && (end == len(text) || text[end] < '0' || text[end] > '9') {
			return true
		}
		i = start + 1
	}
}

// isRefByte reports whether b can continue an owner name to the left.
func isRefByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '-' || b == '_' || b == '.'
}

func commitFiles(files []ChangedFile) []*gh.CommitFile {
	out := make([]*gh.CommitFile, 0, len(files))
	for _, f := range files {
		cf := &gh.CommitFile{Filename: gh.Ptr(f.Path), Status: gh.Ptr(f.Status), Patch: gh.Ptr(f.Patch), Changes: gh.Ptr(f.Changes), SHA: gh.Ptr(f.SHA)}
		if f.PreviousPath != "" {
			cf.PreviousFilename = gh.Ptr(f.PreviousPath)
		}
		out = append(out, cf)
	}
	return out
}

// candidateComment is the note left with the label. Upstream references sit
// in code spans so the fork comment does not cross-reference the upstream.
func (c *Candidates) candidateComment(v verdict) string {
	var b strings.Builder
	b.WriteString(candidateMarker + "\n")
	fmt.Fprintf(&b, "**Upstream candidate.** The code-only diff of this fix still applies cleanly to `%s` (`%s` at `%s`), so the upstream does not carry it yet.\n\n",
		c.opts.Upstream, v.head.Branch, shortSHA(v.head.SHA))
	b.WriteString("Files checked:\n")
	for _, f := range v.files {
		fmt.Fprintf(&b, "- `%s`\n", f)
	}
	b.WriteString("\nDocs, tests and this fork's own CI files were left out of the check. Nothing was sent upstream: a person decides whether and how to offer it. The label comes off once the change reaches the upstream or stops applying.\n")
	return b.String()
}

// removedComment is the note left when the label comes off.
func (c *Candidates) removedComment(v verdict) string {
	var why string
	switch {
	case v.status == CandidateUpstream && v.upstreamPR != 0 && v.merged:
		why = fmt.Sprintf("the change reached the upstream through `%s#%d`, a pull request from this fork", c.opts.Upstream, v.upstreamPR)
	case v.status == CandidateUpstream:
		why = "the upstream already carries the change: it was fixed there another way"
	case v.status == CandidateSent:
		why = fmt.Sprintf("the change was sent upstream as `%s#%d`", c.opts.Upstream, v.upstreamPR)
	case v.status == CandidateNoCode:
		why = "the PR no longer has code changes to check"
	default:
		why = "the code-only diff no longer applies to the upstream (" + strings.TrimPrefix(v.reason, "does not apply upstream: ") + ")"
	}
	return fmt.Sprintf("%s\n**No longer an upstream candidate:** %s. Checked against `%s` (`%s` at `%s`).\n",
		candidateRemovedMarker, why, c.opts.Upstream, v.head.Branch, shortSHA(v.head.SHA))
}

// CandidateRecord is what the candidates pass remembers about one fork PR.
type CandidateRecord struct {
	PR    int    `json:"pr"`
	Title string `json:"title,omitempty"`
	URL   string `json:"url,omitempty"`
	// Issue is the fork issue the PR closes, zero when it names none.
	Issue    int       `json:"issue,omitempty"`
	MergedAt time.Time `json:"merged_at"`
	// Backfill is true for a PR merged before the setting was turned on.
	Backfill bool            `json:"backfill,omitempty"`
	Status   CandidateStatus `json:"status"`
	// Reason is the check result in words.
	Reason string `json:"reason,omitempty"`
	// UpstreamSHA and Branch are the upstream commit last checked.
	UpstreamSHA string `json:"upstream_sha,omitempty"`
	Branch      string `json:"branch,omitempty"`
	// Files are the code-only files checked.
	Files []string `json:"files,omitempty"`
	// UpstreamPR is the upstream PR from the fork that carries the change.
	UpstreamPR int       `json:"upstream_pr,omitempty"`
	CheckedAt  time.Time `json:"checked_at"`
	// Labeled is true while the PR carries the label this pass added.
	Labeled     bool      `json:"labeled,omitempty"`
	UnlabeledAt time.Time `json:"unlabeled_at,omitempty"`
}

// CandidateState is the durable candidates-pass state of one repo.
type CandidateState struct {
	// Since is where the scan started; Cursor is the merge time every
	// hive fix PR up to which has been checked.
	Since  time.Time `json:"since"`
	Cursor time.Time `json:"cursor"`
	// EnabledAt is the first pass with the setting on: a PR merged before
	// it was found by the backfill.
	EnabledAt time.Time `json:"enabled_at"`
	LastRunAt time.Time `json:"last_run_at"`
	// Records is keyed by fork PR number.
	Records map[int]*CandidateRecord `json:"records,omitempty"`
}

func (r *RepoState) candidateState() *CandidateState {
	if r.Candidates == nil {
		r.Candidates = &CandidateState{}
	}
	if r.Candidates.Records == nil {
		r.Candidates.Records = map[int]*CandidateRecord{}
	}
	return r.Candidates
}

func (s *CandidateState) put(rec *CandidateRecord) {
	s.Records[rec.PR] = rec
}

func (s *CandidateState) advance(at time.Time) {
	if at.After(s.Cursor) {
		s.Cursor = at
	}
}

// CandidateSummary is the list view of one repo's candidates.
type CandidateSummary struct {
	Since       time.Time `json:"since"`
	Cursor      time.Time `json:"cursor"`
	EnabledAt   time.Time `json:"enabled_at"`
	LastRunAt   time.Time `json:"last_run_at"`
	Backfilling bool      `json:"backfilling"`
	// Open are the labelled candidates, newest merge first.
	Open []CandidateRecord `json:"open,omitempty"`
	// Recent are the latest checks of every outcome, newest first, capped
	// by the requested limit.
	Recent []CandidateRecord `json:"recent,omitempty"`
	// Counts is the number of checked PRs per status.
	Counts map[CandidateStatus]int `json:"counts,omitempty"`
}

// CandidateSummary returns the candidates list view for one repo; ok is false
// when the pass has never run for it. limit caps Recent; zero or less means
// defaultRecentLimit.
func (s State) CandidateSummary(key string, limit int) (CandidateSummary, bool) {
	r := s[key]
	if r == nil || r.Candidates == nil {
		return CandidateSummary{}, false
	}
	if limit <= 0 {
		limit = defaultRecentLimit
	}
	cs := r.Candidates
	sum := CandidateSummary{
		Since: cs.Since, Cursor: cs.Cursor, EnabledAt: cs.EnabledAt, LastRunAt: cs.LastRunAt,
		Backfilling: cs.Cursor.Before(cs.EnabledAt),
		Counts:      map[CandidateStatus]int{},
	}
	all := make([]CandidateRecord, 0, len(cs.Records))
	for _, rec := range cs.Records {
		if rec == nil {
			continue
		}
		sum.Counts[rec.Status]++
		all = append(all, *rec)
		if rec.Status == CandidateOpen && rec.Labeled {
			sum.Open = append(sum.Open, *rec)
		}
	}
	sort.Slice(sum.Open, func(i, j int) bool {
		if sum.Open[i].MergedAt.Equal(sum.Open[j].MergedAt) {
			return sum.Open[i].PR > sum.Open[j].PR
		}
		return sum.Open[i].MergedAt.After(sum.Open[j].MergedAt)
	})
	sort.Slice(all, func(i, j int) bool {
		if all[i].CheckedAt.Equal(all[j].CheckedAt) {
			return all[i].PR > all[j].PR
		}
		return all[i].CheckedAt.After(all[j].CheckedAt)
	})
	if len(all) > limit {
		all = all[:limit]
	}
	sum.Recent = all
	return sum, true
}
