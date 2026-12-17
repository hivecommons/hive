package dashboard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// seedNoPRRuns appends completed runs to the server's run log.
func seedNoPRRuns(t *testing.T, s *Server, user string, verdicts []string) {
	t.Helper()
	path := s.taskRunLogPathOrDefault()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for i, v := range verdicts {
		rec := TaskRunRecord{
			TS:       time.Now().UTC().Add(-time.Duration(i) * time.Minute).Format(time.RFC3339),
			Username: user,
			Outcome:  outcomeCompleted,
			Verdict:  v,
		}
		b, _ := json.Marshal(rec)
		f.Write(append(b, '\n'))
	}
}

// The per-login endpoint serves the figures Your contribution shows its owner.
func TestContributeContributorMatchesMe(t *testing.T) {
	s := meStatsServer(t)
	seedStatsProfile(t, "alice", 12, 5, 2)
	seedNoPRRuns(t, s, "alice", []string{
		completionVerdictNoWorkNeeded, completionVerdictNoWorkNeeded,
		completionVerdictNeedsDecision, completionVerdictIdle,
	})

	var me, other map[string]any
	if err := json.Unmarshal(getAs(s, "/api/contribute/me", "alice").Body.Bytes(), &me); err != nil {
		t.Fatal(err)
	}
	rec := getAs(s, "/api/contribute/contributor?username=alice", "")
	if rec.Code != 200 {
		t.Fatalf("anonymous viewer: status %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &other); err != nil {
		t.Fatal(err)
	}
	// The one viewer-private field of /me is not served for another login.
	delete(me, "announcement_dismissed_id")
	if _, ok := other["announcement_dismissed_id"]; ok {
		t.Error("announcement_dismissed_id leaked on the per-login endpoint")
	}
	// eligible_for_trusted is likewise withheld from the public endpoint.
	delete(me, "eligible_for_trusted")
	if _, ok := other["eligible_for_trusted"]; ok {
		t.Error("eligible_for_trusted leaked on the per-login endpoint")
	}
	if !reflect.DeepEqual(me, other) {
		t.Errorf("per-login summary differs from /me:\n me=%v\n other=%v", me, other)
	}
	split, _ := other["no_pr_split"].(map[string]any)
	if split["no_work_needed"] != float64(2) || split["asked_person"] != float64(1) || split["gave_up"] != float64(1) {
		t.Errorf("no_pr_split = %v, want 2 nothing-to-do / 1 asked / 1 gave up", split)
	}
}

func TestContributeContributorUnknownAndBadInput(t *testing.T) {
	s := meStatsServer(t)
	seedStatsProfile(t, "alice", 1, 1, 0)
	if rec := getAs(s, "/api/contribute/contributor", ""); rec.Code != 400 {
		t.Errorf("missing username: status %d, want 400", rec.Code)
	}
	var d map[string]any
	rec := getAs(s, "/api/contribute/contributor?username=nobody", "")
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &d) != nil || d["has_profile"] != false {
		t.Errorf("unknown login: %d %s", rec.Code, rec.Body.String())
	}
	// A contributor_id is not a public lookup key.
	rec = getAs(s, "/api/contribute/contributor?username=c-alice", "")
	if strings.Contains(rec.Body.String(), `"total_tasks_completed"`) {
		t.Errorf("contributor_id resolved a profile: %s", rec.Body.String())
	}
}

// The panel is wired to the endpoint and the existing run-history source, the
// Message action is owner-gated, and Look up is unchanged.
func TestPersonPanelWiring(t *testing.T) {
	body := renderContributePage(t)
	for _, want := range []string{
		`function ccOpenPersonPanel`,
		`/api/contribute/contributor?username=`,
		`/api/contribute/runs?username='+q+'&days=7&limit=50`,
		`ccRenderRuns(user,d,box)`,
		`closest('[data-person]')`,
		`https://github.com/'+q+'`,
		`onEl('runs-lookup','submit',function(e){e.preventDefault();var i=document.getElementById('runs-user');ccLookupRuns(i?i.value:'');});`,
		`ccPersonName(w.github_username)`,
		`data-person="'+esc(uname)+'"`,
		`data-person="'+feedEsc(e.username)+'"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if !strings.Contains(body, `(adminEnabled?'<div class="admin-actions"><button type="button" class="hv-btn btn-secondary btn-sm admin-act" data-person-message=`) {
		t.Error("Message action in the person panel is not gated on adminEnabled")
	}
}

// The PR-less tile shows the verdict split, never one "shipped no PR" number
// when the server sent a split.
func TestPRLessTileUsesVerdictSplit(t *testing.T) {
	body := renderContributePage(t)
	for _, want := range []string{
		`function ccNoPRNote(split,remainder)`,
		`found nothing to do`,
		`asked a person`,
		`gave up`,
		`ccNoPRNote(d.no_pr_split,noPR)`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Contains(body, `noPR?(noPR+' shipped no PR'):''`) {
		t.Error("tile still prints the single shipped-no-PR figure")
	}
}
