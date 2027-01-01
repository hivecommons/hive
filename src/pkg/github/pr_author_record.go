package github

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// Which agent, backend and model wrote a pull request, read from the hive's
// own audit log (hivecommons/hive#28260). The model statistics and the
// evidence bundles used to read the `-- hive:` footer in the PR body, which
// anyone who can edit the PR can change or drop. The audit log is written by
// the path that knows the answer and cannot be edited from GitHub, so it is
// the source of truth and the footer is only the visible copy, used when the
// log holds nothing for the PR.
//
// Entries read, strongest first:
//
//   - agent_pr_created: the hive opened the PR for one of its own agents.
//   - pr_author_recorded source=declared: the PR's own GitHub author, or an
//     owner, said which model wrote it (POST /api/evidence/pr-author/…).
//   - pr_author_recorded source=relay: a relay's completion whose PR the hub
//     verified, with whether the PR was opened during that run.
//   - pr_attribution_reconciled: the same completion as older hubs logged it.
//   - relay_task_completed: a completion with a verified pr_url.
//
// A contributor cannot write any of these. The relay entries exist only after
// the hub checked on GitHub that the PR is in the task's repo and was opened
// by the contributor's login (or by the hive's App for that task). The
// backend and model in them are what the relay reported about itself, so a
// contributor can misname their own model but not claim someone else's PR.
//
// The login check cannot tell two sessions of one person apart: a relay that
// finds a PR its owner opened by hand reports that PR as its own. So a run
// counts as the author only of a PR opened after the run started.

const (
	// AuditActionPRAuthorRecorded is the audit action that names who wrote a
	// PR the hive did not open itself. Unlike pr_attribution_reconciled it
	// does not depend on the PR body being edited.
	AuditActionPRAuthorRecorded = "pr_author_recorded"
	// AuditActionPRFixPushed is recorded once per PR when a relay's fix task
	// pushed to it, naming the fixer's backend and model.
	AuditActionPRFixPushed = "pr_fix_pushed"

	// PRAuthorSourceRelay and PRAuthorSourceDeclared are the source= values
	// of a pr_author_recorded entry.
	PRAuthorSourceRelay    = "relay"
	PRAuthorSourceDeclared = "declared"

	// prAuthorOpenSkew is how far before a run's start a PR may have been
	// opened and still be that run's work. It absorbs clock skew between the
	// hub and GitHub.
	prAuthorOpenSkew = 2 * time.Minute
	// prAuthorRunMatch is how far apart a reconcile entry and the completion
	// it belongs to may be logged.
	prAuthorRunMatch = 10 * time.Minute

	auditActionRelayTaskCompleted = "relay_task_completed"

	auditPairSource       = "source"
	auditPairOpenedByRun  = "opened_by_run"
	auditPairReused       = "reused"
	auditPairPRURL        = "pr_url"
	auditPairDuration     = "duration_s"
	prAuthorMaxLineBytes  = 4 << 20
	prAuthorUnknownModel  = "unknown"
	prAuthorDefaultWorker = "contributor"
)

var prAuthorActions = []string{
	AuditActionAgentPRCreated, AuditActionPRAuthorRecorded, AuditActionPRAttributionReconciled,
	auditActionRelayTaskCompleted, AuditActionPRFixPushed,
}

// prAuthorEvent is one audit entry about who wrote, or fixed, one PR.
type prAuthorEvent struct {
	action   string
	at       time.Time
	repo     string
	number   int
	meta     InvocationMeta
	source   string
	refuted  bool      // the entry itself says the run did not open the PR
	runStart time.Time // relay_task_completed: when the run began
}

// PRAuthor is what the audit log says about a PR's author.
type PRAuthor struct {
	// Known means an entry names the author; Meta is its launch metadata.
	Known bool
	Meta  InvocationMeta
	// Action is the audit action that decided.
	Action string
	// Source is the source= pair on pr_author_recorded; empty for older
	// relay completion records and hive-created PR records.
	Source string
	// Refuted holds runs that reported the PR although it was opened before
	// they started. The hive then knows only that they did not write it.
	Refuted []InvocationMeta
}

// RelayPushed reports whether the trusted audit record identifies this PR as
// a relay completion rather than a native hive agent PR or a declaration.
func (p PRAuthor) RelayPushed() bool {
	if !p.Known {
		return false
	}
	switch p.Action {
	case AuditActionPRAuthorRecorded:
		return p.Source == PRAuthorSourceRelay
	case AuditActionPRAttributionReconciled, auditActionRelayTaskCompleted:
		return true
	}
	return false
}

// prAuthorLog is an incremental index over the audit log and its rotated
// files: an append-only file is read on from where the last read stopped.
type prAuthorLog struct {
	mu    sync.Mutex
	path  string
	files map[string]*prAuthorLogFile
	byPR  map[string][]prAuthorEvent
	users map[string]bool
}

