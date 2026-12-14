package github

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/config"
)

// The consolidator's inbound half beyond the body lines
// (hivecommons/hive#22620): SHA containment through the compare API (with
// its per-sweep bound and cache) and the DependsOn reverse direction,
// both under the same trust rule stacked_prs.go's body lines pass, with a
// declared carry always winning, and the combined index remembered for
// the runner-shutdown re-run's StackCarriedIn predicate.

// carriedExtPR is one open PR for the extension's tests: number, author
// login and association (the trust inputs), body, and head SHA.
func carriedExtPR(number int, login, association, body, headSHA string) *gh.PullRequest {
	pr := stackTestPR(number, login, association, body, false, false)
	pr.Head.SHA = gh.Ptr(headSHA)
	return pr
}

func TestExtendStackCarriedIndexDependsOnIsNotACarrierSignal(t *testing.T) {
	const member, contributor = config.AuthorAssociationMember, config.AuthorAssociationContributor

	t.Run("the stack's own Depends-on names its constituents", func(t *testing.T) {
		prs := []*gh.PullRequest{
			carriedExtPR(20, "lead", member, "Depends-on: #21, #22\n", "head20"),
			carriedExtPR(21, "alice", contributor, "", "head21"),
			carriedExtPR(22, "bob", contributor, "", "head22"),
		}
		carried, c := extendForTest(t, prs, map[int]int{})
		if len(carried) != 0 {
			t.Fatalf("carried = %v, want no carries: a Depends-on line is never a carry signal", carried)
		}
		if got, ok := c.StackCarriedIn("acme/app", 21); ok {
			t.Fatalf("StackCarriedIn(#21) = %+v, want not carried", got)
		}
	})

	t.Run("a declared carry always wins", func(t *testing.T) {
		prs := []*gh.PullRequest{
			carriedExtPR(30, "lead", member, "Carries: #31\n", "head30"),
			carriedExtPR(31, "alice", contributor, "", "head31"),
			carriedExtPR(32, "lead", member, "Depends-on: #31\n", "head32"),
		}
		carried, c := extendForTest(t, prs, map[int]int{31: 30})
		if carried[31] != 30 {
			t.Fatalf("carried = %v, want the declared carry by 30 to win over 32's Depends-on", carried)
		}
		if got, _ := c.StackCarriedIn("acme/app", 31); got.Via != "" {
			t.Fatalf("via = %q, want the declared carry to carry no Via", got.Via)
		}
	})

	t.Run("the same trust rule the body lines pass", func(t *testing.T) {
		prs := []*gh.PullRequest{
			carriedExtPR(40, "mallory", contributor, "Depends-on: #41, #42\n", "head40"),
			carriedExtPR(41, "alice", contributor, "", "head41"),
			carriedExtPR(42, "mallory", contributor, "", "head42"),
		}
		carried, _ := extendForTest(t, prs, map[int]int{})
		if len(carried) != 0 {
			t.Fatalf("carried = %v, want none: a Depends-on line is never a carry signal", carried)
		}
	})

	t.Run("a mutual Depends-on pair cancels", func(t *testing.T) {
		prs := []*gh.PullRequest{
			carriedExtPR(50, "lead", member, "Depends-on: #51\n", "head50"),
			carriedExtPR(51, "lead", member, "Depends-on: #50\n", "head51"),
		}
		if carried, _ := extendForTest(t, prs, map[int]int{}); len(carried) != 0 {
			t.Fatalf("carried = %v, want none: a mutual pair is a wiring mistake", carried)
		}
	})

	t.Run("cross-repo and missing targets are ignored", func(t *testing.T) {
		prs := []*gh.PullRequest{
			carriedExtPR(60, "lead", member, "Depends-on: other/app#61, #999\n", "head60"),
			carriedExtPR(61, "alice", contributor, "", "head61"),
		}
		if carried, _ := extendForTest(t, prs, map[int]int{}); len(carried) != 0 {
			t.Fatalf("carried = %v, want none: #999 is not open here and the other ref is cross-repo", carried)
		}
	})
}

