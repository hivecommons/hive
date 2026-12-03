package betty

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// docsKapa is a fake kapa.ai docs service: it records the questions, keys,
// agents and integration ids it was sent, and answers from a settable body.
// No test reaches the network.
type docsKapa struct {
	srv *httptest.Server
	mu  sync.Mutex
	// queries, keys, agents, integrations, methods and paths record every
	// request.
	queries      []string
	keys         []string
	agents       []string
	integrations []string
	methods      []string
	paths        []string
	body         string
	code         int
}

func newDocsKapa(t *testing.T, body string) *docsKapa {
	t.Helper()
	k := &docsKapa{body: body, code: http.StatusOK}
	k.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			IntegrationID string `json:"integration_id"`
			Query         string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		k.mu.Lock()
		k.queries = append(k.queries, q.Query)
		k.keys = append(k.keys, r.Header.Get("X-API-KEY"))
		k.agents = append(k.agents, r.Header.Get("User-Agent"))
		k.integrations = append(k.integrations, q.IntegrationID)
		k.methods = append(k.methods, r.Method)
		k.paths = append(k.paths, r.URL.Path)
		body, code := k.body, k.code
		k.mu.Unlock()
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(k.srv.Close)
	return k
}

func (k *docsKapa) requests() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.queries)
}

func (k *docsKapa) set(body string, code int) {
	k.mu.Lock()
	k.body, k.code = body, code
	k.mu.Unlock()
}

func (k *docsKapa) retriever() DocsRetriever {
	return DocsRetriever{SiteID: "site-1", APIKey: "kapa-key", IntegrationID: "integ-1", BaseURL: k.srv.URL, Client: k.srv.Client(),
		Match: NewMatcher("Betty", []string{"betty", "betty bee", "hive"})}
}

const docsKapaOneAnswer = `{"answer":"A spoke is one running hive, on Kubernetes, Podman or Docker Compose; a hub manages a fleet of spokes.",
	"references":[{"title":"Spokes","url":"https://docs.example/spokes"},{"title":"The hub","link":"https://docs.example/hub"}]}`

func TestDocsRetrieverAnswers(t *testing.T) {
	k := newDocsKapa(t, docsKapaOneAnswer)
	d := k.retriever()
	if d.Name() != docsName || !d.Public() {
		t.Fatalf("name %q", d.Name())
	}
	ctx := context.Background()
	got := d.Retrieve(ctx, "Betty, can you tell me what a spoke is?", nil, retrieveLimit)
	if len(got) != 3 {
		t.Fatalf("got %+v", got)
	}
	if got[0].Source != SourceDocsKapa || got[0].Title != "Docs answer: what a spoke is" ||
		!strings.Contains(got[0].Text, "A spoke is one running hive") || !strings.Contains(got[0].Text, "According to the project's documentation.") {
		t.Fatalf("answer %+v", got[0])
	}
	// The first cited page backs the answer snippet; both pages reach the
	// context, so their links can be posted in chat.
	if got[0].URL != "https://docs.example/spokes" {
		t.Fatalf("answer url %q", got[0].URL)
	}
	if got[1].Source != SourceDocsKapaPage || got[1].Title != "Spokes" || got[1].URL != "https://docs.example/spokes" ||
		got[2].Title != "The hub" || got[2].URL != "https://docs.example/hub" {
		t.Fatalf("pages %+v %+v", got[1], got[2])
	}
	// The answer settles the question like the product brief does.
	if !AnsweredLocally(got) || !strings.Contains(LocalAnswerNotes(got), "project docs") {
		t.Fatal("a docs answer must settle the answer and stop research")
	}
	// One POST to the workspace's chat endpoint, with the key, the generic
	// agent, the integration id and the cleaned question: her name and the
	// framing are not sent.
	if k.requests() != 1 || k.methods[0] != http.MethodPost || k.paths[0] != "/query/v1/projects/site-1/chat/" ||
		k.keys[0] != "kapa-key" || k.agents[0] != DefaultDocsKapaUserAgent || k.integrations[0] != "integ-1" || k.queries[0] != "what a spoke is" {
		t.Fatalf("request: methods=%v paths=%v keys=%v agents=%v integrations=%v queries=%v", k.methods, k.paths, k.keys, k.agents, k.integrations, k.queries)
	}
	// A page without a usable URL is dropped, and the answer still stands;
	// the vendor's relevant_sources naming counts too.
	k.set(`{"answer":"Agents are configured per hive.","relevant_sources":[{"title":"No url","text":"x"},{"title":"Agents","source_url":"https://docs.example/agents"}]}`, http.StatusOK)
	got = d.Retrieve(ctx, "how do spokes work", nil, retrieveLimit)
	if len(got) != 2 || got[1].Title != "Agents" || got[1].URL != "https://docs.example/agents" {
		t.Fatalf("source_url pages %+v", got)
	}
	// An unsure docs assistant is no answer: the persona's other sources
	// answer as they would have.
	k.set(`{"answer":"Maybe spokes are hive instances.","is_uncertain":true}`, http.StatusOK)
	if got := d.Retrieve(ctx, "how do spokes work", nil, retrieveLimit); got != nil {
		t.Fatalf("uncertain answer %+v", got)
	}
}

