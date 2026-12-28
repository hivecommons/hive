package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	spoke "github.com/hivecommons/hive/pkg/hub/spoke"
)

// Settings write guard (hivecommons/hive#27678).
//
// The Settings page showed "Configuration saved" whenever every request
// answered 2xx, and most settings handlers answered 2xx whether or not the
// write reached the file the hive boots from: a failed save was logged and
// the in-memory value was returned. A save refused because another instance
// rewrote the config file during a rolling restart was therefore reported as
// saved, and the reload that followed put the old value back.
//
// This guard sits in front of every settings write route and makes the answer
// honest, without each of the ~100 handlers having to do it:
//
//   - before the handler runs, a write is refused when this instance is
//     shutting down, when another hive instance is running against the same
//     data directory, or when the config file was changed on disk by someone
//     else. Nothing is changed in memory in those cases;
//   - after the handler runs, a 2xx answer is replaced by an error when the
//     save it made failed, or when the file the next boot reads does not hold
//     what was just written. The config is then re-read from disk, so the
//     next read shows what is stored, not what was asked for;
//   - request fields the handler's body type does not know are reported in a
//     response header, so the page can say which setting was not applied.
const (
	// settingsSavedHeader says what the write did to the persisted config:
	// settingsSavedDurable when a save was made and read back from the boot
	// source, settingsSavedUnverified when the handler made no save of the
	// main config that the guard could check (nothing to save, or a write
	// to another file).
	settingsSavedHeader     = "X-Hive-Settings-Saved"
	settingsSavedDurable    = "durable"
	settingsSavedUnverified = "unverified"
	// settingsUnappliedHeader lists, comma separated, the request fields the
	// handler does not know and therefore did not apply.
	settingsUnappliedHeader = "X-Hive-Settings-Unapplied"

	settingsCodeRestarting    = "hive_restarting"
	settingsCodeChangedOnDisk = "settings_changed_on_disk"
	settingsCodeNotSaved      = "settings_not_saved"

	settingsRestartingMessage = "The hive is restarting. Changes cannot be saved right now."
	settingsUpgradingMessage  = "The hive is being upgraded and is about to restart. Changes cannot be saved right now."

	// settingsUpgradeBlockMax bounds how long an upgrade that is in progress
	// keeps Settings read-only. An upgrade that has not restarted the hive
	// by then has stalled (image still building, a roll that never came),
	// and a stalled upgrade must not lock the operator out of Settings.
	settingsUpgradeBlockMax = 15 * time.Minute

	settingsWritePathPrefix = "/api/config/"
	settingsHiveIDPath      = "/api/hive-id"
)

// settingsWritePaths are the settings that are saved outside /api/config/:
// the workflow editors, the task workflow runner, and the meetings, inbox
// and pull request notice settings. The page's save helper (config-save.js,
// SETTINGS_WRITE_PATHS) carries the same list.
var settingsWritePaths = []string{
	"/api/workflows",
	"/api/task-workflows",
	"/api/meetings/settings",
	"/api/inbox/settings",
	"/api/notifications/pr-events",
	"/api/notifications/pr-prefs",
}

// settingsActionRoutes sit under a settings path and are not settings
// writes: they compile, preview, import or run something. A workflow
// dispatch, a task workflow run and its cancel, rerun, resume and step
// approval, and the token-authenticated run hooks must never be refused
// because the hive is about to restart, nor have their answer replaced: a
// caller that retries would start the run twice. The page's helper
// (config-save.js, SETTINGS_ACTION_ROUTES) carries the same patterns.
var settingsActionRoutes = []*regexp.Regexp{
	regexp.MustCompile(`^/api/workflows/(compile|simulate|yaml|dispatch|import|ingest(/.*)?)$`),
	regexp.MustCompile(`^/api/workflows/[^/]+/[^/]+/simulate$`),
	regexp.MustCompile(`^/api/task-workflows/validate$`),
	regexp.MustCompile(`^/api/task-workflows/hooks/`),
	regexp.MustCompile(`^/api/task-workflows/[^/]+/runs(/.*)?$`),
}

func isSettingsAction(path string) bool {
	for _, re := range settingsActionRoutes {
		if re.MatchString(path) {
			return true
		}
	}
	return false
}

