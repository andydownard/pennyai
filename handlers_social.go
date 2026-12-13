package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// =============================================================================
// HOUSEHOLD INVITE FLOW
// =============================================================================

// Join, leave-household, referral claim and redeem each allow
// socialActionsPerUserPerHour calls per user per socialActionWindow. They
// share s.inviteLimiter under the keys "join:", "leave:", "claim:" and
// "redeem:" plus the user id; its pruning window (inviteLinkWindow) is longer.
const (
	socialActionsPerUserPerHour = 20
	socialActionWindow          = time.Hour
)

// socialRateLimited reports whether userID has used up its allowance for
// action, and if so answers 429.
func (s *Server) socialRateLimited(w http.ResponseWriter, action, userID string) bool {
	if !checkRateLimit(&s.inviteLimiter, action+":"+userID, socialActionWindow, socialActionsPerUserPerHour) {
		return false
	}
	writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many tries. Wait a while and try again."})
	return true
}

// handleInvite handles POST /api/settings/invite. It creates an invite code and
// returns the join link for the caller to share. It sends nothing; any body
// fields are ignored.
func (s *Server) handleInvite(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	// Get user's household
	invHID := getUserHouseholdID(s.db, session.UserID)

	// Auto-create household if user doesn't have one (legacy users before ALTER TABLE)
	if invHID == 0 {
		hID, err := createSoloHousehold(s.db, session.UserID)
		if err != nil {
			dbError(w, err, "Failed to create household")
			return
		}
		invHID = int64(hID)
	}

	// One user may mint a limited number of invite links per day.
	if checkRateLimit(&s.inviteLimiter, "inviter:"+session.UserID, inviteLinkWindow, inviteLinksPerInviterPerDay) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{
			"error": "You've made a lot of invites today. Try again tomorrow.",
		})
		return
	}

	// Generate random invite code
	codeBytes := make([]byte, 16)
	if _, err := rand.Read(codeBytes); err != nil {
		dbError(w, err, "Failed to generate code")
		return
	}
	code := hex.EncodeToString(codeBytes)

	// Store invite (7-day expiry)
	expiresAt := time.Now().Add(inviteExpiry)
	_, err := s.db.Exec(
		"INSERT INTO invites (household_id, code, created_by, expires_at) VALUES (?, ?, ?, ?)",
		invHID, code, session.UserID, expiresAt,
	)
	if err != nil {
		dbError(w, err, "Failed to create invite")
		return
	}

	link := fmt.Sprintf("%s/join/%s", s.config.AppBaseURL, code)
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
		"code":    code,
		"link":    link,
	})
}

// liveShareInviteSQL selects userID's invites for household hid that a list
// share minted and that can still be used. Invites made in Settings are never
// reused by a share.
const liveShareInviteSQL = `SELECT i.code FROM invites i
	JOIN shared_links sl ON sl.user_id = i.created_by AND sl.invite_code = i.code
	WHERE i.created_by = ? AND i.household_id = ? AND sl.household_id = ?
	AND i.used_by IS NULL AND i.expires_at > ?`

