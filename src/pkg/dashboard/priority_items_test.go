package dashboard

import (
	"encoding/json"
	"net/http"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#26224, measured on a live hive: starred pull requests sat
// four to eight hours waiting for a scanner or reviewer worker while workers
// took newer, unstarred items. A star was a per-user view preference no
// hand-out path read, and a PR carried no priority of its own.
//
// These tests pin the owner's rule on the two lanes a worker is handed work
// from: a counted star, an end-user issue or a high-priority label moves an
// item to the front; it never makes a withheld item offerable; ordinary
// items are not starved; and every part of it is a setting.

// starAs gives login the dashboard role and stars keys as that user, on an
// in-memory star store.
func starAs(t *testing.T, s *Server, login, role string, keys ...string) {
	t.Helper()
	if s.starStoreInst == nil || s.starStoreInst.path != "" {
		// Never the real /data file: a lane read before this call may have
		// opened the default store already.
		s.starStoreInst = newStarStore("")
	}
	entry := login
	if role != "" {
		entry = login + ":" + role
	}
	cfg := s.deps.Config
	if len(cfg.Dashboard.AuthorizedUsers) == 0 {
		// Keep the first, role-less slot (the implicit owner) away from the
		// users under test.
		cfg.Dashboard.AuthorizedUsers = []string{"hive-owner:owner"}
	}
	if role != "unlisted" {
		cfg.Dashboard.AuthorizedUsers = append(cfg.Dashboard.AuthorizedUsers, entry)
	}
	for _, key := range keys {
		if _, err := s.stars().Set(login, key, true); err != nil {
			t.Fatalf("star %s as %s: %v", key, login, err)
		}
	}
}

func laneNumbers(items []clankerRoleWorkItem) []int {
	out := make([]int, 0, len(items))
	for _, it := range items {
		out = append(out, it.Number)
	}
	return out
}

func laneItem(t *testing.T, items []clankerRoleWorkItem, number int) clankerRoleWorkItem {
	t.Helper()
	for _, it := range items {
		if it.Number == number {
			return it
		}
	}
	t.Fatalf("item #%d is not on the lane: %v", number, laneNumbers(items))
	return clankerRoleWorkItem{}
}

// priorityLaneServer is a scanner lane with two ordinary issues and two
// queued pull requests. Without any priority mark the order is 2, 1, 20, 21:
// the issues by age, then the PRs by age (unclaimed_order.go).
func priorityLaneServer(t *testing.T) *Server {
	t.Helper()
	s := roleWorkTestServer(t,
		map[string]any{"number": float64(1), "title": "bug opened recently", "age_minutes": float64(5),
			"author_is_human": true, "labels": []any{"stage/010-actionable"}},
		map[string]any{"number": float64(2), "title": "bug from long ago", "age_minutes": float64(500),
			"author_is_human": true, "labels": []any{"stage/010-actionable"}},
	)
	now := time.Now()
	enqueueFixForTest(t, s, fixqueue.Item{Repo: "myorg/repo1", Number: 20, Title: "red CI", OpenedAt: now.Add(-90 * time.Minute)})
	enqueueFixForTest(t, s, fixqueue.Item{Repo: "myorg/repo1", Number: 21, Title: "changes requested", OpenedAt: now.Add(-40 * time.Minute), HumanChangesRequested: true})
	return s
}

var priorityLaneBaseOrder = []int{2, 1, 20, 21}

func TestPriorityLaneBaselineOrderHasNoPriorityMarks(t *testing.T) {
	s := priorityLaneServer(t)
	resp := readLane(t, s, "alice")
	if got := laneNumbers(resp.Items); !slices.Equal(got, priorityLaneBaseOrder) {
		t.Fatalf("baseline order = %v, want %v", got, priorityLaneBaseOrder)
	}
	for _, it := range resp.Items {
		if it.Priority || len(it.PriorityReasons) != 0 {
			t.Fatalf("an ordinary item carries a priority mark: %+v", it)
		}
	}
}

// The measured stall: a starred PR waiting for rework is offered first.
func TestPriorityLaneOwnerStarredPRLeadsTheScannerLane(t *testing.T) {
	for _, role := range []string{config.RoleOwner, config.RoleMerger} {
		t.Run(role, func(t *testing.T) {
			s := priorityLaneServer(t)
			if role == config.RoleMerger {
				// A merger's star counts only where the hive says so.
				s.deps.Config.Hub.PriorityItems = &config.PriorityItemsConfig{StarRoles: []string{config.RoleOwner, config.RoleMerger}}
			}
			// The UI stores the key lower-cased; the lane spells the repo as
			// the snapshot does.
			starAs(t, s, "Olive", role, "myorg/repo1#21")
			resp := readLane(t, s, "alice")
			if got, want := laneNumbers(resp.Items), []int{21, 2, 1, 20}; !slices.Equal(got, want) {
				t.Fatalf("order = %v, want the starred PR first then the rest as before %v", got, want)
			}
			starred := laneItem(t, resp.Items, 21)
			if !starred.Priority || !slices.Equal(starred.PriorityReasons, []string{ghpkg.PriorityReasonStarred}) {
				t.Fatalf("the starred PR must say why it leads: %+v", starred)
			}
			if other := laneItem(t, resp.Items, 20); other.Priority || other.PriorityReasons != nil {
				t.Fatalf("an unstarred PR must carry no mark: %+v", other)
			}
			if resp.OfferableTotal != 4 || resp.LaneTotal != 4 {
				t.Fatalf("priority must not change what is offered: offerable %d lane %d, want 4/4", resp.OfferableTotal, resp.LaneTotal)
			}
		})
	}
}

// Stars are per user. Only a user whose role counts reorders the hive's work.
func TestPriorityLaneStarsOfUncountedUsersChangeNothing(t *testing.T) {
	for _, role := range []string{config.RoleMerger, config.RoleReadWrite, config.RoleRead, "unlisted"} {
		t.Run(role, func(t *testing.T) {
			s := priorityLaneServer(t)
			starAs(t, s, "viewer", role, "myorg/repo1#21")
			resp := readLane(t, s, "alice")
			if got := laneNumbers(resp.Items); !slices.Equal(got, priorityLaneBaseOrder) {
				t.Fatalf("a %s user's star moved the lane: %v", role, got)
			}
			if it := laneItem(t, resp.Items, 21); it.Priority {
				t.Fatalf("a %s user's star marked the item: %+v", role, it)
			}
		})
	}
}

func TestPriorityLaneStarRolesIsASetting(t *testing.T) {
	s := priorityLaneServer(t)
	starAs(t, s, "writer", config.RoleReadWrite, "myorg/repo1#21")
	starAs(t, s, "olive", config.RoleOwner, "myorg/repo1#20")
	s.deps.Config.Hub.PriorityItems = &config.PriorityItemsConfig{StarRoles: []string{config.RoleReadWrite}}
	resp := readLane(t, s, "alice")
	if got, want := laneNumbers(resp.Items), []int{21, 2, 1, 20}; !slices.Equal(got, want) {
		t.Fatalf("with star_roles [read-write] only the read-write star counts: %v, want %v", got, want)
	}
}

func TestPriorityLaneSwitchesTurnTheRuleOff(t *testing.T) {
	off := false
	for name, cfg := range map[string]*config.PriorityItemsConfig{
		"enabled false": {Enabled: &off},
		"stars false":   {Stars: &off},
		"no star roles": {StarRoles: []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			s := priorityLaneServer(t)
			starAs(t, s, "olive", config.RoleOwner, "myorg/repo1#21")
			s.deps.Config.Hub.PriorityItems = cfg
			resp := readLane(t, s, "alice")
			if got := laneNumbers(resp.Items); !slices.Equal(got, priorityLaneBaseOrder) {
				t.Fatalf("order = %v, want the baseline %v", got, priorityLaneBaseOrder)
			}
			if it := laneItem(t, resp.Items, 21); it.Priority || it.PriorityReasons != nil {
				t.Fatalf("the item is still marked: %+v", it)
			}
		})
	}
}

