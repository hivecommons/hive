package betty

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Distance questions (testing-betty conference-cadence battery, 2026-12-05):
// "Betty, how far is Carmel from Albany?" was answered "the context has no
// distance data ... I'd rather not guess", and the follow-up "Yeah, and how
// long by car?" was dropped. A distance between two named places is
// computable: the direct weather source already geocodes, so both places are
// geocoded and the great-circle distance is computed. A driving time is
// stated as a bounded estimate from that distance with the assumption named,
// or omitted; never "I'm not sure" when the computation is possible, and
// never a fabricated precise route.

// Distance source and estimate constants.
const (
	// SourceDistance names the distance answer's source: the coordinates
	// come from Open-Meteo's geocoder, the distance is computed from them.
	SourceDistance = "Open-Meteo geocoding (distance estimate)"
	// earthRadiusKm is the mean Earth radius for the great-circle formula.
	earthRadiusKm = 6371.0088
	// milesPerKm converts kilometres to miles.
	milesPerKm = 0.621371
	// Road factors turn a straight-line distance into a plausible driving
	// distance (roads are not straight).
	roadFactorLow  = 1.15
	roadFactorHigh = 1.35
	// Drive speeds bound the estimate, in miles per hour: an average over a
	// mixed route, not a speed limit.
	driveSpeedLowMph  = 45.0
	driveSpeedHighMph = 65.0
	// driveRoundMinutes rounds the bound to a readable five-minute step.
	driveRoundMinutes = 5
	// travelThreadWindow is how long after a distance answer a "how long by
	// car" follow-up still belongs to the same two places.
	travelThreadWindow = 15 * time.Minute
	// travelQueryPrefix opens the synthetic query a driving-time follow-up
	// becomes, so the direct source can parse the pair it reuses.
	travelQueryPrefix = "driving time from "
	// travelQueryJoin joins the two places in that query.
	travelQueryJoin = " to "
)

var (
	// farFromRE reads "how far is A from B".
	farFromRE = regexp.MustCompile(`(?i)\bhow far (?:is|are|is it|are they)\s+(.+?)\s+from\s+(.+?)\s*[?.!]*$`)
	// distanceBetweenRE reads "distance between A and B" / "distance from A to B".
	distanceBetweenRE = regexp.MustCompile(`(?i)\b(?:the\s+)?distance\s+(?:between|from)\s+(.+?)\s+(?:and|to|from)\s+(.+?)\s*[?.!]*$`)
	// driveFromRE reads "driving time from A to B" / "how long does it take to get from A to B".
	driveFromRE = regexp.MustCompile(`(?i)\b(?:driving time|drive time|how long (?:does it take )?(?:to (?:get|drive))?)\s*(?:from\s+)?(.+?)\s+(?:to|from)\s+(.+?)\s*[?.!]*$`)
)

// travelPlaces reads the two places a distance or driving-time question
// names. It is also how a driving-time follow-up's synthetic query is
// recognised.
func travelPlaces(q string) (from, to string, ok bool) {
	for i, re := range []*regexp.Regexp{farFromRE, distanceBetweenRE, driveFromRE} {
		m := re.FindStringSubmatch(q)
		if m == nil {
			continue
		}
		if i == 1 && !distanceUnitHint(q) {
			// "the difference between A and B" is not a travel question
			// unless it asks for a distance in units or a drive.
			continue
		}
		from, to = cleanPlacePart(m[1]), cleanPlacePart(m[2])
		if from != "" && to != "" && !strings.EqualFold(from, to) {
			return from, to, true
		}
	}
	return "", "", false
}

// distanceUnitHint reports whether a "distance between A and B" question
// asks for a measured distance or a drive, not a metaphorical one
// ("the distance between the two designs").
func distanceUnitHint(q string) bool {
	low := strings.ToLower(q)
	for _, x := range []string{"mile", " km", "kilomet", "drive", "driving", "car", "road", "far"} {
		if strings.Contains(low, x) {
			return true
		}
	}
	return false
}

// placePartTail are trailing words that are not part of a place in a
// distance question ("... from Albany right now", "... by car").
var placePartTail = regexp.MustCompile(`(?i)(?:\s+(?:right now|now|today|tomorrow|please|by car|by road|driving|drive time))+$`)

// placePartLead are leading words that introduce the place ("... from the
// city of Albany").
var placePartLead = regexp.MustCompile(`(?i)^(?:the\s+(?:city|town|village)\s+of\s+|the\s+)`)

// cleanPlacePart is a place as named, without the framing around it.
func cleanPlacePart(s string) string {
	s = strings.Join(words(strings.TrimSpace(s)), " ")
	s = placePartLead.ReplaceAllString(s, "")
	s = placePartTail.ReplaceAllString(s, "")
	return strings.Join(strings.Fields(s), " ")
}

// isDriveTimeFollowUp reports whether text continues a distance answer by
// asking how long the drive takes: "yeah, and how long by car", "what's the
// drive time", "how long does it take".
func isDriveTimeFollowUp(text string) bool {
	w := words(text)
	if len(w) == 0 {
		return false
	}
	hasTravel := false
	for _, x := range w {
		switch strings.Trim(x, "'") {
		case "car", "drive", "driving", "road":
			hasTravel = true
		}
	}
	if !hasTravel {
		return false
	}
	low := strings.ToLower(text)
	for _, x := range []string{"how long", "how far", "what's", "what is", "how is"} {
		if strings.Contains(low, x) {
			return true
		}
	}
	return IsQuestion(text)
}

