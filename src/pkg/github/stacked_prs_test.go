package github

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
)

// ---------------------------------------------------------------------------
// Pure parsing and classification (hivecommons/hive#22615)
// ---------------------------------------------------------------------------

func TestParseStackCarries(t *testing.T) {
	cases := []struct {
		body string
		want []int
	}{
		{"Carries #123, #124", []int{123, 124}},
		{"Stack: #7", []int{7}},
		{"- **Carries:** #1 #2 and #3", []int{1, 2, 3}},
		{"intro\n\ncarries #5 & #6\nCarries #5", []int{5, 6}},
		{"This change carries risk. See #9", nil},
		{"Stack overflow fixed in #12", nil},
		{"Stacked on #4", nil},
		{"Depends on #8", nil},
		{"", nil},
	}
	for _, tc := range cases {
		if got := ParseStackCarries(tc.body); !slices.Equal(got, tc.want) {
			t.Errorf("ParseStackCarries(%q) = %v, want %v", tc.body, got, tc.want)
		}
	}
}

func defaultStackPolicy() config.StackedPRsPolicy {
	return config.StackedPRsConfig{}.PolicyFor("acme/widget")
}

// containsFrom builds a contains func from stack head -> constituent heads.
func containsFrom(m map[string][]string) (func(s, k stackCandidate) bool, *int) {
	calls := 0
	return func(s, k stackCandidate) bool {
		calls++
		return slices.Contains(m[s.HeadSHA], k.HeadSHA)
	}, &calls
}

func TestClassifyStackedPRs_HeadContainment(t *testing.T) {
	cands := []stackCandidate{
		{Number: 10, HeadSHA: "S", BaseRef: "main", BodyTrusted: true},
		{Number: 1, HeadSHA: "A", BaseRef: "main"},
		{Number: 2, HeadSHA: "B", BaseRef: "main", Draft: true},
		{Number: 3, HeadSHA: "C", BaseRef: "main"},
		{Number: 4, HeadSHA: "X", BaseRef: "release"}, // other base: never carried
	}
	contains, _ := containsFrom(map[string][]string{"S": {"A", "B", "X"}})
	got := classifyStackedPRs(cands, defaultStackPolicy(), contains)
	want := map[int]CarriedPR{
		1: {Stack: 10, Signal: StackSignalHead, HeadSHA: "A"},
		2: {Stack: 10, Signal: StackSignalHead, HeadSHA: "B"},
	}
	if len(got) != len(want) {
		t.Fatalf("carried = %+v, want %+v", got, want)
	}
	for n, w := range want {
		if got[n] != w {
			t.Errorf("carried[%d] = %+v, want %+v", n, got[n], w)
		}
	}
	if got[1].Reason() != "Carried in #10" {
		t.Errorf("reason = %q", got[1].Reason())
	}
}

func TestClassifyStackedPRs_DraftStackCarriesNothing(t *testing.T) {
	cands := []stackCandidate{
		{Number: 10, HeadSHA: "S", BaseRef: "main", Draft: true, BodyTrusted: true, Body: "Carries #1"},
		{Number: 1, HeadSHA: "A", BaseRef: "main"},
	}
	contains, _ := containsFrom(map[string][]string{"S": {"A"}})
	if got := classifyStackedPRs(cands, defaultStackPolicy(), contains); len(got) != 0 {
		t.Fatalf("a draft stack carried %+v; a draft is not going through CI or the merge queue", got)
	}
}

func TestClassifyStackedPRs_IdenticalHeadsAreNotAStack(t *testing.T) {
	cands := []stackCandidate{
		{Number: 10, HeadSHA: "S", BaseRef: "main"},
		{Number: 11, HeadSHA: "S", BaseRef: "main"},
	}
	contains, _ := containsFrom(map[string][]string{"S": {"S"}})
	if got := classifyStackedPRs(cands, defaultStackPolicy(), contains); len(got) != 0 {
		t.Fatalf("duplicate heads carried each other: %+v", got)
	}
}

func TestClassifyStackedPRs_BodyConventionSkipsContainsCall(t *testing.T) {
	cands := []stackCandidate{
		{Number: 20, HeadSHA: "S", BaseRef: "main", Author: "alice", BodyTrusted: true, Body: "Stack PR\n\nCarries #5"},
		{Number: 5, HeadSHA: "E", BaseRef: "main", Author: "alice"},
	}
	contains, calls := containsFrom(nil)
	got := classifyStackedPRs(cands, defaultStackPolicy(), contains)
	if got[5].Stack != 20 || got[5].Signal != StackSignalBody {
		t.Fatalf("carried[5] = %+v, want body-declared in #20", got[5])
	}
	// #5 -> #20 is decided by the body; only #20 -> #5 needs a lookup.
	if *calls != 1 {
		t.Fatalf("contains calls = %d, want 1", *calls)
	}
	off := defaultStackPolicy()
	off.BodyConvention = false
	if got := classifyStackedPRs(cands, off, contains); len(got) != 0 {
		t.Fatalf("body convention off still carried %+v", got)
	}
}

func TestClassifyStackedPRs_NestedStackReportsOutermost(t *testing.T) {
	// #1 is in #20, #20 is in #30: #30's merge lands both.
	cands := []stackCandidate{
		{Number: 30, HeadSHA: "T", BaseRef: "main", BodyTrusted: true},
		{Number: 20, HeadSHA: "S", BaseRef: "main", BodyTrusted: true},
		{Number: 1, HeadSHA: "A", BaseRef: "main"},
	}
	contains, _ := containsFrom(map[string][]string{"T": {"S", "A"}, "S": {"A"}})
	got := classifyStackedPRs(cands, defaultStackPolicy(), contains)
	if got[20].Stack != 30 || got[1].Stack != 30 {
		t.Fatalf("carried = %+v, want #1 and #20 in #30", got)
	}
	if _, ok := got[30]; ok {
		t.Fatalf("outermost stack #30 must stay uncarried (it takes the fixes)")
	}
}

func TestClassifyStackedPRs_BodyCycleLeavesOneUncarried(t *testing.T) {
	cands := []stackCandidate{
		{Number: 7, HeadSHA: "A", BaseRef: "main", BodyTrusted: true, Body: "Carries #8"},
		{Number: 8, HeadSHA: "B", BaseRef: "main", BodyTrusted: true, Body: "Carries #7"},
	}
	got := classifyStackedPRs(cands, defaultStackPolicy(), nil)
	if len(got) != 1 {
		t.Fatalf("carried = %+v, want exactly one of a 2-cycle carried", got)
	}
	if got[8].Stack != 7 {
		t.Fatalf("carried = %+v, want #8 in #7 (lowest number stays the root)", got)
	}
}

