package dashboard

import (
	"strings"
	"testing"
)

// TestSettingsMeetingsServiceModelFields pins the Settings → Meetings
// transcription and TTS model fields (hivecommons/hive#27113): text inputs
// beside the service URLs, sent as transcribe_model and tts_model, with the
// env-override notes and the hive.yaml hints.
func TestSettingsMeetingsServiceModelFields(t *testing.T) {
	raw, err := staticFS.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(raw)
	for _, want := range []string{
		`Transcription model' + (s.transcribe_model_env_override ? ' (set by HIVE_MEETINGS_TRANSCRIBE_MODEL; env overrides this)'`,
		`type="text" data-meetings-setting="transcribe_model" placeholder="empty keeps the Quorum default"`,
		`TTS model' + (s.tts_model_env_override ? ' (set by HIVE_MEETINGS_TTS_MODEL; env overrides this)'`,
		`type="text" data-meetings-setting="tts_model" placeholder="empty keeps the Quorum default"`,
		`transcribe_model: ((meetingsSetting('transcribe_model') || {}).value || '').trim()`,
		`tts_model: ((meetingsSetting('tts_model') || {}).value || '').trim()`,
		"yamlHint('meetings.transcribe_model')",
		"yamlHint('meetings.tts_model')",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("Settings → Meetings service model wiring missing %q", want)
		}
	}
	// Each model field follows its service URL field, so the pair reads as
	// one setting, and both precede the SearXNG field.
	transcribeURL := strings.Index(page, `data-meetings-setting="transcribe_url"`)
	transcribeModel := strings.Index(page, `data-meetings-setting="transcribe_model"`)
	ttsURL := strings.Index(page, `data-meetings-setting="tts_url"`)
	ttsModel := strings.Index(page, `data-meetings-setting="tts_model"`)
	if transcribeURL < 0 || transcribeModel < transcribeURL || ttsURL < transcribeModel || ttsModel < ttsURL {
		t.Fatalf("field order transcribe_url=%d transcribe_model=%d tts_url=%d tts_model=%d", transcribeURL, transcribeModel, ttsURL, ttsModel)
	}
}
