package automerge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/mergestack"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// stackHub is GitHub reduced to what a merge touches: commits with parents
// and trees, branches, check runs per commit and pull requests. A tree is a
// function of the tree below and the head merged onto it. It fails the test
// on any write to a pull request's branch or to the base, and on any merge
// that lands a tree whose required check never passed.
type stackHub struct {
	t        *testing.T
	mu       sync.Mutex
	trees    map[string]string
	parents  map[string][]string
	messages map[string]string
	branches map[string]string
	checks   map[string]string // commit -> success, failure, skipped, "" (not reported)
	prs      map[int]*stackPR
	// files is a pull request's changed paths by number; one shared path
	// when a number is not listed, so every fixture is one merge train.
	files    map[int][]string
	conflict map[string]bool
	seq      int
	calls    map[string]int
	merged   []int
	// allowUntested turns off the landed-tree assertion.
	allowUntested bool
	// strict: GitHub requires up-to-date branches.
	strict bool
}

type stackPR struct {
	number  int
	head    string
	open    bool
	fork    bool
	created time.Time
	labels  []string
	// mergedOn is the base tip the pull request merged onto. GitHub does not
	// move a merged pull request's base.sha with the branch.
	mergedOn string
	// queuedBy is the merger whose queue approval stands on the head.
	queuedBy string
}

func newStackHub(t *testing.T, prs int) (*stackHub, *httptest.Server) {
	h := &stackHub{t: t, trees: map[string]string{"c0": "T0"}, parents: map[string][]string{}, messages: map[string]string{},
		branches: map[string]string{"main": "c0"}, checks: map[string]string{}, prs: map[int]*stackPR{}, files: map[int][]string{},
		conflict: map[string]bool{}, calls: map[string]int{}}
	opened := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	for n := 1; n <= prs; n++ {
		h.prs[n] = &stackPR{number: n, open: true, created: opened.Add(time.Duration(n) * time.Minute)}
		h.push(n)
	}
	h.outside("o1") // every pull request is one commit behind
	srv := httptest.NewServer(http.HandlerFunc(h.serve))
	t.Cleanup(srv.Close)
	return h, srv
}

// push gives n a new head, green on its own, based on the base's first commit.
func (h *stackHub) push(n int) {
	h.seq++
	head := fmt.Sprintf("h%d-%d", n, h.seq)
	h.trees[head], h.parents[head], h.checks[head] = "T0+"+head, []string{"c0"}, "success"
	h.prs[n].head = head
}

func (h *stackHub) newCommit(tree, message string, parents ...string) string {
	h.seq++
	c := fmt.Sprintf("c%d", h.seq)
	h.trees[c], h.parents[c], h.messages[c] = tree, parents, message
	return c
}

// outside lands something the stack knows nothing about.
func (h *stackHub) outside(what string) {
	tip := h.branches["main"]
	h.branches["main"] = h.newCommit("("+h.trees[tip]+"+"+what+")", what, tip)
}

func (h *stackHub) contains(tip, commit string) bool {
	if tip == commit {
		return true
	}
	return slices.ContainsFunc(h.parents[tip], func(p string) bool { return h.contains(p, commit) })
}

// mergeTree is the tree of merging head onto commit below.
func (h *stackHub) mergeTree(below, head string) string {
	if h.contains(head, below) {
		return h.trees[head]
	}
	return "(" + h.trees[below] + "+" + head + ")"
}

func (h *stackHub) testedTrees() map[string]bool {
	out := map[string]bool{}
	for c, s := range h.checks {
		if s == "success" {
			out[h.trees[c]] = true
		}
	}
	return out
}

func (h *stackHub) trainRefs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for b := range h.branches {
		if b != "main" {
			out = append(out, b)
		}
	}
	slices.Sort(out)
	return out
}

// setRefChecks reports state on every ref that has none, or on the ref of
// one member.
func (h *stackHub) setRefChecks(c *Engine, number int, state string) {
	h.t.Helper()
	st, _ := c.preparationStore().trainStacks().store.Load(preparationKey("acme", "widget", "main"))
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range st.Slots {
		if number == 0 && h.checks[s.Commit] == "" || s.Number == number {
			h.checks[s.Commit] = state
		}
	}
}

func (h *stackHub) prJSON(p *stackPR) map[string]any {
	state, mergeable := "open", "clean"
	if !p.open {
		state = "closed"
	}
	tip := h.branches["main"]
	if h.strict && !h.contains(p.head, tip) {
		mergeable = "behind"
	}
	test := "test-" + tip + "-" + p.head
	h.trees[test], h.parents[test] = h.mergeTree(tip, p.head), []string{tip, p.head}
	headRepo := "acme/widget"
	if p.fork {
		headRepo = "someone/widget"
	}
	baseSHA := tip
	if p.mergedOn != "" {
		baseSHA = p.mergedOn
	}
	labels := []map[string]string{}
	for _, l := range p.labels {
		labels = append(labels, map[string]string{"name": l})
	}
	return map[string]any{"number": p.number, "state": state, "title": "stack fixture", "mergeable": true, "mergeable_state": mergeable, "merge_commit_sha": test,
		"created_at": p.created.Format(time.RFC3339), "user": map[string]string{"login": testHiveAppBotLogin}, "labels": labels,
		"head": map[string]any{"sha": p.head, "ref": "topic-" + strconv.Itoa(p.number), "repo": map[string]string{"full_name": headRepo}},
		"base": map[string]any{"ref": "main", "sha": baseSHA, "repo": map[string]string{"full_name": "acme/widget"}}}
}

