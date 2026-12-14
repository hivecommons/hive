package betty

import (
	"regexp"
	"strings"
	"unicode"
)

// Voice reply limits (hivecommons/hive#18393).
const (
	// VoiceMaxSentences and VoiceMaxChars bound a spoken answer.
	VoiceMaxSentences = 2
	VoiceMaxChars     = 200
	// VoiceBriefOverChars is the length past which a spoken answer is said
	// as its first sentence only, with the rest in chat: a CPU voice
	// synthesizes at about real time, so 200 characters (13 s of speech)
	// took 14 s to first audio and 25 s to say in a live Meet test, and a
	// longer one outran the 30 s say deadline.
	VoiceBriefOverChars = 120
	// VoiceBriefMaxChars bounds that first sentence.
	VoiceBriefMaxChars = 110
)

// Reply triggers added in phase B.
const (
	// TriggerAck is the short spoken acknowledgement sent before a spoken
	// answer.
	TriggerAck = "ack"
	// TriggerFollowUp is the one post that reports a deep dive's result.
	TriggerFollowUp = "follow_up"
)

// phrases holds the persona's fixed lines in one language.
type phrases struct {
	acks []string
	// digIns are the short acknowledgements of a deep dive ("Looking."),
	// rotated for variety like acks; digged opens its eventual answer.
	digIns []string
	digged string
	// failed reports a deep dive that could not run or finish ("%s" is
	// the reason); still is the short progress note while it runs long.
	failed string
	still  string
	// progress is the base of the live chat indicator's line ("Looking",
	// dots appended while the research runs); done replaces it when the
	// answer is spoken or the dive fails.
	progress string
	done     string
	// unsourced is said instead of a research figure that names no source;
	// empty falls back to English.
	unsourced string
	// oneOnOneEnter is said when a meeting becomes just her and one person
	// (oneonone.go); oneOnOneLeave when others join again.
	oneOnOneEnter, oneOnOneLeave string
	// pausedAck is the one line she says when asked to pause (pause.go).
	pausedAck string
	// modeAutoAck confirms "go back to automatic mode" (mode.go); forcing a
	// 1:1 or group reuses oneOnOneEnter/oneOnOneLeave.
	modeAutoAck string
	// rateLimited is said when the meetings model refuses the call because
	// its account-wide rate limit is spent (no answer can be made up): the
	// truthful line instead of the generic unsure one (fallback.go).
	rateLimited string
	// modelDown is said when the model cannot be reached (a provider error,
	// a transport outage): the truthful line, never "I'm not sure".
	modelDown string
	// modelTimeout is said when the model call ran past its deadline.
	modelTimeout string
	// truncated is said when the model answered with nothing usable.
	truncated string
	// sttDown is the one-line notice when transcription stopped mid-meeting.
	sttDown string
	// ttsChat is the short note when a spoken answer had to be posted in
	// chat instead (empty falls back to English).
	ttsChat string
	// goodbye is the one light line for a farewell in a 1:1 meeting
	// (chitchat.go). Empty falls back to English.
	goodbye string
	// confirmAsk asks which details to confirm when a confirmation request
	// names none (confirm.go). Empty falls back to English.
	confirmAsk string
	// confirmHeard reads back the details she just heard before a bare
	// confirmation request; "%s" is what she heard (confirm.go). Empty
	// falls back to English.
	confirmHeard string
}

// rateLimitedLine is the rate-limit line, in the persona's language.
func (p phrases) rateLimitedLine() string {
	if p.rateLimited != "" {
		return p.rateLimited
	}
	return localized["en"].rateLimited
}

// modelTimeoutLine is the took-too-long line, in the persona's language.
func (p phrases) modelTimeoutLine() string {
	if p.modelTimeout != "" {
		return p.modelTimeout
	}
	return localized["en"].modelTimeout
}

// modelDownLine is the can't-reach-the-model line, in the persona's language.
func (p phrases) modelDownLine() string {
	if p.modelDown != "" {
		return p.modelDown
	}
	return localized["en"].modelDown
}