type prAuthorLogFile struct {
	info   os.FileInfo
	offset int64
	events []prAuthorEvent
	users  []string
}

var prAuthorLogs sync.Map

// prAuthorLogAt returns the shared, refreshed index over the audit log at path.
func prAuthorLogAt(path string) *prAuthorLog {
	v, _ := prAuthorLogs.LoadOrStore(path, &prAuthorLog{path: path, files: map[string]*prAuthorLogFile{}})
	l := v.(*prAuthorLog)
	l.refresh()
	return l
}

func (l *prAuthorLog) refresh() {
	l.mu.Lock()
	defer l.mu.Unlock()
	files := map[string]*prAuthorLogFile{}
	changed := false
	for _, name := range verdictAuditLogFiles(l.path) {
		info, err := os.Stat(name)
		if err != nil || info.IsDir() {
			continue
		}
		old := l.files[name]
		if old != nil && os.SameFile(old.info, info) && old.info.Size() == info.Size() && old.info.ModTime().Equal(info.ModTime()) {
			files[name] = old
			continue
		}
		next := &prAuthorLogFile{info: info}
		if old != nil && !strings.HasSuffix(name, ".gz") && os.SameFile(old.info, info) && info.Size() >= old.offset {
			next.offset, next.events, next.users = old.offset, slices.Clone(old.events), slices.Clone(old.users)
		}
		if err := next.read(name); err != nil {
			// Keep what an earlier read held; the next refresh tries again.
			if old != nil {
				files[name] = old
			}
			continue
		}
		files[name] = next
		changed = true
	}
	if !changed && len(files) == len(l.files) && l.byPR != nil {
		return
	}
	l.files = files
	l.byPR, l.users = map[string][]prAuthorEvent{}, map[string]bool{}
	for _, f := range files {
		for _, e := range f.events {
			key := prAuthorKey(e.repo, e.number)
			l.byPR[key] = append(l.byPR[key], e)
		}
		for _, u := range f.users {
			l.users[u] = true
		}
	}
	for _, events := range l.byPR {
		sort.SliceStable(events, func(i, j int) bool { return events[i].at.Before(events[j].at) })
	}
}

// read parses whole lines from f.offset on.
func (f *prAuthorLogFile) read(name string) error {
	file, err := os.Open(filepath.Clean(name))
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	var src io.Reader = file
	if strings.HasSuffix(name, ".gz") {
		zr, err := gzip.NewReader(file)
		if err != nil {
			return err
		}
		defer func() { _ = zr.Close() }()
		src = zr
	} else if _, err := file.Seek(f.offset, io.SeekStart); err != nil {
		return err
	}
	r := bufio.NewReader(src)
	for {
		line, err := r.ReadBytes('\n')
		if err == io.EOF {
			return nil // a line still being written is read next time
		}
		if err != nil {
			return err
		}
		f.offset += int64(len(line))
		if len(line) > prAuthorMaxLineBytes {
			continue
		}
		if e, user, ok := parsePRAuthorLine(line); ok {
			if user != "" && !slices.Contains(f.users, user) {
				f.users = append(f.users, user)
			}
			if e.number > 0 {
				f.events = append(f.events, e)
			}
		}
	}
}

type prAuthorAuditLine struct {
	Timestamp string `json:"ts"`
	User      string `json:"user"`
	Action    string `json:"action"`
	Detail    string `json:"detail"`
	Agent     string `json:"agent"`
	Repo      string `json:"repo"`
	Target    int    `json:"target"`
}

// parsePRAuthorLine reads one audit line. user is the relay's login on a
// completion, whether or not the completion had a PR.
func parsePRAuthorLine(line []byte) (e prAuthorEvent, user string, ok bool) {
	if !slices.ContainsFunc(prAuthorActions, func(a string) bool { return bytes.Contains(line, []byte(a)) }) {
		return e, "", false
	}
	var raw prAuthorAuditLine
	if json.Unmarshal(line, &raw) != nil || !slices.Contains(prAuthorActions, raw.Action) {
		return e, "", false
	}
	at, err := time.Parse(time.RFC3339, raw.Timestamp)
	if err != nil {
		return e, "", false
	}
	pairs, keys := auditDetailPairs(raw.Detail)
	e = prAuthorEvent{action: raw.Action, at: at, repo: strings.TrimSpace(raw.Repo), number: raw.Target, source: pairs[auditPairSource]}
	if raw.Action == auditActionRelayTaskCompleted {
		user = strings.ToLower(strings.TrimSpace(raw.User))
		// The model leads this detail and is the relay's own text, while the
		// hub's fields follow it in sorted order. A repeated or misplaced
		// key means the model text imitates a field.
		if len(keys) == 0 || !relayCompletionKeysIntact(keys) {
			return prAuthorEvent{}, user, true
		}
		ref, err := ParsePRURL(pairs[auditPairPRURL])
		if err != nil {
			return prAuthorEvent{}, user, true
		}
		e.repo, e.number = ref.FullName(), ref.Number
		if secs, err := strconv.Atoi(pairs[auditPairDuration]); err == nil && secs > 0 {
			e.runStart = at.Add(-time.Duration(secs) * time.Second)
		}
	} else if e.repo == "" || e.number == 0 {
		// Entries written before the typed fields existed.
		e.repo = pairs[auditPairRepo]
		e.number, _ = strconv.Atoi(pairs[auditPairNumber])
	}
	if raw.Action == AuditActionAgentPRCreated && pairs[auditPairReused] == "true" {
		return e, user, false // the agent found this PR, it did not open it
	}
	e.refuted = raw.Action == AuditActionPRAuthorRecorded && pairs[auditPairOpenedByRun] == "false"
	e.meta = auditDetailMeta(raw.Detail)
	if e.meta.Agent == "" && raw.Action != auditActionRelayTaskCompleted {
		e.meta.Agent = strings.TrimSpace(raw.Agent)
	}
	return e, user, true
}