// shareInviteCode returns the household invite a new list share link carries.
// It runs inside the share transaction after the sharer's users row is locked,
// so one sharer's shares are serialized. A share within shareDoubleTapWindow of
// a previous share reuses that share's live invite. Otherwise it mints a new
// invite while the sharer is under inviteLinksPerInviterPerDay (one allowance
// with POST /api/settings/invite); past the cap it reuses the sharer's latest
// live share invite, or returns "" so the link stays read-only.
func (s *Server) shareInviteCode(tx dbExecer, userID string, hid int64) (string, error) {
	now := time.Now()
	var code string
	err := tx.QueryRow(liveShareInviteSQL+" AND sl.created_at > ? ORDER BY sl.id DESC LIMIT 1",
		userID, hid, hid, now, now.Add(-shareDoubleTapWindow)).Scan(&code)
	if err == nil {
		return code, nil
	}
	if err != sql.ErrNoRows {
		return "", err
	}

	if checkRateLimit(&s.inviteLimiter, "inviter:"+userID, inviteLinkWindow, inviteLinksPerInviterPerDay) {
		err := tx.QueryRow(liveShareInviteSQL+" ORDER BY i.id DESC LIMIT 1", userID, hid, hid, now).Scan(&code)
		if err == sql.ErrNoRows {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		return code, nil
	}

	codeBytes := make([]byte, 16)
	if _, err := rand.Read(codeBytes); err != nil {
		return "", err
	}
	code = hex.EncodeToString(codeBytes)
	if _, err := tx.Exec(
		"INSERT INTO invites (household_id, code, created_by, expires_at) VALUES (?, ?, ?, ?)",
		hid, code, userID, now.Add(inviteExpiry),
	); err != nil {
		return "", err
	}
	return code, nil
}

// shareInviteLive reports whether invite code can still be used: unused,
// unexpired, and its creator still in the household it points to. Any error
// counts as not live.
func (s *Server) shareInviteLive(code string) bool {
	var n int
	err := s.db.QueryRow(
		"SELECT COUNT(*) FROM invites i WHERE i.code = ? AND i.used_by IS NULL AND i.expires_at > ? AND i.household_id = (SELECT household_id FROM users WHERE id = i.created_by)",
		code, time.Now(),
	).Scan(&n)
	return err == nil && n > 0
}

// handleLeaveHousehold handles POST /api/settings/leave-household
func (s *Server) handleLeaveHousehold(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	if s.socialRateLimited(w, "leave", session.UserID) {
		return
	}

	// Remove from current household and create a new solo one
	tx, err := s.db.Begin()
	if err != nil {
		dbError(w, err, "Failed to start transaction")
		return
	}
	defer tx.Rollback()

	// A user already alone in a household has nothing to leave: answer
	// success and write nothing, so a repeat leave makes no new household.
	// The row lock serializes one user's concurrent leaves.
	var curHID int64
	if err := tx.QueryRow("SELECT COALESCE(household_id, 0) FROM users WHERE id = ? FOR UPDATE", session.UserID).Scan(&curHID); err != nil {
		dbError(w, err, "Failed to leave household")
		return
	}
	if curHID != 0 {
		var others int
		if err := tx.QueryRow("SELECT COUNT(*) FROM household_members WHERE household_id = ? AND user_id <> ?", curHID, session.UserID).Scan(&others); err != nil {
			dbError(w, err, "Failed to leave household")
			return
		}
		if others == 0 {
			writeJSON(w, http.StatusOK, map[string]interface{}{"success": true})
			return
		}
	}

	if err := detachFromHousehold(tx, session.UserID); err != nil {
		dbError(w, err, "Failed to leave household")
		return
	}

	// Create new solo household atomically within the same transaction
	if _, err := createSoloHouseholdTx(tx, session.UserID); err != nil {
		dbError(w, err, "Failed to create household")
		return
	}

	if err := tx.Commit(); err != nil {
		dbError(w, err, "Failed to leave household")
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true})
}

// detachFromHousehold takes userID out of their household inside tx, which
// holds their users row lock. Leaving and deleting an account share it.
func detachFromHousehold(tx dbExecer, userID string) error {
	// The leaver and the members left behind each carried the others'
	// allergens in Penny's cached context.
	if err := clearHouseholdContextCache(tx, userID); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM household_members WHERE user_id = ?", userID); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE users SET household_id = NULL WHERE id = ?", userID); err != nil {
		return err
	}
	// The leaver's open invites die with the membership: nobody may join a
	// household through someone who has left it.
	_, err := tx.Exec(
		"UPDATE invites SET expires_at = CURRENT_TIMESTAMP WHERE created_by = ? AND used_by IS NULL AND expires_at > CURRENT_TIMESTAMP",
		userID,
	)
	return err
}

