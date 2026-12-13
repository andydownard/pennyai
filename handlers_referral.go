package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"
)

// referralClaimWindow is how new an account must be for a referral code it
// claims to credit the referrer.
const referralClaimWindow = 7 * 24 * time.Hour

// referralRedeemEnabled reports whether points redemption is on. It is paused
// unless REFERRAL_REDEEM_ENABLED is exactly "1": no payee or payout path
// exists yet.
func referralRedeemEnabled() bool { return os.Getenv("REFERRAL_REDEEM_ENABLED") == "1" }

// handleReferral handles GET /api/referral — returns referral code, points, and friends list.
func (s *Server) handleReferral(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	// Get or generate referral code
	var referralCode sql.NullString
	var points int
	err := s.db.QueryRow("SELECT referral_code, COALESCE(referral_points, 0) FROM users WHERE id = ?", session.UserID).Scan(&referralCode, &points)
	if err != nil {
		dbError(w, err, "We couldn't load your referral info. Please try again.")
		return
	}

	code := referralCode.String
	if !referralCode.Valid || code == "" {
		// Generate a new referral code
		codeBytes := make([]byte, 16)
		if _, err := rand.Read(codeBytes); err != nil {
			dbError(w, err, "Failed to generate referral code")
			return
		}
		code = hex.EncodeToString(codeBytes)
		result, err := s.db.Exec("UPDATE users SET referral_code = ? WHERE id = ? AND (referral_code IS NULL OR referral_code = '')", code, session.UserID)
		if err != nil {
			log.Printf("[referral] failed to save referral code: %v", err)
		} else if n, _ := result.RowsAffected(); n == 0 {
			// Another request already set the code — re-read it
			s.db.QueryRow("SELECT referral_code FROM users WHERE id = ?", session.UserID).Scan(&code)
		}
	}

	// Get referred friends
	type referredFriend struct {
		Name      string `json:"name"`
		CreatedAt string `json:"created_at"`
	}
	var friends []referredFriend
	rows, err := s.db.Query(
		"SELECT COALESCE(u.name, ''), r.created_at FROM referrals r JOIN users u ON u.id = r.referred_id WHERE r.referrer_id = ? ORDER BY r.created_at DESC",
		session.UserID,
	)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var f referredFriend
			if rows.Scan(&f.Name, &f.CreatedAt) == nil {
				friends = append(friends, f)
			}
		}
		if err := rows.Err(); err != nil {
			log.Printf("[referral] friends row iteration error: %v", err)
		}
	}
	if friends == nil {
		friends = []referredFriend{}
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"code":           code,
		"points":         points,
		"referral_count": len(friends),
		"friends":        friends,
	})
}

// handleReferralRedeem handles POST /api/referral/redeem — redeem 100 points.
// Paused (503, nothing written) unless referralRedeemEnabled.
func (s *Server) handleReferralRedeem(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	if !referralRedeemEnabled() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Redeeming points is paused. Your points are safe."})
		return
	}
	if s.socialRateLimited(w, "redeem", session.UserID) {
		return
	}

	tx, err := s.db.Begin()
	if err != nil {
		dbError(w, err, "We couldn't process your redemption. Please try again.")
		return
	}
	defer tx.Rollback()

	// Atomic check-and-deduct to prevent TOCTOU race on point balance
	result, err := tx.Exec("UPDATE users SET referral_points = referral_points - ? WHERE id = ? AND COALESCE(referral_points, 0) >= ?", referralRedeemThreshold, session.UserID, referralRedeemThreshold)
	if err != nil {
		dbError(w, err, "We couldn't process your redemption. Please try again.")
		return
	}
	if rows, _ := result.RowsAffected(); rows == 0 {
		writeBadRequest(w, "You need at least 100 points to redeem.")
		return
	}
	if _, err := tx.Exec("INSERT INTO redemptions (user_id, points, amount_cents) VALUES (?, ?, ?)", session.UserID, referralRedeemThreshold, referralRedeemCents); err != nil {
		dbError(w, err, "We couldn't process your redemption. Please try again.")
		return // the deferred Rollback restores the points
	}

	if err := tx.Commit(); err != nil {
		dbError(w, err, "We couldn't process your redemption. Please try again.")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"message": fmt.Sprintf("%d points redeemed.", referralRedeemThreshold)})
}

