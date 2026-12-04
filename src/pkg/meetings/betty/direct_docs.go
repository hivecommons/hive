package betty

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Project documentation through kapa.ai: a documentation question about the
// project itself ("how does hive work", "what is a spoke", "how do I
// configure the governor") is answered from the project's docs by its docs
// assistant, with the pages it cites linked in the meeting chat. The model's
// memory of a product is stale and vague next to the docs the workspace was
// built from. The workspace is a per-hive setting (meetings.docs_kapa), so
// the source is off unless configured, and a question that is not about the
// project, a failing or answer-less service, or a timeout contributes
// nothing: the persona's other sources answer as they would have, and a
// reply is never blocked on the docs source.

// Docs source constants.
const (
	// SourceDocsKapa is the docs answer's source, as cited and logged.
	SourceDocsKapa = "project docs"
	// SourceDocsKapaPage is one page the docs answer cited.
	SourceDocsKapaPage = "project docs page"
	// defaultDocsKapaURL is kapa.ai's API root.
	defaultDocsKapaURL = "https://api.kapa.ai"
	// docsKapaChatPath opens kapa.ai's chat endpoint; the workspace id and
	// "/chat/" complete it.
	docsKapaChatPath = "/query/v1/projects/"
	// DefaultDocsKapaTimeout bounds one docs answer. The answer is generated
	// on the docs service's side, so it is slower than a fact API.
	DefaultDocsKapaTimeout = 3500 * time.Millisecond
	// DefaultDocsRetrieveTimeout is the retrieval window a persona with the
	// docs source answers in (DefaultRetrieveTimeout otherwise). Only a
	// question the docs source asks about waits for it: every other question
	// is answered from sources that finish far inside the default window.
	DefaultDocsRetrieveTimeout = 4 * time.Second
	// DefaultDocsKapaUserAgent names the client generically: no person,
	// project or hive.
	DefaultDocsKapaUserAgent = "meeting-assistant/1.0 (automated; project documentation lookup)"
	// maxDocsAnswerRunes bounds a docs answer's text.
	maxDocsAnswerRunes = 600
	// docsKapaMaxPages is how many cited pages reach the context beside the
	// answer.
	docsKapaMaxPages = 2
)

// docsKapaFailStatuses are the answer states that carry no answer; anything
// else with text is taken (an endpoint that states no status works too).
var docsKapaFailStatuses = map[string]bool{
	"error": true, "failed": true, "no_answer": true, "no_answer_found": true, "insufficient_data": true,
}

// docsQuestionWords ask for an explanation or a how-to: a question whose
// answer is documentation.
var docsQuestionWords = []string{
	"how", "what", "which", "where", "who", "why", "when", "does", "can", "could",
	"explain", "describe", "docs", "documentation", "mean", "means",
	"configure", "config", "setup", "install", "enable", "disable", "deploy", "upgrade", "use",
	"support", "supported", "supports",
}

// docsAboutWords name the project or one of its parts, or address the
// persona as the product's voice: a question using one asks about the
// project, whose answer is in its docs. Speech-to-text writes "hive's" as
// "hives".
var docsAboutWords = []string{
	"hive", "hives", "hive commons", "hivecommons", "clanker", "contributor relay", "acmm",
	"spoke", "spokes", "hub", "hubs", "fleet", "inbox", "vault", "vaults", "bead", "beads",
	"work item", "work items", "agent", "agents", "dashboard", "governor", "knowledge",
	"backlog", "board", "you", "your",
}

// docsQuestion reports whether a cleaned query asks about the project in a
// way its documentation answers: a how, what or which question that names
// the product, one of its parts or the persona as the product's voice. The
// hive's live state is not documentation: those questions stay with the
// status source.
func docsQuestion(q string) bool {
	if IsHiveStatusQuestion(q) {
		return false
	}
	plain := plainText(q)
	return hasPhrase(plain, docsQuestionWords) && hasPhrase(plain, docsAboutWords)
}

// DocsRetriever answers documentation questions about the project from its
// docs through kapa.ai's chat API: POST <base>/query/v1/projects/<site
// id>/chat/ with the X-API-KEY header, one question, one answer with the
// pages it cites (the vendor contract pkg/askai/kapa.go pins). The question
// is the cleaned query, never the utterance; the answer and its pages are
// untrusted data like any web result. It is a public retriever: the question
// leaves the hive to the configured docs service, so an overheard room
// question never reaches it, exactly like the web search — only one
// addressed to the persona does.
type DocsRetriever struct {
	// SiteID is the kapa.ai workspace (project) id; empty turns the source
	// off.
	SiteID string
	// APIKey authenticates to the docs service. A secret; never logged.
	APIKey string
	// IntegrationID, when set, attributes the questions to the workspace's
	// HTTP API integration (kapa.ai's dashboard and analytics).
	IntegrationID string
	// BaseURL overrides kapa.ai's API root (tests, or a compatible
	// endpoint).
	BaseURL string
	// Match, when set, strips the persona's name from the question.
	Match  *Matcher
	Client *http.Client
	Logger *slog.Logger
	// Timeout bounds one answer; zero means DefaultDocsKapaTimeout.
	Timeout time.Duration
	// UserAgent overrides DefaultDocsKapaUserAgent.
	UserAgent string
}

// docsName is DocsRetriever's name.
const docsName = "docs"

// Name implements Retriever.
func (DocsRetriever) Name() string { return docsName }

// Public implements PublicRetriever: the question leaves the hive.
func (DocsRetriever) Public() bool { return true }

