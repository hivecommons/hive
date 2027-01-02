package dashboard

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/worksource"
)

// blockedOnForge records the comments and labels written on myorg/repo1#7, in
// order, as "comment <body>" and "labels <body>".
type blockedOnForge struct {
	mu     sync.Mutex
	writes []string

	// blockerState is what a read of the named blocker myorg/repo1#8 answers
	// ("" is open). blockerStatus, when set, answers that read with a bare
	// status instead: the blocker is unreadable.
	blockerState       string
	blockerStatus      int
	blockerPullRequest bool
	blockerBody        string
	// comments, when not nil, is what a read of #7's comments answers: the
	// marker scan a stale-marker test rests on. nil keeps the unreadable
	// answer every other test gets.
	comments []string
	// failKind makes the forge answer 500 to that write on #7 ("comment" or
	// "label") and record nothing for it.
	failKind string
}

func (f *blockedOnForge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const issue = "/repos/myorg/repo1/issues/7"
	body, _ := io.ReadAll(r.Body)
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodGet && r.URL.Path == "/repos/myorg/repo1/issues/8" {
		if f.blockerStatus != 0 {
			w.WriteHeader(f.blockerStatus)
			return
		}
		state := f.blockerState
		if state == "" {
			state = "open"
		}
		blocker := map[string]any{"id": 2, "number": 8, "state": state}
		if f.blockerPullRequest {
			blocker["title"] = "fix"
			blocker["body"] = f.blockerBody
			blocker["pull_request"] = map[string]any{"url": "https://api.github.com/repos/myorg/repo1/pulls/8"}
		}
		_ = json.NewEncoder(w).Encode(blocker)
		return
	}
	var answer any = map[string]any{"id": 1, "number": 7, "name": "blocked", "state": "open"}
	if r.Method == http.MethodGet && r.URL.Path == issue+"/comments" && f.comments != nil {
		out := []map[string]any{}
		for i, body := range f.comments {
			out = append(out, map[string]any{"id": i + 1, "body": body})
		}
		_ = json.NewEncoder(w).Encode(out)
		return
	}
	if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, issue+"/") {
		kind := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, issue+"/"), "s")
		if kind == f.failKind {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		f.mu.Lock()
		f.writes = append(f.writes, kind+" "+strings.TrimSpace(string(body)))
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		if kind == "label" {
			answer = []map[string]any{{"name": "blocked"}}
		}
	}
	_ = json.NewEncoder(w).Encode(answer)
}

func (f *blockedOnForge) all() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.writes)
}

// beforeUpdate, when given, runs on the server's config before the status
// update below. That update starts a background sweep
// (maybeAutoDecideReviewQuestions) that reads the config through
// laneConfig, so a test that changed the config only after this helper
// returned would race that sweep; the race detector caught exactly that
// with PausedRepos.
func blockedOnServer(t *testing.T, beforeUpdate ...func(*config.Config)) (*Server, *blockedOnForge, StageTrackerItem) {
	t.Helper()
	s, _, it := issueFindingServer(t, &stallFallbackGH{})
	for _, mutate := range beforeUpdate {
		mutate(s.deps.Config)
	}
	forge := &blockedOnForge{}
	ts := httptest.NewServer(forge)
	t.Cleanup(ts.Close)
	s.deps.GHClient = ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, covBLogger())
	// The status update would start background sweeps that read the config while
	// a test changes it next.
	hiveReworkSkipSweeps(s)
	s.UpdateStatus(statusWith(it.Repo, map[string]any{"number": float64(it.Number), "title": "x"}))
	return s, forge, it
}

// hivecommons/hive#26745: the worker opened hivecommons/forager#412 and reported
// the issue blocked on it. The hive asked the owner, and still asked after the
// pull request had merged.
func TestALaneReportThatNamesItsBlockerWaitsForIt(t *testing.T) {
	s, forge, it := blockedOnServer(t)
	req := clankerRoleClaimRequest{Number: it.Number, Outcome: "blocked", Reason: "myorg/repo1#8 carries the change and is waiting for review"}
	if got := s.recordLaneIssueOutcome(it.Repo, req, "bob#1"); got["withheld"] != true {
		t.Fatalf("answer = %v", got)
	}
	writes := forge.all()
	if len(writes) != 2 || !strings.HasPrefix(writes[0], "comment ") || !strings.Contains(writes[0], "hive:blocked-on pr=myorg/repo1#8") ||
		!strings.HasPrefix(writes[1], "label ") || !strings.Contains(writes[1], `"blocked"`) {
		t.Fatalf("writes = %v, want the blocked-on comment and then the blocked label", writes)
	}
	// The dashboard row asks nothing while the issue waits, and asks once the
	// label has been missing for longer than the listing can lag.
	parked := it
	parked.Stage, parked.Labels = stagelabels.Excluded.Number(), []string{ghpkg.BlockedLabel}
	for _, row := range []struct {
		name string
		item StageTrackerItem
		in   time.Duration
		asks bool
	}{
		{"label not listed yet", it, 2 * verdictSettleTimeout, false},
		{"label on the row", parked, 2 * workerFindingLabelLag, false},
		{"label never showed up", it, 2 * workerFindingLabelLag, true},
	} {
		items := []StageTrackerItem{row.item}
		s.stageTrackerApplyWorkerFindings(items, time.Now().Add(row.in))
		if asks := items[0].DecisionNeeded != nil; asks != row.asks {
			t.Errorf("%s: the row asks the owner = %v, want %v", row.name, asks, row.asks)
		}
	}
	sweep := func(at time.Time) {
		s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, at)
	}
	if sweep(time.Now().Add(2 * verdictSettleTimeout)); len(forge.all()) != 2 {
		t.Fatalf("asked the owner while the label was still on its way: %v", forge.all()[2:])
	}
	// The label never showed up on the row: the owner is asked after all.
	if sweep(time.Now().Add(2 * workerFindingLabelLag)); len(forge.all()) != 4 {
		t.Fatalf("writes = %v, want one question once the wait for the label is over", forge.all())
	}
}

