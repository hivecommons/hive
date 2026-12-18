package hub

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// userStoreHoldLimitEnv overrides how many consecutive incomplete user-store
	// scans a hive's access list is held for before the list built from the
	// readable records is sent anyway.
	userStoreHoldLimitEnv = "HIVE_USER_STORE_HOLD_SCANS"
	// userStoreHoldLimitDefault is about the hive's 30-minute owner grace at the
	// heartbeat cadence.
	userStoreHoldLimitDefault = 3
)

func userStoreHoldLimit() int {
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(userStoreHoldLimitEnv))); err == nil && n > 0 {
		return n
	}
	return userStoreHoldLimitDefault
}

// userStoreHoldState bounds the access-list hold when a user record cannot be
// read (hivecommons/hive#25035). Each hive counts its own consecutive
// incomplete scans; a complete scan resets that hive and, once no hive is
// still counting, clears the alert.
type userStoreHoldState struct {
	mu         sync.Mutex
	incomplete map[string]int
	alert      *userStoreAlert
}

// userStoreAlert is the admin-visible record of a hold that hit its limit.
type userStoreAlert struct {
	Files []string  `json:"files"`
	Since time.Time `json:"since"`
}

var userStoreHold = &userStoreHoldState{incomplete: map[string]int{}}

// observe records one scan for hiveID and reports whether its list may be sent.
func (u *userStoreHoldState) observe(hiveID string, unreadable []string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(unreadable) == 0 {
		delete(u.incomplete, hiveID)
		if u.alert != nil {
			u.alert = nil
			slog.Info("audit: user store alert cleared; every record reads again")
		}
		return true
	}
	u.incomplete[hiveID]++
	if u.incomplete[hiveID] < userStoreHoldLimit() {
		return false
	}
	files := append([]string(nil), unreadable...)
	sort.Strings(files)
	if u.alert == nil {
		u.alert = &userStoreAlert{Since: time.Now().UTC()}
		slog.Error("audit: user store records unreadable; sending access lists from readable records",
			"files", files, "hold_scans", userStoreHoldLimit())
	}
	u.alert.Files = files
	return true
}

func (u *userStoreHoldState) current() *userStoreAlert {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.alert == nil {
		return nil
	}
	a := *u.alert
	return &a
}

// handleUserStoreAlert serves the current alert (null when none) to hub admins.
func (s *HubServer) handleUserStoreAlert(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{"alert": userStoreHold.current()})
}