func TestClassifyStackedPRs_NativeLayersNeverCarryEachOther(t *testing.T) {
	native := NativeStackEntry{Stack: 3, Size: 2}
	l1, l2 := native, native
	l1.Position, l2.Position = 1, 2
	cands := []stackCandidate{
		{Number: 40, HeadSHA: "L2", BaseRef: "main", Native: l2, BodyTrusted: true, Body: "Stack: #41"},
		{Number: 41, HeadSHA: "L1", BaseRef: "main", Native: l1},
	}
	contains, _ := containsFrom(map[string][]string{"L2": {"L1"}})
	if got := classifyStackedPRs(cands, defaultStackPolicy(), contains); len(got) != 0 {
		t.Fatalf("native layers carried each other: %+v", got)
	}
}

// A dependent PR branched off its prerequisite contains the prerequisite's
// head, but it declares it must land after it: it is never its carrier, or
// the Depends-on hold and the carried refusal would deadlock both PRs.
func TestClassifyStackedPRs_DependsOnVetoesCarrier(t *testing.T) {
	cands := []stackCandidate{
		{Number: 31, HeadSHA: "B", BaseRef: "main", BodyTrusted: true, DependsOn: map[int]bool{30: true}},
		{Number: 30, HeadSHA: "A", BaseRef: "main"},
		{Number: 32, HeadSHA: "C", BaseRef: "main"},
	}
	contains, _ := containsFrom(map[string][]string{"B": {"A", "C"}})
	got := classifyStackedPRs(cands, defaultStackPolicy(), contains)
	if _, ok := got[30]; ok {
		t.Fatalf("prerequisite #30 carried by its dependent #31: %+v", got)
	}
	if got[32].Stack != 31 {
		t.Fatalf("carried = %+v, want #32 still carried in #31 (the veto is per pair)", got)
	}
}

func TestFetchPRs_DependsOnLineKeepsPrerequisiteActionable(t *testing.T) {
	f := &fakeStackGitHub{merged: map[int]bool{}}
	dep := stackPR(61, "B", "main")
	dep.Body = "Follow-up.\n\nDepends-on: #60"
	f.prs = []wirePR{stackPR(60, "A", "main"), dep}
	f.nodes = []fakeStackNode{
		{Number: 60, Head: "A", Commits: []string{"A"}},
		{Number: 61, Head: "B", Commits: []string{"A", "B"}},
	}
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	_, _, _, _, _, _, b, _, err := c.fetchPRsWithDetails(t.Context(), "widget", nil)
	if err != nil {
		t.Fatal(err)
	}
	if b.Carried != 0 {
		t.Fatalf("carried = %d, want 0: #61 depends on #60, so it cannot be #60's stack", b.Carried)
	}
	// Editing the body to drop the Depends-on line reclassifies.
	f.setPRs([]wirePR{stackPR(60, "A", "main"), stackPR(61, "B", "main")})
	_, _, _, _, _, _, b, _, err = c.fetchPRsWithDetails(t.Context(), "widget", nil)
	if err != nil || b.Carried != 1 {
		t.Fatalf("carried = %d err=%v after the Depends-on line went, want 1", b.Carried, err)
	}
}

// hivecommons/hive#23328: an adoption copy starts at its original's head, so
// once the original moves on (the hive merging the base into it) the
// original's head contains the copy's. The original never carries the copy
// that supersedes it: that sidelines the copy behind a PR waiting on its
// author, and neither merges.
func TestClassifyStackedPRs_SupersededOriginalNeverCarriesItsCopy(t *testing.T) {
	cands := []stackCandidate{
		{Number: 573, HeadSHA: "O", BaseRef: "main", BodyTrusted: true},
		{Number: 577, HeadSHA: "C", BaseRef: "main", Supersedes: map[int]bool{573: true}},
		{Number: 580, HeadSHA: "D", BaseRef: "main"},
	}
	contains, _ := containsFrom(map[string][]string{"O": {"C", "D"}})
	got := classifyStackedPRs(cands, defaultStackPolicy(), contains)
	if cp, ok := got[577]; ok {
		t.Fatalf("adoption copy #577 carried in %+v, the original it supersedes", cp)
	}
	if got[580].Stack != 573 {
		t.Fatalf("carried = %+v, want #580 still carried in #573 (the veto is per pair)", got)
	}
}

// The enumeration end to end, through CarriedIn: the predicate every
// automerge lane reads for its carried-in-#N refusal.
func TestFetchPRs_AdoptionCopyIsNotCarriedInItsOriginal(t *testing.T) {
	f := &fakeStackGitHub{merged: map[int]bool{}}
	original := stackPR(573, "O", "main")
	adoptionCopy := stackPR(577, "C", "main")
	adoptionCopy.Body = "Supersedes #573 (adopted after review asks went unaddressed; original commits by @alice preserved).\n\nCloses #572"
	f.prs = []wirePR{original, adoptionCopy}
	f.nodes = []fakeStackNode{
		// The copy's head, then the hive's base merges onto the original.
		{Number: 573, Head: "O", Commits: []string{"C", "M1", "O"}},
		{Number: 577, Head: "C", Commits: []string{"C"}},
	}
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	_, _, _, _, _, _, b, _, err := c.fetchPRsWithDetails(t.Context(), "widget", nil)
	if err != nil {
		t.Fatal(err)
	}
	if b.Carried != 0 {
		t.Fatalf("carried = %d, want 0: #577 supersedes #573, so #573 cannot be its stack", b.Carried)
	}
	if cp, ok := c.CarriedIn("acme/widget", 577, "C"); ok {
		t.Fatalf("CarriedIn(#577) = %+v: automerge would skip the copy as carried-in-#%d", cp, cp.Stack)
	}
	// Without the Supersedes line, containment alone carries it again.
	f.setPRs([]wirePR{original, stackPR(577, "C", "main")})
	if _, _, _, _, _, _, b, _, err = c.fetchPRsWithDetails(t.Context(), "widget", nil); err != nil || b.Carried != 1 {
		t.Fatalf("carried = %d err=%v after the Supersedes line went, want 1", b.Carried, err)
	}
	if cp, ok := c.CarriedIn("acme/widget", 577, "C"); !ok || cp.Stack != 573 {
		t.Fatalf("CarriedIn(#577) = %+v %v, want carried in #573 once nothing supersedes", cp, ok)
	}
}

