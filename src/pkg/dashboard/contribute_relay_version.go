package dashboard

import (
	"fmt"
	"regexp"
	"strings"
)

// This is the first v6 release that can repair a PR whose commits credit a tool.
const relayAICreditRepairFloor = "v6.473.0"

var relayReleaseVersion = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+$`)

func (h *ContributeWSHub) relayWriteVersionNotice(version string) string {
	floor := relayAICreditRepairFloor
	strict := false
	if h.server != nil && h.server.deps != nil && h.server.deps.Config != nil {
		configured := strings.TrimSpace(h.server.deps.Config.HubView().ContributeMinRelayVersion)
		if relayReleaseVersion.MatchString(configured) {
			strict = true
			if RelayVersionBelowFloor(floor, configured) {
				floor = configured
			}
		}
	}
	version = strings.TrimSpace(version)
	if !relayReleaseVersion.MatchString(version) {
		if strict {
			return fmt.Sprintf("Your relay did not report a release version. Update to %s or newer and restart to receive pull request work.", floor)
		}
		// Development checkouts may have no release tags. Keep them eligible
		// unless the operator explicitly requires a verifiable release.
		if !RelayVersionBelowFloor(version, floor) {
			return ""
		}
	} else if !RelayVersionBelowFloor(version, floor) {
		return ""
	}
	return fmt.Sprintf("Your relay version %q is below this hub's minimum required version %q. Update and restart to receive pull request work.", version, floor)
}

func (h *ContributeWSHub) relayWriteHold(c *ContributorConnection) string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	version := c.relayVersion
	c.mu.Unlock()
	return h.relayWriteVersionNotice(version)
}

func (h *ContributeWSHub) relayWriteVersionGate(c *ContributorConnection) *WSMessage {
	notice := h.relayWriteHold(c)
	if notice == "" {
		return nil
	}
	msg := h.taskUnavailable("relay_update_required")
	msg.Message = notice
	return msg
}

// selectionAdmissionGate answers a `ready` that may take no work at all: a
// relay held for its version, then an unusable repository scope
// (hivecommons/hive#12805). Nothing is leased or minted when it answers.
func (h *ContributeWSHub) selectionAdmissionGate(c *ContributorConnection) *WSMessage {
	if msg := h.relayWriteVersionGate(c); msg != nil {
		return msg
	}
	if reason := repoScopeGateReason(c); reason != "" {
		return h.taskUnavailable(reason)
	}
	return nil
}
