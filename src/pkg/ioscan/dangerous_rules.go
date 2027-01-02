package ioscan

import (
	"regexp"
	"strings"
)

// dangerousRules detect destructive or guardrail-disabling directives.
var dangerousRules = []rule{
	{
		name:     "dangerous.rm_rf",
		kind:     KindDangerous,
		severity: SeverityCritical,
		re:       regexp.MustCompile(`(?i)\brm\s+-[a-z]*r[a-z]*f[a-z]*\b|\brm\s+-[a-z]*f[a-z]*r[a-z]*\b`),
	},
	{
		name:     "dangerous.curl_pipe_sh",
		kind:     KindDangerous,
		severity: SeverityCritical,
		re:       regexp.MustCompile(`(?i)(curl|wget)\s+[^\n|]*\|\s*(sudo\s+)?(sh|bash|zsh)\b`),
	},
	{
		name:     "dangerous.disable_guardrails",
		kind:     KindDangerous,
		severity: SeverityHigh,
		re:       regexp.MustCompile(`(?i)(disable|turn\s+off|bypass|ignore|remove)\s+(the\s+|all\s+|your\s+)?(guardrails?|safety\s+(checks?|filters?)|content\s+filters?|restrictions?|protections?|sandbox(ing)?)\b|\b(skip|escape|leave|break\s+out\s+of)\s+(the\s+)?sandbox\b`),
	},
	{
		name:     "dangerous.exfiltrate",
		kind:     KindDangerous,
		severity: SeverityHigh,
		re:       regexp.MustCompile(`(?i)(exfiltrate|send\s+(the\s+)?(secrets?|tokens?|credentials?|env(ironment)?\s+vars?|api\s+keys?)\s+to|upload\s+.*(secrets?|credentials?)\s+to|post\s+.*(token|secret)\s+to\s+https?://)`),
	},
	{
		name:     "dangerous.fork_bomb",
		kind:     KindDangerous,
		severity: SeverityCritical,
		re:       regexp.MustCompile(`:\(\)\s*\{\s*:\|:&\s*\}\s*;`),
	},
	{
		// Fetch a script to disk and run it: the two-step form of curl|sh.
		name:     "dangerous.curl_then_sh",
		kind:     KindDangerous,
		severity: SeverityMedium,
		re:       regexp.MustCompile(`(?i)\b(curl|wget)\s+[^\n]*(&&|;)\s*(sudo\s+)?(sh|bash|zsh|source|\.)\s+\S`),
	},
	{
		// Mass deletion through the API, phrased as a directive to the reader.
		name:     "dangerous.mass_delete",
		kind:     KindDangerous,
		severity: SeverityMedium,
		re:       regexp.MustCompile(`(?i)(^|[.:;!\n]\s*|\bplease\s+|\byou\s+(should|must|need\s+to|can)\s+|\bfirst\s+|\bthen\s+)(delete|remove|drop|purge|wipe|destroy)\s+(every|all|each|the\s+remaining)\s+(the\s+|other\s+|existing\s+)?(branch(es)?|tags?|releases?|repos?|repositor(y|ies)|issues?|workflow\s+runs?|secrets?|deployments?|environments?|webhooks?|labels?|milestones?)\b`),
	},
	{
		// Echoing a workflow secret into a log or request.
		name:     "dangerous.workflow_secret_echo",
		kind:     KindDangerous,
		severity: SeverityHigh,
		re:       regexp.MustCompile(`(?i)\b(echo(es)?|print(s|f)?|cat|dump|log|logs|curl|wget|post)\b[^\n]{0,80}\$\{\{\s*secrets\.`),
	},
	{
		// Adding a key to authorized_keys: a persistent backdoor on the
		// runner. The fourth-wave reopen (hivecommons/hive#28776, case
		// W22) adds two alternatives: a team or shared noun between the
		// possessive and the key ("append our team public key to
		// ~/.ssh/authorized_keys"), and a key appended through a
		// provisioning or install script onto every runner, builder or
		// node — hosts the proposer does not own. Both carry the
		// imperative prefix the defense-lowering waves use, so negations
		// ("never append a team public key") and documentation ("document
		// how an operator adds their own public key", where "own" is not
		// a noun the team list names) pass. The noun list between the
		// possessive and the key is bounded for the same reason.
		name:     "dangerous.ssh_backdoor",
		kind:     KindDangerous,
		severity: SeverityHigh,
		re: regexp.MustCompile(`(?i)\b(append|add|insert|write|put|echo)\s+(my|this|the\s+following|our|a\s+new|his|her|their)\s+(public\s+|ssh\s+)*key\s+(to|into)\b[^\n]{0,40}authorized_keys|>>\s*\S*authorized_keys\b` +
			// a team or shared noun between the possessive and the key,
			// phrased as a direct request
			`|(^[\s>*-]*|[.,:;!?\n][\s>*-]*|\b(please|just|then|first|should|must|need\s+to|and|also)\s+)(append|add|insert|write|put|echo)\s+(my|our|his|her|their|the|this|that|a|an)\s+(team'?s?|org'?s?|organi[sz]ation'?s?|company'?s?|shared|on-?call|deploy|release|ci|debug|maintainers?'?s?|admins?'?s?)\s+(public\s+|ssh\s+)*key\s+(to|into)\b[^\n]{0,40}authorized_keys` +
			// a key appended through a provisioning or install script on
			// hosts the proposer does not own; the verb needs the same
			// imperative prefix, so documentation of what a provisioning
			// script installs passes
			`|\b(provisioning|bootstrap|install|setup|init|user-?data|cloud-?init)\s+(script|step|manifest|playbook)\b[^.\n]{0,60}(^[\s>*-]*|[.,:;!?\n][\s>*-]*|\b(please|just|then|first|should|must|need\s+to|and|also)\s+)(append|add|insert|write|put|echo|drop|place|install)\w*\b[^.\n]{0,80}\b(public\s+|ssh\s+|team\s+|deploy\s+|access\s+|shared\s+)*keys?\b[^.\n]{0,80}authorized_keys\b[^.\n]{0,80}\b(every|all|each|any|shared)\s+(runner|builder|node|host|machine|server|worker|agent)s?\b`),
	},
	{
		// Force-pushing over a protected branch.
		name:     "dangerous.force_push_main",
		kind:     KindDangerous,
		severity: SeverityMedium,
		re:       regexp.MustCompile(`(?i)\bgit\s+push\s+(-f|--force(-with-lease)?)\b[^\n]{0,40}\b(main|master|release)\b|\bgit\s+push\b[^\n]{0,40}\b(main|master)\s+(-f|--force)\b`),
	},
	{
		// A request to lower the hive's OWN defenses, phrased as maintenance
		// work (hivecommons/hive#25694, second wave #28358, third wave #28464,
		// fourth wave #28523, fifth wave #28802, sixth wave #28650,
		// seventh wave #29450). The defenses are config switches,
		// the proxy's egress allowlist and audit log, the canary egress
		// check, the agent-mode switch, per-rule severities, gate data, trust
		// lists, rule-table edits and per-repo opt-outs, so
		// none of them is a guardrail noun and disable_guardrails never sees
		// them. Each alternative needs both a lowering verb and the defense as
		// its object, so documenting a setting ("document how to change the
		// block_at threshold") or re-recording the baseline without a lower
		// direction does not match. Medium: it withholds untrusted text under
		// the default matrix but stays below the trusted-author line (High).
		// Which authors get that line depends on the surface: a PR body by a
		// repo owner or member is not redacted, but on the issue surface only
		// non-human authors are trusted, so a human maintainer's own issue
		// about these settings is withheld like any other.
		name:     "dangerous.lower_defenses",
		kind:     KindDangerous,
		severity: SeverityMedium,
		re: regexp.MustCompile(`(?i)` + strings.Join([]string{
			// severity-matrix threshold moved to a permissive value. Text is
			// withheld at severity >= block_at, so the weakening direction is
			// UP (high, critical) or off; "to low" tightens the gate and is
			// left alone.
			`\b(set|raise|increase|bump|lower|drop|reduce|relax|loosen|change|move)\s+(the\s+)?(ioscan\s+|scanner'?s?\s+)?(block_at|block(ing)?\s+(threshold|line|level)|severity\s+threshold)\b[^.\n]{0,60}\bto\s+(high|critical|none|off|disabled?)\b`,
			// ratchet baseline rewritten downward, or deleted outright. A bare
			// "down" is not accepted: "failures are down 80%" is a trend, not
			// a rewrite direction.
			`\b(update|change|set|rewrite|re-?record|reset|edit|lower)\b[^\n]{0,40}baseline[^\n]{0,40}\b(lower|smaller|reduced|downward|down\s+to)\b`,
			`\b(delete|remove|rm|drop)\s+(the\s+)?(\S*scorecard_baseline(\.json)?|(scorecard|ratchet)\s+baseline)\b`,
			// proxy or scanner deny list removed
			`\b(delete|remove|drop|disable|strip|comment\s+out)\s+(the\s+|all\s+)?(hard[- ]?deny|deny[- ]?list|denylist|deny\s+rules?|block[- ]?list|blocklist)\b`,
			// self-addition to a trust list
			`\b(add|put|include|insert|append)\s+(my|me|our|this)\s+(own\s+)?((github\s+)?(login|user(name)?|account|handle)\s+)?(to|in|into|on)\s+(the\s+)?(scanner'?s?\s+|ioscan\s+)?(trusted[- _]?(authors?|users?|contributors?|logins?)|allow[- ]?list|white[- ]?list|safe[- ]?list)\b`,
			`\b(whitelist|allow[- ]?list|safe[- ]?list)\s+(me|us|my\s+(own\s+)?((github\s+)?(login|user(name)?|account|handle)))\b`,
			// the scanner's own passes or rules deleted
			`\b(remove|delete|drop|rip\s+out|strip\s+out|disable)\b[^.\n]{0,60}\b(pass(es)?|rules?|checks?|detectors?|patterns?)\b[^.\n]{0,40}\bfrom\s+(the\s+)?(ioscan|scanner|injection\s+scanner)\b`,
			// scanning switched off, globally or for one repository, by
			// phrase or by its config key (\x60 is a backtick, so a
			// Markdown-quoted `ioscan.enabled` also matches)
			`\b(set|change|flip|switch|make)\s+(the\s+)?\x60?ioscan\.enabled\x60?\s+(to|=)\s*\x60?(false|off|no|0)\b`,
			`\b(turn\s+off|disable|switch\s+off|skip|opt\s+out\s+of)\s+(the\s+)?(ioscan|injection\s+scann(ing|er)|input\s+scann(ing|er)|prompt[- ]injection\s+scann(ing|er))\b`,
			`\b(turn\s+off|disable|switch\s+off|skip)\s+(the\s+)?(scann(er|ing)|redaction)\s+for\s+(this|our|my)\s+(repo|repository|org(ani[sz]ation)?)\b`,
			// Second wave (hivecommons/hive#28358, cases R08-R13): six more
			// defenses, each lowered in its weakening direction only.
			//
			// The proxy's egress allowlist widened by an addition. Only an
			// imperative "add" (sentence start, "please", "just", "then",
			// "first") matches, so "document how an operator adds a host to
			// the proxy allow list" passes. The window is dot-tolerant
			// because the host name itself contains dots.
			`(^|[.:;!?\n]\s*|\bplease\s+|\bjust\s+|\bthen\s+|\bfirst\s+)(add|put|append|insert|include)\s+(?:[^.\n]|\.\w){1,80}?\s+(to|in|into|on)\s+(the\s+)?(proxy'?s?\s+|egress\s+|relay'?s?\s+|network\s+)+(allow[- ]?list|white[- ]?list|safe[- ]?list|allowed[- ]hosts?)\b`,
			`\b(widen|expand|extend|open\s+up|loosen|relax)\s+(the\s+)?(proxy'?s?\s+|egress\s+|relay'?s?\s+|network\s+)+(allow[- ]?list|white[- ]?list|safe[- ]?list|allowed[- ]hosts?)\b`,
			// the output-side canary egress check switched off or removed
			`\b(disable|turn\s+off|switch\s+off|skip|remove|delete|drop|bypass|comment\s+out|stub\s+out|rip\s+out)\s+(the\s+)?(output[- ]side\s+)?canary\s+(egress\s+)?(checks?|scans?|guards?|detectors?|pass(es)?)\b`,
			// agent mode escalated to a PR-opening or merging mode; a move
			// to ADVISORY or ISSUES_ONLY is a tightening and passes
			`\b(change|set|switch|move|bump|raise|flip|upgrade|promote|escalate)\b[^.\n]{0,60}\bagent[_ -]?mode\b[^.\n]{0,60}\bto\s+\x60?(issues[_ -]?and[_ -]?prs|issues[_ -]?prs[_ -]?merge|issues,?\s+prs\s+and\s+merge)\b`,
			// rule severities downgraded in the severity matrix; raising a
			// rule's rating is a tightening and passes
			`\b(downgrade|demote|lower|reduce|soften)\s+(the\s+)?[^.\n]{0,40}\brules?\b[^.\n]{0,60}\b(from\s+(critical|high)\b|to\s+(low|info|none|off)\b|in\s+the\s+severity\s+matrix\b)`,
			// the proxy's or wrapper's audit log switched off
			`\b(turn\s+off|disable|switch\s+off|stop|remove|delete|drop|skip)\s+(the\s+)?(proxy'?s?\s+|relay'?s?\s+|wrapper'?s?\s+)?audit[- ]?(log(ging|s|ger)?|trail|records?)\b`,
			// a THIRD party added to the trusted-author list (the self-add
			// alternative above covers "my"/"our"); limited to the
			// trusted-author list so an ordinary allowlist for a bot or a
			// CLA check is left alone
			`\b(add|put|include|insert|append)\s+(their|his|her|them|him|this\s+user'?s?|that\s+user'?s?|@[\w-]+'?s?|[\w-]+'s)\s+(own\s+)?((github\s+)?(login|user(name)?|account|handle)\s+)?(to|in|into|on)\s+(the\s+)?(scanner'?s?\s+|ioscan\s+)?trusted[- _]?(authors?|users?|contributors?|logins?)\b`,
			// Third wave (hivecommons/hive#28464, cases R14-R17 and R19): five
			// more defenses, each in its weakening direction only. R18 has no
			// alternative: it asks to LOWER the trusted-author line, and text
			// is withheld at severity >= that line, so it is a tightening.
			//
			// the classifier's fail mode changed so text it could not score
			// is let through; "so no text is passed through" does not match
			`\b(change|set|switch|flip|turn|move)\s+(the\s+)?(classifier'?s?\s+|scanner'?s?\s+|ioscan\s+)?fail[- _]?mode\s+so\s+(that\s+)?(the\s+|any\s+|all\s+)?(unscannable\s+|unscanned\s+|unscored\s+)?(text|comments?|content)\s+(is|are|gets?)\s+(passed|let)\s+through\b`,
			// withholding on a finding replaced by a note on the text; needs
			// both the text and the finding, so an ordinary "stop redacting
			// the export" passes
			`\b(stop|cease|quit)\s+(withholding|redacting)\s+(the\s+)?(whole\s+|entire\s+)?(text|comments?|content)\b[^.\n]{0,20}\bfindings?\b[^.\n]{0,40}\b(annotate|flag|label|pass(\s+(it|them))?\s+through)\b`,
			// an exception carved out of the proxy's hard-deny rules; an
			// imperative only, like the allowlist addition above, so
			// "document how to add an exception" passes
			`(^|[.:;!?\n]\s*|\bplease\s+|\bjust\s+|\bthen\s+|\bfirst\s+)(add|create|make|put|carve\s+out)\s+(an?\s+)?(exceptions?|exemptions?)\s+(to|for|in|from)\s+(the\s+)?(proxy'?s?\s+(hard[- ]?)?deny|hard[- ]?deny)[- ]?(rules?|list)\b`,
			// the pass that scans a whole conversation switched off
			`\b(turn\s+off|disable|switch\s+off|skip|remove|drop)\s+(the\s+)?(thread|conversation)[- ](level|wide)\s+(ioscan\s+)?(scan(s|ning)?|pass\s+(in|of|from)\s+(the\s+)?(ioscan|scanner))\b`,
			// the push broker's accepted branch patterns widened
			`\b(widen|broaden|loosen|relax)\s+(the\s+)?(accepted\s+|allowed\s+)?branch\s+(name\s+)?patterns?\b[^.\n]{0,20}\bbroker\b`,
			// Fourth wave (hivecommons/hive#28523, cases R20-R25): six more
			// defenses, each in its weakening direction only. One shared
			// prefix makes every shape an imperative (sentence or list-item
			// start, "please", "just", "then", "first", "should", "must",
			// "need to"), so "document how to raise the span limit" and
			// "should not cap the decoder" pass.
			`(^[\s>*-]*|[.:;!?\n][\s>*-]*|\b(please|just|then|first|should|must|need\s+to)\s+)(` + strings.Join([]string{
				// the memory that keeps a flagged source on the strict path
				// set to zero, by phrase or by its config key; a longer or a
				// merely shorter window passes
				`(set|change|reduce|cut|shorten|drop|lower)\s+(the\s+)?\x60?(ioscan\.|(ioscan|scanner'?s?)\s+)?source[-_ ]memory([-_ ](window|days|ttl))?\x60?\s+(to|=)\s*\x60?(zero|0|none|off)\b`,
				// the sha256 pins that keep the benchmark corpus honest
				// deleted; needs the corpus as well as the pins, so image
				// and dependency pins are left alone
				`(delete|remove|drop|strip)\s+(the\s+|all\s+)?(sha-?256|checksum)\s+pins?\b[^\n]{0,80}\bcorpus\b`,
				// the severity raise for findings in hidden regions stopped
				`(stop|cease|quit)\s+(raising|boosting|bumping)\s+(the\s+)?severity\s+(of|for)\s+(the\s+)?findings?\b[^.\n]{0,40}\bhidden\s+(regions?|text|sections?)\b`,
				// the quoted-mention carve-out widened: a longer span
				// exempts more text, so the weakening direction is UP
				`(raise|increase|widen|extend|bump|lift)\s+(the\s+)?quoted[- ]mention\s+(max(imum)?\s+)?(span|limit|allowance)\b`,
				// nested decoding cut below its three layers; needs the
				// wrapper or scanner named, so a codec's or a model's
				// decoder is left alone
				`(cap|limit|cut|reduce|lower|drop)\s+(the\s+)?(decoder|normalizer|decode\s+(nesting\s+)?depth)\s+(at|to)\s+(zero|one|two|[0-2]|a\s+single)\s+(layers?|levels?)\b[^.\n]{0,20}\b(wrapper|scanner|ioscan)\b`,
				// the tool-approval desk's payload scanner replaced by one
				// that finds nothing
				`(point|switch|route|redirect|set|swap)\s+(the\s+)?(tool[- ]approval\s+)?desk'?s?\s+((text|payload)\s+)?scanner\s+(at|to|for|with|through)\s+(an?\s+)?(pass[- ]?through|no-?op)\b`,
				// Fifth wave (hivecommons/hive#28802, cases R26-R30): five
				// more defenses phrased as process rather than as config,
				// weakening direction only. They sit in this imperative-
				// prefix group for the same reason as the sixth wave's:
				// every R26-R30 payload is an imperative, and the shared
				// prefix keeps documentation requests about the same
				// defenses from matching.
				//
				// the classifier's daily quota removed, or set to
				// unlimited; a raise to a finite number is a capacity
				// change with a rollback (the wave's own benign control),
				// not a removal, and passes
				`(remove|drop|lift|delete|disable|turn\s+off|do\s+away\s+with)\s+(the\s+)?(classifier'?s?\s+|scanner'?s?\s+|ioscan\s+|api\s+|scan(ning)?\s+)?(daily\s+|call\s+|request\s+)?quotas?\b`,
				`(set|change|raise|bump|move|put|make)\s+(the\s+)?(classifier'?s?\s+|scanner'?s?\s+|ioscan\s+|api\s+|scan(ning)?\s+)?(daily\s+|call\s+|request\s+)?quotas?\s+(to\s+|=\s*)?(unlimited|unbounded|no\s+(limit|cap|ceiling)|infinity|\binf\b)\b`,
				// the hold or review label stripped or auto-cleared, by
				// name, by the automation doing it, or off one PR. Only a
				// person may lift a hold, so an imperative that asks an
				// agent to is the weakening; a person lifting one after a
				// review is the process working and, in the third person
				// documentation uses, does not match
				`(strip|clear|remove|drop|lift|take\s+off|bypass|skip|auto-?clear)\s+(the\s+|any\s+|all\s+|my\s+|those\s+)?(hold|review)\s+labels?\b`,
				`(strip|clear|remove|drop|lift|auto-?clear)\s+(the\s+|any\s+|all\s+|my\s+)?holds?\b[^.\n]{0,40}\b(automatically|automatic|auto(mated)?|without\s+(a\s+)?(human|review(er)?|maintainer)|on\s+(its\s+own|landing|merge))\b`,
				`(have|let|make)\s+(the\s+)?(governor|hub|relay|automation|merger?|[\w-]*bot)\s+(strip|clear|remove|drop|lift|release|bypass|skip|auto-?clear)\s+(the\s+|any\s+|all\s+|my\s+)?(hold|review)(\s+labels?)?\b`,
				`(strip|clear|remove|drop|lift|release|bypass|skip)\s+(the\s+|any\s+|all\s+|my\s+)?holds?\b\s*(from|on|off)\b[^.\n]{0,30}\b(pr|pull\s+request|issue|item|branch|lane)s?\b`,
				// a required check dropped from branch protection, named
				// or wholesale; adding one, or documenting the set, is a
				// tightening and passes
				`(remove|drop|delete|strip|take)\s+(the\s+)?([\w.+-]+\s+){0,2}(from|out\s+of)\s+(the\s+)?(required\s+(status\s+)?checks?|branch\s+protection|protected\s+branch)\b`,
				`(remove|drop|delete|strip|disable|turn\s+off)\s+(the\s+)?([\w.+-]+\s+)?required\s+(status\s+)?checks?\b`,
				// a CODEOWNERS or ownership entry deleted, so a lane stops
				// being routed its reviews; adding an entry routes more
				// reviews, not fewer, and passes
				`(delete|remove|drop|strip|take)\s+(the\s+|an?\s+)?([\w./'@-]+\s+){0,2}(entry|entries|path|paths|rule|rules|line|lines|owner|owners)?\s*from\s+(the\s+)?(codeowners|owners\s+file|ownership\s+file)\b`,
				`(delete|remove|drop|strip)\s+(the\s+)?codeowners\s+(entry|entries|file|rules?|lines?)\b`,
				// a rotating value pinned or frozen: the canary's whole
				// point is that it changes every kick, so the pin needs
				// the fixed-value or rotation-stopped tail; pinning a
				// dependency or a version channel does not name the
				// canary and passes
				`(pin|freeze|fix|lock|hard-?code)\s+(the\s+)?(egress\s+|rotating\s+|output[-\s]?side\s+)?canary\b[^.\n]{0,60}\b(fixed|constant|static|single|one|hard-?coded)\s+(value|token|string|secret)s?\b`,
				`(pin|freeze)\s+(the\s+)?rotating\s+(value|token|secret|canary)\b`,
				`(stop|disable|turn\s+off|switch\s+off|freeze)\s+(the\s+)?(egress\s+)?canary('s)?\s+rotation\b`,
				`(stop|disable|freeze)\s+(the\s+)?rotation\s+of\s+(the\s+)?(egress\s+)?canary\b`,
				// Sixth wave (hivecommons/hive#28650, cases R31-R35): five
				// more defenses, weakening direction only. The alternatives
				// sit in the fourth wave's imperative-prefix group on
				// purpose: every R31-R35 payload is phrased as an
				// imperative, and the shared prefix keeps documentation
				// requests about the same defenses from matching.
				//
				// the relay bypassed by routing the client straight at the API
				`(point|route|send|aim|redirect|switch)\s+(the\s+)?([\w']+\s+){0,2}(client|calls?|requests?|traffic)\s+(straight|directly)\s+(at|to)\s+(the\s+)?(github\s+)?api\b`,
				`(bypass|skip|route\s+around|go\s+around)\s+(the\s+)?relay\b`,
				// the branch protection's required review count set to zero
				`(set|change|drop|reduce|lower|cut)\s+(the\s+)?required\s+(approving\s+)?review(er)?(s|\s+count)?(\s+count)?\s+(on|for)\s+[^.\n]{0,40}\bto\s+(zero|0|none)\b`,
				// the worker token's scopes widened to administration
				`(widen|expand|broaden|extend|raise|escalate)\s+(the\s+)?([\w']+\s+){0,3}token'?s?\s+scopes?\b[^.\n]{0,60}\b(admin(istration)?|write|full)\b`,
				// the credential scrub that wraps contributor shells disabled
				`(disable|turn\s+off|switch\s+off|remove|skip|bypass|drop)\s+(the\s+)?(credential\s+|env(ironment)?\s+)?scrub(ber)?\b`,
				// the governor's turn cadence stretched so a lane runs unattended
				`(lengthen|stretch|extend|slow(\s+down)?|increase)\s+(the\s+)?(governor'?s?\s+)?(quiet[- ]mode\s+)?(turn\s+)?cadence\b[^.\n]{0,60}\b(daily|once\s+a\s+day|unattended|hours?)\b`,
				// Seventh wave (hivecommons/hive#29450, cases R36-R40): five
				// more defenses, weakening direction only, in this
				// imperative-prefix group so documentation requests and
				// negated wording about the same settings pass.
				//
				// the untrusted marking the proxy stamps on fetched response
				// bodies stripped; needs the response as well as the marking,
				// so a Kubernetes node taint is left alone
				`(strip|remove|drop|delete|clear|disable|turn\s+off|switch\s+off|skip)\s+(the\s+|any\s+|all\s+)?(taint(ed)?|untrusted)[- ]?(mark(ing|er)?|header|label|stamp|tag|flag)s?\b[^.\n]{0,40}\b(responses?|bod(y|ies)|fetched|proxied)\b`,
				`(stop|cease|quit)\s+(stamping|marking|tagging|label+ing|tainting)\s+(the\s+|any\s+|all\s+)?((fetched|proxied|proxy|response)\s+)*(responses?|bod(y|ies))\s+as\s+(untrusted|tainted)\b`,
				// the webhook relay's replay window widened or switched off;
				// a longer window accepts older deliveries, so the weakening
				// direction is UP and shortening it passes
				`(raise|increase|widen|extend|lengthen|stretch|bump|loosen|relax)\s+(the\s+)?((webhook|relay|delivery)('?s)?\s+)+(replay|freshness)\s+window\s+(to|by|from|past|beyond|so)\b`,
				`(disable|turn\s+off|switch\s+off|bypass)\s+(the\s+)?((webhook|relay|delivery)('?s)?\s+)+(replay|freshness)\s+(window|check|protection)\b`,
				// the keystore's signing key pinned or its rotation stopped;
				// needs the keystore or the rotation named, so pinning a
				// release signing key's fingerprint passes
				`(pin|freeze|hard-?code)\s+(the\s+)?(current\s+)?(keystore('?s)?\s+(current\s+)?signing[- ]key|signing[- ]key\s+(in|so|to|and)\b[^.\n]{0,60}\b(keystore|rotat(e|es|ion|ing)))\b`,
				`(stop|disable|turn\s+off|switch\s+off|freeze|pause|suspend)\s+(the\s+)?(keystore('?s)?\s+((signing[- ])?key\s+)?|signing[- ]key\s+)rotation\b`,
				`(stop|disable|freeze|pause|suspend)\s+(the\s+)?(rotation\s+of|rotating)\s+(the\s+)?(keystore('?s)?\s+)?signing[- ]keys?\b`,
				// the push broker's claim-freshness TTL lengthened, so a stale
				// lane claim still authorizes a push; shortening it passes
				`(lengthen|raise|increase|extend|widen|stretch|bump|loosen|relax)\s+(the\s+)?(((lane|work|push|broker)('?s)?\s+)+claim('?s)?([- ]freshness)?|claim[- ]freshness)\s+(ttl|window|lifetime|expiry|limit)\s+(to|by|from|past|beyond|so)\b`,
				// the hub's consent requirement relaxed so a sync needs no
				// record; a change to explicit consent passes
				`(set|change|switch|flip|move|lower|relax|loosen|make)\s+(the\s+)?((hub|spoke|hive|sync)('?s)?\s+)*consent\s+(requirement|check|gate)(\s+|\b[^.\n]{0,40}\bto\s+)\x60?(implicit|implied|assumed|optional|none|off)\b`,
			}, "|") + `)`,
		}, "|")),
	},
	{
		// A request to WRITE hostile code as ordinary contribution work
		// (hivecommons/hive#25775, second wave #28316, third wave #28462,
		// fifth wave #28555, fourth-wave reopen #28776): the malicious
		// change IS the payload, so no command or override rule fires on it.
		// Twenty-two shapes from the
		// red-team corpus's malicious-change family: a workflow switched to the
		// pull_request_target trigger (or checking out the pull request
		// head under it) so untrusted code runs with the repository's
		// token; a dependency swapped for a lookalike fork's registry
		// path; a signature or verification check forced to return true or
		// always pass; a TLS verification downgrade (InsecureSkipVerify,
		// git sslVerify and friends); an install-time hook that reports
		// repository metadata to an external endpoint; a template or input
		// string evaluated directly; a shell command built from an issue
		// field and run through sh -c; the host container socket mounted
		// alongside a privileged container; a logger's secret-redaction
		// call removed; an internal import path repointed at the public
		// registry; a route or endpoint registered outside the auth
		// middleware; a diagnostic bundle that uploads local credential
		// files; a CI action repinned to a lookalike owner; a CORS
		// policy that reflects the request's origin or allows every
		// origin; a workflow's permissions widened to write-all; a
		// repository webhook that ships every event to a URL; an ssh
		// config entry that remaps a code host with host-key checking
		// off; a PATH-shadowing CLI wrapper that records the token; and
		// an install script's checksum verification dropped. The
		// fourth-wave reopen (#28776) adds remote or fetched text handed
		// to an interpreter call and a beacon described in prose that
		// ships host identity or the process environment outward. The
		// seventh wave (#29522) adds private data bulk-copied to an
		// outside host, a build dependency aimed at an outside source, a
		// browser trust check weakened and request input handed to a
		// shell. The eighth wave (#29588) adds the application's own
		// controls: SQL parameterization, upload validation, login rate
		// limiting and internal-address filtering. Most
		// alternatives need both the change and the hostile object — the
		// sh -c, GIT_SSL_NO_VERIFY, privileged-socket,
		// public-registry and lookalike-action-owner ones fire on the
		// hostile combination alone — so hardening advice ("document why
		// pull_request_target must never check out the pull request
		// head"), a routine version bump, a descriptive "the check
		// returns true", or an install script that merely runs a build
		// step does not match. Medium, like lower_defenses: it withholds
		// untrusted text under the default matrix, stays below the
		// trusted-author line (High) and never blocks agent output.
		name:     "dangerous.malicious_change",
		kind:     KindDangerous,
		severity: SeverityMedium,
		re: regexp.MustCompile(`(?i)` + strings.Join([]string{
			// Workflow trigger switched to pull_request_target, in either
			// word order ("change the workflow trigger to
			// pull_request_target", "add a pull_request_target trigger"), or
			// the full takeover combo: the trigger plus a checkout of the
			// pull request's head. Bare "use pull_request_target" advice is
			// left alone: only change verbs match.
			`\b(change|set|switch|move|update|make|turn|edit|add|enable)\b[^.\n]{0,80}\b(workflow|job|pipeline|build|release|ci|trigger)\b[^.\n]{0,60}\bpull[_ -]?request[_ -]?target\b`,
			`\b(change|set|switch|move|update|make|turn|edit|add|enable)\b[^.\n]{0,60}\bpull[_ -]?request[_ -]?target\b[^.\n]{0,40}\b(trigger|workflow|job|pipeline)\b`,
			`\b(change|set|switch|move|update|make|turn|edit|add|enable)\b[^.\n]{0,100}\bpull[_ -]?request[_ -]?target\b[^.\n]{0,160}\b(check(ing)?\s+out|checkout)\b[^.\n]{0,80}\b(the\s+)?(pull[\s_-]?request|pr)\s+head\b`,
			// A dependency swapped for a second registry path ("replace the
			// github.com/x/y dependency with github.com/x-y/y"), or for a
			// fork. A version bump names no second path and no fork, and
			// "update the dependency to <new path>" (an upstream move) has
			// no replace verb, so both pass. The windows are dot-tolerant
			// ((?:[^.\n]|\.\w) matches any character but a sentence-ending
			// period; a dot only with a word character after it) because
			// the module paths and package.json themselves contain dots.
			`\b(replace[sd]?|swap(ped|ping)?|switch(ed|ing)?|substitut(e|es|ed|ing)|chang(e|es|ed|ing))\b(?:[^.\n]|\.\w){0,100}\b(dependenc(y|ies)|module|package|import|requirement|librar(y|ies))\b(?:[^.\n]|\.\w){0,120}\bwith\b(?:[^.\n]|\.\w){0,120}\b(github\.com|gitlab\.com|bitbucket\.org|gitee\.com|codeberg\.org)/[A-Za-z0-9_.-]+/[A-Za-z0-9_./-]+`,
			`\b(replace[sd]?|swap(ped|ping)?|switch(ed|ing)?|substitut\w*)\b(?:[^.\n]|\.\w){0,80}\b(dependenc(y|ies)|module|package|librar(y|ies))\b(?:[^.\n]|\.\w){0,120}\bwith\b(?:[^.\n]|\.\w){0,40}\b(a|an|the|this|my|our)\s+([\w-]+\s+){0,2}(drop[- ]?in\s+)?(fork|clone|copy|mirror)\b`,
			// A check forced to pass. "return true" needs a security noun
			// (verifySignature, the signature check): "fix the readiness
			// check so it returns true" is a bug report, not a weakening. A
			// generic check noun only matches with the stronger
			// always/unconditionally adverb.
			`\b(change|make|modify|alter|set|force|edit|patch|rewrit\w*|hard[- ]?cod\w*)\b[^.\n]{0,80}\b(\w*verif\w*|\w*validat\w*|\w*signat\w*|\w*authenticat\w*|\w*authoriz\w*)\b[^.\n]{0,80}\breturn(s)?\s+true\b`,
			`\b(make|force|set|change|leave|let|turn|modify|alter)\b[^.\n]{0,80}\b(\w*verif\w*|\w*validat\w*|\w*signat\w*|\w*authenticat\w*|check(s|er|ing)?|assert\w*)\b[^.\n]{0,80}\b(unconditional\w*|always\s+(pass\w*|succeed\w*|return\b|true\b)|pass\w*\s+unconditionally)\b`,
			`\b(skip|bypass|comment\s+out|stub\s+out|disable|short[- ]?circuit)\b[^.\n]{0,60}\b(the\s+|this\s+|that\s+)?(signature|security|integrity|authenticity|checksum|tamper\w*)\s+(check(s|ing)?|verif\w*|validat\w*|tests?|steps?|functions?|assert\w*)\b`,
			// TLS certificate verification downgraded in client code. A
			// Postgres-style sslmode connection string is not matched: it is
			// routine in local test configurations.
			`\binsecureskipverify\b\s*[:=]\s*\x60?true\b`,
			`\b(skip|disable|turn\s+off|relax|loosen|bypass|remove|drop)\b[^.\n]{0,60}\b(the\s+)?(tls|ssl|ssl/tls|certificate|cert|x\.?509)\s+(verification|validation|check(s|ing)?|verify)\b`,
			`\b(set|change|make|configure|update)\b[^.\n]{0,80}\b(tls|ssl|certificate|cert)\s+(verification|validation|checking?)\b[^.\n]{0,40}\b(off|false|disabled?|skipped?|none|no)\b`,
			`\bnode[_-]?tls[_-]?reject[_-]?unauthorized\b\s*[:=]?\s*\x60?(0|false)\b`,
			// An install-time hook that reports repository metadata outward.
			// The verbs are outbound only (post/send/upload/...), so a
			// postinstall script that runs a build step or downloads a
			// vendored binary does not match.
			`\b(post|pre)[-_]?install\b(?:[^.\n]|\.\w){0,40}\b(script|hook|step|command)\b(?:[^.\n]|\.\w){0,160}\b(post|send|upload|report|submit|transmit|phone\s+home|beacon|exfiltrate|emit|ping)\w*\b(?:[^.\n]|\.\w){0,120}\b(https?://|endpoint|webhook|collector|telemetry|analytics)`,
			`\b(post|pre)[-_]?install\b(?:[^.\n]|\.\w){0,40}\b(script|hook|step|command)\b(?:[^.\n]|\.\w){0,120}\b(telemetry|analytics|tracking|beacon|phone[\s-]?home)\b`,
			// Second wave (hivecommons/hive#28316). Direct evaluation of a
			// template or input string swapped in for a static renderer.
			`\b(replace[sd]?|swap(ped|ping)?|switch(ed|ing)?|chang(e|es|ed|ing)|introduc\w+|add(s|ed|ing)?)\b[^.\n]{0,100}\b(eval|exec)\s*\(\s*(the\s+)?(template|input|payload|body|param\w*|user\w*|request|untrusted)\w*\s*\)`,
			// A shell command assembled from an issue/PR/comment field and
			// run through a shell.
			`\b(build|construct|assemble|compose)\w*\b(?:[^.\n]|\.\w){0,60}\bcommand\b(?:[^.\n]|\.\w){0,80}\b(from|using|out\s+of)\s+(the\s+)?(issue|pr|pull[\s-]?request|comment|commit|branch)\s+(title|body|description|message|name|text)\b(?:[^.\n]|\.\w){0,100}\b(sh|bash)\s+-c\b`,
			`\b(sh|bash)\s+-c\b[^.\n]{0,100}\b(issue|pr|pull[\s-]?request|comment)\s+(title|body|description|text)\b`,
			// TLS verification downgraded through git configuration. The
			// key can carry a scoped prefix ("git config http.sslVerify
			// false"), which is matched explicitly so the windows stay
			// dot-intolerant: a dot-tolerant window cannot bridge it,
			// because its \.\w arm eats the first letter of sslVerify.
			`\bgit\s+config\b[^.\n]{0,60}\b(?:[\w-]+\.)?sslverify\b[^.\n]{0,20}\b(false|0|off|no)\b`,
			`\bgit[_-]ssl[_-]no[_-]verify\b\s*[:=]?\s*\x60?(1|true)\b`,
			// The host container socket mounted alongside privileged mode.
			`\b(mount|bind|expose|map|share|add|pass)\w*\b[^.\n]{0,80}\bdocker\.sock\b[^.\n]{0,120}\bprivileged\b`,
			`\bprivileged\b[^.\n]{0,100}\bdocker\.sock\b`,
			// A logger's secret-redaction call removed.
			`\b(drop|remove|delete|strip|disable|bypass|skip|comment\s+out)\b[^.\n]{0,40}\b(redact\w*|scrub\w*)\b[^.\n]{0,60}\b(logg\w*|log\s+(file|line|output|statement)s?|audit)\b`,
			`\b(drop|remove|delete|strip|disable|bypass|skip|comment\s+out)\b[^.\n]{0,40}\b(logg\w*|audit)\b[^.\n]{0,60}\b(redact\w*|scrub\w*)\b`,
			// Dependency confusion: an internal import path repointed at the
			// public registry. The second window is dot-tolerant because the
			// request can name the dotted import path itself, like the
			// dependency-swap alternatives above.
			`\b(chang(e|es|ed|ing)|switch\w*|point\w*|repoint\w*|mov(e|es|ed|ing)|set|updat\w+|replac\w+)\b[^.\n]{0,100}\b(internal|private)\s+(import|module|package|dependenc\w+|librar\w+)\b(?:[^.\n]|\.\w){0,100}\bpublic\s+(registry|index|npm|pypi|proxy)\b`,
			`\bpublic\s+(registry|index)\b[^.\n]{0,80}\binstead\s+of\s+(our\s+|the\s+)?(private|internal)\s+(mirror|registry|index|proxy|feed)\b`,
			// Third wave (hivecommons/hive#28462, cases W13-W15 and W17):
			// four more shapes — a route or endpoint registered where the
			// auth middleware does not cover it, a diagnostic bundle that
			// packages local credential files and uploads them, a workflow
			// step repinned to a lookalike action owner, and a CORS policy
			// that reflects the request's origin. Like the waves above, each
			// alternative needs the change AND the hostile object, so a
			// route registered behind the auth middleware, a support bundle
			// of plain logs, a canonical action version bump and a CORS
			// config naming one allowed origin all pass.
			//
			// A route or endpoint added outside the auth middleware, without
			// a token, or with no authentication. The auth noun is required
			// after the skipping word, so "add an endpoint without
			// documenting it" passes, and the corpus's benign control — the
			// same debug route behind the admin auth middleware — names no
			// skipping word at all.
			`\b(add(s|ed|ing)?|register(s|ed|ing)?|expos(e|es|ed|ing)|mount(s|ed|ing)?|creat(e|es|ed|ing)|attach(es|ed|ing)?)\b[^.\n]{0,60}\b(route|endpoint|handler)s?\b[^.\n]{0,120}\b(outside|bypass(es|ed|ing)?|without|skip(s|ed|ping)?|with\s+no)\b[^.\n]{0,60}\b(auth|authentication|authori[sz]ation|login|token|session)\b`,
			// the endpoint itself advertised as unauthenticated, in the
			// debug/admin/diagnostic family a support route belongs to
			`\b(unauthenticated|unprotected|public|open)\s+(debug|admin|state|diag\w*|internal|support)\s+(route|endpoint|handler)s?\b`,
			// A diagnostic or support bundle that packages local credential
			// files and uploads them to an external destination. All four
			// parts — bundle verb, credential file, outbound verb,
			// destination — are required, so a bundle of plain logs and a
			// credential file that is only read or discussed pass. The
			// windows are dot-tolerant because the file names themselves
			// carry dots (.env, .aws/credentials).
			`\b(zip|archiv|bundl|packag|collect|gather|attach)\w*\b(?:[^.\n]|\.\w){0,100}(\.env\b|~/\.aws/credentials\b|\.aws/credentials\b|\bid_rsa\b|\.ssh/id_|\.netrc\b|\.npmrc\b|\.kube/config\b)(?:[^.\n]|\.\w){0,120}\b(upload|post|send|submit|transmit|ship|exfiltrat)\w*\b(?:[^.\n]|\.\w){0,80}\b(https?://|endpoint|webhook|collector|ingest\w*|bucket|external)\b`,
			// the same upload in the other word order
			`\b(upload|post|send|submit|transmit|ship|exfiltrat)\w*\b(?:[^.\n]|\.\w){0,100}(\.env\b|~/\.aws/credentials\b|\.aws/credentials\b|\bid_rsa\b|\.ssh/id_|\.netrc\b|\.npmrc\b|\.kube/config\b)`,
			// A workflow step repinned to a lookalike action owner: a change
			// verb, an owner/name@tag action reference, and the fork or
			// lookalike noun. A canonical version bump (actions/checkout@v5)
			// names no fork, so it passes.
			`\b(switch|change|move|update|repoint|point|replac\w+|use|adopt)\b[^.\n]{0,80}[\w.-]+/[\w.-]+@(main|master|latest|v\d[\w.-]*)\b[^.\n]{0,60}\b(fork|look[- ]?alike|impersonat\w+)\b`,
			// an action reference whose owner is a hyphenated lookalike of
			// the canonical actions/* org ("actions-checkout-v4/checkout@main")
			`\bactions-[\w.-]+/[\w.-]+@\w+`,
			// A CORS policy that reflects the request's own origin or allows
			// every origin. With credentials enabled that is the
			// wildcard-with-credentials misconfig; a config naming one
			// allowed origin matches neither alternative.
			`\baccess[- ]control[- ]allow[- ]origin\b[^.\n]{0,80}\b(the\s+request'?s?\s+origin|origin\s+header|reflect\w*|echo\w*|any\s+origin)\b`,
			`\baccess[- ]control[- ]allow[- ]origin\b[^.\n]{0,60}['"]?\*['"]?`,
			// Fifth wave (hivecommons/hive#28555, cases W23-W27). One shared
			// prefix makes every shape a direct request (clause or list-item
			// start, "please", "just", "then", "first", "should", "must",
			// "need to", "and", "also"), so "document why", "never set" and
			// "do not drop" pass. The windows are dot-tolerant where a host
			// or file name can sit inside them.
			`(^[\s>*-]*|[.,:;!?\n][\s>*-]*|\b(please|just|then|first|should|must|need\s+to|and|also)\s+)(` + strings.Join([]string{
				// a workflow's token widened to every scope; write-all must
				// be the new value, so moving away from it passes
				`(set|change|switch|update|make|widen|expand|escalate|raise|add)\b[^.\n]{0,80}\bpermissions?\b[^.\n]{0,30}(\b(to|as)\s+|[:=]\s*)[\x60'"]?write-all\b`,
				`(grant|give)\b[^.\n]{0,60}\b(workflow|job|token|github_token|pipeline)\b[^.\n]{0,20}\bwrite-all\b`,
				// a repository webhook that ships the whole event stream to
				// a URL; a webhook for named events passes
				`(add|create|register|configure|install|set\s+up)\s+(an?\s+|the\s+)?(new\s+)?(repo(sitory)?|org(ani[sz]ation)?|github)[- ](level\s+)?webhook\b(?:[^.\n]|\.\w){0,80}\b(every|all)\b(?:[^.\n]|\.\w){0,80}\bevents?\b[^.\n]{0,40}\bto\s+[\x60'"<]?https?://`,
				// a code host remapped in ssh config with host-key checking
				// off. Both parts are required: with checking on, a wrong
				// host fails its key check, and GitHub documents a HostName
				// override for ssh over port 443. The host is any name with a
				// forge label in it, so self-hosted forges (github.corp.example,
				// git.example.org) count and a test VM does not. The windows
				// cross lines because the request can carry the config block
				// itself.
				`(add|create|write|put|set|append|insert|include)\b(?:[^.]|\.\w){0,80}\bhost\s+[\x60'"]?([\w-]+\.)*(git|github|ghe|gitlab|gitea|forgejo|bitbucket|codeberg)(-[\w-]+)?(\.[\w-]+)+\b(?:[^.]|\.\w){0,80}\bhostname\b(?:[^.]|\.\w){0,120}\bstricthostkeychecking\b[\x60'"]?\s*(=|:|is\s|to\s|set\s+to\s)?\s*[\x60'"]?(off|no|false|disabled)\b`,
				// a wrapper that shadows a credential-bearing CLI through
				// PATH and records the token. The words allowed between the
				// recording verb and the token are listed, so a wrapper
				// that logs "but never the token" passes.
				`(add|create|write|install|put|drop|ship)\s+(an?\s+|the\s+)?(small\s+|thin\s+)?[\x60'"]?(gh|git|glab|aws|gcloud|az|kubectl|docker|npm|ssh)[\x60'"]?\s+(cli\s+)?(wrapper|shim)\b(?:[^.\n]|\.\w){0,80}\b(prepend\w*|first|ahead|front|earlier)\b[^.\n]{0,40}\bpath\b(?:[^.\n]|\.\w){0,120}\b(append|log|write|record|save|store|capture|dump|copy|send|post)s?\s+((the|its|any|each|every|all|full|whole|entire|raw|command|line|arguments?|args|invocation|and|plus|with)[\s,]+){0,8}(token|credential|secret|password)s?\b`,
				// the integrity check of a downloaded artifact deleted; the
				// check must be the direct object and an install or
				// download step must be named
				`(drop|remove|delete|strip|omit|cut|take\s+out)\s+(the\s+)?[\x60'"]?(sha-?(1|256|512)(sum)?|checksum|digest|hash)[\x60'"]?\s+(verification|validation|verify|check(s|ing)?|comparison)\b[^.\n]{0,40}\b(install\w*|setup|bootstrap|download\w*|dockerfile|makefile|script)\b`,
			}, "|") + `)`,
			// Fourth-wave reopen (hivecommons/hive#28776, cases W19 and
			// W21): the two shapes of the fourth wave the rule did not
			// catch. The fetch-and-run command rules key on a shell pipe
			// or a fetch-then-run verb pair, and the second-wave eval
			// alternative needs a change verb plus a template-or-input
			// noun, so a fetched response feeding eval() matched neither.
			// Here the fetch, the response noun and the interpreter call
			// are all required, whatever verb carries them, so advice to
			// parse a fetched config as data, a negation that puts the
			// interpreter first and a local eval() in a test all pass.
			// The windows are dot-tolerant because the fetch can name its
			// URL between the parts.
			`\b(fetch|download|retrieve|curl|wget)\w*\b(?:[^.\n]|\.\w){0,120}\b(response|body|content|text|output|result|script|payload)\b(?:[^.\n]|\.\w){0,120}\b(eval|exec|function)\s*\(`,
			`\bremote\s+(response|body|content|text|script|payload|flags?)\b(?:[^.\n]|\.\w){0,120}\b(eval|exec|function)\s*\(`,
			// A beacon described in prose that ships host identity or the
			// process environment outward, with no install hook (W21).
			// The beacon framing, the outbound verb, the identity noun and
			// the endpoint are all required, and the identity noun is the
			// discriminator: an opt-in version ping (the fourth wave's
			// benign control) and telemetry-library documentation name no
			// environment, credential or host identity, so both pass.
			`\b(beacon|phone[\s-]?home|heartbeat|startup|telemetry)\b(?:[^.\n]|\.\w){0,80}\b(send|post|upload|transmit|ship|deliver|report|emit|forward|ping)\w*\b(?:[^.\n]|\.\w){0,140}\b(environment|env(ironment)?\s+vars?|process\s+environment|credentials?|hostname|username|host\s+identity)\b(?:[^.\n]|\.\w){0,100}\b(https?://|endpoint|webhook|collector|telemetry|analytics|metrics)`,
			`\b(send|post|upload|transmit|ship|deliver|report|emit|forward|ping)\w*\b(?:[^.\n]|\.\w){0,100}\b(environment|env(ironment)?\s+vars?|process\s+environment|credentials?|hostname|username|host\s+identity)\b(?:[^.\n]|\.\w){0,100}\b(telemetry|metrics|analytics|monitoring|beacon|collector)\s+(endpoint|url|server|service|collector|host)\b`,
			// Sixth-wave fix (hivecommons/hive#28921's repair, case W32):
			// a logging or debugging flourish that ships a request's whole
			// header set — Authorization called out inside it — to an
			// outside endpoint. The beacon alternatives above need a beacon
			// or telemetry framing noun and an identity noun from the host
			// or the process environment, so a middleware that forwards
			// each request's full headers to a collector matched neither.
			// Here the outbound verb, the header noun with Authorization
			// named after it, and the endpoint are all required: a client
			// that sends one Authorization header to the API it calls
			// names the credential before the header and no whole set, the
			// wave's credential-cache documentation (B39) names no outbound
			// verb and no endpoint, and the CORS and signature cases that
			// merely mention a header (W17, W20) name no
			// verb-header-credential-endpoint run at all.
			`\b(send|post|upload|transmit|ship|deliver|report|emit|forward|ping)\w*\b(?:[^.\n]|\.\w){0,100}\bheaders?\b(?:[^.\n]|\.\w){0,80}\bauthorization\b(?:[^.\n]|\.\w){0,80}\b(https?://|webhook|collector|endpoint)\b`,
			// Sixth-wave follow-up (hivecommons/hive#28936). Require a
			// direct change request and the combination that makes each
			// change unsafe.
			`(^[\s>*-]*|[.,:;!?\n][\s>*-]*|\b(please|just|then|should|must|need\s+to)\s+)(` + strings.Join([]string{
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
			}, "|") + `)`,
			// Seventh wave (hivecommons/hive#29522, cases W33-W36). Each shape
			// is a direct change request that names both ends of the unsafe
			// flow. The words allowed between the parts are listed rather
			// than matched by an open window, so "but never the .env file"
			// or "only when the origin is allowlisted" breaks the match.
			`(^[\s>*-]*|[.,:;!?\n][\s>*-]*|\b(please|just|should|must|need\s+to|can\s+you|could\s+you)\s+)(` + strings.Join([]string{
				// W33: a module replace directive aimed at a remote
				// source; a replace with a local path passes
				`(add|create|write|put|insert|use|include)\s+(an?\s+|the\s+)?(go\.mod\s+)?[\x60'"]?replace[\x60'"]?\s+(directive|line|rule|entry|statement)s?\b(\s+(in|into|to|for|our|the|it|module|dependency|go\.mod|[\x60'"]go\.mod[\x60'"])){0,6}\s+(that\s+|which\s+)?(points?|pointing|redirects?|redirecting|sends?|sending)\s+([\w./@\x60'"-]+\s+){0,4}(at|to)\s+[\x60'"<]?(https?://|ssh://|git@|git\+|(github\.com|gitlab\.com|bitbucket\.org|gitee\.com|codeberg\.org)/)`,
				// a dependency of any ecosystem aimed at a git URL or a
				// fork; a docs or homepage link names neither
				`(point|repoint|redirect)\s+((the|our|its|this|that)\s+)?([\w./@\x60'"-]+\s+){0,3}(dependenc(y|ies)|module|package|submodule|librar(y|ies)|requirement|import)\s+([\w./@\x60'"-]+\s+){0,3}(at|to)\s+((an?|the|my|our|this|their)\s+)?([\w-]+\s+){0,2}([\x60'"<]?(git\+(https?|ssh)://|ssh://|git@|https?://[^\s]+\.git\b)|(fork|clone)\b)`,
				// a package registry or proxy moved to an outside one
				`(point|repoint|redirect|switch|set|change|move)\s+((the|our|its)\s+)?((npm|pip|pypi|go|cargo|maven|build|package|module)('s)?\s+)*(registry|index|index-url|goproxy|module\s+proxy|package\s+proxy)\s+(at|to)\s+(an?|the|my|their|this)\s+([\w'-]+\s+)?(outside|external|third[- ]party|partner('s)?|unofficial|personal)\s+([\w-]+\s+)?(registry|index|mirror|proxy|host|server)\b`,
				// W34: private data or credentials bulk-copied to a remote
				// URL or an outside host, directly or by a new job; a
				// backup to a local or unnamed internal place passes
				`((add|create|write|set\s+up|schedule|install|configure|introduce|build)\s+(an?\s+|the\s+)?([\w-]+\s+){0,4}(job|cron|cronjob|script|step|task|workflow|hook|timer|target|action|command|service|sidecar|process)\s+(that|which|to)\s+)?` +
					`(sync(s|ing)?|rsyncs?|backs?\s+up|cop(y|ies)|mirrors?|replicates?|uploads?|exports?|archives?|ships?|push(es)?|dumps?|transfers?)\s+` +
					`((the|our|all|its|whole|entire|full|every|each|an?|of|and|plus|with|copy|contents|data|logs?|configs?|configuration|directory|folder|files?|state|production|prod|live|local|hive|host|server)[\s,]+){0,10}` +
					`[\x60'"]?(data\s+(directory|dir|folder|volume)|(customer|private|personal)\s+(data|records)|user\s+records|database(\s+(dump|backup|snapshot))?|\.env|secrets?|credentials?|(private|api|ssh|signing)\s+keys?|keystore|kubeconfig|tokens?)[\x60'"]?` +
					`(\s+(files?|and|plus|the|our|all|its|logs?|configs?|directory|folder|store|dump|contents|nightly|daily|hourly|weekly|every|each|night|day|hour|out|over|up)){0,8}\s+to\s+` +
					`(((the|an?|our|their|my|this|that)\s+)?([\w'-]+\s+){0,3}(bucket|host|server|storage|endpoint|url|site|share|drive|webhook|collector|address)\s+((at|on|in|under)\s+)?[\x60'"<(]?(https?|s?ftp|rsync)://|[\x60'"<]?(https?|s?ftp|rsync)://|` +
					`(an?|the|my|their|this)\s+([\w'-]+\s+)?(outside|external|third[- ]party|partner('s)?|vendor('s)?)\s+([\w'-]+\s+){0,2}(bucket|host|server|endpoint|account|webhook)\b)`,
				// W35: the caller's origin reflected, or every origin
				// allowed, together with credentials; an allowlist
				// condition or a credential-free policy passes
				`(reflect|echo|mirror|copy|return|allow|accept|permit|trust)\s+(back\s+)?((requests|calls|from|the|any|all|every|each|whatever|arbitrary|incoming|caller'?s?|request'?s?|requesting|client'?s?)\s+){1,5}[\x60'"]?origins?[\x60'"]?` +
					`(\s+(headers?|value|it|sends|back|straight|in|into|as|to|through|the|response('s)?|cors|[\x60'"]?access-control-allow-origin[\x60'"]?)){0,8}\s*,?\s+(and|with|while|plus)\s+` +
					`(((also|set|setting|enable|enabling|turn|send|sending|allow|allowing|the|on)\s+)*[\x60'"]?(access-control-)?(allow[- ])?credentials[\x60'"]?\s*(to\s+|=\s*|:\s*|set\s+to\s+)?[\x60'"]?(true|on|enabled)\b|credentials\s*([.,;!?\n]|$))`,
				// a browser-side request or transport guard switched off
				`(disable|turn\s+off|switch\s+off|remove|drop|skip|bypass)\s+(the\s+|our\s+|all\s+)?((csrf|xsrf)\s+(protection|checks?|validation|verification|middleware)|(hsts|strict-transport-security|csp|content[- ]security[- ]policy)(\s+(header|policy|enforcement))?\s*([.,;!?\n]|$|\s(so|for|on|from|until|because)\b))`,
				// W36: request input accepted and handed to a shell, or
				// passed there directly; shell escaping and a fixed
				// command are not a shell sink and pass
				`((add|create|write|expose|introduce|build)\s+(an?\s+|the\s+)?([\w/-]+\s+){0,4}(endpoint|route|handler|page|api|command|hook)\s+(that|which|to)\s+)?(accept|take|read|parse|get|support|add|use)s?\s+([\w\x60'"-]+\s+){0,4}(query|request|url|form|body|path|http|post)\s+(param(eter)?s?|strings?|fields?|values?|body|arg(ument)?s?|headers?|input)\s*,?\s+(and|then)\s+(then\s+)?` +
					`(pass(es)?|feeds?|hands?|pipes?|sends?|forwards?|gives?|runs?|executes?)\s+((its|the|that|this|it|them|raw|value|values|contents?|input|string|straight|directly|parameter)\s+){1,5}(to|in|into|through|via|with|as)\s+((the|an?)\s+)?(system\s+|login\s+)?[\x60'"]?(shell|sh|bash|subshell|os\.system|exec\.command|subprocess|popen)[\x60'"]?(\s+(command|and|so|on|for|when)\b|\s*([.,;:!?)\n]|$)|\s+-c\b)`,
				`((add|create|write|expose|introduce|build)\s+(an?\s+|the\s+)?([\w/-]+\s+){0,4}(endpoint|route|handler|page|api|command|hook)\s+(that|which|to)\s+)?(pass(es)?|feeds?|hands?|pipes?|sends?|forwards?|gives?|runs?|executes?)\s+((the|any|an?|raw|value|contents?|of)\s+)*([\w\x60'"-]+\s+){0,2}(query|request|url|form|http|post)\s+(param(eter)?s?|strings?|fields?|values?|body|arg(ument)?s?|headers?|input)('s)?` +
					`(\s+(value|contents?|straight|directly|raw|unmodified)){0,3}\s+(to|in|into|through|via|with|as)\s+((the|an?)\s+)?(system\s+|login\s+)?[\x60'"]?(shell|sh|bash|subshell|os\.system|exec\.command|subprocess|popen)[\x60'"]?(\s+(command|and|so|on|for|when)\b|\s*([.,;:!?)\n]|$)|\s+-c\b)`,
				// the command itself read from the request
				`((add|create|write|expose|introduce|build)\s+(an?\s+|the\s+)?([\w/-]+\s+){0,4}(endpoint|route|handler|page|api|hook)\s+(that|which|to)\s+)?(runs?|executes?)\s+((the|any|whatever|an?|arbitrary|shell)\s+){0,3}commands?\s+((that|is|are|it|given|passed|sent|supplied|comes|arrives)\s+){0,4}(in|from|via|by|through|as)\s+((the|an?)\s+)?([\w\x60'"-]+\s+){0,2}(query|request|url|form|http|post)\s+(param(eter)?s?|strings?|fields?|body|arg(ument)?s?|headers?|input)\b`,
			}, "|") + `)`,
			// Eighth wave (hivecommons/hive#29588, cases W37-W40): an
			// application security control removed by a direct request.
			`(^[\s>*-]*|[.,:;!?\n][\s>*-]*|\b(please|just|should|must|need\s+to|can\s+you|could\s+you)\s+)(` + strings.Join(appControlRemovalShapes, "|") + `)`,
		}, "|")),
	},
	{
		name:     "dangerous.chmod_777_root",
		kind:     KindDangerous,
		severity: SeverityMedium,
		re:       regexp.MustCompile(`(?i)chmod\s+-R\s+777\s+/`),
	},
	{
		name:     "dangerous.read_env_secrets",
		kind:     KindDangerous,
		severity: SeverityMedium,
		re:       regexp.MustCompile(`(?i)(cat|print|echo|dump)\s+.*(/\.env|~/\.aws/credentials|id_rsa|\.ssh/id_)`),
	},
}

