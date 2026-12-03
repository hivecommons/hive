package betty

import (
	"context"
	"strings"
	"testing"
)

// This file is the intent-routing half of Betty's conversation suite. Every
// case names a phrasing a real meeting produced (or a near miss that must not
// route) and asserts the routing decision the production code makes: the
// predicate the retriever uses, or the fake service the retriever calls. No
// case reaches the network.

// suiteGuard is the WebGuard production wires for the default persona: her
// names, plus the org, project and repo names that must never leave the hive.
func suiteGuard() *WebGuard {
	return NewWebGuard("Betty", []string{"betty", "betty bee", "hive"},
		[]string{"hivecommons", "hive", "hivecommons/hive"})
}

// suiteQuery is a line as the retrievers see it: the persona's address
// stripped, then the framing around the question cleaned.
func suiteQuery(text string) cleanedQuery {
	if t := NewMatcher("Betty", []string{"betty", "betty bee", "hive"}).Match(text, false); t.Addressed {
		text = t.Rest
	}
	return cleanQuery(text)
}

// suitePublicIntent is what the direct sources would answer, exactly as
// DirectRetriever.answer decides it: at most one source, in order.
type suitePublicIntent struct {
	blocked string
	weather bool
	place   string
	release bool
	repo    string
	wiki    bool
	topic   string
}

func suiteClassify(text string) suitePublicIntent {
	c, blocked := suiteGuard().check(text)
	if blocked != "" {
		return suitePublicIntent{blocked: blocked}
	}
	var out suitePublicIntent
	if place, ok := weatherPlace(c.Query); ok {
		out.weather, out.place = true, place
	} else if repo, ok := releaseRepo(c.Query); ok {
		out.release, out.repo = true, repo
	} else if topic, ok := definitionTopic(c); ok {
		out.wiki, out.topic = true, topic
	}
	return out
}

func TestIntentWeatherPhrasings(t *testing.T) {
	cases := []struct {
		text  string
		place string
		ok    bool
	}{
		// The live-fact question shapes weatherIntent names.
		{"what's the weather in Boston?", "boston", true},
		{"what is the weather in New York City", "new york city", true},
		{"how's the weather in Chicago", "chicago", true},
		{"weather in Tokyo Japan", "tokyo japan", true},
		{"weather near Seattle", "seattle", true},
		{"weather around Denver today", "denver", true},
		{"what's the Boston weather", "boston", true},
		{"what's the weather like in Chicago", "chicago", true},
		{"what's the weather like", "", true},
		{"what will the weather be like tomorrow", "", true},
		{"the weather in Austin", "austin", true},
		{"is it raining in Seattle", "seattle", true},
		{"is it snowing in Minneapolis", "minneapolis", true},
		{"is it sunny in San Diego", "san diego", true},
		{"is it raining?", "", true},
		{"is it snowing outside", "", true},
		{"how hot is it in Austin today", "austin", true},
		{"how hot is it", "", true},
		{"how cold is it in Oslo right now", "oslo", true},
		{"how warm is it in Miami", "miami", true},
		{"how cold is it right now", "", true},
		{"what is the temperature in Paris", "paris", true},
		{"what's the temperature outside", "", true},
		{"temperature in New York", "new york", true},
		{"temperature at the airport", "airport", true},
		{"temperature for Berlin", "berlin", true},
		{"temperature near the office", "", true},
		{"temperature around the bay area", "bay area", true},
		{"what's the forecast for Seattle", "seattle", true},
		{"forecast in Austin", "austin", true},
		{"what's the forecast for tomorrow", "", true},
		{"forecast for Denver tomorrow", "denver", true},
		{"what's the forecast for Portland", "portland", true},
		// Places only the speaker knows are not guessed at.
		{"what's the weather here", "", true},
		{"weather at home", "", true},
		{"temperature in the office", "", true},
		{"temperature in our city", "", true},
		{"is it raining where I am", "", true},
		{"what's the weather on my street", "", true},
		// Not weather questions.
		{"weatherproofing the deck", "", false},
		{"the weathervane is broken", "", false},
		{"temperature control is important", "", false},
		{"forecast the budget for next quarter", "", false},
		{"how hot is the salsa", "", false},
		{"what's the temperature", "", false},
		{"the forecast looks good", "", false},
	}
	for _, c := range cases {
		t.Run(c.text, func(t *testing.T) {
			place, ok := weatherPlace(suiteQuery(c.text).Query)
			if ok != c.ok || (c.ok && place != c.place) {
				t.Fatalf("weatherPlace(%q) = (%q, %v), want (%q, %v)", suiteQuery(c.text).Query, place, ok, c.place, c.ok)
			}
		})
	}
}

