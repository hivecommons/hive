package knowledge

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newMMRPrimer(t *testing.T) *Primer {
	t.Helper()
	return &Primer{
		config:   PrimerConfig{MaxFacts: 25},
		logger:   slog.Default(),
		embedder: NewEmbeddingCache(NewTFEmbedder(EmbeddingDim)),
	}
}

// A near-duplicate restatement folds into its higher-ranked representative,
// the count is reported, and the render's omission marker names it (#22340).
func TestPrimerMMR_CollapsesNearDuplicatesIntoOne(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(searchResponse{
			Total: 3,
			Results: []searchResult{
				{
					Slug:  "guard-join",
					Title: "Guard .join() against undefined",
					// Ranked first: this is the cluster's representative.
					Confidence: 0.95,
					Type:       "gotcha",
					Status:     "verified",
					Snippet:    "Always use (arr || []).join() when the array may be undefined in a card.",
				},
				{
					Slug:       "guard-join-restated",
					Title:      "Guard .join() against undefined",
					Confidence: 0.94,
					Type:       "gotcha",
					Status:     "verified",
					Snippet:    "Always use (arr || []).join() when the array may be undefined in a card at render.",
				},
				{
					Slug:       "envtest-timeout",
					Title:      "envtest control plane times out after 30s",
					Confidence: 0.55,
					Type:       "gotcha",
					Status:     "verified",
					Snippet:    "Raise the etcd client timeout; the default 20s is too short for a cold control plane.",
				},
			},
		})
	}))
	defer srv.Close()

	primer := NewPrimer([]LayerConfig{{Type: LayerProject, URL: srv.URL, Shared: true}},
		PrimerConfig{MaxFacts: 10}, slog.Default())
	pk := primer.Prime(context.Background(), []string{"card.tsx"}, []string{"join"})

	if len(pk.Facts) != 2 {
		t.Fatalf("expected the duplicate cluster to collapse to 2 facts, got %d: %+v", len(pk.Facts), strings.Join(slugsInOrder(pk.Facts), ","))
	}
	if pk.Collapsed != 1 {
		t.Fatalf("expected Collapsed=1, got %d", pk.Collapsed)
	}
	// Exactly one of the two restatements survives — the representative. Which
	// slug it is depends on the rerank's tiny confidence difference, so assert
	// the cluster size rather than the winner.
	survivors := 0
	for _, f := range pk.Facts {
		if f.Slug == "guard-join" || f.Slug == "guard-join-restated" {
			survivors++
		}
	}
	if survivors != 1 {
		t.Fatalf("the duplicate cluster should leave exactly one fact, got %v", strings.Join(slugsInOrder(pk.Facts), ","))
	}

	out, omitted := pk.Render()
	if omitted.Collapsed != 1 {
		t.Fatalf("render should report the collapse, got %+v", omitted)
	}
	if !strings.Contains(out, "1 near-duplicates collapsed") {
		t.Fatalf("omission marker should name the collapsed count, got:\n%s", out)
	}
	if !strings.Contains(out, PrimerTruncatedMarker) {
		t.Fatalf("collapsed count must ride the existing marker, got:\n%s", out)
	}
}

// MMR picks a lower-ranked but dissimilar fact over a restated higher-ranked
// one: relevance alone would take the restatement (#22340).
func TestPrimerMMR_PrefersDissimilarOverRestated(t *testing.T) {
	p := newMMRPrimer(t)
	candidates := []Fact{
		{Slug: "a", Title: "A", Confidence: 0.95},
		{Slug: "a-restated", Title: "A restated", Confidence: 0.90},
		{Slug: "c", Title: "C", Confidence: 0.60},
	}
	// Hand-built embeddings so the similarities are exact: a-restated is
	// near a, c is orthogonal to both.
	embs := [][]float64{
		{1, 0},
		{0.98, 0.199}, // cosine ~0.98 with a
		{0, 1},
	}

	out := p.mmrSelect(candidates, embs, DefaultPrimerMMRLambda)
	if len(out) != 3 {
		t.Fatalf("selection must not drop facts, got %d", len(out))
	}
	if out[0].Slug != "a" {
		t.Fatalf("first pick should be the most relevant fact, got %s", out[0].Slug)
	}
	if out[1].Slug != "c" {
		t.Fatalf("second pick should prefer the dissimilar fact c over the restatement, got %s", out[1].Slug)
	}
	if out[2].Slug != "a-restated" {
		t.Fatalf("restatement should come last, got %s", out[2].Slug)
	}
}