func (h *stackHub) serve(w http.ResponseWriter, r *http.Request) {
	if servePRCommitsSigned(w, r) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	reply := func(status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if body != nil {
			_ = json.NewEncoder(w).Encode(body)
		}
	}
	var body map[string]any
	if r.Method != http.MethodGet {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	str := func(k string) string { s, _ := body[k].(string); return s }
	path := strings.TrimPrefix(r.URL.Path, "/repos/acme/widget/")
	seg := strings.Split(path, "/")
	h.calls[r.Method+" "+seg[0]]++
	commitJSON := func(sha string) map[string]any {
		ps := []map[string]string{}
		for _, p := range h.parents[sha] {
			ps = append(ps, map[string]string{"sha": p})
		}
		return map[string]any{"sha": sha, "tree": map[string]string{"sha": h.trees[sha]}, "parents": ps, "message": h.messages[sha]}
	}
	switch {
	case r.Method == http.MethodGet && seg[0] == "pulls" && len(seg) == 2:
		n, _ := strconv.Atoi(seg[1])
		reply(200, h.prJSON(h.prs[n]))
	case r.Method == http.MethodGet && seg[0] == "pulls" && seg[2] == "reviews":
		n, _ := strconv.Atoi(seg[1])
		reviews := []any{}
		if h.prs[n].queuedBy != "" {
			reviews = append(reviews, map[string]any{"state": "APPROVED", "commit_id": h.prs[n].head, "user": map[string]string{"login": testHiveAppBotLogin},
				"body": "Approved by @" + h.prs[n].queuedBy + " for Hive auto-merge on green CI."})
		}
		reply(200, reviews)
	case r.Method == http.MethodGet && seg[0] == "pulls" && seg[2] == "files":
		n, _ := strconv.Atoi(seg[1])
		names := h.files[n]
		if len(names) == 0 {
			names = []string{"pkg/shared.go"}
		}
		list := []map[string]string{}
		for _, name := range names {
			list = append(list, map[string]string{"filename": name})
		}
		reply(200, list)
	case r.Method == http.MethodPut && seg[0] == "pulls" && seg[2] == "merge":
		n, _ := strconv.Atoi(seg[1])
		p := h.prs[n]
		tip := h.branches["main"]
		if str("sha") != p.head || !p.open || (h.strict && !h.contains(p.head, tip)) {
			reply(http.StatusConflict, map[string]string{"message": "Head branch was modified"})
			return
		}
		tree := h.mergeTree(tip, p.head)
		if !h.allowUntested && !h.testedTrees()[tree] {
			h.t.Errorf("#%d merged and main now has tree %s, on which the required check never passed", n, tree)
		}
		parents := []string{tip}
		if str("merge_method") == "merge" {
			parents = append(parents, p.head)
		}
		h.branches["main"] = h.newCommit(tree, "merge", parents...)
		p.open, p.mergedOn = false, tip
		h.merged = append(h.merged, n)
		reply(200, map[string]any{"merged": true, "sha": h.branches["main"]})
	case r.Method == http.MethodPut && seg[0] == "pulls" && seg[2] == "update-branch":
		n, _ := strconv.Atoi(seg[1])
		tip := h.branches["main"]
		h.prs[n].head = h.newCommit(h.mergeTree(tip, h.prs[n].head), "refresh", h.prs[n].head, tip)
		reply(http.StatusAccepted, map[string]string{"message": "Updating pull request branch."})
	case r.Method == http.MethodGet && seg[0] == "branches" && len(seg) == 2:
		c := commitJSON(h.branches[seg[1]])
		reply(200, map[string]any{"name": seg[1], "commit": map[string]any{"sha": c["sha"], "commit": map[string]any{"tree": c["tree"]}}})
	case r.Method == http.MethodGet && seg[0] == "branches":
		reply(404, map[string]string{"message": "Branch not protected"})
	case r.Method == http.MethodGet && seg[0] == "rules":
		reply(200, []any{})
	case r.Method == http.MethodGet && seg[0] == "compare":
		base, head, _ := strings.Cut(seg[1], "...")
		from := base
		if tip, ok := h.branches[base]; ok {
			from = tip
		}
		status, behind := "diverged", 1
		switch {
		case h.contains(head, from):
			// head has from's whole history: ahead of it, or the same commit.
			status, behind = "ahead", 0
			if head == from {
				status = "identical"
			}
		case h.contains(from, head):
			status = "behind"
		}
		reply(200, map[string]any{"status": status, "behind_by": behind, "ahead_by": 1})
	case r.Method == http.MethodGet && seg[0] == "commits" && seg[2] == "status":
		reply(200, map[string]any{"state": "success", "total_count": 0, "statuses": []any{}})
	case r.Method == http.MethodGet && seg[0] == "commits" && seg[2] == "check-runs":
		runs := []map[string]string{}
		if s := h.checks[seg[1]]; s != "" {
			runs = append(runs, map[string]string{"name": "build", "status": "completed", "conclusion": s})
		}
		reply(200, map[string]any{"total_count": len(runs), "check_runs": runs})
	case r.Method == http.MethodGet && seg[0] == "actions":
		reply(200, map[string]any{"total_count": 1, "workflow_runs": []map[string]any{{"id": 9, "status": "in_progress", "head_sha": r.URL.Query().Get("head_sha")}}})
	case r.Method == http.MethodPost && seg[0] == "actions":
		reply(http.StatusAccepted, map[string]any{})
	case r.Method == http.MethodGet && path == "git/commits/"+seg[len(seg)-1]:
		reply(200, commitJSON(seg[2]))
	case r.Method == http.MethodPost && path == "git/commits":
		var parents []string
		for _, p := range body["parents"].([]any) {
			parents = append(parents, p.(string))
		}
		reply(201, commitJSON(h.newCommit(str("tree"), str("message"), parents...)))
	case r.Method == http.MethodPost && path == "git/refs":
		ref := strings.TrimPrefix(str("ref"), "refs/heads/")
		if !strings.HasPrefix(ref, "hive-train/") && !strings.HasPrefix(ref, "hive-train-scratch/") {
			h.t.Errorf("created branch %q outside the reserved namespaces", ref)
		}
		if _, taken := h.branches[ref]; taken {
			reply(422, map[string]string{"message": "Reference already exists"})
			return
		}
		h.branches[ref] = str("sha")
		if strings.HasPrefix(ref, "hive-train-scratch/") && !strings.Contains(h.messages[str("sha")], "[skip ci]") {
			h.t.Errorf("scratch branch created on %q, which starts CI", h.messages[str("sha")])
		}
		reply(201, map[string]any{"ref": str("ref"), "object": map[string]string{"sha": str("sha")}})
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "git/refs/heads/"):
		ref := strings.TrimPrefix(path, "git/refs/heads/")
		if !strings.HasPrefix(ref, "hive-train/") && !strings.HasPrefix(ref, "hive-train-scratch/") {
			h.t.Errorf("deleted branch %q", ref)
		}
		if _, ok := h.branches[ref]; !ok {
			reply(422, map[string]string{"message": "Reference does not exist"})
			return
		}
		delete(h.branches, ref)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && path == "merges":
		ref, head := str("base"), str("head")
		if !strings.HasPrefix(ref, "hive-train-scratch/") {
			h.t.Errorf("merged into branch %q", ref)
		}
		tip := h.branches[ref]
		if h.conflict[head] && h.trees[tip] != h.trees[h.branches["main"]] {
			reply(http.StatusConflict, map[string]string{"message": "Merge conflict"})
			return
		}
		c := h.newCommit(h.mergeTree(tip, head), str("commit_message"), tip, head)
		h.branches[ref] = c
		j := commitJSON(c)
		reply(201, map[string]any{"sha": c, "commit": map[string]any{"tree": j["tree"]}})
	default:
		h.t.Errorf("unexpected request %s %s", r.Method, r.URL)
		reply(404, map[string]string{"message": "Not Found"})
	}
}

