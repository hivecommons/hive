package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/autobalance"
)

// The Flow card narrowed (hivecommons/hive#28911). The counting is tested in
// pkg/autobalance.

func flowFilterServer(t *testing.T) (*Server, func(method, query, user, body string) (int, flowFiltered)) {
	t.Helper()
	path := flowTestPath(t)
	s, _, _ := flowPanelServer(t)
	s.flow.filters.path = flowFilterPath(path)
	row := func(kind, repo string, number int, author string, endUser bool) StageTrackerItem {
		return StageTrackerItem{Kind: kind, Repo: repo, Number: number, Author: "x", AuthorKind: author, EndUserIssue: endUser, HealthGroup: askpolicy.GroupMoving, Simple: &StageTrackerSimple{Stage: simpleStageCI}}
	}
	status := minimalPayload()
	status.Repos = []FrontendRepo{{Name: "console", Full: "acme/console"}, {Name: "docs", Full: "acme/docs"}}
	s.statusMu.Lock()
	s.status = status
	s.statusMu.Unlock()
	s.stageTrackerCacheMu.Lock()
	s.stageTrackerCache = stageTrackerCache{body: []byte("{}"), etag: "test", generatedAt: time.Now().Add(time.Hour), items: []StageTrackerItem{
		row("pr", "acme/console", 1, authorKindHive, false), row("pr", "acme/console", 2, authorKindHuman, false), row("issue", "acme/docs", 3, authorKindHuman, true),
	}}
	s.stageTrackerCacheMu.Unlock()
	return s, func(method, query, user, body string) (int, flowFiltered) {
		t.Helper()
		r := httptest.NewRequest(method, "/api/stage-tracker/flow"+query, strings.NewReader(body))
		r.Header.Set("X-Hive-User", user)
		w := httptest.NewRecorder()
		flowFilterHandler(s)(w, r)
		var out flowFiltered
		if w.Code == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		return w.Code, out
	}
}

func TestFlowFilterNarrowsTheCard(t *testing.T) {
	_, ask := flowFilterServer(t)
	code, all := ask(http.MethodGet, "", "rita", "")
	if code != http.StatusOK || all.View != nil || all.Saved || !all.Options.EndUsers || len(all.Options.Workflows) != 1 {
		t.Fatalf("nothing chosen: %d %+v, want the options and no numbers", code, all)
	}
	for query, open := range map[string]int{"?repo=acme/console": 2, "?repo=CONSOLE": 2, "?for=end-user": 1, "?for=internal": 2, "?author=hive": 1, "?repo=acme/console&author=contributor": 1, "?repo=acme/docs&author=hive": 0} {
		code, got := ask(http.MethodGet, query, "rita", "")
		if code != http.StatusOK || got.View == nil || got.View.Open != open || got.View.Working != open || got.View.Say.Source == "" {
			t.Errorf("%s: %d %+v, want %d open", query, code, got.View, open)
		}
	}
	for query, want := range map[string]int{"?repo=acme/other": http.StatusNotFound, "?for=everyone": http.StatusBadRequest, "?author=x": http.StatusBadRequest, "?workflow=none@1": http.StatusBadRequest} {
		if code, _ := ask(http.MethodGet, query, "rita", ""); code != want {
			t.Errorf("%s: %d, want %d and never the numbers without a filter", query, code, want)
		}
	}
}

// What the record does not reach is null, and a repository's merges are not.
func TestFlowFilterWithoutHistory(t *testing.T) {
	_, ask := flowFilterServer(t)
	if _, got := ask(http.MethodGet, "?author=hive", "rita", ""); got.View.Merged != nil || got.View.Produced != nil || !got.View.Began.IsZero() {
		t.Errorf("author without a record: %+v", got.View)
	}
	if _, got := ask(http.MethodGet, "?repo=acme/console", "rita", ""); got.View.Merged == nil || got.View.Produced == nil {
		t.Errorf("a repository: %+v", got.View)
	}
}

func TestFlowFilterIsKeptForEachAccount(t *testing.T) {
	s, ask := flowFilterServer(t)
	if code, got := ask(http.MethodPut, "", "Rita", `{"repo":"console","author":"hive"}`); code != http.StatusOK || !got.Saved || got.Filter != (autobalance.FlowFilter{Repo: "acme/console", Author: "hive"}) || got.View == nil {
		t.Fatalf("save: %d %+v", code, got)
	}
	s.flow.filters = flowFilterStore{path: s.flow.filters.path} // a restart: the store is read anew
	if _, got := ask(http.MethodGet, "", "rita", ""); !got.Saved || got.Filter.Repo != "acme/console" || got.View == nil {
		t.Errorf("after a restart: %+v", got)
	}
	if _, got := ask(http.MethodGet, "", "ben", ""); got.Saved || got.View != nil {
		t.Errorf("another account: %+v", got)
	}
	if code, _ := ask(http.MethodPut, "", "rita", `{"repo":"acme/console","sort":"age"}`); code != http.StatusBadRequest {
		t.Errorf("an unknown field: %d", code)
	}
	// The repository is not watched any more: said, and not used.
	s.statusMu.Lock()
	s.status.Repos = s.status.Repos[1:]
	s.statusMu.Unlock()
	if _, got := ask(http.MethodGet, "", "rita", ""); got.Filter.Repo != "" || len(got.Gone) != 1 || got.Gone[0] != "acme/console" || got.View == nil {
		t.Errorf("a repository that is gone: %+v", got)
	}
}

func TestFlowFilterStoreInMemory(t *testing.T) {
	if flowFilterPath("") != "" || filepath.Base(flowFilterPath("/data/flow-history.json")) != flowFilterFile {
		t.Error("the file stands beside the history, or nowhere")
	}
	st := &flowFilterStore{}
	if err := st.set("rita", autobalance.FlowFilter{For: autobalance.FlowForInternal}); err != nil {
		t.Fatal(err)
	}
	if f, saved := st.get("RITA"); !saved || f.For != autobalance.FlowForInternal {
		t.Errorf("%+v %v", f, saved)
	}
}