// Only a report that starts with another item of a managed repository waits for
// it. A report naming an issue or pull request anywhere in its reason names an
// open item, so it is not held and the owner is asked as before.
func TestALaneReportWithoutABlockerStillAsksTheOwner(t *testing.T) {
	for _, reason := range []string{
		"the owner must choose, see myorg/repo1#8",
		"elsewhere/tool#8 has to be released first",
	} {
		t.Run(reason, func(t *testing.T) {
			s, forge, it := blockedOnServer(t)
			s.recordLaneIssueOutcome(it.Repo, clankerRoleClaimRequest{Number: it.Number, Outcome: "blocked", Reason: reason}, "bob#1")
			if writes := forge.all(); len(writes) != 0 {
				t.Errorf("writes = %v, want none on release", writes)
			}
			s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, time.Now().Add(2*verdictSettleTimeout))
			if writes := forge.all(); len(writes) != 2 || !strings.Contains(writes[0], "needs-human") {
				t.Errorf("writes = %v, want the owner asked once", writes)
			}
		})
	}
}

// laneWaitHoldPath points the hold-source ledger at a temp dir and reports
// the wait recorded there for repo#number, so a lane test neither writes the
// host's real ledger nor reads it.
func laneWaitHoldPath(t *testing.T) {
	t.Helper()
	old := ghpkg.HoldSourcesPath
	ghpkg.HoldSourcesPath = filepath.Join(t.TempDir(), ghpkg.HoldSourcesFile)
	t.Cleanup(func() { ghpkg.HoldSourcesPath = old })
}

// laneWaitRecord reads the wait the ledger recorded for repo#number.
func laneWaitRecord(t *testing.T, repo string, number int) (kind, reason string, ok bool) {
	t.Helper()
	data, err := os.ReadFile(ghpkg.HoldSourcesPath)
	if err != nil {
		return "", "", false
	}
	var ledger struct {
		Waits map[string]struct {
			Kind   string `json:"kind"`
			Reason string `json:"reason"`
		} `json:"waits"`
	}
	if json.Unmarshal(data, &ledger) != nil {
		return "", "", false
	}
	rec, found := ledger.Waits["issue:"+strings.ToLower(repo)+"#"+strconv.Itoa(number)]
	return rec.Kind, rec.Reason, found
}

// A lane worker's report of a wait no open item can settle — a person's
// action, an outside event, a date or a missing file — holds the issue at
// once (hivecommons/hive#29179, order-of-work step 2): the hold label, the
// recorded wait and one note, the same writes the sweep's move makes, without
// `blocked` first. The hold parks the issue, so the unmoved sweep adds no
// needs-human question on top of it.
func TestALaneReportOfAWaitNoItemCanSettleHoldsTheIssue(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reason string
		kind   string
		note   string
	}{
		{"an owner's action", "needs the owner's signing key", ghpkg.BlockedKindOwnerAction, "an owner's action (needs the owner's signing key)"},
		{"an outside event", "waiting on the first outside usage report", ghpkg.BlockedKindOutsideEvent, "an outside event (the first outside usage report)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			laneWaitHoldPath(t)
			s, forge, it := blockedOnServer(t)
			if got := s.recordLaneIssueOutcome(it.Repo, clankerRoleClaimRequest{Number: it.Number, Outcome: "blocked", Reason: tc.reason}, "bob#1"); got["withheld"] != true {
				t.Fatalf("answer = %v", got)
			}
			writes := forge.all()
			if len(writes) != 2 || !strings.HasPrefix(writes[0], "label ") || !strings.Contains(writes[0], `"hold"`) ||
				!strings.HasPrefix(writes[1], "comment ") || !strings.Contains(writes[1], "hive:held-wait") || !strings.Contains(writes[1], tc.note) {
				t.Fatalf("writes = %v, want the hold label and the held-wait note", writes)
			}
			kind, reason, ok := laneWaitRecord(t, it.Repo, it.Number)
			if !ok || kind != tc.kind || reason != tc.reason {
				t.Fatalf("record = %s/%s, ok=%v, want %s/%s", kind, reason, ok, tc.kind, tc.reason)
			}
			// The booking stands behind the hold, so the unmoved sweep asks
			// nobody while the listing catches up with the label.
			for _, at := range []time.Time{time.Now().Add(2 * verdictSettleTimeout), time.Now().Add(workerFindingLabelLag / 2)} {
				s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, at)
				if writes := forge.all(); len(writes) != 2 {
					t.Errorf("asked at %v anyway: %v", at, writes[2:])
				}
			}
			key := worksource.Ref{Repo: it.Repo, Number: it.Number}.Key()
			s.contributeHub.completedMu.Lock()
			rec := s.contributeHub.noWorkVerdicts[key]
			s.contributeHub.completedMu.Unlock()
			if !rec.Blocked || !rec.HeldWait {
				t.Fatalf("booking = %+v, want a blocked verdict booked as held", rec)
			}
		})
	}
}