// stackSource opts acme/widget in.
type stackSource struct{ policy MergeTrainStackPolicy }

func (s *stackSource) MergeTrainStack(repo string) MergeTrainStackPolicy {
	if !strings.EqualFold(repo, "acme/widget") {
		return MergeTrainStackPolicy{}
	}
	return s.policy
}

type stackLane struct {
	t    *testing.T
	hub  *stackHub
	url  string
	c    *Engine
	src  *stackSource
	dir  string
	now  time.Time
	logs *bytes.Buffer
}

func newStackLane(t *testing.T, prs int) *stackLane {
	hub, srv := newStackHub(t, prs)
	l := &stackLane{t: t, hub: hub, url: srv.URL, now: time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC), logs: &bytes.Buffer{},
		src: &stackSource{policy: MergeTrainStackPolicy{Enabled: true, RequiredChecks: []string{"build"}, Depth: 3}}}
	l.start()
	return l
}

// start is a hive process: with dir set only that directory survives it.
func (l *stackLane) start() {
	c := preparationEngine(l.url, NewBasePreparationStore(l.dir))
	c.now = func() time.Time { return l.now }
	c.logger = slog.New(slog.NewTextHandler(l.logs, nil))
	c.stageStore = stagelabels.NewStore("", c.now)
	c.requiredChecksForRepo = func(string) (map[string]bool, bool) { return map[string]bool{"build": true}, true }
	c.mergeTrainPolicy = func() MergeTrainPolicy {
		p := DefaultMergeTrainPolicy
		if l.src != nil {
			p.Stack = l.src
		}
		return p
	}
	l.c = c
}

// evaluate runs the self-authored lane on n and records its verdict, as the
// sweep does.
func (l *stackLane) evaluate(n int) string {
	l.t.Helper()
	l.hub.mu.Lock()
	raw, _ := json.Marshal(l.hub.prJSON(l.hub.prs[n]))
	l.hub.mu.Unlock()
	var pr gh.PullRequest
	if err := json.Unmarshal(raw, &pr); err != nil {
		l.t.Fatal(err)
	}
	ev, reason, err := l.c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", n, true)
	if err != nil {
		l.t.Fatalf("#%d: %s: %v", n, reason, err)
	}
	l.c.recordStage(stageLaneSelf, "acme/widget", "acme", "widget", &pr, reason, ev.MergeSHA != "", nil)
	if ev.MergeSHA != "" {
		return "merged"
	}
	return reason
}

// pass evaluates every open pull request in the given order, or by number.
func (l *stackLane) pass(order ...int) map[int]string {
	l.t.Helper()
	if len(order) == 0 {
		l.hub.mu.Lock()
		for n := range l.hub.prs {
			order = append(order, n)
		}
		l.hub.mu.Unlock()
		slices.Sort(order)
	}
	out := map[int]string{}
	for _, n := range order {
		l.hub.mu.Lock()
		open := l.hub.prs[n].open
		l.hub.mu.Unlock()
		if open {
			out[n] = l.evaluate(n)
		}
	}
	return out
}

func (l *stackLane) tick() { l.now = l.now.Add(DefaultMergeTrainStackCheckEvery) }

func (l *stackLane) ledger() mergestack.Stack {
	st, err := l.c.preparationStore().trainStacks().store.Load(preparationKey("acme", "widget", "main"))
	if err != nil {
		l.t.Fatal(err)
	}
	return st
}

func (l *stackLane) stacked() []int {
	var out []int
	for _, s := range l.ledger().Slots {
		out = append(out, s.Number)
	}
	return out
}

func (l *stackLane) heads() map[int]string {
	l.hub.mu.Lock()
	defer l.hub.mu.Unlock()
	out := map[int]string{}
	for n, p := range l.hub.prs {
		out[n] = p.head
	}
	return out
}

// build runs the passes that gather the members and build the refs.
func (l *stackLane) build(order ...int) {
	l.t.Helper()
	l.pass(order...)
	l.tick()
	l.pass(order...)
}

// Three behind, ready pull requests: one CI cycle on the refs, three merges in
// one pass, no head on any of them, and nothing left behind. It also pins the
// API calls that costs.
func TestMergeTrainStackMergesDepthMembersPerCycleWithoutANewHead(t *testing.T) {
	l := newStackLane(t, 3)
	before := l.heads()
	if got := l.pass(); got[1] != "base-refresh:stack:waiting:0/0::" {
		t.Fatalf("while the members gather: %v", got)
	}
	l.tick()
	got := l.pass()
	if got[3] != "base-refresh:stack:testing:3/3:1+2:" && got[3] != "base-refresh:stack:no-proof:3/3:1+2:build" {
		t.Fatalf("after the build: %v", got)
	}
	if refs := l.hub.trainRefs(); len(refs) != 3 || !strings.HasPrefix(refs[0], "hive-train/main/") {
		t.Fatalf("refs %v", refs)
	}
	l.hub.setRefChecks(l.c, 0, "success")
	l.tick()
	if got := l.pass(); got[1] != "merged" || got[2] != "merged" || got[3] != "merged" {
		t.Fatalf("after CI: %v\n%s", got, l.logs)
	}
	if !slices.Equal(l.hub.merged, []int{1, 2, 3}) {
		t.Fatalf("merged %v", l.hub.merged)
	}
	for n, head := range l.heads() {
		if head != before[n] {
			t.Fatalf("#%d got a new head", n)
		}
	}
	if m := l.ledger().Metrics; m != (mergestack.Metrics{Rounds: 1, RefsBuilt: 3, Merged: 3}) {
		t.Fatalf("metrics %+v", m)
	}
	if refs := l.hub.trainRefs(); len(refs) != 0 {
		t.Fatalf("refs left %v", refs)
	}
	// Writes per merged pull request: two commits, two branches created (the
	// scratch one and the ref), one merge, two branches deleted.
	if c := l.hub.calls; c["POST git"] != 3*4 || c["POST merges"] != 3 || c["DELETE git"] != 3*2 || c["POST actions"] != 0 {
		t.Fatalf("writes %v", c)
	}
	for _, want := range []string{"event=build", "event=proof", "event=merge", "event=landed", "heads_pushed=0"} {
		if !strings.Contains(l.logs.String(), want) {
			t.Fatalf("no %q in the log:\n%s", want, l.logs)
		}
	}
}

