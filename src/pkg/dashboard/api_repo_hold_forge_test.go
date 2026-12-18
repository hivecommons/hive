package dashboard

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

type holdTestForge struct {
	labels  []string
	added   []string
	removed []string
	err     error
}

func (f *holdTestForge) AddLabels(_ context.Context, _ string, _ int, labels []string) error {
	f.added = append(f.added, labels...)
	return f.err
}
func (f *holdTestForge) RemoveLabel(_ context.Context, _ string, _ int, label string) error {
	f.removed = append(f.removed, label)
	return f.err
}
func (f *holdTestForge) ItemLabels(context.Context, string, int) ([]string, error) {
	return f.labels, f.err
}

func TestForgeRepoHold(t *testing.T) {
	srv := newFullServer(t)
	srv.deps.GHClient = nil
	srv.deps.Config.Project.Forge = config.ForgeForgejo
	srv.deps.Config.HiveID = "h1"
	f := &holdTestForge{labels: []string{"bug", "hold", "hive-pause/h1"}}
	srv.deps.RepoHoldForge = func(repo string) RepoHoldForge {
		if repo != "testorg/testrepo" {
			t.Errorf("repo = %q", repo)
		}
		return f
	}
	for _, held := range []bool{true, false} {
		w := postRepoHold(t, srv, "", true, held)
		if w.Code != http.StatusOK {
			t.Fatalf("held=%v: %d %s", held, w.Code, w.Body.String())
		}
	}
	if !reflect.DeepEqual(f.added, []string{"hive-pause/h1"}) || !reflect.DeepEqual(f.removed, []string{"hold", "hive-pause/h1"}) {
		t.Fatalf("added=%v removed=%v", f.added, f.removed)
	}
	if w := postRepoHold(t, srv, "testorg", false, true); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "forgejo") {
		t.Fatalf("unverified owner: %d %s", w.Code, w.Body.String())
	}
	req := httptest.NewRequest(http.MethodGet, "/api/repos/testorg/testrepo/hold-permission", nil)
	req.Header.Set("X-Hive-User", "writer")
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"allowed":false`) {
		t.Fatalf("permission: %d %s", w.Code, w.Body.String())
	}
	f.err = errors.New("unavailable")
	w = postRepoHold(t, srv, "", true, false)
	if w.Code != http.StatusFailedDependency || !strings.Contains(w.Body.String(), "forgejo read labels failed") {
		t.Fatalf("read failure: %d %s", w.Code, w.Body.String())
	}
}