// An end-user issue and a high-priority label are the other two signals.
func TestPriorityLaneEndUserIssueAndHighPriorityLabelLead(t *testing.T) {
	build := func(t *testing.T) *Server {
		s := roleWorkTestServer(t,
			map[string]any{"number": float64(1), "title": "old bug from a maintainer", "age_minutes": float64(900),
				"author_is_human": true, "labels": []any{"stage/010-actionable"}},
			map[string]any{"number": float64(2), "title": "bug the hive filed, marked high", "age_minutes": float64(10),
				"labels": []any{"stage/010-actionable", "Priority/High"}},
			map[string]any{"number": float64(3), "title": "bug from a customer", "age_minutes": float64(5), "end_user": true,
				"author_is_human": true, "labels": []any{"stage/010-actionable"}},
			map[string]any{"number": float64(4), "title": "bug the hive filed, important soon", "age_minutes": float64(20),
				"labels": []any{"stage/010-actionable", "priority/important-soon"}},
		)
		return s
	}
	t.Run("defaults", func(t *testing.T) {
		s := build(t)
		resp := readLane(t, s, "alice")
		// End user first, then the two labelled hive issues by age, then the
		// ordinary human issue that used to outrank them.
		if got, want := laneNumbers(resp.Items), []int{3, 4, 2, 1}; !slices.Equal(got, want) {
			t.Fatalf("order = %v, want %v", got, want)
		}
		if it := laneItem(t, resp.Items, 3); !slices.Equal(it.PriorityReasons, []string{ghpkg.PriorityReasonEndUser}) {
			t.Fatalf("#3 reasons = %v, want end_user", it.PriorityReasons)
		}
		for _, n := range []int{2, 4} {
			if it := laneItem(t, resp.Items, n); !it.Priority || !slices.Equal(it.PriorityReasons, []string{ghpkg.PriorityReasonHighPriority}) {
				t.Fatalf("#%d reasons = %v, want high_priority", n, it.PriorityReasons)
			}
		}
		if it := laneItem(t, resp.Items, 1); it.Priority {
			t.Fatalf("#1 is ordinary: %+v", it)
		}
	})
	t.Run("which labels count is a setting", func(t *testing.T) {
		s := build(t)
		// Only urgent labels from the mapping, and no extra label: neither
		// priority/high nor priority/important-soon (mapped high) counts.
		s.deps.Config.Hub.PriorityItems = &config.PriorityItemsConfig{MinLabelPriority: "urgent", Labels: []string{}}
		resp := readLane(t, s, "alice")
		for _, n := range []int{2, 4} {
			if it := laneItem(t, resp.Items, n); it.Priority {
				t.Fatalf("#%d must not count with min_label_priority urgent and labels []: %+v", n, it)
			}
		}
		if it := laneItem(t, resp.Items, 3); !it.Priority {
			t.Fatalf("the end-user issue still counts: %+v", it)
		}
	})
	t.Run("end-user issues can be turned off", func(t *testing.T) {
		s := build(t)
		off := false
		s.deps.Config.Hub.PriorityItems = &config.PriorityItemsConfig{EndUserIssues: &off}
		resp := readLane(t, s, "alice")
		if it := laneItem(t, resp.Items, 3); it.Priority || it.PriorityReasons != nil {
			t.Fatalf("#3 must carry no priority mark with end_user_issues false: %+v", it)
		}
		// The two labelled issues are the only priority items and lead.
		if got := laneNumbers(resp.Items)[:2]; !slices.Equal(got, []int{4, 2}) {
			t.Fatalf("the labelled issues must lead, got %v", laneNumbers(resp.Items))
		}
	})
}

