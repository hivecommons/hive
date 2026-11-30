package github

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// hivecommons/hive#20604: every successful update-branch, whichever path
// made it, is reported with the head it was made against; a refused one is
// not.
func TestBranchUpdatedHookReportsSuccessfulUpdates(t *testing.T) {
	status := http.StatusAccepted
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"message":"Updating pull request branch"}`))
	}))
	defer api.Close()
	c := NewClient("token", "acme", []string{"widget"}, nil, api.URL)
	var got []string
	c.SetBranchUpdatedHook(func(repo string, number int, fromHead string, at time.Time) {
		if at.IsZero() {
			t.Error("zero time")
		}
		got = append(got, fmt.Sprintf("%s#%d@%s", repo, number, fromHead))
	})
	if err := c.UpdateBranchExpectedHead(context.Background(), "widget", 7, "aaa", "base"); err != nil {
		t.Fatal(err)
	}
	if err := c.UpdateBranch(context.Background(), "acme/widget", 8); err != nil {
		t.Fatal(err)
	}
	status = http.StatusUnprocessableEntity
	if err := c.UpdateBranchExpectedHead(context.Background(), "widget", 9, "bbb", "base2"); err == nil {
		t.Fatal("refused update reported success")
	}
	want := []string{"acme/widget#7@aaa", "acme/widget#8@"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("hook calls = %v, want %v", got, want)
	}
	c.SetBranchUpdatedHook(nil)
	status = http.StatusAccepted
	if err := c.UpdateBranch(context.Background(), "acme/widget", 10); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("removed hook still called: %v", got)
	}
	var nilClient *Client
	nilClient.SetBranchUpdatedHook(func(string, int, string, time.Time) {})
	nilClient.emitBranchUpdated("acme/widget", 1, "x")
}
