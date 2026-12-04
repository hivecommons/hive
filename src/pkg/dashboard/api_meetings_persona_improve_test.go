package dashboard

import (
	"net/http"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// TestMeetingsPersonaImproveDefaults pins the meetings.persona.improve
// knobs on GET /api/meetings/persona (hivecommons/hive#21359): their
// effective defaults and their types, defaults and bounds.
func TestMeetingsPersonaImproveDefaults(t *testing.T) {
	s, _ := apiServer(t)
	got := personaGet(t, s)
	im := got.Effective.Improve
	want := MeetingsPersonaImproveView{
		Enabled: true, IntervalHours: config.DefaultMeetingsImproveIntervalHour, WindowDays: config.DefaultMeetingsImproveWindowDays,
		BackoffDays: config.DefaultMeetingsImproveBackoffDays, MaxPerPass: config.DefaultMeetingsImproveMaxPerPass,
		MaxPerDay: config.DefaultMeetingsImproveMaxPerDay, MinEvidence: config.DefaultMeetingsImproveMinEvidence,
		SlowMS: config.DefaultMeetingsImproveSlowMS,
	}
	if im != want {
		t.Fatalf("improve %+v, want %+v", im, want)
	}
	fields := map[string]MeetingsImproveFieldView{}
	for _, f := range got.ImproveFields {
		fields[f.Key] = f
		if f.Setting != "meetings.persona.improve."+f.Key || f.Env == "" {
			t.Errorf("field %+v", f)
		}
	}
	if len(fields) != 8 {
		t.Fatalf("improve fields %+v", got.ImproveFields)
	}
	for _, b := range config.MeetingsImproveIntBounds() {
		f := fields[b.Key]
		if f.Type != "int" || f.Default != b.Default || f.Min != b.Min || f.Max != b.Max {
			t.Errorf("%s = %+v, want %+v", b.Key, f, b)
		}
	}
	if r := fields["repo"]; r.Type != "string" || r.Env != config.MeetingsPersonaImproveRepoEnv {
		t.Errorf("repo %+v", r)
	}
	if len(got.Overridden) != 0 {
		t.Fatalf("defaults reported as overrides: %v", got.Overridden)
	}
}

func TestMeetingsPersonaImproveRoundTrip(t *testing.T) {
	s, deps := apiServer(t)
	got := personaPut(t, s, `{"improve":{"interval_hours":6,"window_days":7,"backoff_days":30,"max_per_pass":1,
		"max_per_day":5,"min_evidence":4,"slow_ms":9000,"repo":" /octo/betty/ "}}`, http.StatusOK)
	want := MeetingsPersonaImproveView{Enabled: true, IntervalHours: 6, WindowDays: 7, BackoffDays: 30, MaxPerPass: 1,
		MaxPerDay: 5, MinEvidence: 4, SlowMS: 9000, Repo: "octo/betty"}
	if got.Effective.Improve != want {
		t.Fatalf("put improve %+v, want %+v", got.Effective.Improve, want)
	}
	if !got.RestartRequired {
		t.Error("an improve change applies at restart")
	}
	if g := personaGet(t, s).Effective.Improve; g != want {
		t.Fatalf("get after put %+v, want %+v", g, want)
	}
	stored := deps.Config.Meetings.Persona.Improve
	if stored.IntervalHours != 6 || stored.SlowMS != 9000 || stored.Repo != "octo/betty" {
		t.Fatalf("stored %+v", stored)
	}
	for _, k := range []string{"improve.interval_hours", "improve.slow_ms", "improve.repo"} {
		if got.Overridden[k] != config.MeetingsPersonaSourceConfig {
			t.Errorf("%s not reported overridden: %v", k, got.Overridden)
		}
	}
	// Other fields are untouched by a partial update; 0 and "" restore
	// the defaults.
	got = personaPut(t, s, `{"improve":{"slow_ms":0,"repo":""}}`, http.StatusOK)
	im := got.Effective.Improve
	if im.SlowMS != config.DefaultMeetingsImproveSlowMS || im.Repo != "" || im.IntervalHours != 6 || im.MaxPerDay != 5 {
		t.Fatalf("partial reset %+v", im)
	}
	// Picking a preset card keeps the improve knobs.
	if got = personaPut(t, s, `{"preset":"bertie","clear_overrides":true}`, http.StatusOK); got.Effective.Improve.IntervalHours != 6 {
		t.Fatalf("clear_overrides dropped improve %+v", got.Effective.Improve)
	}
}

func TestMeetingsPersonaImproveRejectsOutOfBounds(t *testing.T) {
	s, deps := apiServer(t)
	personaPut(t, s, `{"improve":{"interval_hours":12}}`, http.StatusOK)
	for _, bad := range []string{
		`{"improve":{"interval_hours":-1}}`,
		`{"improve":{"interval_hours":169}}`,
		`{"improve":{"window_days":91}}`,
		`{"improve":{"backoff_days":366}}`,
		`{"improve":{"max_per_pass":21}}`,
		`{"improve":{"max_per_day":51}}`,
		`{"improve":{"min_evidence":101}}`,
		`{"improve":{"slow_ms":499}}`,
		`{"improve":{"slow_ms":120001}}`,
		`{"improve":{"repo":"no-owner"}}`,
		`{"improve":{"max_per_day":1.5}}`,
		`{"improve":{"repo":5}}`,
	} {
		personaPut(t, s, bad, http.StatusBadRequest)
	}
	if im := deps.Config.Meetings.Persona.Improve; im.IntervalHours != 12 || im.WindowDays != 0 || im.SlowMS != 0 || im.Repo != "" {
		t.Fatalf("a rejected save changed the config: %+v", im)
	}
}