// extendForTest runs the extension over prs with the containment signals
// left cold (no compare endpoint wired, so every candidate's fetch fails
// cheaply) and returns the combined index with the client that remembers
// it, so StackCarriedIn queries the same recognition.
func extendForTest(t *testing.T, prs []*gh.PullRequest, carried map[int]int) (map[int]int, *Client) {
	t.Helper()
	c := mustClient(t)
	return c.extendStackCarriedIndex(context.Background(), "acme", "app", "acme/app", prs, carried), c
}

// mustClient is a client over an empty fake GitHub: only the default
// branch resolves, so containment fetches fail cheaply unless a test wires
// compareCommits itself.
func mustClient(t *testing.T) *Client {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/acme/app", func(w http.ResponseWriter, _ *http.Request) {
		writeJSONStatus(w, http.StatusOK, map[string]any{"default_branch": "main"})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return NewClientForTest(ts.URL, "acme", []string{"app"}, slog.Default())
}

// stackContainmentTestServer fakes the two read endpoints the containment
// signal touches: the repository's default branch and the compare that
// lists a stack head's commits over it.
func stackContainmentTestServer(t *testing.T, compareCommits map[string][]string) (*Client, *[]string) {
	t.Helper()
	var compares []string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/acme/app", func(w http.ResponseWriter, _ *http.Request) {
		writeJSONStatus(w, http.StatusOK, map[string]any{"default_branch": "main"})
	})
	mux.HandleFunc("GET /repos/acme/app/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		basehead := r.PathValue("basehead")
		compares = append(compares, basehead)
		parts := strings.SplitN(basehead, "...", 2)
		if len(parts) != 2 {
			t.Errorf("compare basehead %q is not base...head", basehead)
		}
		commits := compareCommits[parts[1]]
		out := make([]map[string]any, 0, len(commits))
		for _, sha := range commits {
			out = append(out, map[string]any{"sha": sha})
		}
		writeJSONStatus(w, http.StatusOK, map[string]any{"status": "ahead", "ahead_by": len(commits), "commits": out})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return NewClientForTest(ts.URL, "acme", []string{"app"}, slog.Default()), &compares
}

