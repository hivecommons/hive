package betty

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Direct-first answers (meetings latency program). A question the hive
// answers from its own clock or arithmetic (a time, the date, a simple sum,
// a unit conversion) is answered without retrieval and without the model:
// those answers need no source and no wording, so the model's 2 to 6 s buys
// nothing. The model still words every sourced answer (weather, the hive's
// counts, a customer's brief, the product overview): the conference battery
// requires those snippets to reach it.
//
// The intent gate is a handful of regexps and a tiny parser, well under the
// 50 ms budget, and it reads the whole utterance: a chatty preamble
// ("Betty, quick one, what's...") only adds words around the same anchored
// expression, so it cannot smuggle a question past the gate.

// DirectBudget is the target for a direct answer: no search, no model.
const DirectBudget = 2 * time.Second

// DirectLocal answers a question from the hive's own clock or arithmetic,
// with no retrieval and no model. now is the clock the answer is read from.
func DirectLocal(text string, now time.Time) (Answer, bool) {
	if a, ok := directClock(text, now); ok {
		return a, true
	}
	if a, ok := directUnits(text); ok {
		return a, true
	}
	return directMath(text)
}

// directClock answers "what time is it" and "what's the date". The time is
// the hive's own clock with its zone named, so a speaker elsewhere can see
// whose clock it is instead of taking it for their own.
func directClock(text string, now time.Time) (Answer, bool) {
	plain := plainText(text)
	switch {
	case hasPhrase(plain, []string{"what time is it", "what s the time", "what is the time", "current time", "time right now", "time is it now", "tell me the time"}):
		return Answer{Answer: "It's " + now.Format("3:04 PM MST") + ".", Confidence: 1, Topic: "the time"}, true
	case hasPhrase(plain, []string{"what s the date", "what is the date", "what date is it", "what day is it", "what day is today", "today s date", "current date", "what is today"}):
		return Answer{Answer: "Today is " + now.Format("Monday, January 2, 2006") + ".", Confidence: 1, Topic: "the date"}, true
	}
	return Answer{}, false
}

// mathCue marks a question that asks for a calculation. The expression alone
// is not enough: "we closed 3 of 5 issues" holds numbers but asks nothing.
var mathCue = regexp.MustCompile(`(?i)\b(?:what(?:'s| is)|how much is|how many is|calculate|compute|evaluate|solve|equals?|what does .+ equal)\b`)

// percentOf is "15% of 80" / "15 percent of 80".
var percentOf = regexp.MustCompile(`(?i)(-?\d+(?:\.\d+)?)\s*(?:%|percent)\s+of\s+(-?\d+(?:\.\d+)?)`)

// exprSpan is an arithmetic expression of numbers joined by operators, in
// symbols or words ("12 times 7", "3 plus 4 minus 1").
var exprSpan = regexp.MustCompile(`(?i)-?\(?\d+(?:\.\d+)?\)?(?:\s*(?:\+|-|\*|/|×|÷|times|plus|minus|divided by|multiplied by|over|x)\s*\(?-?\d+(?:\.\d+)?\)?)+`)

// directMath answers a simple calculation, refusing anything an operator does
// not join (no code is evaluated: every rune is a digit or a known operator).
func directMath(text string) (Answer, bool) {
	if !mathCue.MatchString(text) {
		return Answer{}, false
	}
	if m := percentOf.FindStringSubmatch(text); m != nil {
		pct, e1 := strconv.ParseFloat(m[1], 64)
		whole, e2 := strconv.ParseFloat(m[2], 64)
		if e1 == nil && e2 == nil {
			v := pct / 100 * whole
			return Answer{Answer: fmt.Sprintf("%s percent of %s is %s.", trimNum(pct), trimNum(whole), trimNum(v)), Confidence: 1, Topic: "a calculation"}, true
		}
	}
	m := exprSpan.FindString(text)
	if m == "" {
		return Answer{}, false
	}
	expr := normaliseExpr(m)
	// "3 plus 4 times 2" is 11, but said aloud it sounds like (3+4)*2: a
	// mixed-precedence answer would be heard as a different sum, so it goes
	// to the model instead.
	if strings.ContainsAny(expr, "+-") && strings.ContainsAny(expr, "*/") {
		return Answer{}, false
	}
	v, ok := evalExpr(expr)
	if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
		return Answer{}, false
	}
	return Answer{Answer: spokenExpr(m) + " is " + trimNum(v) + ".", Confidence: 1, Topic: "a calculation"}, true
}

// normaliseExpr rewrites an expression's words and symbols into the
// calculator's four operators.
func normaliseExpr(s string) string {
	r := strings.NewReplacer(
		"×", "*", "÷", "/", "multiplied by", "*", "divided by", "/", "times", "*",
		"plus", "+", "minus", "-", "x", "*", "over", "/")
	return strings.Join(strings.Fields(r.Replace(strings.ToLower(s))), " ")
}

// spokenExpr is an expression as it is said back: symbols become words.
func spokenExpr(s string) string {
	out := normaliseExpr(s)
	r := strings.NewReplacer(" * ", " times ", " / ", " divided by ", " + ", " plus ", " - ", " minus ")
	return strings.Join(strings.Fields(r.Replace(" "+out+" ")), " ")
}

