package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Settings fields round trip (hivecommons/hive#27678).
//
// TestSettingsSwitchesRoundTrip covers the switches. This is the same table
// for the other controls the Settings page renders: text boxes, number
// boxes, selects and comma-separated lists. Like the switch table it is read
// from the page's sources: every input, select or textarea that stages its
// value with markDirty or markCSVDirty under a literal section and key.
//
// Each field is given a value other than the one it holds, in the type the
// page sends it in (a number box sends a number, a text box sends text), and
// is then read back, re-loaded from the saved file as at boot, and set back
// to the value it started with. A save that is refused is an honest answer
// and is only counted. What fails the test is a save answered 2xx whose
// value did not move, or moved in memory and not in the saved file.

// settingsField is one non-switch control of the Settings page.
type settingsField struct {
	file    string
	section string
	key     string
	tag     string // input, select or textarea
	action  string // markDirty or markCSVDirty
	argType string // how the page reads the control: w/v text, N/V number
	options []string
}

func (f settingsField) String() string { return f.section + "." + f.key }

var (
	settingsFieldTagPattern    = regexp.MustCompile(`<(input|select|textarea)\b[^>]*?data-(?:change|input)-action="(markDirty|markCSVDirty)"[^>]*>`)
	settingsFieldSectionAttr   = regexp.MustCompile(`data-arg0="([^"$]+)"`)
	settingsFieldKeyAttr       = regexp.MustCompile(`data-arg1="([^"$]+)"`)
	settingsFieldTypeAttr      = regexp.MustCompile(`data-arg-types="s,s,([a-zA-Z])"`)
	settingsFieldOptionPattern = regexp.MustCompile(`<option value="([^"$]*)"`)
)

// settingsSelectScanChars bounds how far after a select's opening tag its
// literal options are looked for.
const settingsSelectScanChars = 2000

func settingsFieldsFromSource(t *testing.T) []settingsField {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("static-src", "js", "*.js"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no dashboard sources found under static-src/js: %v", err)
	}
	seen := map[string]bool{}
	var out []settingsField
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		text := string(data)
		for _, loc := range settingsFieldTagPattern.FindAllStringSubmatchIndex(text, -1) {
			tag := text[loc[0]:loc[1]]
			section := settingsFieldSectionAttr.FindStringSubmatch(tag)
			key := settingsFieldKeyAttr.FindStringSubmatch(tag)
			argType := settingsFieldTypeAttr.FindStringSubmatch(tag)
			if section == nil || key == nil || argType == nil {
				continue
			}
			field := settingsField{
				file: filepath.Base(f), section: section[1], key: key[1],
				tag: text[loc[2]:loc[3]], action: text[loc[4]:loc[5]], argType: argType[1],
			}
			if field.tag == "select" {
				rest := text[loc[1]:]
				if end := strings.Index(rest, "</select>"); end >= 0 && end < settingsSelectScanChars {
					for _, m := range settingsFieldOptionPattern.FindAllStringSubmatch(rest[:end], -1) {
						field.options = append(field.options, m[1])
					}
				}
			}
			id := fmt.Sprintf("%v/%s", settingsAgentModules[field.file], field)
			if seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, field)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].section != out[j].section {
			return out[i].section < out[j].section
		}
		return out[i].key < out[j].key
	})
	return out
}

// settingsReadValue reads a field from what the page reads. ok is false when
// the read failed or the holder does not carry the key.
func settingsReadValue(s *Server, route settingsRoute, key string) (val any, ok bool) {
	rec := settingsGuarded(s, http.MethodGet, route.readPath, nil)
	if rec.Code != http.StatusOK {
		return nil, false
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		return nil, false
	}
	holder := doc
	for _, step := range append([]string{route.holder}, strings.Split(route.wrap, ".")...) {
		if step == "" {
			continue
		}
		next, isObj := holder[step].(map[string]any)
		if !isObj {
			return nil, false
		}
		holder = next
	}
	val, ok = holder[key]
	return val, ok
}

var settingsDurationPattern = regexp.MustCompile(`^(\d+(\.\d+)?(ns|us|µs|ms|s|m|h))+$`)