// A lane report asking for one of the hive's own automatic steps is not a
// wait: the sweep takes the step itself (hivecommons/hive#27719), so nothing
// is held and the booking keeps today's shape.
func TestALaneReportOfAHiveStepIsNotHeld(t *testing.T) {
	laneWaitHoldPath(t)
	s, forge, it := blockedOnServer(t)
	reason := "a maintainer must rerun ci on GitHub"
	if got := s.recordLaneIssueOutcome(it.Repo, clankerRoleClaimRequest{Number: it.Number, Outcome: "blocked", Reason: reason}, "bob#1"); got["withheld"] != true {
		t.Fatalf("answer = %v", got)
	}
	if writes := forge.all(); len(writes) != 0 {
		t.Fatalf("writes = %v, want none", writes)
	}
	if _, _, ok := laneWaitRecord(t, it.Repo, it.Number); ok {
		t.Fatal("a step ask was recorded as a held wait")
	}
}

// A lane blocked report whose blocker cannot be waited on — a self-reference,
// a closed, missing or gone blocker, or the issue's own fix pull request — is
// refused: no no-work verdict is booked and nothing is written, so the item
// stays workable — but an idle turn is, exactly as the lane books a worker's
// own failure to finish (#27695), so a worker that keeps the phrasing is not
// handed the row straight back (hivecommons/hive#2492, #2557). Those grounds
// answer withheld=false refused=true naming what to report instead (#29179).
// A reasonless report takes the nothing-checkable refusal the base already
// carries (#29390): the same idle booking and no verdict, answered as an idle
// turn with the refusal in its note. A reason whose vocabulary names an ask
// ("tests fail…") is checkable under the base's merged classifier and booked,
// not refused, so it is not a case here.
func TestALaneReportWithNothingCheckableIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reason string
		set    func(*blockedOnForge)
		// idle marks the base's reasonless ground (#29390), whose refusal
		// answers an idle turn with the refusal in its note rather than the
		// unwaitable-blocker answer withheld=false refused=true.
		idle bool
	}{
		{"self reference", "myorg/repo1#7 cannot be done", nil, false},
		{"empty reason", "", nil, true},
		{"missing blocker", "myorg/repo1#8 carries the change and is waiting for review", func(f *blockedOnForge) { f.blockerStatus = http.StatusNotFound }, false},
		{"gone blocker", "myorg/repo1#8 carries the change and is waiting for review", func(f *blockedOnForge) { f.blockerStatus = http.StatusGone }, false},
		{"closed blocker", "myorg/repo1#8 carries the change and is waiting for review", func(f *blockedOnForge) { f.blockerState = "closed" }, false},
		{"issue's own fix", "myorg/repo1#8 carries the change and is waiting for review", func(f *blockedOnForge) {
			f.blockerPullRequest = true
			f.blockerBody = "Fixes #7"
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, forge, it := blockedOnServer(t)
			if tc.set != nil {
				tc.set(forge)
			}
			got := s.recordLaneIssueOutcome(it.Repo, clankerRoleClaimRequest{Number: it.Number, Outcome: "blocked", Reason: tc.reason}, "bob#1")
			if tc.idle {
				if got["outcome"] != completionVerdictIdle || got["withheld"] != nil {
					t.Fatalf("answer = %v, want a refused idle turn", got)
				}
			} else if got["withheld"] != false || got["refused"] != true {
				t.Fatalf("answer = %v, want withheld=false refused=true", got)
			}
			key := worksource.Ref{Repo: it.Repo, Number: it.Number}.Key()
			if _, ok := s.contributeHub.simpleIssueFinding(key, time.Now()); ok {
				t.Fatal("refused report booked a no-work verdict")
			}
			s.contributeHub.completedMu.Lock()
			idle, bookedIdle := s.contributeHub.idleCompletions[key]
			s.contributeHub.completedMu.Unlock()
			if !bookedIdle || idle.Reporter != "bob" {
				t.Errorf("refused report booked no idle turn (booked = %v, record %+v), so the row is instantly re-offered", bookedIdle, idle)
			}
			if writes := forge.all(); len(writes) != 0 {
				t.Errorf("writes = %v, want none", writes)
			}
		})
	}
}

