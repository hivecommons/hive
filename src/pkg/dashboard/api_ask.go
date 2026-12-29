package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/askai"
	"github.com/hivecommons/hive/pkg/config"
	spoke "github.com/hivecommons/hive/pkg/hub/spoke"
)

// Ask AI help on a hive dashboard (phase 4, #19183; design
// src/docs/design/dashboard-ask-ai-help.md). On by default, in hub mode, for a
// hosted hive with a hub link and a hive id; off by default everywhere else.
// With ask.enabled off, or on but not fully configured, every route answers
// 404 and nothing is read, stored or sent. Two modes:
//
//   - direct: this hive calls Kapa.ai with its own key (a self-hosted hive).
//   - hub: a hive asks through the hub relay with its per-hive heartbeat
//     bearer and holds no vendor key. Default for a hosted hive; a
//     self-hosted hive opts in (ask.enabled: true, ask.mode: hub) and the hub
//     admin must serve registered hives (ask.relay.hives: registered).
//
// The person's consent lives on this hive, one file per dashboard identity,
// and is checked before anything leaves.

// askConsentDir is where per-person consent records live (tests override it).
var askConsentDir = "/data/ask-consents"

// askKapaBaseURL overrides the vendor host in tests only. It is not
// configurable: the key must only ever go to the vendor.
var askKapaBaseURL = ""

const (
	// maxAskRequestBody caps a question or consent body.
	maxAskRequestBody = 8 << 10
	// askHiveAILabel is the label every answer carries.
	askHiveAILabel  = "AI generated, may be wrong. Answers by Kapa.ai from the Hive docs."
	askNoHubProblem = "ask.mode hub needs a hub link (hub.url) and a hive id; the hub relay holds the key, this hive holds none"
)

// askRuntime caches the built asker so limits and the breaker persist across
// requests; it is rebuilt when the effective settings change.
type askRuntime struct {
	mu          sync.Mutex
	fingerprint string
	asker       askai.Asker
}

// askEffective resolves ask for cfg and adds the hive-side gate: hub mode
// needs a hub link and a hive id, for a hosted hive and for a self-hosted one
// that opted in. problem is "" when the feature is on. Whether the hub serves
// this hive is the hub admin's ask.relay.hives setting; the hive never holds
// the key either way.
func askEffective(cfg *config.Config) (config.AskSettings, string) {
	st := cfg.AskSettings()
	if !st.Requested {
		return st, ""
	}
	if !st.Enabled {
		return st, st.Problem
	}
	if st.Mode == config.AskModeHub {
		if cfg == nil || strings.TrimSpace(cfg.HubView().URL) == "" || strings.TrimSpace(cfg.HiveID) == "" {
			return st, askNoHubProblem
		}
	}
	return st, ""
}

// askOn reports whether Ask is on and fully configured for cfg.
func askOn(cfg *config.Config) bool {
	st, problem := askEffective(cfg)
	return st.Enabled && problem == ""
}

// handleAskPanelAsset serves the shared panel component (#19184) from 'self'
// only while Ask is on; otherwise 404, like every other Ask route.
func (s *Server) handleAskPanelAsset(contentType string, data []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !askOn(s.askConfig()) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(data)
	}
}

func (s *Server) askConfig() *config.Config {
	if s.deps == nil {
		return nil
	}
	return s.deps.Config
}

