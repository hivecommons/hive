package adminmcp

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func clankerBacklogAnswer(fingerprint string, numbers ...int) map[string]any {
	prs := make([]map[string]any, 0, len(numbers))
	for _, n := range numbers {
		prs = append(prs, map[string]any{"number": n, "title": "Fix the parser", "authorLogin": "drive-by", "authorId": 900 + n})
	}
	return map[string]any{"prs": prs, "fingerprint": fingerprint}
}

func TestClankerBacklogOpListsThePRsAndConfirmsExactlyThose(t *testing.T) {
	p := newClankerProvider()
	p.backlogs = []map[string]any{clankerBacklogAnswer("fp-7-9", 7, 9)}
	h := clankerHandler(p)
	preview, id := capPreview(t, h, WriteOpRepositoryClankerBacklog, map[string]any{"repo": "widget"})
	if preview.Request.Method != http.MethodPost || preview.Request.Path != "/api/clanker-requested/backlog/confirm" {
		t.Fatalf("request = %s %s", preview.Request.Method, preview.Request.Path)
	}
	if got, want := bodyJSON(t, preview.Request.Body), `{"fingerprint":"fp-7-9","repo":"acme/widget"}`; got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
	effects := strings.Join(preview.Effects, "\n")
	for _, want := range []string{"Closes acme/widget#7 by drive-by (account 907): Fix the parser", "Closes acme/widget#9 by drive-by (account 909)", "at most 10 per poll", "clanker_requested_backlog_run"} {
		if !strings.Contains(effects, want) {
			t.Errorf("effects lack %q:\n%s", want, effects)
		}
	}
	if preview.ConfirmationMessage != "Confirm closing 2 parked PRs: acme/widget#7, acme/widget#9." {
		t.Fatalf("confirmation message = %q", preview.ConfirmationMessage)
	}
	if isWidening(preview) {
		t.Fatalf("closing the backlog is disclosed as %q", preview.WideningDisclosure)
	}
	if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if len(p.requests) != 1 || p.requests[0].Path != clankerBacklogConfirmPath || bodyJSON(t, p.requests[0].Body) != `{"fingerprint":"fp-7-9","repo":"acme/widget"}` {
		t.Fatalf("executed %+v", p.requests)
	}
	if p.backlogN != 2 {
		t.Fatalf("the list was read %d times, want once at preview and once at confirm", p.backlogN)
	}
}

// A PR that joins or leaves the list between the preview and the confirm
// refuses the confirm, and nothing is queued.
func TestClankerBacklogOpRefusesAChangedList(t *testing.T) {
	p := newClankerProvider()
	p.backlogs = []map[string]any{clankerBacklogAnswer("fp-7-9", 7, 9), clankerBacklogAnswer("fp-7-9-12", 7, 9, 12)}
	h := clankerHandler(p)
	_, id := capPreview(t, h, WriteOpRepositoryClankerBacklog, map[string]any{"repo": "acme/widget"})
	if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); !errors.Is(err, ErrConfirmationStale) {
		t.Fatalf("confirm on a changed list = %v, want ErrConfirmationStale", err)
	}
	if len(p.requests) != 0 {
		t.Fatalf("a changed list was queued: %+v", p.requests)
	}
}

func TestClankerBacklogOpRefusals(t *testing.T) {
	// Offered only where the effective action is park or close.
	for _, action := range []string{"report", "off"} {
		p := newClankerProvider()
		p.backlogs = []map[string]any{clankerBacklogAnswer("fp-7", 7)}
		p.governor["repoClankerRequested"].(map[string]any)["acme/docs"].(map[string]any)["effective"] = map[string]any{"action": action}
		_, err := clankerHandler(p).PreviewWrite(context.Background(), map[string]any{"operation": WriteOpRepositoryClankerBacklog, "args": map[string]any{"repo": "acme/docs"}})
		if err == nil || !strings.Contains(err.Error(), "offered only on a repository whose effective clanker-requested action is park or close; acme/docs's is "+action) {
			t.Fatalf("%s: err = %v", action, err)
		}
		if p.backlogN != 0 {
			t.Fatalf("%s: the backlog was listed", action)
		}
	}
	// An empty backlog changes nothing.
	p := newClankerProvider()
	p.backlogs = []map[string]any{clankerBacklogAnswer("fp-empty")}
	if _, err := clankerHandler(p).PreviewWrite(context.Background(), map[string]any{"operation": WriteOpRepositoryClankerBacklog, "args": map[string]any{"repo": "acme/docs"}}); err == nil || !strings.Contains(err.Error(), "changes nothing") {
		t.Fatalf("empty backlog: err = %v", err)
	}
	for name, args := range map[string]map[string]any{
		"no repo":       {},
		"unknown field": {"repo": "acme/docs", "numbers": []any{7}},
		"not watched":   {"repo": "other/repo"},
	} {
		if _, err := clankerHandler(newClankerProvider()).PreviewWrite(context.Background(), map[string]any{"operation": WriteOpRepositoryClankerBacklog, "args": args}); err == nil {
			t.Errorf("%s: args %v accepted", name, args)
		}
	}
}
