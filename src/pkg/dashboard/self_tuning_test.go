package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/adjudication"
	"github.com/hivecommons/hive/pkg/caseexamples"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/kindtuning"
)

// The stores' own bounds, selection, held-out split and go/no-go are tested
// in pkg/kindtuning and pkg/caseexamples. These tests cover the dashboard's
// wiring: the owner gate, the page, the one-call reverts, the feed off the
// owner's own row decisions, and the kick's self-tuning sections.

// selfTuningTestServer returns a server whose self-tuning stores point at
// temp files with the owner named, restoring the package paths afterwards.
func selfTuningTestServer(t *testing.T, mode string) *Server {
	t.Helper()
	s, deps := apiServer(t)
	oldKind, oldCases := kindTuningPath, caseExamplesPath
	dir := t.TempDir()
	kindTuningPath = filepath.Join(dir, "kind-tuning.json")
	caseExamplesPath = filepath.Join(dir, "case-examples.json")
	t.Cleanup(func() {
		kindTuningPath, caseExamplesPath = oldKind, oldCases
	})
	deps.Config.Dashboard.AuthorizedUsers = []string{"the-owner"}
	if mode != "" {
		deps.Config.Hub.AdjudicatorSelfTuning = mode
	}
	return s
}

// selfTuningFeedCase puts one decided case in the track record through the
// owner's own row-decision wrapper, the path a real decision takes: a change
// of the plain kind the adjudicator said to hold and the owner decided
// otherwise on, its own author.
func selfTuningFeedCase(t *testing.T, s *Server, number int) {
	t.Helper()
	track := s.adjudicatorTrack()
	if track == nil {
		t.Fatal("no track record on the test server")
	}
	id := itoa(number)
	rec := adjudication.Record{Repo: "testorg/testrepo", ID: id, Type: adjudication.TypeChange,
		Recommendation: adjudication.Hold, Reason: "the checks are red", Revision: "rev-" + id, At: time.Now().UTC()}
	if err := track.Recommended(rec, selfTuningFeedKind("author-"+id)); err != nil {
		t.Fatalf("recommended: %v", err)
	}
	s.noteOperatorDecision("testorg/testrepo", number, OperatorAction{
		Action: operatorActionApprove, Actor: "the-owner", ActorKind: actorKindHuman,
		Outcome: operatorActionOutcomeApplied, At: time.Now().UTC(),
	})
}

// selfTuningFeedKind is the plain kind the feed tests decide on; the author
// login varies per item, the way real items do, so the per-author cap reads
// one author per case.
func selfTuningFeedKind(author string) adjudication.Kind {
	return adjudication.Kind{
		Type: "change", Ask: "CI is red", Repo: "testorg/testrepo", Author: "trusted", AuthorLogin: author, Size: "S", Area: "code",
	}
}

// selfTuningFeedCases writes n decided cases straight into the track record:
// a change of the plain kind the adjudicator said to hold and the owner
// decided otherwise on, one author per item.
func selfTuningFeedCases(t *testing.T, s *Server, n, first int) {
	t.Helper()
	track := s.adjudicatorTrack()
	if track == nil {
		t.Fatal("no track record on the test server")
	}
	now := time.Now().UTC()
	for i := 0; i < n; i++ {
		id := itoa(first + i)
		rec := adjudication.Record{Repo: "testorg/testrepo", ID: id, Type: adjudication.TypeChange,
			Recommendation: adjudication.Hold, Reason: "the checks are red", Revision: "rev-" + id, At: now}
		if err := track.Recommended(rec, selfTuningFeedKind("author-"+id)); err != nil {
			t.Fatalf("recommended: %v", err)
		}
		if err := track.Decided("testorg/testrepo", id, adjudication.Outcome{
			By: "the-owner", Decision: operatorActionApprove, Means: adjudication.Approve, At: now}); err != nil {
			t.Fatalf("decided: %v", err)
		}
	}
}

func TestSelfTuningRequireOwnerRole(t *testing.T) {
	s := selfTuningTestServer(t, "")
	for _, call := range []struct {
		method, path string
	}{
		{http.MethodGet, "/api/adjudicator/self-tuning"},
		{http.MethodPost, "/api/adjudicator/self-tuning/thresholds/kt-x/revert"},
		{http.MethodPost, "/api/adjudicator/self-tuning/examples/ce-x/revert"},
	} {
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, httptest.NewRequest(call.method, call.path, nil))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s without owner role: code=%d body=%s", call.method, call.path, rec.Code, rec.Body.String())
		}
	}
}

