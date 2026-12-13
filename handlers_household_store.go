package main

import (
	"database/sql"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// maxStoreNameLen bounds a selected store name, in characters.
const maxStoreNameLen = 120

// storeSelectsPerMinute caps PUT /api/household/store per user.
const storeSelectsPerMinute = 30

// handleHouseholdStore handles PUT /api/household/store {"store_name": "..."}.
// Store Mode sends the store the household is shopping at; an empty name
// clears it. Setting a value is idempotent: a repeat changes nothing.
func (s *Server) handleHouseholdStore(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPut) {
		return
	}
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	if checkRateLimitBucket(&s.parseLimiter, "household-store:"+session.UserID, time.Minute, storeSelectsPerMinute) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many requests. Please wait a moment."})
		return
	}
	var req struct {
		StoreName *string `json:"store_name"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.StoreName == nil {
		writeBadRequest(w, "store_name is required")
		return
	}
	name := strings.TrimSpace(*req.StoreName)
	if utf8.RuneCountInString(name) > maxStoreNameLen {
		writeBadRequest(w, "That store name is too long.")
		return
	}
	if _, err := s.db.Exec(
		"UPDATE households SET store_name = ?, store_set_at = CURRENT_TIMESTAMP "+
			"WHERE id = (SELECT household_id FROM users WHERE id = ?) AND store_name IS DISTINCT FROM ?",
		name, session.UserID, name,
	); err != nil {
		dbError(w, err, "We couldn't save your store. Please try again.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"store_name": name})
}

// householdSelectedStore returns the store a household last chose in Store
// Mode, and the id of a stores row with that name (0 when there is none).
// The trip snapshot reads it to record where the trip happened.
func householdSelectedStore(db dbExecer, householdID int64) (string, int64) {
	var name string
	if err := db.QueryRow("SELECT COALESCE(store_name, '') FROM households WHERE id = ?", householdID).Scan(&name); err != nil || name == "" {
		return "", 0
	}
	var id sql.NullInt64
	db.QueryRow("SELECT id FROM stores WHERE name = ? ORDER BY id LIMIT 1", name).Scan(&id)
	return name, id.Int64
}
