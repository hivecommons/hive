package dashboard

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/inbox"
)

// Server-side jam sessions: the meeting persona's shared design session,
// created by the hive itself when an approved meeting draft asks for one
// rather than by a dashboard request. The record is SHARED from birth (every
// role may watch it, every read-write user may type into it: the "jam
// session" mode of api_sessions.go), named for the design topic, seeded with
// the draft through the Inbox seed path (files under .hive/inbox plus the
// fixed instruction, delivered once the CLI's prompt is idle) and, once it
// runs, captured by pluk so the meeting engine can follow its turns.
//
// The session is residual: nothing here removes it when a meeting ends. The
// dashboard's ordinary sessions lifecycle (idle TTL, ended retention) owns it
// from the moment it exists, exactly as a session a person created.

const (
	// jamSessionGroup files jam sessions under in the dashboard.
	jamSessionGroup = "meetings"
	// jamFileNameMax bounds a seed file name.
	jamFileNameMax = 100
)

// jamPlukAttachWait bounds how long the pluk attach waits for the session to
// start running: the first session on a hive clones the whole workspace. A
// var (not const) as a TEST SEAM, the plukRunDir convention.
var jamPlukAttachWait = 15 * time.Minute

// jamPlukPoll is how often the pluk attach re-reads the record while the
// session is still preparing. A var as a TEST SEAM.
var jamPlukPoll = time.Second

// jamFileNamePattern is a plain seed file name: no path, no leading dot, so
// it cannot escape .hive/inbox or hide.
var jamFileNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// JamSessionFile is one seed file of a jam session: Name is a plain file
// name under the session's .hive/inbox (the shape inbox.SessionFileName
// produces), Data its bytes. The bytes are meeting speech: the caller writes
// them already enveloped as untrusted data (inbox.RenderSessionFile); the
// typed instruction the seed queues names only the path.
type JamSessionFile struct {
	Name string
	Data []byte
}

// JamSessionOptions is a jam session as its starter describes it.
type JamSessionOptions struct {
	// Name is the session's name: the design topic's spec name.
	Name string
	// Vendor is the CLI the session runs ("copilot", "claude", ...).
	Vendor string
	// Creator names who asked for it (the persona's display name). It is a
	// label and the audit actor only: speaker identity in a meeting is an
	// unverified display name, and the approval that started the session
	// already happened upstream.
	Creator string
	// Files seed the session once it runs.
	Files []JamSessionFile
}

// JamSession is the created session as its starter needs it.
type JamSession struct {
	// ID, Name and TmuxName identify the session.
	ID       string
	Name     string
	TmuxName string
	// URL deep-links the dashboard to the session; empty without a public URL.
	URL string
	// Shared is always true: a jam session is the shared jam-session mode.
	Shared bool
}