// truncatedLine is the no-usable-answer line, in the persona's language.
func (p phrases) truncatedLine() string {
	if p.truncated != "" {
		return p.truncated
	}
	return localized["en"].truncated
}

// sttDownLine is the transcription-outage notice, in the persona's language.
func (p phrases) sttDownLine() string {
	if p.sttDown != "" {
		return p.sttDown
	}
	return localized["en"].sttDown
}

// ttsChatLine is the spoken-to-chat note, in the persona's language.
func (p phrases) ttsChatLine() string {
	if p.ttsChat != "" {
		return p.ttsChat
	}
	return localized["en"].ttsChat
}

// ChatFallbackLine is the short note a spoken answer carries when it had to
// go to chat instead (the meeting's persona language, English otherwise).
func ChatFallbackLine(lang string) string { return phrasesFor(lang).ttsChatLine() }

// TranscribeNoticeLine is the once-per-meeting notice that transcription
// stopped (the meeting's persona language, English otherwise).
func TranscribeNoticeLine(lang string) string { return phrasesFor(lang).sttDownLine() }

// goodbyeLine is the light farewell, in the persona's language.
func (p phrases) goodbyeLine() string {
	if p.goodbye != "" {
		return p.goodbye
	}
	return localized["en"].goodbye
}

// confirmAskLine is the question she asks when a confirmation request names
// no subject, in the persona's language.
func (p phrases) confirmAskLine() string {
	if p.confirmAsk != "" {
		return p.confirmAsk
	}
	return localized["en"].confirmAsk
}

// confirmHeardLine reads back the details she heard, in the persona's
// language; "%s" is what she heard.
func (p phrases) confirmHeardLine() string {
	if p.confirmHeard != "" {
		return p.confirmHeard
	}
	return localized["en"].confirmHeard
}

// unsourcedText is the not-sure line for an unsourced research figure.
func (p phrases) unsourcedText() string {
	if p.unsourced != "" {
		return p.unsourced
	}
	return localized["en"].unsourced
}

// digInAt is the n-th short deep-dive acknowledgement; n wraps.
func (p phrases) digInAt(n int) string {
	if len(p.digIns) == 0 {
		return localized["en"].digIns[0]
	}
	return p.digIns[(n%len(p.digIns)+len(p.digIns))%len(p.digIns)]
}

// progressText is the live chat indicator's line with dots (1 to 3).
func (p phrases) progressText(dots int) string {
	base := p.progress
	if base == "" {
		base = localized["en"].progress
	}
	if dots < 1 {
		dots = 1
	}
	if dots > 3 {
		dots = 3
	}
	return base + strings.Repeat(".", dots)
}

// doneText replaces the indicator when the answer is spoken or the dive fails.
func (p phrases) doneText() string {
	if p.done == "" {
		return localized["en"].done
	}
	return p.done
}