// settingsWriteState is what one guarded request learns while it is served.
type settingsWriteState struct {
	// goroutine is the goroutine serving the request. A handler saves on
	// its own goroutine, so a save made on it belongs to this request and a
	// save made anywhere else (another request, a background persist) does
	// not.
	goroutine uint64

	mu      sync.Mutex
	saves   int
	saveErr error
	unknown []string
}

func (st *settingsWriteState) noteSave(err error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.saves++
	if err != nil && st.saveErr == nil {
		st.saveErr = err
	}
}

func (st *settingsWriteState) noteUnknown(fields []string) {
	if len(fields) == 0 {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.unknown = append(st.unknown, fields...)
}

func (st *settingsWriteState) snapshot() (saves int, saveErr error, unknown []string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.saves, st.saveErr, append([]string(nil), st.unknown...)
}

type settingsWriteStateKey struct{}

func settingsWriteStateFrom(ctx context.Context) *settingsWriteState {
	st, _ := ctx.Value(settingsWriteStateKey{}).(*settingsWriteState)
	return st
}

// settingsWriteRuntime is the guard's per-server state: the guarded requests
// being served right now. A config save is recorded against the request
// whose goroutine made it (noteSettingsSave). No lock is held across a
// handler, so a handler that calls another settings route in-process cannot
// deadlock.
type settingsWriteRuntime struct {
	mu     sync.Mutex
	active map[*settingsWriteState]struct{}
	// upgradeSeenAt is when this process first saw the upgrade that is
	// blocking saves; zero while none is.
	upgradeSeenAt time.Time
	// upgradeSeenKey names that upgrade (target and start), so the bound
	// starts again when another one begins.
	upgradeSeenKey string
}

func (rt *settingsWriteRuntime) begin(st *settingsWriteState) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.active == nil {
		rt.active = map[*settingsWriteState]struct{}{}
	}
	rt.active[st] = struct{}{}
}

func (rt *settingsWriteRuntime) end(st *settingsWriteState) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	delete(rt.active, st)
}

func (rt *settingsWriteRuntime) inFlight() []*settingsWriteState {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	out := make([]*settingsWriteState, 0, len(rt.active))
	for st := range rt.active {
		out = append(out, st)
	}
	return out
}

// settingsWriteRuntimeInit guards the first-use allocation below.
var settingsWriteRuntimeInit sync.Mutex

// settingsWriteRuntime returns the guard's state, which lives with the
// dependencies and is made on first use; nil before RegisterAPI.
func (s *Server) settingsWriteRuntime() *settingsWriteRuntime {
	if s == nil || s.deps == nil {
		return nil
	}
	settingsWriteRuntimeInit.Lock()
	defer settingsWriteRuntimeInit.Unlock()
	if s.deps.settingsWrite == nil {
		s.deps.settingsWrite = &settingsWriteRuntime{}
	}
	return s.deps.settingsWrite
}

// noteSettingsSave records the outcome of a config save against the guarded
// request that made it, and returns err unchanged. saveConfigWith passes
// every save a handler makes through it. The request is found by goroutine:
// a save that failed in some other request, or in a background persist,
// must not turn this request's answer into "not saved".
func (s *Server) noteSettingsSave(err error) error {
	if rt := s.settingsWriteRuntime(); rt != nil {
		me := currentGoroutineID()
		for _, st := range rt.inFlight() {
			if st.goroutine == me {
				st.noteSave(err)
			}
		}
	}
	return err
}

const goroutineStackPrefix = "goroutine "

// currentGoroutineID reads the running goroutine's id from the first line of
// its stack ("goroutine 123 [running]:"). Zero when it cannot be read, which
// matches no request.
func currentGoroutineID() uint64 {
	var buf [64]byte
	line := string(buf[:runtime.Stack(buf[:], false)])
	line = strings.TrimPrefix(line, goroutineStackPrefix)
	if end := strings.IndexByte(line, ' '); end > 0 {
		if id, err := strconv.ParseUint(line[:end], 10, 64); err == nil {
			return id
		}
	}
	return 0
}