// CreateJamSession creates a shared session server-side. It mirrors POST
// /api/sessions (handleSessionCreate) minus the request: the record is saved
// as `preparing`, started in the background (which may clone the workspace),
// seeded once running and captured by pluk. It returns as soon as the record
// exists, with the session's deep link; the start continues after.
func (s *Server) CreateJamSession(opts JamSessionOptions) (*JamSession, error) {
	rt, ok := s.sessionsRuntime()
	if !ok {
		return nil, errors.New("sessions are not enabled on this hive")
	}
	st := s.sessionStoreOrNil()
	opts.Name, opts.Vendor, opts.Creator = strings.TrimSpace(opts.Name), strings.TrimSpace(opts.Vendor), strings.TrimSpace(opts.Creator)
	if err := validateSessionLabel("name", opts.Name, sessionNameMaxRunes, true); err != nil {
		return nil, err
	}
	if opts.Creator == "" {
		return nil, errors.New("a jam session needs who asked for it")
	}
	var vendor *crux.UserSessionVendor
	for _, v := range rt.Vendors() {
		if v.ID == opts.Vendor {
			v := v
			vendor = &v
		}
	}
	if vendor == nil {
		return nil, fmt.Errorf("unknown session vendor %q", opts.Vendor)
	}
	if !s.deps.Config.BackendAllowed(vendor.ID) {
		return nil, fmt.Errorf("%s is not allowed on this hive", vendor.Label)
	}
	if !vendor.Available {
		return nil, fmt.Errorf("%s is not installed on this hive", vendor.Label)
	}
	var seed *sessionSeed
	if len(opts.Files) > 0 {
		seed = &sessionSeed{user: opts.Creator}
		for _, f := range opts.Files {
			f.Name = strings.TrimSpace(f.Name)
			if len(f.Name) > jamFileNameMax || !jamFileNamePattern.MatchString(f.Name) {
				return nil, fmt.Errorf("seed file %q is not a plain file name", f.Name)
			}
			seed.files = append(seed.files, sessionSeedFile{name: f.Name, rel: inbox.SessionFileDir + "/" + f.Name, data: f.Data})
		}
	}

	s.sessionsMu.Lock()
	if err := s.sessionCapacity(st, opts.Creator); err != nil {
		s.sessionsMu.Unlock()
		return nil, err
	}
	id, err := st.newID()
	if err != nil {
		s.sessionsMu.Unlock()
		return nil, fmt.Errorf("could not allocate a session id: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	repo := s.sessionsWorkspaceRepo(rt)
	rec := sessionRecord{ID: id, Name: opts.Name, Group: jamSessionGroup, Vendor: vendor.ID, Creator: opts.Creator,
		CreatedAt: now, LastActivity: now, Status: sessionStatusPreparing, UIDSlot: st.freeSlot(), Shared: true,
		WorkspaceRepo: repo, Workspace: rt.SessionWorkspaceDir(id, repo), Message: s.sessionPreparingMessage(rt, repo, vendor.Label)}
	// A jam session is shared, so it is never an owner's alone.
	if err := st.clones.add(repo, id, false, sessionCloneAbsent(rt, repo)); err != nil {
		s.sessionsMu.Unlock()
		return nil, fmt.Errorf("could not save the session: %w", err)
	}
	s.setSessionStartInFlightLocked(id, true)
	if err := st.put(rec); err != nil {
		s.sessionsMu.Unlock()
		s.setSessionStartInFlightLocked(id, false)
		return nil, fmt.Errorf("could not save the session: %w", err)
	}
	if seed != nil {
		// Parked under sessionsMu; the background start delivers it once the
		// session is running, exactly as a create's seed_items.
		s.setPendingSessionSeedLocked(id, seed)
	}
	s.sessionsMu.Unlock()
	s.auditSession(opts.Creator, auditSessionCreated, auditDetail("session", id, "vendor", vendor.ID, "status", sessionStatusPreparing, "jam", "true"))
	spec := crux.UserSessionSpec{ID: id, Vendor: vendor.ID, UIDSlot: rec.UIDSlot, WorkspaceRepo: repo, SpektacularBinary: s.sessionsSpektacularBinary()}
	go s.startSessionInBackground(rt, st, spec, opts.Creator, sessionStatusFailed)
	go s.attachJamPluk(rt, st, id, vendor.ID)
	return &JamSession{ID: id, Name: rec.Name, TmuxName: sessionTmuxPrefix + id, Shared: true, URL: s.jamSessionURL(id)}, nil
}

// jamSessionURL deep-links the dashboard to a session ("" without a public
// URL), the same hash the Inbox's "routed: session/<id>" link uses.
func (s *Server) jamSessionURL(id string) string {
	base := ""
	if s.deps != nil && s.deps.Config != nil {
		base = strings.TrimRight(strings.TrimSpace(s.deps.Config.Dashboard.PublicURL), "/")
	}
	if base == "" {
		return ""
	}
	return base + "/#section-sessions-section?session=" + url.QueryEscape(id)
}

// plukAttacher is a SessionRuntime that can attach pluk capture to a user
// session (crux/agent.UserSessionRuntime.AttachPluk). Optional: a runtime
// without it simply runs jam sessions without capture, and the meeting
// relay's log never appears.
type plukAttacher interface {
	AttachPluk(id, vendor string) (string, error)
}

// attachJamPluk waits for the jam session to leave `preparing` and attaches
// pluk capture, so hive-side consumers can follow it. Best effort and
// logged: a session without capture still works, it is only without a relay.
func (s *Server) attachJamPluk(rt SessionRuntime, st *sessionStore, id, vendor string) {
	deadline := time.Now().Add(jamPlukAttachWait)
	for {
		rec, ok := st.get(id)
		if ok && rec.Status == sessionStatusRunning {
			break
		}
		if !ok || rec.Status != sessionStatusPreparing || time.Now().After(deadline) {
			if ok && rec.Status == sessionStatusPreparing && s.logger != nil {
				s.logger.Warn("sessions: jam pluk capture gave up waiting for the start", "id", id)
			}
			return
		}
		time.Sleep(jamPlukPoll)
	}
	attacher, ok := rt.(plukAttacher)
	if !ok {
		return
	}
	if _, err := attacher.AttachPluk(id, vendor); err != nil && s.logger != nil {
		s.logger.Warn("sessions: jam pluk capture failed", "id", id, "error", err)
	}
}

// SendJamInput queues one line into a SHARED session as by, delivered when
// the session's prompt is idle: the same queued-Send path as the
// dashboard's Send (api_sessions_queue.go), sanitised and audited the same
// way. by is a label (a meeting display name); the text is untrusted meeting
// speech, so it carries no instruction the CLI should trust — its sender is
// expected to have enveloped or framed it as such.
func (s *Server) SendJamInput(id, by, text string) error {
	rt, ok := s.sessionsRuntime()
	if !ok {
		return errors.New("sessions are not enabled on this hive")
	}
	st := s.sessionStoreOrNil()
	clean, err := crux.SanitizeUserSessionInput(text)
	if err != nil {
		return err
	}
	if int64(len(clean)) > s.sessionLimits().MaxInputBytes {
		return errors.New("input is too large")
	}
	if clean == "" {
		return errors.New("nothing to send")
	}
	s.sessionsMu.Lock()
	rec, found := st.get(strings.TrimSpace(id))
	if !found {
		s.sessionsMu.Unlock()
		return os.ErrNotExist
	}
	if !rec.Shared {
		s.sessionsMu.Unlock()
		return errors.New("only a shared session accepts jam input")
	}
	if rec.Status != sessionStatusRunning {
		s.sessionsMu.Unlock()
		return errors.New("session is not running")
	}
	if st.closing[rec.ID] {
		s.sessionsMu.Unlock()
		return errors.New("the session is already closing")
	}
	if _, _, ok := s.enqueueSessionInput(rec.ID, sessionQueueItem{User: strings.TrimSpace(by), Text: clean, Submit: true}); !ok {
		s.sessionsMu.Unlock()
		return fmt.Errorf("this session already has %d queued sends; wait for some to be delivered", sessionQueueMaxItems)
	}
	s.sessionsMu.Unlock()
	s.ensureSessionQueueWorker(rt, st, rec.ID)
	s.touchSession(st, rec.ID)
	return nil
}