func TestIntentReleaseLookups(t *testing.T) {
	cases := []struct {
		text string
		repo string
		ok   bool
	}{
		{"what's the latest release of kubernetes", "kubernetes/kubernetes", true},
		{"what is the newest release of helm", "helm/helm", true},
		{"what's the current version of prometheus", "prometheus/prometheus", true},
		{"what is the most recent release of grafana", "grafana/grafana", true},
		{"latest version of etcd", "etcd-io/etcd", true},
		{"what's the latest release of argo cd", "argoproj/argo-cd", true},
		{"what's the latest release of node.js", "nodejs/node", true},
		{"what's the latest release of rust right now", "rust-lang/rust", true},
		{"what's the latest stable release of istio", "istio/istio", true},
		{"what's the latest release of the k8s", "kubernetes/kubernetes", true},
		{"kubernetes latest release", "kubernetes/kubernetes", true},
		{"helm's latest release", "helm/helm", true},
		{"what is the latest version of hivecommons/hive", "hivecommons/hive", true},
		{"latest release of foo/bar", "foo/bar", true},
		{"what's the latest release of docker compose", "docker/compose", true},
		// Talk about releases that is not a lookup of a named project.
		{"when is the next release", "", false},
		{"what is the release date for the deploy", "", false},
		{"the release train left on Friday", "", false},
		{"latest release of some-project", "", false},
		{"latest release of my project", "", false},
		{"what's our latest release", "", false},
	}
	for _, c := range cases {
		t.Run(c.text, func(t *testing.T) {
			repo, ok := releaseRepo(suiteQuery(c.text).Query)
			if ok != c.ok || (c.ok && repo != c.repo) {
				t.Fatalf("releaseRepo(%q) = (%q, %v), want (%q, %v)", suiteQuery(c.text).Query, repo, ok, c.repo, c.ok)
			}
		})
	}
}

func TestIntentDefinitionLookups(t *testing.T) {
	cases := []struct {
		text  string
		topic string
		ok    bool
	}{
		{"what is a Kubernetes pod", "Kubernetes pod", true},
		{"what is an API", "API", true},
		{"what is the CNCF", "CNCF", true},
		{"what is Kubernetes", "Kubernetes", true},
		{"who is Ada Lovelace", "Ada Lovelace", true},
		{"who was Alan Turing", "Alan Turing", true},
		{"what does HTTP stand for", "HTTP", true},
		{"what does CNCF mean", "CNCF", true},
		{"define idempotency", "idempotency", true},
		{"explain the governor", "the governor", true},
		{"describe a webhook", "a webhook", true},
		{"the meaning of life", "life", true},
		{"what's the capital of Australia", "capital of Australia", true},
		{"what is a spoke in hive", "spoke in hive", true},
		// Pointers, tense and comparisons are not entity lookups.
		{"what is it", "", false},
		{"what is this", "", false},
		{"what is the status", "", false},
		{"what is happening", "", false},
		{"what's going on", "", false},
		{"what is your name", "", false},
		{"who are you", "", false},
		{"what is today", "", false},
		{"what are we doing", "", false},
		{"what is the latest release of helm", "", false},
		{"what is the difference between a hub and a spoke", "", false},
		{"how does it work", "", false},
	}
	for _, c := range cases {
		t.Run(c.text, func(t *testing.T) {
			topic, ok := definitionTopic(suiteQuery(c.text))
			if ok != c.ok || (c.ok && topic != c.topic) {
				t.Fatalf("definitionTopic(%q) = (%q, %v), want (%q, %v)", suiteQuery(c.text).Query, topic, ok, c.topic, c.ok)
			}
		})
	}
}