// handleReferralClaim handles POST /api/referral/claim — called on signup with a referral code.
func (s *Server) handleReferralClaim(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	if s.socialRateLimited(w, "claim", session.UserID) {
		return
	}

	var req struct {
		Code string `json:"code"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Code == "" {
		writeBadRequest(w, "Referral code is required.")
		return
	}

	// Look up referrer by code
	var referrerID string
	err := s.db.QueryRow("SELECT id FROM users WHERE referral_code = ?", req.Code).Scan(&referrerID)
	if err != nil {
		writeNotFound(w, "Invalid referral code.")
		return
	}

	// Don't let users refer themselves
	if referrerID == session.UserID {
		writeBadRequest(w, "You can't use your own referral code.")
		return
	}

	// Idempotent — fast path for an already-claimed referral. Not a guard: it ran
	// outside the transaction, so concurrent claims all passed it. The
	// authoritative guard is claimReferralCreditTx below.
	var existingID int
	err = s.db.QueryRow("SELECT id FROM referrals WHERE referrer_id = ? AND referred_id = ?", referrerID, session.UserID).Scan(&existingID)
	if err == nil {
		// Already claimed — return success without double-crediting
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})
		return
	}

	// Only a new account can be referred. An older one (or one with no
	// created_at) gets the same idempotent 200 and nothing is written.
	var isNew int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM users WHERE id = ? AND created_at > ?", session.UserID, time.Now().Add(-referralClaimWindow)).Scan(&isNew); err != nil {
		dbError(w, err, "We couldn't process your referral. Please try again.")
		return
	}
	if isNew == 0 {
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})
		return
	}

	tx, err := s.db.Begin()
	if err != nil {
		dbError(w, err, "We couldn't process your referral. Please try again.")
		return
	}
	defer tx.Rollback()

	// One referrer per user for life, never reciprocal: claimReferralCreditTx
	// binds referred_by atomically and credits only when it won.
	credited, err := claimReferralCreditTx(tx, referrerID, session.UserID)
	if err != nil {
		log.Printf("[referral] failed to claim referral: %v", err)
		dbError(w, err, "We couldn't process your referral. Please try again.")
		return
	}
	if !credited {
		// Already referred, reciprocal, or another request won. Idempotent
		// success, nothing credited.
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})
		return
	}

	// M2d: Track referral source
	if _, err := tx.Exec("UPDATE users SET referral_source = 'referral' WHERE id = ? AND referral_source = ''", session.UserID); err != nil {
		log.Printf("[referral] failed to record referral source for %s: %v", session.UserID, err)
		dbError(w, err, "We couldn't process your referral. Please try again.")
		return // rolls back the claim and the points
	}

	if err := tx.Commit(); err != nil {
		dbError(w, err, "We couldn't process your referral. Please try again.")
		return
	}

	writeJSON(w, http.StatusOK, map[string]bool{"success": true})
}

// claimReferralCreditTx credits referrerID with referralPointsPerInvite for
// bringing in referredID, at most once per referred user for life. All three
// steps run on tx, so the caller's commit or rollback covers them.
//
// The guard is the atomic conditional UPDATE in step 1: it binds referred_by
// only while it is empty, and never to someone referredID already referred.
// A second inviter, a leave/rejoin loop or a code claim after a join all lose
// there. Step 2 keeps the referrals ledger (and refuses a pair already in it).
// It returns true only when it credited points.
func claimReferralCreditTx(tx dbExecer, referrerID, referredID string) (bool, error) {
	// Lock both users rows in one fixed order first. Two crossed claims (A
	// claims B's code while B claims A's) then queue here instead of
	// deadlocking, and the loser's bind below takes a fresh snapshot that
	// sees the winner's referred_by, so it is not credited.
	if _, err := tx.Exec("SELECT id FROM users WHERE id IN (?, ?) ORDER BY id FOR UPDATE", referrerID, referredID); err != nil {
		return false, err
	}
	bind, err := tx.Exec(
		"UPDATE users SET referred_by = ? WHERE id = ? AND COALESCE(referred_by, '') = '' AND NOT EXISTS (SELECT 1 FROM users r WHERE r.id = ? AND r.referred_by = ?)",
		referrerID, referredID, referrerID, referredID,
	)
	if err != nil {
		return false, err
	}
	if n, err := bind.RowsAffected(); err != nil {
		return false, err
	} else if n != 1 {
		return false, nil
	}

	ins, err := tx.Exec("INSERT INTO referrals (referrer_id, referred_id) VALUES (?, ?) ON CONFLICT DO NOTHING", referrerID, referredID)
	if err != nil {
		return false, err
	}
	if n, err := ins.RowsAffected(); err != nil {
		return false, err
	} else if n != 1 {
		return false, nil
	}

	if _, err := tx.Exec("UPDATE users SET referral_points = COALESCE(referral_points, 0) + ? WHERE id = ?", referralPointsPerInvite, referrerID); err != nil {
		return false, err
	}
	return true, nil
}

// =============================================================================
// REBATE HISTORY
// =============================================================================

// handleRebates handles GET /api/rebates — returns user's rebate history and summary.
func (s *Server) handleRebates(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	type rebateEntry struct {
		ID           int    `json:"id"`
		OfferBrand   string `json:"offer_brand"`
		OfferProduct string `json:"offer_product"`
		AmountCents  int    `json:"amount_cents"`
		Status       string `json:"status"`
		CreatedAt    string `json:"created_at"`
	}

	rows, err := s.db.Query(`
		SELECT sr.id, bd.offer_brand, bd.offer_product, sr.amount_cents, sr.status, sr.created_at
		FROM swap_rebates sr
		JOIN brand_deals bd ON bd.id = sr.deal_id
		WHERE sr.user_id = ? AND sr.status <> 'duplicate'
		ORDER BY sr.created_at DESC
		LIMIT 100
	`, session.UserID)
	if err != nil {
		dbError(w, err, "Failed to load rebates")
		return
	}
	defer rows.Close()

	rebates := []rebateEntry{}
	for rows.Next() {
		var e rebateEntry
		if err := rows.Scan(&e.ID, &e.OfferBrand, &e.OfferProduct, &e.AmountCents, &e.Status, &e.CreatedAt); err != nil {
			log.Printf("[rebates] scan error: %v", err)
			continue
		}
		rebates = append(rebates, e)
	}
	if err := rows.Err(); err != nil {
		log.Printf("[rebates] row iteration error: %v", err)
	}

	// Summary totals
	var pendingCents, paidCents, totalCents int
	for _, r := range rebates {
		if r.Status == "ended" {
			continue // listed, but no rebate: the swap ended before the receipt came in
		}
		totalCents += r.AmountCents
		switch r.Status {
		case "pending":
			pendingCents += r.AmountCents
		case "paid":
			// Only a confirmed transfer is paid; 'issued' is still sending (row 46).
			paidCents += r.AmountCents
		}
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"rebates":       rebates,
		"total_cents":   totalCents,
		"pending_cents": pendingCents,
		"paid_cents":    paidCents,
	})
}
