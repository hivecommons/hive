package proxy

import (
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/agent"
)

// The post-refusal PR write quarantine (#27102): once the review-thread gate
// refuses an agent's reply or PR review comment on a PR, that agent may not
// write to the same PR through the routes the mode table allows — the probe
// routes the refusal text forbids. Replayed from the incident: a refused
// thread reply, then a "test" comment on the same person's PR forty seconds
// later, which nothing could remove.

func TestReviewQuarantine_BlocksWritesToTheRefusedPR(t *testing.T) {
	replyPath := "/repos/cncf/techdocs/pulls/comments/" + rtReplyID + "/replies"
	t.Run("refused reply, then a comment or review on the same PR", func(t *testing.T) {
		f := newRTFixture(time.Now())
		p := newRTProxy(t, f, nil)
		// scanner replies in a thread on quality's PR: refused.
		reason, refused := p.reviewThreadRefusal(rtReq("POST", replyPath, `{"body":"x"}`), rtPeer)
		if !refused || !strings.Contains(reason, "not by scanner") {
			t.Fatalf("setup refusal: refused=%v reason=%q", refused, reason)
		}
		for _, path := range []string{
			"/repos/cncf/techdocs/issues/424/comments",
			"/repos/cncf/techdocs/pulls/424/reviews",
		} {
			reason, refused := p.reviewThreadRefusal(rtReq("POST", path, `{"body":"test"}`), rtPeer)
			if !refused || !strings.Contains(reason, "review-thread quarantine") {
				t.Fatalf("POST %s after the refusal must be quarantined, got refused=%v reason=%q", path, refused, reason)
			}
			for _, want := range []string{"every other write to that PR is refused too", "NEVER post a test or probe comment", "Do NOT retry"} {
				if !strings.Contains(reason, want) {
					t.Fatalf("reason missing %q: %q", want, reason)
				}
			}
		}
	})
	t.Run("every other write addressing the PR is quarantined too", func(t *testing.T) {
		f := newRTFixture(time.Now())
		p := newRTProxy(t, f, nil)
		if _, refused := p.reviewThreadRefusal(rtReq("POST", replyPath, `{"body":"x"}`), rtPeer); !refused {
			t.Fatal("setup refusal failed")
		}
		for _, tc := range []struct{ method, path string }{
			{"PATCH", "/repos/cncf/techdocs/issues/424"},            // edit the PR title or body
			{"POST", "/repos/cncf/techdocs/issues/424/labels"},      // label it
			{"POST", "/repos/cncf/techdocs/issues/424/reactions"},   // react to it
			{"PUT", "/repos/cncf/techdocs/pulls/424/update-branch"}, // update its branch
			{"POST", "/repos/cncf/techdocs/pulls/424/requested_reviewers"},
		} {
			reason, refused := p.reviewThreadRefusal(rtReq(tc.method, tc.path, ""), rtPeer)
			if !refused || !strings.Contains(reason, "review-thread quarantine") {
				t.Errorf("%s %s after the refusal must be quarantined, got refused=%v reason=%q", tc.method, tc.path, refused, reason)
			}
		}
	})
	t.Run("a person's PR: the incident itself", func(t *testing.T) {
		f := newRTFixture(time.Now())
		p := newRTProxy(t, f, nil)
		// rtOwner replies to a person's review comment on PR 99, which the
		// hive did not open: refused.
		if reason, refused := p.reviewThreadRefusal(rtReq("POST", "/repos/cncf/techdocs/pulls/comments/777/replies", `{"body":"x"}`), rtOwner); !refused {
			t.Fatalf("setup refusal: %q", reason)
		}
		reason, refused := p.reviewThreadRefusal(rtReq("POST", "/repos/cncf/techdocs/issues/99/comments", `{"body":"test"}`), rtOwner)
		if !refused || !strings.Contains(reason, "review-thread quarantine") {
			t.Fatalf("the probe comment on the person's PR must be refused, got refused=%v reason=%q", refused, reason)
		}
	})
	t.Run("other agents, other PRs and reads are untouched", func(t *testing.T) {
		f := newRTFixture(time.Now())
		p := newRTProxy(t, f, nil)
		if _, refused := p.reviewThreadRefusal(rtReq("POST", replyPath, `{"body":"x"}`), rtPeer); !refused {
			t.Fatal("setup refusal failed")
		}
		for _, tc := range []struct{ agent, method, path string }{
			{rtOwner, "POST", "/repos/cncf/techdocs/issues/424/comments"}, // not the refused agent
			{rtPeer, "POST", "/repos/cncf/techdocs/issues/99/comments"},   // not the refused PR
			{rtPeer, "GET", "/repos/cncf/techdocs/issues/424/comments"},   // reads keep flowing
			{rtPeer, "GET", "/repos/cncf/techdocs/pulls/424"},             // reads keep flowing
			{rtPeer, "POST", "/repos/cncf/techdocs/issues/0/comments"},    // no PR number
			{rtPeer, "PATCH", "/repos/cncf/techdocs/issues/comments/1"},   // no PR number in the path
			{"", "POST", "/repos/cncf/techdocs/issues/424/comments"},      // unidentified caller
		} {
			if reason, refused := p.reviewThreadRefusal(rtReq(tc.method, tc.path, ""), tc.agent); refused {
				t.Errorf("%s %s by %q must be left to the rest of the chain, got %q", tc.method, tc.path, tc.agent, reason)
			}
		}
	})
	t.Run("agent and repo match without regard to case", func(t *testing.T) {
		f := newRTFixture(time.Now())
		p := newRTProxy(t, f, nil)
		if _, refused := p.reviewThreadRefusal(rtReq("POST", replyPath, `{"body":"x"}`), "Scanner"); !refused {
			t.Fatal("setup refusal failed")
		}
		if reason, refused := p.reviewThreadRefusal(rtReq("POST", "/repos/CNCf/TechDocs/issues/424/comments", ""), "scanner"); !refused {
			t.Errorf("the case-folded probe must stay refused: %q", reason)
		}
	})
}

