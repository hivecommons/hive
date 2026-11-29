package github

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/issuetier"
)

const floorTierBareDraft = "The relay retries forever. Please make it stop."

const floorTierCompleteDraft = `## Current behaviour

The relay retries forever when the repo is archived.

## Steps

1. In pkg/github/issue_request_watcher.go:384 treat a 410 as terminal.

## Tests

Add a case to pkg/github/issue_request_watcher_test.go and run the package tests.

## Out of scope

Retry tuning for other status codes.
`

type floorTierHarness struct {
	c      *Client
	dir    string
	bodies *[]string
	audits *[]AuditRecord
	cfg    *config.Config
}

func newFloorTierHarness(t *testing.T, on bool) floorTierHarness {
	t.Helper()
	var bodies []string
	srv := newPriorArtIssueMockServer(t, &bodies)
	t.Cleanup(srv.Close)
	h := floorTierHarnessFor(t, srv.URL, on)
	h.bodies = &bodies
	return h
}

// floorTierHarnessFor wires a relay client on srvURL with the switch set.
func floorTierHarnessFor(t *testing.T, srvURL string, on bool) floorTierHarness {
	t.Helper()
	c := issueTestClient(t, srvURL)
	dir := withIssueDir(t)
	cfg := &config.Config{Issues: config.IssuesConfig{WriteForFloorTier: on}}
	c.SetIssueTierResolver(issuetier.New(issuetier.Options{Config: func() *config.Config { return cfg }}))
	var audits []AuditRecord
	c.SetAttributionAuditRecord(func(rec AuditRecord) {
		if strings.HasPrefix(rec.Action, "agent_issue_floor_tier_") {
			audits = append(audits, rec)
		}
	})
	return floorTierHarness{c: c, dir: dir, bodies: &[]string{}, audits: &audits, cfg: cfg}
}

func (h floorTierHarness) file(t *testing.T, req IssueRequest) IssueResponse {
	t.Helper()
	reqPath, err := WriteIssueRequest(h.dir, req)
	if err != nil {
		t.Fatal(err)
	}
	h.c.ProcessIssueRequestsOnce(context.Background())
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Fatalf("request file should be consumed")
	}
	b, err := os.ReadFile(strings.TrimSuffix(reqPath, ".json") + ".result.json")
	if err != nil {
		t.Fatalf("result file missing: %v", err)
	}
	var res IssueResponse
	if err := json.Unmarshal(b, &res); err != nil {
		t.Fatal(err)
	}
	return res
}

const floorTierNote = "Missing for a weaker model"

// With the switch off the relay files a bare draft exactly as before: no
// marker, no note.
func TestFloorTierOffFilesUnchanged(t *testing.T) {
	h := newFloorTierHarness(t, false)
	res := h.file(t, IssueRequest{Repo: "o/r", Title: "[scanner] Relay retries forever", Body: floorTierBareDraft, Agent: "scanner"})
	if !res.OK || len(*h.bodies) != 1 {
		t.Fatalf("switch off: OK=%v creates=%d (%+v)", res.OK, len(*h.bodies), res)
	}
	body := (*h.bodies)[0]
	if strings.Contains(body, "hive:written-for-tier") || strings.Contains(body, floorTierNote) {
		t.Fatalf("switch off must not touch the body:\n%s", body)
	}
}