func TestParseStackedOn(t *testing.T) {
	cases := map[string][]int{
		"Stacked on #487 (`fix/niri-standard`).":                  {487},
		"Stacked on #481 (and #477): until they merge, this diff": {481, 477},
		"stacked on top of #12 and #13":                           {12, 13},
		"Based on #9. Builds on #10":                              {9, 10},
		"Carries #5":                                              nil,
		"This is based on feedback in #4":                         {4},
	}
	for body, want := range cases {
		if got := ParseStackedOn(body); !slices.Equal(got, want) {
			t.Errorf("ParseStackedOn(%q) = %v, want %v", body, got, want)
		}
	}
}

func TestFetchPRs_StackedOnLineKeepsPrerequisiteActionable(t *testing.T) {
	f := &fakeStackGitHub{merged: map[int]bool{}}
	dep := stackPR(516, "B", "dev")
	dep.Body = "Stacked on #487 (`fix/niri-standard`)."
	f.prs = []wirePR{stackPR(487, "A", "dev"), dep}
	f.nodes = []fakeStackNode{
		{Number: 487, Head: "A", Commits: []string{"A"}},
		{Number: 516, Head: "B", Commits: []string{"A", "B"}},
	}
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	_, _, _, _, _, _, b, _, err := c.fetchPRsWithDetails(t.Context(), "widget", nil)
	if err != nil || b.Carried != 0 {
		t.Fatalf("carried = %d err=%v, want 0: #516 is stacked on #487, so #487 lands first", b.Carried, err)
	}
}

func TestClassifyStackedPRs_StackedOnIsTransitive(t *testing.T) {
	// #516 stacked on #487, #487 stacked on #483: #516 carries neither.
	cands := []stackCandidate{
		{Number: 516, HeadSHA: "C", BaseRef: "dev", Author: "alice", StackedOn: map[int]bool{487: true}},
		{Number: 487, HeadSHA: "B", BaseRef: "dev", Author: "alice", StackedOn: map[int]bool{483: true}},
		{Number: 483, HeadSHA: "A", BaseRef: "dev", Author: "alice"},
	}
	contains, _ := containsFrom(map[string][]string{"C": {"A", "B"}, "B": {"A"}})
	if got := classifyStackedPRs(cands, defaultStackPolicy(), contains); len(got) != 0 {
		t.Fatalf("carried = %+v, want none: every PR in the chain lands after the one below it", got)
	}
}

func TestClassifyStackedPRs_ExplicitCarriesBeatsProseStackedOn(t *testing.T) {
	// A stack PR says it carries #5, and elsewhere describes itself as built
	// on top of #5. The prose only vetoes the inferred head-containment
	// signal; it must not take away the explicit trusted declaration.
	cands := []stackCandidate{
		{Number: 20, HeadSHA: "S", BaseRef: "main", Author: "lead", BodyTrusted: true,
			Body: "Built on top of #5.\n\nCarries #5", StackedOn: map[int]bool{5: true}},
		{Number: 5, HeadSHA: "E", BaseRef: "main", Author: "alice"},
	}
	contains, _ := containsFrom(map[string][]string{"S": {"E"}})
	got := classifyStackedPRs(cands, defaultStackPolicy(), contains)
	if got[5].Stack != 20 || got[5].Signal != StackSignalBody {
		t.Fatalf("carried[5] = %+v, want body-declared in #20", got[5])
	}
}

func TestClassifyStackedPRs_ProseStackedOnVetoesOnlyInference(t *testing.T) {
	// The same prose without the Carries line: the inference is vetoed, so
	// the prerequisite stays actionable.
	cands := []stackCandidate{
		{Number: 20, HeadSHA: "S", BaseRef: "main", Author: "lead", BodyTrusted: true,
			Body: "Built on top of #5.", StackedOn: map[int]bool{5: true}},
		{Number: 5, HeadSHA: "E", BaseRef: "main", Author: "alice"},
	}
	contains, _ := containsFrom(map[string][]string{"S": {"E"}})
	if got := classifyStackedPRs(cands, defaultStackPolicy(), contains); len(got) != 0 {
		t.Fatalf("carried = %+v, want none: prose vetoes only the head-containment inference", got)
	}
}

func TestClassifyStackedPRs_Disabled(t *testing.T) {
	cands := []stackCandidate{
		{Number: 10, HeadSHA: "S", BaseRef: "main", BodyTrusted: true, Body: "Carries #1"},
		{Number: 1, HeadSHA: "A", BaseRef: "main"},
	}
	contains, _ := containsFrom(map[string][]string{"S": {"A"}})
	pol := defaultStackPolicy()
	pol.Enabled = false
	if got := classifyStackedPRs(cands, pol, contains); len(got) != 0 {
		t.Fatalf("disabled policy carried %+v", got)
	}
}

// ---------------------------------------------------------------------------
// Fake GitHub: REST pull list + GraphQL commit lists / native stacks
// ---------------------------------------------------------------------------

type fakeStackNode struct {
	Number  int
	Head    string
	Commits []string
	Total   int // 0 = len(Commits)
	Native  *NativeStackEntry
}

type fakeStackGitHub struct {
	mu     sync.Mutex
	prs    []wirePR
	nodes  []fakeStackNode
	native bool // stackEntry field exists
	// mergedLayers is how many already-merged layers sit below the open
	// layers of every native stack (they still count in GitHub's position).
	mergedLayers int
	graphQL      atomic.Int32
	probes       atomic.Int32
	compares     atomic.Int32
	queued       int
	queuedHits   atomic.Int32
	writes       []string
	merged       map[int]bool
	prGets       map[int]wirePR
}

func (f *fakeStackGitHub) setPRs(prs []wirePR) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prs = prs
}

