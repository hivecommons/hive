package dashboard

import (
	"encoding/json"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Registration client attribution (hivecommons/hive#24544): a registration may
// name the client it came from — hivectl, the terminal UI, the hivectl web
// page, just contribute-setup, or an outside tool such as Forager. The first
// registration's client is stored on the contributor and never overwritten;
// the hive owner sees a count per client, never a per-person value. It is
// self-reported and a measurement only: no trust, tier or admission decision
// reads it.

// ContributorRegistrationClient is the client a contributor registered through.
type ContributorRegistrationClient struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// registrationClientUnknown is stored for a missing name or a malformed value,
// and counted for profiles registered before clients were recorded.
const registrationClientUnknown = "unknown"

const (
	maxRegistrationClientVersion  = 32
	defaultRegistrationClientDays = 30
	maxRegistrationClientDays     = 3650
)

var registrationClientNameRE = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

// parseRegistrationClient turns the register body's optional "client" value
// into what is stored. It never fails: absent means no client was named, and
// anything that is not {"name": <[a-z0-9-]{1,32}>, "version": <≤32 printable
// chars>} stores "unknown" for the bad part so registration cannot fail on it.
func parseRegistrationClient(raw json.RawMessage) *ContributorRegistrationClient {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var in struct {
		Name    any `json:"name"`
		Version any `json:"version"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return &ContributorRegistrationClient{Name: registrationClientUnknown}
	}
	out := &ContributorRegistrationClient{Name: registrationClientUnknown}
	if name, ok := in.Name.(string); ok && registrationClientNameRE.MatchString(name) {
		out.Name = name
	}
	switch v := in.Version.(type) {
	case nil:
	case string:
		v = strings.TrimSpace(v)
		if v != "" {
			if len(v) <= maxRegistrationClientVersion && strings.IndexFunc(v, func(r rune) bool { return !unicode.IsPrint(r) }) < 0 {
				out.Version = v
			} else {
				out.Version = registrationClientUnknown
			}
		}
	default:
		out.Version = registrationClientUnknown
	}
	return out
}

// RegistrationClientCount is one client's row in the owner's count.
type RegistrationClientCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// countRegistrationClients counts profiles registered at or after since (all
// of them when since is zero) by registration client, largest first.
func countRegistrationClients(profiles []ContributorProfile, since time.Time) ([]RegistrationClientCount, int) {
	counts := map[string]int{}
	total := 0
	for i := range profiles {
		if !since.IsZero() {
			at, err := time.Parse(time.RFC3339, profiles[i].RegisteredAt)
			if err != nil || at.Before(since) {
				continue
			}
		}
		name := registrationClientUnknown
		if c := profiles[i].RegisteredVia; c != nil && c.Name != "" {
			name = c.Name
		}
		counts[name]++
		total++
	}
	out := make([]RegistrationClientCount, 0, len(counts))
	for name, n := range counts {
		out = append(out, RegistrationClientCount{Name: name, Count: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Name < out[j].Name
	})
	return out, total
}

// handleContributorRegistrationClients is GET
// /api/contributors/registration-clients?days=N: owner-only counts of new
// contributors per registration client over the last N days (default 30;
// days=0 counts every registration on record).
func (s *Server) handleContributorRegistrationClients(w http.ResponseWriter, r *http.Request) {
	if !s.requestRoleAllowsOwner(r) {
		jsonError(w, "owner access required", http.StatusForbidden)
		return
	}
	days := defaultRegistrationClientDays
	if v := strings.TrimSpace(r.URL.Query().Get("days")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > maxRegistrationClientDays {
			jsonError(w, "days must be an integer from 0 to 3650", http.StatusBadRequest)
			return
		}
		days = n
	}
	var since time.Time
	resp := map[string]any{"days": days}
	if days > 0 {
		since = time.Now().UTC().AddDate(0, 0, -days)
		resp["since"] = since.Format(time.RFC3339)
	}
	clients, total := countRegistrationClients(listContributorProfiles(), since)
	resp["total"] = total
	resp["clients"] = clients
	jsonResponse(w, resp)
}