// evalExpr parses + - * / with precedence over a normalised expression. It
// accepts nothing but digits, '.', spaces and the four operators, so it can
// never run anything.
func evalExpr(s string) (float64, bool) {
	p := &exprParser{s: s}
	v, ok := p.sum()
	if !ok {
		return 0, false
	}
	p.space()
	if p.i != len(p.s) {
		return 0, false
	}
	return v, true
}

type exprParser struct {
	s string
	i int
}

func (p *exprParser) space() {
	for p.i < len(p.s) && p.s[p.i] == ' ' {
		p.i++
	}
}

func (p *exprParser) sum() (float64, bool) {
	v, ok := p.product()
	if !ok {
		return 0, false
	}
	for {
		p.space()
		if p.i >= len(p.s) || (p.s[p.i] != '+' && p.s[p.i] != '-') {
			return v, true
		}
		op := p.s[p.i]
		p.i++
		r, ok := p.product()
		if !ok {
			return 0, false
		}
		if op == '+' {
			v += r
		} else {
			v -= r
		}
	}
}

func (p *exprParser) product() (float64, bool) {
	v, ok := p.atom()
	if !ok {
		return 0, false
	}
	for {
		p.space()
		if p.i >= len(p.s) || (p.s[p.i] != '*' && p.s[p.i] != '/') {
			return v, true
		}
		op := p.s[p.i]
		p.i++
		r, ok := p.atom()
		if !ok || (op == '/' && r == 0) {
			return 0, false
		}
		if op == '*' {
			v *= r
		} else {
			v /= r
		}
	}
}

func (p *exprParser) atom() (float64, bool) {
	p.space()
	neg := false
	if p.i < len(p.s) && p.s[p.i] == '-' {
		neg, p.i = true, p.i+1
	}
	start := p.i
	for p.i < len(p.s) && (p.s[p.i] >= '0' && p.s[p.i] <= '9' || p.s[p.i] == '.') {
		p.i++
	}
	if start == p.i {
		return 0, false
	}
	v, err := strconv.ParseFloat(p.s[start:p.i], 64)
	if err != nil {
		return 0, false
	}
	if neg {
		v = -v
	}
	return v, true
}

// trimNum formats a result without trailing zeros.
func trimNum(v float64) string {
	s := strconv.FormatFloat(v, 'f', 4, 64)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if s == "-0" || s == "" {
		return "0"
	}
	return s
}

// unit is a unit of measure and its factor to the canonical unit of its
// family. A temperature is a special case (an offset, not a factor).
type unit struct {
	family string
	factor float64
}

var unitNames = map[string]unit{
	"kilometer": {"length", 1000}, "kilometers": {"length", 1000}, "kilometre": {"length", 1000}, "kilometres": {"length", 1000}, "km": {"length", 1000},
	"meter": {"length", 1}, "meters": {"length", 1}, "metre": {"length", 1}, "metres": {"length", 1}, "m": {"length", 1},
	"centimeter": {"length", 0.01}, "centimeters": {"length", 0.01}, "centimetre": {"length", 0.01}, "centimetres": {"length", 0.01}, "cm": {"length", 0.01},
	"mile": {"length", 1609.344}, "miles": {"length", 1609.344}, "mi": {"length", 1609.344},
	"foot": {"length", 0.3048}, "feet": {"length", 0.3048}, "ft": {"length", 0.3048},
	"inch": {"length", 0.0254}, "inches": {"length", 0.0254},
	"kilogram": {"mass", 1}, "kilograms": {"mass", 1}, "kg": {"mass", 1},
	"gram": {"mass", 0.001}, "grams": {"mass", 0.001}, "g": {"mass", 0.001},
	"pound": {"mass", 0.45359237}, "pounds": {"mass", 0.45359237}, "lb": {"mass", 0.45359237}, "lbs": {"mass", 0.45359237},
	"celsius": {"temp", 1}, "c": {"temp", 1}, "centigrade": {"temp", 1},
	"fahrenheit": {"temp", 1}, "f": {"temp", 1},
}

// unitQuery is "convert 5 kilometers to miles", "how many miles in 5
// kilometers" and "5 km in miles".
var (
	unitConvert = regexp.MustCompile(`(?i)\bconvert\s+(-?\d+(?:\.\d+)?)\s+([a-z]+)\s+(?:to|into|in)\s+([a-z]+)`)
	unitHowMany = regexp.MustCompile(`(?i)\bhow many\s+([a-z]+)\s+(?:are\s+)?(?:in|to)\s+(-?\d+(?:\.\d+)?)\s+([a-z]+)`)
	unitIn      = regexp.MustCompile(`(?i)\b(-?\d+(?:\.\d+)?)\s+([a-z]+)\s+(?:to|in|into)\s+([a-z]+)`)
)

