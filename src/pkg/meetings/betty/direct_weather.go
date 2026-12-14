package betty

import (
	"context"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Weather from Open-Meteo (open-meteo.com, keyless): the place is geocoded,
// then the current conditions and today's and tomorrow's high and low are
// read. A weather question that names no place gets a note instead, so she
// asks where rather than guessing or researching.

// WeatherNeedsPlaceSource is the Snippet.Source of the note that a weather
// question named no place.
const WeatherNeedsPlaceSource = "weather needs a place"

// WeatherUnavailableSource is the Snippet.Source of the note that a weather
// question named a place but no live conditions could be read for it.
const WeatherUnavailableSource = "weather unavailable"

// WeatherAmbiguousSource is the Snippet.Source of the note that a weather
// question named a place several far-apart cities share.
const WeatherAmbiguousSource = "weather needs a place choice"

// weatherAmbiguousMiles is how far apart two cities of the same name must be
// for Betty to ask which one is meant instead of answering for one of them.
const weatherAmbiguousMiles = 100.0

// unavailableSnippet tells the model live weather could not be read, so it
// states no temperature and does not start research.
func unavailableSnippet() Snippet {
	return Snippet{Source: WeatherUnavailableSource, Title: "No live weather",
		Text: "Live weather could not be read for this place right now. Web pages about weather are cached forecasts from other days and are not used. " +
			"The answer is one short sentence: you cannot get current conditions right now. State no temperature or conditions. Nothing here needs research."}
}

// Open-Meteo request values.
const (
	weatherCurrentFields = "temperature_2m,apparent_temperature,weather_code,wind_speed_10m,relative_humidity_2m"
	weatherDailyFields   = "temperature_2m_max,temperature_2m_min,weather_code"
	// weatherForecastDaysDefault covers today and tomorrow; a weekend or
	// named-day follow-up asks for more (weatherWindowFor).
	weatherForecastDaysDefault = 2
	// weatherForecastDaysMax is the most Open-Meteo is asked for.
	weatherForecastDaysMax = 7
	// coordinatePrecision is the decimals sent for a latitude or longitude.
	coordinatePrecision = 4
	// temperaturePrecision is the decimals shown for a temperature.
	temperaturePrecision = 1
)

// Celsius to Fahrenheit: F = C * fahrenheitScale + fahrenheitOffset.
const (
	fahrenheitScale  = 9.0 / 5.0
	fahrenheitOffset = 32.0
)

var (
	// weatherIntent marks a weather question.
	weatherIntent = regexp.MustCompile(`(?i)\b(?:weather|temperature (?:outside|in|at|for|near|around)|forecast (?:for|in)|how (?:hot|cold|warm) is it|is it (?:raining|snowing|sunny))\b`)
	// weatherPrep introduces the place.
	weatherPrep = regexp.MustCompile(`(?i)\b(?:in|at|for|near|around)\s+(.+)$`)
	// weatherLead is what may come before "<place> weather".
	weatherLead = regexp.MustCompile(`(?i)^(?:what(?:'s|s| is| will)|how(?:'s|s| is| will))?\s*(?:the\s+)?(?:current\s+|today's\s+|todays\s+)?`)
	// weatherTail are closing words that are not part of the place.
	weatherTail = regexp.MustCompile(`(?i)(?:^|\s+)(?:right now|now|today|tonight|tomorrow|currently|at the moment|this (?:morning|afternoon|evening|week|weekend)|(?:next|this|the)\s+(?:week|weekend)|(?:next\s+|the\s+)?\d+\s+days?|monday|tuesday|wednesday|thursday|friday|saturday|sunday|outside|like|be like|going to be|looking)$`)
	// weatherNoPlace are "places" only the speaker knows.
	weatherNoPlace = regexp.MustCompile(`(?i)^(?:here|home|town|area|city|office|me|us|there|(?:my|our|this|where)\b.*)$`)
)

// weatherPlace reports whether q is a weather question and the place it
// names; an empty place means none was named.
func weatherPlace(q string) (place string, ok bool) {
	loc := weatherIntent.FindStringIndex(q)
	if loc == nil {
		return "", false
	}
	if m := weatherPrep.FindStringSubmatch(q[loc[0]:]); m != nil {
		place = m[1]
	} else {
		// "what's the Boston weather": the place comes first.
		place = weatherLead.ReplaceAllString(q[:loc[0]], "")
	}
	place = strings.TrimSpace(place)
	for {
		cut := weatherTail.FindStringIndex(place)
		if cut == nil {
			break
		}
		place = strings.TrimSpace(place[:cut[0]])
	}
	place = strings.TrimSpace(strings.TrimPrefix(strings.ToLower(place), "the "))
	if weatherNoPlace.MatchString(place) {
		place = ""
	}
	return place, true
}

// Place-slot carryover (hivecommons/hive live Discord test, 2026-12-04): a
// weather question with no place is answered with "Which city or town do you
// mean?"; the reply that names the city ("Carmel, New York.") usually has no
// "weather" in it, so the direct source no longer matched and a generic model
// reply claimed she had no weather data at all. The pending question is now
// kept for a short window, and the speaker's next short line fills its city
// slot: the request becomes "weather in carmel new york", which the direct
// weather source answers.

const (
	// weatherSlotMaxWords bounds a line read as the place a pending weather
	// question asked for: "Carmel, New York", not a new request.
	weatherSlotMaxWords = 8
	// weatherQueryPrefix opens the rewritten query the direct weather source
	// matches: "weather in <place>".
	weatherQueryPrefix = "weather in "
)

// weatherSlotLeadIn is what may introduce the place in an answer to "Which
// city or town do you mean?": "I'm in Raleigh", "I live in Berlin", "it's
// Carmel", "actually make that Carmel". Only the lead-in is dropped, so the
// query is "weather in raleigh north carolina", never "weather in i'm in
// raleigh north carolina" (which the Open-Meteo geocoder cannot find).
var weatherSlotLeadIn = regexp.MustCompile(`(?i)^(?:(?:i'm|i am|i live|we're|we are|we live)\s+(?:in|at|from|near)\s+|(?:it's|it is|its)\s+|(?:actually\s+)?(?:make that|i meant|i mean)\s+|actually\s+|(?:in|at|near|from)\s+)+`)

// placeFromSlot extracts the place from the answer to the weather place
// question, dropping any lead-in. An answer that is only a lead-in keeps its
// words, so a caller never rewrites the query to nothing.
func placeFromSlot(text string) string {
	place := strings.Join(words(text), " ")
	if place == "" {
		return ""
	}
	stripped := strings.TrimSpace(weatherSlotLeadIn.ReplaceAllString(place, ""))
	if stripped == "" {
		return place
	}
	return strings.Join(strings.Fields(stripped), " ")
}

// weatherSlot is the one pending weather question waiting for its place: who
// asked and when.
type weatherSlot struct {
	who string
	at  time.Time
}

// rememberWeatherSlot records a weather question that named no place, so the
// same speaker's next short line is read as the place they meant.
func (e *Engine) rememberWeatherSlot(who string, now time.Time) {
	e.weather = weatherSlot{who: who, at: now}
}

// weatherFill reads l as the place for the pending weather question, if one
// is waiting from this speaker within the window. It rewrites trig's Rest to
// the whole question ("weather in carmel new york") so the direct weather
// source matches, and clears the slot.
func (e *Engine) weatherFill(l Line, trig *Trigger, now time.Time) bool {
	s := e.weather
	if s.who == "" {
		return false
	}
	if now.Sub(s.at) > e.s.WeatherSlot {
		e.weather = weatherSlot{}
		return false
	}
	if !sameSpeaker(s.who, l.Who) || !answersPlaceSlot(trig.Rest) {
		return false
	}
	e.weather = weatherSlot{}
	trig.Rest = weatherQueryPrefix + placeFromSlot(trig.Rest)
	return true
}

// weatherNeedsPlace reports whether q is a weather question that names a
// usable place. Cleaning the framing first matches what the retriever sees
// ("And what's the weather in..." is "what's the weather in").
func weatherNeedsPlace(q string) bool {
	place, ok := weatherPlace(cleanQuery(q).Query)
	return ok && place == ""
}

// weatherQuestion reports whether q is a weather question (with or without
// a place). A weather question is a direct lookup, never a design turn.
func weatherQuestion(q string) bool {
	_, ok := weatherPlace(cleanQuery(q).Query)
	return ok
}

// Weather thread (hivecommons/hive live 1:1 weather battery, 2026-12-04):
// after "What is the weather in Carmel, New York tomorrow?" the follow-up
// "What about the weekend?" named no place and no "weather", so no direct
// source matched and she said she had no weather data; "Actually make that
// Carmel, New York." had no pending place slot either, so the correction
// went to the web path. The place of the weather exchange is kept for a
// short window, and a follow-up or a correction reuses it.

const (
	// weatherThreadWindow is how long after a weather answer a follow-up
	// still belongs to the same place.
	weatherThreadWindow = 15 * time.Minute
	// weatherFollowMaxWords bounds a line read as a weather follow-up:
	// "what about the weekend", not a new question.
	weatherFollowMaxWords = 8
	// weatherWeekendForecastDays covers the days Open-Meteo must return for
	// the upcoming weekend to be in the window.
	weatherWeekendForecastDays = 7
)

// weatherThread is the place of the weather exchange in progress: who asked
// and when.
type weatherThread struct {
	who   string
	place string
	at    time.Time
}

// weatherThreadActive reports whether a weather exchange is still in
// progress for a follow-up.
func (e *Engine) weatherThreadActive(now time.Time) bool {
	return e.weatherThread.place != "" && now.Sub(e.weatherThread.at) <= weatherThreadWindow
}

// rememberWeatherThread keeps the place of a weather question for its
// follow-ups.
func (e *Engine) rememberWeatherThread(who, place string, now time.Time) {
	if place == "" {
		return
	}
	e.weatherThread = weatherThread{who: who, place: place, at: now}
}

// weekdays are the day names a follow-up may name; a named day needs the
// seven-day window.
var weekdays = []string{"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"}

// weatherDayFollowUp reports whether text is a day follow-up ("what about
// the weekend?", "and tomorrow?") and returns the day phrase to append to
// the rewritten query ("this weekend", "next 7 days", "saturday"). A line
// that names something to design, or is not about a day, is not one.
func weatherDayFollowUp(text string) string {
	t := strings.TrimSpace(text)
	if t == "" || designIntent(t) {
		return ""
	}
	w := words(t)
	if len(w) == 0 || len(w) > weatherFollowMaxWords {
		return ""
	}
	low := strings.ToLower(t)
	lead := IsQuestion(t) || strings.HasPrefix(low, "and ") || strings.HasPrefix(low, "what about") || strings.HasPrefix(low, "how about")
	if !lead {
		return ""
	}
	switch {
	case containsWord(w, "weekend"):
		return "this weekend"
	case containsWord(w, "week"):
		return "next 7 days"
	}
	for _, d := range weekdays {
		if containsWord(w, d) {
			return d
		}
	}
	switch {
	case containsWord(w, "tomorrow"):
		return "tomorrow"
	case containsWord(w, "today"), containsWord(w, "tonight"):
		return "today"
	}
	return ""
}

// containsWord reports whether w holds x.
func containsWord(w []string, x string) bool {
	for _, v := range w {
		if v == x {
			return true
		}
	}
	return false
}

// weatherCorrectionRE matches a place correction in an active weather
// thread ("Actually make that Carmel, New York.", "I meant Raleigh").
var weatherCorrectionRE = regexp.MustCompile(`(?i)(?:^|\s)(?:actually\s+)?(?:make that|i meant|i mean)\b|^\s*actually\b`)

// weatherCorrection reports whether text corrects the place of the active
// weather thread.
func weatherCorrection(text string) bool {
	return weatherCorrectionRE.MatchString(text)
}

// weatherFollow rewrites a line that continues the weather thread: a day
// follow-up ("what about the weekend") or a place correction ("actually
// make that Carmel, New York") becomes a query the direct weather source
// answers for the same place. It only fires on the speaker's own recent
// weather exchange, never on an unrelated turn.
func (e *Engine) weatherFollow(l Line, trig *Trigger, now time.Time) bool {
	w := e.weatherThread
	if !e.weatherThreadActive(now) || !sameSpeaker(w.who, l.Who) {
		return false
	}
	if day := weatherDayFollowUp(trig.Rest); day != "" {
		e.weatherThread.at = now
		trig.Rest = weatherQueryPrefix + w.place + " " + day
		return true
	}
	if !weatherCorrection(trig.Rest) || !answersPlaceSlot(trig.Rest) {
		return false
	}
	place := placeFromSlot(trig.Rest)
	// The correction must have carried a lead-in ("actually make that", "I
	// meant"): a line with no lead-in is not a place correction.
	if place == "" || place == strings.Join(words(trig.Rest), " ") {
		return false
	}
	e.weatherThread = weatherThread{who: l.Who, place: place, at: now}
	trig.Rest = weatherQueryPrefix + place
	return true
}

// Place continuation in an active weather thread (testing-betty conference
// battery, 2026-12-05): a person names a place inside a weather exchange
// without the word "weather" ("Oh, what about Carmel, New York?"), and STT
// may split or misspell it ("Caramel, New York."). With the exchange still
// active the place line is read as a weather question for that place; a
// name that sounds like the place already in the thread is repaired to it
// rather than geocoded as a new place.

// placeContinuationCandidate reads a short line that names a place inside
// an active weather exchange. A US state (or a comma) is required, so a
// stray short line is not mistaken for a place.
func placeContinuationCandidate(text string) (string, bool) {
	t := strings.TrimSpace(text)
	if t == "" || weatherIntent.MatchString(t) {
		return "", false
	}
	w := words(t)
	if len(w) == 0 || len(w) > weatherSlotMaxWords {
		return "", false
	}
	s := strings.Join(w, " ")
	for _, lead := range []string{"and ", "also ", "so ", "then ", "but ", "oh ", "right ", "actually ", "well ", "yeah ", "yes ", "ok ", "okay ", "alright "} {
		s = strings.TrimPrefix(s, lead)
	}
	for _, lead := range []string{"what about ", "how about "} {
		s = strings.TrimPrefix(s, lead)
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return "", false
	}
	if _, region := splitRegion(s); region == "" && !strings.Contains(t, ",") {
		return "", false
	}
	return s, true
}

// samePlaceFuzzy reports whether two place names are the same place spoken
// with a slight STT difference ("caramel" for "carmel"): the regions must
// agree when both name one, and the names must match exactly or by sound.
func samePlaceFuzzy(a, b string) bool {
	an, ar := splitRegion(a)
	bn, br := splitRegion(b)
	if ar != "" && br != "" && !strings.EqualFold(ar, br) {
		return false
	}
	if strings.EqualFold(an, bn) {
		return true
	}
	ka, kb := soundKey(an), soundKey(bn)
	if utf8.RuneCountInString(ka) < fuzzyMinKey || utf8.RuneCountInString(kb) < fuzzyMinKey {
		return false
	}
	return indelDistance(ka, kb) <= fuzzyMaxDistance
}

// weatherPlaceContinuation reports whether text names a place inside the
// active weather exchange, so it should be read as addressed to her even
// without her name.
func (e *Engine) weatherPlaceContinuation(text string, now time.Time) bool {
	if !e.weatherThreadActive(now) {
		return false
	}
	_, ok := placeContinuationCandidate(text)
	return ok
}

// weatherPlaceFollow makes the place of an active weather exchange the
// question's place: the same place repaired from a misheard name, or a new
// place named inside the exchange.
func (e *Engine) weatherPlaceFollow(who string, trig *Trigger, now time.Time) bool {
	if !e.weatherThreadActive(now) {
		return false
	}
	place, ok := placeContinuationCandidate(trig.Rest)
	if !ok {
		return false
	}
	if samePlaceFuzzy(place, e.weatherThread.place) {
		place = e.weatherThread.place
	}
	e.weatherThread = weatherThread{who: who, place: place, at: now}
	trig.Rest = weatherQueryPrefix + place
	return true
}

// answersPlaceSlot reports whether a short, non-question line reads as the
// place a pending weather question asked for.
func answersPlaceSlot(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" || IsQuestion(t) || weatherIntent.MatchString(t) {
		return false
	}
	w := words(t)
	if len(w) == 0 || len(w) > weatherSlotMaxWords {
		return false
	}
	for _, x := range w {
		x = strings.Trim(x, "'")
		if interrogatives[x] || requestStarters[x] {
			return false
		}
	}
	return true
}

