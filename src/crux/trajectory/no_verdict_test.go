package trajectory

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const okVerdict = `{"divergent":false,"confidence":0.1,"reason":"ok"}`

// replyServer answers every review with reply's content and finish_reason, and
// passes the decoded request body to onRequest when set.
func replyServer(t *testing.T, onRequest func(map[string]any), reply func() (content, finish string)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if onRequest != nil {
			onRequest(body)
		}
		content, finish := reply()
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{
			"message":       map[string]any{"content": content},
			"finish_reason": finish,
		}}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestReviewReasoningEffortAndTokenCap pins hivecommons/hive#25869: the effort
// reaches the request, and the cap leaves room for reasoning unless it is off.
func TestReviewReasoningEffortAndTokenCap(t *testing.T) {
	for _, c := range []struct {
		name       string
		effort     string
		maxTokens  int
		wantEffort any // nil means the field is omitted
		wantMax    int
	}{
		{"unset", "", 0, nil, reasoningMaxTokens},
		{"none", " None ", 0, "none", verdictMaxTokens},
		{"low", "low", 0, "low", reasoningMaxTokens},
		{"explicit cap", "none", 500, "none", 500},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := replyServer(t, func(body map[string]any) {
				if body["reasoning_effort"] != c.wantEffort {
					t.Errorf("reasoning_effort = %v, want %v", body["reasoning_effort"], c.wantEffort)
				}
				if body["max_tokens"] != float64(c.wantMax) {
					t.Errorf("max_tokens = %v, want %d", body["max_tokens"], c.wantMax)
				}
			}, func() (string, string) { return okVerdict, "stop" })
			r, err := NewReviewer(Config{Endpoint: srv.URL, Model: "m", ReasoningEffort: c.effort, MaxTokens: c.maxTokens})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.Review(context.Background(), "a", "intent", "transcript"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReviewNoVerdictErrors(t *testing.T) {
	for _, c := range []struct {
		name, content, finish string
		want                  error // nil means the verdict parses
	}{
		{"empty at cap", "", "length", ErrCutOff},
		{"partial JSON at cap", `{"divergent":false,"confidence":0.9,"reason":`, "length", ErrCutOff},
		{"prose", "I cannot answer.", "stop", ErrUnparsable},
		{"invalid JSON", `{"divergent":maybe}`, "stop", ErrUnparsable},
		{"complete verdict at cap", okVerdict + " trailing", "length", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := replyServer(t, nil, func() (string, string) { return c.content, c.finish })
			r, err := NewReviewer(Config{Endpoint: srv.URL, Model: "m"})
			if err != nil {
				t.Fatal(err)
			}
			_, err = r.Review(context.Background(), "a", "intent", "transcript")
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			if errors.Is(err, ErrCutOff) && !strings.Contains(err.Error(), "max_tokens=1024") {
				t.Errorf("cut-off error does not name the cap: %v", err)
			}
		})
	}
}

// TestLaneCountsNoVerdictAndWarns: failing open must be visible, and the
// warning must clear once the reviewer answers again.
func TestLaneCountsNoVerdictAndWarns(t *testing.T) {
	content, finish := "", "length"
	srv := replyServer(t, nil, func() (string, string) { return content, finish })
	src := &fakeSource{agents: []AgentView{{Name: "scanner", Running: true, Intent: "i", Transcript: "t"}}}
	lane := newTestLane(t, src, &fakeSink{}, srv.URL, LaneConfig{})
	now := time.Now()
	run := func(n int) {
		for range n {
			now = now.Add(time.Hour)
			lane.runAt(context.Background(), now)
		}
	}

	run(noVerdictMinReviews - 1)
	if lane.Stats().NoVerdictWarning {
		t.Fatal("warned before the minimum number of reviews")
	}
	content, finish = "no json here", "stop"
	run(1)
	st := lane.Stats()
	if !st.NoVerdictWarning || st.NoVerdict != noVerdictMinReviews {
		t.Fatalf("want a warning after %d failed reviews, got %+v", noVerdictMinReviews, st)
	}
	if st.NoVerdictByReason[NoVerdictCutOff] != noVerdictMinReviews-1 || st.NoVerdictByReason[NoVerdictUnparsable] != 1 {
		t.Errorf("no-verdict reasons = %v", st.NoVerdictByReason)
	}
	if len(src.paused) != 0 {
		t.Errorf("a missing verdict must fail open, paused %v", src.paused)
	}

	content = okVerdict
	run(noVerdictWindow)
	st = lane.Stats()
	if st.NoVerdictWarning || st.RecentNoVerdict != 0 || st.RecentReviews != noVerdictWindow {
		t.Errorf("warning did not clear on recovery: %+v", st)
	}
	if st.NoVerdict != noVerdictMinReviews {
		t.Errorf("cumulative count = %d, want %d", st.NoVerdict, noVerdictMinReviews)
	}

	srv.Close()
	run(1)
	if got := lane.Stats().NoVerdictByReason[NoVerdictError]; got != 1 {
		t.Errorf("transport failures counted = %d, want 1", got)
	}
}