func TestExtendStackCarriedIndexContainment(t *testing.T) {
	const member, contributor = config.AuthorAssociationMember, config.AuthorAssociationContributor
	resetStackContainmentCacheForTest()

	t.Run("a merge-assembly stack is recognized by git fact, no convention", func(t *testing.T) {
		resetStackContainmentCacheForTest()
		// Stack #70's head contains #71's and #72's head SHAs; #73's is not
		// contained. Nothing declares anything.
		c, compares := stackContainmentTestServer(t, map[string][]string{
			"stack70": {"stack70", "c71aaa", "c72aaa", "basefix"},
		})
		prs := []*gh.PullRequest{
			carriedExtPR(70, "lead", member, "", "stack70"),
			carriedExtPR(71, "alice", contributor, "", "c71aaa"),
			carriedExtPR(72, "bob", contributor, "", "c72aaa"),
			carriedExtPR(73, "carol", contributor, "", "c73aaa"),
		}
		carried := c.extendStackCarriedIndex(context.Background(), "acme", "app", "acme/app", prs, map[int]int{})
		if carried[71] != 70 || carried[72] != 70 {
			t.Fatalf("carried = %v, want #71 and #72 carried by the stack 70", carried)
		}
		if _, ok := carried[73]; ok {
			t.Fatal("#73 is not contained in the stack; it must not be carried")
		}
		if _, ok := carried[70]; ok {
			t.Fatal("the stack never carries itself")
		}
		if got, ok := c.StackCarriedIn("acme/app", 71); !ok || got.Stack != 70 || got.Via != CarriedViaContainment {
			t.Fatalf("StackCarriedIn(#71) = %+v %v, want stack 70 via sha-containment", got, ok)
		}
		if _, ok := c.StackCarriedIn("other/repo", 71); ok {
			t.Fatal("StackCarriedIn must be scoped to the repository")
		}
		// Every open PR is a containment candidate (no convention narrows
		// it); a cached head costs no second compare.
		if len(*compares) != 4 {
			t.Fatalf("compares = %v, want one per candidate stack", *compares)
		}
		c.extendStackCarriedIndex(context.Background(), "acme", "app", "acme/app", prs, map[int]int{})
		if len(*compares) != 4 {
			t.Fatalf("compares = %v after re-detection, want still four (cache hits)", *compares)
		}
	})

	t.Run("the same trust rule the body lines pass", func(t *testing.T) {
		resetStackContainmentCacheForTest()
		c, _ := stackContainmentTestServer(t, map[string][]string{
			"stack80": {"stack80", "c81aaa", "c82aaa"},
		})
		prs := []*gh.PullRequest{
			carriedExtPR(80, "mallory", contributor, "", "stack80"),
			carriedExtPR(81, "alice", contributor, "", "c81aaa"),
			carriedExtPR(82, "mallory", contributor, "", "c82aaa"),
		}
		carried := c.extendStackCarriedIndex(context.Background(), "acme", "app", "acme/app", prs, map[int]int{})
		if len(carried) != 1 || carried[82] != 80 {
			t.Fatalf("carried = %v, want only the untrusted stack's own PR #82 carried", carried)
		}
	})

	t.Run("a chain names the topmost stack, and a declared carry wins", func(t *testing.T) {
		resetStackContainmentCacheForTest()
		// A chain main -> #91 -> #92 -> stack #90: every level contains
		// #91's head, but the caption must name #90, the stack that is not
		// itself carried.
		c, _ := stackContainmentTestServer(t, map[string][]string{
			"head90": {"head90", "head91", "head92"},
			"head92": {"head92", "head91"},
		})
		prs := []*gh.PullRequest{
			carriedExtPR(90, "lead", member, "", "head90"),
			carriedExtPR(91, "alice", contributor, "", "head91"),
			carriedExtPR(92, "bob", contributor, "", "head92"),
		}
		carried := c.extendStackCarriedIndex(context.Background(), "acme", "app", "acme/app", prs, map[int]int{})
		if carried[91] != 90 || carried[92] != 90 {
			t.Fatalf("carried = %v, want both constituents named under the topmost stack 90", carried)
		}
		// A declared carry beats every containment-discovered carrier.
		declared := map[int]int{91: 95}
		prs = append(prs, carriedExtPR(95, "lead", member, "Carries: #91\n", "head95"))
		carried = c.extendStackCarriedIndex(context.Background(), "acme", "app", "acme/app", prs, declared)
		if carried[91] != 95 {
			t.Fatalf("carried = %v, want the declared carry by 95 to win", carried)
		}
	})

	t.Run("bounded per sweep, completed over the next", func(t *testing.T) {
		resetStackContainmentCacheForTest()
		compareCommits := map[string][]string{}
		prs := []*gh.PullRequest{}
		for i := 0; i < stackContainmentChecksPerSweep+3; i++ {
			head := "head" + string(rune('a'+i)) + "111"
			compareCommits[head] = []string{head}
			prs = append(prs, carriedExtPR(100+i, "lead", member, "", head))
		}
		c, compares := stackContainmentTestServer(t, compareCommits)
		c.extendStackCarriedIndex(context.Background(), "acme", "app", "acme/app", prs, map[int]int{})
		if len(*compares) != stackContainmentChecksPerSweep {
			t.Fatalf("compares = %d, want the per-sweep bound %d", len(*compares), stackContainmentChecksPerSweep)
		}
		c.extendStackCarriedIndex(context.Background(), "acme", "app", "acme/app", prs, map[int]int{})
		if len(*compares) != stackContainmentChecksPerSweep+3 {
			t.Fatalf("compares = %d after the second sweep, want the remaining 3", len(*compares))
		}
	})

	t.Run("disabled leaves the declared index untouched", func(t *testing.T) {
		resetStackContainmentCacheForTest()
		c, compares := stackContainmentTestServer(t, map[string][]string{"stackx": {"stackx"}})
		off := false
		c.SetStackCarriedConfig(func() bool { return off })
		prs := []*gh.PullRequest{
			carriedExtPR(1, "lead", member, "Depends-on: #2\n", "stackx"),
			carriedExtPR(2, "alice", contributor, "", "c2aaa"),
		}
		declared := map[int]int{2: 9}
		carried := c.extendStackCarriedIndex(context.Background(), "acme", "app", "acme/app", prs, declared)
		if len(carried) != 1 || carried[2] != 9 {
			t.Fatalf("carried = %v, want the declared carry only while disabled", carried)
		}
		if len(*compares) != 0 {
			t.Fatalf("compares = %v, want none while disabled", *compares)
		}
		// The remembered predicate still answers for the declared carries.
		if got, ok := c.StackCarriedIn("acme/app", 2); !ok || got.Stack != 9 {
			t.Fatalf("StackCarriedIn(#2) = %+v %v, want the declared stack 9", got, ok)
		}
		// Default (no predicate installed) is on: containment may add carries,
		// but a Depends-on line never does.
		c.SetStackCarriedConfig(nil)
		if carried := c.extendStackCarriedIndex(context.Background(), "acme", "app", "acme/app", prs, map[int]int{}); len(carried) != 0 {
			t.Fatalf("carried = %v, want none: a Depends-on line is never a carry signal", carried)
		}
	})
}