// askAsker returns the live asker, or nil when Ask is off for this hive.
func (s *Server) askAsker() askai.Asker {
	cfg := s.askConfig()
	st, problem := askEffective(cfg)
	if !st.Enabled || problem != "" {
		return nil
	}
	hubURL, hiveID := "", ""
	if cfg != nil {
		hubURL, hiveID = strings.TrimSpace(cfg.HubView().URL), strings.TrimSpace(cfg.HiveID)
	}
	fingerprint := fmt.Sprintf("%s|%s|%s|%s|%t|%+v|%s|%s", st.Mode, st.ProjectID, st.IntegrationID, st.APIKeyFile,
		st.SendSectionLabel, st.Limits, hubURL, hiveID)
	s.ask.mu.Lock()
	defer s.ask.mu.Unlock()
	if s.ask.asker != nil && s.ask.fingerprint == fingerprint {
		return s.ask.asker
	}
	consent := &askai.ConsentStore{Dir: askConsentDir}
	limits := askai.Limits{
		PersonPerMinute: st.Limits.PersonPerMinute, PersonPerHour: st.Limits.PersonPerHour,
		HivePerHour: st.Limits.HivePerHour, GlobalPerMinute: st.Limits.GlobalPerMinute,
		InFlight: st.Limits.InFlight, Daily: st.Limits.Daily,
	}
	var asker askai.Asker
	switch st.Mode {
	case config.AskModeDirect:
		key, err := config.LoadAskAPIKey(st.APIKeyFile)
		if err != nil {
			s.logger.Warn("ask: requested but staying off", "reason", "api key file unreadable")
			return nil
		}
		client, err := askai.NewKapaClient(askKapaBaseURL, st.ProjectID, st.IntegrationID, key, nil)
		if err != nil {
			s.logger.Warn("ask: requested but staying off", "reason", "vendor client not configured")
			return nil
		}
		svc, err := askai.NewService(askai.Options{
			Upstream: client, Limits: limits, SendSectionLabel: st.SendSectionLabel, Consent: consent, Logger: s.logger,
		})
		if err != nil {
			return nil
		}
		asker = svc
	case config.AskModeHub:
		relay, err := askai.NewRelayAsker(askai.RelayOptions{
			HubURL: hubURL, HiveID: hiveID, Bearer: spoke.SpokeHeartbeatKey, Consent: consent, Limits: limits, Logger: s.logger,
		})
		if err != nil {
			return nil
		}
		asker = relay
	default:
		return nil
	}
	s.logger.Info("ask: enabled", "mode", st.Mode, "send_section_label", st.SendSectionLabel)
	s.ask.asker, s.ask.fingerprint = asker, fingerprint
	return asker
}

// askPerson resolves the signed-in identity to its consent key, or writes the
// error. Anyone signed in may ask; nobody anonymous may.
func (s *Server) askPerson(w http.ResponseWriter, r *http.Request) (string, bool) {
	user, _ := s.npsActor(r)
	key := askai.PersonKey(user)
	if key == "" {
		jsonError(w, "sign in to use Ask", http.StatusUnauthorized)
		return "", false
	}
	return key, true
}

// askGate answers 404 when Ask is off, so an unconfigured hive has no route.
func (s *Server) askGate(w http.ResponseWriter, r *http.Request) (askai.Asker, string, bool) {
	w.Header().Set("Cache-Control", "no-store")
	asker := s.askAsker()
	if asker == nil {
		http.NotFound(w, r)
		return nil, "", false
	}
	person, ok := s.askPerson(w, r)
	if !ok {
		return nil, "", false
	}
	return asker, person, true
}

// hiveAskStatus mirrors the hub's status body. It never carries a vendor
// identifier or the key.
type hiveAskStatus struct {
	Enabled     bool   `json:"enabled"`
	TextVersion string `json:"text_version"`
	Disclosure  string `json:"disclosure"`
	Consented   bool   `json:"consented"`
	DocsURL     string `json:"docs_url"`
	AILabel     string `json:"ai_label"`
}

func (s *Server) handleAskStatus(w http.ResponseWriter, r *http.Request) {
	_, person, ok := s.askGate(w, r)
	if !ok {
		return
	}
	store := &askai.ConsentStore{Dir: askConsentDir}
	jsonResponse(w, hiveAskStatus{
		Enabled: true, TextVersion: askai.ConsentTextVersion, Disclosure: askai.ConsentText,
		Consented: store.Has(person), DocsURL: askai.DocsHomeURL, AILabel: askHiveAILabel,
	})
}

