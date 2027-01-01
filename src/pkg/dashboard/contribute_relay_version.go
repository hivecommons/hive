package dashboard

import (
	"fmt"
	"regexp"
	"strings"
)

// This is the first v6 release that can repair a PR whose commits credit a tool.
const relayAICreditRepairFloor = "v6.473.0"

var relayReleaseVersion = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+$`)

// relayVersionPolicy uses the release declared at authentication for work
// compatibility. The declaration is self-reported, so it cannot attest to
// which binary or hooks the contributor is actually running.
func (h *ContributeWSHub) relayVersionPolicy(version string) (notice string, hold bool) {
	floor := relayAICreditRepairFloor
	var configured string
	if h.server != nil && h.server.deps != nil && h.server.deps.Config != nil {
		configured = strings.TrimSpace(h.server.deps.Config.HubView().ContributeMinRelayVersion)
	}
	requireRelease := relayReleaseVersion.MatchString(configured)
	if requireRelease && RelayVersionBelowFloor(floor, configured) {
		floor = configured
	}
	version = strings.TrimSpace(version)
	var reason string
	switch {
	case requireRelease && !relayReleaseVersion.MatchString(version):
		reason = "Your relay did not report a release version."
	case RelayVersionBelowFloor(version, floor):
		reason = fmt.Sprintf("Your relay version %q is below this hub's minimum version.", version)
	default:
		return "", false
	}
	hold = configured != "warn-only"
	if hold {
		reason += " This hive is holding new work."
	}
	return fmt.Sprintf("%s Update your Hive checkout or contributor container image to %s or newer, then restart your relay.", reason, floor), hold
}

func (h *ContributeWSHub) relayWriteHold(c *ContributorConnection) string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	var version string
	if c.capabilities != nil {
		version = c.capabilities.RelayVersion
	}
	c.mu.Unlock()
	notice, hold := h.relayVersionPolicy(version)
	if hold {
		return notice
	}
	return ""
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
