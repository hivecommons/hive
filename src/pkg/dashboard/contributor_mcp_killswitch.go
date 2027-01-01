package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/hivecommons/hive/pkg/contributortrust"
)

// The contributor MCP kill switch's operator surface (hivecommons/hive#29363).
// pkg/contributortrust owns the switch semantics: which tools a switch
// refuses, scope matching and the wind-down carve-out. This file lets an
// owner throw and lift switches, audits both, and keeps the set on disk so a
// restart does not lift them.

// contributorKillSwitchPath is where the switch set is kept, beside the audit
// log on the hive's data volume. It is a guarded var, like auditLogPath, only
// so tests can point it away from /data.
var (
	contributorKillSwitchPath   = "/data/contributor-kill-switch.json"
	contributorKillSwitchPathMu sync.RWMutex
)

func contributorKillSwitchFile() string {
	contributorKillSwitchPathMu.RLock()
	defer contributorKillSwitchPathMu.RUnlock()
	return contributorKillSwitchPath
}

// setContributorKillSwitchPathForTest points the switch file at path and
// returns a func that restores the previous path.
func setContributorKillSwitchPathForTest(path string) func() {
	contributorKillSwitchPathMu.Lock()
	prev := contributorKillSwitchPath
	contributorKillSwitchPath = path
	contributorKillSwitchPathMu.Unlock()
	return func() {
		contributorKillSwitchPathMu.Lock()
		contributorKillSwitchPath = prev
		contributorKillSwitchPathMu.Unlock()
	}
}

const (
	contributorKillSwitchVersion = 1
	contributorKillMaxBody       = 4 << 10
	contributorKillMaxReason     = 500
	contributorKillMaxField      = 200
)

type contributorKillSwitchFileBody struct {
	Version  int                       `json:"version"`
	Switches []contributortrust.Switch `json:"switches"`
}

// loadContributorKillSwitches reads the persisted set. A missing file is the
// empty set; any other failure is an error, never an empty set, so a file the
// hive cannot read does not lift the switches it holds.
func loadContributorKillSwitches(path string) ([]contributortrust.Switch, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return []contributortrust.Switch{}, nil
	}
	if err != nil {
		return nil, err
	}
	var body contributorKillSwitchFileBody
	if err := json.Unmarshal(data, &body); err != nil {
		return nil, err
	}
	if body.Version != contributorKillSwitchVersion {
		return nil, fmt.Errorf("unknown version %d", body.Version)
	}
	if body.Switches == nil {
		body.Switches = []contributortrust.Switch{}
	}
	return body.Switches, nil
}

// persistExternalAgentKillSwitch restores the saved switch set into k and
// saves every later change. If the saved set cannot be read, the whole
// endpoint starts stopped and the file is left as it is until an owner
// changes a switch: failing open would silently lift every switch.
func (s *Server) persistExternalAgentKillSwitch(k *contributortrust.KillSwitch) {
	path := contributorKillSwitchFile()
	switches, err := loadContributorKillSwitches(path)
	if err != nil {
		s.externalJoinLogger().Error("contributor MCP: saved kill switches unreadable; stopping every external agent until an owner resumes", "path", path, "error", err)
		switches = []contributortrust.Switch{{
			Reason: "the hive could not read its saved kill switches; an owner must review them and resume",
			By:     "hive", At: time.Now().UTC(),
		}}
	}
	k.Restore(switches)
	k.OnChange = func(set []contributortrust.Switch) {
		data, err := json.MarshalIndent(contributorKillSwitchFileBody{Version: contributorKillSwitchVersion, Switches: set}, "", "  ")
		if err == nil {
			err = writeFileAtomicUnique(path, data)
		}
		if err != nil {
			s.externalJoinLogger().Error("contributor MCP: could not save kill switches; a restart would lift this change", "path", path, "error", err)
		}
	}
}

// contributorKillField trims v and refuses control characters and overlong
// values: the fields land in the audit log and in refusals an agent reads.
func contributorKillField(name, v string, max int) (string, error) {
	v = strings.TrimSpace(v)
	if len(v) > max {
		return "", fmt.Errorf("%s is longer than %d bytes", name, max)
	}
	if strings.ContainsFunc(v, unicode.IsControl) {
		return "", fmt.Errorf("%s contains control characters", name)
	}
	return v, nil
}

// registerExternalAgentKillRoutes serves the owner's stop and resume. An
// empty agent and repo is the whole endpoint; Resume lifts exactly the scope
// named, so lifting a repository does not lift agents stopped inside it.
func (s *Server) registerExternalAgentKillRoutes(enabled func(http.ResponseWriter) bool) {
	kill := s.externalAgentJoin.tools.policy.Kill
	s.mux.HandleFunc("GET /api/contributors/mcp/kill", func(w http.ResponseWriter, r *http.Request) {
		if !enabled(w) || !requireOwnerRole(w, r) {
			return
		}
		jsonResponse(w, kill.List())
	})
	s.mux.HandleFunc("POST /api/contributors/mcp/kill/{decision}", func(w http.ResponseWriter, r *http.Request) {
		if !enabled(w) || !requireOwnerRole(w, r) {
			return
		}
		decision := r.PathValue("decision")
		if decision != "stop" && decision != "resume" {
			jsonError(w, "invalid decision", http.StatusBadRequest)
			return
		}
		var body struct {
			Agent  string `json:"agent"`
			Repo   string `json:"repo"`
			Reason string `json:"reason"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, contributorKillMaxBody))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil {
			jsonError(w, "invalid body: expected {agent, repo, reason}", http.StatusBadRequest)
			return
		}
		agent, err := contributorKillField("agent", body.Agent, contributorKillMaxField)
		var repo, reason string
		if err == nil {
			repo, err = contributorKillField("repo", body.Repo, contributorKillMaxField)
		}
		// Both segments must be non-empty: the switch key is an exact
		// owner/name match, so "myorg/" or "/repo1" would throw a switch no
		// granted repository can ever match.
		if err == nil && repo != "" {
			if owner, name, found := strings.Cut(repo, "/"); !found || owner == "" || name == "" || strings.Contains(name, "/") {
				err = errors.New("repo must be owner/name")
			}
		}
		if err == nil {
			reason, err = contributorKillField("reason", body.Reason, contributorKillMaxReason)
		}
		if err == nil && decision == "stop" && reason == "" {
			err = errors.New("reason is required: the stopped agent is shown it")
		}
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		if decision == "stop" {
			sw := kill.Stop(agent, repo, reason, requestUser(r), time.Now().UTC())
			s.auditFromRequest(r, "external_agent_stop", auditDetail("scope", sw.Scope(), "reason", sw.Reason), sw.Agent)
			jsonResponse(w, sw)
			return
		}
		scope := contributortrust.Switch{Agent: agent, Repo: repo}.Scope()
		if !kill.Resume(agent, repo) {
			jsonError(w, "no switch stands for scope "+scope, http.StatusNotFound)
			return
		}
		s.auditFromRequest(r, "external_agent_resume", auditDetail("scope", scope), agent)
		jsonResponse(w, map[string]any{"resumed": true, "scope": scope})
	})
}