// settingsNormalize brings a sent value and a stored value to one form, the
// way the server does: text trimmed, a number in text read as a number, a Go
// duration read as its length, a list compared without regard to order.
func settingsNormalize(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case string:
		s := strings.TrimSpace(x)
		if n, err := strconv.ParseFloat(s, 64); err == nil {
			return strconv.FormatFloat(n, 'f', -1, 64)
		}
		if settingsDurationPattern.MatchString(s) {
			if d, err := time.ParseDuration(s); err == nil {
				return "duration:" + strconv.FormatInt(int64(d), 10)
			}
		}
		return s
	case []any:
		items := make([]string, 0, len(x))
		for _, item := range x {
			if n := settingsNormalize(item); n != "" {
				items = append(items, n)
			}
		}
		sort.Strings(items)
		return "[" + strings.Join(items, ",") + "]"
	case []string:
		items := make([]any, len(x))
		for i, item := range x {
			items[i] = item
		}
		return settingsNormalize(items)
	default:
		raw, _ := json.Marshal(x)
		return string(raw)
	}
}

const settingsFieldTextSuffix = "-rt"

// settingsFieldTestValue picks a value other than current, in the type the
// page sends for this control. ok is false when no value can be chosen
// without knowing what the field accepts.
func settingsFieldTestValue(f settingsField, current any) (val any, ok bool) {
	if f.action == "markCSVDirty" {
		list, isList := current.([]any)
		if !isList && current != nil {
			return nil, false
		}
		return append(append([]any{}, list...), "zz-roundtrip"), true
	}
	if f.tag == "select" {
		cur := settingsNormalize(current)
		for _, opt := range f.options {
			if opt != "" && settingsNormalize(opt) != cur {
				return opt, true
			}
		}
		return nil, false
	}
	switch cur := current.(type) {
	case float64:
		next := cur + 1
		if f.argType == "N" || f.argType == "V" {
			return next, true
		}
		return strconv.FormatFloat(next, 'f', -1, 64), true
	case string:
		s := strings.TrimSpace(cur)
		if settingsDurationPattern.MatchString(s) {
			if d, err := time.ParseDuration(s); err == nil {
				return (d + time.Minute).String(), true
			}
		}
		if n, err := strconv.ParseFloat(s, 64); err == nil {
			return strconv.FormatFloat(n+1, 'f', -1, 64), true
		}
		if s == "" {
			return "zz-roundtrip", true
		}
		return s + settingsFieldTextSuffix, true
	case nil:
		if f.argType == "N" || f.argType == "V" {
			return float64(1), true
		}
		return "zz-roundtrip", true
	}
	return nil, false
}

