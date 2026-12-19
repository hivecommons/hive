package github

import (
	"strconv"
	"strings"
	"testing"
)

// captureFoldAudits records every agent_issue_folded row c delivers.
func captureFoldAudits(c *Client) *[]AuditRecord {
	var folds []AuditRecord
	c.SetAttributionHooks(AttributionHooks{AuditRecord: func(r AuditRecord) {
		if r.Action == AuditActionAgentIssueFolded {
			folds = append(folds, r)
		}
	}})
	return &folds
}

// hivecommons/hive#24287: a fold into a human-filed twin writes exactly one
// agent_issue_folded row naming the twin, the folded title and the reason,
// and counts once. The reworded re-file finds the marker already on the twin,
// writes no comment, and so records no second row and no second count.
func TestIssueRequestWatcher_FoldAuditedOncePerTwin(t *testing.T) {
	wantReason := map[string]string{"file set": "file_set", "canonical subject": "subject"}
	for _, tc := range humanTwinRefiles {
		t.Run(tc.name, func(t *testing.T) {
			m := &consolidationMock{}
			srv := consolidationMockServer(t, []openTwin{tc.open}, m)
			defer srv.Close()
			c := issueTestClient(t, srv.URL)
			c.appBotLogin = testBot
			folds := captureFoldAudits(c)
			dir := withIssueDir(t)
			base := IssueFoldCount()

			for i, req := range tc.requests {
				if _, res := fileRequest(t, c, dir, req); !res.Consolidated || res.Number != 415 {
					t.Fatalf("request %d: result = %+v, want consolidated into #415", i+1, res)
				}
				if len(*folds) != 1 || IssueFoldCount()-base != 1 {
					t.Fatalf("after request %d: %d fold rows, count %d; want exactly 1 of each", i+1, len(*folds), IssueFoldCount()-base)
				}
			}
			if len(m.commentedOn) != 1 || !strings.Contains(m.commentBodies[0], hiveFindingFoldedMarker) {
				t.Fatalf("comments=%v, want the one marker comment on #415 unchanged", m.commentedOn)
			}
			rec := (*folds)[0]
			if rec.Target != 415 || rec.Repo != "o/r" || rec.Agent != "scanner" {
				t.Errorf("fold row = %+v, want target #415 in o/r by scanner", rec)
			}
			for _, want := range []string{
				"number=415",
				"folded_title=" + strconv.Quote(tc.requests[0].Title),
				"reason=" + wantReason[tc.name] + ",",
			} {
				if !strings.Contains(rec.Detail, want) {
					t.Errorf("fold row detail lacks %q: %s", want, rec.Detail)
				}
			}
		})
	}
}

// A bot-filed file-set twin takes a comment per reworded re-file (#9376), so
// each of those folds is its own audit row and count.
func TestIssueRequestWatcher_BotTwinFoldAuditedPerRefile(t *testing.T) {
	m := &consolidationMock{}
	srv := consolidationMockServer(t, []openTwin{
		{number: 41, author: testBot, title: "[scanner] a in x.go", body: "pkg/x.go:3"},
	}, m)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	c.appBotLogin = testBot
	folds := captureFoldAudits(c)
	dir := withIssueDir(t)
	base := IssueFoldCount()

	for _, req := range []IssueRequest{
		{Repo: "o/r", Agent: "scanner", Title: "[scanner] b in x.go", Body: "pkg/x.go:9 — additional report details"},
		{Repo: "o/r", Agent: "scanner", Title: "[scanner] c in x.go", Body: "pkg/x.go:20 — additional report details"},
	} {
		fileRequest(t, c, dir, req)
	}
	if len(m.commentedOn) != 2 || len(*folds) != 2 || IssueFoldCount()-base != 2 {
		t.Fatalf("comments=%v fold rows=%d count=%d, want 2 of each", m.commentedOn, len(*folds), IssueFoldCount()-base)
	}
	for _, rec := range *folds {
		if rec.Target != 41 || !strings.Contains(rec.Detail, "reason=file_set") {
			t.Errorf("fold row = %+v, want target #41 reason=file_set", rec)
		}
	}
}

// A genuine create is not a fold: no row, no count.
func TestIssueRequestWatcher_CreateIsNotAFold(t *testing.T) {
	m := &consolidationMock{}
	srv := consolidationMockServer(t, nil, m)
	defer srv.Close()
	c := issueTestClient(t, srv.URL)
	c.appBotLogin = testBot
	folds := captureFoldAudits(c)
	base := IssueFoldCount()

	_, res := fileRequest(t, c, withIssueDir(t), IssueRequest{
		Repo: "o/r", Agent: "scanner", Title: "[scanner] bug in x.go", Body: "pkg/x.go:3 — additional report details",
	})
	if m.created != 1 || res.Consolidated || len(*folds) != 0 || IssueFoldCount()-base != 0 {
		t.Fatalf("created=%d result=%+v fold rows=%d count=%d, want a plain create with no fold", m.created, res, len(*folds), IssueFoldCount()-base)
	}
}

// hivecommons/hive#25157: /api/status reads the fold count without the
// watcher's client (the relay supervisor runs the watcher on a client it
// rebuilds), so a fold on one Client must show in the process-wide count
// that another Client's reader sees.
func TestIssueFoldCount_ProcessWideAcrossClients(t *testing.T) {
	m := &consolidationMock{}
	srv := consolidationMockServer(t, []openTwin{
		{number: 41, author: testBot, title: "[scanner] a in x.go", body: "pkg/x.go:3"},
	}, m)
	defer srv.Close()
	watcherClient := issueTestClient(t, srv.URL)
	watcherClient.appBotLogin = testBot
	captureFoldAudits(watcherClient)
	base := IssueFoldCount()

	fileRequest(t, watcherClient, withIssueDir(t), IssueRequest{
		Repo: "o/r", Agent: "scanner", Title: "[scanner] b in x.go", Body: "pkg/x.go:9 — additional report details",
	})
	if got := IssueFoldCount() - base; got != 1 {
		t.Fatalf("process-wide fold count advanced by %d after one fold on the watcher's client, want 1", got)
	}
}