// auditDetailPairs splits a "k=v, k=v" detail. The first value of a repeated
// key wins: the hub writes its own fields before any reported text.
func auditDetailPairs(detail string) (map[string]string, []string) {
	pairs, keys := map[string]string{}, []string{}
	for _, part := range strings.Split(detail, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		keys = append(keys, k)
		if _, seen := pairs[k]; !seen {
			pairs[k] = strings.TrimSpace(v)
		}
	}
	return pairs, keys
}

func relayCompletionKeysIntact(keys []string) bool {
	if keys[0] == "model" {
		keys = keys[1:]
	}
	for i := 1; i < len(keys); i++ {
		if keys[i] <= keys[i-1] {
			return false
		}
	}
	return !slices.Contains(keys, "model")
}

// auditDetailMeta reads a detail's launch metadata exactly as the footer
// rendered from the same metadata reads, so both spell a model alike.
func auditDetailMeta(detail string) InvocationMeta {
	meta, _ := ParseAttributionTrailer(AttributionTrailerPrefix + " " + strings.ReplaceAll(detail, ",", " "))
	return meta
}

func prAuthorKey(repo string, number int) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number)
}

func (l *prAuthorLog) eventsFor(repo string, number int) []prAuthorEvent {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	events := l.byPR[prAuthorKey(repo, number)]
	if len(events) == 0 {
		if bare := verdictBareRepo(repo); bare != repo {
			events = l.byPR[prAuthorKey(bare, number)]
		}
	}
	return slices.Clone(events)
}

// relayUser reports whether login completed a relay task in the log.
func (l *prAuthorLog) relayUser(login string) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.users[strings.ToLower(strings.TrimSpace(login))]
}

// author resolves who wrote repo#number, opened at openedAt (zero when not
// known, which skips the opened-after-the-run-started check).
func (l *prAuthorLog) author(repo string, number int, openedAt time.Time) PRAuthor {
	events := l.eventsFor(repo, number)
	var out PRAuthor
	known := func(e prAuthorEvent) PRAuthor {
		return PRAuthor{Known: true, Meta: e.meta, Action: e.action, Source: e.source}
	}
	for _, e := range events {
		if e.action == AuditActionAgentPRCreated {
			return known(e)
		}
	}
	// A later declaration corrects an earlier one.
	for _, e := range slices.Backward(events) {
		if e.action == AuditActionPRAuthorRecorded && e.source == PRAuthorSourceDeclared {
			return known(e)
		}
	}
	// Among runs the first one that can have opened the PR did: a later run
	// reporting the same PR worked on it afterwards.
	for _, action := range []string{AuditActionPRAuthorRecorded, AuditActionPRAttributionReconciled, auditActionRelayTaskCompleted} {
		for _, e := range events {
			if e.action != action {
				continue
			}
			start := e.runStart
			if action == AuditActionPRAttributionReconciled {
				start = completionStart(events, e.at)
			}
			if e.refuted || openedBefore(openedAt, start) {
				out.Refuted = append(out.Refuted, e.meta)
				continue
			}
			return known(e)
		}
	}
	return out
}

// completionStart is when the run whose completion was logged around at began.
func completionStart(events []prAuthorEvent, at time.Time) time.Time {
	for _, e := range events {
		if e.action == auditActionRelayTaskCompleted && e.at.Sub(at).Abs() <= prAuthorRunMatch {
			return e.runStart
		}
	}
	return time.Time{}
}

func openedBefore(openedAt, start time.Time) bool {
	return !openedAt.IsZero() && !start.IsZero() && openedAt.Before(start.Add(-prAuthorOpenSkew))
}