func TestALaneRefusedBlockerThatNamesAnOwnerActionKeepsOwnerRouting(t *testing.T) {
	s, forge, it := blockedOnServer(t)
	forge.blockerStatus = http.StatusNotFound
	reason := "myorg/repo1#8 is missing; the owner must restore it"
	got := s.recordLaneIssueOutcome(it.Repo, clankerRoleClaimRequest{Number: it.Number, Outcome: "blocked", Reason: reason}, "bob#1")
	if got["refused"] == true || got["withheld"] != true {
		t.Fatalf("answer = %v, want the owner-action report booked rather than refused", got)
	}
	if writes := forge.all(); len(writes) != 0 {
		t.Fatalf("writes = %v, want none before the owner is asked", writes)
	}
	if _, ok := s.contributeHub.noWorkVerdictRecordKey(worksource.Ref{Repo: it.Repo, Number: it.Number}.Key()); !ok {
		t.Fatal("owner-action override lost the blocked report")
	}
	s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, time.Now().Add(2*verdictSettleTimeout))
	if writes := forge.all(); len(writes) != 2 {
		t.Fatalf("writes = %v, want one owner question", writes)
	}
}

// The documented `blocked <why>` release form lets the why name the blocker
// anywhere in the sentence. A blocker named mid-sentence is checkable (the
// nothing-checkable refusal only takes a reason that names no item, person,
// event or ask at all), so it is not refused with "name an open issue or pull
// request…" the report already names: it is booked like any checkable report
// that parks nothing — only a reference at the front parks — and the owner is
// asked.
func TestALaneReportNamingItsBlockerMidSentenceIsNotRefused(t *testing.T) {
	s, forge, it := blockedOnServer(t)
	reason := "still waiting for myorg/repo1#8 to merge"
	got := s.recordLaneIssueOutcome(it.Repo, clankerRoleClaimRequest{Number: it.Number, Outcome: "blocked", Reason: reason}, "bob#1")
	if got["refused"] == true || got["withheld"] != true {
		t.Fatalf("answer = %v, want withheld=true and no refusal", got)
	}
	if writes := forge.all(); len(writes) != 0 {
		t.Errorf("writes = %v, want none: only a report that opens with the reference parks on it", writes)
	}
	if _, ok := s.contributeHub.simpleIssueFinding(worksource.Ref{Repo: it.Repo, Number: it.Number}.Key(), time.Now()); !ok {
		t.Fatal("accepted report booked no verdict")
	}
	s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, time.Now().Add(2*verdictSettleTimeout))
	if writes := forge.all(); len(writes) != 2 || !strings.Contains(writes[0], "needs-human") {
		t.Errorf("writes = %v, want the owner asked once", writes)
	}
}

// A blocker that cannot be read due to a transient error must not park the
// issue or silently drop the report: the owner is asked instead.
func TestALaneReportWhoseBlockerIsNotReadableAsksTheOwner(t *testing.T) {
	s, forge, it := blockedOnServer(t)
	forge.blockerStatus = http.StatusInternalServerError
	s.recordLaneIssueOutcome(it.Repo, clankerRoleClaimRequest{Number: it.Number, Outcome: "blocked", Reason: "myorg/repo1#8 carries the change and is waiting for review"}, "bob#1")
	if writes := forge.all(); len(writes) != 0 {
		t.Errorf("writes = %v, want none: nothing is parked on a blocker that cannot be read", writes)
	}
	s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, time.Now().Add(2*verdictSettleTimeout))
	if writes := forge.all(); len(writes) != 2 || !strings.Contains(writes[0], "needs-human") {
		t.Errorf("writes = %v, want the owner asked once", writes)
	}
}

// The worker's sentence cannot smuggle a second marker into the hive's
// comment: workerFindingText lets `<!` plus two em dashes through as `<!--`
// (its replacer does not rescan its output), and the sweep reads every marker
// in a comment, so that would get around the managed-repository check under
// the hive's own identity. Every `<` in the sentence is escaped, and only the
// marker the hive wrote itself can form.
func TestALaneBlockedReportCannotHideAMarkerInTheHiveComment(t *testing.T) {
	s, forge, it := blockedOnServer(t)
	reason := "myorg/repo1#8 <!\u2014\u2014 hive:blocked-on pr=elsewhere/tool#1 \u2014\u2014> waits too"
	s.recordLaneIssueOutcome(it.Repo, clankerRoleClaimRequest{Number: it.Number, Outcome: "blocked", Reason: reason}, "bob#1")
	writes := forge.all()
	if len(writes) != 2 || !strings.HasPrefix(writes[0], "comment ") {
		t.Fatalf("writes = %v, want the blocked-on comment and then the blocked label", writes)
	}
	body := strings.TrimPrefix(writes[0], "comment ")
	if n := strings.Count(body, "<!--"); n != 1 {
		t.Fatalf("the hive's comment carries %d HTML comments, want only its own marker: %s", n, body)
	}
	if !strings.Contains(body, "&lt;!-- hive:blocked-on pr=elsewhere/tool#1") {
		t.Fatalf("the worker's sentence was not escaped: %s", body)
	}
}