// hivecommons/hive#23328: the compare-API containment agrees with the
// classifier - an original whose head came to contain its adoption copy's
// never carries the copy that supersedes it; other contained PRs still are.
func TestExtendStackCarriedIndexSupersededOriginalNeverCarriesItsCopy(t *testing.T) {
	const contributor = config.AuthorAssociationContributor
	resetStackContainmentCacheForTest()
	c, _ := stackContainmentTestServer(t, map[string][]string{
		"head573": {"head577", "head580", "merge1", "head573"},
	})
	prs := []*gh.PullRequest{
		carriedExtPR(573, "alice", contributor, "", "head573"),
		carriedExtPR(577, "alice", contributor, "Supersedes #573 (adopted after review asks went unaddressed).\n", "head577"),
		carriedExtPR(580, "alice", contributor, "", "head580"),
	}
	carried := c.extendStackCarriedIndex(context.Background(), "acme", "app", "acme/app", prs, map[int]int{})
	if stack, ok := carried[577]; ok {
		t.Fatalf("adoption copy #577 carried in #%d, the original it supersedes", stack)
	}
	if carried[580] != 573 {
		t.Fatalf("carried = %v, want #580 still carried in #573 (the veto is per pair)", carried)
	}
	if got, ok := c.StackCarriedIn("acme/app", 577); ok {
		t.Fatalf("StackCarriedIn(#577) = %+v, want not carried", got)
	}
}

func TestExtendStackCarriedIndexStackedOnProseDoesNotOverrideDeclaredCarry(t *testing.T) {
	const member, contributor = config.AuthorAssociationMember, config.AuthorAssociationContributor
	resetStackContainmentCacheForTest()
	c, _ := stackContainmentTestServer(t, map[string][]string{
		"head20": {"head20", "head5"},
	})

	t.Run("prose alone vetoes the containment carry", func(t *testing.T) {
		prs := []*gh.PullRequest{
			carriedExtPR(20, "lead", member, "Built on top of #5.", "head20"),
			carriedExtPR(5, "alice", contributor, "", "head5"),
		}
		carried := c.extendStackCarriedIndex(context.Background(), "acme", "app", "acme/app", prs, map[int]int{})
		if len(carried) != 0 {
			t.Fatalf("carried = %v, want none: #20 lands after #5 and must not become its carrier", carried)
		}
	})

	t.Run("an explicit Carries declaration survives the same prose", func(t *testing.T) {
		prs := []*gh.PullRequest{
			carriedExtPR(20, "lead", member, "Built on top of #5.\n\nCarries #5", "head20"),
			carriedExtPR(5, "alice", contributor, "", "head5"),
		}
		// detectStackedPRs puts trusted declared carries in the index before
		// the containment extension runs.
		carried := c.extendStackCarriedIndex(context.Background(), "acme", "app", "acme/app", prs, map[int]int{5: 20})
		if carried[5] != 20 {
			t.Fatalf("carried = %v, want the explicit declaration of #20 to carry #5", carried)
		}
		if got, ok := c.StackCarriedIn("acme/app", 5); !ok || got.Stack != 20 || got.Via != "" {
			t.Fatalf("StackCarriedIn(#5) = %+v %v, want declared carry by #20 with no containment Via", got, ok)
		}
	})
}

