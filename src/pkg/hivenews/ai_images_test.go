package hivenews

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAttachGeneratedOffSendsNothing(t *testing.T) {
	st := NewStore(t.TempDir())
	e := Edition{Date: "2026-12-30", Stories: []Story{{
		ID: "pub", Headline: "Public headline", Summary: "Public summary",
		Repos: []string{"o/pub"}, Items: []Item{{Repo: "o/pub", Number: 1, Title: "T"}},
	}}}
	called := 0
	gen := func(context.Context, string, string) ([]byte, float64, error) {
		called++
		return pngBytes, 0.04, nil
	}
	n := AttachGenerated(context.Background(), &e, gen, st, ImageModelSettings{
		Enabled: false, Model: "gpt-image-1", SpendLimitUSD: 0.50, CostPerImage: 0.04,
	}, roomy, []Repo{{Name: "o/pub", Private: false}})
	if n != 0 || called != 0 || e.Stories[0].Photo != nil {
		t.Fatalf("off setting called generator %d times, kept %d", called, n)
	}
}

func TestAttachGeneratedNeverSendsPrivateOrUnknownRepos(t *testing.T) {
	st := NewStore(t.TempDir())
	e := Edition{Date: "2026-12-30", Stories: []Story{
		{
			ID: "priv-flag", Private: true, Headline: "Secret customer fix", Summary: "Customer meeting notes",
			Repos: []string{"o/priv"}, Items: []Item{{Repo: "o/priv", Number: 1, Title: "Secret"}},
		},
		{
			ID: "priv-repo-unflagged", Private: false, Headline: "Unflagged private", Summary: "Private repo",
			Repos: []string{"o/priv"}, Items: []Item{{Repo: "o/priv", Number: 2, Title: "Secret2"}},
		},
		{
			ID: "unknown-repo", Private: false, Headline: "Unknown repo", Summary: "Not listed public",
			Repos: []string{"o/unknown"}, Items: []Item{{Repo: "o/unknown", Number: 3, Title: "Unknown"}},
		},
		{
			ID: "pub", Private: false, Headline: "Public feature", Summary: "Public work",
			Repos: []string{"o/pub"}, Items: []Item{{Repo: "o/pub", Number: 4, Title: "Public"}},
		},
	}}
	var prompts []string
	gen := func(_ context.Context, _ string, prompt string) ([]byte, float64, error) {
		prompts = append(prompts, prompt)
		return pngBytes, 0.04, nil
	}
	repos := []Repo{{Name: "o/priv", Private: true}, {Name: "o/pub", Private: false}}
	n := AttachGenerated(context.Background(), &e, gen, st, ImageModelSettings{
		Enabled: true, Model: "gpt-image-1", SpendLimitUSD: 1.00, CostPerImage: 0.04,
	}, roomy, repos)
	if n != 1 || len(prompts) != 1 {
		t.Fatalf("kept %d, prompts %d, want 1", n, len(prompts))
	}
	if !strings.Contains(prompts[0], "Public feature") || strings.Contains(prompts[0], "Secret") || strings.Contains(prompts[0], "Unknown") {
		t.Fatalf("unexpected prompt sent: %q", prompts[0])
	}
	for _, id := range []string{"priv-flag", "priv-repo-unflagged", "unknown-repo"} {
		for _, s := range e.Stories {
			if s.ID == id && s.Photo != nil {
				t.Errorf("story %s got a generated photo", id)
			}
		}
	}
	p := e.Stories[3].Photo
	if p == nil || !p.Generated || p.Model != "gpt-image-1" || !strings.Contains(p.Alt, "machine") || !strings.Contains(p.Alt, "gpt-image-1") {
		t.Fatalf("public story photo = %+v", p)
	}
}

func TestAttachGeneratedRealPictureFirstAndSpendLimitAndFallback(t *testing.T) {
	st := NewStore(t.TempDir())
	realPhoto := &Photo{File: strings.Repeat("a", 32) + ".png", Alt: "real screenshot", Repo: "o/pub", Number: 1}
	e := Edition{Date: "2026-12-30", Stories: []Story{
		{ID: "has-real", Headline: "Real", Summary: "S", Repos: []string{"o/pub"}, Photo: realPhoto},
		{ID: "fails", Headline: "Fails", Summary: "S", Repos: []string{"o/pub"}},
		{ID: "ok-1", Headline: "First", Summary: "S", Repos: []string{"o/pub"}},
		{ID: "over-budget", Headline: "Second", Summary: "S", Repos: []string{"o/pub"}},
	}}
	calls := 0
	gen := func(_ context.Context, _ string, prompt string) ([]byte, float64, error) {
		calls++
		if strings.Contains(prompt, "Fails") {
			return nil, 0, errors.New("gateway down")
		}
		return pngBytes, 0.05, nil
	}
	n := AttachGenerated(context.Background(), &e, gen, st, ImageModelSettings{
		Enabled: true, Model: "gpt-image-1", SpendLimitUSD: 0.06, CostPerImage: 0.04,
	}, roomy, []Repo{{Name: "o/pub", Private: false}})
	if n != 1 || calls != 2 {
		t.Fatalf("kept %d with %d calls, want 1 and 2", n, calls)
	}
	if e.Stories[0].Photo != realPhoto {
		t.Error("real picture was overwritten")
	}
	if e.Stories[1].Photo != nil {
		t.Error("failed call left a photo")
	}
	if e.Stories[2].Photo == nil || !e.Stories[2].Photo.Generated {
		t.Fatalf("ok-1 photo = %+v", e.Stories[2].Photo)
	}
	if e.Stories[3].Photo != nil {
		t.Error("over-budget story got a photo")
	}
}

