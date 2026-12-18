package betty

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// The calculator's precedence, symbols and refusals, one case each, so the
// parser's branches are all exercised.
func TestDirectMathBranches(t *testing.T) {
	ok := map[string]string{
		"what is 3 minus 1":                 "3 minus 1 is 2.",
		"what is 10 divided by 4":           "10 divided by 4 is 2.5.",
		"what is 2 multiplied by 6":         "2 times 6 is 12.",
		"what is 9 over 3":                  "9 divided by 3 is 3.",
		"what is 2 x 3":                     "2 times 3 is 6.",
		"what is 1.5 plus 2.25":             "1.5 plus 2.25 is 3.75.",
		"what is 6 - 2 - 1":                 "6 minus 2 minus 1 is 3.",
		"calculate 100 / 8":                 "100 divided by 8 is 12.5.",
		"what is 50 percent of 30":          "50 percent of 30 is 15.",
		"solve 7 plus 5":                    "7 plus 5 is 12.",
		"what does 8 times 8 equal":         "8 times 8 is 64.",
		"hey betty could you compute 4 + 4": "4 plus 4 is 8.",
	}
	for text, want := range ok {
		a, found := DirectLocal(text, directNow)
		if !found || a.Answer != want {
			t.Errorf("DirectLocal(%q) = %q, %v; want %q", text, a.Answer, found, want)
		}
	}
	for _, text := range []string{
		"what is 5 divided by 0",
		"what is 3 * -2",
		"what is 5 plus",
		"what is 4 x 2 plus 1", // mixed precedence is spoken ambiguously
		"what is",
		"equals",
		"how much is a coffee",
	} {
		if a, found := DirectLocal(text, directNow); found {
			t.Errorf("DirectLocal(%q) = %q, want no answer", text, a.Answer)
		}
	}
}

func TestDirectUnitsBranches(t *testing.T) {
	ok := map[string]string{
		"Betty, what is 0 celsius in fahrenheit?":   "0 celsius is 32 fahrenheit.",
		"Betty, what is 212 fahrenheit in celsius?": "212 fahrenheit is 100 celsius.",
		"Betty, convert 100 meters to feet.":        "100 meters is 328.084 feet.",
		"Betty, convert 2 kg to pounds.":            "2 kg is 4.4092 pounds.",
		"Betty, how many kilograms in 500 grams?":   "500 grams is 0.5 kilograms.",
		"Betty, convert 12 inches to centimeters.":  "12 inches is 30.48 centimeters.",
		"Betty, 1 mile in kilometers.":              "1 mile is 1.6093 kilometers.",
	}
	for text, want := range ok {
		a, found := DirectLocal(text, directNow)
		if !found || a.Answer != want {
			t.Errorf("DirectLocal(%q) = %q, %v; want %q", text, a.Answer, found, want)
		}
	}
	for _, text := range []string{
		"Betty, convert 5 kilograms to miles.", // different families
		"Betty, convert 5 furlongs to miles.",  // unknown unit
		"Betty, convert 5 to miles.",           // no source unit
	} {
		if a, found := DirectLocal(text, directNow); found {
			t.Errorf("DirectLocal(%q) = %q, want no answer", text, a.Answer)
		}
	}
}

func TestDirectClockBranches(t *testing.T) {
	for _, text := range []string{"what's the time", "tell me the time", "what day is it", "current date"} {
		if _, found := DirectLocal(text, directNow); !found {
			t.Errorf("DirectLocal(%q): no answer", text)
		}
	}
	if _, found := DirectLocal("what is the release date", directNow); found {
		t.Error("a non-clock question must not read the clock")
	}
}

func TestTrimNum(t *testing.T) {
	cases := map[float64]string{0: "0", 1.5: "1.5", -0.00001: "0", 2.00001: "2", 1000000: "1000000"}
	for in, want := range cases {
		if got := trimNum(in); got != want {
			t.Errorf("trimNum(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestEvalExprRefusals(t *testing.T) {
	for _, in := range []string{"", "1 +", "1 $ 2", "1 / 0", "abc"} {
		if _, ok := evalExpr(in); ok {
			t.Errorf("evalExpr(%q) accepted an invalid expression", in)
		}
	}
}

// The direct gate is English-only: another language keeps the model.
func TestDirectAnswersEnglishOnly(t *testing.T) {
	persona := config.MeetingsPersonaConfig{Language: "es-ES"}.Resolve()
	s := SettingsFrom(persona)
	llm := &fakeLLM{}
	r := newRig(t, s, llm, fakeRetriever{hits: []Snippet{{Source: "knowledge", Title: "Release", Text: "The release ships Friday."}}})
	r.e.Observe(Line{Who: "Ana", Text: "Betty, doce por siete"})
	if rep := r.reply(); rep.Timing == nil || rep.Timing.Source == SourceDirect {
		t.Fatalf("a non-English meeting answered directly: %+v", rep)
	}
	if llm.n() == 0 {
		t.Fatal("the model was not called for a non-English meeting")
	}
}

// The cache's nil and default paths, and eviction of an expired entry on a
// new put.
func TestRetrievalCacheEdges(t *testing.T) {
	var nilCache *retrievalCache
	if _, ok := nilCache.get("k", time.Now()); ok {
		t.Fatal("nil cache served a hit")
	}
	nilCache.put("k", nil, time.Now()) // must not panic
	c := newRetrievalCache(0, 0)
	if c.ttl != DefaultRetrievalCacheTTL || c.max != DefaultRetrievalCacheSize {
		t.Fatalf("defaults %+v", c)
	}
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	c.put("a", []Snippet{{Title: "a"}}, now)
	c.put("b", []Snippet{{Title: "b"}}, now.Add(DefaultRetrievalCacheTTL+time.Second))
	if _, ok := c.get("a", now.Add(DefaultRetrievalCacheTTL+2*time.Second)); ok {
		t.Fatal("expired entry survived a later put")
	}
	if _, ok := c.get("", now); ok {
		t.Fatal("empty key served")
	}
}

func TestCompactSnippetsKeepsFirstOversized(t *testing.T) {
	huge := Snippet{Source: "knowledge", Title: "big", Text: strings.Repeat("a", maxPromptContextRunes*2)}
	got := compactSnippets([]Snippet{huge})
	if len(got) != 1 {
		t.Fatalf("the first snippet must always be kept: %+v", got)
	}
}