func TestSelfTuningListReportsModeAndStores(t *testing.T) {
	s := selfTuningTestServer(t, "")
	rec := doOwnerGet(s, "/api/adjudicator/self-tuning")
	if rec.Code != http.StatusOK {
		t.Fatalf("list: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Mode       string `json:"mode"`
		Thresholds struct {
			Postures []kindtuning.PostureEntry `json:"postures"`
			Pending  []kindtuning.Change       `json:"pending"`
			History  []kindtuning.Change       `json:"history"`
		} `json:"thresholds"`
		Examples struct {
			Live           []caseexamples.Example   `json:"live"`
			Candidate      []caseexamples.Example   `json:"candidate"`
			LastEvaluation *caseexamples.Evaluation `json:"last_evaluation"`
			History        []caseexamples.Change    `json:"history"`
		} `json:"examples"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Mode != config.AdjudicatorSelfTuningObserve {
		t.Fatalf("mode = %q; an unset switch must observe", body.Mode)
	}
	if len(body.Thresholds.Postures) != 0 || len(body.Thresholds.History) != 0 || len(body.Examples.Live) != 0 {
		t.Fatalf("an empty store listed postures=%d history=%d live=%d",
			len(body.Thresholds.Postures), len(body.Thresholds.History), len(body.Examples.Live))
	}
}

func TestSelfTuningDecisionFeedTunesKindsOnlyWhenOn(t *testing.T) {
	// Twenty decisions the other way, one per item, all by the owner on a
	// trusted author's items of one kind: the smallest sample. In observe
	// mode nothing moves; in on mode the kind takes its one step towards
	// caution, its advice reaches the kick, and the change is stored for
	// the owner to put back.
	observe := selfTuningTestServer(t, "")
	for i := 1; i <= kindtuning.MinSample; i++ {
		selfTuningFeedCase(t, observe, 100+i)
	}
	if got := observe.kindTuning().Posture(kindtuning.Kind{
		Type: "change", Ask: "CI is red", Repo: "testorg/testrepo", AuthorTrust: "trusted", Size: "S", Area: "code",
	}); got != kindtuning.PostureStandard {
		t.Fatalf("observe mode moved a posture to %q", got)
	}
	if section := observe.reviewerLaneSelfTuningSections(); section != "" {
		t.Fatalf("observe mode sent self-tuning sections: %q", section)
	}
	// The page still shows what the bounds would move (observe evidence).
	rec := doOwnerGet(observe, "/api/adjudicator/self-tuning")
	var body struct {
		Thresholds struct {
			Pending []kindtuning.Change `json:"pending"`
		} `json:"thresholds"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Thresholds.Pending) != 1 {
		t.Fatalf("observe evidence: err=%v pending=%+v", err, body.Thresholds.Pending)
	}

	on := selfTuningTestServer(t, "on")
	for i := 1; i <= kindtuning.MinSample; i++ {
		selfTuningFeedCase(t, on, 100+i)
	}
	kind := kindtuning.Kind{Type: "change", Ask: "CI is red", Repo: "testorg/testrepo", AuthorTrust: "trusted", Size: "S", Area: "code"}
	if got := on.kindTuning().Posture(kind); got != kindtuning.PostureCautious {
		t.Fatalf("on mode left the posture at %q, want cautious", got)
	}
	section := on.reviewerLaneSelfTuningSections()
	if section == "" {
		t.Fatal("a tuned kind's advice did not reach the kick sections")
	}
	if !strings.Contains(section, "needs-owner") || !strings.Contains(section, "KIND ADVICE") {
		t.Fatalf("the kick sections = %q", section)
	}
	// The one call that puts it back.
	history := on.kindTuning().History()
	if len(history) != 1 {
		t.Fatalf("history = %d changes, want 1", len(history))
	}
	if rec := doPost(on, "/api/adjudicator/self-tuning/thresholds/"+history[0].ID+"/revert", nil); rec.Code != http.StatusOK {
		t.Fatalf("revert: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := on.kindTuning().Posture(kind); got != kindtuning.PostureStandard {
		t.Fatalf("after the revert the posture = %q", got)
	}
	if rec := doPost(on, "/api/adjudicator/self-tuning/thresholds/"+history[0].ID+"/revert", nil); rec.Code != http.StatusConflict {
		t.Fatalf("revert twice: code=%d", rec.Code)
	}
	if rec := doPost(on, "/api/adjudicator/self-tuning/thresholds/kt-none/revert", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("revert an unknown change: code=%d", rec.Code)
	}

	// Off: the feed does not even scan.
	off := selfTuningTestServer(t, "off")
	for i := 1; i <= kindtuning.MinSample; i++ {
		selfTuningFeedCase(t, off, 100+i)
	}
	if got := off.kindTuning().Snapshot(); len(got) != 0 {
		t.Fatalf("off mode recorded %d postures", len(got))
	}
}

func TestSelfTuningExamplesFeedFailsClosedWithoutATrialRunner(t *testing.T) {
	// Enough decided cases for a candidate set and the held-out split, but
	// no trial runner installed: the set is never tried, so it never goes
	// live, and the result is stored and shown on the owner's page.
	s := selfTuningTestServer(t, "on")
	// Enough decided cases that the held-out hash keeps at least its
	// thirty, and the example pools are full.
	selfTuningFeedCases(t, s, 160, 200)
	s.noteSelfTuningDecision()
	eval := s.caseExamples().LastEvaluation()
	if eval == nil {
		t.Fatal("the example set was never evaluated")
	}
	if eval.Tried || eval.Passed {
		t.Fatalf("a set went live with no trial runner: %+v", eval)
	}
	if live := s.caseExamples().Live(); len(live) != 0 {
		t.Fatalf("an untried set went live with %d examples", len(live))
	}
	if section := s.reviewerLaneSelfTuningSections(); strings.Contains(section, "PAST CASES") {
		t.Fatalf("an untried set reached the kick: %q", section)
	}
	// With a runner installed (the seam), the same feed promotes a set that
	// does better on the held-out cases.
	old := selfTuningTrialFunc
	selfTuningTrialFunc = func(examples []caseexamples.Example, held []caseexamples.Case) []string {
		out := make([]string, len(held))
		for i := range held {
			if len(examples) > 0 {
				out[i] = held[i].Decision
			} else {
				out[i] = held[i].Recommendation
			}
		}
		return out
	}
	t.Cleanup(func() { selfTuningTrialFunc = old })
	// The weekly refresh already ran inside the rotation; run one directly
	// past it, the way the next week's decision would.
	cases := s.selfTuningExampleCases(s.adjudicatorTrack().DecidedCases(time.Now().Add(-kindtuning.Window)))
	promoted, err := s.caseExamples().Evaluate(time.Now().Add(caseexamples.Rotation), cases, selfTuningTargetKind(s), selfTuningTrialFunc)
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	if !promoted.Passed || len(s.caseExamples().Live()) == 0 {
		t.Fatalf("a better set did not go live: %+v", promoted)
	}
	section := s.reviewerLaneSelfTuningSections()
	if !strings.Contains(section, "PAST CASES") || !strings.Contains(section, "overridden") {
		t.Fatalf("the live set did not reach the kick sections: %q", section)
	}
	// The one call that puts it back.
	history := s.caseExamples().History()
	if len(history) != 1 {
		t.Fatalf("history = %d changes, want 1", len(history))
	}
	if rec := doPost(s, "/api/adjudicator/self-tuning/examples/"+history[0].ID+"/revert", nil); rec.Code != http.StatusOK {
		t.Fatalf("revert: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if live := s.caseExamples().Live(); len(live) != 0 {
		t.Fatalf("the revert left %d examples live", len(live))
	}
}

func TestSelfTuningFeedOnlyCountsTheOwnersDecisions(t *testing.T) {
	// The same twenty decisions by a login that is neither the owner nor a
	// trusted reporter teach nothing, however many there are.
	s := selfTuningTestServer(t, "on")
	track := s.adjudicatorTrack()
	now := time.Now().UTC()
	for i := 1; i <= kindtuning.MinSample; i++ {
		id := itoa(300 + i)
		rec := adjudication.Record{Repo: "testorg/testrepo", ID: id, Type: adjudication.TypeChange,
			Recommendation: adjudication.Hold, Reason: "the checks are red", Revision: "rev-" + id, At: now}
		if err := track.Recommended(rec, selfTuningFeedKind("author-"+id)); err != nil {
			t.Fatalf("recommended: %v", err)
		}
		if err := track.Decided("testorg/testrepo", id, adjudication.Outcome{
			By: "anyone", Decision: operatorActionApprove, Means: adjudication.Approve, At: now}); err != nil {
			t.Fatalf("decided: %v", err)
		}
	}
	s.noteSelfTuningDecision()
	if got := s.kindTuning().Snapshot(); len(got) != 0 {
		t.Fatalf("an untrusted person's decisions taught %d postures", len(got))
	}
	// The same gate holds for past cases: none of anyone's decisions may
	// become an example, so the owner's page offers no candidate set.
	rec := doOwnerGet(s, "/api/adjudicator/self-tuning")
	var body struct {
		Examples struct {
			Candidate []caseexamples.Example `json:"candidate"`
		} `json:"examples"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Examples.Candidate) != 0 {
		t.Fatalf("an untrusted person's decisions offered %d example candidates", len(body.Examples.Candidate))
	}
}