// The MMR weight is a config knob with a named default.
func TestPrimerMMR_LambdaConfigurable(t *testing.T) {
	p := newMMRPrimer(t)
	if got := p.mmrLambda(); got != DefaultPrimerMMRLambda {
		t.Fatalf("default lambda = %v, want %v", got, DefaultPrimerMMRLambda)
	}
	p.config.MMRLambda = 0.3
	if got := p.mmrLambda(); got != 0.3 {
		t.Fatalf("configured lambda = %v, want 0.3", got)
	}
	// Out-of-range values fall back rather than producing nonsense.
	p.config.MMRLambda = 1.5
	if got := p.mmrLambda(); got != DefaultPrimerMMRLambda {
		t.Fatalf("invalid lambda = %v, want the default", got)
	}
}

// The fact and byte budgets are unchanged by the new selection.
func TestPrimerMMR_BudgetsUnchanged(t *testing.T) {
	p := NewPrimer(nil, PrimerConfig{}, slog.Default())
	if p.config.MaxFacts != 25 {
		t.Fatalf("max facts default = %d, want 25", p.config.MaxFacts)
	}
	if p.MaxBytes() != 8192 {
		t.Fatalf("max bytes default = %d, want 8192", p.MaxBytes())
	}

	facts := make([]Fact, 0, 40)
	for i := 0; i < 40; i++ {
		facts = append(facts, Fact{
			Slug:   "fact-" + string(rune('a'+i%26)) + string(rune('a'+i/26)),
			Title:  "Distinct fact " + string(rune('a'+i%26)),
			Type:   FactGotcha,
			Body:   strings.Repeat("distinct body text ", 20),
			Status: "verified",
		})
	}
	pk := &PrimedKnowledge{Facts: facts, MaxBytes: DefaultPrimerMaxBytes}
	out, omitted := pk.Render()
	if len(out) > DefaultPrimerMaxBytes {
		t.Fatalf("render exceeded the 8 KiB cap: %d bytes", len(out))
	}
	if omitted.Facts == 0 || omitted.Facts >= len(facts) {
		t.Fatalf("expected the byte cap to drop some but not all facts, omitted=%+v", omitted)
	}
}

// The same candidates render identically run after run, ties included.
func TestPrimerMMR_DeterministicOutput(t *testing.T) {
	p := newMMRPrimer(t)
	candidates := []Fact{
		{Slug: "a", Title: "Alpha", Type: FactGotcha, Body: "first rule about locking", Confidence: 0.8, Status: "verified"},
		{Slug: "b", Title: "Beta", Type: FactGotcha, Body: "second rule about locking", Confidence: 0.8, Status: "verified"},
		{Slug: "c", Title: "Gamma", Type: FactGotcha, Body: "totally different subject matter", Confidence: 0.8, Status: "verified"},
		{Slug: "d", Title: "Delta", Type: FactGotcha, Body: "another unrelated approach", Confidence: 0.8, Status: "verified"},
		{Slug: "e", Title: "Epsilon", Type: FactPattern, Body: "naming conventions for handlers", Confidence: 0.8, Status: "verified"},
	}

	var want string
	var wantSlugs string
	for i := 0; i < 5; i++ {
		out, collapsed := p.collapseAndDiversify(append([]Fact(nil), candidates...))
		pk := &PrimedKnowledge{Facts: out, Collapsed: collapsed, MaxBytes: DefaultPrimerMaxBytes}
		text, _ := pk.Render()
		slugs := strings.Join(slugsInOrder(out), ",")
		if i == 0 {
			want, wantSlugs = text, slugs
			continue
		}
		if slugs != wantSlugs {
			t.Fatalf("run %d selected %s, run 0 selected %s", i, slugs, wantSlugs)
		}
		if text != want {
			t.Fatalf("run %d rendered differently:\n%s\n---\n%s", i, text, want)
		}
	}
}

func slugsInOrder(facts []Fact) []string {
	out := make([]string, len(facts))
	for i, f := range facts {
		out[i] = f.Slug
	}
	return out
}
