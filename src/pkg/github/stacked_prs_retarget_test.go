package github

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// hivecommons/hive#22847: re-target the next layer when the bottom layer of
// a hive-built native stack closes unmerged.

const retargetTestApp = "hive-app[bot]"

// retargetFixture is a three-layer native stack on main: #301 <- #302 <-
// #303, every layer opened by author.
func retargetFixture(author string) *fakeStackGitHub {
	f := &fakeStackGitHub{
		native:     true,
		merged:     map[int]bool{},
		closedGets: map[int]wirePR{},
		patchedAt:  "2026-12-10T12:00:00Z",
		checks:     map[string]string{},
		statuses:   map[string]string{},
	}
	l1 := stackPR(301, "L1", "main")
	l2 := stackPR(302, "L2", "b301")
	l3 := stackPR(303, "L3", "b302")
	for _, p := range []*wirePR{&l1, &l2, &l3} {
		p.User = wireUser{Login: author}
	}
	f.prs = []wirePR{l1, l2, l3}
	f.nodes = []fakeStackNode{
		{Number: 301, Head: "L1", Commits: []string{"L1"}, Native: &NativeStackEntry{Stack: 7, Position: 1, Size: 3, Trunk: "main"}},
		{Number: 302, Head: "L2", Commits: []string{"L2"}, Native: &NativeStackEntry{Stack: 7, Position: 2, Size: 3, Trunk: "main"}},
		{Number: 303, Head: "L3", Commits: []string{"L3"}, Native: &NativeStackEntry{Stack: 7, Position: 3, Size: 3, Trunk: "main"}},
	}
	return f
}

// closeBottom closes #301 (merged or not): it leaves the open list and the
// stack graph.
func (f *fakeStackGitHub) closeBottom(merged bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closedGets[301] = f.prs[0]
	f.merged[301] = merged
	f.prs = f.prs[1:]
	f.nodes = f.nodes[1:]
}

func (f *fakeStackGitHub) pullPatches() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, w := range f.writes {
		if strings.HasPrefix(w, "PATCH /pulls/") {
			out = append(out, w)
		}
	}
	return out
}

func retargetClient(t *testing.T, srv *httptest.Server, mode string) *Client {
	t.Helper()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	c.SetAppBotLogin(retargetTestApp)
	c.SetStackedPRsPolicy(config.StackedPRsConfig{StackedPRsRepo: config.StackedPRsRepo{Mode: mode}}.PolicyFor)
	return c
}

func retargetPass(t *testing.T, c *Client) {
	t.Helper()
	if _, _, _, _, _, _, _, _, err := c.fetchPRsWithDetails(t.Context(), "widget", nil); err != nil {
		t.Fatal(err)
	}
}

func TestStackRetarget_ClosedUnmergedBottomRetargetsNextLayer(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mode   string
		author string
		merged bool
		want   bool
	}{
		{"dependent", config.StackModeDependent, retargetTestApp, false, true},
		{"family", config.StackModeFamily, retargetTestApp, false, true},
		{"mode off", config.StackModeOff, retargetTestApp, false, false},
		{"merged bottom keeps the bottom-up flow", config.StackModeDependent, retargetTestApp, true, false},
		{"a person's stack is left to its author", config.StackModeDependent, "alice", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := retargetFixture(tc.author)
			srv := httptest.NewServer(f.handler())
			defer srv.Close()
			c := retargetClient(t, srv, tc.mode)
			recs := captureAudit(c)
			retargetPass(t, c)
			f.closeBottom(tc.merged)
			retargetPass(t, c)

			patches := f.pullPatches()
			r, pending := c.StackRetargetPending("acme/widget", 302)
			if !tc.want {
				if len(patches) != 0 || pending {
					t.Fatalf("want no re-target; patches = %v, pending = %v", patches, pending)
				}
				assertTypedWrite(t, *recs, AuditActionStackRetargeted, "acme/widget", 302, 0)
				return
			}
			if len(patches) != 1 || !strings.HasPrefix(patches[0], "PATCH /pulls/302 ") || !strings.Contains(patches[0], `"base":"main"`) {
				t.Fatalf("patches = %v, want only #302 re-targeted to main", patches)
			}
			if !pending || r.ClosedLayer != 301 || r.From != "b301" || r.Base != "main" {
				t.Fatalf("StackRetargetPending(#302) = %+v, %v", r, pending)
			}
			if want := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC); !r.At.Equal(want) {
				t.Fatalf("re-target time = %v, want GitHub's updated_at %v", r.At, want)
			}
			assertTypedWrite(t, *recs, AuditActionStackRetargeted, "acme/widget", 302, 1)
			if _, pending := c.StackRetargetPending("acme/widget", 303); pending {
				t.Fatal("#303 still stacks on #302 and must not be re-targeted")
			}
		})
	}
}