func TestPriorityItemLabelsFollowTheMappingAndTheFloor(t *testing.T) {
	ghpkg.SetLabelPriorityMapping([]config.LabelPriorityConfig{
		{Label: "sev/1", Priority: "urgent"},
		{Label: "sev/2", Priority: "high"},
		{Label: "sev/3", Priority: "medium"},
		{Label: "sev/4", Priority: "low"},
		{Label: "kind/bug", Priority: "none"},
	})
	t.Cleanup(func() { ghpkg.SetLabelPriorityMapping(nil) })
	hub := func(level string, labels []string) config.HubConfig {
		return config.HubConfig{PriorityItems: &config.PriorityItemsConfig{MinLabelPriority: level, Labels: labels}}
	}
	cases := []struct {
		level  string
		labels []string
		want   []string
	}{
		{"", nil, []string{"priority/high", "sev/1", "sev/2"}},
		{"urgent", []string{}, []string{"sev/1"}},
		{"high", []string{}, []string{"sev/1", "sev/2"}},
		{"medium", []string{}, []string{"sev/1", "sev/2", "sev/3"}},
		{"low", []string{}, []string{"sev/1", "sev/2", "sev/3", "sev/4"}},
		{"off", []string{"Blocker"}, []string{"blocker"}},
		{"off", []string{}, []string{}},
	}
	for _, tc := range cases {
		got := priorityItemLabels(hub(tc.level, tc.labels))
		sort.Strings(got)
		if len(got) == 0 && len(tc.want) == 0 {
			continue
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("min %q labels %v: got %v, want %v", tc.level, tc.labels, got, tc.want)
		}
	}
}