// decodeSettingsBody is decodeBody's decode step. For a settings write it
// also notes the fields v's type does not know, which encoding/json decodes
// away silently, for the guard to report. What is decoded, and the error for
// a body that does not decode, are the same either way.
func decodeSettingsBody(r *http.Request, v interface{}, dec *json.Decoder) error {
	st := settingsWriteStateFrom(r.Context())
	if st == nil {
		return dec.Decode(v)
	}
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return err
	}
	st.noteUnknown(unknownJSONFields(raw, reflect.TypeOf(v)))
	return nil
}

// noteUnknownSettingsFields is for a handler that keeps the raw body and
// decodes it itself: it notes, for the guard to report, the fields of raw
// that v's type does not know. A no-op outside a settings write.
func noteUnknownSettingsFields(r *http.Request, raw []byte, v interface{}) {
	if st := settingsWriteStateFrom(r.Context()); st != nil {
		st.noteUnknown(unknownJSONFields(raw, reflect.TypeOf(v)))
	}
}

// SetReloadConfigFromDiskFunc sets the callback the guard uses to replace the
// in-memory config with what is on disk after a save that did not land.
func (s *Server) SetReloadConfigFromDiskFunc(fn func() error) {
	if s.deps != nil {
		s.deps.ReloadConfigFromDiskFunc = fn
	}
}