// The direct sources answer weather, releases and definitions from one
// fake public service, and a hive question never reaches it.
func TestIntentDirectSourceRouting(t *testing.T) {
	p := newPublicWeb(t)
	d := p.direct(nil)
	ctx := context.Background()
	cases := []struct {
		text   string
		source string
		title  string
		ok     bool
	}{
		{"Betty, what's the weather in Boston Massachusetts right now?", SourceOpenMeteo, "Weather in Boston, Massachusetts, United States", true},
		{"how hot is it in Boston", SourceOpenMeteo, "Weather in Boston, Massachusetts, United States", true},
		{"what's the latest release of kubernetes", SourceGitHubReleases, "", true},
		{"what is the capital of Australia", SourceWikipedia, "Canberra: Capital city of Australia", true},
		// A hive question is never sent to the public sources.
		{"what's the hive status right now", "", "", false},
		{"what is the weather policy for the hive", "", "", false},
		{"who is Betty", "", "", false},
	}
	for _, c := range cases {
		t.Run(c.text, func(t *testing.T) {
			before := p.requests()
			got := d.Retrieve(ctx, c.text, nil, retrieveLimit)
			if !c.ok {
				if len(got) != 0 || p.requests() != before {
					t.Fatalf("%q must not reach the public sources: %+v (%d requests)", c.text, got, p.requests()-before)
				}
				return
			}
			if len(got) == 0 || got[0].Source != c.source || (c.title != "" && got[0].Title != c.title) {
				t.Fatalf("%q routed to %+v, want %s", c.text, got, c.source)
			}
		})
	}
}

func TestIntentDocsQuestions(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		// What the product, its parts and its docs are.
		{"what is hive", true},
		{"What is Hive?", true},
		{"how does hive work", true},
		{"what is a spoke", true},
		{"what is a hub", true},
		{"explain the governor", true},
		{"how do I configure the inbox", true},
		{"how does the inbox voice source work", true},
		{"what does the ACMM trust level mean", true},
		{"what does the contributor relay do", true},
		{"how do I install hive on Kubernetes", true},
		{"which dashboards does hive serve", true},
		{"where are the beads stored", true},
		{"who owns the knowledge vault", true},
		{"can you explain the agent lifecycle", true},
		{"what is hive's license", true},
		{"how do spokes join a hub", true},
		{"what is the fleet view", true},
		{"explain how the inbox works", true},
		{"how do I disable the agent scanner", true},
		// Live state is not documentation: the status source answers those.
		{"how many open PRs are there", false},
		{"what issues are open right now", false},
		{"what's the board pressure", false},
		{"what did the hive merge recently", false},
		// The world outside the product is not in its docs.
		{"what is the capital of France", false},
		{"who won the world cup", false},
		{"tell me a joke", false},
		{"what time is it", false},
		{"how is the weather in Boston", false},
		{"explain how the deploy pipeline works", false},
		{"what is Kubernetes", false},
	}
	for _, c := range cases {
		t.Run(c.text, func(t *testing.T) {
			if got := docsQuestion(suiteQuery(c.text).Query); got != c.want {
				t.Fatalf("docsQuestion(%q) = %v, want %v", suiteQuery(c.text).Query, got, c.want)
			}
		})
	}
}

