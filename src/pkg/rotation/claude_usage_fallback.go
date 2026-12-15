package rotation

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// claudeUtilizationWindow is a top-level window object of the
// `/api/oauth/usage` response: {"utilization": 37.0, "resets_at": "..."}.
// Utilization is the percent used, the same scale as a limits window's
// percent; null means the account has no reading for that window.
type claudeUtilizationWindow struct {
	Utilization *float64        `json:"utilization"`
	ResetsAt    json.RawMessage `json:"resets_at"`
}

// claudeUtilizationWindows reads the response's top-level `five_hour` and
// `seven_day` objects (hivecommons/hive#23923). Some accounts answer with no
// percent-bearing `limits` window while these still carry utilization; without
// this the reading was reported as an unrecognized schema.
//
// An absent or null object, or a null utilization, carries no reading and is
// skipped, like a limits window without a percent. An object present with an
// unreadable shape is returned as unreadable: it may be the binding window, so
// the reading must become unknown rather than healthy (#6833).
//
// Each window is reported with the session / weekly kind the limits array
// uses, so the usage gauge and the relay guard treat both sources alike.
func claudeUtilizationWindows(fiveHour, sevenDay json.RawMessage) ([]LimitWindow, []string) {
	var limits []LimitWindow
	var unreadable []string
	for _, src := range []struct {
		id, kind string
		raw      json.RawMessage
	}{
		{id: "five_hour", kind: "session", raw: fiveHour},
		{id: "seven_day", kind: "weekly", raw: sevenDay},
	} {
		if len(src.raw) == 0 {
			continue
		}
		var w claudeUtilizationWindow
		if err := json.Unmarshal(src.raw, &w); err != nil {
			// The decode error names the field and the expected type, never
			// the value.
			unreadable = append(unreadable, fmt.Sprintf("window %q: %v", src.id, err))
			continue
		}
		if w.Utilization == nil {
			continue
		}
		pct := int(*w.Utilization)
		lw := LimitWindow{
			ID:           src.id,
			Kind:         src.kind,
			PercentUsed:  pct,
			DurationMins: claudeWindowDurationMins(src.id),
			PctRemaining: fullPct - pct,
		}
		if resetsAt := claudeResetTime(w.ResetsAt); resetsAt != nil {
			lw.ResetAt = *resetsAt
		}
		limits = append(limits, lw)
	}
	return limits, unreadable
}

// claudeUsageWindowsAllEmpty reports whether body is the known usage envelope
// with no figures in it: `limits` is present as an empty array, and
// `five_hour` and `seven_day` are both present and null, or objects whose
// utilization is null (hivecommons/hive#23923). A signed-in account can answer
// this way; it means usage is unavailable, not that the format changed. Any
// other window-less body (a key missing, limits windows without a percent)
// stays an unrecognized schema.
func claudeUsageWindowsAllEmpty(body []byte) bool {
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil {
		return false
	}
	rawLimits, ok := top["limits"]
	if !ok {
		return false
	}
	var limits []json.RawMessage
	if json.Unmarshal(rawLimits, &limits) != nil || limits == nil || len(limits) != 0 {
		return false
	}
	for _, key := range []string{"five_hour", "seven_day"} {
		raw, ok := top[key]
		if !ok {
			return false
		}
		if jsonKind(raw) == "null" {
			continue
		}
		var w claudeUtilizationWindow
		if json.Unmarshal(raw, &w) != nil || jsonKind(raw) != "object" || w.Utilization != nil {
			return false
		}
	}
	return true
}

// claudeShapeDepth is how many container levels below the root a shape
// description expands: a window object inside `limits` shows its fields, and
// anything deeper shows only its JSON type.
const claudeShapeDepth = 2

// claudeShapeKeyMaxLen bounds a key shown in a shape description. Longer keys,
// like those that are not plain field names, show as "?".
const claudeShapeKeyMaxLen = 40

// claudeShapeFirstKeys are the keys claudeHeadroom reads windows from. A shape
// description lists them first, so the length cap on a published probe error
// (maxPublishedProbeErrorLen) cuts the keys that matter least.
var claudeShapeFirstKeys = map[string]bool{"limits": true, "five_hour": true, "seven_day": true}

// claudeUsageShape describes a usage response's JSON structure — key names and
// JSON types, never values — for the unrecognized_schema error
// (hivecommons/hive#23923), so a report says what came back without carrying
// an account's data. A key that does not look like a field name (an id, an
// email) shows as "?". Array elements of the same shape are described once.
// Example: {five_hour:{resets_at:null,utilization:null},limits:array(0)[]}.
func claudeUsageShape(body []byte) string {
	shape := jsonShape(body, claudeShapeDepth+1)
	if len(shape) > maxPublishedProbeErrorLen {
		return shape[:maxPublishedProbeErrorLen] + "…"
	}
	return shape
}

// jsonShape describes raw's structure, expanding depth container levels.
func jsonShape(raw []byte, depth int) string {
	kind := jsonKind(raw)
	if depth <= 0 {
		return kind
	}
	switch kind {
	case "object":
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil {
			return kind
		}
		keys := make([]string, 0, len(fields))
		for k := range fields {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if claudeShapeFirstKeys[keys[i]] != claudeShapeFirstKeys[keys[j]] {
				return claudeShapeFirstKeys[keys[i]]
			}
			return keys[i] < keys[j]
		})
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, shapeKey(k)+":"+jsonShape(fields[k], depth-1))
		}
		return "{" + strings.Join(parts, ",") + "}"
	case "array":
		var elems []json.RawMessage
		if json.Unmarshal(raw, &elems) != nil {
			return kind
		}
		seen := make(map[string]bool, len(elems))
		shapes := make([]string, 0, len(elems))
		for _, e := range elems {
			s := jsonShape(e, depth-1)
			if !seen[s] {
				seen[s] = true
				shapes = append(shapes, s)
			}
		}
		return fmt.Sprintf("array(%d)[%s]", len(elems), strings.Join(shapes, "|"))
	default:
		return kind
	}
}

// jsonKind names the JSON type of a well-formed value from its first byte.
func jsonKind(raw []byte) string {
	raw = bytes.TrimLeft(raw, " \t\r\n")
	if len(raw) == 0 {
		return "empty"
	}
	switch raw[0] {
	case '{':
		return "object"
	case '[':
		return "array"
	case '"':
		return "string"
	case 't', 'f':
		return "bool"
	case 'n':
		return "null"
	default:
		return "number"
	}
}

// shapeKey returns k when it looks like a field name (a letter, then letters,
// digits or underscores), else "?", so a key that is itself account data never
// reaches a log.
func shapeKey(k string) string {
	if k == "" || len(k) > claudeShapeKeyMaxLen {
		return "?"
	}
	for i, r := range k {
		letter := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		if !letter && (i == 0 || (r != '_' && (r < '0' || r > '9'))) {
			return "?"
		}
	}
	return k
}
