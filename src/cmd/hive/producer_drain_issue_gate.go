package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// issueRequestKindNew is the issue relay's kind for a request that files a
// NEW issue (hive-open-issue with no subcommand). Every other kind (comment,
// claim, close, label, request_review, edit_pr) acts on work that already
// exists.
const issueRequestKindNew = "issue"

// producerDrainIssueRefusal is the named reason the issue relay refuses a new
// issue with while Drain mode holds the requesting agent.
const producerDrainIssueRefusal = "producer_drain"

// bindProducerDrainIssueAuthz layers Drain mode on the issue relay's
// authorizer (hivecommons/hive#26131). Drain mode pauses a producing agent's
// cadence, which stops its next kick but not a turn already running when the
// hold was engaged; that turn could still file its findings through the relay
// and grow the backlog the hold exists to empty. While Drain mode is active a
// new issue from an agent whose queue effect is `produces`, and which is not
// on the Drain exempt list, is refused with a reason that names Drain mode and
// when it ends. Comments, closes, labels and
// claims are untouched, and so is every agent that resolves or gates work.
//
// The inner authorizer runs first, so an unauthorized request is still refused
// for its own reason and Drain mode never answers a caller the relay would not
// have served.
func bindProducerDrainIssueAuthz(inner github.IssueRequestAuthorizer, cfg func() *config.Config, now func() time.Time) github.IssueRequestAuthorizer {
	return func(agent string, fileUID int, kind string) error {
		if err := inner(agent, fileUID, kind); err != nil {
			return err
		}
		if strings.ToLower(strings.TrimSpace(kind)) != issueRequestKindNew || cfg == nil {
			return nil
		}
		c := cfg()
		if c == nil || !c.Governor.ProducerDrainActive(now()) {
			return nil
		}
		// Producers only, and never an exempt role
		// (governor.drain_exempt_roles, brainstorm by default).
		if !c.DrainHoldsAgent(agent) {
			return nil
		}
		until := "until it is turned off"
		if u := c.Governor.ProducerHold.Until; u != nil && !u.IsZero() {
			until = "until " + u.UTC().Format(time.RFC3339)
		}
		return fmt.Errorf("%s: Drain mode is on %s, so producing agent %q may not file new issues; it resumes by itself when Drain mode ends",
			producerDrainIssueRefusal, until, agent)
	}
}

// drainGatedIssueOpen is the issue relay's authorizer for this hive: the
// agent manager's mode and UID gate, then Drain mode. The config is read at
// call time so a hold engaged, released or expired after boot applies to the
// next request.
func (b *boot) drainGatedIssueOpen() github.IssueRequestAuthorizer {
	return bindProducerDrainIssueAuthz(b.agentMgr.AuthorizeIssueOpen,
		func() *config.Config { return b.cfg },
		func() time.Time { return time.Now().UTC() })
}
