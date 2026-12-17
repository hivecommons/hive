package dashboard

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"
)

// Owner lifecycle actions delivered in a hub heartbeat reply (#24408). The
// spoke runs one only after it has verified the owner's independent approval
// (#24789); this file only routes the approved action to the same deployment
// paths as the dashboard's own Upgrade and Restart buttons.

// ErrOwnerActionKubernetes tells the caller to use the in-cluster self-patch
// paths, which live with the heartbeat callbacks rather than the dashboard.
var ErrOwnerActionKubernetes = errors.New("kubernetes deployment: use the in-cluster self-patch path")

const ownerActionImageRepo = "ghcr.io/hivecommons/hive:"

var (
	// ownerUpgradeInFlight keeps a second owner-approved Compose upgrade from
	// starting while the helper is still running the first.
	ownerUpgradeInFlight atomic.Bool
	// runOwnerUpgradeInBackground runs a Compose upgrade off the heartbeat
	// goroutine; tests replace it to wait for the result.
	runOwnerUpgradeInBackground = func(f func()) { go f() }
)

// HiveRestartAudit is the audit action every restart path writes, so the
// in-cluster owner-action restart lands in the same audit trail.
const HiveRestartAudit = hiveRestartAudit

// OwnerActionImageRef resolves an approved upgrade or switch_channel action's
// arguments to the Hive image ref to roll onto: a release channel tag, or a
// 7-character commit tag.
func OwnerActionImageRef(kind string, args map[string]string) (string, error) {
	channel := strings.TrimSpace(args["channel"])
	target := strings.TrimSpace(args["target"])
	switch kind {
	case "switch_channel":
		target = ""
	case "upgrade":
	default:
		return "", fmt.Errorf("owner action %q does not name an image", kind)
	}
	if target != "" {
		if !standaloneUpgradeTargetRE.MatchString(target) {
			return "", fmt.Errorf("upgrade target must be a 7-40 character hexadecimal commit")
		}
		return ownerActionImageRepo + strings.ToLower(target[:7]), nil
	}
	if !isStandaloneReleaseChannel(channel) {
		return "", fmt.Errorf("channel must be one of stable, candidate or edge")
	}
	return ownerActionImageRepo + channel, nil
}

// RunOwnerLifecycleAction applies an owner-approved upgrade, switch_channel or
// restart on a Podman/Quadlet or Docker Compose hive. It returns
// ErrOwnerActionKubernetes on Kubernetes, and an error naming the host command
// wherever this deployment cannot act on its own.
func (s *Server) RunOwnerLifecycleAction(kind string, args map[string]string, requester string) error {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return fmt.Errorf("config not loaded")
	}
	deployment := s.detectDeployment()
	if deployment.Runtime == deploymentRuntimeKubernetes {
		return ErrOwnerActionKubernetes
	}
	switch kind {
	case "restart":
		if deployment.Runtime != deploymentRuntimePodmanQuadlet {
			return fmt.Errorf("restart is not supported on deployment runtime %s", deployment.Runtime)
		}
		dir := upgradeRequestDir(s.deps.Config)
		if reason := podmanRestartUnavailable(deployment, dir); reason != "" {
			return fmt.Errorf("%s; restart from the host with `%s`", reason, podmanHostRestartCommand(deployment.PodmanMode))
		}
		if err := writeRestartRequest(dir, requester); err != nil {
			return err
		}
		s.AuditLog(requester, hiveRestartAudit, deployment.Runtime+" owner action", "")
		return nil
	case "upgrade", "switch_channel":
		ref, err := OwnerActionImageRef(kind, args)
		if err != nil {
			return err
		}
		if !deployment.UpgradeSupported {
			return fmt.Errorf("%s", deployment.Reason)
		}
		if deployment.Runtime == deploymentRuntimePodmanQuadlet {
			// Writes a request for the host bridge and returns at once.
			if err := s.runStandaloneUpgradeRef(ref, requester, deployment); err != nil {
				s.rememberOwnerUpgradeFailed(err)
				return err
			}
			s.rememberOwnerUpgradeStarted(ref, requester, deployment)
			return nil
		}
		// The Compose helper runs for up to standaloneUpgradeTimeout, longer
		// than livezHeartbeatStallMax, and this is called on the heartbeat
		// goroutine. Check what can fail fast here, then run the helper in the
		// background so the heartbeat loop keeps beating; the upgrade's outcome
		// is reported through the dashboard upgrade state, like the button's.
		if standaloneUpgradeHelper(s.deps.Config) == "" {
			return fmt.Errorf("standalone upgrade helper is not configured or executable")
		}
		if !ownerUpgradeInFlight.CompareAndSwap(false, true) {
			return fmt.Errorf("an owner-approved upgrade is already running")
		}
		s.rememberOwnerUpgradeStarted(ref, requester, deployment)
		runOwnerUpgradeInBackground(func() {
			defer ownerUpgradeInFlight.Store(false)
			if err := s.runStandaloneUpgradeRef(ref, requester, deployment); err != nil {
				s.rememberOwnerUpgradeFailed(err)
				if s.logger != nil {
					s.logger.Error("owner-approved upgrade failed", "runtime", deployment.Runtime, "ref", ref, "requested_by", requester, "error", err)
				}
			}
		})
		return nil
	default:
		return fmt.Errorf("owner action %q is not a lifecycle action", kind)
	}
}

func (s *Server) rememberOwnerUpgradeStarted(ref, requester string, deployment deploymentInfo) {
	now := time.Now().UTC()
	s.rememberDashboardUpgradeState(dashboardUpgradeState{
		State: dashboardUpgradeStateStarted, Target: ref, StartedFrom: versionHash,
		StartedAt: now, UpdatedAt: now, Action: deployment.UpgradeAction,
	})
	s.AuditLog(requester, "self_upgrade", deployment.Runtime+" owner action "+ref, "")
}

func (s *Server) rememberOwnerUpgradeFailed(err error) {
	s.rememberDashboardUpgradeState(dashboardUpgradeState{State: dashboardUpgradeStateFailed, UpdatedAt: time.Now().UTC(), Reason: err.Error()})
}