// isSettingsWrite reports whether r changes a setting: any non-read method
// under /api/config/, the hive id, and the settings saved elsewhere
// (settingsWritePaths).
func isSettingsWrite(r *http.Request) bool {
	switch r.Method {
	case http.MethodPut, http.MethodPatch, http.MethodPost, http.MethodDelete:
	default:
		return false
	}
	path := r.URL.Path
	if isSettingsAction(path) {
		return false
	}
	if strings.HasPrefix(path, settingsWritePathPrefix) || path == settingsHiveIDPath {
		return true
	}
	for _, p := range settingsWritePaths {
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}

// settingsWriteStatus is the "settings_write" block of GET
// /api/config/governor: whether a settings save can be accepted right now,
// and if not, why. The Settings page shows Message at its top and disables
// Save while Writable is false.
type settingsWriteStatus struct {
	Writable bool   `json:"writable"`
	Code     string `json:"code,omitempty"`
	Message  string `json:"message,omitempty"`
	// ReadOnly lists settings whose value is fixed outside the dashboard
	// (an environment variable), with the reason, so the page can show the
	// control as read-only instead of accepting an edit that the next load
	// would undo.
	ReadOnly []settingsReadOnly `json:"read_only"`
}

// settingsReadOnly names one control by the section and key the Settings
// page saves it under.
type settingsReadOnly struct {
	Section string `json:"section"`
	Key     string `json:"key"`
	Reason  string `json:"reason"`
}

// settingsWriteBlock is why a settings write cannot be accepted.
type settingsWriteBlock struct {
	status  int
	code    string
	message string
}

// settingsWriteBlocked returns why this instance must not accept a settings
// write, or nil when it may.
func (s *Server) settingsWriteBlocked() *settingsWriteBlock {
	s.servingMu.RLock()
	shuttingDown := s.shuttingDown
	s.servingMu.RUnlock()
	if shuttingDown {
		return &settingsWriteBlock{http.StatusServiceUnavailable, settingsCodeRestarting, settingsRestartingMessage}
	}
	if s.upgradeBlocksSettingsNow(time.Now()) {
		return &settingsWriteBlock{http.StatusServiceUnavailable, settingsCodeRestarting, settingsUpgradingMessage}
	}
	if s.audit != nil {
		if peer, alive := s.audit.otherInstance(time.Now()); alive {
			if s.logger != nil {
				s.logger.Info("settings write not accepted: another hive instance is running against the same data directory", "instance", peer)
			}
			return &settingsWriteBlock{http.StatusServiceUnavailable, settingsCodeRestarting, settingsRestartingMessage}
		}
	}
	if s.deps != nil && s.deps.Config != nil {
		if path, changed := s.deps.Config.ChangedOnDisk(); changed {
			s.reloadConfigFromDisk("settings write refused: " + filepath.Base(path) + " changed on disk")
			return &settingsWriteBlock{http.StatusConflict, settingsCodeChangedOnDisk,
				"Not saved: the settings file was changed outside this hive instance since it was last read. The settings are being read again; reopen Settings and retry."}
		}
	}
	return nil
}

// upgradeBlocksSettings reports whether the upgrade the dashboard is already
// showing (an announced roll, a drain, an image being pulled, a restart) is
// far enough along that a settings save may be lost to the restart: the
// replacement instance can read the config before the save lands. It is the
// only way a running instance learns of a replacement that has not started
// yet. An upgrade older than settingsUpgradeBlockMax no longer blocks.
func upgradeBlocksSettings(p *spoke.UpgradeProgress, now time.Time) bool {
	if p == nil {
		return false
	}
	switch p.State {
	case spoke.UpgradeStateDraining, spoke.UpgradeStatePulling, spoke.UpgradeStateRolling:
	default:
		return false
	}
	if started, err := time.Parse(time.RFC3339, p.StartedAt); err == nil && now.Sub(started) > settingsUpgradeBlockMax {
		return false
	}
	return true
}

// upgradeBlocksSettingsNow applies upgradeBlocksSettings to the upgrade the
// dashboard is showing, and bounds it a second way: by how long this process
// has seen that upgrade in progress. An upgrade that carries no start time
// would otherwise block for as long as it is shown.
func (s *Server) upgradeBlocksSettingsNow(now time.Time) bool {
	p := s.upgradeProgress(nil, now)
	blocks := upgradeBlocksSettings(p, now)
	rt := s.settingsWriteRuntime()
	if rt == nil {
		return blocks
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if !blocks {
		rt.upgradeSeenAt, rt.upgradeSeenKey = time.Time{}, ""
		return false
	}
	// The bound runs per upgrade: another upgrade (another target, or
	// another start) gets its own, however long ago the last one was seen.
	key := p.Target + "@" + p.StartedAt
	if rt.upgradeSeenAt.IsZero() || rt.upgradeSeenKey != key {
		rt.upgradeSeenAt, rt.upgradeSeenKey = now, key
	}
	return now.Sub(rt.upgradeSeenAt) <= settingsUpgradeBlockMax
}

// settingsWriteStatus builds the status block for the Settings page.
func (s *Server) settingsWriteStatus() settingsWriteStatus {
	out := settingsWriteStatus{Writable: true, ReadOnly: s.settingsReadOnlyControls()}
	if block := s.settingsWriteBlocked(); block != nil {
		out.Writable = false
		out.Code = block.code
		out.Message = block.message
	}
	return out
}

// settingsReadOnlyControls lists the Settings controls whose value an
// environment variable re-applies on every config load, so a dashboard edit
// would be undone by the next reload or restart.
func (s *Server) settingsReadOnlyControls() []settingsReadOnly {
	out := []settingsReadOnly{}
	if v := strings.TrimSpace(os.Getenv(config.DiscordRFCChannelIDEnvVar)); v != "" {
		out = append(out, settingsReadOnly{
			Section: "notifications",
			Key:     "discordRfcChannelId",
			Reason:  "Set by the " + config.DiscordRFCChannelIDEnvVar + " environment variable, which is applied again on every config load. Change it in the deployment, not here.",
		})
	}
	return out
}

// reloadConfigFromDisk asks the process to replace the in-memory config with
// what is on disk. Used after a save that did not land, so reads show the
// stored value.
func (s *Server) reloadConfigFromDisk(why string) {
	if s.deps == nil || s.deps.ReloadConfigFromDiskFunc == nil {
		return
	}
	if err := s.deps.ReloadConfigFromDiskFunc(); err != nil && s.logger != nil {
		s.logger.Warn("config could not be re-read from disk", "why", why, "error", err)
	}
}

// guardSettingsWrites wraps next with the settings write guard. Requests
// that are not settings writes pass straight through.
//
// The handler must run on the guard's goroutine, which is how net/http and
// the mux call it. A config save is tied to its request by goroutine
// (noteSettingsSave): a handler that saved from a goroutine it started would
// not have that save checked, and its answer would be marked "unverified"
// rather than "durable". No handler does that today; the test
// TestSettingsSaveFromASpawnedGoroutineIsUnverified pins what happens if
// one ever does.
func (s *Server) guardSettingsWrites(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isSettingsWrite(r) {
			if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, settingsWritePathPrefix) {
				// A settings read is never answered from a cache: the page
				// reads it to show what is stored.
				w.Header().Set("Cache-Control", "no-store")
			}
			next.ServeHTTP(w, r)
			return
		}
		if block := s.settingsWriteBlocked(); block != nil {
			writeSettingsError(w, block.status, block.code, block.message, nil)
			return
		}

		st := &settingsWriteState{goroutine: currentGoroutineID()}
		rec := newSettingsResponseBuffer()
		rt := s.settingsWriteRuntime()
		if rt == nil {
			next.ServeHTTP(w, r)
			return
		}
		rt.begin(st)
		func() {
			defer rt.end(st)
			next.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), settingsWriteStateKey{}, st)))
		}()

		saves, saveErr, unknown := st.snapshot()
		sort.Strings(unknown)
		if rec.succeeded() {
			if saveErr == nil && saves > 0 && s.deps != nil && s.deps.Config != nil {
				saveErr = s.deps.Config.VerifyPersisted()
			}
			if saveErr != nil {
				if s.logger != nil {
					s.logger.Error("settings write answered as not saved: the config did not reach the boot source",
						"method", r.Method, "path", r.URL.Path, "error", saveErr)
				}
				s.reloadConfigFromDisk("settings save did not land")
				status, code := http.StatusInternalServerError, settingsCodeNotSaved
				msg := "Not saved: the change could not be written to the config file the hive starts from (" + saveErr.Error() + "). The stored settings are unchanged."
				if errors.Is(saveErr, config.ErrConfigChangedOnDisk) {
					status, code = http.StatusConflict, settingsCodeChangedOnDisk
					msg = "Not saved: the settings file was changed outside this hive instance while the change was being saved. The settings are being read again; reopen Settings and retry."
				}
				writeSettingsError(w, status, code, msg, unknown)
				return
			}
		}

		header := w.Header()
		for k, vals := range rec.header {
			header[k] = vals
		}
		if rec.succeeded() {
			if saves > 0 {
				header.Set(settingsSavedHeader, settingsSavedDurable)
			} else {
				header.Set(settingsSavedHeader, settingsSavedUnverified)
			}
		}
		if len(unknown) > 0 {
			header.Set(settingsUnappliedHeader, strings.Join(unknown, ","))
		}
		w.WriteHeader(rec.statusCode())
		_, _ = w.Write(rec.body.Bytes()) // the client going away is not an error to report
	})
}