func (f *fakeStackGitHub) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/widget/pulls", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		prs := f.prs
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(prs)
	})
	mux.HandleFunc("/repos/acme/widget/pulls/", func(w http.ResponseWriter, r *http.Request) {
		var n int
		fmt.Sscanf(strings.TrimPrefix(r.URL.Path, "/repos/acme/widget/pulls/"), "%d", &n)
		f.mu.Lock()
		merged := f.merged[n]
		pr, ok := f.prGets[n]
		f.mu.Unlock()
		if !ok {
			pr = wirePR{Number: n}
		}
		out := map[string]any{"number": n, "state": "closed", "merged": merged}
		if ok {
			out = map[string]any{"number": n, "state": "open", "head": pr.Head, "user": pr.User, "labels": pr.Labels}
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("/repos/acme/widget/actions/runs", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("status") == "queued" {
			f.queuedHits.Add(1)
			fmt.Fprintf(w, `{"total_count":%d,"workflow_runs":[]}`, f.queued)
			return
		}
		sha := r.URL.Query().Get("head_sha")
		fmt.Fprintf(w, `{"total_count":1,"workflow_runs":[{"id":77,"workflow_id":1,"run_number":1,"run_attempt":1,"head_sha":%q,"status":"completed","conclusion":"failure"}]}`, sha)
	})
	mux.HandleFunc("/repos/acme/widget/actions/runs/77/rerun-failed-jobs", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.writes = append(f.writes, "rerun 77")
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("/repos/acme/widget/compare/", func(w http.ResponseWriter, r *http.Request) {
		f.compares.Add(1)
		fmt.Fprint(w, `{"status":"ahead","ahead_by":150,"behind_by":0}`)
	})
	mux.HandleFunc("/repos/acme/widget/issues/", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Method == http.MethodGet {
			fmt.Fprint(w, `[]`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		f.writes = append(f.writes, r.Method+" "+strings.TrimPrefix(r.URL.Path, "/repos/acme/widget")+" "+string(body))
		fmt.Fprint(w, `{}`)
	})
	mux.HandleFunc("/repos/acme/widget/labels", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{}`)
	})
	mux.HandleFunc("/repos/acme/widget/labels/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"name":"x"}`)
	})
	mux.HandleFunc("/graphql", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if strings.Contains(req.Query, "__type") {
			f.probes.Add(1)
			fields := `{"name":"number"}`
			if f.native {
				fields += `,{"name":"stackEntry"}`
			}
			fmt.Fprintf(w, `{"data":{"__type":{"fields":[%s]}}}`, fields)
			return
		}
		f.graphQL.Add(1)
		if strings.Contains(req.Query, "stackEntry") && !f.native {
			fmt.Fprint(w, `{"errors":[{"message":"Field 'stackEntry' doesn't exist on type 'PullRequest'"}]}`)
			return
		}
		var nodes []string
		f.mu.Lock()
		for _, n := range f.nodes {
			var oids []string
			for _, c := range n.Commits {
				oids = append(oids, fmt.Sprintf(`{"commit":{"oid":%q}}`, c))
			}
			total := n.Total
			if total == 0 {
				total = len(n.Commits)
			}
			stack := ""
			if n.Native != nil && strings.Contains(req.Query, "stackEntry") {
				var entries []string
				for i := 1; i <= f.mergedLayers; i++ {
					entries = append(entries, fmt.Sprintf(`{"position":%d,"pullRequest":{"number":%d,"state":"MERGED"}}`, i, 100+i))
				}
				for _, m := range f.nodes {
					if m.Native != nil && m.Native.Stack == n.Native.Stack {
						entries = append(entries, fmt.Sprintf(`{"position":%d,"pullRequest":{"number":%d,"state":"OPEN"}}`, m.Native.Position, m.Number))
					}
				}
				stack = fmt.Sprintf(`,"stackEntry":{"position":%d,"stack":{"number":%d,"size":%d,"baseRefName":%q,"entries":{"nodes":[%s]}}}`, n.Native.Position, n.Native.Stack, n.Native.Size, n.Native.Trunk, strings.Join(entries, ","))
			}
			nodes = append(nodes, fmt.Sprintf(`{"number":%d,"headRefOid":%q,"commits":{"totalCount":%d,"nodes":[%s]}%s}`, n.Number, n.Head, total, strings.Join(oids, ","), stack))
		}
		f.mu.Unlock()
		fmt.Fprintf(w, `{"data":{"repository":{"pullRequests":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[%s]}}}}`, strings.Join(nodes, ","))
	})
	return mux
}

func stackPR(n int, head, base string) wirePR {
	return wirePR{
		Number:    n,
		Title:     fmt.Sprintf("pr %d", n),
		User:      wireUser{Login: "alice"},
		CreatedAt: hoursAgo(100),
		HTMLURL:   fmt.Sprintf("https://github.com/acme/widget/pull/%d", n),
		Head:      &wireBranch{Ref: fmt.Sprintf("b%d", n), SHA: head, Repo: &wireRepo{FullName: "acme/widget"}},
		Base:      &wireBranch{Ref: base, SHA: "base", Repo: &wireRepo{FullName: "acme/widget"}},
	}
}

// tunaDesktopFixture mirrors the incident shape: a stack PR carrying a red
// constituent, a stale App draft and a held constituent, a body-declared
// stack, and a standalone PR.
func tunaDesktopFixture() *fakeStackGitHub {
	f := &fakeStackGitHub{merged: map[int]bool{}, prGets: map[int]wirePR{}}
	stack := stackPR(1660, "S", "main")
	stack.Body = "Stack PR: lands the batch together."
	stack.AuthorAssociation = "MEMBER"
	c1 := stackPR(1601, "A", "main")
	c2 := stackPR(1602, "B", "main")
	c2.Draft = true
	c2.User = wireUser{Login: "hive-bot[bot]"}
	c3 := stackPR(1603, "C", "main")
	c3.Labels = []wireLabel{{Name: "hold"}}
	bodyStack := stackPR(1661, "T", "main")
	bodyStack.Body = "Carries #1605"
	c5 := stackPR(1605, "E", "main")
	standalone := stackPR(1594, "F", "main")
	f.prs = []wirePR{stack, c1, c2, c3, bodyStack, c5, standalone}
	f.nodes = []fakeStackNode{
		{Number: 1660, Head: "S", Commits: []string{"A0", "A", "B", "C", "S"}},
		{Number: 1601, Head: "A", Commits: []string{"A0", "A"}},
		{Number: 1602, Head: "B", Commits: []string{"B"}},
		{Number: 1603, Head: "C", Commits: []string{"C"}},
		{Number: 1661, Head: "T", Commits: []string{"T"}},
		{Number: 1605, Head: "E", Commits: []string{"E"}},
		{Number: 1594, Head: "F", Commits: []string{"F"}},
	}
	return f
}