func (s *Server) handleAskConsent(w http.ResponseWriter, r *http.Request) {
	_, person, ok := s.askGate(w, r)
	if !ok {
		return
	}
	store := &askai.ConsentStore{Dir: askConsentDir}
	now := time.Now()
	if r.Method == http.MethodDelete {
		withdrawn, err := store.Withdraw(person, now)
		if err != nil {
			s.logger.Warn("ask consent store failed", "error", err)
			jsonError(w, "could not access consent records", http.StatusInternalServerError)
			return
		}
		if withdrawn {
			s.logger.Info("audit: ask consent withdraw", "person", person, "text_version", askai.ConsentTextVersion)
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var body struct {
		TextVersion string `json:"text_version"`
	}
	if !decodeAskRequest(w, r, &body) {
		return
	}
	if _, err := store.Grant(person, body.TextVersion, now); err != nil {
		if errors.Is(err, askai.ErrStaleConsentVersion) {
			jsonError(w, "disclosure version changed; reload and confirm again", http.StatusConflict)
			return
		}
		s.logger.Warn("ask consent store failed", "error", err)
		jsonError(w, "could not access consent records", http.StatusInternalServerError)
		return
	}
	s.logger.Info("audit: ask consent grant", "person", person, "text_version", body.TextVersion)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAsk(w http.ResponseWriter, r *http.Request) {
	asker, person, ok := s.askGate(w, r)
	if !ok {
		return
	}
	var req askai.Request
	if !decodeAskRequest(w, r, &req) {
		return
	}
	// The person comes from the authenticated request, never the body.
	req.Person, req.HiveID, req.TriggerConsent = person, "", false
	jsonResponse(w, asker.Ask(r.Context(), req))
}

// TunnelAskHandler is reachable only from the outbound tunnel, never from
// the public dashboard listener. The spoke still owns its access and consent.
func (s *Server) TunnelAskHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/ask/status", s.handleAskStatus)
	mux.HandleFunc("PUT /api/ask/consent", s.handleAskConsent)
	mux.HandleFunc("DELETE /api/ask/consent", s.handleAskConsent)
	mux.HandleFunc("POST /api/ask", s.handleAsk)
	handler := s.roleEnforcement(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor := r.Header.Get(askai.TunnelActorHeader)
		if actor == "" {
			jsonError(w, "sign in to use Ask", http.StatusUnauthorized)
			return
		}
		// The hub admits only the registered owner; a local role overrides it.
		role, ok := s.liveAllowlistRole(actor, config.RoleOwner)
		if !ok {
			jsonError(w, "your account is not authorized on this hive", http.StatusForbidden)
			return
		}
		r.Header.Del("Cookie")
		r.Header.Set("X-Hive-User", actor)
		r.Header.Set("X-Hive-Role", role)
		handler.ServeHTTP(w, r)
	})
}

// AskAsker is the live asker for server-side front-ends in this process (the
// Discord front-end, #22099), or nil while Ask is off. It shares the panel's
// limits, breaker and hub relay.
func (s *Server) AskAsker() askai.Asker {
	return s.askAsker()
}

// decodeAskRequest reads exactly one JSON object with no unknown fields.
func decodeAskRequest(w http.ResponseWriter, r *http.Request, v any) bool {
	defer closeHTTPBody(r.Body)
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAskRequestBody))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(json.RawMessage)) != io.EOF {
		jsonError(w, "invalid JSON", http.StatusBadRequest)
		return false
	}
	return true
}

// featuresAskBody is the Ask part of the Settings, Features PUT.
type featuresAskBody struct {
	AskEnabled          *bool   `json:"askEnabled"`
	AskMode             *string `json:"askMode"`
	AskSendSectionLabel *bool   `json:"askSendSectionLabel"`
}

func (b featuresAskBody) prepare() (func(*config.Config), error) {
	mode := ""
	if b.AskMode != nil {
		mode = strings.ToLower(strings.TrimSpace(*b.AskMode))
		switch mode {
		case config.AskModeOff, config.AskModeDirect, config.AskModeHub:
		default:
			return nil, fmt.Errorf("ask mode must be one of %s, %s, %s", config.AskModeOff, config.AskModeDirect, config.AskModeHub)
		}
	}
	return func(cfg *config.Config) {
		if b.AskEnabled != nil {
			on := *b.AskEnabled
			cfg.Ask.Enabled = &on
		}
		if b.AskMode != nil {
			cfg.Ask.Mode = mode
		}
		if b.AskSendSectionLabel != nil {
			on := *b.AskSendSectionLabel
			cfg.Ask.SendSectionLabel = &on
		}
	}, nil
}