// handleJoin handles POST /api/join
func (s *Server) handleJoin(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	if s.socialRateLimited(w, "join", session.UserID) {
		return
	}

	var req struct {
		Code string `json:"code"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Code == "" {
		writeBadRequest(w, "Code is required")
		return
	}
	// PostgreSQL text cannot hold a NUL byte; such a code can never match.
	if strings.ContainsRune(req.Code, 0) || !utf8.ValidString(req.Code) {
		writeBadRequest(w, "That invite code doesn't look right. Please check and try again.")
		return
	}

	// Look up invite
	var inviteID int
	var householdID int
	var createdBy string
	var expiresAt time.Time
	var usedBy sql.NullString
	err := s.db.QueryRow(
		"SELECT id, household_id, created_by, expires_at, used_by FROM invites WHERE code = ?",
		req.Code,
	).Scan(&inviteID, &householdID, &createdBy, &expiresAt, &usedBy)
	if errors.Is(err, sql.ErrNoRows) {
		writeNotFound(w, "That invite code doesn't look right. Please check and try again.")
		return
	}
	if err != nil {
		dbError(w, err, "We couldn't check that invite code. Please try again.")
		return
	}

	// B7: Check if user is already in the target household (don't burn the
	// invite). It runs before the used and expired checks, so a retried join
	// by someone who already joined answers 200, not 410. The inviter's own
	// code still gets the self-join 400 below.
	curHID := getUserHouseholdID(s.db, session.UserID)
	if createdBy != session.UserID && curHID != 0 && int(curHID) == householdID {
		writeJSON(w, http.StatusOK, map[string]string{"message": "You're already in this household."})
		return
	}

	if usedBy.Valid {
		writeJSON(w, http.StatusGone, map[string]string{"error": "This invite has already been used."})
		return
	}

	if time.Now().After(expiresAt) {
		writeJSON(w, http.StatusGone, map[string]string{"error": "This invite has expired. Ask for a new one."})
		return
	}

	if createdBy == session.UserID {
		writeBadRequest(w, "You can't join your own household.")
		return
	}

	// B3: Warn if user is in a different household (they'll be moved)
	// The frontend can show this warning; here we include it in response
	// but still proceed since the user explicitly chose to join
	leavingHousehold := curHID != 0 && int(curHID) != householdID

	// Move user to the inviter's household — all in one transaction
	tx, err := s.db.Begin()
	if err != nil {
		dbError(w, err, "We couldn't join you to this household. Please try again.")
		return
	}
	defer tx.Rollback()

	// Atomically claim the invite — prevents TOCTOU race with concurrent requests.
	// The invite counts only while its creator still belongs to the household
	// it points to.
	claimResult, err := tx.Exec(
		"UPDATE invites SET used_by = ?, used_at = CURRENT_TIMESTAMP WHERE id = ? AND used_by IS NULL AND expires_at > ? AND household_id = (SELECT household_id FROM users WHERE id = invites.created_by)",
		session.UserID, inviteID, time.Now(),
	)
	if err != nil {
		dbError(w, err, "We couldn't join you to this household. Please try again.")
		return
	}
	if rows, _ := claimResult.RowsAffected(); rows == 0 {
		writeJSON(w, http.StatusGone, map[string]string{"error": "This invite has already been used or expired."})
		return
	}

	// Penny's cached context carries household allergens: clear the joiner's
	// and the old household's now, and the new household's after the move.
	if err := clearHouseholdContextCache(tx, session.UserID); err != nil {
		dbError(w, err, "We couldn't join you to this household. Please try again.")
		return
	}
	_, err = tx.Exec("UPDATE users SET household_id = ? WHERE id = ?", householdID, session.UserID)
	if err != nil {
		dbError(w, err, "We couldn't join you to this household. Please try again.")
		return
	}

	if _, err := tx.Exec("DELETE FROM household_members WHERE user_id = ?", session.UserID); err != nil {
		log.Printf("[join] failed to delete old household member: %v", err)
	}
	_, err = tx.Exec(
		"INSERT INTO household_members (household_id, user_id, role, invited_by) VALUES (?, ?, 'member', ?)",
		householdID, session.UserID, createdBy,
	)
	if err != nil {
		dbError(w, err, "We couldn't join you to this household. Please try again.")
		return
	}
	if err := clearHouseholdContextCache(tx, session.UserID); err != nil {
		dbError(w, err, "We couldn't join you to this household. Please try again.")
		return
	}

	// Award points to the inviter, once per joiner for life, in this
	// transaction: a failure here rolls back the join.
	credited := false
	if createdBy != "" {
		credited, err = claimReferralCreditTx(tx, createdBy, session.UserID)
		if err != nil {
			dbError(w, err, "We couldn't join you to this household. Please try again.")
			return
		}
	}
	// M2d: Track referral source
	if _, err := tx.Exec("UPDATE users SET referral_source = 'invite' WHERE id = ? AND referral_source = ''", session.UserID); err != nil {
		dbError(w, err, "We couldn't join you to this household. Please try again.")
		return
	}

	if err := tx.Commit(); err != nil {
		dbError(w, err, "We couldn't join you to this household. Please try again.")
		return
	}
	if credited {
		log.Printf("[invite] awarded %d points to user %s for household invite", referralPointsPerInvite, createdBy)
	}

	// M2b: Penny acknowledges new household member
	var joinerName string
	s.db.QueryRow("SELECT COALESCE(name,'') FROM users WHERE id = ?", session.UserID).Scan(&joinerName)
	pennyMsg := "Welcome to the household! You're all sharing one list now."
	if joinerName != "" {
		pennyMsg = fmt.Sprintf("Welcome aboard, %s! You're all sharing one list now.", joinerName)
	}

	resp := map[string]interface{}{"success": true, "penny_message": pennyMsg}
	if leavingHousehold {
		resp["warning"] = "You left your previous household to join this one."
	}
	writeJSON(w, http.StatusOK, resp)
}

// =============================================================================