// travelThread is the pair of places of the distance exchange in progress,
// so a "how long by car" follow-up reuses them.
type travelThread struct {
	from, to string
	at       time.Time
}

// rememberTravelThread keeps the pair of a distance answer for its
// follow-ups.
func (e *Engine) rememberTravelThread(from, to string, now time.Time) {
	if from == "" || to == "" {
		return
	}
	e.travel = travelThread{from: from, to: to, at: now}
}

// travelFollow rewrites a driving-time follow-up into a query that names the
// places of the distance exchange it continues.
func (e *Engine) travelFollow(trig *Trigger, now time.Time) bool {
	t := e.travel
	if t.from == "" || t.to == "" || now.Sub(t.at) > travelThreadWindow {
		return false
	}
	if !isDriveTimeFollowUp(trig.Rest) {
		return false
	}
	if _, _, ok := travelPlaces(trig.Rest); ok {
		// The line names its own places: it is a new question, not a
		// follow-up to the last pair.
		return false
	}
	e.travel.at = now
	trig.Rest = travelQueryPrefix + t.from + travelQueryJoin + t.to
	return true
}

// distanceAnswer geocodes both places and answers with the great-circle
// distance, plus a bounded driving-time estimate when the question asks how
// long the drive is (and, for a plain "how far", as useful context).
func (d DirectRetriever) distanceAnswer(ctx context.Context, from, to string) []Snippet {
	a, ok := d.geocode(ctx, from)
	if !ok {
		return nil
	}
	b, ok := d.geocode(ctx, to)
	if !ok {
		return nil
	}
	miles := greatCircleMiles(a.Latitude, a.Longitude, b.Latitude, b.Longitude)
	km := miles / milesPerKm
	if miles < 0.5 {
		return []Snippet{{Source: SourceDistance, Title: "Distance",
			Text: fmt.Sprintf("%s and %s are at practically the same place (under a mile apart), according to %s.", placeLabel(a), placeLabel(b), SourceDistance)}}
	}
	driveLow, driveHigh := drivingHours(miles)
	if driveHigh <= driveLow {
		driveHigh = driveLow + float64(driveRoundMinutes)/60
	}
	text := fmt.Sprintf("The straight-line distance from %s to %s is about %.0f miles (%.0f km).",
		placeLabel(a), placeLabel(b), miles, km)
	text += fmt.Sprintf(" A drive is longer than the straight line; with no live traffic or routing data, plan roughly %s to %s at a typical average speed. That is a bounded estimate from the two coordinates, not a live route.",
		durationText(driveLow), durationText(driveHigh))
	text += " According to " + SourceDistance + "."
	return []Snippet{{
		Source: SourceDistance,
		Title:  "Distance from " + clip(placeLabel(a), maxSnippetRunes) + " to " + clip(placeLabel(b), maxSnippetRunes),
		Text:   clip(text, maxDirectTextRunes),
	}}
}

// distanceUnavailableSnippet is what the model is told when a distance
// question named places that could not be geocoded: she says plainly that
// she could not place them, and does not guess or web-search a route.
func distanceUnavailableSnippet() Snippet {
	return Snippet{Source: "distance unavailable", Title: "Places not recognized",
		Text: "A distance could not be computed: one or both places named could not be recognized. The answer is one short sentence saying you could not place the places; state no distance or driving time. Nothing here needs research."}
}

// greatCircleMiles is the great-circle (haversine) distance in miles.
func greatCircleMiles(lat1, lon1, lat2, lon2 float64) float64 {
	const degToRad = math.Pi / 180
	phi1, phi2 := lat1*degToRad, lat2*degToRad
	dPhi, dLambda := (lat2-lat1)*degToRad, (lon2-lon1)*degToRad
	a := math.Sin(dPhi/2)*math.Sin(dPhi/2) +
		math.Cos(phi1)*math.Cos(phi2)*math.Sin(dLambda/2)*math.Sin(dLambda/2)
	km := 2 * earthRadiusKm * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
	return km * milesPerKm
}

// drivingHours bounds how long a drive of the given straight-line miles
// takes: a road factor for the detour and average speeds for the range.
func drivingHours(miles float64) (low, high float64) {
	low = miles * roadFactorLow / driveSpeedHighMph
	high = miles * roadFactorHigh / driveSpeedLowMph
	return low, high
}

// durationText renders a bound rounded to a readable five-minute step:
// "1 hour 25 minutes", "55 minutes".
func durationText(hours float64) string {
	minutes := int(math.Round(hours*60/float64(driveRoundMinutes))) * driveRoundMinutes
	if minutes < driveRoundMinutes {
		minutes = driveRoundMinutes
	}
	h, m := minutes/60, minutes%60
	switch {
	case h == 0:
		return strconv.Itoa(m) + " minutes"
	case m == 0:
		return pluralHour(h)
	default:
		return pluralHour(h) + " " + strconv.Itoa(m) + " minutes"
	}
}

// pluralHour is "1 hour" / "2 hours".
func pluralHour(h int) string {
	if h == 1 {
		return "1 hour"
	}
	return strconv.Itoa(h) + " hours"
}

// placeLabel names a geocoded place as "Name, Region, Country", without
// repeating a region that is the name.
func placeLabel(g geocodeResult) string {
	name := g.Name
	for _, part := range []string{g.Admin1, g.Country} {
		if part != "" && !strings.EqualFold(part, g.Name) && !strings.Contains(strings.ToLower(name), strings.ToLower(part)) {
			name += ", " + part
		}
	}
	return name
}