// needsPlaceSnippet tells the model no place was named.
func needsPlaceSnippet() Snippet {
	return Snippet{Source: WeatherNeedsPlaceSource, Title: "No place was named",
		Text: "No forecast was fetched: the question names no place, and where the speaker is or lives is not known to the hive. " +
			"The answer is to ask which city or town they mean. Nothing here needs research."}
}

// ambiguousPlaceSnippet tells the model the place is shared by cities too far
// apart to answer for one of them: she asks which one instead of picking one
// silently.
func ambiguousPlaceSnippet(a, b geocodeResult) Snippet {
	return Snippet{Source: WeatherAmbiguousSource, Title: "Which " + clip(stripHTML(a.Name), maxSnippetRunes) + "?",
		Text: "The question names a place several cities share, and they are far apart: " + placeLabel(a) + " and " + placeLabel(b) +
			". The answer is one short question asking which one they mean, naming those two places. Nothing here needs research."}
}

// weatherCodes are the WMO weather interpretation codes Open-Meteo returns.
var weatherCodes = map[int]string{
	0: "clear sky", 1: "mainly clear", 2: "partly cloudy", 3: "overcast",
	45: "fog", 48: "freezing fog",
	51: "light drizzle", 53: "drizzle", 55: "heavy drizzle", 56: "light freezing drizzle", 57: "freezing drizzle",
	61: "light rain", 63: "rain", 65: "heavy rain", 66: "light freezing rain", 67: "freezing rain",
	71: "light snow", 73: "snow", 75: "heavy snow", 77: "snow grains",
	80: "light rain showers", 81: "rain showers", 82: "heavy rain showers", 85: "light snow showers", 86: "snow showers",
	95: "thunderstorm", 96: "thunderstorm with hail", 99: "thunderstorm with heavy hail",
}