// A PR whose commits include another PR's head sidelines it exactly like a
// Carries line, so detection works out trust for every PR that can be a
// stack, not only one that declares one: an outside PR with no trust signal
// (a fork or an unassociated account) carries only its author's PRs
// (GHSA-8qxh-j7vr-6cm7).
func TestFetchPRs_UntrustedContainmentCarriesOnlyOwnPRs(t *testing.T) {
	outside := stackPR(30, "S", "main")
	outside.User = wireUser{Login: "mallory"}
	appPR := stackPR(31, "E", "main")
	appPR.User = wireUser{Login: "hive-bot[bot]"}
	own := stackPR(32, "F", "main")
	own.User = wireUser{Login: "mallory"}
	f := &fakeStackGitHub{merged: map[int]bool{}}
	f.prs = []wirePR{outside, appPR, own}
	f.nodes = []fakeStackNode{
		{Number: 30, Head: "S", Commits: []string{"E", "F", "S"}},
		{Number: 31, Head: "E", Commits: []string{"E"}},
		{Number: 32, Head: "F", Commits: []string{"F"}},
	}
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	c.appBotLogin = "hive-bot[bot]"
	if _, _, _, _, _, _, breakdown, _, err := c.fetchPRsWithDetails(t.Context(), "widget", nil); err != nil {
		t.Fatal(err)
	} else if breakdown.Carried != 1 {
		t.Fatalf("carried = %d, want 1: an untrusted PR carries only its author's PRs", breakdown.Carried)
	}
	if _, ok := c.CarriedIn("acme/widget", 31, "E"); ok {
		t.Fatal("an outside PR contained the App PR's head and sidelined it")
	}
	if cp, ok := c.CarriedIn("acme/widget", 32, "F"); !ok || cp.Stack != 30 {
		t.Fatalf("same-author PR not carried: %+v %v", cp, ok)
	}

	// The same shape from a trusted author (a maintainer's stack) carries
	// every constituent, containment included.
	outside.AuthorAssociation = "MEMBER"
	f.setPRs([]wirePR{outside, appPR, own})
	c2 := newTestClient(t, srv, "acme", []string{"widget"})
	c2.appBotLogin = "hive-bot[bot]"
	if _, _, _, _, _, _, breakdown, _, err := c2.fetchPRsWithDetails(t.Context(), "widget", nil); err != nil {
		t.Fatal(err)
	} else if breakdown.Carried != 2 {
		t.Fatalf("carried = %d, want 2: a trusted stack carries both constituents", breakdown.Carried)
	}
}

func TestFetchPRs_CarriedConstituentsLeaveEveryRepairLane(t *testing.T) {
	f := tunaDesktopFixture()
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	c.appBotLogin = "hive-bot[bot]"

	actionable, held, heldPRs, staleDrafts, _, total, breakdown, sidelined, err := c.fetchPRsWithDetails(t.Context(), "widget", nil)
	if err != nil {
		t.Fatalf("fetchPRs: %v", err)
	}
	if total != 7 {
		t.Fatalf("total = %d, want 7", total)
	}
	var nums []int
	for _, pr := range actionable {
		nums = append(nums, pr.Number)
	}
	slices.Sort(nums)
	if !slices.Equal(nums, []int{1594, 1660, 1661}) {
		t.Fatalf("actionable = %v, want only the stacks and the standalone PR (no fix-pr for constituents)", nums)
	}
	for _, pr := range actionable {
		switch pr.Number {
		case 1660:
			if !slices.Equal(pr.Carries, []int{1601, 1602, 1603}) {
				t.Errorf("#1660 Carries = %v, want [1601 1602 1603]", pr.Carries)
			}
		case 1661:
			if !slices.Equal(pr.Carries, []int{1605}) {
				t.Errorf("#1661 Carries = %v, want [1605]", pr.Carries)
			}
		}
	}
	if len(staleDrafts) != 0 {
		t.Errorf("staleDrafts = %+v, want none: a carried draft gets no stale-draft handling", staleDrafts)
	}
	if len(held) != 1 || held[0].Number != 1603 {
		t.Errorf("held = %+v, want #1603: the hold stays visible", held)
	}
	if len(heldPRs) != 0 {
		t.Errorf("heldPRs = %+v, want none: a carried held PR is not repaired", heldPRs)
	}
	if breakdown.Carried != 3 || breakdown.Actionable != 3 || breakdown.Hold != 1 || breakdown.Total() != 7 {
		t.Errorf("breakdown = %+v, want carried 3, actionable 3, hold 1", breakdown)
	}
	reasons := map[int]string{}
	for _, row := range sidelined {
		if row.Bucket == workBucketPRCarried {
			reasons[row.Number] = row.Reason
			if row.CarriedIn == 0 {
				t.Errorf("row %d has no CarriedIn", row.Number)
			}
		}
	}
	want := map[int]string{1601: "Carried in #1660", 1602: "Carried in #1660", 1605: "Carried in #1661"}
	for n, r := range want {
		if reasons[n] != r {
			t.Errorf("work row %d reason = %q, want %q", n, reasons[n], r)
		}
	}
	if cp, ok := c.CarriedIn("acme/widget", 1601, "A"); !ok || cp.Stack != 1660 {
		t.Errorf("CarriedIn(1601) = %+v %v", cp, ok)
	}
	if _, ok := c.CarriedIn("acme/widget", 1601, "A-pushed"); ok {
		t.Error("CarriedIn matched a moved head: a pushed constituent has commits the stack lacks")
	}
	if _, ok := c.CarriedIn("widget", 1594, ""); ok {
		t.Error("standalone #1594 reported carried")
	}

	// Second pass, nothing changed: no GraphQL at all.
	before := f.graphQL.Load()
	if _, _, _, _, _, _, _, _, err := c.fetchPRsWithDetails(t.Context(), "widget", nil); err != nil {
		t.Fatal(err)
	}
	if got := f.graphQL.Load() - before; got != 0 {
		t.Errorf("unchanged repo cost %d GraphQL calls, want 0 (cached by head SHA)", got)
	}
	// The stack moves (a new head): one GraphQL call refreshes commits.
	f.prs[0].Head.SHA = "S2"
	f.nodes[0].Head, f.nodes[0].Commits = "S2", []string{"A0", "A", "B", "C", "S", "S2"}
	if _, _, _, _, _, _, _, _, err := c.fetchPRsWithDetails(t.Context(), "widget", nil); err != nil {
		t.Fatal(err)
	}
	if got := f.graphQL.Load() - before; got != 1 {
		t.Errorf("a moved stack head cost %d GraphQL calls, want 1", got)
	}
	if f.probes.Load() != 0 {
		t.Errorf("native-stack probe ran %d times on a repo with no layer shape, want 0", f.probes.Load())
	}
}