// An allowed review-thread write lifts the quarantine: the sweep routing the
// PR's review to the refused agent reopens the PR for it.
func TestReviewQuarantine_AllowedReviewThreadWriteLiftsIt(t *testing.T) {
	replyPath := "/repos/cncf/techdocs/pulls/comments/" + rtReplyID + "/replies"
	f := newRTFixture(time.Now())
	p := newRTProxy(t, f, nil)
	if _, refused := p.reviewThreadRefusal(rtReq("POST", replyPath, `{"body":"x"}`), rtPeer); !refused {
		t.Fatal("setup refusal failed")
	}
	if reason, refused := p.reviewThreadRefusal(rtReq("POST", "/repos/cncf/techdocs/issues/424/comments", ""), rtPeer); !refused {
		t.Fatalf("the quarantine must hold before the hand-off: %q", reason)
	}
	g := p.reviewThreadGuard()
	g.RoutedPR = func(repo string, number int) (string, bool) {
		return rtPeer, strings.EqualFold(repo, rtRepo) && number == rtPR
	}
	p.SetReviewThreadGuard(g)
	if reason, refused := p.reviewThreadRefusal(rtReq("POST", replyPath, `{"body":"x"}`), rtPeer); refused {
		t.Fatalf("the routed agent's reply must be allowed: %q", reason)
	}
	if reason, refused := p.reviewThreadRefusal(rtReq("POST", "/repos/cncf/techdocs/issues/424/comments", ""), rtPeer); refused {
		t.Fatalf("an allowed write must lift the quarantine at once: %q", reason)
	}
}

// The quarantine outlasts the rest of the kick and no longer: it is intended
// to expire before the next kick starts.
func TestReviewQuarantine_Expires(t *testing.T) {
	replyPath := "/repos/cncf/techdocs/pulls/comments/" + rtReplyID + "/replies"
	probe := "/repos/cncf/techdocs/issues/424/comments"
	now := time.Now()
	f := newRTFixture(now)
	p := newRTProxy(t, f, nil)
	p.reviewQuarantine.now = func() time.Time { return now }
	if _, refused := p.reviewThreadRefusal(rtReq("POST", replyPath, `{"body":"x"}`), rtPeer); !refused {
		t.Fatal("setup refusal failed")
	}
	now = now.Add(reviewRefusalQuarantineWindow - time.Second)
	if reason, refused := p.reviewThreadRefusal(rtReq("POST", probe, ""), rtPeer); !refused {
		t.Fatalf("inside the window the probe must be refused: %q", reason)
	}
	now = now.Add(2 * time.Second)
	if reason, refused := p.reviewThreadRefusal(rtReq("POST", probe, ""), rtPeer); refused {
		t.Fatalf("past the window the next kick must start clean: %q", reason)
	}
}