// With the switch on a bare agent-written work item is still FILED, with a
// note naming the missing parts and the tier marker, and the note is
// audited. The relay never refuses it.
func TestFloorTierBareDraftIsFiledWithTheNote(t *testing.T) {
	h := newFloorTierHarness(t, true)
	res := h.file(t, IssueRequest{Repo: "o/r", Title: "[scanner] Relay retries forever", Body: floorTierBareDraft, Agent: "scanner"})
	if !res.OK || res.Error != "" || len(*h.bodies) != 1 {
		t.Fatalf("bare draft: OK=%v error=%q creates=%d, want filed", res.OK, res.Error, len(*h.bodies))
	}
	body := (*h.bodies)[0]
	if !strings.Contains(body, floorTierBareDraft) {
		t.Fatalf("the draft text was lost:\n%s", body)
	}
	if !strings.Contains(body, "_Missing for a weaker model: file references, tests, out of scope._") {
		t.Fatalf("the note is missing or wrong:\n%s", body)
	}
	if tier, lane, ok := issuetier.ParseMarker(body); !ok || tier.String() != "T3" || lane != "scanner" {
		t.Fatalf("marker = %s, %q, %v in:\n%s", tier, lane, ok, body)
	}
	a := *h.audits
	if len(a) != 1 || a[0].Action != AuditActionAgentIssueFloorTierIncomplete || a[0].Agent != "scanner" || a[0].Target != 99 {
		t.Fatalf("audits = %+v", a)
	}
}

// A complete draft is filed with the marker and without the note.
func TestFloorTierCompleteDraftIsFiledWithoutTheNote(t *testing.T) {
	h := newFloorTierHarness(t, true)
	res := h.file(t, IssueRequest{Repo: "o/r", Title: "[scanner] Relay retries forever", Body: floorTierCompleteDraft, Agent: "scanner"})
	if !res.OK || len(*h.bodies) != 1 {
		t.Fatalf("complete draft: OK=%v creates=%d (%+v)", res.OK, len(*h.bodies), res)
	}
	body := (*h.bodies)[0]
	if strings.Contains(body, floorTierNote) {
		t.Fatalf("a complete draft must not get the note:\n%s", body)
	}
	if tier, lane, ok := issuetier.ParseMarker(body); !ok || tier.String() != "T3" || lane != "scanner" {
		t.Fatalf("marker = %s, %q, %v", tier, lane, ok)
	}
	if len(*h.audits) != 0 {
		t.Fatalf("a complete draft is not audited as incomplete: %+v", *h.audits)
	}
}

// Security, roadmap, RFC, epic and high-severity work is not mechanical
// code work: filed with the marker, never with the note.
func TestFloorTierExemptLabelsGetNoNote(t *testing.T) {
	for _, label := range []string{"security", "kind/security", "roadmap", "rfc", "epic", "severity/critical", "severity:high"} {
		t.Run(label, func(t *testing.T) {
			h := newFloorTierHarness(t, true)
			res := h.file(t, IssueRequest{Repo: "o/r", Title: "[sec-check] Token in logs", Body: floorTierBareDraft, Labels: []string{label}, Agent: "sec-check"})
			if !res.OK || len(*h.bodies) != 1 {
				t.Fatalf("OK=%v creates=%d (%+v)", res.OK, len(*h.bodies), res)
			}
			body := (*h.bodies)[0]
			if strings.Contains(body, floorTierNote) {
				t.Fatalf("label %s must exempt the issue from the note:\n%s", label, body)
			}
			if _, _, ok := issuetier.ParseMarker(body); !ok {
				t.Fatal("an exempt work item still records its tier")
			}
			if len(*h.audits) != 0 {
				t.Fatalf("audits = %+v", *h.audits)
			}
		})
	}
	for _, label := range []string{"bug", "severity/low", "securityish", "docs/rfc-notes"} {
		if floorTierNoteExempt([]string{label}) {
			t.Errorf("label %q must not exempt an issue", label)
		}
	}
}

// An exact-title twin is reused, not created: nothing is created, and no
// note is audited, because the note belongs to a genuinely new issue only.
func TestFloorTierNoNoteWhenNoNewIssueIsCreated(t *testing.T) {
	var created, commented int
	srv := newIssueMockServer(t, "[scanner] Relay retries forever", &created, nil, &commented)
	t.Cleanup(srv.Close)
	h := floorTierHarnessFor(t, srv.URL, true)
	res := h.file(t, IssueRequest{Repo: "o/r", Title: "[scanner] Relay retries forever", Body: floorTierBareDraft, Agent: "scanner"})
	if !res.OK || !res.AlreadyExisted || created != 0 {
		t.Fatalf("exact-title twin: OK=%v existed=%v created=%d (%+v)", res.OK, res.AlreadyExisted, created, res)
	}
	if len(*h.audits) != 0 {
		t.Fatalf("no new issue, so no incomplete audit: %+v", *h.audits)
	}
}

