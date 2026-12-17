package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// ownerUnclaimConfig names andy as the hive owner (the first authorized user)
// and mallory as a plain authorized user.
func ownerUnclaimConfig() *config.Config {
	return &config.Config{Dashboard: config.DashboardConfig{AuthorizedUsers: []string{"andy", "mallory"}}}
}

// unclaimComment renders one issue comment for the mock forge, posted an hour
// from now so it always follows the ledger claim it answers.
func unclaimComment(login, association, body string) string {
	return fmt.Sprintf(`{"user":{"login":%q},"author_association":%q,"body":%q,"created_at":%q}`,
		login, association, body, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
}

// hivecommons/hive#24823: #24407's relay claim outlived its work by 17 hours
// because a maintainer's `/unclaim` only counts from the holder. A hive
// owner's `/unclaim` now releases the claim whoever holds it, as an owner
// override with the owner as the actor; a `/unclaim` from anyone who is
// neither the holder nor an owner is still ignored.
func TestOwnerUnclaimCommentReleasesContributorClaim(t *testing.T) {
	var comments atomic.Value
	comments.Store(`[]`)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/issues/9":
			fmt.Fprint(w, `{"number":9,"state":"open","assignees":[],"labels":[]}`)
		case "/repos/o/r/issues/9/timeline":
			fmt.Fprint(w, `[]`)
		case "/repos/o/r/issues/9/comments":
			fmt.Fprint(w, comments.Load())
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := github.NewClientForTest(api.URL, "o", []string{"r"}, logger)
	var released atomic.Value
	ledger, err := claims.New(filepath.Join(t.TempDir(), "claims.json"), claims.DefaultPolicy(), claims.Hooks{
		OnReleased: func(c claims.Claim, reason string) { released.Store(c.Holder + "|" + reason) },
	})
	if err != nil {
		t.Fatal(err)
	}
	installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, ownerUnclaimConfig(), nil, nil)

	req := claims.Request{Repo: "o/r", Issue: 9, Holder: "kellyaa", HolderID: "c-ee340f0fe05a", Kind: claims.KindContributor}
	if res, err := ledger.Claim(req); err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("relay claim = %+v, %v; want claimed", res, err)
	}

	// Someone who is neither the holder nor an owner replies /unclaim:
	// ignored, the claim stands through the release tick and a renewal.
	comments.Store(`[` + unclaimComment("mallory", "MEMBER", "/unclaim") + `]`)
	ledger.ReleaseBlocked()
	if res, err := ledger.Claim(req); err != nil || res.Outcome != claims.OutcomeRenewed {
		t.Fatalf("renewal after a non-owner /unclaim = %+v, %v; want renewed", res, err)
	}
	if c, held := ledger.Lookup("o/r", 9); !held || c.Holder != "kellyaa" {
		t.Fatalf("claim after a non-owner /unclaim = %+v (held=%v), want kellyaa's", c, held)
	}
	if v := released.Load(); v != nil {
		t.Fatalf("a non-owner /unclaim released the claim: %v", v)
	}

	// The hive owner replies /unclaim: the release tick drops the claim as an
	// owner override naming the owner. A fresh client skips the one-minute
	// answer cache, as the next pass would after it.
	comments.Store(`[` + unclaimComment("mallory", "MEMBER", "/unclaim") + `,` + unclaimComment("andy", "OWNER", "/unclaim") + `]`)
	client = github.NewClientForTest(api.URL, "o", []string{"r"}, logger)
	ledger.ReleaseBlocked()
	if c, held := ledger.Lookup("o/r", 9); held {
		t.Fatalf("contributor claim survived the owner's /unclaim: %+v", c)
	}
	if got, want := released.Load(), "kellyaa|"+claims.OwnerUnclaimReason("andy"); got != want {
		t.Fatalf("release = %v, want %q", got, want)
	}
}

// The holder's own renewal after an owner's /unclaim is refused with the
// owner-override reason, and the claim is gone.
func TestOwnerUnclaimCommentRefusesHolderRenewal(t *testing.T) {
	var comments atomic.Value
	comments.Store(`[]`)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/issues/9":
			fmt.Fprint(w, `{"number":9,"state":"open","assignees":[],"labels":[]}`)
		case "/repos/o/r/issues/9/timeline":
			fmt.Fprint(w, `[]`)
		case "/repos/o/r/issues/9/comments":
			fmt.Fprint(w, comments.Load())
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := github.NewClientForTest(api.URL, "o", []string{"r"}, logger)
	ledger := testClaimsLedger(t)
	installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, ownerUnclaimConfig(), nil, nil)
	req := claims.Request{Repo: "o/r", Issue: 9, Holder: "kellyaa", HolderID: "c-1", Kind: claims.KindContributor}
	if res, err := ledger.Claim(req); err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("relay claim = %+v, %v; want claimed", res, err)
	}

	comments.Store(`[` + unclaimComment("andy", "OWNER", "/unclaim") + `]`)
	client = github.NewClientForTest(api.URL, "o", []string{"r"}, logger)
	res, err := ledger.Claim(req)
	if err != nil || res.Outcome != claims.OutcomeRefused || res.Reason != claims.OwnerUnclaimReason("andy") {
		t.Fatalf("holder renewal after the owner's /unclaim = %+v, %v; want refused with the owner override", res, err)
	}
	if _, held := ledger.Lookup("o/r", 9); held {
		t.Fatal("claim survived the owner's /unclaim")
	}
}

// A person's ledger claim is released by an owner's /unclaim on the next
// agent claim, as the holder's own /unclaim already was (#22182).
func TestOwnerUnclaimCommentReleasesAnotherPersonsClaim(t *testing.T) {
	var comments atomic.Value
	comments.Store(`[]`)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/issues/5":
			fmt.Fprint(w, `{"number":5,"state":"open","labels":[{"name":"bug"}]}`)
		case "/repos/o/r/issues/5/comments":
			fmt.Fprint(w, comments.Load())
		case "/repos/o/r/pulls", "/repos/o/r/issues/5/labels", "/repos/o/r/labels":
			fmt.Fprint(w, `[]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := github.NewClientForTest(api.URL, "o", []string{"r"}, logger)
	ledger := testClaimsLedger(t)
	installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, ownerUnclaimConfig(), nil, nil)
	if res, err := ledger.Claim(claims.Request{Repo: "o/r", Issue: 5, Holder: "alice", Kind: claims.KindHuman}); err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("alice's claim = %+v, %v", res, err)
	}
	agent := claims.Request{Repo: "o/r", Issue: 5, Holder: "fixer", HolderID: "fixer", Kind: claims.KindAgent}
	if res, err := ledger.Claim(agent); err != nil || res.Outcome != claims.OutcomeRefused {
		t.Fatalf("agent claim over alice's = %+v, %v; want refused", res, err)
	}

	comments.Store(`[` + unclaimComment("andy", "OWNER", "/unclaim") + `]`)
	client = github.NewClientForTest(api.URL, "o", []string{"r"}, logger)
	res, err := ledger.Claim(agent)
	if err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("agent claim after the owner's /unclaim = %+v, %v; want claimed", res, err)
	}
	if c, ok := ledger.Lookup("o/r", 5); !ok || c.Holder != "fixer" {
		t.Fatalf("ledger after the owner's /unclaim = %+v (held=%v), want fixer's claim", c, ok)
	}
}