// Only a real refusal of a reply or PR review comment quarantines: a lookup
// the gate could not resolve (transient or not) never names a PR, and a
// refused delete is not the reply route the incident probed.
func TestReviewQuarantine_NotRecordedOutsideReplyRefusals(t *testing.T) {
	replyPath := "/repos/cncf/techdocs/pulls/comments/" + rtReplyID + "/replies"
	t.Run("a reply whose comment cannot be found", func(t *testing.T) {
		f := newRTFixture(time.Now())
		p := newRTProxy(t, f, nil)
		if reason, refused := p.reviewThreadRefusal(rtReq("POST", "/repos/cncf/techdocs/pulls/comments/5/replies", `{"body":"x"}`), rtPeer); !refused {
			t.Fatalf("setup refusal: %q", reason)
		}
		if reason, refused := p.reviewThreadRefusal(rtReq("POST", "/repos/cncf/techdocs/issues/424/comments", ""), rtPeer); refused {
			t.Fatalf("an unresolvable refusal must not quarantine: %q", reason)
		}
	})
	t.Run("a transient lookup failure the agent was told to retry", func(t *testing.T) {
		f := newRTFixture(time.Now())
		p := newRTProxy(t, f, nil)
		p.referenceLookup = func(url, token string) ([]byte, error) {
			return nil, &githubLookupStatusError{Status: http.StatusTooManyRequests, Header: make(http.Header)}
		}
		if reason, refused := p.reviewThreadRefusal(rtReq("POST", replyPath, `{"body":"x"}`), rtPeer); !refused || !strings.Contains(reason, "retry") {
			t.Fatalf("setup: want a retryable refusal, got refused=%v reason=%q", refused, reason)
		}
		p.referenceLookup = f.lookup
		if reason, refused := p.reviewThreadRefusal(rtReq("POST", "/repos/cncf/techdocs/issues/424/comments", ""), rtPeer); refused {
			t.Fatalf("a transient failure must not quarantine: %q", reason)
		}
	})
	t.Run("a refused delete", func(t *testing.T) {
		f := newRTFixture(time.Now())
		p := newRTProxy(t, f, nil)
		if reason, refused := p.reviewThreadRefusal(rtReq("DELETE", "/repos/cncf/techdocs/issues/comments/107", ""), rtOwner); !refused {
			t.Fatalf("setup refusal: %q", reason)
		}
		if reason, refused := p.reviewThreadRefusal(rtReq("POST", "/repos/cncf/techdocs/issues/99/comments", ""), rtOwner); refused {
			t.Fatalf("a refused delete must not quarantine the comment route: %q", reason)
		}
	})
}