// The starvation guard: however many items are starred, one ordinary item is
// listed after every ordinary_after priority items.
func TestPriorityLaneOrdinaryItemsAreNotStarved(t *testing.T) {
	build := func(t *testing.T) *Server {
		s := roleWorkTestServer(t,
			map[string]any{"number": float64(1), "title": "ordinary bug, old", "age_minutes": float64(900),
				"author_is_human": true, "labels": []any{"stage/010-actionable"}},
			map[string]any{"number": float64(2), "title": "ordinary bug, young", "age_minutes": float64(9),
				"author_is_human": true, "labels": []any{"stage/010-actionable"}},
		)
		now := time.Now()
		keys := []string{}
		for i := 0; i < 5; i++ {
			n := 30 + i
			// #30 is the oldest PR, #34 the youngest.
			enqueueFixForTest(t, s, fixqueue.Item{Repo: "myorg/repo1", Number: n, Title: "starred PR", OpenedAt: now.Add(-time.Duration(100-i) * time.Minute)})
			keys = append(keys, ghpkg.PriorityItemKey("myorg/repo1", n))
		}
		starAs(t, s, "olive", config.RoleOwner, keys...)
		return s
	}
	t.Run("default guard of 3", func(t *testing.T) {
		resp := readLane(t, build(t), "alice")
		if got, want := laneNumbers(resp.Items), []int{30, 31, 32, 1, 33, 34, 2}; !slices.Equal(got, want) {
			t.Fatalf("order = %v, want three priority items, an ordinary one, then the rest %v", got, want)
		}
	})
	t.Run("guard of 1 alternates", func(t *testing.T) {
		s := build(t)
		one := 1
		s.deps.Config.Hub.PriorityItems = &config.PriorityItemsConfig{OrdinaryAfter: &one}
		resp := readLane(t, s, "alice")
		if got, want := laneNumbers(resp.Items), []int{30, 1, 31, 2, 32, 33, 34}; !slices.Equal(got, want) {
			t.Fatalf("order = %v, want %v", got, want)
		}
	})
	t.Run("guard 0 lists every priority item first", func(t *testing.T) {
		s := build(t)
		zero := 0
		s.deps.Config.Hub.PriorityItems = &config.PriorityItemsConfig{OrdinaryAfter: &zero}
		resp := readLane(t, s, "alice")
		if got, want := laneNumbers(resp.Items), []int{30, 31, 32, 33, 34, 1, 2}; !slices.Equal(got, want) {
			t.Fatalf("order = %v, want %v", got, want)
		}
	})
}

// Priority is order, never eligibility: a starred item the admission ladder
// withholds stays withheld, on the listing and at the claim.
func TestPriorityLaneStarNeverOffersAWithheldItem(t *testing.T) {
	s := roleWorkWithheldTestServer(t)
	starAs(t, s, "olive", config.RoleOwner, "myorg/repo1#1", "myorg/repo1#2", "myorg/repo1#3")
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=scanner", "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Items) != 1 || resp.Items[0].Number != 14 || resp.Items[0].Priority {
		t.Fatalf("items = %+v, want only the unstarred, offerable #14", resp.Items)
	}
	if len(resp.Withheld) != 3 || resp.OfferableTotal != 1 {
		t.Fatalf("a star changed what is withheld: withheld %d offerable %d, want 3/1", len(resp.Withheld), resp.OfferableTotal)
	}
	claim := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 1})
	if claim.Code == http.StatusOK {
		t.Fatalf("a starred but withheld issue was claimable: %s", claim.Body.String())
	}
}