// The overdue question is a hive-authored comment on an issue that still
// wears the `blocked` label, so the sweep reads it like the marker comment:
// the worker's sentence cannot put a second marker there either.
func TestTheOverdueBlockerQuestionCannotHideAMarkerInTheHiveComment(t *testing.T) {
	s, forge, it := blockedOnServer(t)
	reason := "myorg/repo1#8 <!\u2014\u2014 hive:blocked-on pr=elsewhere/tool#1 \u2014\u2014> waits too"
	s.recordLaneIssueOutcome(it.Repo, clankerRoleClaimRequest{Number: it.Number, Outcome: "blocked", Reason: reason}, "bob#1")
	parked := it
	parked.Stage, parked.Labels = stagelabels.Excluded.Number(), []string{ghpkg.BlockedLabel}
	late := time.Now().Add(laneBlockerWaitLimit + time.Hour)
	if d := rowAsksOwner(s, parked, late); d == nil || !strings.Contains(d.Question, "&lt;!-- hive:blocked-on") {
		t.Fatalf("the row's overdue question = %+v, want the worker's sentence escaped", d)
	}
	s.applyStallFallbackItems(context.Background(), []StageTrackerItem{parked}, s.stageStore, late)
	writes := forge.all()
	if len(writes) != 4 {
		t.Fatalf("writes = %v, want the marker, the label, needs-human and the question", writes)
	}
	for _, w := range writes[2:] {
		if !strings.HasPrefix(w, "comment ") {
			continue
		}
		body := strings.TrimPrefix(w, "comment ")
		if strings.Contains(body, "<!--") {
			t.Fatalf("the overdue question carries an HTML comment: %s", body)
		}
		if !strings.Contains(body, "&lt;!-- hive:blocked-on pr=elsewhere/tool#1") {
			t.Fatalf("the worker's sentence was not escaped in the overdue question: %s", body)
		}
	}
}

// blockedOnReport is the report every test below files on myorg/repo1#7.
var blockedOnReport = clankerRoleClaimRequest{Number: 7, Outcome: "blocked", Reason: "myorg/repo1#8 carries the change and is waiting for review"}

// bookWaitingOn records that the issue at key waits on the blocker a worker
// named, as recordLaneIssueOutcome does once it parked it.
func bookWaitingOn(s *Server, key, blocker string) {
	h := s.contributeHub
	h.completedMu.Lock()
	h.noWorkVerdicts[key] = noWorkVerdictRecord{RecordedAt: time.Now(), SuppressHours: 168, Blocked: true, WaitsOnBlocker: true, Blocker: blocker}
	h.completedMu.Unlock()
}

// rowAsksOwner reports whether the dashboard row asks the owner at now.
func rowAsksOwner(s *Server, it StageTrackerItem, now time.Time) *StageTrackerDecision {
	items := []StageTrackerItem{it}
	s.stageTrackerApplyWorkerFindings(items, now)
	return items[0].DecisionNeeded
}

// hivecommons/hive#26991: a worker can name a real, open, long-lived item (a
// tracking epic, an issue it opened itself). The issue waits for it, but once
// laneBlockerWaitLimit has passed the owner is asked, with the blocker named.
func TestAnIssueWaitingTooLongOnItsBlockerAsksTheOwner(t *testing.T) {
	s, forge, it := blockedOnServer(t)
	s.recordLaneIssueOutcome(it.Repo, blockedOnReport, "bob#1")
	if writes := forge.all(); len(writes) != 2 {
		t.Fatalf("writes = %v, want the blocked-on comment and the blocked label", writes)
	}
	if rec, _ := s.contributeHub.noWorkVerdictRecordKey("myorg/repo1#7"); !rec.WaitsOnBlocker || rec.Blocker != "myorg/repo1#8" {
		t.Fatalf("record = %+v, want it waiting on myorg/repo1#8", rec)
	}
	parked := it
	parked.Stage, parked.Labels = stagelabels.Excluded.Number(), []string{ghpkg.BlockedLabel}
	early, late := time.Now().Add(laneBlockerWaitLimit-time.Hour), time.Now().Add(laneBlockerWaitLimit+time.Hour)
	if d := rowAsksOwner(s, parked, early); d != nil {
		t.Errorf("the row asks the owner before the wait ran out: %q", d.Question)
	}
	d := rowAsksOwner(s, parked, late)
	if d == nil || !strings.Contains(d.Question, "waited 14 days for myorg/repo1#8") {
		t.Fatalf("the row's question after the wait ran out = %+v, want it to name the blocker and the wait", d)
	}
	sweep := func(at time.Time) {
		s.applyStallFallbackItems(context.Background(), []StageTrackerItem{parked}, s.stageStore, at)
	}
	if sweep(early); len(forge.all()) != 2 {
		t.Fatalf("asked the owner while the issue still waits: %v", forge.all()[2:])
	}
	sweep(late)
	writes := forge.all()
	if len(writes) != 4 {
		t.Fatalf("writes = %v, want the owner asked once the wait ran out", writes)
	}
	if asked := strings.Join(writes[2:], "\n"); !strings.Contains(asked, "needs-human") || !strings.Contains(asked, "waited 14 days for myorg/repo1#8") {
		t.Fatalf("the question = %v, want needs-human and the blocker named", writes[2:])
	}
	if sweep(late.Add(time.Hour)); len(forge.all()) != 4 {
		t.Fatalf("asked the owner twice: %v", forge.all()[4:])
	}
}

