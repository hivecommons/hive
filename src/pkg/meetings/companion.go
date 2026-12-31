package meetings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Desktop companion meetings (hivecommons/hive#18596, quorum
// docs/contract.md "Companion audio"). A desktop app on a person's own
// computer captures their meeting client's audio (channel "call") and their
// microphone ("mic") after they accepted the companion consent prompt, and
// hive relays the PCM to Quorum. Nothing joins the meeting itself. Betty's
// chat lines go to an outbox the companion window reads.

const (
	// CompanionConsentVersion names the consent notice the companion shows
	// before every capture; a start must acknowledge exactly this version.
	// Bump it whenever CompanionConsentText changes.
	CompanionConsentVersion = "companion-2026-11-16"
	// CompanionConsentText is the notice the companion shows (and offers to
	// copy into the meeting chat) before it captures anything.
	CompanionConsentText = "Betty, the hive's meeting assistant, will listen to this call through your own meeting app and microphone. " +
		"The audio goes only to your hive, which transcribes it, takes notes and answers questions. " +
		"The other participants are not told by the meeting app: tell them before you start, and only continue if everyone agrees. " +
		"Recording consent laws differ by place."
	// CompanionConsentRecordingFixture is the meetings.companion_consent
	// value that selects the recording-fixture variant of the companion
	// consent notice (hivecommons/hive#25783): a hive whose companion
	// sessions may be kept as audio fixtures serves that variant's notice
	// instead of the default one.
	CompanionConsentRecordingFixture = "recording-fixture"
	// CompanionRecordingConsentVersion names the recording-fixture variant of
	// the consent notice; a start on a hive that selected the variant must
	// acknowledge exactly this version. Bump it whenever
	// CompanionRecordingConsentText changes.
	CompanionRecordingConsentVersion = "companion-recording-2026-12-21"
	// CompanionRecordingConsentText is the notice the companion shows before
	// every capture on a hive that selected the recording-fixture variant: the
	// default listening notice plus recording retention and fixture use, the
	// promise quorum's fixture consent template makes (each speaker consents
	// to the recording being used under CC BY 4.0 as a test fixture, with
	// their name removed).
	CompanionRecordingConsentText = "Betty, the hive's meeting assistant, will listen to this call through your own meeting app and microphone. " +
		"The audio goes only to your hive, which transcribes it, takes notes and answers questions. " +
		"The other participants are not told by the meeting app: tell them before you start, and only continue if everyone agrees. " +
		"This call's audio may also be kept after the call and reused, with names removed, as a test fixture under CC BY 4.0. " +
		"Recording consent laws differ by place."
	// CompanionChannelCall is the meeting client's audio (everyone else).
	CompanionChannelCall = "call"
	// CompanionChannelMic is the person's own microphone.
	CompanionChannelMic = "mic"
	// CompanionSampleRate is the PCM rate the companion sends (16-bit mono).
	CompanionSampleRate = 16000
	// CompanionMaxChunkBytes is the largest audio chunk hive accepts; it
	// matches Quorum's QUORUM_COMPANION_MAX_CHUNK_BYTES default (4 s).
	CompanionMaxChunkBytes = 131072
	// CompanionSegmentMaxChars is the longest text one companion text
	// segment may carry; it matches Quorum's COMPANION_SEGMENT_MAX_CHARS
	// (a 20 s utterance is a few hundred), so hive refuses locally what
	// Quorum would refuse anyway.
	CompanionSegmentMaxChars = 2000
	// CompanionSpeechPlayed and CompanionSpeechFailed are the two outcomes
	// the companion reports for a spoken clip (quorum docs/contract.md,
	// "Companion audio", steps 4-5): it played the clip into the call, or
	// it could not and names why. Only a played report is success, so
	// hive's spoken-else-chat fallback applies to every other outcome.
	CompanionSpeechPlayed = "played"
	CompanionSpeechFailed = "failed"
	// CompanionSpeechReasonMaxChars is the longest reason kept from a
	// speech report; it matches Quorum's SPEECH_REASON_MAX_CHARS, so hive
	// truncates locally exactly where Quorum would.
	CompanionSpeechReasonMaxChars = 200
	// companionTitleMax bounds a companion meeting title.
	companionTitleMax = 200
	// companionNameMax bounds the app and host names.
	companionNameMax = 100
	// maxCompanionReplyBytes bounds one outbox response from Quorum.
	maxCompanionReplyBytes = 1 << 20
	// CompanionDisclosureText is said once, before Betty's first spoken
	// line, in a companion meeting the person allowed her to speak in: her
	// voice comes out of their own microphone, so the room is told it is
	// an AI assistant speaking.
	CompanionDisclosureText = "Quick note before I answer: you are hearing an AI assistant, speaking through this person's microphone."
	// ReplyTriggerDisclosure is the trigger recorded for that line.
	ReplyTriggerDisclosure = "disclosure"
)

// CompanionInfo is what hive records about a companion meeting's consent.
type CompanionInfo struct {
	// App is the meeting app the companion captured ("zoom", "teams", ...).
	App            string    `json:"app,omitempty"`
	ConsentVersion string    `json:"consent_version"`
	AttestedBy     string    `json:"attested_by"`
	AttestedAt     time.Time `json:"attested_at"`
	// SpeechAllowed is the person's opt-in, for this meeting only, to let
	// Betty speak through their microphone (hivecommons/hive#20615). It is
	// never kept as a default for later meetings.
	SpeechAllowed bool `json:"speech_allowed,omitempty"`
	// DisclosedAt is when the spoken AI disclosure was said; nil until
	// her first spoken line.
	DisclosedAt *time.Time `json:"disclosed_at,omitempty"`
}

// CompanionStart starts a companion meeting.
type CompanionStart struct {
	Title    string
	App      string
	HostName string
	// ConsentVersion must equal the version of the consent notice the hive
	// serves (CompanionConsentNotice) and Attested must be true: the person
	// confirmed the participants were told.
	ConsentVersion string
	Attested       bool
	// SpeechAllowed lets Betty speak in this meeting through the person's
	// microphone (off by default). The meeting voice setting and
	// meetings.voice_on_address still decide whether a reply is spoken.
	SpeechAllowed bool
	// User is the hive user starting it (the meeting's InvitedBy).
	User string
}

// CompanionChunk is Quorum's answer to one audio chunk.
type CompanionChunk struct {
	Seq       int  `json:"seq"`
	Duplicate bool `json:"duplicate"`
}

// CompanionTextSegment is one transcribed utterance the companion sends in
// place of the audio chunk it was cut from (QUORUM_COMPANION_TEXT_SEGMENTS,
// hivecommons/quorum#176): the person chose "Transcribe on this computer
// and send text, not audio", so no PCM is uploaded. Times are in
// milliseconds on the channel's audio clock, the same clock the audio
// chunks advance, and the text is the transcription as the companion's
// local model produced it, relayed unchanged.
type CompanionTextSegment struct {
	StartMS int64 `json:"start_ms"`
	EndMS   int64 `json:"end_ms"`
	// SpeechEndMS is where the last speech ended, when the companion
	// reports it (optional, for turn-taking timing).
	SpeechEndMS *int64 `json:"speech_end_ms,omitempty"`
	Text        string `json:"text"`
}

// validate mirrors Quorum's parseTextSegment: a segment Quorum would refuse
// never leaves hive.
func (s CompanionTextSegment) validate() error {
	if s.StartMS < 0 || s.EndMS < s.StartMS {
		return fmt.Errorf("%w: start_ms must be >= 0 and end_ms >= start_ms", ErrInvalidRequest)
	}
	if s.SpeechEndMS != nil && *s.SpeechEndMS < 0 {
		return fmt.Errorf("%w: speech_end_ms must be >= 0", ErrInvalidRequest)
	}
	if s.Text == "" || len(s.Text) > CompanionSegmentMaxChars {
		return fmt.Errorf("%w: text is required, at most %d characters", ErrInvalidRequest, CompanionSegmentMaxChars)
	}
	return nil
}

// CompanionLine is one line for the companion window.
type CompanionLine struct {
	Seq  int64  `json:"seq"`
	Text string `json:"text"`
	At   string `json:"at"`
}

// CompanionSpeech is the spoken line Quorum synthesized for the companion
// window to play on the host's own computer (contract "Companion audio",
// Spoken replies). Audio is the base64 WAV clip and DurationMS its length in
// whole milliseconds. hive relays it unchanged; it never decodes or plays it.
type CompanionSpeech struct {
	ID         int64  `json:"id"`
	Text       string `json:"text"`
	Audio      string `json:"audio"`
	DurationMS int64  `json:"duration_ms"`
}

// CompanionReplies is what the companion window polls: Betty's lines after
// a cursor and the meeting's state (so the window notices a "betty leave").
// Tone asks the window to play the listening chime now (say.tone; Quorum
// sets it once per tone and only while the window is polling). Speech is a
// clip waiting to be played and CancelSpeech the id of one to stop now
// (barge-in); both are passed through exactly as Quorum sent them and are
// absent when it sent neither.
type CompanionReplies struct {
	Lines        []CompanionLine  `json:"lines"`
	NextSeq      int64            `json:"next_seq"`
	State        State            `json:"state"`
	Tone         bool             `json:"tone"`
	Speech       *CompanionSpeech `json:"speech,omitempty"`
	CancelSpeech *int64           `json:"cancel_speech,omitempty"`
}

// CompanionPage is Quorum's /companion/outbox answer: the lines after a
// cursor, the next cursor, whether a listening tone is waiting, and the
// spoken clip or cancellation waiting for the window, if any.
type CompanionPage struct {
	Lines        []CompanionLine  `json:"lines"`
	NextSeq      int64            `json:"next_seq"`
	Tone         bool             `json:"tone"`
	Speech       *CompanionSpeech `json:"speech,omitempty"`
	CancelSpeech *int64           `json:"cancel_speech,omitempty"`
}

// CompanionSpeechReport is Quorum's /companion/speech answer: Accepted is
// false for an id that is not the clip in progress (already settled, timed
// out or never fetched), which is not an error — the report simply matched
// nothing left to settle.
type CompanionSpeechReport struct {
	ID       int64 `json:"id"`
	Accepted bool  `json:"accepted"`
}

// ChunkGapError is an out-of-order chunk; Expected is the seq to send next.
type ChunkGapError struct{ Expected int }

func (e *ChunkGapError) Error() string {
	return fmt.Sprintf("meetings: chunk out of order; expected seq %d", e.Expected)
}

var (
	// ErrCompanionUnavailable: this hive's Quorum client cannot relay
	// companion audio.
	ErrCompanionUnavailable = errors.New("meetings: companion audio is not available")
	// ErrCompanionNotYours: the meeting is another person's companion
	// meeting (only its starter, or an owner, may use it).
	ErrCompanionNotYours = errors.New("meetings: this companion meeting belongs to someone else")
	// ErrNotCompanion: the meeting is not a companion meeting.
	ErrNotCompanion = errors.New("meetings: not a companion meeting")
)

// CompanionQuorum is the part of the Quorum client companion meetings use.
// *Client implements it; the manager checks for it at run time so the
// Quorum fakes of other tests stay as they are.
type CompanionQuorum interface {
	CompanionAudio(ctx context.Context, nativeID, channel string, seq int, pcm []byte) (CompanionChunk, error)
	CompanionOutbox(ctx context.Context, nativeID string, after int64) (CompanionPage, error)
	// CompanionSegment relays one transcribed utterance to Quorum's
	// /companion/segments (QUORUM_COMPANION_TEXT_SEGMENTS). A Quorum with
	// the feature off answers 404, which reads as ErrNotFound.
	CompanionSegment(ctx context.Context, nativeID, channel string, seq int, seg CompanionTextSegment) (CompanionChunk, error)
	// CompanionSpeech reports the companion's outcome of the spoken clip
	// clipID to Quorum's /companion/speech: played settles the say it came
	// from, failed (with a reason) makes that say answer
	// platform_unavailable. Quorum answers 409 when the meeting is no
	// longer live, 404 for an unknown meeting and 400 for a malformed
	// report, mapped the same way the segments route maps them.
	CompanionSpeech(ctx context.Context, nativeID string, clipID int64, status, reason string) (CompanionSpeechReport, error)
}

// IsCompanionChannel reports whether ch is a companion audio channel.
func IsCompanionChannel(ch string) bool {
	return ch == CompanionChannelCall || ch == CompanionChannelMic
}

// CompanionConsentNotice resolves the consent notice variant a hive selected
// (meetings.companion_consent): the empty name is the default listening-only
// notice, CompanionConsentRecordingFixture the variant that also names
// recording retention and fixture use. It reports false for a name no hive
// can serve, so a typo is refused rather than silently downgraded to the
// default promise.
func CompanionConsentNotice(variant string) (version, text string, ok bool) {
	switch variant {
	case "":
		return CompanionConsentVersion, CompanionConsentText, true
	case CompanionConsentRecordingFixture:
		return CompanionRecordingConsentVersion, CompanionRecordingConsentText, true
	}
	return "", "", false
}

func (m *Manager) companionQuorum() (CompanionQuorum, error) {
	cq, ok := m.opts.Quorum.(CompanionQuorum)
	if !ok {
		return nil, ErrCompanionUnavailable
	}
	return cq, nil
}

// CompanionConsentNotice returns the version and text of the companion
// consent notice this hive serves (the variant meetings.companion_consent
// selected; the default listening-only notice when nothing is set). The
// companion shows the text and a start must acknowledge the version, so the
// attestation records which promise was made.
func (m *Manager) CompanionConsentNotice() (string, string) {
	if version, text, ok := CompanionConsentNotice(m.opts.CompanionConsent); ok {
		return version, text
	}
	// An unknown name cannot be served; StartCompanion refuses it. The info
	// route still answers the default notice rather than nothing.
	return CompanionConsentVersion, CompanionConsentText
}

// StartCompanion starts a companion meeting for req.User. It refuses a
// start without the hive's current consent notice (the variant
// meetings.companion_consent selected) acknowledged and attested.
func (m *Manager) StartCompanion(ctx context.Context, req CompanionStart) (Meeting, error) {
	if _, err := m.companionQuorum(); err != nil {
		return Meeting{}, err
	}
	version, _, ok := CompanionConsentNotice(m.opts.CompanionConsent)
	if !ok {
		return Meeting{}, fmt.Errorf("%w: meetings.companion_consent %q is not a known companion consent notice",
			ErrInvalidRequest, m.opts.CompanionConsent)
	}
	if !req.Attested || req.ConsentVersion != version {
		return Meeting{}, fmt.Errorf("%w: acknowledge the current companion consent notice (%s) and confirm the participants were told",
			ErrInvalidRequest, version)
	}
	user := strings.TrimSpace(req.User)
	if user == "" {
		return Meeting{}, fmt.Errorf("%w: a signed-in user is required", ErrInvalidRequest)
	}
	title := strings.TrimSpace(req.Title)
	app := strings.ToLower(strings.TrimSpace(req.App))
	host := strings.TrimSpace(req.HostName)
	if len(title) > companionTitleMax || len(app) > companionNameMax || len(host) > companionNameMax {
		return Meeting{}, fmt.Errorf("%w: title is at most %d characters, app and host_name at most %d",
			ErrInvalidRequest, companionTitleMax, companionNameMax)
	}
	if host == "" {
		host = user
	}
	now := m.opts.Now()
	// Without the opt-in a companion meeting stays text-only. With it the
	// meeting starts with voice on, like a join that asked for voice; it is
	// not VoiceCapable, which describes a bot in the call and governs the
	// consent notice, so the notice stays a chat line in the window.
	mt := Meeting{
		ID: newMeetingID(), Platform: PlatformCompanion, Title: title, InvitedBy: user, State: StateRequested,
		VoiceEnabled: req.SpeechAllowed,
		Companion: &CompanionInfo{App: app, ConsentVersion: req.ConsentVersion, AttestedBy: user, AttestedAt: now,
			SpeechAllowed: req.SpeechAllowed},
		CreatedAt: now, UpdatedAt: now,
	}
	return m.start(ctx, mt, JoinArgs{Platform: PlatformCompanion, DisplayName: m.opts.BotName, HostName: host,
		SpeechAllowed: req.SpeechAllowed})
}

// companionSpeech reports whether a companion meeting allows speech; true
// for every other platform.
func companionSpeech(mt Meeting) bool {
	return mt.Platform != PlatformCompanion || (mt.Companion != nil && mt.Companion.SpeechAllowed)
}

// errCompanionTextOnly is say on a companion meeting started without the
// speech opt-in: answered as Quorum would, so the line goes to chat.
var errCompanionTextOnly = &ToolError{Tool: "say", Code: CodePlatformUnavailable,
	Message: "this companion meeting was started without speech"}

// discloseSpeech says CompanionDisclosureText once, before the first spoken
// line of a companion meeting with speech allowed, and records it in the
// transcript. An error means the disclosure was not said, so the line that
// asked for it must not be spoken either (it falls back to chat).
func (m *Manager) discloseSpeech(ctx context.Context, mt Meeting) error {
	if mt.Platform != PlatformCompanion {
		return nil
	}
	m.discloseMu.Lock()
	defer m.discloseMu.Unlock()
	cur, err := m.opts.Store.Get(mt.ID)
	if err != nil {
		return err
	}
	if cur.Companion == nil || cur.Companion.DisclosedAt != nil {
		return nil
	}
	start := time.Now()
	if _, err := m.say(ctx, cur.NativeID, CompanionDisclosureText); err != nil {
		m.log.Info("[meetings] companion: AI disclosure not spoken", "meeting", mt.ID, "error", err)
		return err
	}
	m.RecordReply(mt.ID, CompanionDisclosureText, ReplyKindVoice, ReplyTriggerDisclosure, time.Time{}, time.Since(start), nil)
	now := m.opts.Now()
	_, err = m.update(mt.ID, nil, func(x *Meeting) {
		if x.Companion != nil {
			x.Companion.DisclosedAt = &now
		}
	})
	return err
}

// companionMeeting loads a companion meeting user may use.
func (m *Manager) companionMeeting(id, user string, asOwner bool) (Meeting, error) {
	mt, err := m.opts.Store.Get(id)
	if err != nil {
		return Meeting{}, err
	}
	if mt.Platform != PlatformCompanion {
		return Meeting{}, ErrNotCompanion
	}
	if !asOwner && mt.InvitedBy != strings.TrimSpace(user) {
		return Meeting{}, ErrCompanionNotYours
	}
	return mt, nil
}

// CompanionAudio relays chunk seq of one channel to Quorum.
func (m *Manager) CompanionAudio(ctx context.Context, id, user string, asOwner bool, channel string, seq int, pcm []byte) (CompanionChunk, error) {
	if !IsCompanionChannel(channel) || seq < 0 {
		return CompanionChunk{}, fmt.Errorf("%w: channel must be call or mic and seq non-negative", ErrInvalidRequest)
	}
	if len(pcm) > CompanionMaxChunkBytes || len(pcm)%2 != 0 {
		return CompanionChunk{}, fmt.Errorf("%w: a chunk is whole 16-bit samples, at most %d bytes", ErrInvalidRequest, CompanionMaxChunkBytes)
	}
	mt, err := m.companionMeeting(id, user, asOwner)
	if err != nil {
		return CompanionChunk{}, err
	}
	if mt.State != StateLive {
		return CompanionChunk{}, ErrNotLive
	}
	cq, err := m.companionQuorum()
	if err != nil {
		return CompanionChunk{}, err
	}
	return cq.CompanionAudio(ctx, mt.NativeID, channel, seq, pcm)
}

// CompanionSegment relays one transcribed utterance (channel text seq) to
// Quorum in place of the audio chunk it was cut from. The text seq counters
// are per channel and independent of the audio route's, with the same
// semantics: in order from 0, a gap answers *ChunkGapError and a resend is
// acknowledged again. A Quorum with QUORUM_COMPANION_TEXT_SEGMENTS off
// answers 404, which reads as ErrNotFound so the companion stops sending
// text (hivecommons/hive#25916).
func (m *Manager) CompanionSegment(ctx context.Context, id, user string, asOwner bool, channel string, seq int, seg CompanionTextSegment) (CompanionChunk, error) {
	if !IsCompanionChannel(channel) || seq < 0 {
		return CompanionChunk{}, fmt.Errorf("%w: channel must be call or mic and seq non-negative", ErrInvalidRequest)
	}
	if err := seg.validate(); err != nil {
		return CompanionChunk{}, err
	}
	mt, err := m.companionMeeting(id, user, asOwner)
	if err != nil {
		return CompanionChunk{}, err
	}
	if mt.State != StateLive {
		return CompanionChunk{}, ErrNotLive
	}
	cq, err := m.companionQuorum()
	if err != nil {
		return CompanionChunk{}, err
	}
	return cq.CompanionSegment(ctx, mt.NativeID, channel, seq, seg)
}

// CompanionSpeech relays the companion's report on spoken clip clipID to
// Quorum's /companion/speech (hivecommons/hive#28571): after the replies
// poll hands the window a speech clip and its play mode renders it (or
// fails), the companion reports the outcome, because a companion say
// settles only on that report — only a played report is success, so hive's
// spoken-else-chat fallback applies to every other outcome. A clip the
// companion's own barge-in trigger stopped is reported failed with reason
// "barge_in" so that line settles too. Quorum's answer is relayed
// unchanged: Accepted false means the id was not the clip in progress
// (already settled, timed out or never fetched), which is not an error.
func (m *Manager) CompanionSpeech(ctx context.Context, id, user string, asOwner bool, clipID int64, status, reason string) (CompanionSpeechReport, error) {
	if clipID < 0 || (status != CompanionSpeechPlayed && status != CompanionSpeechFailed) {
		return CompanionSpeechReport{}, fmt.Errorf("%w: id must be a non-negative integer and status played or failed", ErrInvalidRequest)
	}
	if reason != "" && status != CompanionSpeechFailed {
		return CompanionSpeechReport{}, fmt.Errorf("%w: a reason is only valid with status failed", ErrInvalidRequest)
	}
	// Quorum keeps the first 200 characters of a reason, never refusing a
	// longer one; truncate here so both sides record the same text.
	if len(reason) > CompanionSpeechReasonMaxChars {
		reason = reason[:CompanionSpeechReasonMaxChars]
	}
	mt, err := m.companionMeeting(id, user, asOwner)
	if err != nil {
		return CompanionSpeechReport{}, err
	}
	if mt.State != StateLive {
		return CompanionSpeechReport{}, ErrNotLive
	}
	cq, err := m.companionQuorum()
	if err != nil {
		return CompanionSpeechReport{}, err
	}
	return cq.CompanionSpeech(ctx, mt.NativeID, clipID, status, reason)
}

// CompanionReplies returns Betty's lines for the companion window after
// the cursor. A meeting that is no longer live answers its state, so the
// window can close, and the lines Quorum still held when hive left (the
// "Leaving now." line among them, companion_tail.go) until the window has
// fetched them or companionTailGrace has passed.
func (m *Manager) CompanionReplies(ctx context.Context, id, user string, asOwner bool, after int64) (CompanionReplies, error) {
	mt, err := m.companionMeeting(id, user, asOwner)
	if err != nil {
		return CompanionReplies{}, err
	}
	out := CompanionReplies{Lines: []CompanionLine{}, NextSeq: max(after, 0), State: mt.State}
	if mt.State != StateLive {
		out.Lines, out.NextSeq = m.companionTail(id, after)
		return out, nil
	}
	cq, err := m.companionQuorum()
	if err != nil {
		return CompanionReplies{}, err
	}
	page, err := cq.CompanionOutbox(ctx, mt.NativeID, after)
	if err != nil {
		return CompanionReplies{}, err
	}
	if page.Lines != nil {
		out.Lines = page.Lines
	}
	out.NextSeq, out.Tone = page.NextSeq, page.Tone
	// Speech and CancelSpeech go through unchanged; nil stays absent.
	out.Speech, out.CancelSpeech = page.Speech, page.CancelSpeech
	return out, nil
}

// CompanionTurn checks the companion's additive smart-turn hint
// (hivecommons/hive#22308) against companion meeting id. The hint is
// advisory: it is not stored and never ends a turn or changes the meeting.
// The first hint of a meeting is logged at Info — the hive's default log
// level, which drops the per-hint Debug record the route keeps — so a
// default hive still records that hints arrive and what the first carried
// (#29257). Nothing else is kept, in memory or in the store.
func (m *Manager) CompanionTurn(id, user string, asOwner bool, channel string, seq int, probability float64) error {
	if !IsCompanionChannel(channel) || seq < 0 || !(probability >= 0 && probability <= 1) {
		return fmt.Errorf("%w: channel must be call or mic, seq non-negative and probability from 0 to 1", ErrInvalidRequest)
	}
	if _, err := m.companionMeeting(id, user, asOwner); err != nil {
		return err
	}
	m.mu.Lock()
	if m.turnHinted == nil {
		m.turnHinted = map[string]bool{}
	}
	first := !m.turnHinted[id]
	m.turnHinted[id] = true
	m.mu.Unlock()
	if first {
		m.log.Info("[meetings] companion turn hint",
			"meeting", id, "channel", channel, "seq", seq, "probability", probability)
	}
	return nil
}

// EndCompanion ends a companion meeting (the person stopped capturing).
func (m *Manager) EndCompanion(ctx context.Context, id, user string, asOwner bool) (Meeting, error) {
	if _, err := m.companionMeeting(id, user, asOwner); err != nil {
		return Meeting{}, err
	}
	return m.Leave(ctx, id, ReasonCompanionEnded)
}

// ReasonCompanionEnded is the state reason when the companion stopped.
const ReasonCompanionEnded = "companion_ended"

// quorumHTTPError is a non-2xx answer from a companion route.
type quorumHTTPError struct {
	Error       string `json:"error"`
	Code        string `json:"code"`
	ExpectedSeq *int   `json:"expected_seq"`
}

// companionStatusError maps a companion route's error answer to the
// manager's errors.
func companionStatusError(route string, status int, body []byte) error {
	var e quorumHTTPError
	_ = json.Unmarshal(body, &e)
	switch {
	case status == http.StatusConflict && e.ExpectedSeq != nil:
		return &ChunkGapError{Expected: *e.ExpectedSeq}
	case status == http.StatusConflict:
		return fmt.Errorf("%w: %s", ErrNotLive, e.Error)
	case status == http.StatusNotFound:
		return fmt.Errorf("%w: %s", ErrNotFound, e.Error)
	case status == http.StatusBadRequest || status == http.StatusRequestEntityTooLarge:
		return &ToolError{Tool: route, Code: CodeInvalidArgument, Message: e.Error}
	default:
		return fmt.Errorf("quorum %s: HTTP %d", route, status)
	}
}

// companionDo sends one authorized companion request and reads a bounded body.
func (c *Client) companionDo(req *http.Request, route string) ([]byte, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("quorum %s: %w", route, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCompanionReplyBytes))
	if err != nil {
		return nil, fmt.Errorf("quorum %s: %w", route, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, companionStatusError(route, resp.StatusCode, body)
	}
	return body, nil
}

// CompanionAudio posts one PCM chunk to Quorum's /companion/audio.
func (c *Client) CompanionAudio(ctx context.Context, nativeID, channel string, seq int, pcm []byte) (CompanionChunk, error) {
	ep := c.current()
	ctx, done := ep.bind(ctx)
	defer done()
	q := url.Values{"meeting_id": {nativeID}, "channel": {channel}, "seq": {strconv.Itoa(seq)}}
	req, err := ep.newRequest(ctx, http.MethodPost, "/companion/audio?"+q.Encode(), bytes.NewReader(pcm))
	if err != nil {
		return CompanionChunk{}, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	body, err := c.companionDo(req, "companion/audio")
	if err != nil {
		return CompanionChunk{}, err
	}
	var out CompanionChunk
	if err := json.Unmarshal(body, &out); err != nil {
		return CompanionChunk{}, fmt.Errorf("quorum companion/audio: %w", err)
	}
	return out, nil
}

// CompanionSegment posts one transcribed utterance to Quorum's
// /companion/segments (QUORUM_COMPANION_TEXT_SEGMENTS, hivecommons/quorum#176).
// A Quorum with the feature off answers 404, which maps to ErrNotFound like
// an unknown meeting, so the caller can treat both as "no text segments".
func (c *Client) CompanionSegment(ctx context.Context, nativeID, channel string, seq int, seg CompanionTextSegment) (CompanionChunk, error) {
	ep := c.current()
	ctx, done := ep.bind(ctx)
	defer done()
	body, err := json.Marshal(seg)
	if err != nil {
		return CompanionChunk{}, err
	}
	q := url.Values{"meeting_id": {nativeID}, "channel": {channel}, "seq": {strconv.Itoa(seq)}}
	req, err := ep.newRequest(ctx, http.MethodPost, "/companion/segments?"+q.Encode(), bytes.NewReader(body))
	if err != nil {
		return CompanionChunk{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	body, err = c.companionDo(req, "companion/segments")
	if err != nil {
		return CompanionChunk{}, err
	}
	var out CompanionChunk
	if err := json.Unmarshal(body, &out); err != nil {
		return CompanionChunk{}, fmt.Errorf("quorum companion/segments: %w", err)
	}
	return out, nil
}

// CompanionOutbox reads Quorum's /companion/outbox after a cursor. An
// older Quorum without the tone answers no "tone", which reads as false.
func (c *Client) CompanionOutbox(ctx context.Context, nativeID string, after int64) (CompanionPage, error) {
	ep := c.current()
	ctx, done := ep.bind(ctx)
	defer done()
	q := url.Values{"meeting_id": {nativeID}, "after": {strconv.FormatInt(max(after, 0), 10)}}
	req, err := ep.newRequest(ctx, http.MethodGet, "/companion/outbox?"+q.Encode(), nil)
	if err != nil {
		return CompanionPage{}, err
	}
	body, err := c.companionDo(req, "companion/outbox")
	if err != nil {
		return CompanionPage{}, err
	}
	var out CompanionPage
	if err := json.Unmarshal(body, &out); err != nil {
		return CompanionPage{}, fmt.Errorf("quorum companion/outbox: %w", err)
	}
	return out, nil
}

// CompanionSpeech posts the companion's report on one spoken clip to
// Quorum's /companion/speech (quorum docs/contract.md, "Companion audio",
// steps 4-5): ?id=N&status=played|failed[&reason=R]. Quorum answers 200
// with accepted false for an id that is not the clip in progress, 409 when
// the meeting is not live, 404 for an unknown meeting and 400 for a
// malformed report.
func (c *Client) CompanionSpeech(ctx context.Context, nativeID string, clipID int64, status, reason string) (CompanionSpeechReport, error) {
	ep := c.current()
	ctx, done := ep.bind(ctx)
	defer done()
	q := url.Values{"meeting_id": {nativeID}, "id": {strconv.FormatInt(clipID, 10)}, "status": {status}}
	if reason != "" {
		q.Set("reason", reason)
	}
	req, err := ep.newRequest(ctx, http.MethodPost, "/companion/speech?"+q.Encode(), nil)
	if err != nil {
		return CompanionSpeechReport{}, err
	}
	body, err := c.companionDo(req, "companion/speech")
	if err != nil {
		return CompanionSpeechReport{}, err
	}
	var out CompanionSpeechReport
	if err := json.Unmarshal(body, &out); err != nil {
		return CompanionSpeechReport{}, fmt.Errorf("quorum companion/speech: %w", err)
	}
	return out, nil
}

var _ CompanionQuorum = (*Client)(nil)