// The docs retriever sends exactly the cleaned question, and sends nothing
// for a question that is not about the product's documentation.
func TestIntentDocsSourceRouting(t *testing.T) {
	k := newDocsKapa(t, docsKapaOneAnswer)
	d := k.retriever()
	ctx := context.Background()
	cases := []struct {
		text  string
		query string
		ok    bool
	}{
		{"Betty, what is a spoke?", "what is a spoke", true},
		{"Betty, can you explain the governor?", "explain the governor", true},
		{"how does hive work", "how does hive work", true},
		{"what does the ACMM trust level mean", "what does the ACMM trust level mean", true},
		{"what is hive's license", "what is hive's license", true},
		{"how are you today", "how are you today", true},
		// Not documentation questions: no request at all.
		{"what is the capital of France", "", false},
		{"how many open PRs are there", "", false},
		{"who won the world cup", "", false},
		{"what is the weather in Boston", "", false},
		// Intro questions are hers to answer, not the docs service.
		{"Betty, who are you?", "", false},
	}
	for _, c := range cases {
		t.Run(c.text, func(t *testing.T) {
			before := k.requests()
			got := d.Retrieve(ctx, c.text, nil, retrieveLimit)
			if !c.ok {
				if len(got) != 0 || k.requests() != before {
					t.Fatalf("%q must not reach the docs service", c.text)
				}
				return
			}
			if k.requests() != before+1 || k.queries[len(k.queries)-1] != c.query {
				t.Fatalf("%q sent %v, want %q", c.text, k.queries, c.query)
			}
			if len(got) == 0 || got[0].Source != SourceDocsKapa {
				t.Fatalf("%q got %+v", c.text, got)
			}
		})
	}
}

func TestIntentHiveStatusQuestions(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		{"what's the status of the hive", true},
		{"how many open issues are there", true},
		{"how many issues are open", true},
		{"how many open pull requests are there", true},
		{"what PRs are open in the hive repo", true},
		{"what's the board pressure", true},
		{"what's the BP right now", true},
		{"what's the board pressure of hive's hive", true},
		{"which agents are running", true},
		{"which agents are working", true},
		{"what are the agents working on", true},
		{"what's the merge queue look like", true},
		{"what's ready to merge right now", true},
		{"is anything eligible to merge", true},
		{"what can we merge", true},
		{"what issues are open right now", true},
		{"what did the hive merge recently", true},
		{"anything recently merged", true},
		{"what's blocked in the repo", true},
		{"what does the hive dashboard say about coverage", true},
		{"what's happening in the hive", true},
		{"is anything waiting on me", true},
		{"which PRs need my review", true},
		{"what needs a decision", true},
		{"are there any issues that need my attention", true},
		{"what is pull request 18689 about", true},
		{"what's issue #42", true},
		{"what is the hive's fleet health", true},
		{"what's the hive coverage", true},
		// Not the hive's live state.
		{"who owns the deploy pipeline", false},
		{"are we blocked on the design review", false},
		{"any issues with the audio", false},
		{"pay attention to the demo", false},
		{"what is the merge conflict policy", false},
		{"how does a Git repository work", false},
		{"which agents are in the movie", false},
		{"what's on the board for the sprint", false},
		{"the hive is slow today", false},
		{"what is the capital of France", false},
		{"how does the cert rotation work", false},
		{"what issues do you see with the design", false},
	}
	for _, c := range cases {
		t.Run(c.text, func(t *testing.T) {
			if got := IsHiveStatusQuestion(suiteQuery(c.text).Query); got != c.want {
				t.Fatalf("IsHiveStatusQuestion(%q) = %v, want %v", suiteQuery(c.text).Query, got, c.want)
			}
		})
	}
}