// The reviewer lane had no priority key at all: heads were listed in review
// queue order and paged before anything else could move them.
func TestPriorityReviewerLaneStarredHeadLeadsAndSurvivesThePageCut(t *testing.T) {
	s := reviewerLaneAdmissionTestServer(t)
	base := admissionRoleWork(t, s)
	if got, want := laneNumbers(base.Items), []int{admissionPRGreen050, admissionPRPendingNoStage}; !slices.Equal(got, want) {
		t.Fatalf("baseline reviewer lane = %v, want %v", got, want)
	}
	for _, it := range base.Items {
		if it.Priority {
			t.Fatalf("an unstarred head carries a priority mark: %+v", it)
		}
	}

	// The owner stars the head listed last, and two heads the lane withholds.
	starAs(t, s, "olive", config.RoleOwner,
		ghpkg.PriorityItemKey("myorg/repo1", admissionPRPendingNoStage),
		ghpkg.PriorityItemKey("myorg/repo1", admissionPRReturned072),
		ghpkg.PriorityItemKey("myorg/repo1", admissionPROwn))
	resp := admissionRoleWork(t, s)
	if got, want := laneNumbers(resp.Items), []int{admissionPRPendingNoStage, admissionPRGreen050}; !slices.Equal(got, want) {
		t.Fatalf("reviewer lane = %v, want the starred head first %v", got, want)
	}
	if it := resp.Items[0]; !it.Priority || !slices.Equal(it.PriorityReasons, []string{ghpkg.PriorityReasonStarred}) {
		t.Fatalf("the starred head must say why it leads: %+v", it)
	}
	if resp.OfferableTotal != base.OfferableTotal || len(resp.Withheld) != len(base.Withheld) || resp.LaneTotal != base.LaneTotal {
		t.Fatalf("a star changed the reviewer lane's admission: offerable %d->%d withheld %d->%d",
			base.OfferableTotal, resp.OfferableTotal, len(base.Withheld), len(resp.Withheld))
	}

	// One row per page: the starred head is that row, and the depth is still
	// the whole lane.
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=reviewer&limit=1", admissionReviewer)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var page clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(page.Items) != 1 || page.Items[0].Number != admissionPRPendingNoStage || page.OfferableTotal != 2 {
		t.Fatalf("page = %v offerable %d, want the starred head alone and offerable_total 2", laneNumbers(page.Items), page.OfferableTotal)
	}

	// A claim record is still shown on the reordered rows.
	if rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", admissionReviewer,
		map[string]any{"role": "reviewer", "repo": "myorg/repo1", "number": admissionPRPendingNoStage}); rec.Code != http.StatusOK {
		t.Fatalf("claim of the starred head = %d: %s", rec.Code, rec.Body.String())
	}
	held := admissionRoleWork(t, s)
	if it := held.Items[0]; it.Number != admissionPRPendingNoStage || it.ClaimedBy == "" || it.ClaimExpiresAt.IsZero() {
		t.Fatalf("the claimed starred head lost its claim record: %+v", it)
	}
	if it := held.Items[1]; it.ClaimedBy != "" {
		t.Fatalf("the unclaimed head shows a holder: %+v", it)
	}
}

// The tracker row names the same reasons the lanes order by.
func TestStageTrackerRowsNamePriorityReasons(t *testing.T) {
	s := priorityLaneServer(t)
	starAs(t, s, "olive", config.RoleOwner, "myorg/repo1#21", "myorg/repo1#7")
	starAs(t, s, "viewer", config.RoleRead, "myorg/repo1#8")
	items := []StageTrackerItem{
		{Kind: "pr", Repo: "myorg/repo1", Number: 21},
		{Kind: "issue", Repo: "MyOrg/Repo1", Number: 7, EndUserIssue: true, Labels: []string{"priority/critical-urgent"}},
		{Kind: "issue", Repo: "myorg/repo1", Number: 8, Labels: []string{"kind/bug"}},
		{Kind: "pr", Repo: "myorg/other", Number: 21},
	}
	s.stageTrackerApplyPriority(items)
	if !slices.Equal(items[0].PriorityReasons, []string{ghpkg.PriorityReasonStarred}) {
		t.Fatalf("starred PR reasons = %v", items[0].PriorityReasons)
	}
	want := []string{ghpkg.PriorityReasonStarred, ghpkg.PriorityReasonEndUser, ghpkg.PriorityReasonHighPriority}
	if !slices.Equal(items[1].PriorityReasons, want) {
		t.Fatalf("issue with every signal: reasons = %v, want %v", items[1].PriorityReasons, want)
	}
	if items[2].PriorityReasons != nil {
		t.Fatalf("a read-only viewer's star must not mark the row: %v", items[2].PriorityReasons)
	}
	if items[3].PriorityReasons != nil {
		t.Fatalf("the same number in another repository is not starred: %v", items[3].PriorityReasons)
	}
	body, err := json.Marshal(items[2])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var wire map[string]any
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, present := wire["priority_reasons"]; present {
		t.Fatalf("an ordinary row must omit priority_reasons")
	}

	// Off: nothing is stamped, and a stale mark is not invented.
	off := false
	s.deps.Config.Hub.PriorityItems = &config.PriorityItemsConfig{Enabled: &off}
	fresh := []StageTrackerItem{{Kind: "pr", Repo: "myorg/repo1", Number: 21}}
	s.stageTrackerApplyPriority(fresh)
	if fresh[0].PriorityReasons != nil {
		t.Fatalf("with the rule off the row must carry no reasons: %v", fresh[0].PriorityReasons)
	}
}