func TestDocsRetrieverFallsThrough(t *testing.T) {
	k := newDocsKapa(t, docsKapaOneAnswer)
	d := k.retriever()
	ctx := context.Background()
	// Not documentation questions about the project: nothing is sent.
	for _, q := range []string{
		"what is kubernetes",
		"how do i install helm",
		"what's the weather in boston",
		"what's the difference between tcp and udp",
		// The hive's live state, not its docs.
		"how many open issues are there in total",
		"what is pr 18689 about",
		// About the persona, not the project.
		"who is Betty",
		"",
	} {
		if got := d.Retrieve(ctx, q, nil, retrieveLimit); got != nil {
			t.Errorf("%q: %+v", q, got)
		}
	}
	if k.requests() != 0 {
		t.Fatalf("non-docs questions reached the docs service: %v", k.queries)
	}
	// No room, no workspace, no key: no call.
	if got := d.Retrieve(ctx, "how does hive work", nil, 0); got != nil {
		t.Fatal(got)
	}
	if got := (DocsRetriever{APIKey: "k", BaseURL: k.srv.URL}).Retrieve(ctx, "how does hive work", nil, retrieveLimit); got != nil {
		t.Fatal("no workspace")
	}
	if got := (DocsRetriever{SiteID: "site-1", BaseURL: k.srv.URL}).Retrieve(ctx, "how does hive work", nil, retrieveLimit); got != nil {
		t.Fatal("no key")
	}
	if k.requests() != 0 {
		t.Fatal("a call was made without workspace or key")
	}
	// A failing, empty, malformed or slow service answers nothing: the
	// persona's other sources answer as they would have.
	d.Retrieve(ctx, "how does hive work", nil, retrieveLimit) // prime the count
	before := k.requests()
	for _, body := range []string{
		`{"answer":"","status":"NO_ANSWER_FOUND"}`,
		`{"answer":"","status":"INSUFFICIENT_DATA"}`,
		`{"answer":"An answer with a failure status","status":"ERROR"}`,
		`{`,
		``,
	} {
		k.set(body, http.StatusOK)
		if got := d.Retrieve(ctx, "how does hive work", nil, retrieveLimit); got != nil {
			t.Errorf("body %q: %+v", body, got)
		}
	}
	k.set(`{"answer":"x"}`, http.StatusTooManyRequests)
	if got := d.Retrieve(ctx, "how does hive work", nil, retrieveLimit); got != nil {
		t.Error("a limited service answered")
	}
	if n := k.requests(); n != before+6 {
		t.Fatalf("requests %d, want %d", n, before+6)
	}
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer slow.Close()
	defer close(release)
	sd := DocsRetriever{SiteID: "site-1", APIKey: "k", BaseURL: slow.URL, Timeout: 50 * time.Millisecond}
	start := time.Now()
	if got := sd.Retrieve(ctx, "how does hive work", nil, retrieveLimit); got != nil {
		t.Fatal(got)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("timeout not honoured")
	}
}

func TestDocsQuestionIntent(t *testing.T) {
	for _, c := range []struct {
		q  string
		ok bool
	}{
		{"how does hive work", true},
		{"what is hive", true},
		{"what is a spoke", true},
		{"how do i configure the governor", true},
		{"how do you take notes", true},
		{"does hive support linear", true},
		{"what do you know about hive", true},
		{"which voice memo providers do you support", true},
		{"how do i set up a spoke on kubernetes", true},
		{"what is kubernetes", false},
		{"how do i install helm", false},
		{"what is the weather in boston", false},
		{"what's the difference between tcp and udp", false},
		{"how many open issues are there", false},
		{"what time is it", false},
		{"", false},
	} {
		if ok := docsQuestion(c.q); ok != c.ok {
			t.Errorf("docsQuestion(%q) = %v; want %v", c.q, ok, c.ok)
		}
	}
}

// A persona whose sources include the docs service answers within the wider
// retrieval window; every other persona keeps the default.
func TestDocsRetrieverWidensRetrieveWindow(t *testing.T) {
	s := testSettings()
	if New(s, Deps{Retrievers: []Retriever{KnowledgeRetriever{}}}).s.RetrieveTimeout != DefaultRetrieveTimeout {
		t.Fatal("the default window changed")
	}
	e := New(s, Deps{Retrievers: []Retriever{DocsRetriever{SiteID: "s", APIKey: "k"}, KnowledgeRetriever{}}})
	if e.s.RetrieveTimeout != DefaultDocsRetrieveTimeout {
		t.Fatalf("window %v", e.s.RetrieveTimeout)
	}
}