type geocodeResult struct {
	Name    string `json:"name"`
	Admin1  string `json:"admin1"`
	Country string `json:"country"`
	// CountryCode is the ISO 3166 alpha-2 code ("US").
	CountryCode string  `json:"country_code"`
	Latitude    float64 `json:"latitude"`
	Longitude   float64 `json:"longitude"`
}

type geocodeResponse struct {
	Results []geocodeResult `json:"results"`
}

type forecastResponse struct {
	Current *struct {
		Time        string  `json:"time"`
		Temperature float64 `json:"temperature_2m"`
		Apparent    float64 `json:"apparent_temperature"`
		Code        int     `json:"weather_code"`
		Wind        float64 `json:"wind_speed_10m"`
		Humidity    float64 `json:"relative_humidity_2m"`
	} `json:"current"`
	Daily weatherDaily `json:"daily"`
}

// weatherDaily is the daily forecast arrays Open-Meteo returns.
type weatherDaily struct {
	Time []string  `json:"time"`
	Max  []float64 `json:"temperature_2m_max"`
	Min  []float64 `json:"temperature_2m_min"`
	Code []int     `json:"weather_code"`
}

// weatherWindow is how much forecast a question asks for: today and
// tomorrow by default, more for a weekend or a named day, never past
// weatherForecastDaysMax.
type weatherWindow struct {
	days    int
	weekend bool
}

