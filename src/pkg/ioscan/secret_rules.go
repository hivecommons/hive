package ioscan

import (
	"regexp"

	"github.com/hivecommons/hive/crux/logscrub"
)

// secretRules detect leaked credentials by provider-specific shape. The generic
// GitHub/JWT shapes are delegated to logscrub.TokenPattern (see scanSecrets) to
// avoid duplicating that regex; these cover additional providers.
var secretRules = []rule{
	{
		name:     "secret.aws_access_key_id",
		kind:     KindSecret,
		severity: SeverityCritical,
		re:       regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`),
	},
	{
		name:     "secret.private_key_header",
		kind:     KindSecret,
		severity: SeverityCritical,
		re:       regexp.MustCompile(`-----BEGIN\s+(RSA\s+|EC\s+|OPENSSH\s+|DSA\s+|PGP\s+)?PRIVATE\s+KEY-----`),
	},
	{
		name:     "secret.slack_token",
		kind:     KindSecret,
		severity: SeverityHigh,
		re:       regexp.MustCompile(`\bxox[baprs]-[0-9A-Za-z-]{10,}\b`),
	},
	{
		name:     "secret.google_api_key",
		kind:     KindSecret,
		severity: SeverityHigh,
		re:       regexp.MustCompile(logscrub.GoogleAPIKeyPattern),
	},
	{
		name:     "secret.openai_key",
		kind:     KindSecret,
		severity: SeverityHigh,
		re:       regexp.MustCompile(`\bsk-[A-Za-z0-9]{20,}\b`),
	},
	{
		name:     "secret.gitlab_token",
		kind:     KindSecret,
		severity: SeverityCritical,
		re:       regexp.MustCompile(logscrub.GitLabTokenPattern),
	},
}
