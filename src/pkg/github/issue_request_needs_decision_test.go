package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stageengine/stageenginetest"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// needsDecisionFilter is an IssueAdmitter that names a configured
// needs-decision label, standing in for config.IssueFilterConfig.
type needsDecisionFilter struct{ label string }

func (needsDecisionFilter) Admits([]string) bool         { return true }
func (f needsDecisionFilter) NeedsDecisionLabel() string { return f.label }

// issueCreatePayload is what one POST /issues carried.
type issueCreatePayload struct {
	Labels []string `json:"labels"`
	Body   string   `json:"body"`
}

// newIssueCreateLabelServer mocks the create path and records the labels and
// body sent with each POST /issues.
func newIssueCreateLabelServer(t *testing.T, mu *sync.Mutex, got *[]issueCreatePayload) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/labels/"):
			_, _ = io.WriteString(w, `{"name":"x"}`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/labels"):
			_, _ = io.WriteString(w, `{"name":"x"}`)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/issues"):
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/issues"):
			var body issueCreatePayload
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			*got = append(*got, body)
			mu.Unlock()
			_, _ = io.WriteString(w, `{"id":990099,"number":99,"html_url":"https://github.example/o/r/issues/99"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func runNeedsDecisionCreate(t *testing.T, filter IssueAdmitter, req IssueRequest) []string {
	t.Helper()
	return runNeedsDecisionCreatePayload(t, filter, req).Labels
}

func runNeedsDecisionCreatePayload(t *testing.T, filter IssueAdmitter, req IssueRequest) issueCreatePayload {
	t.Helper()
	var mu sync.Mutex
	var got []issueCreatePayload
	srv := newIssueCreateLabelServer(t, &mu, &got)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	c.SetAgentIssueDecisionPolicy("escalate")
	if filter != nil {
		c.SetIssueFilter(filter)
	}
	dir := withIssueDir(t)
	if _, err := WriteIssueRequest(dir, req); err != nil {
		t.Fatal(err)
	}
	c.ProcessIssueRequestsOnce(context.Background())
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("expected 1 issue create, got %d", len(got))
	}
	return got[0]
}

func hasLabelFold(labels []string, want string) bool {
	for _, l := range labels {
		if strings.EqualFold(l, want) {
			return true
		}
	}
	return false
}

// needs_decision=true makes the relay apply the configured needs-decision
// label itself, even though the agent did not name it (#11215).
func TestIssueRequestWatcher_NeedsDecisionAppliesConfiguredLabel(t *testing.T) {
	labels := runNeedsDecisionCreate(t, needsDecisionFilter{label: "owner-call"}, IssueRequest{
		Repo: "o/r", Title: "[architect] Pick A or B", Body: "the maintainer picks A or B",
		Labels: []string{"agent/architect"}, Agent: "architect", NeedsDecision: true,
	})
	if !hasLabelFold(labels, "owner-call") {
		t.Errorf("configured needs-decision label not applied; create labels = %v", labels)
	}
	if !hasLabelFold(labels, "agent/architect") {
		t.Errorf("agent author-kind label dropped; create labels = %v", labels)
	}
	if hasLabelFold(labels, issueNeedsDecisionLabel) {
		t.Errorf("default label applied although a different one is configured; create labels = %v", labels)
	}
}

// With no configured filter the built-in needs-decision label is used.
func TestIssueRequestWatcher_NeedsDecisionDefaultsLabel(t *testing.T) {
	labels := runNeedsDecisionCreate(t, nil, IssueRequest{
		Repo: "o/r", Title: "[architect] Pick A or B", Body: "the maintainer picks A or B",
		Agent: "architect", NeedsDecision: true,
	})
	if !hasLabelFold(labels, NeedsDecisionStageLabel) {
		t.Errorf("default needs-decision label not applied; create labels = %v", labels)
	}
}

// Without needs_decision the relay passes the agent's labels through as given.
func TestIssueRequestWatcher_NoNeedsDecisionLeavesLabels(t *testing.T) {
	got := runNeedsDecisionCreatePayload(t, needsDecisionFilter{label: "owner-call"}, IssueRequest{
		Repo: "o/r", Title: "[architect] Refactor X", Body: "plain finding — additional report details",
		Labels: []string{"agent/architect"}, Agent: "architect",
	})
	labels := got.Labels
	if hasLabelFold(labels, "owner-call") || hasLabelFold(labels, issueNeedsDecisionLabel) {
		t.Errorf("needs-decision label applied without the flag; create labels = %v", labels)
	}
	if strings.Contains(got.Body, unparkOwnerStepMarker) {
		t.Errorf("owner-step marker added without the flag; body = %q", got.Body)
	}
}

// A new issue filed with needs_decision carries the owner-step marker, so
// the "What to reply" notice offers `/hive done` on the issue path as well
// as the comment path (hivecommons/hive#12372).
func TestIssueRequestWatcher_NeedsDecisionIssueCarriesOwnerStepMarker(t *testing.T) {
	got := runNeedsDecisionCreatePayload(t, nil, IssueRequest{
		Repo: "o/r", Title: "[scanner] Enable the ruleset", Body: "Remaining step is yours: enable the ruleset in Settings.",
		Agent: "scanner", NeedsDecision: true,
	})
	if !strings.Contains(got.Body, unparkOwnerStepMarker) {
		t.Fatalf("issue filed with needs_decision must carry the owner-step marker; body = %q", got.Body)
	}
	if m := unparkMenuFromBody(got.Body); !m.ownerStep || !strings.Contains(m.bullets(), "`/hive done`") {
		t.Fatalf("the body-level marker must offer /hive done:\n%s", m.bullets())
	}
}

// An agent that both sets the flag and names the label gets it once.
func TestIssueRequestWatcher_NeedsDecisionDoesNotDuplicateLabel(t *testing.T) {
	labels := runNeedsDecisionCreate(t, nil, IssueRequest{
		Repo: "o/r", Title: "[quality] Pick A or B", Body: "the maintainer picks A or B",
		Labels: []string{"Needs-Decision"}, Agent: "quality", NeedsDecision: true,
	})
	n := 0
	for _, l := range labels {
		if strings.EqualFold(l, issueNeedsDecisionLabel) {
			n++
		}
	}
	if n != 1 {
		t.Errorf("needs-decision label applied %d times; create labels = %v", n, labels)
	}
}

// runNeedsDecisionComment processes one comment request and returns the
// GitHub writes it made, in order: "label:<name>" per label added and
// "comment" per comment posted.
func runNeedsDecisionComment(t *testing.T, filter IssueAdmitter, req IssueRequest) ([]string, IssueResponse) {
	t.Helper()
	return runNeedsDecisionCommentOn(t, filter, req, false, nil)
}

// runNeedsDecisionCommentOn is runNeedsDecisionComment with the target's
// kind (issue or PR) under test control and an optional client hook, so the
// lane allowlist can be narrowed before the request is processed.
func runNeedsDecisionCommentOn(t *testing.T, filter IssueAdmitter, req IssueRequest, targetIsPR bool, setup func(*Client)) ([]string, IssueResponse) {
	t.Helper()
	writes, _, resp := runNeedsDecisionCommentCapture(t, filter, req, targetIsPR, setup)
	return writes, resp
}

// runNeedsDecisionCommentCapture also returns the bodies of the comments
// posted, in order.
func runNeedsDecisionCommentCapture(t *testing.T, filter IssueAdmitter, req IssueRequest, targetIsPR bool, setup func(*Client)) ([]string, []string, IssueResponse) {
	t.Helper()
	var mu sync.Mutex
	var writes, bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/issues/") && !strings.Contains(r.URL.Path, "/labels") && !strings.HasSuffix(r.URL.Path, "/comments"):
			if targetIsPR {
				_, _ = io.WriteString(w, `{"number":1,"pull_request":{"url":"https://api.github.example/repos/o/r/pulls/1"}}`)
				return
			}
			_, _ = io.WriteString(w, `{"number":1}`)
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/labels/"):
			_, _ = io.WriteString(w, `{"name":"x"}`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/labels"):
			var body []string
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			for _, l := range body {
				writes = append(writes, "label:"+l)
			}
			mu.Unlock()
			_, _ = io.WriteString(w, `[{"name":"x"}]`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/comments"):
			var body struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			writes = append(writes, "comment")
			bodies = append(bodies, body.Body)
			mu.Unlock()
			_, _ = io.WriteString(w, `{"id":1}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	// Pin the park path like runNeedsDecisionCreatePayload does: the
	// resolve-policy downgrade has its own tests below.
	c.SetAgentIssueDecisionPolicy("escalate")
	if filter != nil {
		c.SetIssueFilter(filter)
	}
	if setup != nil {
		setup(c)
	}
	dir := withIssueDir(t)
	reqPath, err := WriteIssueRequest(dir, req)
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessIssueRequestsOnce(context.Background())
	mu.Lock()
	defer mu.Unlock()
	return append([]string(nil), writes...), append([]string(nil), bodies...), readIssueResultFile(t, reqPath)
}

// needs_decision on a comment parks the EXISTING issue with the configured
// needs-decision label before posting the comment, so a diagnosis that ends
// in an owner-only action reaches the owner's inbox (#12329).
func TestIssueRequestWatcher_CommentNeedsDecisionParksExistingIssue(t *testing.T) {
	writes, resp := runNeedsDecisionComment(t, needsDecisionFilter{label: "owner-call"}, IssueRequest{
		Kind: "comment", Repo: "o/r", Number: 102, Agent: "scanner", NeedsDecision: true,
		Body: "Agents do not edit repository settings; the owner runs: gh api --method PUT ...",
	})
	if got := strings.Join(writes, ","); got != "label:owner-call,label:stage/005-excluded,comment" {
		t.Fatalf("writes = %q, want the configured park label then the comment", got)
	}
	if !resp.OK || resp.Number != 102 {
		t.Fatalf("result = %+v, want ok on #102", resp)
	}
}

// With no configured filter the built-in needs-decision label is used, and a
// comment without the flag adds no label.
func TestIssueRequestWatcher_CommentNeedsDecisionDefaultsAndIsOptIn(t *testing.T) {
	writes, _ := runNeedsDecisionComment(t, nil, IssueRequest{
		Kind: "comment", Repo: "o/r", Number: 5, Agent: "scanner", Body: "owner step", NeedsDecision: true,
	})
	if got := strings.Join(writes, ","); got != "label:"+NeedsDecisionStageLabel+",comment" {
		t.Fatalf("writes = %q, want the default needs-decision label then the comment", got)
	}
	writes, _ = runNeedsDecisionComment(t, nil, IssueRequest{
		Kind: "comment", Repo: "o/r", Number: 5, Agent: "scanner", Body: "plain note",
	})
	if got := strings.Join(writes, ","); got != "comment" {
		t.Fatalf("writes = %q, want only the comment", got)
	}
}

// Parking applies a hive-controlled label, so a lane allowed to comment but
// not to label is refused before any GitHub write, and the refusal names the
// label op (#12334).
func TestIssueRequestWatcher_CommentNeedsDecisionRequiresLabelOp(t *testing.T) {
	writes, resp := runNeedsDecisionCommentOn(t, nil, IssueRequest{
		Kind: "comment", Repo: "o/r", Number: 7, Agent: "scanner", Body: "owner step", NeedsDecision: true,
	}, false, func(c *Client) {
		c.SetWriteAllowlistFunc(allowOnly("scanner", WriteOpComment))
	})
	if len(writes) != 0 {
		t.Fatalf("writes = %v, want none from a lane that may not label", writes)
	}
	if resp.OK || !strings.Contains(resp.Error, WriteOpLabel) {
		t.Fatalf("result = %+v, want a refusal naming %q", resp, WriteOpLabel)
	}
	// The plain comment from the same lane still goes through.
	writes, resp = runNeedsDecisionCommentOn(t, nil, IssueRequest{
		Kind: "comment", Repo: "o/r", Number: 7, Agent: "scanner", Body: "plain note",
	}, false, func(c *Client) {
		c.SetWriteAllowlistFunc(allowOnly("scanner", WriteOpComment))
	})
	if got := strings.Join(writes, ","); got != "comment" || !resp.OK {
		t.Fatalf("writes = %q ok=%v, want only the comment to succeed", got, resp.OK)
	}
}

// A lane holding both comment and label may park.
func TestIssueRequestWatcher_CommentNeedsDecisionAllowedWithLabelOp(t *testing.T) {
	writes, resp := runNeedsDecisionCommentOn(t, nil, IssueRequest{
		Kind: "comment", Repo: "o/r", Number: 7, Agent: "scanner", Body: "owner step", NeedsDecision: true,
	}, false, func(c *Client) {
		c.SetWriteAllowlistFunc(allowOnly("scanner", WriteOpComment, WriteOpLabel))
	})
	if got := strings.Join(writes, ","); got != "label:"+NeedsDecisionStageLabel+",comment" || !resp.OK {
		t.Fatalf("writes = %q ok=%v, want park then comment", got, resp.OK)
	}
}

// needs_decision on a comment parks issues only: a PR target is refused
// before any write, so the hard-suppress label never lands on a PR (#12334).
func TestIssueRequestWatcher_CommentNeedsDecisionRefusesPullRequest(t *testing.T) {
	writes, resp := runNeedsDecisionCommentOn(t, nil, IssueRequest{
		Kind: "comment", Repo: "o/r", Number: 9, Agent: "scanner", Body: "owner step", NeedsDecision: true,
	}, true, nil)
	if len(writes) != 0 {
		t.Fatalf("writes = %v, want none on a pull request", writes)
	}
	if resp.OK || !strings.Contains(resp.Error, "pull request") {
		t.Fatalf("result = %+v, want a refusal naming the pull request", resp)
	}
	// A plain comment on the same PR is unaffected.
	writes, resp = runNeedsDecisionCommentOn(t, nil, IssueRequest{
		Kind: "comment", Repo: "o/r", Number: 9, Agent: "scanner", Body: "plain note",
	}, true, nil)
	if got := strings.Join(writes, ","); got != "comment" || !resp.OK {
		t.Fatalf("writes = %q ok=%v, want only the comment to succeed", got, resp.OK)
	}
}

func TestIssueRequestWatcher_NeedsDecisionResolveDowngradesHiveEngineeringQuestion(t *testing.T) {
	labels := runNeedsDecisionCreateWithPolicy(t, nil, "resolve", IssueRequest{
		Repo: "o/r", Title: "[scanner] Which ADR gets renumbered?", Body: "Question: which ADR gets renumbered / use a v6-only ADR block",
		Labels: []string{"agent/scanner"}, Agent: "scanner", NeedsDecision: true,
	})
	if hasLabelFold(labels, NeedsDecisionStageLabel) {
		t.Fatalf("needs-decision label applied for non-risk engineering question; labels = %v", labels)
	}
	if !hasLabelFold(labels, "stage/010-actionable") {
		t.Fatalf("actionable stage not applied for downgraded question; labels = %v", labels)
	}
}

func TestIssueRequestWatcher_NeedsDecisionResolveEscalatesRiskQuestion(t *testing.T) {
	labels := runNeedsDecisionCreateWithPolicy(t, nil, "resolve", IssueRequest{
		Repo: "o/r", Title: "[scanner] Rotate deploy key", Body: "Risk: credentials/secrets/owner-only infrastructure\nQuestion: rotate the deploy key",
		Labels: []string{"agent/scanner"}, Agent: "scanner", NeedsDecision: true,
	})
	if !hasLabelFold(labels, NeedsDecisionStageLabel) {
		t.Fatalf("needs-decision label not applied for risk question; labels = %v", labels)
	}
}

func TestIssueRequestWatcher_NeedsDecisionHumanOriginUnaffected(t *testing.T) {
	labels := runNeedsDecisionCreateWithPolicy(t, nil, "resolve", IssueRequest{
		Repo: "o/r", Title: "Human asks", Body: "Question: pick A or B",
		Labels: []string{"origin/dashboard"}, NeedsDecision: true,
	})
	if !hasLabelFold(labels, NeedsDecisionStageLabel) {
		t.Fatalf("human-origin request should still park; labels = %v", labels)
	}
}

// `comment --needs-decision` is the recommended route for an existing issue,
// so it runs the same agent_issue_decision_policy gate as the issue and
// label paths: under `resolve` a non-risk Hive engineering question is not
// parked, the comment records the decision and omits the owner-step marker.
func TestIssueRequestWatcher_CommentNeedsDecisionResolveDowngradesEngineeringQuestion(t *testing.T) {
	writes, bodies, resp := runNeedsDecisionCommentCapture(t, nil, IssueRequest{
		Kind: "comment", Repo: "o/r", Number: 31, Agent: "scanner", NeedsDecision: true,
		Body: "Question: which ADR gets renumbered / use a v6-only ADR block",
	}, false, func(c *Client) { c.SetAgentIssueDecisionPolicy("resolve") })
	if got := strings.Join(writes, ","); got != "comment" {
		t.Fatalf("writes = %q, want only the comment (no park label) for a downgraded question", got)
	}
	if !resp.OK || resp.Number != 31 {
		t.Fatalf("result = %+v, want ok on #31", resp)
	}
	if len(bodies) != 1 {
		t.Fatalf("bodies = %v, want exactly one comment", bodies)
	}
	if strings.Contains(bodies[0], unparkOwnerStepMarker) {
		t.Fatalf("owner-step marker must be withheld when the park is downgraded; body = %q", bodies[0])
	}
	if !strings.Contains(bodies[0], "Decision taken by hive:") {
		t.Fatalf("downgraded comment must record the decision; body = %q", bodies[0])
	}
}

// A risk question still parks under `resolve`, with the marker intact.
func TestIssueRequestWatcher_CommentNeedsDecisionResolveEscalatesRiskQuestion(t *testing.T) {
	writes, bodies, resp := runNeedsDecisionCommentCapture(t, nil, IssueRequest{
		Kind: "comment", Repo: "o/r", Number: 32, Agent: "scanner", NeedsDecision: true,
		Body: "Risk: credentials/secrets/owner-only infrastructure\nQuestion: rotate the deploy key",
	}, false, func(c *Client) { c.SetAgentIssueDecisionPolicy("resolve") })
	if got := strings.Join(writes, ","); got != "label:"+NeedsDecisionStageLabel+",comment" || !resp.OK {
		t.Fatalf("writes = %q ok=%v, want park then comment for a risk question", got, resp.OK)
	}
	if len(bodies) != 1 || !strings.Contains(bodies[0], unparkOwnerStepMarker) {
		t.Fatalf("risk park must keep the owner-step marker; bodies = %v", bodies)
	}
}

func runNeedsDecisionCreateWithPolicy(t *testing.T, filter IssueAdmitter, policy string, req IssueRequest) []string {
	t.Helper()
	var mu sync.Mutex
	var got []issueCreatePayload
	srv := newIssueCreateLabelServer(t, &mu, &got)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	c.SetAgentIssueDecisionPolicy(policy)
	if filter != nil {
		c.SetIssueFilter(filter)
	}
	dir := withIssueDir(t)
	if _, err := WriteIssueRequest(dir, req); err != nil {
		t.Fatal(err)
	}
	c.ProcessIssueRequestsOnce(context.Background())
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("expected 1 issue create, got %d", len(got))
	}
	return got[0].Labels
}

