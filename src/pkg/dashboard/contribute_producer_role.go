package dashboard

import (
	"github.com/hivecommons/hive/pkg/config"
)

// Producer roles whose lane offers a relay nothing (hivecommons/hive#26207).
//
// A role whose queue effect is `produces` adds work to the queue on its own
// cadence. When it also has no item lane (clanker_role_lanes.go: redteam and
// strategist resolve to the cadence lane, whose one item is a turn a lane
// worker claims through role-work; a producer the table marks none with no
// cadence lane has nothing at all), there is nothing in either drain queue
// that is its to take. A relay holding such a role used to go through the
// whole issue scan under the selection lock, match nothing, and then be
// offered whatever was at the head of the fix queue, so a producer drained
// work it was never meant to drain and held the lock while it found that out.
//
// The class is read exactly the way the mode policies and Drain mode read it:
// config.Config.AgentQueueEffect on the agent the role resolves to. That is
// also the opt-out. An operator who wants such a role to take fix work says
// so by setting that agent's `queue_effect` to `resolves` (or `gates`); the
// role is then no longer a producer and this rule does not apply to it.

// producerWithoutLane reports whether c holds a role this hive classes as a
// producer and whose lane offers no items to a relay: a producer with no
// lane at all, or one whose lane is the cadence lane (its one item is a turn
// a lane worker claims through role-work, never a task the websocket
// selector hands out). A relay with no role, a role the hive does not
// configure, or a hub with no config is never one: those keep the ordinary
// selection path and its own refusals.
func (h *ContributeWSHub) producerWithoutLane(c *ContributorConnection) bool {
	_, _, held := h.producerWithoutLaneRole(c)
	return held
}

// producerWithoutLaneRole is producerWithoutLane with the role and the lane's
// reason for it, for the answer sent to the relay.
func (h *ContributeWSHub) producerWithoutLaneRole(c *ContributorConnection) (role, reason string, held bool) {
	if h == nil || c == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return "", "", false
	}
	cfg := h.server.deps.Config
	// c.role is written under c.mu (SetAssignedAgentRole re-points a runner
	// from the owner-API goroutine); read it under the same lock so the
	// answer is not made from a role the connection has just left.
	c.mu.Lock()
	role = normalizeAgentRole(c.role)
	c.mu.Unlock()
	if role == "" {
		return "", "", false
	}
	name, _, ok := cfg.AgentForRole(role)
	if !ok || cfg.AgentQueueEffect(name) != config.QueueEffectProduces {
		return "", "", false
	}
	lane := resolveClankerLane(cfg, name)
	if lane.Kind != clankerLaneNone && lane.Kind != clankerLaneCadence {
		return "", "", false
	}
	return role, lane.Reason, true
}

// producerNothingDueGate answers a relay that holds a producer role with no
// work lane: nothing is due. It returns nil for every other relay, and for
// one whose role claim the hive would refuse, so that relay still gets the
// selection path's own "role not permitted" answer. It takes no hub-wide
// lock and reads no board state, so the answer costs nothing however many
// relays are waiting for selection.
func (h *ContributeWSHub) producerNothingDueGate(c *ContributorConnection) *WSMessage {
	role, reason, held := h.producerWithoutLaneRole(c)
	if !held {
		return nil
	}
	// c.clankerAgent is written under c.mu too (SetAssignedAgentRole,
	// RevalidateClankerAgents); same lock, same reason: the runner class the
	// claim is judged by is the one this connection holds now.
	c.mu.Lock()
	runner := c.clankerAgent
	c.mu.Unlock()
	if ok, _ := h.roleClaimAllowedForRunner(c, role, runner); !ok {
		return nil
	}
	msg := h.taskUnavailable(taskUnavailableRoleNoLane)
	msg.Message = "nothing due: agent role " + role + " produces work on its own cadence, so the relay is handed no issue or fix work (" + reason +
		"). Its turn is the one item its cadence lane offers on GET /api/contribute/role-work?role=" + role +
		", which a lane worker (bin/scanner-worker.sh) claims; set the agent's queue_effect to resolves to let the role take fix work."
	return msg
}