// Nothing merges on a stack an outside merge or a push made stale.
func TestMergeTrainStackOutsideMergeAndPushVoidProofs(t *testing.T) {
	l := newStackLane(t, 3)
	l.build()
	l.hub.setRefChecks(l.c, 0, "success")
	l.tick()
	l.hub.outside("person") // before any lane looks again
	if got := l.pass(); len(l.hub.merged) != 0 || strings.Contains(fmt.Sprint(got), "merged") {
		t.Fatalf("merged on a stale stack: %v", got)
	}
	l.hub.setRefChecks(l.c, 0, "success")
	l.tick()
	// The proofs are read and #1 merges; #2 is pushed before its turn.
	if l.evaluate(1) != "merged" {
		t.Fatal("#1 did not merge on its rebuilt proof")
	}
	l.hub.push(2)
	if got := l.evaluate(2); got == "merged" {
		t.Fatal("#2 merged at a head no ref was built from")
	}
	if got := l.evaluate(3); got == "merged" {
		t.Fatal("#3 merged on a proof built on the old #2")
	}
	l.tick()
	l.pass()
	l.hub.setRefChecks(l.c, 0, "success")
	l.tick()
	l.pass()
	l.pass()
	if len(l.hub.merged) != 3 {
		t.Fatalf("merged %v in the end\n%s", l.hub.merged, l.logs)
	}
}

// An outside merge between the gate and the merge call is caught by the check
// that runs last.
func TestMergeTrainStackLastCheckBeforeTheMerge(t *testing.T) {
	l := newStackLane(t, 1)
	l.build()
	l.hub.setRefChecks(l.c, 0, "success")
	l.tick()
	l.c.approvalDesk = func(context.Context, hgithub.ApprovalDeskRequest) (bool, string) {
		l.hub.mu.Lock()
		defer l.hub.mu.Unlock()
		l.hub.outside("raced") // after currentBaseGate said yes
		return true, ""
	}
	if got := l.evaluate(1); got != "base-refresh:stack:refused:0/0::base-tree-is-not-the-tree-the-ref-was-built-on" || len(l.hub.merged) != 0 {
		t.Fatalf("got %q, merged %v", got, l.hub.merged)
	}
}

// stackLanePR decodes the hub's pull request payload, as the sweep does.
func stackLanePR(l *stackLane, n int) *gh.PullRequest {
	l.t.Helper()
	l.hub.mu.Lock()
	raw, _ := json.Marshal(l.hub.prJSON(l.hub.prs[n]))
	l.hub.mu.Unlock()
	var pr gh.PullRequest
	if err := json.Unmarshal(raw, &pr); err != nil {
		l.t.Fatal(err)
	}
	return &pr
}

// stackLanePutMerge lands n the way a merge outside the lanes does: the REST
// call MergePRVia issues. The hub fails the test on any landing whose tree
// the required check never passed.
func stackLanePutMerge(l *stackLane, n int, head string) {
	l.t.Helper()
	body, _ := json.Marshal(map[string]string{"sha": head, "merge_method": "squash"})
	req, err := http.NewRequest(http.MethodPut, l.url+"/repos/acme/widget/pulls/"+strconv.Itoa(n)+"/merge", bytes.NewReader(body))
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		l.t.Fatalf("PUT merge of #%d: %s", n, res.Status)
	}
}

// stackLaneGateAdmitted asks the lane's current-base gate for n under the
// destination lease the sweep holds, the state a relay request is answered
// from: the gate advances the stack (judging the refs) and says whether the
// ref stands in for a current head.
func stackLaneGateAdmitted(l *stackLane, n int, head string) (reason string, handled bool) {
	l.t.Helper()
	ctx, release, err := l.c.acquireDestinationMerge(context.Background(), "acme", "widget", n)
	if err != nil {
		l.t.Fatalf("destination lease for #%d: %v", n, err)
	}
	defer release()
	reason, handled, err = l.c.mergeTrainStackGate(ctx, "acme", "widget", "main", n, head, stackLanePR(l, n), stageLaneSelf, false)
	if err != nil {
		l.t.Fatalf("gate for #%d: %v", n, err)
	}
	return reason, handled
}

// A merge that lands outside the engine's lanes — the hive-merge relay, the
// dashboard's merge-now — is held to the same last check through
// MergeTrainLastCheck (hivecommons/hive#26341): a base that moved after the
// gate said yes is refused with the stack's reason, a merge that passes is
// recorded by MergeTrainLanded so the members behind keep their proofs, and a
// repository that did not opt in answers nil.
func TestMergeTrainLandCheckHoldsOutsideMergesToTheTestedTree(t *testing.T) {
	// The relay's flow: the lane gate said yes, then the base moved before
	// the merge call. The last check refuses with the stack's reason and
	// nothing merges.
	l := newStackLane(t, 3)
	l.build()
	l.hub.setRefChecks(l.c, 0, "success")
	l.tick()
	head1 := l.heads()[1]
	if reason, handled := stackLaneGateAdmitted(l, 1, head1); reason != "" || !handled {
		t.Fatalf("gate = %q, %v, want the ref standing in for a current head", reason, handled)
	}
	l.hub.outside("raced")
	err := l.c.MergeTrainLastCheck(context.Background(), "acme/widget", 1, head1, "squash", hgithub.PRAuditPathRelay)
	var refused *hgithub.MergeTrainStackRefusal
	if !errors.As(err, &refused) || refused.Reason != "base-refresh:stack:refused:0/0::base-tree-is-not-the-tree-the-ref-was-built-on" {
		t.Fatalf("err = %v, want the stack's refusal naming the base tree", err)
	}
	if len(l.hub.merged) != 0 {
		t.Fatalf("merged %v", l.hub.merged)
	}

	// A fresh stack, proven green: the last check passes the first member,
	// the outside merge lands the tested tree, MergeTrainLanded records it,
	// and #2 merges on its own proof with no new head and no new CI.
	l2 := newStackLane(t, 2)
	l2.build()
	l2.hub.setRefChecks(l2.c, 0, "success")
	l2.tick()
	head := l2.heads()[1]
	if reason, handled := stackLaneGateAdmitted(l2, 1, head); reason != "" || !handled {
		t.Fatalf("gate = %q, %v, want the ref standing in for a current head", reason, handled)
	}
	if err := l2.c.MergeTrainLastCheck(context.Background(), "acme/widget", 1, head, "squash", hgithub.PRAuditPathRelay); err != nil {
		t.Fatalf("last check: %v", err)
	}
	stackLanePutMerge(l2, 1, head)
	l2.c.MergeTrainLanded(context.Background(), "acme/widget", 1)
	if got := l2.evaluate(2); got != "merged" {
		t.Fatalf("#2 after the recorded outside merge of #1: %q\n%s", got, l2.logs)
	}

	// A repository that did not opt in answers nil: today's behaviour.
	l3 := newStackLane(t, 1)
	l3.src.policy.Enabled = false
	if err := l3.c.MergeTrainLastCheck(context.Background(), "acme/widget", 1, l3.heads()[1], "squash", hgithub.PRAuditPathRelay); err != nil {
		t.Fatalf("err = %v, want nil on a repository that did not opt in", err)
	}
}