// localized phrases by primary language subtag; English is the fallback.
var localized = map[string]phrases{
	"en": {
		acks: []string{
			"Let me check on that.",
			"One moment.",
			"Let me find out.",
			"Let me see.",
			"Working on it.",
			"Give me a second.",
			"Checking that now.",
			"On it.",
			"Hmm, let me look.",
			"Good one - looking it up.",
		},
		digIns:        []string{"Looking.", "On it.", "Checking."},
		digged:        "I dug into %q: %s",
		failed:        "I couldn't look that up: %s.",
		still:         "Still looking.",
		progress:      "Looking",
		done:          "Done.",
		unsourced:     "I'm not sure: what I found gave a number but no source for it, so I won't state it.",
		oneOnOneEnter: "It's just us now - I'll respond directly.",
		oneOnOneLeave: "Others have joined - say my name when you need me.",
		pausedAck:     "Got it, I'm listening.",
		modeAutoAck:   "Back to automatic mode.",
		rateLimited:   "My model access is rate-limited for a few minutes, let me use what I have.",
		modelDown:     "I can't reach the model right now - give me a minute and try again.",
		modelTimeout:  "That took too long to look up - ask me again in a moment.",
		truncated:     "I only got part of that - ask me again and I'll keep it short.",
		sttDown:       "I've stopped getting the audio transcript, so type in chat if you need me.",
		ttsChat:       "(I couldn't say this out loud, so here it is in chat.) ",
		goodbye:       "Bye for now!",
		confirmAsk:    "Which details should I confirm?",
		confirmHeard:  "Here's what I heard: %s. Is that right?",
	},
	"es": {
		acks:          []string{"Déjame revisarlo.", "Un segundo.", "Lo averiguo.", "A ver."},
		digIns:        []string{"Mirando.", "En eso.", "Revisando."},
		digged:        "Investigué %q: %s",
		failed:        "No pude investigarlo: %s.",
		still:         "Sigo mirando.",
		progress:      "Mirando",
		done:          "Listo.",
		oneOnOneEnter: "Ya estamos solos; respondo directamente.",
		oneOnOneLeave: "Se ha unido más gente; di mi nombre cuando me necesites.",
		pausedAck:     "De acuerdo, estoy escuchando.",
		modeAutoAck:   "Vuelvo al modo automático.",
		rateLimited:   "Mi acceso al modelo está limitado por unos minutos; usaré lo que tengo.",
		modelDown:     "No consigo llegar al modelo ahora mismo; dame un minuto e inténtalo de nuevo.",
		modelTimeout:  "Tardó demasiado en buscarlo; pregúntame otra vez en un rato.",
		truncated:     "Solo recibí parte de la respuesta; pregúntame de nuevo y seré breve.",
		sttDown:       "He dejado de recibir la transcripción de audio; escríbeme en el chat si me necesitas.",
		ttsChat:       "(No he podido decirlo en voz alta, así que lo pongo en el chat.) ",
		goodbye:       "¡Hasta luego!",
		confirmAsk:    "¿Qué detalles debo confirmar?",
		confirmHeard:  "Esto es lo que oí: %s. ¿Es correcto?",
	},
	"fr": {
		acks:          []string{"Je vérifie.", "Un instant.", "Je vais voir.", "Voyons voir."},
		digIns:        []string{"Je regarde.", "Un instant.", "Je vérifie."},
		digged:        "J'ai creusé %q : %s",
		failed:        "Je n'ai pas pu faire la recherche : %s.",
		still:         "Je regarde encore.",
		progress:      "Je regarde",
		done:          "Terminé.",
		oneOnOneEnter: "Nous sommes seuls maintenant ; je réponds directement.",
		oneOnOneLeave: "D'autres personnes sont arrivées ; dites mon nom quand vous avez besoin de moi.",
		pausedAck:     "C'est bon, j'écoute.",
		modeAutoAck:   "De retour au mode automatique.",
		rateLimited:   "Mon accès au modèle est limité pendant quelques minutes ; je vais utiliser ce que j'ai.",
		modelDown:     "Je n'arrive pas à joindre le modèle pour l'instant ; redonnez-moi une minute et réessayez.",
		modelTimeout:  "La recherche a pris trop de temps ; reposez la question dans un instant.",
		truncated:     "Je n'ai reçu qu'une partie de la réponse ; reposez la question et je resterai brève.",
		sttDown:       "Je ne reçois plus la transcription audio ; écrivez dans le chat si vous avez besoin de moi.",
		ttsChat:       "(Je n'ai pas pu le dire à voix haute, donc je l'écris dans le chat.) ",
		goodbye:       "À bientôt !",
		confirmAsk:    "Quels détails dois-je confirmer ?",
		confirmHeard:  "Voici ce que j'ai entendu : %s. Est-ce exact ?",
	},
	"de": {
		acks:          []string{"Ich schaue kurz nach.", "Einen Moment.", "Ich finde es heraus.", "Mal sehen."},
		digIns:        []string{"Ich schaue.", "Bin dran.", "Ich suche."},
		digged:        "Ich habe zu %q recherchiert: %s",
		failed:        "Ich konnte das nicht nachschlagen: %s.",
		still:         "Ich schaue noch.",
		progress:      "Ich schaue",
		done:          "Fertig.",
		oneOnOneEnter: "Wir sind jetzt unter uns; ich antworte direkt.",
		oneOnOneLeave: "Weitere Personen sind dazugekommen; sag meinen Namen, wenn du mich brauchst.",
		pausedAck:     "Alles klar, ich höre zu.",
		modeAutoAck:   "Zurück zum automatischen Modus.",
		rateLimited:   "Mein Modellzugang ist für ein paar Minuten limitiert; ich nutze, was ich habe.",
		modelDown:     "Ich erreiche das Modell gerade nicht; gib mir eine Minute und frag noch einmal.",
		modelTimeout:  "Das hat zu lange gedauert; frag mich gleich noch einmal.",
		truncated:     "Ich habe nur einen Teil bekommen; frag noch einmal und ich halte es kurz.",
		sttDown:       "Ich bekomme das gesprochene Wort nicht mehr mit; schreib im Chat, wenn du mich brauchst.",
		ttsChat:       "(Ich konnte das nicht laut sagen, deshalb steht es im Chat.) ",
		goodbye:       "Bis bald!",
		confirmAsk:    "Welche Details soll ich bestätigen?",
		confirmHeard:  "Das habe ich gehört: %s. Stimmt das?",
	},
	"pt": {
		acks:          []string{"Deixa eu verificar.", "Só um instante.", "Vou descobrir.", "Vamos ver."},
		digIns:        []string{"Olhando.", "Já vou.", "Verificando."},
		digged:        "Pesquisei %q: %s",
		failed:        "Não consegui pesquisar isso: %s.",
		still:         "Ainda olhando.",
		progress:      "Olhando",
		done:          "Pronto.",
		oneOnOneEnter: "Agora somos só nós; respondo diretamente.",
		oneOnOneLeave: "Outras pessoas entraram; diga meu nome quando precisar de mim.",
		pausedAck:     "Tudo bem, estou ouvindo.",
		modeAutoAck:   "De volta ao modo automático.",
		rateLimited:   "Meu acesso ao modelo está limitado por alguns minutos; vou usar o que tenho.",
		goodbye:       "Até logo!",
		confirmAsk:    "Quais detalhes devo confirmar?",
		confirmHeard:  "Foi isto que ouvi: %s. Está correto?",
	},
	"it": {
		acks:          []string{"Controllo subito.", "Un attimo.", "Lo scopro.", "Vediamo."},
		digIns:        []string{"Cerco.", "Subito.", "Controllo."},
		digged:        "Ho approfondito %q: %s",
		failed:        "Non sono riuscita a cercarlo: %s.",
		still:         "Sto ancora cercando.",
		progress:      "Cerco",
		done:          "Fatto.",
		oneOnOneEnter: "Ora siamo solo noi; rispondo direttamente.",
		oneOnOneLeave: "Sono arrivate altre persone; chiamami per nome quando ti servo.",
		pausedAck:     "Va bene, sto ascoltando.",
		modeAutoAck:   "Torno alla modalità automatica.",
		rateLimited:   "Il mio accesso al modello ha un limite per qualche minuto; userò quello che ho.",
		goodbye:       "A presto!",
		confirmAsk:    "Quali dettagli devo confermare?",
		confirmHeard:  "Ho sentito questo: %s. È corretto?",
	},
}