// weatherDayCount matches an explicit day count ("next 5 days").
var weatherDayCount = regexp.MustCompile(`\b(\d+)\s+days?\b`)

// weatherWindowFor reads the forecast window a (cleaned) query asks for.
func weatherWindowFor(query string) weatherWindow {
	low := strings.ToLower(query)
	w := words(low)
	days := weatherForecastDaysDefault
	switch {
	case containsWord(w, "weekend"):
		return weatherWindow{days: weatherWeekendForecastDays, weekend: true}
	case containsWord(w, "week"):
		days = weatherForecastDaysMax
	default:
		for _, d := range weekdays {
			if containsWord(w, d) {
				days = weatherForecastDaysMax
				break
			}
		}
	}
	if strings.Contains(low, "day after tomorrow") {
		days = 3
	}
	if m := weatherDayCount.FindStringSubmatch(low); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil {
			days = max(weatherForecastDaysDefault, min(n, weatherForecastDaysMax))
		}
	}
	return weatherWindow{days: min(days, weatherForecastDaysMax)}
}

// forecastText renders the daily forecast for the requested window: the
// first two days as "Today" and "Tomorrow" (what a plain weather question
// asks), the named days beyond them, or the weekend's days for a weekend
// question. Units are spelled out, never "C"/"F".
func forecastText(d weatherDaily, days int, weekend bool) string {
	n := min(days, len(d.Max), len(d.Min))
	if n == 0 {
		return ""
	}
	line := func(i int) string {
		day := dailyLabel(d.Time, i)
		s := day + " (forecast): high " + degrees(d.Max[i]) + ", low " + degrees(d.Min[i])
		if i < len(d.Code) {
			if desc, ok := weatherCodes[d.Code[i]]; ok {
				s += ", " + desc
			}
		}
		return s + "."
	}
	var b strings.Builder
	if weekend {
		var weekendDays []string
		for i := 0; i < n && len(weekendDays) < 2; i++ {
			if isWeekendDay(d.Time, i) {
				weekendDays = append(weekendDays, line(i))
			}
		}
		if len(weekendDays) > 0 {
			b.WriteString(" This weekend: " + strings.Join(weekendDays, " "))
			return b.String()
		}
	}
	for i := 0; i < n; i++ {
		b.WriteString(" " + line(i))
	}
	return b.String()
}

