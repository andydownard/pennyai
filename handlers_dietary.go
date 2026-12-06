package main

import (
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"
)

// Limits on PATCH /api/preferences (G30, panel B S1 and S2).
const (
	dietaryMaxEntries     = 20
	dietaryMaxEntryRunes  = 40
	dietaryPatchesPerHour = 30
)

// clearHouseholdContextCache deletes the cached learned context of userID and
// of every member of userID's current household. Penny's learned block carries
// the household's allergens, so a change to a profile or to a membership makes
// all of them stale. Call it with the transaction that makes the change.
func clearHouseholdContextCache(ex dbExecer, userID string) error {
	_, err := ex.Exec(`DELETE FROM penny_context_cache WHERE user_id = ?
		OR user_id IN (SELECT hm.user_id FROM household_members hm
			JOIN users u ON u.household_id = hm.household_id
			WHERE u.id = ? AND COALESCE(u.household_id, 0) <> 0)`,
		userID, userID)
	return err
}

// cleanDietaryEntries trims, lowercases, drops blanks and removes duplicates,
// keeping the order of first use. ok is false when the cleaned list has more
// than dietaryMaxEntries entries or any entry is longer than
// dietaryMaxEntryRunes characters.
func cleanDietaryEntries(in []string) (out []string, ok bool) {
	out = []string{}
	seen := map[string]bool{}
	for _, v := range in {
		v = strings.ToLower(strings.TrimSpace(v))
		if v == "" || seen[v] {
			continue
		}
		if len([]rune(v)) > dietaryMaxEntryRunes {
			return nil, false
		}
		seen[v] = true
		out = append(out, v)
	}
	if len(out) > dietaryMaxEntries {
		return nil, false
	}
	return out, true
}

// handleDietaryPreferences handles GET and PATCH for /api/preferences.
// GET: returns user's dietary profile (allergens, diets, avoid_brands).
// PATCH: updates dietary profile fields (partial update supported).
func (s *Server) handleDietaryPreferences(w http.ResponseWriter, r *http.Request) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	switch r.Method {
	case http.MethodGet:
		var allergens, diets, avoidBrands string
		err := s.db.QueryRow(`SELECT allergens, diets, avoid_brands
			FROM user_dietary_profiles WHERE user_id = ?`, session.UserID).
			Scan(&allergens, &diets, &avoidBrands)
		if err != nil && err != sql.ErrNoRows {
			dbError(w, err, "Failed to load dietary profile")
			return
		}
		if err == sql.ErrNoRows {
			// No profile yet — return empty arrays
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"allergens":    []string{},
				"diets":        []string{},
				"avoid_brands": []string{},
			})
			return
		}

		var a, d, ab []string
		json.Unmarshal([]byte(allergens), &a)
		json.Unmarshal([]byte(diets), &d)
		json.Unmarshal([]byte(avoidBrands), &ab)
		if a == nil {
			a = []string{}
		}
		if d == nil {
			d = []string{}
		}
		if ab == nil {
			ab = []string{}
		}

		writeJSON(w, http.StatusOK, map[string]interface{}{
			"allergens":    a,
			"diets":        d,
			"avoid_brands": ab,
		})

	case http.MethodPatch:
		if checkRateLimitBucket(&s.parseLimiter, "preferences:"+session.UserID, time.Hour, dietaryPatchesPerHour) {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many requests. Give Penny a moment."})
			return
		}
		var body struct {
			Allergens   *[]string `json:"allergens"`
			Diets       *[]string `json:"diets"`
			AvoidBrands *[]string `json:"avoid_brands"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		for _, field := range []*[]string{body.Allergens, body.Diets, body.AvoidBrands} {
			if field == nil {
				continue
			}
			cleaned, ok := cleanDietaryEntries(*field)
			if !ok {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Too many entries."})
				return
			}
			*field = cleaned
		}

		// Read existing profile (if any) for partial update
		var existAllergens, existDiets, existAvoidBrands string
		err := s.db.QueryRow(`SELECT allergens, diets, avoid_brands
			FROM user_dietary_profiles WHERE user_id = ?`, session.UserID).
			Scan(&existAllergens, &existDiets, &existAvoidBrands)
		if err != nil && err != sql.ErrNoRows {
			// Never merge over a profile that could not be read.
			dbError(w, err, "Failed to update dietary profile")
			return
		}
		if err == sql.ErrNoRows {
			existAllergens = "[]"
			existDiets = "[]"
			existAvoidBrands = "[]"
		}

		// Merge: only overwrite fields that are present in the request
		if body.Allergens != nil {
			b, _ := json.Marshal(body.Allergens)
			existAllergens = string(b)
		}
		if body.Diets != nil {
			b, _ := json.Marshal(body.Diets)
			existDiets = string(b)
		}
		if body.AvoidBrands != nil {
			b, _ := json.Marshal(body.AvoidBrands)
			existAvoidBrands = string(b)
		}

		_, err = s.db.Exec(`INSERT INTO user_dietary_profiles (user_id, allergens, diets, avoid_brands, updated_at)
			VALUES (?, ?, ?, ?, datetime('now'))
			ON CONFLICT(user_id) DO UPDATE SET
				allergens = excluded.allergens,
				diets = excluded.diets,
				avoid_brands = excluded.avoid_brands,
				updated_at = datetime('now')`,
			session.UserID, existAllergens, existDiets, existAvoidBrands)
		if err != nil {
			dbError(w, err, "Failed to update dietary profile")
			return
		}

		// Penny's learned block carries the household's allergens, so a
		// change here makes every member's cached context stale.
		if err := clearHouseholdContextCache(s.db, session.UserID); err != nil {
			log.Printf("[preferences] could not clear context cache for user %s: %v", session.UserID, err)
		}

		s.recordSignal(session.UserID, "dietary_profile_updated", "preferences", "", map[string]interface{}{
			"allergens":    existAllergens,
			"diets":        existDiets,
			"avoid_brands": existAvoidBrands,
		})

		writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true})

	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
	}
}

// handlePreferenceReset handles DELETE /api/preferences/reset.
// Hard-deletes ALL learned data for the user: dietary profile, learnings,
// signals, and context cache.
func (s *Server) handlePreferenceReset(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodDelete) {
		return
	}
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	// Delete from all learning-related tables
	s.db.Exec("DELETE FROM user_dietary_profiles WHERE user_id = ?", session.UserID)
	s.db.Exec("DELETE FROM penny_learnings WHERE scope = 'user' AND scope_id = ?", session.UserID)
	s.db.Exec("DELETE FROM user_signals WHERE user_id = ?", session.UserID)
	s.db.Exec("DELETE FROM penny_context_cache WHERE user_id = ?", session.UserID)
	// Housemates' contexts carried this user's allergens.
	if err := clearHouseholdContextCache(s.db, session.UserID); err != nil {
		log.Printf("[preferences] could not clear context cache for user %s: %v", session.UserID, err)
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true})
}