// phrasesFor picks a BCP-47 tag's phrases ("en-GB" uses "en").
func phrasesFor(lang string) phrases {
	primary := strings.ToLower(strings.SplitN(strings.TrimSpace(lang), "-", 2)[0])
	if p, ok := localized[primary]; ok {
		return p
	}
	return localized["en"]
}

var (
	// mdLink is a Markdown link; its text is kept.
	mdLink = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	// bareURL is a URL or a www. host.
	bareURL = regexp.MustCompile(`(?i)\b(?:https?://|www\.)[^\s()<>]*[^\s()<>.,!?;:'"]`)
	// mdMarks are Markdown emphasis, code, heading and list marks.
	mdMarks = regexp.MustCompile("[*_`#>~]+")
	// listMark is a list bullet at a line start.
	listMark = regexp.MustCompile(`(?m)^\s*(?:[-+]|\d+[.)])\s+`)
	// emptyParens is what is left of "(https://...)".
	emptyParens = regexp.MustCompile(`\(\s*\)`)
	// spaceBeforePunct is what removing a link can leave: "see ."
	spaceBeforePunct = regexp.MustCompile(`\s+([.,!?;:])`)
)

// speakable removes what a voice must not read out: links and Markdown.
func speakable(text string) string {
	text = mdLink.ReplaceAllString(text, "$1")
	text = bareURL.ReplaceAllString(text, "")
	text = listMark.ReplaceAllString(text, "")
	text = mdMarks.ReplaceAllString(text, "")
	text = emptyParens.ReplaceAllString(text, "")
	text = strings.Join(strings.Fields(text), " ")
	return spaceBeforePunct.ReplaceAllString(text, "$1")
}