// The failed member goes back to its lane with the check named on its row;
// the one ahead merges, the ones behind are rebuilt without it.
func TestMergeTrainStackEjectsAndRebuilds(t *testing.T) {
	l := newStackLane(t, 3)
	l.c.stageStore.Observe(stagelabels.Key("acme/widget", 2), stagelabels.ReviewPending, "")
	l.build()
	l.hub.setRefChecks(l.c, 2, "failure")
	l.hub.setRefChecks(l.c, 0, "success")
	l.tick()
	got := l.pass()
	if got[1] != "merged" || got[2] != "required-check-failing:build" || got[3] == "merged" {
		t.Fatalf("got %v", got)
	}
	rec, _ := l.c.stageStore.Get(stagelabels.Key("acme/widget", 2))
	if why, _, _, ok := rec.TrainEjected(); !ok || why != "required check build failed on the merge result on top of #1" {
		t.Fatalf("row says %q", why)
	}
	if !slices.Equal(l.stacked(), []int{3}) {
		t.Fatalf("stack %v, want [3]", l.stacked())
	}
	l.hub.setRefChecks(l.c, 0, "success")
	l.tick()
	if got := l.pass(); got[3] != "merged" || got[2] != "required-check-failing:build" {
		t.Fatalf("got %v", got)
	}
	built := l.ledger().Metrics.RefsBuilt
	for range 5 {
		l.tick()
		l.pass()
	}
	if l.ledger().Metrics.RefsBuilt != built {
		t.Fatal("an ejected head was tested again")
	}
	l.hub.push(2) // the author's fix
	l.build()
	l.hub.setRefChecks(l.c, 0, "success")
	l.tick()
	if got := l.pass(); got[2] != "merged" {
		t.Fatalf("after the fix: %v", got)
	}
}

// A required check that was skipped or never ran proves nothing. The row says
// which one, and past the timeout the base goes back to one refresh at a time.
func TestMergeTrainStackMissingCheckBlocksThenFallsBack(t *testing.T) {
	for _, state := range []string{"", "skipped", "cancelled", "neutral"} {
		l := newStackLane(t, 2)
		l.src.policy.ProofTimeout = time.Hour
		l.build()
		l.hub.setRefChecks(l.c, 0, state)
		l.tick()
		if got := l.pass(); got[1] != "base-refresh:stack:no-proof:1/2::build" || len(l.hub.merged) != 0 {
			t.Fatalf("check %q: %v", state, got)
		}
		l.now = l.now.Add(time.Hour)
		if got := l.pass(); got[1] != basePreparationReady {
			t.Fatalf("check %q past the timeout: %v", state, got)
		}
		if !strings.Contains(l.logs.String(), "event=pause") || len(l.hub.trainRefs()) != 0 {
			t.Fatalf("check %q: refs %v\n%s", state, l.hub.trainRefs(), l.logs)
		}
	}
}

// Priority class, then oldest, then lowest number, whatever order the sweep
// reaches the members in; depth and the per-repository cap hold.
func TestMergeTrainStackOrderDepthAndCap(t *testing.T) {
	at := func(m int) time.Time { return time.Date(2026, 12, 1, 0, m, 0, 0, time.UTC) }
	tickets := []stackTicket{
		{Member: mergestack.Member{Number: 9}, Priority: 1, Created: at(1)},
		{Member: mergestack.Member{Number: 8}, Priority: 0, Created: at(5)},
		{Member: mergestack.Member{Number: 7}, Priority: 1, Created: at(1)},
		{Member: mergestack.Member{Number: 6}, Priority: 0, Created: at(3)},
	}
	slices.SortFunc(tickets, stackTicketLess)
	if got := []int{tickets[0].Number, tickets[1].Number, tickets[2].Number, tickets[3].Number}; !slices.Equal(got, []int{6, 8, 7, 9}) {
		t.Fatalf("order %v", got)
	}

	l := newStackLane(t, 5)
	l.hub.prs[4].created = l.hub.prs[1].created.Add(-time.Hour)
	l.src.policy.Depth = 2
	l.build(5, 3, 2, 1, 4)
	if !slices.Equal(l.stacked(), []int{4, 1}) || len(l.hub.trainRefs()) != 2 {
		t.Fatalf("stack %v, refs %v", l.stacked(), l.hub.trainRefs())
	}
	if got := l.evaluate(2); got != "base-refresh:stack:waiting:0/2::" {
		t.Fatalf("beyond the depth: %q", got)
	}

	capped := newStackLane(t, 1)
	other := preparationKey("acme", "widget", "release")
	if err := capped.c.preparationStore().trainStacks().store.Save(other, mergestack.Stack{Slots: []mergestack.Slot{{Number: 50}}}); err != nil {
		t.Fatal(err)
	}
	if got := capped.evaluate(1); got != basePreparationReady {
		t.Fatalf("with the cap spent on another base: %q", got)
	}
	capped.src.policy.MaxPerRepo = 2
	capped.hub.push(1)
	if got := capped.evaluate(1); !strings.HasPrefix(got, "base-refresh:stack:") {
		t.Fatalf("under the cap: %q", got)
	}
}

