package github

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

// The merge-request relay never lands a PR parked on a person — `needs-human`
// or a needs-decision parking stage — however green it is and whoever its
// author is (hivecommons/hive#27116: a hive-authored PR wearing needs-human
// and stage/085-needs-decision was landed from a scanner's merge request
// because no relay gate read those labels). The labels are read live from the
// PR, so a park that landed after the governor wrote merge-eligible.json
// still refuses, and a park a person lifted admits the next request.

// runParkLabelMergeRequest serves a green PR whose payload carries labels and
// processes one merge request for o/r#42, returning the client, the request
// path and the refusal audits the run produced. merges counts PUT /merge.
func runParkLabelMergeRequest(t *testing.T, labels []string, merges *int) (*Client, string, []AuditRecord) {
	t.Helper()
	fixture := greenFixture()
	fixture.prLabels = labels
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fixture.serveCI(w, r) {
			return
		}
		if r.Method == "PUT" && strings.HasSuffix(r.URL.Path, "/merge") {
			*merges++
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"sha":"deadbeef","merged":true,"message":"Pull Request successfully merged"}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	c := testMergeClient(t, srv.URL)

	var mu sync.Mutex
	var audits []AuditRecord
	c.SetAttributionAuditRecord(func(rec AuditRecord) {
		mu.Lock()
		defer mu.Unlock()
		audits = append(audits, rec)
	})

	dir := t.TempDir()
	mergeRequestDirForTest = dir
	t.Cleanup(func() { mergeRequestDirForTest = "" })
	reqPath, err := WriteMergeRequest(dir, MergeRequest{Repo: "o/r", Number: 42, Agent: "scanner", ExpectSHA: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	c.ProcessMergeRequestsOnce(context.Background())
	mu.Lock()
	defer mu.Unlock()
	return c, reqPath, append([]AuditRecord(nil), audits...)
}

func TestMergeRequestWatcher_RefusesPersonParkedPR(t *testing.T) {
	for _, tc := range []struct {
		name   string
		labels []string
		want   string
	}{
		{
			name:   "needs-human parks the PR (the #27116 incident shape: hive-authored, green, approved)",
			labels: []string{"stage/090-ready", "needs-human", "stage/085-needs-decision"},
			want:   "label:needs-human parks this pull request on a person",
		},
		{
			name:   "stage/085-needs-decision alone parks the PR",
			labels: []string{"stage/085-needs-decision"},
			want:   "label:stage/085-needs-decision parks this pull request on a person",
		},
		{
			name:   "the issue-side stage/045 spelling parks the PR too",
			labels: []string{"stage/045-needs-decision"},
			want:   "label:stage/045-needs-decision parks this pull request on a person",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			merges := 0
			_, reqPath, audits := runParkLabelMergeRequest(t, tc.labels, &merges)

			if merges != 0 {
				t.Fatalf("merges = %d, want 0: a person-parked PR must never reach PUT /merge", merges)
			}
			resp := readMergeResult(t, reqPath)
			if resp.OK || !strings.Contains(resp.Error, tc.want) {
				t.Fatalf("result = %+v, want the park refusal surfaced to the requester", resp)
			}
			if _, err := os.Stat(reqPath + ".denied"); err != nil {
				t.Fatalf("a person's park is terminal; the request should be refused (.denied): %v", err)
			}
			var found bool
			for _, rec := range audits {
				if rec.Action != AuditActionMergeRequestRefused {
					continue
				}
				found = true
				if rec.Agent != "scanner" || rec.Repo != "o/r" || rec.Target != 42 || !strings.Contains(rec.Detail, "parks this pull request on a person") {
					t.Fatalf("audit record = %+v, want scanner o/r#42 with the park reason", rec)
				}
			}
			if !found {
				t.Fatalf("no %s audit record among %+v", AuditActionMergeRequestRefused, audits)
			}
		})
	}
}

// A park a person lifted (directly, or through /hive approve //hive decision,
// which remove the labels) no longer refuses: the gate reads the live labels,
// so the release takes effect on the very next request.
func TestMergeRequestWatcher_LiftedParkMerges(t *testing.T) {
	merges := 0
	_, reqPath, audits := runParkLabelMergeRequest(t, []string{"stage/090-ready"}, &merges)

	if merges != 1 {
		t.Fatalf("merges = %d, want 1: a PR no person parks must merge as before", merges)
	}
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Fatalf("successful merge should consume the request file: %v", err)
	}
	for _, rec := range audits {
		if rec.Action == AuditActionMergeRequestRefused {
			t.Fatalf("unexpected refusal audit: %+v", rec)
		}
	}
}