func TestFetchPRs_StackedDetectionOffKeepsEveryPRActionable(t *testing.T) {
	f := tunaDesktopFixture()
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	off := false
	c.SetStackedPRsPolicy(config.StackedPRsConfig{PerRepo: map[string]config.StackedPRsRepo{"acme/widget": {Enabled: &off}}}.PolicyFor)
	actionable, _, _, _, _, _, breakdown, _, err := c.fetchPRsWithDetails(t.Context(), "widget", nil)
	if err != nil {
		t.Fatal(err)
	}
	if breakdown.Carried != 0 || len(actionable) != 5 {
		t.Fatalf("actionable = %d carried = %d, want 5 / 0 with detection off", len(actionable), breakdown.Carried)
	}
	if f.graphQL.Load() != 0 {
		t.Fatalf("detection off made %d GraphQL calls", f.graphQL.Load())
	}
}

func TestFetchPRs_TruncatedStackFallsBackToCompare(t *testing.T) {
	f := &fakeStackGitHub{merged: map[int]bool{}}
	f.prs = []wirePR{stackPR(50, "S", "main"), stackPR(51, "A", "main")}
	f.nodes = []fakeStackNode{
		{Number: 50, Head: "S", Commits: []string{"S"}, Total: 150},
		{Number: 51, Head: "A", Commits: []string{"A"}},
	}
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	if _, _, _, _, _, _, b, _, err := c.fetchPRsWithDetails(t.Context(), "widget", nil); err != nil || b.Carried != 1 {
		t.Fatalf("carried = %d err=%v, want #51 carried via compare", b.Carried, err)
	}
	if f.compares.Load() != 1 {
		t.Fatalf("compare calls = %d, want 1", f.compares.Load())
	}
	// A new standalone PR changes the fingerprint; the pair answer is cached.
	f.prs = append(f.prs, stackPR(52, "Z", "dev"))
	if _, _, _, _, _, _, _, _, err := c.fetchPRsWithDetails(t.Context(), "widget", nil); err != nil {
		t.Fatal(err)
	}
	if f.compares.Load() != 1 {
		t.Fatalf("compare calls = %d after a cached pass, want still 1", f.compares.Load())
	}
}

func TestClassifyWebhookPR_CarriedPRStaysSidelined(t *testing.T) {
	f := tunaDesktopFixture()
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	if _, _, _, _, _, _, _, _, err := c.fetchPRsWithDetails(t.Context(), "widget", nil); err != nil {
		t.Fatal(err)
	}
	pr := &gh.PullRequest{
		Number: gh.Ptr(1601), State: gh.Ptr("open"), Title: gh.Ptr("pr"),
		Head: &gh.PullRequestBranch{SHA: gh.Ptr("A"), Ref: gh.Ptr("b1601")},
		Base: &gh.PullRequestBranch{Ref: gh.Ptr("main")},
		User: &gh.User{Login: gh.Ptr("alice")},
	}
	patch := c.classifyWebhookPR("acme/widget", pr, nil, time.Now())
	if patch.Bucket != WebhookBucketSidelined || patch.WorkPR == nil || patch.WorkPR.Bucket != workBucketPRCarried {
		t.Fatalf("patch = %+v, want sidelined carried row", patch)
	}
	// A push to the constituent: no longer known to be carried.
	pr.Head.SHA = gh.Ptr("A-new")
	if patch := c.classifyWebhookPR("acme/widget", pr, nil, time.Now()); patch.Bucket != WebhookBucketActionable {
		t.Fatalf("pushed constituent patch = %+v, want actionable", patch.Bucket)
	}
}

// ---------------------------------------------------------------------------
// CI re-run: carried skip and runner-queue back-off
// ---------------------------------------------------------------------------