// hivecommons/hive#26991: A waiting on B while B waits on A, directly or
// through other issues, is refused: both would wait forever.
func TestALaneReportThatClosesABlockerCycleIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name  string
		chain map[string]string
		parks bool
	}{
		{"the blocker waits on this issue", map[string]string{"myorg/repo1#8": "myorg/repo1#7"}, false},
		{"through a third issue", map[string]string{"myorg/repo1#8": "myorg/repo1#9", "myorg/repo1#9": "myorg/repo1#7"}, false},
		{"the blocker spells the repository otherwise", map[string]string{"myorg/repo1#8": "MyOrg/Repo1#7"}, false},
		{"a chain that does not come back", map[string]string{"myorg/repo1#8": "myorg/repo1#9"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, forge, it := blockedOnServer(t)
			for key, blocker := range tc.chain {
				bookWaitingOn(s, key, blocker)
			}
			got := s.recordLaneIssueOutcome(it.Repo, blockedOnReport, "bob#1")
			rec, booked := s.contributeHub.noWorkVerdictRecordKey("myorg/repo1#7")
			if parked := len(forge.all()) == 2 && rec.WaitsOnBlocker; parked != tc.parks {
				t.Fatalf("parked = %v (writes %v, record %+v), want %v", parked, forge.all(), rec, tc.parks)
			}
			if tc.parks {
				return
			}
			if len(forge.all()) != 0 {
				t.Fatalf("writes = %v, want none for a report that closes a cycle", forge.all())
			}
			if booked || got["refused"] != true || got["withheld"] != false {
				t.Fatalf("cyclic report: answer = %v, booked = %v", got, booked)
			}
			s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, time.Now().Add(2*verdictSettleTimeout))
			if writes := forge.all(); len(writes) != 0 {
				t.Errorf("writes = %v, want none after refusing a cycle", writes)
			}
		})
	}
}

// A blocker chain longer than the walk reads parks nothing either.
func TestABlockerChainTooLongToWalkCountsAsACycle(t *testing.T) {
	s, _, _ := blockedOnServer(t)
	for n := 8; n < 8+laneBlockerChainMax; n++ {
		bookWaitingOn(s, "myorg/repo1#"+strconv.Itoa(n), "myorg/repo1#"+strconv.Itoa(n+1))
	}
	if !s.contributeHub.blockerChainReaches("myorg/repo1#8", "myorg/repo1#7") {
		t.Fatal("a chain longer than laneBlockerChainMax was walked as one that ends")
	}
}

// Nothing is written while the repository's writes are paused, and the
// report is not booked as waiting: the owner is asked as for any other report.
func TestALaneBlockedReportIsNotParkedWhileWritesArePaused(t *testing.T) {
	// The pause is booked before the first status update: changing
	// s.deps.Config afterwards raced the background sweep that update
	// starts.
	s, forge, it := blockedOnServer(t, func(c *config.Config) {
		c.Project.PausedRepos = []config.RepoPause{{Repo: "myorg/repo1", Reason: "release freeze"}}
	})
	s.recordLaneIssueOutcome(it.Repo, blockedOnReport, "bob#1")
	if writes := forge.all(); len(writes) != 0 {
		t.Fatalf("writes = %v, want none while writes are paused", writes)
	}
	if rec, _ := s.contributeHub.noWorkVerdictRecordKey("myorg/repo1#7"); rec.WaitsOnBlocker {
		t.Fatalf("record = %+v, want it not waiting on a blocker", rec)
	}
	if rowAsksOwner(s, it, time.Now().Add(2*verdictSettleTimeout)) == nil {
		t.Errorf("the row asks nobody about a report that was not parked")
	}
}

// A failed comment or label write leaves the report to the owner.
func TestALaneBlockedReportWhoseWriteFailsAsksTheOwner(t *testing.T) {
	for _, tc := range []struct {
		fail   string
		writes int
	}{
		{"comment", 0},
		{"label", 1},
	} {
		t.Run(tc.fail, func(t *testing.T) {
			s, forge, it := blockedOnServer(t)
			forge.failKind = tc.fail
			s.recordLaneIssueOutcome(it.Repo, blockedOnReport, "bob#1")
			if writes := forge.all(); len(writes) != tc.writes {
				t.Fatalf("writes = %v, want %d", writes, tc.writes)
			}
			if rec, _ := s.contributeHub.noWorkVerdictRecordKey("myorg/repo1#7"); rec.WaitsOnBlocker {
				t.Fatalf("record = %+v, want it not waiting on a blocker", rec)
			}
			if rowAsksOwner(s, it, time.Now().Add(2*verdictSettleTimeout)) == nil {
				t.Errorf("the row asks nobody about a report that was not parked")
			}
		})
	}
}

// hivecommons/hive#29179, rule 3: a lane worker's blocked report that names
// nothing the hive can check is refused. Booked as blocked it would withhold
// the issue behind a question naming nothing to wait on; booked idle, the
// issue stays workable, nothing is written to the forge, and the answer tells
// the worker why its report changed nothing.
func TestLaneBlockedReportNamingNothingIsRefused(t *testing.T) {
	s, forge, it := blockedOnServer(t)
	got := s.recordLaneIssueOutcome(it.Repo, clankerRoleClaimRequest{Number: it.Number, Outcome: "blocked", Reason: "cannot proceed: the module structure is too tangled to follow"}, "bob#1")
	if got["outcome"] != completionVerdictIdle || got["withheld"] != nil {
		t.Fatalf("answer = %v, want a refused idle turn", got)
	}
	if note, _ := got["note"].(string); !strings.Contains(note, "refused") {
		t.Fatalf("answer note = %v, want the refusal explained", got["note"])
	}
	if writes := forge.all(); len(writes) != 0 {
		t.Fatalf("a refused report writes nothing to the forge, got %v", writes)
	}
	if _, ok := s.contributeHub.simpleIssueFinding(it.Repo+"#"+strconv.Itoa(it.Number), time.Now()); ok {
		t.Fatal("the row carries a finding for a refused report")
	}
}