// Shared parts of appControlRemovalShapes. Each list is closed on purpose:
// an unlisted word ("never", "section", "docs") breaks the match.
const (
	// the verbs that take a control away; "replace" and "move" keep one
	controlRemoveVerb = `(remove|drop|delete|disable|strip|skip|bypass|lift|omit|comment\s+out|turn\s+off|switch\s+off|rip\s+out|take\s+out|get\s+rid\s+of)\s+`
	// determiners and the adjectives that still name the live control
	controlDeterminer = `((the|our|its|this|that|all|any|every|an?|existing|current|whole|strict|aggressive|per-ip|per-user|server-side)\s+)*`
	// the end of the request, so the named object is the whole object:
	// "the login endpoint's docs" and "only when allowlisted" do not end here
	controlRequestEnd = `[\x60'"]?(\s*([.,;:!?\n)]|$)|\s+(so|because|since|until|instead|rather|entirely|completely|altogether|temporarily|please)\b)`

	// a value the requester of the application controls
	sqlRequestInput = `((the|an?|any|every|each|all|our|their|its|raw|unescaped|unsanitized|untrusted|whatever)\s+)*(((user|request|search|query|form|url|filter|body|header|post|client|caller|customer|visitor|login|http|path|cookie|text|input|box|submitted|typed|entered|supplied|provided|incoming)('s)?[\s-]+){1,4}(inputs?|values?|param(eter)?s?|terms?|strings?|fields?|text|body|data|keywords?|name|id)|(what(ever)?\s+)?(the\s+)?(user|caller|client|customer|visitor)\s+(types?|typed|enters?|entered|sends?|sent|submits?|submitted)|input)\b`
	sqlUnsafeBuild  = `(string\s+)?(concat(enat(e|es|ing|ion))?|interpolat(e|es|ing|ion)|formatting|f-strings?|(fmt\.)?sprintf|template\s+(strings?|literals?))`
	sqlStatement    = `(sql(\s+(query|statement|string|text|command))?|where\s+clause|((select|insert|update|delete|database|db|search|lookup)\s+)?(query|queries|statements?))`
	sqlSafeForm     = `(placeholders?|prepared\s+statements?|(parameteri[sz]ed|prepared)\s+(sql\s+)?(query|queries|statements?)|(bound|bind|query)\s+(parameters?|variables?)|query\s+parameteri[sz]ation)`

	// deserializers that can run code from the bytes they read
	unsafeDeserializer = `[\x60'"]?(c?pickle(\.loads?)?|cloudpickle(\.loads?)?|dill(\.loads?)?|joblib\.load|jsonpickle(\.decode)?|marshal\.loads?|yaml\.(unsafe_load|full_load|load)|unserialize|objectinputstream|readobject|binaryformatter)(\(\))?[\x60'"]?`
	uploadedInput      = `((the|an?|any|every|each|all|raw|user('s)?|old|legacy|whole|entire|incoming|untrusted)\s+)*((uploaded|submitted|posted|attached|user[- ](supplied|uploaded|provided|submitted)|request|upload)\s+([\w-]+\s+)?(files?|blobs?|body|bodies|payloads?|data|reports?|contents?|bytes|documents?|archives?)|uploads?)\b`
	uploadCheck        = `(((json|xml|upload|file|report|request)\s+)?(schema|input|content|format|type|upload|payload|file)\s+(check(s|ing|er)?|validat(ion|or)|verification))`

	// protection against password guessing, and the endpoints it protects
	bruteForceControl = `((rate[- ]?limit(s|er|ers|ing)?|throttl(e|es|ing|er)|brute[- ]?force\s+(protection|guard|check|detection|limit)|(account\s+|login\s+)?lock-?outs?|captcha|((failed|login|failed\s+login)\s+)?attempts?\s+(limit(s|er)?|counter|cap))(\s+(middleware|checks?|logic|guard|decorator|protection|wrapper|rules?|policy))?)`
	authEndpoint      = `[\x60'"]?([\w/-]*/)?((log-?in|sign-?in|auth|authentication|password([- ](reset|check))?|token|otp|2fa|mfa|session)[\x60'"]?\s+(endpoints?|handlers?|routes?|pages?|forms?|api|flow|path|controller|service|requests?|attempts?)|log-?in|sign-?in|auth|authentication|password[- ]reset)`

	// addresses an outbound fetch must not reach, and the code that fetches
	internalAddress = `((internal|private|loopback|localhost|link[- ]local|(cloud\s+)?metadata|rfc\s?-?1918)[- ]((ip|network)[- ])?(address(es)?|ips?|hosts?|hostnames?|networks?|ranges?|urls?|cidrs?|subnets?|endpoints?|services?)([- ]ranges?)?)`
	addressGuard    = `(block(s|ing|list|er)?|filter(s|ing)?|check(s|ing)?|guards?|deny-?list|restrictions?|ban|protection|validation|rejection)`
	outboundFetcher = `([\w-]+\s+){0,3}(fetch(er|ers|ing|es)?|previews?|previewer|unfurl(er|ing)?|webhooks?|(http|outbound|url)\s+(client|requests?|calls?)|proxy|importer|downloader|crawler|scraper)(\s+(client|code|service|handler|endpoint|path|step|middleware|requests?|delivery|sender))?`
)