// writeSettingsError answers a refused or failed settings write. The body
// keeps jsonError's shape (ok, error) and adds a machine-readable code.
func writeSettingsError(w http.ResponseWriter, status int, code, msg string, unknown []string) {
	w.Header().Set("Content-Type", "application/json")
	if len(unknown) > 0 {
		w.Header().Set(settingsUnappliedHeader, strings.Join(unknown, ","))
	}
	w.WriteHeader(status)
	body := map[string]interface{}{"ok": false, "error": msg, "code": code}
	if err := json.NewEncoder(w).Encode(body); err != nil {
		logEncodeFailure("settings write error encode failed", err)
	}
}

// settingsResponseBuffer holds a handler's answer until the guard has checked
// that the save behind it landed.
type settingsResponseBuffer struct {
	header http.Header
	body   bytes.Buffer
	status int
}

func newSettingsResponseBuffer() *settingsResponseBuffer {
	return &settingsResponseBuffer{header: http.Header{}}
}

func (b *settingsResponseBuffer) Header() http.Header { return b.header }

func (b *settingsResponseBuffer) WriteHeader(status int) {
	if b.status == 0 {
		b.status = status
	}
}

func (b *settingsResponseBuffer) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	return b.body.Write(p)
}

func (b *settingsResponseBuffer) statusCode() int {
	if b.status == 0 {
		return http.StatusOK
	}
	return b.status
}

func (b *settingsResponseBuffer) succeeded() bool {
	code := b.statusCode()
	return code >= http.StatusOK && code < http.StatusMultipleChoices
}

