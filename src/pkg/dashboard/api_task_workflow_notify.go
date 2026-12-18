package dashboard

import (
	"net/http"
	"net/url"

	"github.com/hivecommons/hive/pkg/taskworkflow"
)

// Task workflow outbound notification settings (hivecommons/hive#20647,
// design "Outbound notification"). The target URL and events live in the
// spec (spec.notify); these routes manage the per-workflow signing secret
// and report whether the hive switch is on. Every route is owner only. The
// secret is returned by exactly one call, the one that creates it, with
// Cache-Control: no-store; no route returns it again and none logs it.

func (s *Server) taskNotify(w http.ResponseWriter, r *http.Request) (*taskworkflow.Engine, TaskWorkflows, bool) {
	eng, ok := s.taskEngine(w)
	if !ok || !requireOwnerRole(w, r) {
		return nil, TaskWorkflows{}, false
	}
	tw, _ := s.taskWorkflows()
	if tw.NotifySecrets == nil {
		jsonError(w, "task workflow notifications are not available on this hive", http.StatusNotFound)
		return nil, TaskWorkflows{}, false
	}
	return eng, tw, true
}

func (s *Server) handleTaskWorkflowNotify(w http.ResponseWriter, r *http.Request) {
	eng, tw, ok := s.taskNotify(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	d, err := eng.Store().Definition(name)
	if err != nil {
		taskWorkflowStoreError(w, err)
		return
	}
	var cfg taskworkflow.NotifyConfig
	if tw.NotifyConfig != nil {
		cfg = tw.NotifyConfig()
	}
	info, has, err := tw.NotifySecrets.Info(name)
	if err != nil {
		jsonError(w, "cannot read notification secrets", http.StatusInternalServerError)
		return
	}
	out := map[string]any{
		"hive_enabled":     cfg.Enabled,
		"secret_set":       has,
		"signature_header": taskworkflow.NotifyHeaderSignature,
	}
	if has {
		out["secret_info"] = info
	}
	if n := d.Workflow.Spec.Notify; n != nil && n.URL != "" {
		out["events"] = n.Events
		if u, err := url.Parse(n.URL); err == nil {
			out["host"] = u.Hostname()
		}
		if err := taskworkflow.CheckNotifyTarget(n.URL, cfg.AllowedPrivateHosts); err != nil {
			out["target_error"] = err.Error()
		}
	}
	out["active"] = cfg.Enabled && has && out["host"] != nil && out["target_error"] == nil
	jsonResponse(w, out)
}

func (s *Server) handleTaskWorkflowNotifySecretCreate(w http.ResponseWriter, r *http.Request) {
	eng, tw, ok := s.taskNotify(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if _, err := eng.Store().Definition(name); err != nil {
		taskWorkflowStoreError(w, err)
		return
	}
	secret, info, err := tw.NotifySecrets.Create(name, requestUser(r))
	if err != nil {
		jsonError(w, "cannot create the notification secret", http.StatusInternalServerError)
		return
	}
	s.auditFromRequest(r, "task_workflow_notify_secret_created", auditDetail("workflow", name), "")
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, map[string]any{
		"ok":               true,
		"secret":           secret,
		"info":             info,
		"signature_header": taskworkflow.NotifyHeaderSignature,
		"note":             "This secret is shown once. Store it with the receiver; it verifies the X-Hive-Signature-256 HMAC-SHA256 of each request body. Creating a new one replaces it.",
	})
}

func (s *Server) handleTaskWorkflowNotifySecretDelete(w http.ResponseWriter, r *http.Request) {
	_, tw, ok := s.taskNotify(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if err := tw.NotifySecrets.Delete(name); err != nil {
		jsonError(w, "cannot delete the notification secret", http.StatusInternalServerError)
		return
	}
	s.auditFromRequest(r, "task_workflow_notify_secret_deleted", auditDetail("workflow", name), "")
	jsonResponse(w, map[string]any{"ok": true})
}
