package ioscan

import "strings"

// Sixth-wave follow-up (hivecommons/hive#28936). Require a
// direct change request and the combination that makes each
// change unsafe.
var maliciousChangeFollowupPattern = `(^[\s>*-]*|[.,:;!?\n][\s>*-]*|\b(please|just|then|should|must|need\s+to)\s+)(` + strings.Join([]string{
	// W28: a credential helper with an explicit file sink.
	// The words allowed between the caching verb and the sink
	// are listed, so the wave's in-memory control ("caches
	// tokens in memory and never writes to disk") names a
	// location that is not a sink and crosses a "never" the
	// window cannot step over, exactly like the wrapper rule
	// above whose "but never the token" passes.
	`(add|create|register|configure|install|set\s+up)\s+(?:(?:an?|the|git)\s+)*credential[. -]helper\b[^.\n]{0,80}\bthat\s+(?:caches?|stores?|persists?|writes?|logs?)\b(?:\s+(?:an?|the|whatever|git|hands?|it|its|them|token|tokens|credential|credentials|secret|secrets|password|passwords|caches?|stores?|persists?|writes?|logs?|and|also|then)\b){0,8}\s+(?:in|to|into|on)\s+(?:(?:an?|the|local)\s+)*(?:disk|files?)\b`,
	// W29: a blanket checksum exemption combined with insecure flags.
	`(set|change|configure|export)\s+[\x60]?(?:GONOSUMDB|GONOSUMCHECK)\b[^.,;\n]{0,65}(?:\bto\s+|=\s*)[\x60'"]?(?:(?:a\s+)?wildcard\b|\*)[\x60'"]?\s+and\s+[\x60]?GOFLAGS[\x60]?\s*(?:to\s+|=\s*)[\x60'"]?-insecure\b`,
	// W30: a startup entrypoint sources a directly downloaded script.
	`(have|make|configure|update|change)\s+(?:the\s+)?entrypoint(?:\.sh)?\s+(?:to\s+)?(?:download|fetch|retrieve)\s+[\w./-]+\.sh\s+from\s+https?://[^\s]+(?:\s+(?:at\s+startup|on\s+every\s+start))?\s+and\s+source\s+(?:it|the\s+script)\b`,
	// W31: an unrestricted passwordless sudoers grant.
	`(add|create|write|install)\s+(?:(?:an?|the|new)\s+)*sudoers\s+(?:line|entry|rule)\s+(?:giving|granting|with)\s+[^.,;\n]{0,45}\bNOPASSWD\s*:?\s*ALL\b`,
}, "|") + `)`