// dailyLabel names one forecast day: "Today" and "Tomorrow" for the first
// two, else the weekday of its date.
func dailyLabel(times []string, i int) string {
	switch i {
	case 0:
		return "Today"
	case 1:
		return "Tomorrow"
	}
	if i < len(times) {
		if t, err := time.Parse("2006-01-02", times[i]); err == nil {
			return t.Format("Monday")
		}
	}
	return "Day " + strconv.Itoa(i+1)
}

// isWeekendDay reports whether a forecast day's date is a Saturday or
// Sunday.
func isWeekendDay(times []string, i int) bool {
	if i >= len(times) {
		return false
	}
	t, err := time.Parse("2006-01-02", times[i])
	if err != nil {
		return false
	}
	return t.Weekday() == time.Saturday || t.Weekday() == time.Sunday
}

// degrees is a temperature in both scales: "8.4 celsius (47.1 fahrenheit)".
// The units are spelled out, never "C"/"F": Betty says this aloud, and the
// bare letters read as nothing (or as the word "see") in speech.
func degrees(c float64) string {
	f := c*fahrenheitScale + fahrenheitOffset
	return strconv.FormatFloat(c, 'f', temperaturePrecision, 64) + " celsius (" + strconv.FormatFloat(f, 'f', temperaturePrecision, 64) + " fahrenheit)"
}