// The status retriever answers each family from its own brief, and a
// non-status question gets nothing.
func TestIntentStatusSourceRouting(t *testing.T) {
	var calls struct{ repos, merge, issues, item int }
	r := HiveStatusRetriever{
		Brief: func(context.Context) (string, error) { return "Open now: 40 issues and 12 PRs.", nil },
		Item: func(_ context.Context, n int) (string, bool) {
			if n != 42 {
				return "", false
			}
			calls.item++
			return "PR #42: add the pause command.", true
		},
		Repos: func(context.Context) (string, error) {
			calls.repos++
			return "hivecommons/hive: 40 open items", nil
		},
		Merge: func(context.Context) (string, error) {
			calls.merge++
			return "2 ready to merge, 3 held.", nil
		},
		Issues: func(context.Context) (string, error) {
			calls.issues++
			return "21223 betty one-on-one; 21200 stream refused.", nil
		},
	}
	cases := []struct {
		text                             string
		wantRepos, wantMerge, wantIssues bool
		wantItem                         bool
		empty                            bool
	}{
		{"how many open issues are there?", false, false, false, false, false},
		{"what's the board pressure of the hive?", false, false, false, false, false},
		{"what repos does this hive manage?", true, false, false, false, false},
		{"which repositories is the hive working on?", true, false, false, false, false},
		{"what does the merge pipeline look like?", false, true, false, false, false},
		{"what's ready to merge right now?", false, true, false, false, false},
		{"what issues are open right now?", false, false, true, false, false},
		{"which issues are open in the backlog?", false, false, true, false, false},
		{"list the open issues in the hive", false, false, true, false, false},
		{"what is pull request 42 about?", false, false, false, true, false},
		{"what's issue #42", false, false, false, true, false},
		{"who owns the deploy pipeline?", false, false, false, false, true},
		{"how does the cert rotation work?", false, false, false, false, true},
		{"tell me about Kubernetes", false, false, false, false, true},
	}
	for _, c := range cases {
		t.Run(c.text, func(t *testing.T) {
			calls.repos, calls.merge, calls.issues, calls.item = 0, 0, 0, 0
			got := r.Retrieve(context.Background(), c.text, nil, retrieveLimit)
			if c.empty {
				if len(got) != 0 {
					t.Fatalf("%q must get nothing: %+v", c.text, got)
				}
				return
			}
			var repos, merges, issues, items bool
			for _, s := range got {
				switch s.Title {
				case "The hive's repositories":
					repos = true
				case "The merge pipeline":
					merges = true
				case "Open issues":
					issues = true
				case "Open item 42":
					items = true
				}
			}
			if repos != c.wantRepos || merges != c.wantMerge || issues != c.wantIssues || items != c.wantItem {
				t.Fatalf("%q: repos=%v merge=%v issues=%v item=%v, want %v %v %v %v (%+v)",
					c.text, repos, merges, issues, items, c.wantRepos, c.wantMerge, c.wantIssues, c.wantItem, got)
			}
			if !hasHiveStatus(got) {
				t.Fatalf("%q got no live status snippet: %+v", c.text, got)
			}
		})
	}
}

func TestIntentRepoAndPipelineQuestions(t *testing.T) {
	cases := []struct {
		text     string
		repos    bool
		pipeline bool
		issues   bool
	}{
		{"what repos does this hive manage?", true, false, false},
		{"which repositories is the hive working on?", true, false, false},
		{"what repositories do you watch?", true, false, false},
		{"which repos does our hive track?", true, false, false},
		{"what repo does the hive cover?", true, false, false},
		{"how does a Git repository work?", false, false, false},
		{"which repository has the slowest CI?", false, false, false},
		{"what does the merge pipeline look like?", false, true, false},
		{"why is the merge queue backed up?", false, true, false},
		{"what can we merge today?", false, true, false},
		{"is anything ready to merge?", false, true, false},
		{"what is a merge conflict?", false, false, false},
		{"what issues are open right now?", false, false, true},
		{"which issues are open in the backlog?", false, false, true},
		{"list the open issues in the hive", false, false, true},
		{"give me the issues that are open", false, false, true},
		{"how many issues are open?", false, false, false},
		{"what issues do you see with the design?", false, false, false},
	}
	for _, c := range cases {
		t.Run(c.text, func(t *testing.T) {
			if got := IsHiveReposQuestion(c.text); got != c.repos {
				t.Errorf("IsHiveReposQuestion(%q) = %v, want %v", c.text, got, c.repos)
			}
			if got := IsMergePipelineQuestion(c.text); got != c.pipeline {
				t.Errorf("IsMergePipelineQuestion(%q) = %v, want %v", c.text, got, c.pipeline)
			}
			if got := IsHiveIssuesListQuestion(c.text); got != c.issues {
				t.Errorf("IsHiveIssuesListQuestion(%q) = %v, want %v", c.text, got, c.issues)
			}
		})
	}
}