func TestExtendStackCarriedIndexLandsAfterIsTransitive(t *testing.T) {
	const member, contributor = config.AuthorAssociationMember, config.AuthorAssociationContributor

	t.Run("stacked-on chain vetoes a containment carry of the bottom PR", func(t *testing.T) {
		resetStackContainmentCacheForTest()
		// #516 is stacked on #487, which is stacked on #483. #516's head
		// contains #483's head, but the whole chain lands after #483, so the
		// containment extension must not make #516 the carrier of #483
		// (hivecommons/hive#22841).
		c, _ := stackContainmentTestServer(t, map[string][]string{
			"head516": {"head516", "head487", "head483"},
			"head487": {"head487", "head483"},
		})
		prs := []*gh.PullRequest{
			carriedExtPR(516, "lead", member, "Stacked on #487.", "head516"),
			carriedExtPR(487, "lead", member, "Stacked on #483.", "head487"),
			carriedExtPR(483, "alice", contributor, "", "head483"),
		}
		carried := c.extendStackCarriedIndex(context.Background(), "acme", "app", "acme/app", prs, map[int]int{})
		if len(carried) != 0 {
			t.Fatalf("carried = %v, want none: #516 and #487 both land after #483", carried)
		}
		if got, ok := c.StackCarriedIn("acme/app", 483); ok {
			t.Fatalf("StackCarriedIn(#483) = %+v, want not carried", got)
		}
	})

	t.Run("depends-on chain vetoes a containment carry of the bottom PR", func(t *testing.T) {
		resetStackContainmentCacheForTest()
		// Depends-on has the same direct-only gap: #516 must land after #487,
		// which must land after #483, so containment must not sideline #483
		// behind #516 either.
		c, _ := stackContainmentTestServer(t, map[string][]string{
			"head516": {"head516", "head487", "head483"},
			"head487": {"head487", "head483"},
		})
		prs := []*gh.PullRequest{
			carriedExtPR(516, "lead", member, "Depends-on: #487\n", "head516"),
			carriedExtPR(487, "lead", member, "Depends-on: #483\n", "head487"),
			carriedExtPR(483, "alice", contributor, "", "head483"),
		}
		carried := c.extendStackCarriedIndex(context.Background(), "acme", "app", "acme/app", prs, map[int]int{})
		if len(carried) != 0 {
			t.Fatalf("carried = %v, want none: the Depends-on chain lands after #483", carried)
		}
	})

	t.Run("a transitive chain does not veto an unrelated contained PR", func(t *testing.T) {
		resetStackContainmentCacheForTest()
		c, _ := stackContainmentTestServer(t, map[string][]string{
			"head516": {"head516", "head487", "head483", "head999"},
		})
		prs := []*gh.PullRequest{
			carriedExtPR(516, "lead", member, "Stacked on #487.", "head516"),
			carriedExtPR(487, "lead", member, "Stacked on #483.", "head487"),
			carriedExtPR(483, "alice", contributor, "", "head483"),
			carriedExtPR(999, "bob", contributor, "", "head999"),
		}
		carried := c.extendStackCarriedIndex(context.Background(), "acme", "app", "acme/app", prs, map[int]int{})
		if carried[999] != 516 {
			t.Fatalf("carried = %v, want #999 still carried by the trusted stack #516", carried)
		}
		if _, ok := carried[483]; ok {
			t.Fatalf("carried = %v, #483 must stay actionable", carried)
		}
	})
}