// Retrieve implements Retriever: one docs answer with its cited pages for a
// documentation question about the project. Anything else — not a docs
// question, no workspace or key, no answer, a slow or failing service —
// returns nothing.
func (d DocsRetriever) Retrieve(ctx context.Context, query string, _ []string, limit int) []Snippet {
	out, _ := d.RetrieveOutcome(ctx, query, nil, limit)
	return out
}

// RetrieveOutcome implements OutcomeRetriever: no answer from a working
// service is a miss; a non-200, a transport error or a timeout is
// unavailable (a service outage, never a knowledge gap); a question that is
// not about the docs is skipped.
func (d DocsRetriever) RetrieveOutcome(ctx context.Context, query string, _ []string, limit int) ([]Snippet, Outcome) {
	if limit <= 0 || d.SiteID == "" || d.APIKey == "" {
		return nil, OutcomeSkipped
	}
	text := query
	if d.Match != nil {
		if t := d.Match.Match(text, false); t.Intro {
			return nil, OutcomeSkipped
		} else if t.Addressed {
			text = t.Rest
		}
	}
	q := cleanQuery(text).Query
	if q == "" || !docsQuestion(q) {
		return nil, OutcomeSkipped
	}
	timeout := d.Timeout
	if timeout <= 0 {
		timeout = DefaultDocsKapaTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	out, outcome := d.ask(ctx, q, limit)
	logWebRetrieval(d.Logger, SourceDocsKapa, q, len(out), time.Since(start))
	return out, outcome
}

// docsKapaRequest is the body sent: the question, and the integration id
// when one is configured (attribution only).
type docsKapaRequest struct {
	IntegrationID string `json:"integration_id,omitempty"`
	Query         string `json:"query"`
}

// docsKapaAnswer mirrors the vendor's QueryResponse (pkg/askai/kapa.go pins
// it): the answer, whether the docs assistant was unsure of it, and the
// pages it cites as relevant_sources. References and Sources accept a
// compatible endpoint's names for the pages, and Status its outcome.
type docsKapaAnswer struct {
	Answer          string         `json:"answer"`
	Status          string         `json:"status"`
	IsUncertain     bool           `json:"is_uncertain"`
	RelevantSources []docsKapaPage `json:"relevant_sources"`
	// References and Sources are the pages behind the answer.
	References []docsKapaPage `json:"references"`
	Sources    []docsKapaPage `json:"sources"`
}

// docsKapaPage is one cited documentation page.
type docsKapaPage struct {
	Title     string `json:"title"`
	Text      string `json:"text"`
	URL       string `json:"url"`
	Link      string `json:"link"`
	SourceURL string `json:"source_url"`
}

// ask posts one question and returns the answer with its cited pages, or
// nil, and its outcome. One bounded POST, one bounded read; a non-200, a
// transport error or a timeout is unavailable; an explicit no-answer
// status, an unsure answer and an empty answer are a miss.
func (d DocsRetriever) ask(ctx context.Context, q string, limit int) ([]Snippet, Outcome) {
	body, err := json.Marshal(docsKapaRequest{IntegrationID: d.IntegrationID, Query: q})
	if err != nil {
		return nil, OutcomeSkipped
	}
	u := strings.TrimRight(base(d.BaseURL, defaultDocsKapaURL), "/") + docsKapaChatPath + url.PathEscape(d.SiteID) + "/chat/"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return nil, OutcomeSkipped
	}
	ua := d.UserAgent
	if ua == "" {
		ua = DefaultDocsKapaUserAgent
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-KEY", d.APIKey)
	hc := d.Client
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, OutcomeUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, OutcomeUnavailable
	}
	var a docsKapaAnswer
	if json.NewDecoder(io.LimitReader(resp.Body, maxDirectResponseBytes)).Decode(&a) != nil {
		return nil, OutcomeUnavailable
	}
	if docsKapaFailStatuses[strings.ToLower(strings.TrimSpace(a.Status))] || a.IsUncertain {
		return nil, OutcomeMiss
	}
	answer := stripHTML(a.Answer)
	if answer == "" {
		return nil, OutcomeMiss
	}
	out := []Snippet{{Source: SourceDocsKapa, Title: clip("Docs answer: "+q, maxSnippetRunes),
		Text: clip(answer, maxDocsAnswerRunes) + " According to the project's documentation."}}
	seen := map[string]bool{}
	for _, p := range append(append(a.RelevantSources, a.References...), a.Sources...) {
		if len(out) >= docsKapaMaxPages+1 || len(out) >= limit {
			break
		}
		u := strings.TrimSpace(p.URL)
		if u == "" {
			u = strings.TrimSpace(p.Link)
		}
		if u == "" {
			u = strings.TrimSpace(p.SourceURL)
		}
		if u == "" || seen[u] {
			continue
		}
		link, err := url.Parse(u)
		if err != nil || (link.Scheme != "https" && link.Scheme != "http") || link.Host == "" {
			continue
		}
		seen[u] = true
		title := stripHTML(p.Title)
		if title == "" {
			title = stripHTML(p.Text)
		}
		if title == "" {
			title = "Documentation"
		}
		if out[0].URL == "" {
			out[0].URL = link.String()
		}
		out = append(out, Snippet{Source: SourceDocsKapaPage, Title: clip(title, maxSnippetRunes),
			Text: clip(title, maxSnippetRunes) + " (" + clip(sanitize(link.String()), maxSnippetRunes) + ")", URL: link.String()})
	}
	return out, OutcomeHit
}