// The tooling ground is classified before the refusal, exactly as the ws
// path's reclassifyToolingBlockedVerdict and the relay's detectHiveVerdicts
// do (hivecommons/hive#11775): a lane worker's "HTTP 403" is the worker's
// own credential failing — a reason whose vocabulary matches no checkable
// regex — never a report that named nothing the hive can check. Booked idle
// with the tooling note and the credential-problem signal the ws path
// records (hivecommons/hive#24385), and nothing written to the forge.
func TestLaneBlockedToolingReportIsNotRefused(t *testing.T) {
	s, forge, it := blockedOnServer(t)
	got := s.recordLaneIssueOutcome(it.Repo, clankerRoleClaimRequest{Number: it.Number, Outcome: "blocked", Reason: "HTTP 403"}, "bob#1")
	if got["outcome"] != completionVerdictIdle || got["withheld"] != nil {
		t.Fatalf("answer = %v, want an idle turn for the worker's own tooling", got)
	}
	if note, _ := got["note"].(string); !strings.Contains(note, "tooling") || strings.Contains(note, "refused") {
		t.Fatalf("answer note = %v, want the tooling reclassification, not a refusal", got["note"])
	}
	if writes := forge.all(); len(writes) != 0 {
		t.Fatalf("a tooling report writes nothing to the forge, got %v", writes)
	}
	problem := s.contributeHub.CredentialProblems(time.Now())["bob"]
	if problem == nil || !strings.Contains(problem.Reason, "403") {
		t.Fatalf("the worker's credential problem is not on their row: %+v", problem)
	}
	if _, ok := s.contributeHub.simpleIssueFinding(it.Repo+"#"+strconv.Itoa(it.Number), time.Now()); ok {
		t.Fatal("the row carries a finding for a tooling report")
	}
}

// The relay path's half of the same recording (hivecommons/hive#29179): a
// blocked verdict whose wait no open item can settle is held on the task
// issue beside its booking, and a person-wait is left to the relay's
// needs-human routing (hivecommons/hive#12376) — the hub must not hold beside
// that label.
func TestABlockedVerdictsWaitIsHeldOnTheTaskIssue(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reason string
		kind   string
		held   bool
	}{
		{"an outside event", "waiting on the first outside usage report", ghpkg.BlockedKindOutsideEvent, true},
		{"a catch-all wait", "the fixture data has to be regenerated first", ghpkg.BlockedKindOwnerAction, true},
		{"a person's action", "needs the owner's signing key", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			laneWaitHoldPath(t)
			s, forge, it := blockedOnServer(t)
			task := &WSTaskAssign{Kind: "issue", Repo: it.Repo, Number: it.Number}
			s.contributeHub.recordVerdictWaitHold(task, tc.reason)
			writes := forge.all()
			if !tc.held {
				if len(writes) != 0 {
					t.Fatalf("writes = %v, want none for a person-wait the relay routes to needs-human", writes)
				}
				if _, _, ok := laneWaitRecord(t, it.Repo, it.Number); ok {
					t.Fatal("a person-wait was recorded as a held wait on the relay path")
				}
				return
			}
			if len(writes) != 2 || !strings.HasPrefix(writes[0], "label ") || !strings.Contains(writes[0], `"hold"`) ||
				!strings.HasPrefix(writes[1], "comment ") || !strings.Contains(writes[1], "hive:held-wait") {
				t.Fatalf("writes = %v, want the hold label and the held-wait note", writes)
			}
			kind, reason, ok := laneWaitRecord(t, it.Repo, it.Number)
			if !ok || kind != tc.kind || reason != tc.reason {
				t.Fatalf("record = %s/%s, ok=%v, want %s/%s", kind, reason, ok, tc.kind, tc.reason)
			}
		})
	}
}