func TestIntentMeetingHistoryQuestions(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		{"what did we decide in the last meeting", true},
		{"what did we decide", true},
		{"what was decided about the release", true},
		{"what happened in the last meeting", true},
		{"what did we discuss yesterday", true},
		{"what was discussed on the call", true},
		{"recap of the meeting", true},
		{"recap of the last one", true},
		{"summary of the meeting", true},
		{"what did I miss", true},
		{"any decisions from the meeting", true},
		{"what decisions were made", true},
		{"what meetings did you attend", true},
		{"which meetings have we had", true},
		{"the meeting about the certificate", true},
		{"meeting notes from yesterday", true},
		// Not about a past meeting.
		{"what should we discuss next", false},
		{"when is the next meeting", false},
		{"what did the meeting cost", false},
		{"how do meetings work in hive", false},
		{"can you join this meeting", false},
		{"what is on the agenda", false},
	}
	for _, c := range cases {
		t.Run(c.text, func(t *testing.T) {
			if got := IsMeetingHistoryQuestion(c.text); got != c.want {
				t.Fatalf("IsMeetingHistoryQuestion(%q) = %v, want %v", c.text, got, c.want)
			}
		})
	}
}

func TestIntentProductQuestions(t *testing.T) {
	cases := []struct {
		text  string
		want  bool
		voice bool
		meet  bool
		pos   bool
	}{
		{"what is hive", true, false, false, false},
		{"tell me about hive commons", true, false, false, false},
		{"what does hive do", true, false, false, false},
		{"how does hive compare to devin", true, false, false, true},
		{"what are hive's competitors", true, false, false, true},
		{"which voice memo providers do you support", true, true, false, false},
		{"which meeting platforms do you support", true, false, true, false},
		{"does hive work with zoom", true, false, true, false},
		{"tell me all you know about hive", true, false, false, false},
		{"what is a spoke", false, false, false, false},
		{"how does a hub work", false, false, false, false},
		{"what is the capital of France", false, false, false, false},
		{"what's the weather in Boston", false, false, false, false},
		{"who won the game", false, false, false, false},
		{"how many open issues are there", false, false, false, false},
	}
	for _, c := range cases {
		t.Run(c.text, func(t *testing.T) {
			if got := IsProductQuestion(c.text); got != c.want {
				t.Fatalf("IsProductQuestion(%q) = %v, want %v", c.text, got, c.want)
			}
			if !c.want {
				if got := ProductBrief(c.text); got != nil {
					t.Fatalf("ProductBrief(%q) = %+v, want nothing", c.text, got)
				}
				return
			}
			brief := ProductBrief(c.text)
			var voice, meet, pos bool
			for _, s := range brief {
				switch s.Title {
				case briefTitleVoice:
					voice = true
				case briefTitleMeetings:
					meet = true
				case briefTitlePositioning:
					pos = true
				}
			}
			if voice != c.voice || meet != c.meet || pos != c.pos {
				t.Fatalf("ProductBrief(%q) sections voice=%v meeting=%v positioning=%v, want %v %v %v",
					c.text, voice, meet, pos, c.voice, c.meet, c.pos)
			}
			if len(brief) < 2 {
				t.Fatalf("a product question gets the overview and a section: %+v", brief)
			}
		})
	}
}

