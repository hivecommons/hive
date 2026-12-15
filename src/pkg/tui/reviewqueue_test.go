package tui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hivecommons/hive/pkg/tui/client"
)

var reviewQueueKey = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("Q")}

func serveReviewQueue(t *testing.T, status int, body string) *int {
	t.Helper()
	hits := new(int)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/review/queue" {
			http.NotFound(w, r)
			return
		}
		*hits++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	t.Setenv(client.BaseURLEnv, srv.URL)
	t.Setenv(client.TokenEnv, "tok")
	return hits
}

func openReviewQueueOverlay(t *testing.T) model {
	t.Helper()
	m := newModel()
	m.width, m.height = 120, 40
	next, cmd := m.Update(reviewQueueKey)
	m = next.(model)
	if m.reviewQueue == nil || cmd == nil {
		t.Fatal("Q did not open the review queue overlay and fetch the queue")
	}
	next, _ = m.Update(cmd())
	m = next.(model)
	if m.reviewQueue.Loading() {
		t.Fatal("the queue did not reach the overlay")
	}
	return m
}

func TestReviewQueueOverlayListsItemsAndRefreshes(t *testing.T) {
	hits := serveReviewQueue(t, 200, `{"total":2,"items":[
		{"position":1,"repo":"o/a","number":1,"title":"first","held":true,"reasons":["why one"]},
		{"position":2,"repo":"o/b","number":2,"title":"second","reviewed":true}]}`)
	m := openReviewQueueOverlay(t)
	view := m.View()
	for _, want := range []string{"o/a#1", "Resolve the hold", "why: why one", "o/b#2"} {
		if !strings.Contains(view, want) {
			t.Errorf("view lacks %q:\n%s", want, view)
		}
	}

	next, _ := m.Update(runeKey("j"))
	m = next.(model)
	if it, _ := m.reviewQueue.Selected(); it.Ref() != "o/b#2" {
		t.Errorf("j selected %q, want o/b#2", it.Ref())
	}
	next, cmd := m.Update(runeKey("r"))
	m = next.(model)
	if cmd == nil || !m.reviewQueue.Loading() {
		t.Fatal("r did not start a refresh")
	}
	next, _ = m.Update(cmd())
	m = next.(model)
	if *hits != 2 {
		t.Errorf("queue read %d times, want 2", *hits)
	}
	// Every key is consumed: q must not quit while the overlay is open.
	if _, cmd := m.Update(runeKey("q")); cmd != nil {
		t.Error("q reached the frame under the overlay")
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if next.(model).reviewQueue != nil {
		t.Error("esc did not close the overlay")
	}
}

func TestReviewQueueOverlayDistinguishesEmptyFromUnavailable(t *testing.T) {
	serveReviewQueue(t, 200, `{"total":0,"items":[]}`)
	if v := openReviewQueueOverlay(t).View(); !strings.Contains(v, "queue is empty") {
		t.Errorf("empty queue not reported as empty:\n%s", v)
	}
	for _, status := range []int{http.StatusForbidden, http.StatusInternalServerError} {
		serveReviewQueue(t, status, `{"error":"nope"}`)
		v := openReviewQueueOverlay(t).View()
		if !strings.Contains(v, "Review queue unavailable") || strings.Contains(v, "queue is empty") {
			t.Errorf("status %d not reported as unavailable:\n%s", status, v)
		}
	}
}