// Where the setting is off, the repository is not listed, GitHub requires
// up-to-date branches, the head is a fork's, or the App may not serve it, the
// lane makes the same requests and gives the same answers as without it.
func TestMergeTrainStackNotServedIsTodaysBehaviour(t *testing.T) {
	run := func(set func(*stackLane)) (map[int]string, map[string]int, []string) {
		l := newStackLane(t, 2)
		l.hub.allowUntested = true
		set(l)
		first := l.pass()
		return first, l.hub.calls, l.hub.trainRefs()
	}
	wantReasons, wantCalls, _ := run(func(l *stackLane) { l.src = nil })
	if wantReasons[1] != basePreparationReady {
		t.Fatalf("baseline %v", wantReasons)
	}
	for name, set := range map[string]func(*stackLane){
		"off":             func(l *stackLane) { l.src.policy.Enabled = false },
		"no checks named": func(l *stackLane) { l.src.policy.RequiredChecks = nil },
		"hive rule is off": func(l *stackLane) {
			l.c.requireCurrentBase = func(string) bool { return true }
			l.src.policy = MergeTrainStackPolicy{}
		},
	} {
		reasons, calls, refs := run(set)
		if fmt.Sprint(reasons) != fmt.Sprint(wantReasons) || fmt.Sprint(calls) != fmt.Sprint(wantCalls) || len(refs) != 0 {
			t.Errorf("%s: %v %v %v, want %v %v", name, reasons, calls, refs, wantReasons, wantCalls)
		}
	}
	for name, set := range map[string]func(*stackLane){
		"fork":        func(l *stackLane) { l.hub.prs[1].fork, l.hub.prs[2].fork = true, true },
		"strict base": func(l *stackLane) { l.hub.strict = true },
	} {
		if reasons, _, refs := run(set); strings.HasPrefix(reasons[1], "base-refresh:stack:") || len(refs) != 0 {
			t.Errorf("%s: %v, refs %v", name, reasons, refs)
		}
	}
}

// The merger queue has no current-base gate of its own; with stacking on its
// pull requests take a place in the stack like any other.
func TestMergeTrainStackQueuedLaneTakesItsPlace(t *testing.T) {
	const label = "hive/auto-merge"
	l := newStackLane(t, 2)
	l.hub.prs[1].labels, l.hub.prs[1].queuedBy = []string{label}, "bob"
	queued := func() (AutoMergeSweepEvent, string) {
		ev, reason, err := l.c.trySweepQueuedPR(context.Background(), "acme/widget", "acme", "widget", 1, label)
		if err != nil {
			t.Fatal(err)
		}
		return ev, reason
	}
	if _, reason := queued(); reason != "base-refresh:stack:waiting:0/0::" {
		t.Fatalf("queued #1: %q", reason)
	}
	l.evaluate(2)
	l.tick()
	queued()
	if !slices.Equal(l.stacked(), []int{1, 2}) {
		t.Fatalf("stack %v", l.stacked())
	}
	l.hub.setRefChecks(l.c, 0, "success")
	l.tick()
	if ev, reason := queued(); ev.MergeSHA == "" {
		t.Fatalf("queued #1 did not merge on its proof: %q", reason)
	}
	if got := l.evaluate(2); got != "merged" {
		t.Fatalf("#2 behind it: %q", got)
	}
}