// ClipVoice bounds a spoken answer to two sentences and 200 characters,
// with no URLs or Markdown.
func ClipVoice(text string) string {
	return clipSentences(speakable(text), VoiceMaxSentences, VoiceMaxChars)
}

// clipSentences keeps the first n sentences, then at most max characters.
func clipSentences(text string, n, maxChars int) string {
	text = strings.Join(strings.Fields(text), " ")
	seen, cut := 0, -1
	for i, r := range text {
		if r == '.' || r == '!' || r == '?' {
			if i+1 == len(text) || text[i+1] == ' ' {
				seen++
				if seen == n {
					cut = i + 1
					break
				}
			}
		}
	}
	if cut > 0 {
		text = text[:cut]
	}
	return clipWords(text, maxChars)
}

// clipWords bounds text at a word boundary: at most maxChars runes, cut at
// the last space before the limit and closed with a period. A spoken answer
// is never cut mid-word with an ellipsis ("so permissio…", "react to po…"
// in the live 1:1 design battery, 2026-12-04). A single word longer than the
// limit is the only case cut inside a word, since there is no space to cut
// at.
func clipWords(text string, maxChars int) string {
	text = strings.Join(strings.Fields(text), " ")
	if maxChars <= 0 {
		return ""
	}
	r := []rune(text)
	if len(r) <= maxChars {
		return text
	}
	// Room for the closing period inside the limit, then the last space
	// before it.
	if maxChars == 1 {
		return string(r[:1])
	}
	r = r[:maxChars-1]
	cut := len(r)
	for cut > 0 && !unicode.IsSpace(r[cut-1]) {
		cut--
	}
	out := strings.TrimRight(string(r[:cut]), " \t,;:-–")
	if out == "" {
		// No space in the limit: one long word, cut as late as it fits.
		out = strings.TrimRight(string(r), " \t,;:-–")
	}
	return out + "."
}

// BriefVoice is the short spoken form of a long spoken answer: its first
// sentence, when the answer is over VoiceBriefOverChars and has more
// sentences. A first sentence that fits VoiceBriefMaxChars is said whole; a
// longer one is cut at the last word boundary before the limit and closed
// with a period, never mid-word with an ellipsis. A first sentence with no
// word boundary in the limit (one long word) is not cut: ok is false and
// the answer is said as it is.
func BriefVoice(text string) (string, bool) {
	text = strings.Join(strings.Fields(text), " ")
	if len([]rune(text)) <= VoiceBriefOverChars {
		return text, false
	}
	first, ok := firstSentence(text)
	if !ok || first == text {
		// One sentence only: there is no short form to take.
		return text, false
	}
	if len([]rune(first)) > VoiceBriefMaxChars {
		if !hasWordBoundary(first, VoiceBriefMaxChars) {
			return text, false
		}
		first = clipWords(first, VoiceBriefMaxChars)
	}
	return first, true
}

// firstSentence is the text up to and including its first sentence
// terminator; ok is false when it has none.
func firstSentence(text string) (string, bool) {
	for i, r := range text {
		if r != '.' && r != '!' && r != '?' {
			continue
		}
		if i+1 == len(text) || text[i+1] == ' ' {
			return text[:i+1], true
		}
	}
	return text, false
}

// hasWordBoundary reports whether the first n runes of text contain a
// space, so a clip at n can end on a word.
func hasWordBoundary(text string, n int) bool {
	r := []rune(text)
	if len(r) > n {
		r = r[:n]
	}
	return strings.ContainsRune(string(r), ' ')
}
