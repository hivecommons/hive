package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/hub/spoke"
)

// runOwnerAction executes a self-hosted owner action delivered in the hub's
// heartbeat reply (#24408). spoke.OwnerActionPolicy calls it only after the
// reply verified, the kind is on hub.owner_actions and the owner's own
// enrolled key approved this exact action (#24789). It reuses the paths the
// hive's dashboard and the hub's per-hive menu already use.
func (b *boot) runOwnerAction(a *spoke.OwnerAction) error {
	actor := "owner-action:" + a.RequestedBy
	switch a.Kind {
	case "breaker":
		if b.agentMgr == nil {
			return errors.New("agent manager is not running")
		}
		switch a.Args["state"] {
		case spoke.BreakerEngage:
			paused := b.agentMgr.EngageBreaker()
			b.dashSrv.AuditLog(actor, "breaker-engage", "count="+strconv.Itoa(len(paused))+", agents="+strings.Join(paused, ","), "")
		case spoke.BreakerRelease:
			resumed := b.agentMgr.ReleaseBreaker(b.ctx)
			b.dashSrv.AuditLog(actor, "breaker-release", "count="+strconv.Itoa(len(resumed))+", agents="+strings.Join(resumed, ","), "")
		default:
			return fmt.Errorf("breaker state must be engage or release")
		}
		return nil
	case "reset_agent_restarts":
		if b.agentMgr == nil {
			return errors.New("agent manager is not running")
		}
		var names []string
		for _, n := range strings.Split(a.Args["agents"], ",") {
			if n = strings.TrimSpace(n); n != "" {
				names = append(names, n)
			}
		}
		if len(names) == 0 {
			for n := range b.agentMgr.AllStatuses() {
				names = append(names, n)
			}
		}
		var errs []error
		for _, n := range names {
			if err := b.agentMgr.ResetRestartCount(n); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", n, err))
				continue
			}
			b.dashSrv.AuditLog(actor, "agent-restart-reset", n, n)
		}
		return errors.Join(errs...)
	case "upgrade", "switch_channel", "restart":
		err := b.dashSrv.RunOwnerLifecycleAction(a.Kind, a.Args, actor)
		if !errors.Is(err, dashboard.ErrOwnerActionKubernetes) {
			return err
		}
		if a.Kind == "restart" {
			if err := spoke.RolloutRestartSelf(b.logger); err != nil {
				return err
			}
			b.dashSrv.AuditLog(actor, dashboard.HiveRestartAudit, "kubernetes owner action", "")
			return nil
		}
		image, err := dashboard.OwnerActionImageRef(a.Kind, a.Args)
		if err != nil {
			return err
		}
		if err := spoke.SwitchImageSelf(b.logger, image); err != nil {
			return err
		}
		b.dashSrv.AuditLog(actor, "self_upgrade", "kubernetes owner action "+image, "")
		return nil
	default:
		return fmt.Errorf("unknown owner action %q", a.Kind)
	}
}