// NewIssueBody runs only on the create itself: the hook sees the final body
// and its output is what GitHub receives.
func TestCreateIssueAppliesNewIssueBodyOnlyOnCreate(t *testing.T) {
	var bodies []string
	srv := newPriorArtIssueMockServer(t, &bodies)
	t.Cleanup(srv.Close)
	c := issueTestClient(t, srv.URL)
	calls := 0
	_, err := c.createIssue(context.Background(), CreateIssueRequest{Repo: "o/r", Title: "x", Body: "body", Origin: "scanner",
		NewIssueBody: func(b string) string { calls++; return b + "\n\nadded" }})
	if err != nil || calls != 1 || len(bodies) != 1 || !strings.HasSuffix(bodies[0], "added") {
		t.Fatalf("err=%v calls=%d bodies=%q", err, calls, bodies)
	}
}

// Trackers are not contributor work items: filed with neither the marker
// nor the note.
func TestFloorTierIgnoresATracker(t *testing.T) {
	h := newFloorTierHarness(t, true)
	res := h.file(t, IssueRequest{Repo: "o/r", Title: "[scanner] Weekly report", Body: floorTierBareDraft, Labels: []string{"hive/tracking"}, Agent: "scanner"})
	if !res.OK || len(*h.bodies) != 1 {
		t.Fatalf("tracker: OK=%v creates=%d (%+v)", res.OK, len(*h.bodies), res)
	}
	if b := (*h.bodies)[0]; strings.Contains(b, "hive:written-for-tier") || strings.Contains(b, floorTierNote) {
		t.Fatal("a tracker is not a work item and gets no marker or note")
	}
}

// floorTierWorkItem is the scope: agent-written work items for contributors,
// and nothing a person, a decision question, a self-report, a tracker, an
// advisory or the agent's own claimed next step files.
func TestFloorTierWorkItemScope(t *testing.T) {
	base := IssueRequest{Kind: "issue", Repo: "o/r", Title: "[scanner] Fix it", Body: floorTierBareDraft, Agent: "scanner"}
	with := func(f func(*IssueRequest)) IssueRequest {
		r := base
		f(&r)
		return r
	}
	for _, tc := range []struct {
		name string
		req  IssueRequest
		want bool
	}{
		{"agent work item", base, true},
		{"decomposition child", with(func(r *IssueRequest) { r.Parent = 12 }), true},
		{"no agent (a person)", with(func(r *IssueRequest) { r.Agent = "" }), false},
		{"decision question", with(func(r *IssueRequest) { r.NeedsDecision = true }), false},
		{"owner step", with(func(r *IssueRequest) { r.NeedsDecision = true; r.OwnerStep = &IssueOwnerStep{} }), false},
		{"claimed by its filer", with(func(r *IssueRequest) { r.Claim = true }), false},
		{"tracker label", with(func(r *IssueRequest) { r.Labels = []string{"hive/tracking"} }), false},
		{"tracker marker", with(func(r *IssueRequest) { r.Body = "<!-- hive:tracking -->\nlog" }), false},
		{"self-report label", with(func(r *IssueRequest) { r.Labels = []string{"hive/selfreport"} }), false},
		{"self-report title", with(func(r *IssueRequest) { r.Title = "[selfreport] hive is sad" }), false},
		{"advisory", with(func(r *IssueRequest) { r.Body = "Some lane's note\nDecision required: no\n\nFYI only." }), false},
		{"a comment", with(func(r *IssueRequest) { r.Kind = "comment" }), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := floorTierWorkItem(tc.req); got != tc.want {
				t.Fatalf("floorTierWorkItem = %v, want %v", got, tc.want)
			}
		})
	}
}