// PROpenedByRun reports whether a PR opened at openedAt can be the work of a
// run that started at start. Unknown times do not rule it out.
func PROpenedByRun(openedAt, start time.Time) bool { return !openedBefore(openedAt, start) }

// fixers returns the metadata of every recorded fix push to repo#number.
func (l *prAuthorLog) fixers(repo string, number int) []InvocationMeta {
	var out []InvocationMeta
	for _, e := range l.eventsFor(repo, number) {
		if e.action == AuditActionPRFixPushed {
			out = append(out, e.meta)
		}
	}
	return out
}

// PRAuthorLookup answers from the audit log at path; the zero path is the
// hive's own log. It is the read side for tools outside this package.
type PRAuthorLookup struct{ log *prAuthorLog }

// OpenPRAuthorLookup indexes the audit log at path and its rotated files.
func OpenPRAuthorLookup(path string) PRAuthorLookup {
	if strings.TrimSpace(path) == "" {
		path = reviewVerdictAuditPath
	}
	return PRAuthorLookup{log: prAuthorLogAt(path)}
}

// Author resolves who wrote repo#number.
func (p PRAuthorLookup) Author(repo string, number int, openedAt time.Time) PRAuthor {
	return p.log.author(repo, number, openedAt)
}

// Worker reports whether login has completed a relay task for this hive, so a
// PR of theirs with no record may or may not be a model's work.
func (p PRAuthorLookup) Worker(login string) bool { return p.log.relayUser(login) }

// Resolve combines the audit record with the PR body's footer. ok is false
// when neither names an author. unknown is true when the hive only knows that
// the run credited with the PR did not write it.
func (p PRAuthorLookup) Resolve(repo string, number int, openedAt time.Time, body string) (meta InvocationMeta, ok, unknown bool) {
	rec := p.Author(repo, number, openedAt)
	footer, hasFooter := ParseAttributionTrailer(body)
	if rec.Known {
		meta = rec.Meta
		if prAuthorModelMissing(meta) && hasFooter && !prAuthorModelMissing(footer) &&
			(meta.Agent == "" || strings.EqualFold(meta.Agent, footer.Agent)) {
			return footer, true, false
		}
		return meta, true, false
	}
	if !hasFooter {
		return InvocationMeta{}, false, len(rec.Refuted) > 0
	}
	for _, r := range rec.Refuted {
		// The hub stamped this footer for the run the log refutes.
		if strings.EqualFold(r.Model, footer.Model) && (r.Backend == "" || strings.EqualFold(r.Backend, footer.Backend)) {
			return InvocationMeta{}, false, true
		}
	}
	return footer, true, false
}

func prAuthorModelMissing(m InvocationMeta) bool {
	return m.Model == "" || strings.EqualFold(m.Model, prAuthorUnknownModel)
}

// attributedPRRecordFor is the statistics' record of one listed PR: its
// author's model from the audit log, else from the footer. A PR nobody can
// name a model for is kept, with an unknown model, when it came from the hive
// or from someone who works for it; any other PR is left out (ok false).
func (c *Client) attributedPRRecordFor(repo string, pr *gh.PullRequest, log PRAuthorLookup, registered func(string) bool) (PullRequest, bool) {
	meta, ok, unknown := log.Resolve(repo, pr.GetNumber(), pr.GetCreatedAt().Time, pr.GetBody())
	if ok {
		return pullRequestAttributionRecord(repo, pr, meta), true
	}
	login := safeGetLogin(pr.GetUser())
	if unknown || registered(login) {
		return outsideQueuePRRecord(repo, pr), true
	}
	if bot := c.AppBotLogin(); bot != "" && strings.EqualFold(login, bot) {
		return pullRequestAttributionRecord(repo, pr, InvocationMeta{Model: prAuthorUnknownModel}), true
	}
	return PullRequest{}, false
}

// RecordPRAuthor writes the audit entry that names who wrote repo#number. For
// a relay's run, openedByRun false records that the run reported a PR opened
// before it started, so it is never read as the author.
func (c *Client) RecordPRAuthor(repo string, number int, meta InvocationMeta, source string, openedByRun bool, extra ...string) {
	pairs := []string{auditPairSource, source}
	if source == PRAuthorSourceRelay {
		pairs = append(pairs, auditPairOpenedByRun, strconv.FormatBool(openedByRun))
	}
	c.recordWriteAudit(AuditActionPRAuthorRecorded, meta, WriteTarget{Repo: repo, Number: number}, append(pairs, extra...)...)
}

// RecordPRFixPushed writes the audit entry for a relay's fix pushed to
// repo#number.
func (c *Client) RecordPRFixPushed(repo string, number int, meta InvocationMeta, extra ...string) {
	c.recordWriteAudit(AuditActionPRFixPushed, meta, WriteTarget{Repo: repo, Number: number}, extra...)
}
