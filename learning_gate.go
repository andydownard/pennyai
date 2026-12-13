package main

import (
	"net/http"
	"strings"
	"time"
)

// "Learn from my choices" is one saved flag, users.penny_autotune. Every
// learning write and every learning read checks it: signals, brand history,
// aisle history, swap predictions, Penny's learned context and the background
// job that rebuilds them. Dietary settings and money records (swap events,
// rebates) are not learning and are kept either way.

// learningOn reports whether userID has "Learn from my choices" on. Any read
// error counts as off.
func learningOn(q dbExecer, userID string) bool {
	var on int
	if err := q.QueryRow("SELECT COALESCE(penny_autotune, 0) FROM users WHERE id = ?", userID).Scan(&on); err != nil {
		return false
	}
	return on == 1
}

// lockLearner locks userID's users row until tx ends and reports whether
// learning is on. Every write of a learned fact about one user, and forget,
// takes this lock first, so a forget and a learning write never interleave:
// a write that runs after a forget sees the fact as forgotten.
func lockLearner(tx dbExecer, userID string) bool {
	var on int
	if err := tx.QueryRow("SELECT COALESCE(penny_autotune, 0) FROM users WHERE id = ? FOR UPDATE", userID).Scan(&on); err != nil {
		return false
	}
	return on == 1
}

// withLearner runs fn in a transaction holding userID's learner lock, only
// while learning is on. fn's error rolls everything back.
func withLearner(db *PGDB, userID string, fn func(tx dbExecer) error) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if !lockLearner(tx, userID) {
		return nil
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// learningOffUsers returns every user with learning off, for the background
// jobs. On error the jobs skip their run rather than learn about anyone.
func learningOffUsers(q dbExecer) (map[string]bool, error) {
	rows, err := q.Query("SELECT id FROM users WHERE COALESCE(penny_autotune, 0) <> 1")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	off := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		off[id] = true
	}
	return off, rows.Err()
}

// forgottenFacts returns, per user, the facts they told Penny to forget.
func forgottenFacts(q dbExecer) (map[string]map[string]bool, error) {
	rows, err := q.Query("SELECT user_id, fact FROM learning_forgotten")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]bool{}
	for rows.Next() {
		var uid, fact string
		if err := rows.Scan(&uid, &fact); err != nil {
			return nil, err
		}
		if out[uid] == nil {
			out[uid] = map[string]bool{}
		}
		out[uid][fact] = true
	}
	return out, rows.Err()
}

// factForgotten reports whether userID told Penny to forget fact. A read
// error counts as forgotten.
func factForgotten(q dbExecer, userID, fact string) bool {
	var n int
	if err := q.QueryRow("SELECT COUNT(*) FROM learning_forgotten WHERE user_id = ? AND fact = ?", userID, fact).Scan(&n); err != nil {
		return true
	}
	return n > 0
}

// brandFact names the learned brand preference for one product category.
func brandFact(category string) string {
	return "brand:" + strings.ToLower(strings.TrimSpace(category))
}

const (
	forgetFactMaxLen     = 200
	forgetFactsPerHour   = 60
	forgetFactRateWindow = time.Hour
)

// handleForgetFact handles POST /api/penny/forget {"fact": "<key>"}.
// fact is a key from GET /api/penny/insights user_learnings (for example
// "preferred_shopping_day" or "repurchase_cycle:milk"), or "brand:<category>"
// for a brand affinity. It deletes the fact and records it as forgotten, so
// the learning job never writes it back. Forgetting twice is the same as once.
func (s *Server) handleForgetFact(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	if checkRateLimitBucket(&s.parseLimiter, "forget:"+session.UserID, forgetFactRateWindow, forgetFactsPerHour) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many requests. Give Penny a moment."})
		return
	}
	var req struct {
		Fact string `json:"fact"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	fact := strings.TrimSpace(req.Fact)
	if fact == "" || len(fact) > forgetFactMaxLen {
		writeBadRequest(w, "Fact is required")
		return
	}
	if strings.HasPrefix(fact, "brand:") {
		fact = brandFact(strings.TrimPrefix(fact, "brand:"))
	}

	tx, err := s.db.Begin()
	if err != nil {
		dbError(w, err, "Failed to forget")
		return
	}
	defer tx.Rollback()
	// The learner lock: no learning write for this user runs between the
	// delete below and the commit. Forget works with learning on or off.
	var lockedID string
	if err := tx.QueryRow("SELECT id FROM users WHERE id = ? FOR UPDATE", session.UserID).Scan(&lockedID); err != nil {
		dbError(w, err, "Failed to forget")
		return
	}
	if _, err := tx.Exec("INSERT INTO learning_forgotten (user_id, fact) VALUES (?, ?) ON CONFLICT DO NOTHING", session.UserID, fact); err != nil {
		dbError(w, err, "Failed to forget")
		return
	}
	if category, isBrand := strings.CutPrefix(fact, "brand:"); isBrand {
		if _, err := tx.Exec("DELETE FROM brand_preferences WHERE user_id = ? AND product_category = ?", session.UserID, category); err != nil {
			dbError(w, err, "Failed to forget")
			return
		}
		if _, err := tx.Exec("DELETE FROM brand_choices WHERE user_id = ? AND product_category = ?", session.UserID, category); err != nil {
			dbError(w, err, "Failed to forget")
			return
		}
	} else if _, err := tx.Exec("DELETE FROM penny_learnings WHERE scope = 'user' AND scope_id = ? AND key = ?", session.UserID, fact); err != nil {
		dbError(w, err, "Failed to forget")
		return
	}
	// Penny's cached context may still hold the fact.
	if _, err := tx.Exec("DELETE FROM penny_context_cache WHERE user_id = ?", session.UserID); err != nil {
		dbError(w, err, "Failed to forget")
		return
	}
	if err := tx.Commit(); err != nil {
		dbError(w, err, "Failed to forget")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "fact": fact})
}