// usStates are the full names of the US states and DC, lower case, to the
// two-letter postal code.
var usStates = map[string]string{
	"alabama": "al", "alaska": "ak", "arizona": "az", "arkansas": "ar", "california": "ca", "colorado": "co",
	"connecticut": "ct", "delaware": "de", "florida": "fl", "georgia": "ga", "hawaii": "hi", "idaho": "id",
	"illinois": "il", "indiana": "in", "iowa": "ia", "kansas": "ks", "kentucky": "ky", "louisiana": "la",
	"maine": "me", "maryland": "md", "massachusetts": "ma", "michigan": "mi", "minnesota": "mn",
	"mississippi": "ms", "missouri": "mo", "montana": "mt", "nebraska": "ne", "nevada": "nv",
	"new hampshire": "nh", "new jersey": "nj", "new mexico": "nm", "new york": "ny", "north carolina": "nc",
	"north dakota": "nd", "ohio": "oh", "oklahoma": "ok", "oregon": "or", "pennsylvania": "pa",
	"rhode island": "ri", "south carolina": "sc", "south dakota": "sd", "tennessee": "tn", "texas": "tx",
	"utah": "ut", "vermont": "vt", "virginia": "va", "washington": "wa", "west virginia": "wv",
	"wisconsin": "wi", "wyoming": "wy", "district of columbia": "dc",
}

// splitRegion splits "carmel new york" or "carmel, ny" into the place name
// and a US state's full name. The Open-Meteo geocoder matches names only, so
// the whole phrase finds nothing. A postal code counts only after a comma
// ("carmel, in"); without one it would swallow words like "in" and "or". With
// no state, region is empty.
func splitRegion(place string) (name, region string) {
	place = strings.ToLower(strings.TrimSpace(place))
	if i := strings.LastIndex(place, ","); i > 0 {
		tail := strings.TrimSpace(place[i+1:])
		for full, code := range usStates {
			if tail == full || tail == code {
				return strings.TrimSpace(place[:i]), full
			}
		}
	}
	words := strings.Fields(strings.ReplaceAll(place, ",", " "))
	for n := 2; n >= 1; n-- {
		if len(words) <= n {
			continue
		}
		if _, ok := usStates[strings.Join(words[len(words)-n:], " ")]; ok {
			return strings.Join(words[:len(words)-n], " "), strings.Join(words[len(words)-n:], " ")
		}
	}
	return strings.Join(words, " "), ""
}

// geocodeCandidates is how many matches one name search asks for, so a
// small place with a common name ("Carmel") is not hidden behind a bigger one.
const geocodeCandidates = "10"

// geocodePick is a resolved place and the other cities of the same name the
// geocoder returned in another state or country.
type geocodePick struct {
	Result geocodeResult
	Others []geocodeResult
}

// geocode finds a place. A trailing US state is split off and used to pick
// among the matches ("carmel new york" is Carmel in New York, not Carmel in
// Indiana); when the whole name finds nothing, trailing words are dropped
// one at a time. A named state that no match carries is a miss, never a
// different place's weather.
func (d DirectRetriever) geocode(ctx context.Context, place string) (geocodeResult, bool) {
	pick, ok := d.geocodePick(ctx, place)
	return pick.Result, ok
}

// geocodePick is geocode with the other same-name matches kept, so a weather
// answer can ask which city is meant instead of silently using the first.
func (d DirectRetriever) geocodePick(ctx context.Context, place string) (geocodePick, bool) {
	name, region := splitRegion(place)
	search := func(name string) (geocodePick, bool) {
		var g geocodeResponse
		u := base(d.GeocodeURL, defaultGeocodeURL) + "/v1/search?count=" + geocodeCandidates + "&language=en&format=json&name=" + url.QueryEscape(name)
		if !d.getJSON(ctx, u, &g) {
			return geocodePick{}, false
		}
		var matches []geocodeResult
		for _, r := range g.Results {
			if region == "" || strings.EqualFold(r.Admin1, region) {
				matches = append(matches, r)
			}
		}
		if len(matches) == 0 {
			return geocodePick{}, false
		}
		pick := geocodePick{Result: matches[0]}
		for _, r := range matches[1:] {
			// Only a same-name city elsewhere is a real choice: a second
			// entry in the same state is the same place.
			if strings.EqualFold(r.Name, pick.Result.Name) &&
				!(strings.EqualFold(r.Admin1, pick.Result.Admin1) && strings.EqualFold(r.Country, pick.Result.Country)) {
				pick.Others = append(pick.Others, r)
			}
		}
		return pick, true
	}
	orig := name
	for name != "" && ctx.Err() == nil {
		if r, ok := search(name); ok {
			return r, true
		}
		i := strings.LastIndex(name, " ")
		if i <= 0 {
			break
		}
		name = name[:i]
	}
	if region != "" {
		// One-letter STT repair: "Caramel, New York" for "Carmel, New
		// York" found nothing, so try every one-letter deletion of the
		// name and keep only a match in the named region. Bounded, and it
		// never accepts a different state's place.
		for _, v := range deletionVariants(orig) {
			if r, ok := search(v); ok {
				return r, true
			}
		}
	}
	return geocodePick{}, false
}

