//go:build integration

package betty

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/meetings/meetllm"
)

// TestLiveBettyPersonaSmoke exercises the production persona through the
// real meeting engine against a live meetings model, and optionally the
// live docs and web sources. It is the manual counterpart to the
// deterministic conversation suite: hundreds of cases run in CI against
// fakes, and this one call runs on a machine that has a model backend.
//
// Run it with scripts/betty-live-smoke.sh. It skips unless a meetings model
// is configured in the environment (HIVE_MEETING_LLM_ENDPOINT and
// HIVE_MEETING_LLM_MODEL, or HIVE_MEETING_LLM_BACKEND).
//
// Optional environment:
//
//	BETTY_SMOKE_LINES       "|"-separated lines to say (default: three)
//	BETTY_SMOKE_WEB         "1" to add SearXNG + keyless public sources
//	BETTY_SMOKE_SEARXNG_URL SearXNG root when BETTY_SMOKE_WEB=1
//	BETTY_SMOKE_DOCS_SITE_ID, BETTY_SMOKE_DOCS_KEY, BETTY_SMOKE_DOCS_URL
//	BETTY_SMOKE_PRIVATE     comma-separated private names for the web guard
func TestLiveBettyPersonaSmoke(t *testing.T) {
	cfg, err := meetllm.FromEnv(os.Getenv)
	if err != nil {
		t.Skipf("no live meetings model configured: %v", err)
	}
	p := config.MeetingsPersonaConfig{}.Resolve()
	s := SettingsFrom(p)
	s.AnswerWait = 3 * time.Second
	s.ListeningTone = false

	var retrievers []Retriever
	if site := strings.TrimSpace(os.Getenv("BETTY_SMOKE_DOCS_SITE_ID")); site != "" {
		retrievers = append(retrievers, DocsRetriever{
			SiteID:  site,
			APIKey:  strings.TrimSpace(os.Getenv("BETTY_SMOKE_DOCS_KEY")),
			BaseURL: strings.TrimSpace(os.Getenv("BETTY_SMOKE_DOCS_URL")),
			Match:   NewMatcher(p.Name, p.Aliases),
		})
	}
	if os.Getenv("BETTY_SMOKE_WEB") == "1" {
		private := strings.Split(os.Getenv("BETTY_SMOKE_PRIVATE"), ",")
		retrievers = append(retrievers, PublicWebRetrievers(PublicWeb{
			SearxngURL: strings.TrimSpace(os.Getenv("BETTY_SMOKE_SEARXNG_URL")),
			Guard:      NewWebGuard(p.Name, p.Aliases, private),
		})...)
	}
	retrievers = WithProductBrief(retrievers)

	e := New(s, Deps{LLM: MeetLLM{Config: cfg}, Retrievers: retrievers, CanResearch: false})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.Start(ctx)
	defer e.Close()

	lines := strings.Split(smokeEnvOr("BETTY_SMOKE_LINES",
		"Betty, introduce yourself|Betty, what is a spoke?|Betty, what does the governor do?"), "|")
	replied := 0
	for _, raw := range lines {
		text := strings.TrimSpace(raw)
		if text == "" {
			continue
		}
		e.Observe(Line{Who: "Smoke", Text: text})
		rep, ok := smokeReply(e, s.AddressedTimeout+15*time.Second)
		if !ok {
			t.Fatalf("%q got no reply", text)
		}
		if strings.TrimSpace(rep.Text) == "" {
			t.Fatalf("%q got an empty reply: %+v", text, rep)
		}
		if rep.Text == fallbackUnsure || rep.Text == fallbackNoModel {
			t.Fatalf("%q hit the failure line %q (check the model backend)", text, rep.Text)
		}
		lower := strings.ToLower(rep.Text)
		for _, filler := range []string{"great question", "good question", "good point", "certainly", "absolutely"} {
			if strings.HasPrefix(lower, filler) {
				t.Fatalf("%q opened with filler %q: %q", text, filler, rep.Text)
			}
		}
		if rep.Trigger != TriggerIntro && len([]rune(rep.Text)) > ChatMaxChars {
			t.Fatalf("%q exceeded the chat cap: %d runes: %q", text, len([]rune(rep.Text)), rep.Text)
		}
		t.Logf("Q: %s\n  -> trigger=%s kind=%s research=%v\n  A: %s", text, rep.Trigger, rep.Kind, rep.Research != "", rep.Text)
		replied++
	}
	if replied == 0 {
		t.Fatal("the smoke said nothing")
	}
}

// smokeReply waits for the next reply, skipping the listening tone and the
// acknowledgement, which are not answers.
func smokeReply(e *Engine, d time.Duration) (Reply, bool) {
	deadline := time.After(d)
	for {
		select {
		case rep := <-e.Replies():
			if rep.Trigger == TriggerTone || rep.Trigger == TriggerAck {
				continue
			}
			return rep, true
		case <-deadline:
			return Reply{}, false
		}
	}
}

func smokeEnvOr(name, def string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return def
}