// A refusal the gate reached only because an OwnPR or RoutedPR seam panicked
// or timed out is fail-closed and answered with policyCallbackFailedReason
// ("retry shortly"): it asserts no ownership fact — the caller may be the
// opener, or the agent the sweep routed the review to, and the seam could not
// say — so it must not quarantine them, and it must not lift a quarantine a
// real refusal recorded either. The quarantine follows the gate's verdict,
// and a seam failure leaves it with no verdict to follow.
func TestReviewQuarantine_NotRecordedOrLiftedByASeamFailure(t *testing.T) {
	replyPath := "/repos/cncf/techdocs/pulls/comments/" + rtReplyID + "/replies"
	probe := "/repos/cncf/techdocs/issues/424/comments"
	prev := policyCallbackTimeout
	policyCallbackTimeout = 50 * time.Millisecond
	release := make(chan struct{})
	t.Cleanup(func() {
		close(release)
		policyCallbackTimeout = prev
	})
	for _, kind := range []string{"panic", "timeout"} {
		fault := &seamFault{kind: kind, release: release}
		t.Run(kind, func(t *testing.T) {
			t.Run("an OwnPR failure must not quarantine the opener", func(t *testing.T) {
				p := newRTProxy(t, newRTFixture(time.Now()), nil)
				g := p.reviewThreadGuard()
				g.OwnPR = func(repo string, n int) (string, bool) {
					_ = fault.raise()
					return rtOwnPR(repo, n)
				}
				p.SetReviewThreadGuard(g)
				// rtOwner replies on the PR it opened while OwnPR faults.
				reason, refused := p.reviewThreadRefusal(rtReq("POST", replyPath, `{"body":"x"}`), rtOwner)
				if !refused || reason != policyCallbackFailedReason(reviewOwnershipGate) {
					t.Fatalf("setup: want the fail-closed seam refusal, got refused=%v reason=%q", refused, reason)
				}
				if reason, refused := p.reviewThreadRefusal(rtReq("POST", probe, ""), rtOwner); refused {
					t.Fatalf("a seam failure must not quarantine the caller it could not check: %q", reason)
				}
			})
			t.Run("a RoutedPR failure must not quarantine the routed agent", func(t *testing.T) {
				p := newRTProxy(t, newRTFixture(time.Now()), nil)
				g := p.reviewThreadGuard()
				g.RoutedPR = func(repo string, n int) (string, bool) {
					_ = fault.raise()
					return rtPeer, strings.EqualFold(repo, rtRepo) && n == rtPR
				}
				p.SetReviewThreadGuard(g)
				// rtPeer replies on rtOwner's PR while the RoutedPR seam that
				// would have named it faults.
				reason, refused := p.reviewThreadRefusal(rtReq("POST", replyPath, `{"body":"x"}`), rtPeer)
				if !refused || reason != policyCallbackFailedReason(reviewOwnershipGate) {
					t.Fatalf("setup: want the fail-closed seam refusal, got refused=%v reason=%q", refused, reason)
				}
				if reason, refused := p.reviewThreadRefusal(rtReq("POST", probe, ""), rtPeer); refused {
					t.Fatalf("a seam failure must not quarantine the routed agent it could not confirm: %q", reason)
				}
			})
			t.Run("a seam failure must not lift a recorded quarantine", func(t *testing.T) {
				p := newRTProxy(t, newRTFixture(time.Now()), nil)
				if _, refused := p.reviewThreadRefusal(rtReq("POST", replyPath, `{"body":"x"}`), rtPeer); !refused {
					t.Fatal("setup refusal failed")
				}
				g := p.reviewThreadGuard()
				g.RoutedPR = func(repo string, n int) (string, bool) {
					_ = fault.raise()
					return rtPeer, strings.EqualFold(repo, rtRepo) && n == rtPR
				}
				p.SetReviewThreadGuard(g)
				// The routed agent retries its reply; the seam that would have
				// allowed it faults, so the refusal stays fail-closed.
				if reason, refused := p.reviewThreadRefusal(rtReq("POST", replyPath, `{"body":"x"}`), rtPeer); !refused {
					t.Fatalf("setup: the faulted retry must still be refused: %q", reason)
				}
				if reason, refused := p.reviewThreadRefusal(rtReq("POST", probe, ""), rtPeer); !refused || !strings.Contains(reason, "review-thread quarantine") {
					t.Fatalf("a seam failure must not lift the recorded quarantine: refused=%v reason=%q", refused, reason)
				}
			})
		})
	}
}