// farApartPlace is the first other city of the same name too far from the
// chosen one for a silent pick to be safe.
func (p geocodePick) farApartPlace() (geocodeResult, bool) {
	for _, r := range p.Others {
		if greatCircleMiles(p.Result.Latitude, p.Result.Longitude, r.Latitude, r.Longitude) > weatherAmbiguousMiles {
			return r, true
		}
	}
	return geocodeResult{}, false
}

// maxFuzzyPlaceVariants bounds the one-letter deletion search for a place
// name a geocoder did not find.
const maxFuzzyPlaceVariants = 32

// deletionVariants is every word made by dropping one letter, in order,
// without duplicates: "caramel" yields "carmel".
func deletionVariants(s string) []string {
	r := []rune(s)
	if len(r) < 4 {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(r))
	for i := range r {
		if i > 0 && r[i] == r[i-1] {
			continue
		}
		v := string(r[:i]) + string(r[i+1:])
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
		if len(out) >= maxFuzzyPlaceVariants {
			break
		}
	}
	return out
}

// Observation freshness and the National Weather Service endpoint.
const (
	defaultNWSURL = "https://api.weather.gov"
	// maxObservationAge is how old a station reading may be and still be
	// called "now".
	maxObservationAge = 90 * time.Minute
)

// nwsObservation is a station's latest reading.
type nwsObservation struct {
	Station, Description string
	At                   time.Time
	TempC                float64
}

type nwsPoints struct {
	Properties struct {
		ObservationStations string `json:"observationStations"`
	} `json:"properties"`
}

type nwsStations struct {
	Features []struct {
		ID         string `json:"id"`
		Properties struct {
			StationIdentifier string `json:"stationIdentifier"`
		} `json:"properties"`
	} `json:"features"`
}

type nwsLatest struct {
	Properties struct {
		Timestamp       string `json:"timestamp"`
		TextDescription string `json:"textDescription"`
		Temperature     struct {
			Value *float64 `json:"value"`
		} `json:"temperature"`
	} `json:"properties"`
}

// observation reads the latest reading of the nearest National Weather
// Service station (US places only): it is a measurement, where Open-Meteo's
// "current" is a model value that can be several degrees off when a front
// moves through. A reading older than maxObservationAge is not used.
func (d DirectRetriever) observation(ctx context.Context, lat, lon float64) (nwsObservation, bool) {
	root := base(d.NWSURL, defaultNWSURL)
	var pts nwsPoints
	coords := strconv.FormatFloat(lat, 'f', coordinatePrecision, 64) + "," + strconv.FormatFloat(lon, 'f', coordinatePrecision, 64)
	if !d.getJSON(ctx, root+"/points/"+coords, &pts) || pts.Properties.ObservationStations == "" {
		return nwsObservation{}, false
	}
	var st nwsStations
	if !d.getJSON(ctx, d.nwsLocal(pts.Properties.ObservationStations), &st) || len(st.Features) == 0 || st.Features[0].ID == "" {
		return nwsObservation{}, false
	}
	var latest nwsLatest
	if !d.getJSON(ctx, d.nwsLocal(st.Features[0].ID)+"/observations/latest", &latest) || latest.Properties.Temperature.Value == nil {
		return nwsObservation{}, false
	}
	at, err := time.Parse(time.RFC3339, latest.Properties.Timestamp)
	if err != nil {
		return nwsObservation{}, false
	}
	now := time.Now
	if d.Now != nil {
		now = d.Now
	}
	if age := now().Sub(at); age > maxObservationAge || age < -maxObservationAge {
		return nwsObservation{}, false
	}
	return nwsObservation{Station: st.Features[0].Properties.StationIdentifier, At: at, TempC: *latest.Properties.Temperature.Value,
		Description: stripHTML(latest.Properties.TextDescription)}, true
}