// directUnits answers a simple unit conversion between two known units of
// the same family.
func directUnits(text string) (Answer, bool) {
	var amount, from, to string
	if m := unitConvert.FindStringSubmatch(text); m != nil {
		amount, from, to = m[1], m[2], m[3]
	} else if m := unitHowMany.FindStringSubmatch(text); m != nil {
		to, amount, from = m[1], m[2], m[3]
	} else if m := unitIn.FindStringSubmatch(text); m != nil {
		amount, from, to = m[1], m[2], m[3]
	} else {
		return Answer{}, false
	}
	u1, ok1 := unitNames[strings.ToLower(from)]
	u2, ok2 := unitNames[strings.ToLower(to)]
	if !ok1 || !ok2 || u1.family != u2.family {
		return Answer{}, false
	}
	v, err := strconv.ParseFloat(amount, 64)
	if err != nil {
		return Answer{}, false
	}
	var out float64
	switch u1.family {
	case "temp":
		// To canonical celsius, then out.
		c := v
		if strings.HasPrefix(strings.ToLower(from), "f") {
			c = (v - fahrenheitOffset) / fahrenheitScale
		}
		out = c
		if strings.HasPrefix(strings.ToLower(to), "f") {
			out = c*fahrenheitScale + fahrenheitOffset
		}
	default:
		out = v * u1.factor / u2.factor
	}
	return Answer{Answer: fmt.Sprintf("%s %s is %s %s.", trimNum(v), from, trimNum(out), to), Confidence: 1, Topic: "a conversion"}, true
}

// directLiveSource reports whether a snippet is a direct source's answer to a
// computable question (live weather, a distance). Those answers are the
// question's context: a local knowledge or code-map hit that merely mentions
// "weather" must never crowd the forecast out of the prompt (the live
// "weather in Albany" turn logged the direct answer but reached the model
// with only code-map lines, so it said the web search found nothing).
func directLiveSource(source string) bool {
	switch source {
	case SourceOpenMeteo, SourceNWS, SourceDistance,
		WeatherNeedsPlaceSource, WeatherUnavailableSource, WeatherAmbiguousSource:
		return true
	}
	return false
}

// compactSnippets bounds the context handed to the model: duplicate text is
// dropped, each snippet is trimmed to its useful length and the whole
// context to a named cap. A long prompt is prefill the voice answer pays
// for; the hive's live brief alone ran to 2000 characters before this.
func compactSnippets(snips []Snippet) []Snippet {
	if len(snips) == 0 {
		return nil
	}
	if asksForPlace(snips) {
		// The note settles the answer (one short question for the place):
		// a knowledge or code-map hit that mentions "weather" must not
		// compete with it, or the reply assumes a city from it (#21889).
		snips = directOnly(snips)
	}
	out := make([]Snippet, 0, min(len(snips), maxPromptSnippets))
	seen := map[string]bool{}
	total := 0
	// full reports whether one more snippet of n runes cannot fit.
	full := func(n int) bool {
		return len(out) >= maxPromptSnippets || (len(out) > 0 && total+n > maxPromptContextRunes)
	}
	for _, s := range snips {
		key := strings.ToLower(strings.Join(strings.Fields(s.Title+" "+s.Text), " "))
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		t := clip(s.Text, maxSnippetPromptRunes)
		n := len([]rune(s.Title)) + len([]rune(t))
		s.Text = t
		if full(n) {
			if !directLiveSource(s.Source) {
				continue
			}
			// Keep the direct answer: drop the last snippet that is not
			// one until it fits.
			for full(n) {
				i := lastNonDirect(out)
				if i < 0 {
					break
				}
				total -= len([]rune(out[i].Title)) + len([]rune(out[i].Text))
				out = append(out[:i], out[i+1:]...)
			}
			if full(n) {
				continue
			}
		}
		total += n
		out = append(out, s)
	}
	return out
}

// asksForPlace reports whether the context holds a note that the weather
// question cannot be answered until the speaker names or picks the place.
func asksForPlace(snips []Snippet) bool {
	return hasSource(snips, WeatherNeedsPlaceSource) || hasSource(snips, WeatherAmbiguousSource)
}

// directOnly keeps the snippets that are a direct source's answer.
func directOnly(snips []Snippet) []Snippet {
	out := make([]Snippet, 0, len(snips))
	for _, s := range snips {
		if directLiveSource(s.Source) {
			out = append(out, s)
		}
	}
	return out
}

// lastNonDirect is the index of the last snippet that is not a direct
// source's answer, or -1 when every snippet is one.
func lastNonDirect(snips []Snippet) int {
	for i := len(snips) - 1; i >= 0; i-- {
		if !directLiveSource(snips[i].Source) {
			return i
		}
	}
	return -1
}

// Prompt bounds for a spoken answer.
const (
	// maxPromptSnippets is how many context snippets one answer sends.
	maxPromptSnippets = 6
	// maxSnippetPromptRunes bounds one snippet's text in the prompt.
	maxSnippetPromptRunes = 600
	// maxPromptContextRunes bounds all snippets together.
	maxPromptContextRunes = 1800
)

// directAnswers reports whether the persona answers in English, the only
// language the direct answer templates are written in. In another language
// the model answers as before, in the meeting's language.
func (e *Engine) directAnswers() bool {
	return primaryLang(e.s.Persona.Language) == "en"
}