const neutralDecisionText = "Agents do not edit repository settings; the owner runs: gh api --method PUT repos/o/r/branches/main/protection"

func TestIssueRequestWatcher_NeedsDecisionResolveParksUnclassifiedQuestion(t *testing.T) {
	labels := runNeedsDecisionCreateWithPolicy(t, nil, "resolve", IssueRequest{
		Repo: "o/r", Title: "[scanner] Repository settings change", Body: neutralDecisionText,
		Labels: []string{"agent/scanner"}, Agent: "scanner", NeedsDecision: true,
	})
	if !hasLabelFold(labels, NeedsDecisionStageLabel) {
		t.Fatalf("needs-decision label not applied for unclassified question; labels = %v", labels)
	}
	if hasLabelFold(labels, "stage/010-actionable") {
		t.Fatalf("unclassified question was downgraded; labels = %v", labels)
	}
}

// The incident of hivecommons/hive#27125: a --needs-decision comment on an
// issue a person already decided (needs-human next to approved-direction, no
// recorded un-park reply on the timeline) asks for a decision the deriver
// answers with stage/005-excluded — "decided; remaining work held for a
// person" — not 045. The park verification must accept the engine's answer:
// it is a fact about the issue's labels, so retrying the request can never
// produce 045, and the relay retried the same comment until it timed out.
func TestIssueRequestWatcher_CommentParkAcceptsExcludedStage(t *testing.T) {
	var mu sync.Mutex
	var comments []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/issues/5"):
			_, _ = io.WriteString(w, `{"number":5,"state":"open","title":"ship a winget package for Windows","user":{"login":"hive[bot]"},"labels":[{"name":"needs-human"},{"name":"approved-direction"},{"name":"stage/005-excluded"}]}`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/issues/5/comments"):
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/issues/5/comments"):
			var payload struct{ Body string }
			_ = json.NewDecoder(r.Body).Decode(&payload)
			mu.Lock()
			comments = append(comments, payload.Body)
			mu.Unlock()
			_, _ = io.WriteString(w, `{"id":1}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	c.SetAgentIssueDecisionPolicy("escalate")
	dir := withIssueDir(t)
	reqPath, err := WriteIssueRequest(dir, IssueRequest{
		Kind: "comment", Repo: "o/r", Number: 5, Agent: "scanner", NeedsDecision: true,
		Body: "The winget submission is filed and waits on a maintainer merge.\n\nOption A: merge the submission\nOption B: close it as abandoned",
	})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessIssueRequestsOnce(context.Background())

	resp := readIssueResultFile(t, reqPath)
	if !resp.OK {
		t.Fatalf("comment park on an issue the deriver keeps at 005-excluded must complete, not retry forever: %+v", resp)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(comments) != 1 {
		t.Fatalf("comments posted = %d, want the ask posted once", len(comments))
	}
	if _, statErr := os.Stat(reqPath); !os.IsNotExist(statErr) {
		t.Fatal("a completed park should be consumed")
	}
}

// The same comment on an issue whose decision Hive itself recorded is
// refused with the label path's guidance instead of parking: re-parking an
// issue on a decision that has been given re-opens the decision inbox for a
// question already answered (hivecommons/hive#27125's shape; the label path
// has refused it since hivecommons/hive#12680).
func TestIssueRequestWatcher_CommentRefusesReparkOnRecordedDecision(t *testing.T) {
	const decision = "Proceed with the winget submission once the release workflow has attached the MSI"
	reply := unparkWireComment{
		ID: 902, Body: fmt.Sprintf("%s%d -->\n%s", unparkReplyMarkerPrefix, 31, renderUnparkAcceptedReplyKeeping("owner", decision, nil, true, unparkNeedsHumanOutcome{applier: stageengine.NeedsHumanApplierPerson, actor: "owner"})),
		User: wireUser{Login: "hive[bot]"}, CreatedAt: unparkOld(), UpdatedAt: unparkOld(),
	}
	issue := parkedIssue(422, humanComment(31, "owner", "/hive decision "+decision), reply)
	issue.Labels = []wireLabel{{Name: issueNeedsHumanLabel}, {Name: HumanAckLabel}, {Name: stagelabels.Excluded.Label()}}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, nil)
	c := newTestClient(t, server, "org", []string{"repo"})
	c.issueAuthz = func(agent string, uid int, kind string) error { return nil }
	c.SetAgentIssueDecisionPolicy("escalate")
	sink := &stageenginetest.Recorder{}
	c.SetStageFactSink(sink)
	dir := withIssueDir(t)

	reqPath, err := WriteIssueRequest(dir, IssueRequest{
		Kind: "comment", Repo: "org/repo", Number: 422, Agent: "scanner", NeedsDecision: true,
		Body: "The winget submission is filed and waits on a maintainer merge.",
	})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessIssueRequestsOnce(context.Background())

	resp := readIssueResultFile(t, reqPath)
	if resp.OK {
		t.Fatalf("re-park on a recorded decision must be refused: %+v", resp)
	}
	for _, want := range []string{"already decided", decision, "`needs-human`", "/unclaim"} {
		if !strings.Contains(resp.Error, want) {
			t.Fatalf("refusal %q should mention %q", resp.Error, want)
		}
	}
	if len(sink.All()) != 0 || len(rec.posted[422]) != 0 {
		t.Fatalf("facts = %+v posted = %v, want nothing written", sink.All(), rec.posted[422])
	}
	if _, statErr := os.Stat(reqPath + ".denied"); statErr != nil {
		t.Fatalf("request should be moved to .denied: %v", statErr)
	}
}
