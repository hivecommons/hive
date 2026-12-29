package github

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHeadCommitPusher(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"committer", `{"sha":"abc","committer":{"login":"carol"},"author":{"login":"dave"}}`, "carol"},
		{"committed by GitHub", `{"sha":"abc","committer":{"login":"web-flow"},"author":{"login":"dave"}}`, "dave"},
		{"linked to no account", `{"sha":"abc"}`, ""},
	} {
		forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, tc.body)
		}))
		c := NewClientForTest(forge.URL, "o", []string{"r"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		got, err := c.HeadCommitPusher(context.Background(), "o/r", "abc")
		forge.Close()
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("%s: pusher = %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
}
