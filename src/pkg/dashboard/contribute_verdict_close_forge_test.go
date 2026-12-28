package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/writeback"
)

// The live forge behind a verified-report close (hivecommons/hive#27312): the
// other tests replace it with a fixture, so its writes are pinned here.
func TestGHVerifiedCloseForgeCloseVerified(t *testing.T) {
	const comment = "Hive: closing this as completed."
	for _, tc := range []struct {
		name          string
		closeStatus   int
		commentStatus int
		gateOff       bool
		writes        []string
		wantErr       bool
		commentFailed bool
		suppressed    bool
	}{
		{name: "closes as completed, then comments", closeStatus: http.StatusOK, commentStatus: http.StatusCreated,
			writes: []string{"close completed", "comment " + comment}},
		{name: "a close that fails posts no comment", closeStatus: http.StatusUnprocessableEntity, commentStatus: http.StatusCreated,
			writes: []string{"close completed"}, wantErr: true},
		{name: "a comment that fails is told apart from a failed close", closeStatus: http.StatusOK, commentStatus: http.StatusUnprocessableEntity,
			writes: []string{"close completed", "comment " + comment}, wantErr: true, commentFailed: true},
		{name: "write-back off for the repository writes nothing", gateOff: true, wantErr: true, suppressed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var writes []string
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				const issuePath = "/repos/myorg/repo1/issues/7"
				var body struct {
					Body        string `json:"body"`
					State       string `json:"state"`
					StateReason string `json:"state_reason"`
				}
				raw, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(raw, &body)
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodGet && r.URL.Path == issuePath:
					_, _ = io.WriteString(w, `{"number":7,"state":"open","user":{"login":"someone"}}`)
				case r.Method == http.MethodPatch && r.URL.Path == issuePath && body.State == "closed":
					mu.Lock()
					writes = append(writes, "close "+body.StateReason)
					mu.Unlock()
					w.WriteHeader(tc.closeStatus)
					_, _ = io.WriteString(w, `{"number":7}`)
				case r.Method == http.MethodPost && r.URL.Path == issuePath+"/comments":
					mu.Lock()
					writes = append(writes, "comment "+body.Body)
					mu.Unlock()
					w.WriteHeader(tc.commentStatus)
					_, _ = io.WriteString(w, `{"id":1}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer ts.Close()
			client := ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, covBLogger())
			if tc.gateOff {
				client.SetWritebackGate(writeback.New(writeback.Config{
					PerRepo: map[string]writeback.RepoOverride{"myorg/repo1": {Mode: writeback.RepoModeOff}},
				}, writeback.Deps{}, ""))
			}

			err := ghVerifiedCloseForge{client}.CloseVerified(context.Background(), "myorg/repo1", 7, comment)

			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want error %v", err, tc.wantErr)
			}
			if got := errors.Is(err, errVerifiedCloseCommentFailed); got != tc.commentFailed {
				t.Fatalf("comment-failed = %v, want %v (err %v)", got, tc.commentFailed, err)
			}
			if got := errors.Is(err, writeback.ErrSuppressed); got != tc.suppressed {
				t.Fatalf("suppressed = %v, want %v (err %v)", got, tc.suppressed, err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(writes, tc.writes) {
				t.Fatalf("writes = %q, want %q", writes, tc.writes)
			}
		})
	}
}