// hivecommons/hive#23498: a stack head on unrelated history to the
// default branch makes GitHub's compare answer 404 "No common ancestor"
// - an immutable verdict for that (base, head) pair, not a transient
// failure. Recognition must treat it as an empty containment read (and
// cache it like a successful read) instead of warning "could not read
// the stack head's commits; retrying next sweep" and re-comparing on
// every enumeration (113 warnings in 10m for one head).
func TestExtendStackCarriedIndexNoCommonAncestorCompareIsNotRetried(t *testing.T) {
	const member, contributor = config.AuthorAssociationMember, config.AuthorAssociationContributor
	resetStackContainmentCacheForTest()
	var logBuf bytes.Buffer
	var compares []string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/acme/app", func(w http.ResponseWriter, _ *http.Request) {
		writeJSONStatus(w, http.StatusOK, map[string]any{"default_branch": "mirror-info"})
	})
	mux.HandleFunc("GET /repos/acme/app/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		basehead := r.PathValue("basehead")
		compares = append(compares, basehead)
		parts := strings.SplitN(basehead, "...", 2)
		if len(parts) != 2 {
			t.Errorf("compare basehead %q is not base...head", basehead)
			return
		}
		if parts[1] == "orphan90" {
			writeJSONStatus(w, http.StatusNotFound, map[string]any{
				"message": "404 No common ancestor between mirror-info and orphan90",
			})
			return
		}
		writeJSONStatus(w, http.StatusOK, map[string]any{
			"status": "ahead", "ahead_by": 1,
			"commits": []map[string]any{{"sha": parts[1]}},
		})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	c := NewClientForTest(ts.URL, "acme", []string{"app"},
		slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	prs := []*gh.PullRequest{
		carriedExtPR(90, "lead", member, "", "orphan90"),
		carriedExtPR(91, "alice", contributor, "", "c91aaa"),
	}
	for sweep := range 2 {
		carried := c.extendStackCarriedIndex(context.Background(), "acme", "app", "acme/app", prs, map[int]int{})
		if len(carried) != 0 {
			t.Fatalf("sweep %d: carried = %v, want none: an orphan head contains nothing over the default branch", sweep, carried)
		}
	}
	orphanCompares := 0
	for _, basehead := range compares {
		if strings.HasSuffix(basehead, "...orphan90") {
			orphanCompares++
		}
	}
	if orphanCompares != 1 {
		t.Fatalf("compares for the orphan head = %d (%v), want exactly one: the no-common-ancestor verdict is cached, not retried every sweep", orphanCompares, compares)
	}
	if strings.Contains(logBuf.String(), "could not read the stack head's commits") {
		t.Fatalf("logs = %q, want no containment warning for a permanent no-common-ancestor verdict", logBuf.String())
	}

	// Only the exact 404 verdict is permanent; other failures keep the
	// warn-and-retry path.
	notFound := func(code int, message string) error {
		return &gh.ErrorResponse{Response: &http.Response{StatusCode: code}, Message: message}
	}
	if !isNoCommonAncestorCompareError(notFound(http.StatusNotFound, "404 No common ancestor between mirror-info and orphan90")) {
		t.Fatal("typed 404 no-common-ancestor must be recognised")
	}
	if !isNoCommonAncestorCompareError(fmt.Errorf("comparing acme/app mirror-info...orphan90: %w",
		notFound(http.StatusNotFound, "404 No common ancestor between mirror-info and orphan90"))) {
		t.Fatal("wrapped 404 no-common-ancestor must be recognised")
	}
	if isNoCommonAncestorCompareError(notFound(http.StatusNotFound, "Not Found")) {
		t.Fatal("a plain 404 is not a no-common-ancestor verdict and must stay retryable")
	}
	if isNoCommonAncestorCompareError(notFound(http.StatusInternalServerError, "No common ancestor between a and b")) {
		t.Fatal("a 500 mentioning no common ancestor is not the permanent 404 verdict")
	}
	if isNoCommonAncestorCompareError(errors.New("boom")) {
		t.Fatal("an untyped failure is not a no-common-ancestor verdict")
	}
}

func TestStackCarriedInNilSafe(t *testing.T) {
	var c *Client
	if _, ok := c.StackCarriedIn("acme/app", 1); ok {
		t.Fatal("nil client must carry nothing")
	}
	c = NewClientForTest("http://example.test", "acme", []string{"app"}, slog.Default())
	if _, ok := c.StackCarriedIn("acme/app", 1); ok {
		t.Fatal("a client with no recognition recorded must carry nothing")
	}
}

// stackTestPR is one open PR for the extension's tests: same-repo head,
// configurable author, association and body.
func stackTestPR(number int, login, association, body string, draft, fork bool) *gh.PullRequest {
	headRepo := "acme/app"
	if fork {
		headRepo = login + "/app"
	}
	return &gh.PullRequest{
		Number:            gh.Ptr(number),
		Body:              gh.Ptr(body),
		Draft:             gh.Ptr(draft),
		AuthorAssociation: gh.Ptr(association),
		User:              &gh.User{Login: gh.Ptr(login), Type: gh.Ptr("User")},
		Head:              &gh.PullRequestBranch{Ref: gh.Ptr("stack"), Repo: &gh.Repository{FullName: gh.Ptr(headRepo)}},
		Base:              &gh.PullRequestBranch{Ref: gh.Ptr("main"), Repo: &gh.Repository{FullName: gh.Ptr("acme/app")}},
	}
}
