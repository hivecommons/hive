package knowledge

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/hivecommons/hive/pkg/beads"
)

// closedBugBead returns a store holding one closed bead with no notes, and the
// store's directory so a test can open a second writer on it.
func closedBugBead(t *testing.T, externalRef string) (*beads.Store, string, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := beads.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.Create("auth handler bug", beads.TypeBug, beads.PriorityHigh, "scanner", externalRef)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(b.ID); err != nil {
		t.Fatal(err)
	}
	return store, dir, b.ID
}

func archiveElsewhere(t *testing.T, dir, id string) {
	other, err := beads.NewStore(dir)
	if err != nil {
		t.Error(err)
		return
	}
	if err := other.Archive(id); err != nil {
		t.Error(err)
	}
}

func assertVanishedBeadNotWarned(t *testing.T, logs string) {
	t.Helper()
	if strings.Contains(logs, "level=WARN") {
		t.Errorf("a bead removed mid-cycle must not warn:\n%s", logs)
	}
	if !strings.Contains(logs, "bead removed before it could be marked") {
		t.Errorf("expected the vanished bead to be noted at debug:\n%s", logs)
	}
}

func debugLogger(out *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func TestRunSynthesis_27956_BeadArchivedDuringEnrichmentIsNotWarned(t *testing.T) {
	srv, _ := newMockWikiServer(t)
	store, dir, id := closedBugBead(t, "gh-7")
	client, closeGH := mockGHClient(t, func(w http.ResponseWriter, _ *http.Request) {
		archiveElsewhere(t, dir, id)
		w.WriteHeader(http.StatusNotFound)
	})
	defer closeGH()

	var logs bytes.Buffer
	synth := newTestSynthesizer(t, map[string]*beads.Store{"scanner": store}, srv.URL)
	synth.logger = debugLogger(&logs)
	synth.enricher = NewPREnricher(client, "o", []string{"r"}, synthTestLogger())

	if _, err := synth.RunSynthesis(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertVanishedBeadNotWarned(t, logs.String())
}

func TestRunSynthesis_27956_BeadArchivedBeforeSynthesizedMarkIsNotWarned(t *testing.T) {
	store, dir, id := closedBugBead(t, "")
	if err := store.Update(id, func(b *beads.Bead) { b.Notes = "Admin endpoints skip the auth check." }); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/search" {
			once.Do(func() { archiveElsewhere(t, dir, id) })
			_, _ = w.Write([]byte(`{"results":[],"total":0}`))
		}
	}))
	defer srv.Close()

	var logs bytes.Buffer
	synth := newTestSynthesizer(t, map[string]*beads.Store{"scanner": store}, srv.URL)
	synth.logger = debugLogger(&logs)

	if _, err := synth.RunSynthesis(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertVanishedBeadNotWarned(t, logs.String())
}

func TestMarkSynthesisSkipped_27956_WriteFailureStillWarns(t *testing.T) {
	store, dir, id := closedBugBead(t, "")
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	b, err := store.Get(id)
	if err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	s := &BeadSynthesizer{beadStores: map[string]*beads.Store{"scanner": store}, logger: debugLogger(&logs)}
	s.markSynthesisSkipped(beadCandidate{agent: "scanner", bead: b})

	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "failed to mark bead synthesis skipped") {
		t.Fatalf("a failed write must still warn:\n%s", logs.String())
	}
}
