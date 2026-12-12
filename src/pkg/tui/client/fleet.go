package client

import (
	"context"
	"net/http"
)

// Fleet-wide controls (hivecommons/hive#23374): the circuit breaker, Drain mode
// (the producer hold) and the timed governor boost. Each has one read and one
// or two writes on the dashboard API, and the TUI's fleet overlay drives all of
// them through the methods below.
//
// Every write here is owner-gated on the server (requireOwnerRole), so a
// non-owner gets an APIError carrying 403; use IsForbidden to tell that apart
// from a hive that is merely unreachable. The reads differ: GET /api/breaker is
// open to any authenticated role, while GET /api/producers/hold and
// GET /api/governor/boost are owner-only too.

const (
	breakerPath        = "/api/breaker"
	breakerEngagePath  = "/api/breaker/engage"
	breakerReleasePath = "/api/breaker/release"
	producerHoldPath   = "/api/producers/hold"
	governorBoostPath  = "/api/governor/boost"

	producerHoldActionHold    = "hold"
	producerHoldActionRelease = "release"
)

// BreakerState is the response of GET /api/breaker and of both breaker writes,
// per dashboard/openapi.json and handleBreakerState
// (src/pkg/dashboard/api_breaker.go).
//
// Agents means different things per call: on the read it is every agent the
// breaker currently holds paused; on engage, the agents this call paused; on
// release, the agents this call resumed. The overlay therefore re-reads the
// state after a write instead of treating a write's Agents as the held set.
type BreakerState struct {
	OK      bool     `json:"ok"`
	Engaged bool     `json:"engaged"`
	Agents  []string `json:"agents"`
}

// ProducerHold is the Drain mode state returned by GET and POST
// /api/producers/hold. The published spec gives this response no schema, so
// the fields mirror the server type producerHoldState
// (src/pkg/dashboard/producer_hold.go) instead.
//
// Until, SetBy and SetAt are RFC3339 strings and are empty when unset; an
// engaged hold with no Until lasts until it is released. While the hold is off,
// Producers lists the agents an engage would pause; while it is on, the agents
// whose cadences it saved.
type ProducerHold struct {
	Engaged    bool     `json:"engaged"`
	Until      string   `json:"until,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	SavedCount int      `json:"saved_count"`
	SetBy      string   `json:"set_by,omitempty"`
	SetAt      string   `json:"set_at,omitempty"`
	Producers  []string `json:"producers,omitempty"`
}

// producerHoldRequest is the POST body. Only the action is sent: a hold with
// neither for_s nor until lasts until it is released, which is what the TUI
// offers.
type producerHoldRequest struct {
	Action string `json:"action"`
}

// GovernorBoost is the timed boost state returned by every /api/governor/boost
// operation, per dashboard/openapi.json. Every field but Active, IssuesTaken
// and QueueIssues is omitted while no boost is running.
type GovernorBoost struct {
	Active       bool     `json:"active"`
	StartedAt    string   `json:"startedAt,omitempty"`
	ExpiresAt    string   `json:"expiresAt,omitempty"`
	StartedBy    string   `json:"startedBy,omitempty"`
	Agents       []string `json:"agents,omitempty"`
	AutoscaleMax bool     `json:"autoscaleMax,omitempty"`
	IssuesTaken  int      `json:"issuesTaken"`
	QueueIssues  int      `json:"queueIssues"`
}

// governorBoostRequest is the POST body. Every field is left at its zero value
// so the server applies its defaults: a 24h duration, every scanner-role agent,
// and no autoscaling. It is still sent as "{}" rather than omitted, because the
// operation declares a JSON request body.
type governorBoostRequest struct {
	Duration     string   `json:"duration,omitempty"`
	Agents       []string `json:"agents,omitempty"`
	AutoscaleMax bool     `json:"autoscaleMax,omitempty"`
}

// Breaker reads the fleet breaker via GET /api/breaker.
func (c *Client) Breaker(ctx context.Context) (BreakerState, error) {
	var st BreakerState
	if err := c.getJSON(ctx, breakerPath, &st); err != nil {
		return BreakerState{}, err
	}
	return st, nil
}

// EngageBreaker throws the fleet breaker via POST /api/breaker/engage, pausing
// every running agent that is not on-demand. Owner-only.
func (c *Client) EngageBreaker(ctx context.Context) (BreakerState, error) {
	return c.breakerWrite(ctx, breakerEngagePath)
}

// ReleaseBreaker releases the fleet breaker via POST /api/breaker/release,
// resuming only the agents the breaker paused and still owns. Owner-only.
func (c *Client) ReleaseBreaker(ctx context.Context) (BreakerState, error) {
	return c.breakerWrite(ctx, breakerReleasePath)
}

func (c *Client) breakerWrite(ctx context.Context, path string) (BreakerState, error) {
	var st BreakerState
	if err := c.postJSON(ctx, path, nil, &st); err != nil {
		return BreakerState{}, err
	}
	return st, nil
}

// ProducerHold reads Drain mode via GET /api/producers/hold. Owner-only.
func (c *Client) ProducerHold(ctx context.Context) (ProducerHold, error) {
	var st ProducerHold
	if err := c.getJSON(ctx, producerHoldPath, &st); err != nil {
		return ProducerHold{}, err
	}
	return st, nil
}

// SetProducerHold enables (engage=true) or disables Drain mode via
// POST /api/producers/hold. Enabling sends no deadline, so the hold lasts until
// it is released; enabling an engaged hold is a no-op on the server. Owner-only.
func (c *Client) SetProducerHold(ctx context.Context, engage bool) (ProducerHold, error) {
	body := producerHoldRequest{Action: producerHoldActionRelease}
	if engage {
		body.Action = producerHoldActionHold
	}
	var st ProducerHold
	if err := c.postJSON(ctx, producerHoldPath, body, &st); err != nil {
		return ProducerHold{}, err
	}
	return st, nil
}

// GovernorBoost reads the timed boost via GET /api/governor/boost. Owner-only.
func (c *Client) GovernorBoost(ctx context.Context) (GovernorBoost, error) {
	var st GovernorBoost
	if err := c.getJSON(ctx, governorBoostPath, &st); err != nil {
		return GovernorBoost{}, err
	}
	return st, nil
}

// StartGovernorBoost starts, or replaces, the timed boost via
// POST /api/governor/boost with the server's defaults. Owner-only.
func (c *Client) StartGovernorBoost(ctx context.Context) (GovernorBoost, error) {
	var st GovernorBoost
	if err := c.postJSON(ctx, governorBoostPath, governorBoostRequest{}, &st); err != nil {
		return GovernorBoost{}, err
	}
	return st, nil
}

// StopGovernorBoost ends the timed boost via DELETE /api/governor/boost.
// Stopping when no boost runs is not an error: the response reports
// Active=false. Owner-only.
func (c *Client) StopGovernorBoost(ctx context.Context) (GovernorBoost, error) {
	var st GovernorBoost
	if err := c.doJSON(ctx, http.MethodDelete, governorBoostPath, nil, &st); err != nil {
		return GovernorBoost{}, err
	}
	return st, nil
}