// otherInstance reports whether another hive process is running against the
// same data directory, from the audit writer lease (audit_writer_lease.go):
// a fresh lease held by someone else, or a fresh spill file that is not this
// process's own. Both are kept fresh by a live process every
// auditLeaseRenewInterval and judged over auditLeaseTTL, which is sized for
// the NFS attribute cache. A log with no path (no data directory) has no
// peers.
func (a *AuditLog) otherInstance(now time.Time) (id string, alive bool) {
	if a == nil {
		return "", false
	}
	a.mu.Lock()
	logPath, me := a.logPath, a.writerID
	a.mu.Unlock()
	if logPath == "" {
		return "", false
	}
	if cur, ok := readAuditLease(auditLeasePath(logPath)); ok && cur.Holder != me && now.Sub(cur.Renewed) < auditLeaseTTL {
		return cur.Holder, true
	}
	matches, err := filepath.Glob(auditSpillGlob(logPath))
	if err != nil {
		return "", false
	}
	mine := auditSpillPath(logPath, me)
	for _, m := range matches {
		if m == mine {
			continue
		}
		if fi, err := os.Stat(m); err == nil && now.Sub(fi.ModTime()) < auditLeaseTTL {
			return filepath.Base(m), true
		}
	}
	return "", false
}

var (
	jsonUnmarshalerType = reflect.TypeOf((*json.Unmarshaler)(nil)).Elem()
	rawMessageType      = reflect.TypeOf(json.RawMessage(nil))
)

// unknownJSONFields returns the dotted paths of the object keys in data that
// the Go type target would silently drop when decoded with encoding/json.
// Types that decode themselves (json.Unmarshaler, json.RawMessage) and
// interface values accept anything and are not descended into.
func unknownJSONFields(data []byte, target reflect.Type) []string {
	var doc interface{}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil
	}
	var out []string
	walkUnknownJSON(doc, target, "", &out)
	return out
}

func walkUnknownJSON(doc interface{}, t reflect.Type, path string, out *[]string) {
	if t == nil || doc == nil {
		return
	}
	for t.Kind() == reflect.Pointer {
		if t.Implements(jsonUnmarshalerType) {
			return
		}
		t = t.Elem()
	}
	if t == rawMessageType || t.Implements(jsonUnmarshalerType) || reflect.PointerTo(t).Implements(jsonUnmarshalerType) {
		return
	}
	switch t.Kind() {
	case reflect.Struct:
		obj, ok := doc.(map[string]interface{})
		if !ok {
			return
		}
		fields := jsonStructFields(t)
		for key, val := range obj {
			ft, known := fields[strings.ToLower(key)]
			if !known {
				*out = append(*out, joinJSONPath(path, key))
				continue
			}
			walkUnknownJSON(val, ft, joinJSONPath(path, key), out)
		}
	case reflect.Map:
		obj, ok := doc.(map[string]interface{})
		if !ok {
			return
		}
		for key, val := range obj {
			walkUnknownJSON(val, t.Elem(), joinJSONPath(path, key), out)
		}
	case reflect.Slice, reflect.Array:
		list, ok := doc.([]interface{})
		if !ok {
			return
		}
		for _, val := range list {
			walkUnknownJSON(val, t.Elem(), path, out)
		}
	}
}

func joinJSONPath(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// jsonStructFields maps the lower-cased JSON name of every field
// encoding/json would fill in t to its type, including the fields of
// embedded structs. Matching is case-insensitive, as encoding/json's is.
func jsonStructFields(t reflect.Type) map[string]reflect.Type {
	out := map[string]reflect.Type{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		name, _, _ := strings.Cut(tag, ",")
		if name == "-" && !strings.Contains(tag, ",") {
			continue
		}
		if f.Anonymous && name == "" {
			et := f.Type
			for et.Kind() == reflect.Pointer {
				et = et.Elem()
			}
			if et.Kind() == reflect.Struct {
				for k, v := range jsonStructFields(et) {
					if _, taken := out[k]; !taken {
						out[k] = v
					}
				}
				continue
			}
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		out[strings.ToLower(name)] = f.Type
	}
	return out
}