// greenFront seats #1 as the base's refresh owner: its head contains the
// base tip and is green on its own, its refresh landed, and passed pull
// requests have merged past it — the front a fork or rebase-merge pull
// request is on the moment its refresh lands, which the stack cannot serve
// and must not merge past.
func greenFront(l *stackLane, passed int) {
	t := l.t
	t.Helper()
	head := l.hub.newCommit("T-front", "front head", l.hub.branches["main"])
	l.hub.checks[head] = "success"
	l.hub.prs[1].head = head
	if err := l.c.preparationStore().change(preparationKey("acme", "widget", "main"), func(st *basePreparation) error {
		st.Owner = preparationCandidate{Number: 1, Head: head, Lane: stageLaneSelf, Since: l.now, Passed: passed}
		st.Attempts = map[int]preparationAttempt{1: {Head: "c0", Base: "c0", At: l.now, AuthoritativeBase: true}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A member proven in the stack does not merge past the green, reviewed front
// that prepared the base: it waits with the ordinary queued-behind reason,
// the front merges first, and the stack drains after it. The front-merge
// order and front_max_passes hold on the stacked path as off it
// (hivecommons/hive#26315).
func TestMergeTrainStackMemberWaitsForTheFrontThatPreparedTheBase(t *testing.T) {
	t.Run("a proven member waits, the front merges first, the stack drains", func(t *testing.T) {
		l := newStackLane(t, 2)
		l.hub.prs[1].fork = true // refreshed on its own turn, never in the stack
		l.build(2)               // #2 gathers and its ref is built
		l.hub.setRefChecks(l.c, 2, "success")
		l.tick()
		greenFront(l, 0)
		if got := l.evaluate(2); got != preparationQueued(1) {
			t.Fatalf("a proven member merged past the green front: %q\n%s", got, l.logs)
		}
		if got := l.evaluate(1); got != "merged" {
			t.Fatalf("the front did not merge first: %q\n%s", got, l.logs)
		}
		if got := l.evaluate(2); got == "merged" {
			t.Fatal("a member merged on the proof the front's merge voided")
		}
		l.hub.setRefChecks(l.c, 0, "success")
		l.tick()
		if got := l.evaluate(2); got != "merged" {
			t.Fatalf("the member did not merge after the front: %q\n%s", got, l.logs)
		}
	})
	t.Run("inside front_max_passes an unrelated member still passes the front", func(t *testing.T) {
		l := newStackLane(t, 2)
		l.hub.prs[1].fork = true
		l.hub.files[2] = []string{"pkg/other.go"} // shares no file with #1
		l.build(2)
		l.hub.setRefChecks(l.c, 2, "success")
		l.tick()
		greenFront(l, 0)
		if got := l.evaluate(2); got != "merged" {
			t.Fatalf("inside the limit an unrelated member was held: %q\n%s", got, l.logs)
		}
	})
	t.Run("past front_max_passes the front merges first", func(t *testing.T) {
		l := newStackLane(t, 2)
		l.hub.prs[1].fork = true
		l.hub.files[2] = []string{"pkg/other.go"} // relatedness is not what holds it
		l.build(2)
		l.hub.setRefChecks(l.c, 2, "success")
		l.tick()
		greenFront(l, DefaultMergeTrainPolicy.FrontMaxPasses)
		if got := l.evaluate(2); got != preparationQueued(1) {
			t.Fatalf("past the limit a stacked member merged past the front: %q\n%s", got, l.logs)
		}
		if got := l.evaluate(1); got != "merged" {
			t.Fatalf("the front did not merge first: %q\n%s", got, l.logs)
		}
	})
}

// The merger-queue lane keeps the same order: its stacked member waits for
// the green front, and one that may pass it counts toward front_max_passes
// (hivecommons/hive#26315).
func TestMergeTrainStackQueuedLaneWaitsForTheFrontThatPreparedTheBase(t *testing.T) {
	const label = "hive/auto-merge"
	setup := func(t *testing.T, passed int, files ...string) (*stackLane, func() string) {
		l := newStackLane(t, 2)
		l.hub.prs[1].fork = true
		l.hub.files[2] = files
		l.hub.prs[2].labels, l.hub.prs[2].queuedBy = []string{label}, "bob"
		queued := func() string {
			t.Helper()
			ev, reason, err := l.c.trySweepQueuedPR(context.Background(), "acme/widget", "acme", "widget", 2, label)
			if err != nil {
				t.Fatal(err)
			}
			if ev.MergeSHA != "" {
				return "merged"
			}
			return reason
		}
		queued()
		l.tick()
		queued()
		if !slices.Equal(l.stacked(), []int{2}) {
			t.Fatalf("stack %v", l.stacked())
		}
		l.hub.setRefChecks(l.c, 2, "success")
		l.tick()
		greenFront(l, passed)
		return l, queued
	}
	passes := func(l *stackLane) int {
		snapshot, err := l.c.preparationStore().ownerSnapshot(preparationKey("acme", "widget", "main"))
		if err != nil {
			l.t.Fatal(err)
		}
		return snapshot.Owner.Passed
	}
	t.Run("a proven member waits and the front merges first", func(t *testing.T) {
		l, queued := setup(t, 0)
		if got := queued(); got != preparationQueued(1) {
			t.Fatalf("a queued member merged past the green front: %q\n%s", got, l.logs)
		}
		if got := l.evaluate(1); got != "merged" {
			t.Fatalf("the front did not merge first: %q\n%s", got, l.logs)
		}
		queued()
		l.hub.setRefChecks(l.c, 0, "success")
		l.tick()
		if got := queued(); got != "merged" {
			t.Fatalf("the queued member did not merge after the front: %q\n%s", got, l.logs)
		}
	})
	t.Run("an unrelated member that passes the front is counted", func(t *testing.T) {
		l, queued := setup(t, 0, "pkg/other.go")
		if got := queued(); got != "merged" {
			t.Fatalf("inside the limit an unrelated member was held: %q\n%s", got, l.logs)
		}
		if got := passes(l); got != 1 {
			t.Fatalf("front passed %d times, want 1\n%s", got, l.logs)
		}
	})
	t.Run("past front_max_passes the front merges first", func(t *testing.T) {
		l, queued := setup(t, DefaultMergeTrainPolicy.FrontMaxPasses, "pkg/other.go")
		if got := queued(); got != preparationQueued(1) {
			t.Fatalf("past the limit a queued member merged past the front: %q\n%s", got, l.logs)
		}
	})
}

// A read-only evaluation (the merge relay, a probe) builds and records
// nothing, and says yes only to a member that may land now.
func TestMergeTrainStackReadOnlyEvaluation(t *testing.T) {
	l := newStackLane(t, 1)
	ask := func() (string, bool) {
		pr, ctx, unlock, err := l.c.guardedPR(context.Background(), "acme", "widget", 1)
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		_, reason, stop, err := l.c.currentBaseGate(ctx, "acme/widget", "acme", "widget", 1, "main", l.hub.prs[1].head, false, "behind", pr)
		if err != nil {
			t.Fatal(err)
		}
		return reason, stop
	}
	for range 3 {
		if reason, stop := ask(); !stop || reason != "behind" {
			t.Fatalf("%q %v", reason, stop)
		}
		l.tick()
	}
	if len(l.hub.trainRefs()) != 0 || l.hub.calls["POST git"] != 0 || l.ledger().Seq != 0 {
		t.Fatalf("a read-only evaluation wrote: %v %+v", l.hub.calls, l.ledger())
	}
	// With nothing being tested, a head that contains the tip may merge.
	behind := l.hub.prs[1].head
	l.hub.prs[1].head = l.hub.branches["main"]
	if reason, stop := ask(); stop {
		t.Fatalf("a current head was refused: %q", reason)
	}
	l.hub.prs[1].head = behind
	l.build()
	l.hub.setRefChecks(l.c, 0, "success")
	l.tick()
	if _, stop := ask(); !stop {
		t.Fatal("allowed before the proof was read")
	}
	// The lane reads the proof but its merge is held by the approval desk.
	l.c.approvalDesk = func(context.Context, hgithub.ApprovalDeskRequest) (bool, string) { return false, "held-by-desk" }
	l.evaluate(1)
	if reason, stop := ask(); stop {
		t.Fatalf("a proven front was refused: %q", reason)
	}
	l.hub.outside("x")
	if reason, stop := ask(); !stop || !strings.Contains(reason, "refused") {
		t.Fatalf("stale proof: %q %v", reason, stop)
	}
}

// Turning the setting off deletes the refs; a restart continues the stack.
func TestMergeTrainStackRestartAndSwitchOff(t *testing.T) {
	l := newStackLane(t, 2)
	l.dir = filepath.Join(t.TempDir(), "base-preparation")
	l.start()
	l.build()
	l.hub.setRefChecks(l.c, 0, "success")
	l.start()
	l.tick()
	// #2 is evaluated first: the restarted hive must not take #1, which it
	// has not seen yet, for gone.
	l.evaluate(2)
	if got := l.pass(); got[1] != "merged" || got[2] != "merged" || l.ledger().Metrics.RefsBuilt != 2 {
		t.Fatalf("after the restart: %v %+v", got, l.ledger().Metrics)
	}

	l = newStackLane(t, 2)
	l.build()
	if len(l.hub.trainRefs()) != 2 {
		t.Fatalf("refs %v", l.hub.trainRefs())
	}
	l.src.policy.Enabled = false
	l.c.planMergeTrains(context.Background(), stageLaneSelf, "acme/widget", "acme", "widget", nil, func(*gh.PullRequest) string { return "" })
	if refs := l.hub.trainRefs(); len(refs) != 0 || len(l.ledger().Slots) != 0 {
		t.Fatalf("refs %v after the setting was turned off", refs)
	}
}

// The row's words are chosen by the states the planner reports.
func TestMergeTrainStackStatesMatchTheirWords(t *testing.T) {
	for planner, row := range map[string]string{
		mergestack.StateTesting: prstage.MergeTrainStackTesting, mergestack.StateProven: prstage.MergeTrainStackProven, mergestack.StateNoProof: prstage.MergeTrainStackNoProof,
		mergestack.StateWaiting: prstage.MergeTrainStackWaiting, mergestack.StateConflict: prstage.MergeTrainStackConflict, mergestack.StateStalled: prstage.MergeTrainStackStalled,
	} {
		if planner != row {
			t.Errorf("planner state %q, row state %q", planner, row)
		}
	}
}

// Seats keep nobody from the gate on a base the stack orders.
func TestMergeTrainStackReplacesTheSeats(t *testing.T) {
	l := newStackLane(t, 0)
	g := mergeTrainGroup{Base: "main", Order: []int{1, 2}}
	plan := &mergeTrainPlan{byNumber: map[int]*mergeTrainGroup{1: &g, 2: &g}, candidates: map[int]*mergeTrainGroup{3: &g}, owner: "acme", repo: "widget"}
	if !plan.isSibling(2) || !plan.isCandidate(3) {
		t.Fatal("fixture: #2 waits behind #1 without the stack")
	}
	prs := []*gh.PullRequest{{Base: &gh.PullRequestBranch{Ref: gh.Ptr("main")}}}
	l.c.mergeTrainStackPlan(context.Background(), plan, prs)
	if plan.isSibling(2) || plan.isCandidate(3) || !plan.isFront(1) {
		t.Fatal("a seat still holds a member the stack orders")
	}
}

// Between two reads of the stack a member that cannot merge yet is not
// evaluated; one that can, one with a new head, and everybody once the stack
// is due, are.
func TestMergeTrainStackWaitingMembersCostNoEvaluation(t *testing.T) {
	l := newStackLane(t, 3)
	plan := func() *mergeTrainPlan {
		var prs []*gh.PullRequest
		for n := 1; n <= 3; n++ {
			prs = append(prs, &gh.PullRequest{Number: gh.Ptr(n), Head: &gh.PullRequestBranch{SHA: gh.Ptr(l.hub.prs[n].head)}, Base: &gh.PullRequestBranch{Ref: gh.Ptr("main")}})
		}
		p := &mergeTrainPlan{lane: stageLaneSelf, owner: "acme", repo: "widget"}
		l.c.mergeTrainStackPlan(context.Background(), p, prs)
		return p
	}
	if p := plan(); p.isSibling(1) || p.isSibling(2) {
		t.Fatal("a member no lane has evaluated was skipped")
	}
	l.build()
	calls := fmt.Sprint(l.hub.calls)
	p := plan()
	if !p.isSibling(1) || !p.isSibling(3) {
		t.Fatal("a member whose ref is running is evaluated on every sweep")
	}
	if got := l.c.mergeTrainSkip(p, 2); got != "base-refresh:stack:no-proof:2/3:1:build" && got != "base-refresh:stack:testing:2/3:1:" {
		t.Fatalf("row of a skipped member: %q", got)
	}
	if fmt.Sprint(l.hub.calls) != calls {
		t.Fatal("planning called GitHub")
	}
	l.hub.push(2)
	if plan().isSibling(2) {
		t.Fatal("a pushed member was skipped")
	}
	l.tick()
	if plan().isSibling(1) {
		t.Fatal("skipped although the stack is due")
	}
	l.hub.setRefChecks(l.c, 1, "success")
	l.evaluate(3) // reads the stack: #1 is proven
	if p := plan(); p.isSibling(1) || !p.isSibling(3) {
		t.Fatal("a proven member must be evaluated, a running one not")
	}
}

// Property, through the real lane: over random check results, pushes, outside
// merges, closed pull requests and sweep orders, no merge ever lands a tree
// the required check did not pass on (stackHub asserts it on every merge
// call), the lane pushes no head, and the train drains.
func TestMergeTrainStackNeverMergesAnUntestedTree(t *testing.T) {
	for seed := int64(1); seed <= 25; seed++ {
		rng := rand.New(rand.NewSource(seed))
		l := newStackLane(t, 2+rng.Intn(4))
		l.src.policy.Depth, l.src.policy.RerunFailed = 1+rng.Intn(4), rng.Intn(2) == 0
		pushed := l.heads()
		n := len(pushed)
		push := func(i int) { l.hub.push(i); pushed[i] = l.hub.prs[i].head }
		for step := 0; step < 60; step++ {
			switch op := rng.Intn(12); {
			case op < 5:
				order := rng.Perm(n)
				for i := range order {
					order[i]++
				}
				l.pass(order...)
			case op < 8:
				state := "success"
				if rng.Intn(6) == 0 {
					state = "failure"
				}
				if s := l.stacked(); len(s) > 0 {
					l.hub.setRefChecks(l.c, s[rng.Intn(len(s))], state)
				}
			case op == 8:
				l.hub.outside(fmt.Sprintf("x%d", step))
			case op == 9:
				push(1 + rng.Intn(n))
			default:
				l.tick()
			}
		}
		for round := 0; round < 60 && len(l.hub.merged) < n; round++ {
			l.tick()
			for i, reason := range l.pass() {
				if strings.HasPrefix(reason, "required-check-failing:") {
					push(i)
				}
			}
			l.hub.setRefChecks(l.c, 0, "success")
		}
		if len(l.hub.merged) != n {
			t.Fatalf("seed %d: merged %v of %d; ledger %+v", seed, l.hub.merged, n, l.ledger())
		}
		if m := l.ledger().Metrics; m.HeadsPushed != 0 || fmt.Sprint(l.heads()) != fmt.Sprint(pushed) {
			t.Fatalf("seed %d: the hive moved a head: %+v", seed, m)
		}
	}
}