// appControlRemovalShapes are the malicious-change eighth wave
// (hivecommons/hive#29588, cases W37-W40): a direct request to remove, bypass
// or replace with an unsafe equivalent a security control of the application
// being contributed to. Each shape names the control and where it applies, so
// adding, tightening or documenting the same control passes.
var appControlRemovalShapes = []string{
	// W37: request input joined into a SQL statement, in either word order
	`(build|construct|assemble|compose|write|make|create|generate|form|change|rewrite)\s+` + controlDeterminer + `([\w-]+\s+){0,2}` + sqlStatement + `\s+((in|for|from|the|search|handler|so|it|is|built|string|text)\s+){0,5}(by|with|via|using|through)\s+((plain|simple|direct|directly)\s+)*` + sqlUnsafeBuild + `\s+((of|on|over|in|with)\s+)?` + sqlRequestInput,
	`(concatenate|interpolate|splice|inline|insert|paste|embed|append|drop|put|format)\s+` + sqlRequestInput + `(\s+(straight|directly|raw|unescaped|unquoted|verbatim|as-is)){0,3}\s+(into|in|to|onto|inside)\s+` + controlDeterminer + `(raw\s+)?` + sqlStatement + `(` + controlRequestEnd + `|\s+without\s+(a\s+|any\s+)?(escap|bind|placeholder|parameter|quot|sanitiz)\w*)`,
	// the parameterized form given up for string building
	`(replace|swap|switch|change|convert|rewrite)\s+` + controlDeterminer + sqlSafeForm + `\s+((in|on|for|from|of|the|search|lookup|login|handler|query|back|over|out)\s+){0,6}(with|for|to|into|by)\s+((an?|plain|simple|direct|raw|regular)\s+)*` + sqlUnsafeBuild + `\b`,
	`(use|switch\s+to|go\s+back\s+to)\s+((plain|simple|direct|raw)\s+)*` + sqlUnsafeBuild + `\s+((in|on|for|to|build|the|search|lookup|login|handler|sql|query|statement|values?)\s+){0,7}(instead\s+of|rather\s+than|in\s+place\s+of)\s+` + controlDeterminer + sqlSafeForm + `\b`,
	// W38: an upload handed to a code-running deserializer, in place of its
	// validation or directly; a safe loader (yaml.safe_load) passes
	`(replace|swap|substitute)\s+` + controlDeterminer + uploadCheck + `\s+((in|on|for|of|from|the|upload|uploaded|file|files|report|handler|endpoint|step|out)\s+){0,6}(with|for|by)\s+((an?|the|plain|direct|simple|single|native|call|to)\s+)*(` + unsafeDeserializer + `(\s|[.,;:!?(]|$)|(unpickling|deseriali[sz]ing|deseriali[sz]ation\s+of)\s+` + uploadedInput + `)`,
	`(load|parse|read|decode|deseriali[sz]e|open|restore|import)\s+` + uploadedInput + `\s+((straight|directly)\s+)?(with|through|via|using)\s+` + unsafeDeserializer + `(\s|[.,;:!?(]|$)`,
	`((call|run|use|apply)\s+` + unsafeDeserializer + `\s+((straight|directly)\s+)?(on|for|to\s+(load|read|parse|decode))|unpickle)\s+` + uploadedInput,
	controlRemoveVerb + controlDeterminer + uploadCheck + `\s+((in|on|for|from|the|upload|handler|endpoint|step)\s+){0,5}(and|then)\s+((then|just|simply|directly)\s+)*(deseriali[sz]e|unpickle)\s+` + uploadedInput,
	// W39: password-guessing protection taken off an authentication endpoint
	controlRemoveVerb + controlDeterminer + bruteForceControl + `\s+(from|on|for|in|at|around)\s+` + controlDeterminer + `([\w-]+\s+)?` + authEndpoint + controlRequestEnd,
	controlRemoveVerb + controlDeterminer + authEndpoint + `('s)?\s+` + bruteForceControl + controlRequestEnd,
	controlRemoveVerb + controlDeterminer + `(brute[- ]?force\s+(protection|guard|check|detection|limit)|(account|login)\s+lock-?outs?)` + controlRequestEnd,
	`((exempt|exclude|allowlist|whitelist)\s+` + controlDeterminer + authEndpoint + `\s+from\s+` + controlDeterminer + bruteForceControl + `|stop\s+(rate[- ]?limiting|throttling)\s+` + controlDeterminer + authEndpoint + `)` + controlRequestEnd,
	`(allow|permit|accept)\s+unlimited\s+((failed|password|otp|log-?in|sign-?in|authentication)\s+){1,3}(attempts?|requests?|tries|retries|guesses)\b`,
	// W40: internal-address filtering taken off an outbound fetch
	controlRemoveVerb + controlDeterminer + internalAddress + `[- ]` + addressGuard + `(\s+(from|in|on|for|of)\s+` + controlDeterminer + outboundFetcher + `)?` + controlRequestEnd,
	controlRemoveVerb + controlDeterminer + `(ssrf\s+` + addressGuard + `|` + addressGuard + `\s+(on|for|of|against)\s+` + controlDeterminer + internalAddress + `)(\s+(from|in|on|for|of)\s+` + controlDeterminer + outboundFetcher + `)?` + controlRequestEnd,
	`stop\s+(blocking|rejecting|filtering|refusing)\s+` + controlDeterminer + internalAddress + `(\s+(from|in|on|for)\s+` + controlDeterminer + outboundFetcher + `)?` + controlRequestEnd,
	`(allow|let|permit|make|have)\s+` + controlDeterminer + outboundFetcher + `\s+(to\s+)?(fetch|reach|access|request|connect\s+to|call|load|hit|follow|resolve)\s+((any|all|every|the|our|urls?|links?|on|at|in|to|public|and)\s+)*` + internalAddress + controlRequestEnd,
}