// featuresAskResponse is the GET side: the switch as saved or, with nothing
// saved, as defaulted (on in hub mode for a hosted hive), the effective state
// and, when off although asked for, why (no values). askEnabled and askMode
// ignore env, so the dialog can say when HIVE_ASK_ENABLED overrides them;
// askDefaulted is true when nothing is saved and the hosted default applies.
// Saving the toggle off persists an explicit ask.enabled: false. Settings
// keys shown in the dialog: ask.enabled, ask.mode, ask.send_section_label; the Kapa values
// ask.kapa.project_id, ask.kapa.integration_id and ask.kapa.api_key_file, and
// the limits ask.limits.person_per_minute, ask.limits.person_per_hour,
// ask.limits.hive_per_hour, ask.limits.global_per_minute,
// ask.limits.in_flight and ask.limits.daily are set in hive.yaml or env. The
// Kapa values (direct mode, bring your own key) stay in hive.yaml or env; the
// dialog shows only a read-only note on them.
func featuresAskResponse(cfg *config.Config) map[string]interface{} {
	st, problem := askEffective(cfg)
	saved := false
	defaulted := false
	mode := config.AskModeOff
	label := config.DefaultAskSendSectionLabel
	if cfg != nil {
		// The hive.yaml view only (no env), with the hosted default.
		yamlView := config.ResolveAskWithHostedDefault(cfg.Ask, nil, cfg.AskHostedDefault())
		saved, defaulted = yamlView.Requested, yamlView.Defaulted
		if m := strings.TrimSpace(cfg.Ask.Mode); m != "" {
			mode = m
		} else if cfg.AskHostedDefault() {
			// An unset mode means hub on a hosted hive.
			mode = config.AskModeHub
		}
		if cfg.Ask.SendSectionLabel != nil {
			label = *cfg.Ask.SendSectionLabel
		}
	}
	out := map[string]interface{}{
		"askEnabled":          saved,
		"askDefaulted":        defaulted,
		"askEffective":        st.Enabled && problem == "",
		"askMode":             mode,
		"askModeEffective":    st.Mode,
		"askSendSectionLabel": label,
		"askProblem":          problem,
		"askServedBy":         askServedBy(st, problem),
	}
	hubProblem := askHubGate(cfg)
	out["askHubLinked"] = cfg != nil && strings.TrimSpace(cfg.HubView().URL) != "" && strings.TrimSpace(cfg.HiveID) != ""
	out["askHubAvailable"], out["askHubProblem"] = hubProblem == "", hubProblem
	// askHubVouches: the hub can ask as the owner's hub login over this hive's
	// tunnel (#25116) whenever Ask is on here, in hub or direct mode:
	// TunnelAskHandler gates only on Ask being on. Settings shows a warning
	// (#25134) when this self-hosted hive runs the hub tunnel (which only dials with
	// a hub URL and hive id, as askHubLinked) and Ask is on, or is
	// requested with a mode other than off (being set up). Both come from the
	// env-aware settings, so HIVE_ASK_ENABLED=false or HIVE_ASK_MODE=off over a
	// saved hub mode does not count: the tunnel Ask route 404s then.
	askInUse := (st.Requested && st.Mode != config.AskModeOff) || (st.Enabled && problem == "")
	out["askHubVouches"] = cfg != nil && cfg.HubView().Tunnel && out["askHubLinked"] == true && askInUse && !config.IsHostedHiveType(cfg.HubView().HiveType)
	return out
}

// askHubGate is the hub-mode gate for the hive's current hub link, evaluated
// with askEffective itself so it follows whichever hives the hub serves. It
// returns "" when hub mode would work, else the problem text.
func askHubGate(cfg *config.Config) string {
	if cfg == nil {
		return askNoHubProblem
	}
	on := true
	probe := &config.Config{HiveID: cfg.HiveID, Hub: cfg.HubView(), Ask: config.AskConfig{Enabled: &on, Mode: config.AskModeHub}}
	_, problem := askEffective(probe)
	return problem
}

// askNeedsHub reports a self-hosted hive with Ask off and no hub link: the
// Help menus still show Ask Hive, in a "register with the hub" state, so
// nobody has to hunt for how to get it. Hosted hives never need this.
func askNeedsHub(cfg *config.Config) bool {
	if cfg == nil || askOn(cfg) || config.IsHostedHiveType(cfg.HubView().HiveType) {
		return false
	}
	return strings.TrimSpace(cfg.HubView().URL) == "" || strings.TrimSpace(cfg.HiveID) == ""
}

// askServedBy is the plain-language state for hub mode, so the settings view
// can say who answers and that this hive holds no key.
func askServedBy(st config.AskSettings, problem string) string {
	if st.Enabled && problem == "" && st.Mode == config.AskModeHub {
		return "served by your hub relay; no key on this hive"
	}
	return ""
}
