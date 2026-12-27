package dashboard

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"testing"

	"github.com/hivecommons/hive/pkg/adminmcp"
	"github.com/hivecommons/hive/pkg/config"
)

// TestAdminMCPStageTrackerReadStarred: starred on stage_tracker_read goes by
// the caller's own stars, and the stars are read only when it is given.
func TestAdminMCPStageTrackerReadStarred(t *testing.T) {
	s := NewServerWithAuth(0, "secret", slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.starStoreInst = newStarStore("")
	for user, key := range map[string]string{"alice": "o/r#1", "bob": "o/r#2"} {
		if _, err := s.stars().Set(user, key, true); err != nil {
			t.Fatal(err)
		}
	}
	s.mux.HandleFunc("GET /api/stage-tracker", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"stages":[],"items":[{"repo":"O/R","number":1,"kind":"issue"},{"repo":"o/r","number":2,"kind":"pr"}]}`)
	})
	starReads := 0
	s.mux.HandleFunc("GET /api/stars", func(w http.ResponseWriter, r *http.Request) {
		starReads++
		s.handleStarsList(w, r)
	})
	p := dashboardAdminMCPProvider{server: s, user: "alice", role: config.RoleReadWrite}
	for _, tc := range []struct {
		name  string
		args  map[string]any
		want  []int
		reads int
	}{
		{"starred", map[string]any{"starred": true}, []int{1}, 1},
		{"not starred", map[string]any{"starred": false}, []int{2}, 1},
		{"unset", map[string]any{}, []int{1, 2}, 0},
	} {
		starReads = 0
		got, err := p.Read(context.Background(), adminmcp.ToolStageTrackerRead, tc.args)
		if err != nil {
			t.Fatal(err)
		}
		var nums []int
		for _, item := range got.(map[string]any)["items"].([]any) {
			nums = append(nums, int(item.(map[string]any)["number"].(float64)))
		}
		if !slices.Equal(nums, tc.want) || starReads != tc.reads {
			t.Fatalf("%s: items = %v, want %v; star reads = %d, want %d", tc.name, nums, tc.want, starReads, tc.reads)
		}
	}
	got, err := p.Read(context.Background(), adminmcp.ToolStageTrackerRead, map[string]any{"starred": "yes"})
	if r, ok := got.(adminmcp.RefusalData); err != nil || !ok || r.Kind != adminmcp.RefusalKindInvalidArgument {
		t.Fatalf("starred=yes: result = %#v, err = %v, want an invalid_argument refusal", got, err)
	}
}