func TestPriorityClassifierWithoutAConfigMarksNothing(t *testing.T) {
	var none *Server
	if none.priorityClassifier().Active() {
		t.Fatalf("a nil server must have no active classifier")
	}
	s := &Server{}
	if s.priorityClassifier().Active() {
		t.Fatalf("a server without a config must have no active classifier")
	}
	items := []clankerRoleWorkItem{{Repo: "a/b", Number: 1}}
	if got := s.arrangeLanePriority(items); len(got) != 1 || got[0].Priority {
		t.Fatalf("arrangeLanePriority without a config must return the list as it came: %+v", got)
	}
}

func TestStarStoreKeysOfUnionsCountedUsersOnly(t *testing.T) {
	st := newStarStore("")
	for _, set := range []struct{ login, key string }{
		{"olive", "a/b#1"}, {"olive", "a/b#2"}, {"mel", "a/b#2"}, {"mel", "a/b#3"}, {"viewer", "a/b#9"},
	} {
		if _, err := st.Set(set.login, set.key, true); err != nil {
			t.Fatalf("Set: %v", err)
		}
	}
	got := st.KeysOf(func(login string) bool { return login != "viewer" })
	sort.Strings(got)
	if want := []string{"a/b#1", "a/b#2", "a/b#3"}; !slices.Equal(got, want) {
		t.Fatalf("KeysOf = %v, want the union without duplicates %v", got, want)
	}
	if got := st.KeysOf(func(string) bool { return false }); len(got) != 0 {
		t.Fatalf("KeysOf with nobody counted = %v, want none", got)
	}
}

// A fix-queue PR keeps no labels of its own: the lane takes them from the
// tracker, keyed the way the lane keys its items, and only for pull requests.
func TestTrackerPRLabelsIndexesPullRequestsByLaneKey(t *testing.T) {
	s := priorityLaneServer(t)
	got := s.trackerPRLabels([]StageTrackerItem{
		{Kind: "pr", Repo: "repo1", Number: 20, Labels: []string{"priority/high"}},
		{Kind: "pr", Repo: "myorg/repo1", Number: 21},
		{Kind: "issue", Repo: "myorg/repo1", Number: 22, Labels: []string{"priority/high"}},
	})
	if len(got) != 1 {
		t.Fatalf("index = %v, want only the labelled pull request", got)
	}
	// The tracker spelled the repository short; the lane's key is canonical.
	if labels := got[authorOwnedLaneItemKey("myorg/repo1", 20)]; !slices.Equal(labels, []string{"priority/high"}) {
		t.Fatalf("labels for myorg/repo1#20 = %v", labels)
	}
}

// arrangeLanePriority classifies a PR by the labels the lane build attached
// and by a star on either spelling of its repository.
func TestArrangeLanePriorityReadsLabelsAndBothRepoSpellings(t *testing.T) {
	s := priorityLaneServer(t)
	starAs(t, s, "olive", config.RoleOwner, "myorg/repo1#4")
	items := []clankerRoleWorkItem{
		{Repo: "myorg/repo1", Number: 1},
		{Repo: "myorg/repo1", Number: 2, priorityLabels: []string{"kind/bug", "priority/critical-urgent"}},
		{Repo: "myorg/repo1", Number: 3, priorityLabels: []string{"kind/bug"}},
		// Listed under the short name, starred under the qualified one.
		{Repo: "repo1", Number: 4},
	}
	got := s.arrangeLanePriority(items)
	if order, want := laneNumbers(got), []int{2, 4, 1, 3}; !slices.Equal(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	if it := got[0]; !it.Priority || !slices.Equal(it.PriorityReasons, []string{ghpkg.PriorityReasonHighPriority}) {
		t.Fatalf("#2 = %+v, want high_priority", it)
	}
	if it := got[1]; !it.Priority || !slices.Equal(it.PriorityReasons, []string{ghpkg.PriorityReasonStarred}) {
		t.Fatalf("#4 = %+v, want starred", it)
	}
	if got[2].Priority || got[3].Priority {
		t.Fatalf("ordinary items were marked: %+v", got[2:])
	}
	if out := s.arrangeLanePriority(nil); len(out) != 0 {
		t.Fatalf("an empty lane stays empty: %+v", out)
	}
}