// settingsFieldSendBack is the starting value in the form the page sends it.
func settingsFieldSendBack(f settingsField, start any) any {
	switch v := start.(type) {
	case nil:
		if f.action == "markCSVDirty" {
			return []any{}
		}
		if f.argType == "N" || f.argType == "V" {
			return float64(0)
		}
		return ""
	case float64:
		if f.argType == "N" || f.argType == "V" {
			return v
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return start
}

type settingsFieldOutcome int

const (
	settingsFieldRoundTrips  settingsFieldOutcome = iota
	settingsFieldUnreadable                       // the page's read does not carry it under the name it is saved by
	settingsFieldNoTestValue                      // no value could be chosen without knowing what it accepts
	settingsFieldRefused                          // the save was answered with an error
	settingsFieldBroken                           // answered 2xx, value not stored
)

func settingsBody2(route settingsRoute, key string, val any) map[string]any {
	body := map[string]any{key: val}
	if route.wrap == "" {
		return body
	}
	steps := strings.Split(route.wrap, ".")
	for i := len(steps) - 1; i >= 0; i-- {
		body = map[string]any{steps[i]: body}
	}
	return body
}

func roundTripSettingsField(t *testing.T, s, boot *Server, f settingsField) (settingsFieldOutcome, string) {
	t.Helper()
	route := settingsRouteFor(settingsSwitch{file: f.file, section: f.section, key: f.key})
	start, ok := settingsReadValue(s, route, f.key)
	if !ok {
		return settingsFieldUnreadable, "GET " + route.readPath + " has no " + f.key + " in " + route.holder
	}
	if _, isObj := start.(map[string]any); isObj {
		return settingsFieldUnreadable, "the read holds an object under " + f.key
	}
	val, ok := settingsFieldTestValue(f, start)
	if !ok {
		return settingsFieldNoTestValue, fmt.Sprintf("no test value for a %s holding %v", f.tag, start)
	}
	before := settingsNormalize(start)
	rec := settingsGuarded(s, route.method, route.path, settingsBody2(route, f.key, val))
	if rec.Code < http.StatusOK || rec.Code >= http.StatusMultipleChoices {
		return settingsFieldRefused, fmt.Sprintf("%d %s", rec.Code, strings.TrimSpace(rec.Body.String()))
	}
	if unapplied := rec.Header().Get(settingsUnappliedHeader); unapplied != "" {
		return settingsFieldBroken, "the handler does not know the field the page sends (unapplied: " + unapplied + ")"
	}
	got, _ := settingsReadValue(s, route, f.key)
	stored := settingsNormalize(got)
	if stored == before {
		return settingsFieldBroken, fmt.Sprintf("saved %v with a %d answer, the next read still shows %v", val, rec.Code, got)
	}
	if err := settingsBootServer(t, boot, s); err != nil {
		return settingsFieldBroken, "the saved config does not load: " + err.Error()
	}
	booted, _ := settingsReadValue(boot, route, f.key)
	if settingsNormalize(booted) != stored {
		return settingsFieldBroken, fmt.Sprintf("saved %v and read back %v, but a hive booted from the saved file shows %v", val, got, booted)
	}
	// Back to the starting value: the leg that a value dropped at its
	// default (omitempty, a default re-applied on load) fails.
	rec = settingsGuarded(s, route.method, route.path, settingsBody2(route, f.key, settingsFieldSendBack(f, start)))
	if rec.Code < http.StatusOK || rec.Code >= http.StatusMultipleChoices {
		// Some fields accept a value and refuse their own empty default
		// ("must not be empty"). That is an answer, not a lost save.
		return settingsFieldRoundTrips, ""
	}
	back, _ := settingsReadValue(s, route, f.key)
	if settingsNormalize(back) != before {
		return settingsFieldBroken, fmt.Sprintf("set back to %v with a %d answer, the next read shows %v", start, rec.Code, back)
	}
	if err := settingsBootServer(t, boot, s); err != nil {
		return settingsFieldBroken, "the saved config does not load after setting back: " + err.Error()
	}
	bootedBack, _ := settingsReadValue(boot, route, f.key)
	if settingsNormalize(bootedBack) != before {
		return settingsFieldBroken, fmt.Sprintf("set back to %v and read back %v, but a hive booted from the saved file shows %v", start, back, bootedBack)
	}
	return settingsFieldRoundTrips, ""
}

// settingsFieldsKnownBroken lists fields whose save is answered 2xx and not
// stored, each with the reason it is not fixed here. Checked both ways, like
// settingsSwitchesNotRoundTripped.
var settingsFieldsKnownBroken = map[string]string{}

func TestSettingsFieldsRoundTrip(t *testing.T) {
	fields := settingsFieldsFromSource(t)
	const minFields = 150
	if len(fields) < minFields {
		t.Fatalf("found %d fields in static-src/js, expected at least %d: the pattern no longer matches the page", len(fields), minFields)
	}
	s := settingsServer(t)
	boot := settingsBootReader(t)

	counts := map[settingsFieldOutcome]int{}
	details := map[settingsFieldOutcome][]string{}
	broken := map[string]string{}
	for _, f := range fields {
		if f.argType == "s" || f.argType == "c" {
			continue // a fixed value or a checkbox: not a text, number, select or list field
		}
		outcome, detail := roundTripSettingsField(t, s, boot, f)
		id := f.String()
		if settingsAgentModules[f.file] {
			id = "agent:" + id
		}
		counts[outcome]++
		details[outcome] = append(details[outcome], id+": "+detail)
		if outcome == settingsFieldBroken {
			broken[id] = detail
		}
	}
	for id, detail := range broken {
		if _, listed := settingsFieldsKnownBroken[id]; !listed {
			t.Errorf("save answered as saved, value not stored: %s: %s", id, detail)
		}
	}
	for id := range settingsFieldsKnownBroken {
		if _, still := broken[id]; !still {
			t.Errorf("field %s is listed in settingsFieldsKnownBroken but now round-trips (or is gone from the page): remove the entry", id)
		}
	}
	summary := fmt.Sprintf("settings fields: %d on the page, %d round-tripped, %d refused with a reason, %d not readable by name, %d without a test value, %d broken",
		len(fields), counts[settingsFieldRoundTrips], counts[settingsFieldRefused], counts[settingsFieldUnreadable], counts[settingsFieldNoTestValue], counts[settingsFieldBroken])
	t.Log(summary)
	// SUMMARY-ONCE: printed as a failure on the first CI run so the counts
	// and the per-field reasons can be read from the log; removed after.
	t.Errorf("SUMMARY %s", summary)
	for _, o := range []settingsFieldOutcome{settingsFieldRefused, settingsFieldUnreadable, settingsFieldNoTestValue} {
		for _, d := range details[o] {
			if len(d) > 260 {
				d = d[:260]
			}
			t.Logf("outcome %d: %s", o, d)
		}
	}
	const minRoundTripped = 40
	if counts[settingsFieldRoundTrips] < minRoundTripped {
		t.Errorf("only %d fields round-tripped, expected at least %d: the table has stopped exercising the page's fields", counts[settingsFieldRoundTrips], minRoundTripped)
	}
}
