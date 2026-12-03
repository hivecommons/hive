package betty

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestIsHiveStatusQuestion(t *testing.T) {
	for text, want := range map[string]bool{
		"Betty, what can you tell me about Hive right now? How many open issues are there?": true,
		"Betty, what PRs are open in the hive repo?":                                        true,
		"how many actionable items do we have":                                              true,
		"which agents is the hive running?":                                                 true,
		"what did the hive merge recently, anything recently merged?":                       true,
		"what's blocked in the repo?":                                                       true,
		"what is the board pressure of hive's hive?":                                        true,
		"Betty, what's the BP right now?":                                                   true,
		"what does the hive dashboard say about coverage?":                                  true,
		"are there any issues that need my attention":                                       true,
		"Betty, are there any issues that need my attention option":                         true,
		"is anything waiting on me?":                                                        true,
		"which PRs need my review":                                                          true,
		"pay attention to the demo":                                                         false,
		"any issues with the audio":                                                         false,
		"Betty, how does the cert rotation work?":                                           false,
		"are we blocked on the design review?":                                              false,
		"who owns the deploy pipeline?":                                                     false,
		"Betty, what is the capital of France?":                                             false,
		"Betty, what repos does this hive manage?":                                          true,
		"which repositories is the hive working on?":                                        true,
		"how does the hive repository work?":                                                false,
		"Betty, what does the merge pipeline look like?":                                    true,
		"what's ready to merge right now?":                                                  true,
		"can we merge anything?":                                                            true,
		"who owns the deploy pipeline?":                                                     false,
		"Betty, what issues are open right now?":                                            true,
		"which issues are open":                                                             true,
		"what issues do you see with the design":                                            false,
	} {
		if got := IsHiveStatusQuestion(text); got != want {
			t.Errorf("IsHiveStatusQuestion(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestHiveStatusRetriever(t *testing.T) {
	brief := func(context.Context) (string, error) { return "Open now: 40 issues and 12 PRs.", nil }
	r := HiveStatusRetriever{Brief: brief}
	if r.Name() != "hive-status" {
		t.Fatal(r.Name())
	}
	got := r.Retrieve(context.Background(), "how many open issues are there?", nil, retrieveLimit)
	if len(got) != 1 || got[0].Source != HiveStatusSource || got[0].Text != "Open now: 40 issues and 12 PRs." {
		t.Fatalf("hits %+v", got)
	}
	if hits := r.Retrieve(context.Background(), "how does the cert rotation work?", nil, retrieveLimit); hits != nil {
		t.Fatalf("an unrelated question gets nothing: %+v", hits)
	}
	failing := HiveStatusRetriever{Brief: func(context.Context) (string, error) { return "", errors.New("initializing") }}
	if hits := failing.Retrieve(context.Background(), "open issues?", nil, retrieveLimit); hits != nil {
		t.Fatal("a failing brief gets nothing")
	}
	if (HiveStatusRetriever{}).Retrieve(context.Background(), "open issues?", nil, retrieveLimit) != nil {
		t.Fatal("no brief, nothing")
	}
}

func TestHiveStatusRetrieverRepos(t *testing.T) {
	brief := func(context.Context) (string, error) { return "Open now: 40 issues and 12 PRs.", nil }
	repos := func(context.Context) (string, error) {
		return "This hive manages 2 repositories. Largest open backlogs first: hivecommons/hive (40 open issues, 12 open PRs).", nil
	}
	r := HiveStatusRetriever{Brief: brief, Repos: repos}
	got := r.Retrieve(context.Background(), "Betty, what repos does this hive manage?", nil, retrieveLimit)
	if len(got) != 2 || got[0].Title != "The hive's repositories" || got[0].Source != HiveStatusSource ||
		!strings.Contains(got[0].Text, "hivecommons/hive") || got[1].Text != "Open now: 40 issues and 12 PRs." {
		t.Fatalf("hits %+v", got)
	}
	// A question that is not about the repos list gets the brief alone.
	if got := r.Retrieve(context.Background(), "how many open issues are there?", nil, retrieveLimit); len(got) != 1 {
		t.Fatalf("hits %+v", got)
	}
	// A repos question with a failing repos brief falls back to the brief.
	failing := HiveStatusRetriever{Brief: brief, Repos: func(context.Context) (string, error) { return "", errors.New("initializing") }}
	if got := failing.Retrieve(context.Background(), "what repos does the hive manage?", nil, retrieveLimit); len(got) != 1 {
		t.Fatalf("hits %+v", got)
	}
}

func TestIsHiveReposQuestion(t *testing.T) {
	for text, want := range map[string]bool{
		"Betty, what repos does this hive manage?": true,
		"which repositories are you watching":      true,
		"what repos does the hive work on":         true,
		"how does a git repository work":           false,
		"what's the status of the console repo":    false,
		"how many open issues are there":           false,
	} {
		if got := IsHiveReposQuestion(text); got != want {
			t.Errorf("IsHiveReposQuestion(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestHiveStatusRetrieverMerge(t *testing.T) {
	brief := func(context.Context) (string, error) { return "Open now: 40 issues and 12 PRs.", nil }
	merge := func(context.Context) (string, error) {
		return "Merge pipeline: 12 open PRs. Eligible to merge: hivecommons/hive#21001 feat: thing.", nil
	}
	r := HiveStatusRetriever{Brief: brief, Merge: merge}
	got := r.Retrieve(context.Background(), "Betty, what does the merge pipeline look like?", nil, retrieveLimit)
	if len(got) != 2 || got[0].Title != "The merge pipeline" || got[0].Source != HiveStatusSource ||
		!strings.Contains(got[0].Text, "Eligible to merge") || got[1].Text != "Open now: 40 issues and 12 PRs." {
		t.Fatalf("hits %+v", got)
	}
	// A question that is not about the pipeline gets the brief alone.
	if got := r.Retrieve(context.Background(), "how many open issues are there?", nil, retrieveLimit); len(got) != 1 {
		t.Fatalf("hits %+v", got)
	}
	failing := HiveStatusRetriever{Brief: brief, Merge: func(context.Context) (string, error) { return "", errors.New("initializing") }}
	if got := failing.Retrieve(context.Background(), "what's ready to merge?", nil, retrieveLimit); len(got) != 1 {
		t.Fatalf("hits %+v", got)
	}
}

func TestIsMergePipelineQuestion(t *testing.T) {
	for text, want := range map[string]bool{
		"Betty, what does the merge pipeline look like?": true,
		"what's ready to merge":                          true,
		"is anything eligible to merge":                  true,
		"can we merge pr 21001":                          true,
		"who owns the deploy pipeline?":                  false,
		"how do I merge branches in git":                 false,
	} {
		if got := IsMergePipelineQuestion(text); got != want {
			t.Errorf("IsMergePipelineQuestion(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestHiveStatusRetrieverIssues(t *testing.T) {
	brief := func(context.Context) (string, error) { return "Open now: 40 issues and 12 PRs.", nil }
	issues := func(context.Context) (string, error) {
		return "Actionable open issues (the queue the hive works): 40. Highest priority first, then newest: hivecommons/hive#13991 high thing (priority high).", nil
	}
	r := HiveStatusRetriever{Brief: brief, Issues: issues}
	got := r.Retrieve(context.Background(), "Betty, what issues are open right now?", nil, retrieveLimit)
	if len(got) != 2 || got[0].Title != "Open issues" || got[0].Source != HiveStatusSource ||
		!strings.Contains(got[0].Text, "hivecommons/hive#13991") || got[1].Text != "Open now: 40 issues and 12 PRs." {
		t.Fatalf("hits %+v", got)
	}
	// A count question ("how many") gets the brief alone.
	if got := r.Retrieve(context.Background(), "how many open issues are there?", nil, retrieveLimit); len(got) != 1 {
		t.Fatalf("hits %+v", got)
	}
	failing := HiveStatusRetriever{Brief: brief, Issues: func(context.Context) (string, error) { return "", errors.New("initializing") }}
	if got := failing.Retrieve(context.Background(), "which issues are open?", nil, retrieveLimit); len(got) != 1 {
		t.Fatalf("hits %+v", got)
	}
}

func TestIsHiveIssuesListQuestion(t *testing.T) {
	for text, want := range map[string]bool{
		"Betty, what issues are open right now?":      true,
		"which issues are open":                       true,
		"show me the open issues":                     true,
		"what issues is the hive working on":          true,
		"what issues are there":                       true,
		"how many open issues are there":              false,
		"what issues do you see with the design":      false,
		"what issue is blocking pr 21150":             false,
		"are there any issues that need my attention": false,
	} {
		if got := IsHiveIssuesListQuestion(text); got != want {
			t.Errorf("IsHiveIssuesListQuestion(%q) = %v, want %v", text, got, want)
		}
	}
}

// TestHiveStatusAnsweredInProcess pins hivecommons/hive#18590 finding 9: an
// addressed question about the hive is answered from the live status, and
// even a model that asks for research does not start a deep dive.
func TestHiveStatusAnsweredInProcess(t *testing.T) {
	llm := &fakeLLM{reply: func(_, prompt string) (string, error) {
		return `{"answer":"There are 40 open issues and 12 open PRs.","confidence":0.4,"needs_research":true}`, nil
	}}
	brief := func(context.Context) (string, error) { return "Open now: 40 issues and 12 PRs.", nil }
	r := newRigWith(t, testSettings(), llm, func(d *Deps) {
		d.CanResearch = true
		d.Retrievers = []Retriever{HiveStatusRetriever{Brief: brief}}
	})
	start := time.Now()
	r.e.Observe(Line{Who: "Andy", Text: "Betty, how many open issues does Hive have right now?"})
	a := r.reply()
	if a.Research != "" || a.Text != "There are 40 open issues and 12 open PRs." {
		t.Fatalf("answered from live data, no deep dive: %+v", a)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("took %v", d)
	}
	p := llm.last().prompt
	if !strings.Contains(p, "Open now: 40 issues and 12 PRs.") || !strings.Contains(p, `Context marked "hive live status" is the hive's own state`) {
		t.Fatalf("prompt %s", p)
	}
}

// Scored live test: board pressure, PR counts, running agents and a PR
// lookup all went to research and failed. Questions about the hive never
// start a deep dive, a misheard "full requests" still counts, and a PR
// lookup is answered from the live state.
func TestHiveQuestionsNeverResearch(t *testing.T) {
	for _, q := range []string{
		"Betty, what is the board pressure right now?",
		"Betty, how many full requests are open right now?",
		"Betty, which agents are running right now?",
		"Betty, what is pool request 18689 about?",
	} {
		if !IsHiveStatusQuestion(NormalizeDomain(q)) {
			t.Errorf("not a hive question: %q", q)
		}
	}
	if got := NormalizeDomain("how many full requests and one pool request, bored pressure?"); got != "how many pull requests and one pull request, board pressure?" {
		t.Fatalf("NormalizeDomain = %q", got)
	}
	if itemNumber(NormalizeDomain("what is pull request 18,689 about")) != 18689 || itemNumber("what is pull request 18689 about") != 18689 || itemNumber("PR #12") != 12 || itemNumber("the 3 of us") != 0 {
		t.Fatal("itemNumber")
	}
	llm := &fakeLLM{reply: func(_, prompt string) (string, error) {
		return `{"answer":"Not sure.","confidence":0.2,"needs_research":true}`, nil
	}}
	item := func(_ context.Context, n int) (string, bool) {
		return "PR hivecommons/hive#18689 \"fix: x\" by andy.", n == 18689
	}
	brief := func(context.Context) (string, error) { return "Open now: 35 issues and 12 PRs across 13 repos.", nil }
	r := newRigWith(t, testSettings(), llm, func(d *Deps) {
		d.CanResearch = true
		d.Retrievers = []Retriever{HiveStatusRetriever{Brief: brief, Item: item}}
	})
	r.e.Observe(Line{Who: "Andy", Text: "Betty, what is pull request 18689 about?"})
	if a := r.reply(); a.Research != "" {
		t.Fatalf("a hive lookup must not dig in: %+v", a)
	}
	if p := llm.last().prompt; !strings.Contains(p, "hivecommons/hive#18689") {
		t.Fatalf("lookup not in the context: %s", p)
	}
}

// Two questions in one segment each get their own answer.
func TestTwoQuestionsInOneLine(t *testing.T) {
	if got := splitQuestions("Betty, how many open issues are there? How many pull requests are open?"); len(got) != 2 {
		t.Fatalf("split = %q", got)
	}
	if got := splitQuestions("Betty, really? ok"); len(got) != 1 {
		t.Fatalf("short fragments stay whole: %q", got)
	}
	llm := &fakeLLM{reply: func(_, prompt string) (string, error) {
		if strings.Contains(strings.ToLower(prompt), "question from andy: betty, how many pull requests") {
			return `{"answer":"12 PRs are open.","confidence":0.9,"topic":"open PRs"}`, nil
		}
		return `{"answer":"35 issues are open.","confidence":0.9,"topic":"open issues"}`, nil
	}}
	r := newRigWith(t, testSettings(), llm, func(d *Deps) {
		d.Retrievers = []Retriever{HiveStatusRetriever{Brief: func(context.Context) (string, error) { return "Open now: 35 issues and 12 PRs.", nil }}}
	})
	r.e.Observe(Line{Who: "Andy", Text: "Betty, how many open issues are there? How many pull requests are open?"})
	var answers []string
	for len(answers) < 2 {
		if rep := r.reply(); rep.Trigger != TriggerQueue {
			answers = append(answers, rep.Text)
		}
	}
	got := strings.Join(answers, " | ")
	if !strings.Contains(got, "35 issues") || !strings.Contains(got, "12 PRs") {
		t.Fatalf("both questions answered: %s", got)
	}
}

// "are there any issues that need my attention" was sent to web search and
// then to a research kick (live Meet test); it is answered from the hive's
// own state and is kept off both.
func TestAttentionQuestionStaysOnHiveStatus(t *testing.T) {
	q := "Betty, are there any issues that need my attention option"
	h := HiveStatusRetriever{Brief: func(context.Context) (string, error) { return "Awaiting a decision: 2.", nil }}
	got := h.Retrieve(context.Background(), q, nil, retrieveLimit)
	if len(got) != 1 || got[0].Source != HiveStatusSource {
		t.Fatalf("got %+v", got)
	}
	if _, blocked := NewWebGuard("Betty", nil, nil).check(q); blocked != webBlockedStatus {
		t.Fatalf("web guard blocked = %q, want %q", blocked, webBlockedStatus)
	}
	if !AnsweredLocally(got) && !hasHiveStatus(got) {
		t.Fatal("hive status must settle the answer")
	}
	if !strings.Contains(answerPrompt(modeAddressed, "Bo", q, got, nil, false), "nothing needs attention right now") {
		t.Fatal("prompt lacks the nothing-needs-attention instruction")
	}
}