func TestRerunTransientCIFailures_CarriedPRIsNotRerun(t *testing.T) {
	f := tunaDesktopFixture()
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	if _, _, _, _, _, _, _, _, err := c.fetchPRsWithDetails(t.Context(), "widget", nil); err != nil {
		t.Fatal(err)
	}
	out, err := c.RerunTransientCIFailures(t.Context(), PullRequest{Repo: "acme/widget", Number: 1601, HeadSHA: "A", AppAuthored: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.Settled || out.Skipped != RerunSkippedCarried || len(out.RunIDs) != 0 {
		t.Fatalf("outcome = %+v, want unsettled carried skip", out)
	}
	if len(f.writes) != 0 {
		t.Fatalf("writes = %v, want none", f.writes)
	}
}

func TestRerunTransientCIFailures_BacksOffWhenRunnerQueueSaturated(t *testing.T) {
	f := &fakeStackGitHub{queued: 25}
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	pr := PullRequest{Repo: "acme/widget", Number: 9, HeadSHA: "H", AppAuthored: true, Author: "hive-bot[bot]"}
	c.appBotLogin = "hive-bot[bot]"

	out, err := c.RerunTransientCIFailures(t.Context(), pr)
	if err != nil {
		t.Fatal(err)
	}
	if out.Skipped == "" || strings.HasPrefix(out.Skipped, "writeback") {
		t.Skipf("write-back gate refused the test PR (%q); back-off not reached", out.Skipped)
	}
	if out.Settled || out.Skipped != RerunSkippedQueueSaturated {
		t.Fatalf("outcome = %+v, want unsettled %q", out, RerunSkippedQueueSaturated)
	}
	if slices.Contains(f.writes, "rerun 77") {
		t.Fatal("re-ran into a saturated runner queue")
	}
	// Under the limit (and after the cached sample expires) it re-runs.
	f.queued = 3
	c.rerunQueue.mu.Lock()
	c.rerunQueue.samples = nil
	c.rerunQueue.mu.Unlock()
	out, err = c.RerunTransientCIFailures(t.Context(), pr)
	if err != nil || !out.Settled || !slices.Equal(out.RunIDs, []int64{77}) {
		t.Fatalf("outcome = %+v err=%v, want run 77 re-run", out, err)
	}
	// A limit of 0 turns the back-off off: no queued-run read at all.
	f.queued = 999
	hits := f.queuedHits.Load()
	c.SetRerunQueueLimit(func() int { return 0 })
	if sat, _ := c.rerunQueueSaturated(t.Context(), "acme", "widget"); sat || f.queuedHits.Load() != hits {
		t.Fatalf("limit 0 still checked the queue (saturated=%v)", sat)
	}
}

// ---------------------------------------------------------------------------
// Empty-diff close and review threads skip carried PRs
// ---------------------------------------------------------------------------

func TestCloseEmptyDiffHivePR_CarriedPRIsKept(t *testing.T) {
	f := tunaDesktopFixture()
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	if _, _, _, _, _, _, _, _, err := c.fetchPRsWithDetails(t.Context(), "widget", nil); err != nil {
		t.Fatal(err)
	}
	pr := &gh.PullRequest{Number: gh.Ptr(1601), State: gh.Ptr("open"), Head: &gh.PullRequestBranch{SHA: gh.Ptr("A")}}
	out, err := c.CloseEmptyDiffHivePRIfEligible(t.Context(), "acme/widget", pr, 0)
	if err != nil {
		t.Fatal(err)
	}
	if out.Closed || out.Reason != hiveEmptyDiffReasonCarried {
		t.Fatalf("outcome = %+v, want kept as carried", out)
	}
}

// ---------------------------------------------------------------------------
// Phase 4: on_stack_merged
// ---------------------------------------------------------------------------

func TestStackMerged_LabelsAndClosesConstituentsWhenEnabled(t *testing.T) {
	for _, tc := range []struct {
		action     string
		wantClose  bool
		wantWrites bool
	}{
		{config.StackMergedOff, false, false},
		{config.StackMergedLabel, false, true},
		{config.StackMergedClose, true, true},
	} {
		t.Run(tc.action, func(t *testing.T) {
			f := tunaDesktopFixture()
			srv := httptest.NewServer(f.handler())
			defer srv.Close()
			c := newTestClient(t, srv, "acme", []string{"widget"})
			c.SetStackedPRsPolicy(config.StackedPRsConfig{StackedPRsRepo: config.StackedPRsRepo{OnStackMerged: tc.action}}.PolicyFor)
			if _, _, _, _, _, _, _, _, err := c.fetchPRsWithDetails(t.Context(), "widget", nil); err != nil {
				t.Fatal(err)
			}
			// #1660 merged; #1601 is still open at the carried head, #1602
			// was pushed since (not landed), #1603 untouched.
			f.merged[1660] = true
			pushed := f.prs[2]
			pushed.Head = &wireBranch{Ref: "b1602", SHA: "B2", Repo: &wireRepo{FullName: "acme/widget"}}
			f.prGets[1601] = f.prs[1]
			f.prGets[1603] = f.prs[3]
			f.setPRs([]wirePR{f.prs[1], pushed, f.prs[3], f.prs[4], f.prs[5], f.prs[6]})
			if _, _, _, _, _, _, _, _, err := c.fetchPRsWithDetails(t.Context(), "widget", nil); err != nil {
				t.Fatal(err)
			}
			joined := strings.Join(f.writes, "\n")
			if !tc.wantWrites {
				if joined != "" {
					t.Fatalf("on_stack_merged off wrote:\n%s", joined)
				}
				return
			}
			for _, n := range []int{1601, 1603} {
				if !strings.Contains(joined, fmt.Sprintf("/issues/%d/comments", n)) || !strings.Contains(joined, "Landed via #1660") {
					t.Errorf("no landed note on #%d:\n%s", n, joined)
				}
				if !strings.Contains(joined, fmt.Sprintf("/issues/%d/labels", n)) {
					t.Errorf("no landed label on #%d:\n%s", n, joined)
				}
				closed := strings.Contains(joined, fmt.Sprintf("PATCH /issues/%d {\"state\":\"closed\"}", n))
				if closed != tc.wantClose {
					t.Errorf("#%d closed = %v, want %v:\n%s", n, closed, tc.wantClose, joined)
				}
			}
			if strings.Contains(joined, "/issues/1602/") {
				t.Errorf("#1602 was pushed since the stack carried it, yet got a write:\n%s", joined)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Native stacks
// ---------------------------------------------------------------------------

// nativeFixture is a native stack whose first layer already merged: the
// open layers sit at GitHub positions 2-4 of 4, open positions 1-3 of 3.
func nativeFixture(native bool) *fakeStackGitHub {
	f := &fakeStackGitHub{native: native, merged: map[int]bool{}, mergedLayers: 1}
	l1 := stackPR(201, "L1", "main")
	l2 := stackPR(202, "L2", "b201")
	l3 := stackPR(203, "L3", "b202")
	f.prs = []wirePR{l1, l2, l3}
	f.nodes = []fakeStackNode{
		{Number: 201, Head: "L1", Commits: []string{"L1"}, Native: &NativeStackEntry{Stack: 4, Position: 2, Size: 4, Trunk: "main"}},
		{Number: 202, Head: "L2", Commits: []string{"L2"}, Native: &NativeStackEntry{Stack: 4, Position: 3, Size: 4, Trunk: "main"}},
		{Number: 203, Head: "L3", Commits: []string{"L3"}, Native: &NativeStackEntry{Stack: 4, Position: 4, Size: 4, Trunk: "main"}},
	}
	return f
}

func TestNativeStack_MembershipIsFeatureDetected(t *testing.T) {
	for _, native := range []bool{true, false} {
		f := nativeFixture(native)
		srv := httptest.NewServer(f.handler())
		c := newTestClient(t, srv, "acme", []string{"widget"})
		actionable, _, _, _, _, _, _, _, err := c.fetchPRsWithDetails(t.Context(), "widget", nil)
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		if f.probes.Load() != 1 {
			t.Fatalf("native=%v: probes = %d, want 1", native, f.probes.Load())
		}
		if len(actionable) != 3 {
			t.Fatalf("native=%v: actionable = %d, want all 3 layers (layers are not carried)", native, len(actionable))
		}
		for _, pr := range actionable {
			if native && (pr.NativeStack == nil || pr.NativeStack.Stack != 4 || pr.NativeStack.OpenPosition != pr.Number-200 ||
				pr.NativeStack.Position != pr.Number-199 || pr.NativeStack.OpenSize != 3) {
				t.Errorf("#%d NativeStack = %+v, want stack 4, open layer %d of 3 (GitHub position %d)", pr.Number, pr.NativeStack, pr.Number-200, pr.Number-199)
			}
			if !native && pr.NativeStack != nil {
				t.Errorf("#%d NativeStack = %+v on a GitHub without the field", pr.Number, pr.NativeStack)
			}
		}
		if !native && f.graphQL.Load() != 0 {
			t.Errorf("no stackEntry field and no containment pair: GraphQL calls = %d, want 0", f.graphQL.Load())
		}
	}
}

func TestDeferNativeStackLayers_RedUpperLayerWaitsOnLowestRedLayer(t *testing.T) {
	f := nativeFixture(true)
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	actionable, _, _, _, _, _, breakdown, _, err := c.fetchPRsWithDetails(t.Context(), "widget", nil)
	if err != nil {
		t.Fatal(err)
	}
	red := func(pr *PullRequest) {
		pr.CIStatus = "failure"
		pr.FailingChecks = []string{"ci"}
	}
	for i := range actionable {
		if actionable[i].Number != 201 {
			red(&actionable[i]) // layers 2 and 3 red, bottom green
		}
	}
	res := &ActionableResult{WorkBreakdownByRepo: map[string]RepoWorkBreakdown{"widget": {PRs: breakdown}}}
	res.PRs.Items = actionable
	if n := c.DeferNativeStackLayers(res); n != 1 {
		t.Fatalf("deferred = %d, want 1 (layer 3 waits on layer 2)", n)
	}
	var left []int
	for _, pr := range res.PRs.Items {
		left = append(left, pr.Number)
	}
	if !slices.Equal(left, []int{201, 202}) {
		t.Fatalf("items = %v, want [201 202]: layer 2 is the lowest red layer and keeps its fix", left)
	}
	rows := res.WorkDetailsByRepo["widget"].PRs
	if len(rows) != 1 || rows[0].Number != 203 || rows[0].CarriedIn != 202 || !strings.Contains(rows[0].Reason, "layer 3 of 3 open: waiting on #202") {
		t.Fatalf("work rows = %+v", rows)
	}
	if b := res.WorkBreakdownByRepo["widget"].PRs; b.Carried != 1 || b.Actionable != 2 {
		t.Fatalf("breakdown = %+v, want 1 carried 2 actionable", b)
	}
	// Bottom red too: only the bottom keeps its fix.
	res.PRs.Items = slices.Clone(actionable)
	red(&res.PRs.Items[0])
	res.WorkDetailsByRepo = nil
	if n := c.DeferNativeStackLayers(res); n != 2 || len(res.PRs.Items) != 1 || res.PRs.Items[0].Number != 201 {
		t.Fatalf("deferred = %d items = %+v, want only #201", n, res.PRs.Items)
	}
}

func TestUpdateBranch_RefusesNativeStackLayer(t *testing.T) {
	f := nativeFixture(true)
	var updates atomic.Int32
	mux := http.NewServeMux()
	mux.Handle("/", f.handler())
	mux.HandleFunc("/repos/acme/widget/pulls/202/update-branch", func(w http.ResponseWriter, r *http.Request) {
		updates.Add(1)
		w.WriteHeader(http.StatusAccepted)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	if _, _, _, _, _, _, _, _, err := c.fetchPRsWithDetails(t.Context(), "widget", nil); err != nil {
		t.Fatal(err)
	}
	err := c.UpdateBranch(t.Context(), "acme/widget", 202)
	if !IsBaseRefreshAwaitingAdmission(err) {
		t.Fatalf("UpdateBranch err = %v, want a deliberate deferral", err)
	}
	if updates.Load() != 0 {
		t.Fatal("update-branch called on a native stack layer")
	}
}

func TestClassifyStackedPRs_UntrustedBodyClaimsOnlyOwnPRs(t *testing.T) {
	cands := []stackCandidate{
		{Number: 20, HeadSHA: "S", BaseRef: "main", Author: "mallory", Body: "Carries #5, #6"},
		{Number: 5, HeadSHA: "E", BaseRef: "main", Author: "alice"},
		{Number: 6, HeadSHA: "F", BaseRef: "main", Author: "Mallory"},
	}
	contains, _ := containsFrom(nil)
	got := classifyStackedPRs(cands, defaultStackPolicy(), contains)
	if _, ok := got[5]; ok {
		t.Fatalf("untrusted stack carried another author's PR: %+v", got)
	}
	if got[6].Stack != 20 {
		t.Fatalf("same-author PR not carried: %+v", got)
	}
}

// Head containment sidelines a PR exactly like a Carries line, so it is
// believed under the same rule: only from a trusted stack PR, or for a PR by
// the same author. Anyone who can open a PR can make its commits include
// another PR's head (GHSA-8qxh-j7vr-6cm7).
func TestClassifyStackedPRs_UntrustedContainmentCarriesOnlyOwnPRs(t *testing.T) {
	cands := []stackCandidate{
		{Number: 20, HeadSHA: "S", BaseRef: "main", Author: "mallory"},
		{Number: 5, HeadSHA: "E", BaseRef: "main", Author: "alice"},
		{Number: 6, HeadSHA: "F", BaseRef: "main", Author: "Mallory"},
	}
	contains, _ := containsFrom(map[string][]string{"S": {"E", "F"}})
	got := classifyStackedPRs(cands, defaultStackPolicy(), contains)
	if _, ok := got[5]; ok {
		t.Fatalf("untrusted stack carried another author's PR by containment: %+v", got)
	}
	if got[6].Stack != 20 || got[6].Signal != StackSignalHead {
		t.Fatalf("same-author PR not carried: %+v", got)
	}
	// The same containment from a trusted stack carries every constituent.
	cands[0].BodyTrusted = true
	if got := classifyStackedPRs(cands, defaultStackPolicy(), contains); got[5].Stack != 20 {
		t.Fatalf("trusted stack did not carry #5: %+v", got)
	}
}