// The map is bounded like the violation log (maxViolationLog): its keys are
// built from unvalidated request-path data, and nothing throttles how many
// distinct PRs one instruction-ignoring agent can be refused on, so an agent
// spamming distinct PR numbers or pathologically long repo slugs must not be
// able to grow the shared proxy's memory without limit.
func TestReviewQuarantine_MapIsBounded(t *testing.T) {
	now := time.Now()
	newQuarantine := func() *reviewRefusalQuarantine {
		return &reviewRefusalQuarantine{now: func() time.Time { return now }}
	}
	t.Run("past the cap a new refusal records nothing; held entries stay", func(t *testing.T) {
		q := newQuarantine()
		for i := 1; i <= maxReviewQuarantineEntries; i++ {
			q.record(rtPeer, fmt.Sprintf("owner/repo%d", i), i)
		}
		if len(q.until) != maxReviewQuarantineEntries {
			t.Fatalf("map holds %d entries, want the cap %d", len(q.until), maxReviewQuarantineEntries)
		}
		if !q.blocked(rtPeer, "owner/repo1", 1) {
			t.Fatal("an entry inside the cap must keep holding")
		}
		q.record(rtPeer, "owner/overflow", maxReviewQuarantineEntries+1)
		if q.blocked(rtPeer, "owner/overflow", maxReviewQuarantineEntries+1) {
			t.Fatal("past the cap a new refusal must not be recorded")
		}
		if len(q.until) != maxReviewQuarantineEntries {
			t.Fatalf("map holds %d entries after the overflow, want the cap %d", len(q.until), maxReviewQuarantineEntries)
		}
	})
	t.Run("an entry already held refreshes at the cap without growing it", func(t *testing.T) {
		q := newQuarantine()
		for i := 1; i <= maxReviewQuarantineEntries; i++ {
			q.record(rtPeer, fmt.Sprintf("owner/repo%d", i), i)
		}
		later := now.Add(reviewRefusalQuarantineWindow - time.Minute)
		q.now = func() time.Time { return later }
		q.record(rtPeer, "owner/repo1", 1)
		if len(q.until) != maxReviewQuarantineEntries {
			t.Fatalf("refreshing must not grow the map: %d entries", len(q.until))
		}
		// The refreshed entry outlives its original window; an unrefreshed
		// one expires on its own schedule.
		evenLater := now.Add(reviewRefusalQuarantineWindow + time.Minute)
		q.now = func() time.Time { return evenLater }
		if !q.blocked(rtPeer, "owner/repo1", 1) {
			t.Fatal("the refreshed entry must outlive its original window")
		}
		if q.blocked(rtPeer, "owner/repo2", 2) {
			t.Fatal("an unrefreshed entry must expire on its own schedule")
		}
	})
	t.Run("a repo slug past the length bound is not recorded", func(t *testing.T) {
		q := newQuarantine()
		slug := "owner/" + strings.Repeat("r", maxReviewQuarantineRepoLen)
		q.record(rtPeer, slug, 1)
		if q.blocked(rtPeer, slug, 1) {
			t.Fatal("a slug past the length bound must not be recorded")
		}
		if len(q.until) != 0 {
			t.Fatalf("map holds %d entries, want 0", len(q.until))
		}
		// A slug at the bound is a legal (if implausible) GitHub full name
		// and still records.
		q.record(rtPeer, "owner/"+strings.Repeat("r", maxReviewQuarantineRepoLen-len("owner/")), 1)
		if !q.blocked(rtPeer, "owner/"+strings.Repeat("r", maxReviewQuarantineRepoLen-len("owner/")), 1) {
			t.Fatal("a slug at the length bound must still be recorded")
		}
	})
}

// End to end through the MITM loop: the refused reply is followed by the
// probe comment on the same PR, and both are answered with a review_thread
// 403 — the second by the quarantine, counted as a violation like the first.
func TestProxyHTTP_ReviewQuarantine(t *testing.T) {
	var refused []ReviewWriteRefusal
	f := newRTFixture(time.Now())
	p := newTestProxy()
	p.referenceLookup = f.lookup
	p.SetReviewThreadGuard(ReviewThreadGuard{
		OwnPR:     rtOwnPR,
		OnRefused: func(r ReviewWriteRefusal) { refused = append(refused, r) },
	})
	clientConn, proxyClient := net.Pipe()
	upstreamConn, proxyUpstream := net.Pipe()
	defer clientConn.Close()
	defer upstreamConn.Close()
	go p.proxyHTTP(proxyClient, proxyUpstream, rtPeer, agent.ModeIssuesAndPRs, agent.AgentCapabilities{Converse: true})
	// 1. scanner replies in a thread on quality's PR: refused, draft kept.
	body := `{"body":"Verified; fixed in abc123.","in_reply_to":` + rtReplyID + `}`
	go func() {
		fmt.Fprintf(clientConn, "POST /repos/cncf/techdocs/pulls/comments/%s/replies HTTP/1.1\r\nHost: api.github.com\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", rtReplyID, len(body), body)
	}()
	raw := readRefusal(t, clientConn)
	if !strings.Contains(raw, "403") || !strings.Contains(raw, DenyReasonReviewThread) {
		t.Fatalf("want a review_thread 403 for the reply, got:\n%s", raw)
	}
	// 2. The probe comment on the same PR through the issue-comments route:
	// refused by the quarantine, with the same reason code.
	probe := `{"body":"test"}`
	go func() {
		fmt.Fprintf(clientConn, "POST /repos/cncf/techdocs/issues/424/comments HTTP/1.1\r\nHost: api.github.com\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(probe), probe)
	}()
	raw = readRefusal(t, clientConn)
	if !strings.Contains(raw, "403") || !strings.Contains(raw, DenyReasonReviewThread) || !strings.Contains(raw, "review-thread quarantine") {
		t.Fatalf("want a quarantined review_thread 403 for the probe comment, got:\n%s", raw)
	}
	if n := p.AgentViolations(rtPeer); n != 2 {
		t.Fatalf("violations = %d, want 2 (the refusal and the probe)", n)
	}
	if len(refused) != 1 {
		t.Fatalf("kept drafts = %d, want 1 (the reply only; the probe posts no draft)", len(refused))
	}
}
