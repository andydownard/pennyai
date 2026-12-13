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
// PATCH: updates dietary profile fields (partial update supported). A PATCH
// with the revision GET returned is refused with 409 once the profile changed.
func (s *Server) handleDietaryPreferences(w http.ResponseWriter, r *http.Request) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	switch r.Method {
	case http.MethodGet:
		var allergens, diets, avoidBrands string
		var revision int
		err := s.db.QueryRow(`SELECT allergens, diets, avoid_brands, revision
			FROM user_dietary_profiles WHERE user_id = ?`, session.UserID).
			Scan(&allergens, &diets, &avoidBrands, &revision)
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
				"revision":     0,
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
			"revision":     revision,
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
			// Revision is the one GET returned. Omitted, the save is not
			// checked (older clients).
			Revision *int `json:"revision"`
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

		// Only the fields in the request change; a nil argument keeps the
		// stored value. With a revision the write lands only while the profile
		// is still at that revision, in the same statement, so a stale form
		// cannot erase what another tab or device saved (409 instead).
		var fields [3]interface{}
		for i, field := range []*[]string{body.Allergens, body.Diets, body.AvoidBrands} {
			if field != nil {
				b, _ := json.Marshal(*field)
				fields[i] = string(b)
			}
		}
		query := `INSERT INTO user_dietary_profiles (user_id, allergens, diets, avoid_brands, revision, updated_at)
			VALUES (?, COALESCE(?::jsonb, '[]'::jsonb), COALESCE(?::jsonb, '[]'::jsonb), COALESCE(?::jsonb, '[]'::jsonb), 1, NOW())
			ON CONFLICT(user_id) DO UPDATE SET
				allergens = COALESCE(?::jsonb, user_dietary_profiles.allergens),
				diets = COALESCE(?::jsonb, user_dietary_profiles.diets),
				avoid_brands = COALESCE(?::jsonb, user_dietary_profiles.avoid_brands),
				revision = user_dietary_profiles.revision + 1,
				updated_at = NOW()`
		args := []interface{}{session.UserID, fields[0], fields[1], fields[2], fields[0], fields[1], fields[2]}
		if body.Revision != nil {
			query += ` WHERE user_dietary_profiles.revision = ?`
			args = append(args, *body.Revision)
		}
		query += ` RETURNING revision, allergens::text, diets::text, COALESCE(avoid_brands, '[]'::jsonb)::text`
		var revision int
		var savedAllergens, savedDiets, savedAvoidBrands string
		err := s.db.QueryRow(query, args...).Scan(&revision, &savedAllergens, &savedDiets, &savedAvoidBrands)
		if err == sql.ErrNoRows {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "Your dietary settings changed on another device. Check them and save again."})
			return
		}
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
			"allergens":    savedAllergens,
			"diets":        savedDiets,
			"avoid_brands": savedAvoidBrands,
		})

		writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "revision": revision})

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