// The report's words are read before the issue's markers: a marker an earlier
// block left behind — the relay posted an owner-action marker on every blocked
// report once — is stale evidence once a new report arrives, so it neither
// decides the new wait's kind and reason nor defeats the relay path's
// person-wait guard (the review of hivecommons/hive#29179).
func TestABlockedVerdictsWaitIsReadFromTheReportBeforeTheMarkers(t *testing.T) {
	const staleMarker = `<!-- hive:blocked-on kind=owner-action reason="rotate the signing token" -->`
	t.Run("a lane report's words win over a stale owner-action marker", func(t *testing.T) {
		laneWaitHoldPath(t)
		s, forge, it := blockedOnServer(t)
		forge.comments = []string{staleMarker}
		reason := "waiting on the first outside usage report"
		s.recordLaneIssueOutcome(it.Repo, clankerRoleClaimRequest{Number: it.Number, Outcome: "blocked", Reason: reason}, "bob#1")
		writes := forge.all()
		if len(writes) != 2 || !strings.HasPrefix(writes[0], "label ") || !strings.Contains(writes[0], `"hold"`) ||
			!strings.HasPrefix(writes[1], "comment ") || !strings.Contains(writes[1], "hive:held-wait") {
			t.Fatalf("writes = %v, want the hold label and the held-wait note", writes)
		}
		kind, recorded, ok := laneWaitRecord(t, it.Repo, it.Number)
		if !ok || kind != ghpkg.BlockedKindOutsideEvent || recorded != reason {
			t.Fatalf("record = %s/%s, ok=%v, want the report's outside event, not the marker's owner action", kind, recorded, ok)
		}
	})
	t.Run("a relay person-wait is not held beside a stale owner-action marker", func(t *testing.T) {
		laneWaitHoldPath(t)
		s, forge, it := blockedOnServer(t)
		forge.comments = []string{staleMarker}
		task := &WSTaskAssign{Kind: "issue", Repo: it.Repo, Number: it.Number}
		s.contributeHub.recordVerdictWaitHold(task, "needs the owner's signing key")
		if writes := forge.all(); len(writes) != 0 {
			t.Fatalf("writes = %v, want none: the relay routed the person-wait to needs-human, and the stale marker must not hold beside it", writes)
		}
		if _, _, ok := laneWaitRecord(t, it.Repo, it.Number); ok {
			t.Fatal("a person-wait was recorded as a held wait beside a stale marker")
		}
	})
}

// A relay report whose reason names a managed sibling repository keeps the
// relay's `blocked` path (hivecommons/hive#22573): the relay files a follow-up
// issue in that sibling whose closing lifts the block, so the hub's hold must
// not swap that block for a hold and orphan the follow-up's lift — the relay
// and hub halves of the rule are one answer (review of
// hivecommons/hive#29179).
func TestABlockedVerdictNamingAManagedSiblingIsNotHeld(t *testing.T) {
	laneWaitHoldPath(t)
	s, forge, it := blockedOnServer(t, func(cfg *config.Config) {
		cfg.Project.Repos = append(cfg.Project.Repos, "repo2")
	})
	task := &WSTaskAssign{Kind: "issue", Repo: it.Repo, Number: it.Number}
	for _, reason := range []string{
		"waiting on myorg/repo2 to publish",
		"needs a change in MYORG/Repo2 first",
	} {
		s.contributeHub.recordVerdictWaitHold(task, reason)
		if writes := forge.all(); len(writes) != 0 {
			t.Fatalf("%s: writes = %v, want none: the relay kept the blocked path and filed its sibling follow-up", reason, writes)
		}
		if _, _, ok := laneWaitRecord(t, it.Repo, it.Number); ok {
			t.Fatalf("%s: a sibling-named wait was recorded as a held wait", reason)
		}
	}
	// The task's own repository is not a sibling: no follow-up can be filed
	// there for the task's own issue, so the report stays a wait the hub
	// holds beside the booking.
	s.contributeHub.recordVerdictWaitHold(task, "waiting on myorg/repo1 to publish")
	if writes := forge.all(); len(writes) != 2 || !strings.HasPrefix(writes[0], "label ") || !strings.Contains(writes[0], `"hold"`) ||
		!strings.HasPrefix(writes[1], "comment ") || !strings.Contains(writes[1], "hive:held-wait") {
		t.Fatalf("writes = %v, want the hold label and the held-wait note for the task's own repository", writes)
	}
	kind, _, ok := laneWaitRecord(t, it.Repo, it.Number)
	if !ok || kind != ghpkg.BlockedKindOutsideEvent {
		t.Fatalf("record kind = %s, ok=%v, want the outside event the words name", kind, ok)
	}
}

// The relay's person table, not the hub's broader one, decides the relay path:
// a reason the relay holds — owner-settings prose its table does not read as a
// person's, or a person-and-item wait the item vocabulary wins — is held by
// the hub beside the relay's own label, so the wait is recorded and the sweep
// asks nobody during the label-lag window (review of
// hivecommons/hive#29179).
func TestABlockedVerdictTheRelayHoldsIsHeldWithItsRecord(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reason string
		kind   string
	}{
		{"owner-settings prose", "repository settings must change before the workflow can run", ghpkg.BlockedKindOwnerAction},
		{"a person and an item", "waiting on an owner to approve the upstream release", ghpkg.BlockedKindOutsideEvent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			laneWaitHoldPath(t)
			s, forge, it := blockedOnServer(t)
			task := &WSTaskAssign{Kind: "issue", Repo: it.Repo, Number: it.Number}
			s.contributeHub.recordVerdictWaitHold(task, tc.reason)
			writes := forge.all()
			if len(writes) != 2 || !strings.HasPrefix(writes[0], "label ") || !strings.Contains(writes[0], `"hold"`) ||
				!strings.HasPrefix(writes[1], "comment ") || !strings.Contains(writes[1], "hive:held-wait") {
				t.Fatalf("writes = %v, want the hold label and the held-wait note beside the relay's own writes", writes)
			}
			kind, reason, ok := laneWaitRecord(t, it.Repo, it.Number)
			if !ok || kind != tc.kind || reason != tc.reason {
				t.Fatalf("record = %s/%s, ok=%v, want %s/%s", kind, reason, ok, tc.kind, tc.reason)
			}
		})
	}
}