func TestAttachGeneratedRefusesSVG(t *testing.T) {
	st := NewStore(t.TempDir())
	e := Edition{Date: "2026-12-30", Stories: []Story{{
		ID: "pub", Headline: "Public", Summary: "S", Repos: []string{"o/pub"},
	}}}
	gen := func(context.Context, string, string) ([]byte, float64, error) {
		return svgBytes, 0.04, nil
	}
	if n := AttachGenerated(context.Background(), &e, gen, st, ImageModelSettings{
		Enabled: true, Model: "gpt-image-1", SpendLimitUSD: 0.50,
	}, roomy, []Repo{{Name: "o/pub", Private: false}}); n != 0 || e.Stories[0].Photo != nil {
		t.Fatalf("svg was accepted: n=%d photo=%+v", n, e.Stories[0].Photo)
	}
}

func TestGenerateOpenAIImage(t *testing.T) {
	var gotAuth, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data":  []map[string]string{{"b64_json": base64.StdEncoding.EncodeToString(pngBytes)}},
			"usage": map[string]float64{"cost": 0.03},
		})
	}))
	defer srv.Close()

	data, cost, err := GenerateOpenAIImage(context.Background(), srv.Client(), srv.URL, "sk-test", "gpt-image-1", "a prompt", 0.04)
	if err != nil {
		t.Fatalf("GenerateOpenAIImage: %v", err)
	}
	if gotPath != "/v1/images/generations" || gotAuth != "Bearer sk-test" {
		t.Fatalf("path=%q auth=%q", gotPath, gotAuth)
	}
	if !bytes.Equal(data, pngBytes) || cost != 0.03 {
		t.Fatalf("len=%d cost=%v", len(data), cost)
	}
}

func TestPublisherPublishesOnFailureAndKeepsPublishedPicturesWhenTurnedOff(t *testing.T) {
	st := NewStore(t.TempDir())
	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	enabled := true
	fail := false
	p := &Publisher{
		Store: st,
		Settings: func() Settings {
			return Settings{Enabled: true, PublishAt: 6 * time.Hour, Window: 24 * time.Hour, Location: time.UTC}
		},
		Collect: func(_ context.Context, start, end time.Time, _ bool) (Collected, bool) {
			return Collected{
				Repos: []Repo{{Name: "o/pub", Private: false}},
				Items: []Item{{Repo: "o/pub", Number: 1, Title: "✨ Nice feature", State: StateMerged, At: end.Add(-time.Hour)}},
			}, true
		},
		Now:    func() time.Time { return now },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Limits: func() ImageLimits { return roomy },
		ImageModelSettings: func() ImageModelSettings {
			return ImageModelSettings{Enabled: enabled, Model: "gpt-image-1", SpendLimitUSD: 0.50}
		},
		GenerateImage: func(context.Context, string, string) ([]byte, float64, error) {
			if fail {
				return nil, 0, errors.New("boom")
			}
			return pngBytes, 0.04, nil
		},
	}

	got := p.PublishDue(context.Background())
	if len(got) == 0 {
		t.Fatal("nothing published")
	}
	ed, err := st.Get("2026-12-30")
	if err != nil || len(ed.Stories) == 0 || ed.Stories[0].Photo == nil || !ed.Stories[0].Photo.Generated {
		t.Fatalf("published edition = %+v, err=%v", ed, err)
	}

	// Turning the setting off stops new pictures, while published editions keep theirs.
	enabled = false
	now = now.Add(24 * time.Hour)
	p.PublishDue(context.Background())
	edNext, err := st.Get("2026-12-31")
	if err != nil || len(edNext.Stories) == 0 || edNext.Stories[0].Photo != nil {
		t.Fatalf("next edition after off = %+v, err=%v", edNext, err)
	}
	edOld, err := st.Get("2026-12-30")
	if err != nil || edOld.Stories[0].Photo == nil {
		t.Fatalf("published edition lost its photo: %+v, err=%v", edOld, err)
	}

	// Failure still publishes the edition on time with drawn picture fallback.
	enabled = true
	fail = true
	now = now.Add(24 * time.Hour)
	p.PublishDue(context.Background())
	edFail, err := st.Get("2027-01-01")
	if err != nil || len(edFail.Stories) == 0 || edFail.Stories[0].Photo != nil {
		t.Fatalf("failed-gen edition = %+v, err=%v", edFail, err)
	}
}