func TestStackRetarget_PendingUntilGreenOnNewBase(t *testing.T) {
	f := retargetFixture(retargetTestApp)
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	c := retargetClient(t, srv, config.StackModeDependent)
	retargetPass(t, c)
	f.closeBottom(false)
	retargetPass(t, c)
	if _, pending := c.StackRetargetPending("acme/widget", 302); !pending {
		t.Fatal("#302 was not re-targeted")
	}

	steps := []struct {
		name     string
		runs     string
		statuses string
		pending  bool
	}{
		{"no checks yet", "", "", true},
		{"green from the old base", `[{"id":1,"name":"ci","status":"completed","conclusion":"success","started_at":"2026-12-10T11:00:00Z"}]`, "", true},
		{"fresh run still going", `[{"id":2,"name":"ci","status":"in_progress","started_at":"2026-12-10T12:05:00Z"}]`, "", true},
		{"fresh run red", `[{"id":2,"name":"ci","status":"completed","conclusion":"failure","started_at":"2026-12-10T12:05:00Z"}]`, "", true},
		{"fresh run green, old status", `[{"id":3,"name":"ci","status":"completed","conclusion":"success","started_at":"2026-12-10T12:05:00Z"}]`, `[{"context":"legacy","state":"success","updated_at":"2026-12-10T11:30:00Z"}]`, true},
		{"everything green on the new base", `[{"id":3,"name":"ci","status":"completed","conclusion":"success","started_at":"2026-12-10T12:05:00Z"}]`, `[{"context":"legacy","state":"success","updated_at":"2026-12-10T12:06:00Z"}]`, false},
	}
	for _, s := range steps {
		f.mu.Lock()
		f.checks["L2"], f.statuses["L2"] = s.runs, s.statuses
		f.mu.Unlock()
		retargetPass(t, c)
		if _, pending := c.StackRetargetPending("acme/widget", 302); pending != s.pending {
			t.Fatalf("%s: pending = %v, want %v", s.name, pending, s.pending)
		}
	}
	if n := len(f.pullPatches()); n != 1 {
		t.Fatalf("PATCH count = %d, want the single re-target", n)
	}
}

func (f *fakeStackGitHub) issueWrites() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, w := range f.writes {
		if strings.Contains(w, " /issues/") || strings.HasPrefix(w, "PATCH /pulls/") {
			out = append(out, w)
		}
	}
	return out
}

func TestStackRetarget_LabelsTheLayerBeforeMovingItsBase(t *testing.T) {
	f := retargetFixture(retargetTestApp)
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	c := retargetClient(t, srv, config.StackModeDependent)
	retargetPass(t, c)
	f.closeBottom(false)
	retargetPass(t, c)

	w := f.issueWrites()
	if len(w) != 2 || !strings.HasPrefix(w[0], "POST /issues/302/labels ") || !strings.Contains(w[0], StackRetargetLabel) || !strings.HasPrefix(w[1], "PATCH /pulls/302 ") {
		t.Fatalf("writes = %v, want the %s label on #302 and then its base change", w, StackRetargetLabel)
	}
}

// After a restart the in-memory wait is gone; the label brings it back, timed
// from the PR's base_ref_changed event, and comes off once the layer is green
// on its new base.
func TestStackRetarget_LabelRestoresTheWaitAfterARestart(t *testing.T) {
	f := retargetFixture(retargetTestApp)
	f.closeBottom(false)
	f.mu.Lock()
	f.prs[0].Base.Ref = "main"
	f.prs[0].Labels = []wireLabel{{Name: StackRetargetLabel}}
	f.events = map[int]string{302: `[{"event":"labeled","label":{"name":"hive/stack-retargeted"},"created_at":"2026-12-10T11:59:59Z"},{"event":"base_ref_changed","created_at":"2026-12-10T12:00:00Z"}]`}
	f.checks["L2"] = `[{"id":1,"name":"ci","status":"completed","conclusion":"success","started_at":"2026-12-10T11:00:00Z"}]`
	f.mu.Unlock()
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	c := retargetClient(t, srv, config.StackModeDependent)
	retargetPass(t, c)

	r, pending := c.StackRetargetPending("acme/widget", 302)
	if !pending {
		t.Fatal("a labelled layer must wait again after a restart")
	}
	if want := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC); !r.At.Equal(want) {
		t.Fatalf("rebuilt re-target time = %v, want the base_ref_changed event %v", r.At, want)
	}
	if w := f.issueWrites(); len(w) != 0 {
		t.Fatalf("writes = %v, want none while the old-base green is all there is", w)
	}

	f.mu.Lock()
	f.checks["L2"] = `[{"id":2,"name":"ci","status":"completed","conclusion":"success","started_at":"2026-12-10T12:05:00Z"}]`
	f.mu.Unlock()
	retargetPass(t, c)
	if _, pending := c.StackRetargetPending("acme/widget", 302); pending {
		t.Fatal("#302 is green on its new base and must be released")
	}
	w := f.issueWrites()
	if len(w) != 1 || !strings.HasPrefix(w[0], "DELETE /issues/302/labels/") {
		t.Fatalf("writes = %v, want the label removed from #302", w)
	}
}

// A bottom layer that closed while the hive was down is re-targeted on the
// first pass after start.
func TestStackRetarget_BottomClosedWhileDownIsFoundAtStart(t *testing.T) {
	for _, tc := range []struct {
		name   string
		merged bool
		want   bool
	}{
		{"closed unmerged", false, true},
		{"merged", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := retargetFixture(retargetTestApp)
			f.closeBottom(tc.merged)
			srv := httptest.NewServer(f.handler())
			defer srv.Close()
			c := retargetClient(t, srv, config.StackModeDependent)
			retargetPass(t, c)

			patches := f.pullPatches()
			if !tc.want {
				if len(patches) != 0 {
					t.Fatalf("patches = %v, want none", patches)
				}
				return
			}
			if len(patches) != 1 || !strings.HasPrefix(patches[0], "PATCH /pulls/302 ") || !strings.Contains(patches[0], `"base":"main"`) {
				t.Fatalf("patches = %v, want only #302 re-targeted to main", patches)
			}
			if r, pending := c.StackRetargetPending("acme/widget", 302); !pending || r.ClosedLayer != 301 {
				t.Fatalf("StackRetargetPending(#302) = %+v, %v", r, pending)
			}
		})
	}
}