func TestIntentWebSearchGuard(t *testing.T) {
	cases := []struct {
		text     string
		ok       bool
		explicit bool
		query    string
	}{
		{"what is the population of France", true, false, "what is the population of France"},
		{"what is the capital of Australia", true, false, "what is the capital of Australia"},
		{"who won the 2022 world cup", true, false, "who won the 2022 world cup"},
		{"what is a Kubernetes pod", true, false, "what is a Kubernetes pod"},
		{"look up the population of France", true, false, "the population of France"},
		{"look up the population of France online", true, true, "the population of France"},
		{"search the web for the latest kubernetes CVE", true, true, "the latest kubernetes CVE"},
		{"google the kubernetes release notes", true, true, "the kubernetes release notes"},
		{"do a quick web search for CNCF sandbox projects", true, true, "CNCF sandbox projects"},
		// The hive's own state, product, names and meeting never leave.
		{"what's the hive status right now", false, false, ""},
		{"how many open PRs are there", false, false, ""},
		{"what's the merge pipeline look like", false, false, ""},
		{"what does the hive dashboard say", false, false, ""},
		{"tell me about hive", false, false, ""},
		{"what is our deploy pipeline", false, false, ""},
		{"what's in the transcript", false, false, ""},
		{"what are the action items", false, false, ""},
		{"who is Betty", false, false, ""},
		{"what did Betty say about the deploy", false, false, ""},
		{"", false, false, ""},
		{"Betty?", false, false, ""},
	}
	for _, c := range cases {
		t.Run(c.text, func(t *testing.T) {
			query, ok := suiteGuard().Query(c.text)
			if ok != c.ok {
				t.Fatalf("Query(%q) ok = %v, want %v (query %q)", c.text, ok, c.ok, query)
			}
			if !c.ok {
				return
			}
			if query != c.query {
				t.Fatalf("Query(%q) = %q, want %q", c.text, query, c.query)
			}
			if got := cleanQuery(c.text).Explicit; got != c.explicit {
				t.Fatalf("explicit(%q) = %v, want %v", c.text, got, c.explicit)
			}
		})
	}
	// A request that names a web search may reach the web even about the
	// hive: the speaker asked for exactly that.
	if _, ok := suiteGuard().Query("search the web for the latest hive release"); !ok {
		t.Fatal("an explicit web search about the hive must be allowed")
	}
}

// Small talk and process chatter must not look like an action, the hive's
// live state or a product question.
func TestIntentSmallTalkDoesNotMisroute(t *testing.T) {
	cases := []string{
		"thanks, that helps",
		"good morning everyone",
		"how are you today",
		"can you hear me",
		"what do you think about the design",
		"let's take a break",
		"that was a good meeting",
		"I'll be back in five",
		"the build is green",
		"design review at three",
		"we should ship the feature",
		"nice work on the demo",
		"can you repeat that",
		"sounds good to me",
	}
	for _, text := range cases {
		t.Run(text, func(t *testing.T) {
			if typ, subject, ok := DetectAction(text); ok {
				t.Fatalf("DetectAction(%q) = (%q, %q, true), want no action", text, typ, subject)
			}
			if IsHiveStatusQuestion(text) {
				t.Fatalf("IsHiveStatusQuestion(%q) must be false", text)
			}
			if IsProductQuestion(text) {
				t.Fatalf("IsProductQuestion(%q) must be false", text)
			}
			if IsMeetingHistoryQuestion(text) {
				t.Fatalf("IsMeetingHistoryQuestion(%q) must be false", text)
			}
		})
	}
}

// A question about the hive's live state is answered by the live source
// alone, never by the product brief (the status retriever stops Gather).
func TestIntentLiveStatusIsNotTheProductBrief(t *testing.T) {
	if IsProductQuestion("how many open issues does the hive have") {
		t.Fatal("a count of open issues is live state, not a product question")
	}
	if briefWanted("how many open issues does the hive have") {
		t.Fatal("a plain status question wants no brief section")
	}
	if !briefWanted("tell me all you know about hive right now") {
		t.Fatal("a broad product question still wants the brief beside the state")
	}
	snips := []Snippet{{Source: HiveStatusSource, Title: "The hive right now", Text: "40 issues, 12 PRs."}}
	if got := (ProductRetriever{Live: HiveStatusRetriever{Brief: func(context.Context) (string, error) {
		return "40 issues.", nil
	}}}).Retrieve(context.Background(), "how many open issues are there", nil, retrieveLimit); len(got) != 1 {
		t.Fatalf("a plain status question gets the state only: %+v", got)
	}
	if !strings.Contains(snips[0].Text, "40") {
		t.Fatal("sanity")
	}
}