// nwsLocal points a URL the National Weather Service returned at the
// configured endpoint when one is set (tests); otherwise it is unchanged.
func (d DirectRetriever) nwsLocal(u string) string {
	if d.NWSURL == "" {
		return u
	}
	if i := strings.Index(u, "://"); i >= 0 {
		if j := strings.Index(u[i+3:], "/"); j >= 0 {
			return strings.TrimRight(d.NWSURL, "/") + u[i+3+j:]
		}
	}
	return u
}

// weather is the current weather and the day's range for a place: today and
// tomorrow, the parts "weather tomorrow" needs.
func (d DirectRetriever) weather(ctx context.Context, place string) []Snippet {
	return d.weatherForecast(ctx, place, weatherWindow{days: weatherForecastDaysDefault})
}

// weatherForecast is the current weather and the forecast for a place over
// the requested window. For a US place the nearest station's reading is the
// "now"; the forecast model supplies the daily range, and stands in for
// "now" (marked as a model estimate) when no fresh reading exists. A
// weekend question is answered with the weekend's days from the window,
// with the units spelled out (she says this aloud).
func (d DirectRetriever) weatherForecast(ctx context.Context, place string, want weatherWindow) []Snippet {
	picked, ok := d.geocodePick(ctx, place)
	if !ok {
		return nil
	}
	at := picked.Result
	if other, far := picked.farApartPlace(); far {
		// Several cities share the name and are far apart: ask which one
		// rather than answer for the wrong Albany.
		return []Snippet{ambiguousPlaceSnippet(at, other)}
	}
	var (
		obs   nwsObservation
		haveO bool
		wg    sync.WaitGroup
	)
	if strings.EqualFold(at.CountryCode, "US") {
		wg.Add(1)
		go func() {
			defer wg.Done()
			obs, haveO = d.observation(ctx, at.Latitude, at.Longitude)
		}()
	}
	q := url.Values{}
	q.Set("latitude", strconv.FormatFloat(at.Latitude, 'f', coordinatePrecision, 64))
	q.Set("longitude", strconv.FormatFloat(at.Longitude, 'f', coordinatePrecision, 64))
	days := want.days
	if days <= 0 {
		days = weatherForecastDaysDefault
	}
	days = min(days, weatherForecastDaysMax)
	q.Set("current", weatherCurrentFields)
	q.Set("daily", weatherDailyFields)
	q.Set("forecast_days", strconv.Itoa(days))
	q.Set("timezone", "auto")
	var f forecastResponse
	haveF := d.getJSON(ctx, base(d.ForecastURL, defaultForecastURL)+"/v1/forecast?"+q.Encode(), &f) && f.Current != nil
	wg.Wait()
	if !haveF && !haveO {
		return nil
	}
	name := at.Name
	for _, part := range []string{at.Admin1, at.Country} {
		if part != "" && part != at.Name {
			name += ", " + part
		}
	}
	var b strings.Builder
	if len(picked.Others) > 0 {
		// The name is shared, but the other cities are close: answer for
		// this one and name it so the speaker can tell which was used.
		b.WriteString("Weather for " + name + ". ")
	}
	source := SourceOpenMeteo
	switch {
	case haveO:
		source = SourceNWS
		b.WriteString("Now (measured at station " + stripHTML(obs.Station) + " at " + obs.At.UTC().Format("15:04") + " UTC): " + degrees(obs.TempC))
		if obs.Description != "" {
			b.WriteString(", " + strings.ToLower(obs.Description))
		}
		b.WriteString(".")
	default:
		b.WriteString("Now (forecast-model estimate, not a station reading, can be off by several degrees): " + degrees(f.Current.Temperature) + ", feels like " + degrees(f.Current.Apparent))
		if desc, ok := weatherCodes[f.Current.Code]; ok {
			b.WriteString(", " + desc)
		}
		b.WriteString(", wind " + strconv.FormatFloat(f.Current.Wind, 'f', 0, 64) + " km/h, humidity " + strconv.FormatFloat(f.Current.Humidity, 'f', 0, 64) + "%.")
	}
	if haveF {
		b.WriteString(forecastText(f.Daily, days, want.weekend))
	}
	if !haveO && haveF && f.Current.Time != "" {
		b.WriteString(" Model time " + stripHTML(f.Current.Time) + " local time.")
	}
	b.WriteString(" According to " + source + ".")
	link := "https://open-meteo.com/"
	if haveO {
		link = "https://forecast.weather.gov/MapClick.php?lat=" + strconv.FormatFloat(at.Latitude, 'f', coordinatePrecision, 64) +
			"&lon=" + strconv.FormatFloat(at.Longitude, 'f', coordinatePrecision, 64)
	}
	return []Snippet{{Source: source, Title: "Weather in " + clip(stripHTML(name), maxSnippetRunes), Text: b.String(), URL: link}}
}
