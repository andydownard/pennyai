package main

import (
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
)

// handleFullyFreeReceiptVerify processes POST /api/receipt/verify for fully_free deals.
// Proof of purchase is server-side only (REB-5): the shopper's own scanned
// receipt must have produced a verified swap_claims row for this rebate's swap
// event, with a priced line naming the deal's product or brand. The rebate is
// that line's price capped at max_rebate_cents; the client's receipt_price_cents
// and receipt_image are accepted for old callers and ignored. Then we debit the
// brand's budget (rebate + platform fee), consuming the reservation the accept
// made (REB-10), and update the rebate status.
func (s *Server) handleFullyFreeReceiptVerify(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	var req struct {
		RebateID          int    `json:"rebate_id"`
		ReceiptImage      string `json:"receipt_image"`       // ignored (REB-5); kept so old callers decode
		ReceiptPriceCents int    `json:"receipt_price_cents"` // ignored (REB-5); the server's receipt line sets the amount
	}
	if !decodeJSON(w, r, &req) {
		return
	}

	if req.RebateID <= 0 {
		writeBadRequest(w, "rebate_id is required")
		return
	}

	// Load rebate and verify ownership + status
	var rebateUserID string
	var dealID, amountCents, swapEventID int
	var rebateStatus string
	err := s.db.QueryRow(
		"SELECT user_id, deal_id, amount_cents, status, swap_event_id FROM swap_rebates WHERE id = ?",
		req.RebateID,
	).Scan(&rebateUserID, &dealID, &amountCents, &rebateStatus, &swapEventID)
	if err != nil {
		writeNotFound(w, "Rebate not found")
		return
	}
	if rebateUserID != session.UserID {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Not your rebate"})
		return
	}

	// Only pending_purchase rebates can be verified. Fast path only: the
	// authoritative guard is the conditional UPDATE inside the transaction below.
	if rebateStatus != "pending_purchase" {
		writeConflict(w, "Rebate is not awaiting purchase verification")
		return
	}

	// Rate limit: max 5 fully_free verifications per user per day. Consumed only
	// after ownership and status check out, so a 403 or 404 does not burn one of
	// the user's attempts — otherwise anyone could exhaust a victim's daily quota
	// by guessing rebate ids.
	val, _ := s.earningsUploadLimiter.LoadOrStore(fmt.Sprintf("ff_%s", session.UserID), &rateBucket{})
	rb := val.(*rateBucket)
	rb.mu.Lock()
	now := time.Now()
	cutoff := now.Add(-24 * time.Hour)
	recent := []time.Time{}
	for _, t := range rb.times {
		if t.After(cutoff) {
			recent = append(recent, t)
		}
	}
	if len(recent) >= 5 {
		rb.mu.Unlock()
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Verification rate limit exceeded. Try again tomorrow."})
		return
	}
	rb.times = append(recent, now)
	rb.mu.Unlock()

	// Load deal to get max_rebate, platform_fee, UPC, deal_type
	var maxRebateCents, platformFeeCents, budgetTotal int
	var dealType, upc, offerBrand, offerProduct string
	err = s.db.QueryRow(
		"SELECT deal_type, max_rebate_cents, platform_fee_cents, upc, total_budget_cents, offer_brand, offer_product FROM brand_deals WHERE id = ?",
		dealID,
	).Scan(&dealType, &maxRebateCents, &platformFeeCents, &upc, &budgetTotal, &offerBrand, &offerProduct)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to load deal"})
		return
	}
	if dealType != "fully_free" {
		writeBadRequest(w, "Deal is not a fully free trial")
		return
	}

	// Server proof of purchase (REB-5): the cheapest qualifying line on a receipt
	// this user scanned that produced a verified claim for this swap event.
	receiptPrice, found, err := s.fullyFreeReceiptPrice(session.UserID, swapEventID, offerBrand, offerProduct)
	if err != nil {
		log.Printf("[fully_free] failed to load receipt proof for rebate %d: %v", req.RebateID, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process verification"})
		return
	}
	if !found {
		writeConflict(w, "Scan your receipt first")
		return
	}

	// Determine actual rebate: MIN(server receipt price, max_rebate_cents)
	actualRebate := receiptPrice
	if actualRebate > maxRebateCents {
		actualRebate = maxRebateCents
	}

	// Total cost to brand: rebate + platform fee
	totalDebit := actualRebate + platformFeeCents

	// Begin transaction for atomic budget debit + rebate update
	tx, err := s.db.Begin()
	if err != nil {
		log.Printf("[fully_free] failed to begin tx: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process verification"})
		return
	}
	defer tx.Rollback()

	// Lock the rebate row FIRST and read the reservation it still holds
	// (REB-10). The row lock serialises this verification with any other
	// verification of the same rebate and with the reservation sweep, so the
	// hold read here is consumed exactly once and never also released. The
	// status read above happened before tx.Begin (B11): a concurrent loser
	// finds the row no longer pending_purchase and gets a 409 before any money
	// moves.
	var heldCents int
	var holdLive bool
	err = tx.QueryRow(
		`SELECT reserved_cents, (reserved_cents > 0 AND reserved_until > NOW())
		 FROM swap_rebates WHERE id = ? AND user_id = ? AND status = 'pending_purchase' FOR UPDATE`,
		req.RebateID, session.UserID,
	).Scan(&heldCents, &holdLive)
	if err == sql.ErrNoRows {
		writeConflict(w, "Rebate is not awaiting purchase verification")
		return
	}
	if err != nil {
		log.Printf("[fully_free] failed to lock rebate %d: %v", req.RebateID, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to update rebate"})
		return
	}

	verifiedAt := time.Now().UTC().Format("2006-01-02 15:04:05")
	claim, err := tx.Exec(
		`UPDATE swap_rebates SET status = 'verified', amount_cents = ?, verified_amount_cents = ?, verified_at = ?, receipt_image_url = ?,
		        reserved_cents = 0
		 WHERE id = ? AND user_id = ? AND status = 'pending_purchase'`,
		actualRebate, actualRebate, verifiedAt, "", req.RebateID, session.UserID,
	)
	if err != nil {
		log.Printf("[fully_free] failed to update rebate %d: %v", req.RebateID, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to update rebate"})
		return
	}
	claimed, err := claim.RowsAffected()
	if err != nil {
		log.Printf("[fully_free] failed to read rebate update result for %d: %v", req.RebateID, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to update rebate"})
		return
	}
	if claimed != 1 {
		writeConflict(w, "Rebate is not awaiting purchase verification")
		return
	}

	// Move the hold from reserved to spent, in one UPDATE. A live reservation
	// that covers the cost pays unconditionally: the money was set aside at
	// accept. Otherwise (no reservation, an expired one, or a cost above the
	// hold) the debit needs free budget: spent + debit + every other live
	// reservation must stay within the budget. An expired hold not yet swept is
	// released here, which is the same arithmetic as a sweep followed by
	// today's conditional debit.
	debitSQL := `UPDATE brand_deals SET budget_reserved_cents = budget_reserved_cents - ?, budget_spent_cents = budget_spent_cents + ?
		 WHERE id = ?`
	debitArgs := []interface{}{heldCents, totalDebit, dealID}
	if !holdLive || totalDebit > heldCents {
		debitSQL += " AND (total_budget_cents = 0 OR budget_spent_cents + ? + budget_reserved_cents - ? <= total_budget_cents)"
		debitArgs = append(debitArgs, totalDebit, heldCents)
	}
	result, err := tx.Exec(debitSQL, debitArgs...)
	if err != nil {
		log.Printf("[fully_free] failed to debit deal %d budget: %v", dealID, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process verification"})
		return
	}
	if rows, _ := result.RowsAffected(); rows == 0 {
		// The deferred tx.Rollback() leaves the rebate pending_purchase and
		// its reservation (if any) where it was.
		writeBadRequest(w, "Deal budget exhausted — rebate cannot be verified")
		return
	}

	// The rebate was already marked verified by the guarded claim at the top of
	// this transaction.

	// Auto-pause deal if budget now exhausted
	var newBudgetSpent int
	tx.QueryRow("SELECT budget_spent_cents FROM brand_deals WHERE id = ?", dealID).Scan(&newBudgetSpent)
	if budgetTotal > 0 && newBudgetSpent >= budgetTotal {
		if _, err := tx.Exec("UPDATE brand_deals SET status = 'paused' WHERE id = ?", dealID); err != nil {
			log.Printf("[fully_free] failed to auto-pause deal %d: %v", dealID, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process verification"})
			return
		}
		log.Printf("[fully_free] deal %d auto-paused: budget exhausted", dealID)
	}

	if err := tx.Commit(); err != nil {
		log.Printf("[fully_free] failed to commit verification tx: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process verification"})
		return
	}

	// 30-day hold: payout will be processed after 30 days (existing payout mechanism handles this)
	payoutDate := time.Now().Add(rebateHoldDays * 24 * time.Hour).Format("January 2, 2006")

	log.Printf("[fully_free] verified rebate %d for user %s: actual_rebate=%d, platform_fee=%d, total_debit=%d",
		req.RebateID, session.UserID, actualRebate, platformFeeCents, totalDebit)

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success":              true,
		"verified_amount_cents": actualRebate,
		"payout_date":          payoutDate,
		"message":              fmt.Sprintf("Rebate confirmed! $%.2f will be credited on %s.", float64(actualRebate)/100, payoutDate),
	})
}

// fullyFreeReceiptPrice returns the smallest price on a receipt line that proves
// userID bought the deal's product: the receipt produced a verified swap claim
// for swapEventID owned by userID, and the line's server-extracted matched_name
// contains the offer product or brand (the predicate verifySwapPurchases uses).
// Empty needles never match, so a deal with a blank brand cannot match any line.
func (s *Server) fullyFreeReceiptPrice(userID string, swapEventID int, offerBrand, offerProduct string) (int, bool, error) {
	rows, err := s.db.Query(
		`SELECT rli.matched_name, rli.price_cents
		 FROM swap_claims sc
		 JOIN receipts r ON r.id = sc.receipt_id AND r.user_id = sc.user_id
		 JOIN receipt_line_items rli ON rli.receipt_id = sc.receipt_id
		 WHERE sc.swap_event_id = ? AND sc.user_id = ? AND sc.status = 'verified'
		   AND rli.confidence IN ('high', 'medium') AND rli.matched_name != '' AND rli.price_cents > 0`,
		swapEventID, userID,
	)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()

	productLower := strings.ToLower(strings.TrimSpace(offerProduct))
	brandLower := strings.ToLower(strings.TrimSpace(offerBrand))
	best, found := 0, false
	for rows.Next() {
		var name string
		var price int
		if err := rows.Scan(&name, &price); err != nil {
			return 0, false, err
		}
		nameLower := strings.ToLower(name)
		if (productLower != "" && strings.Contains(nameLower, productLower)) ||
			(brandLower != "" && strings.Contains(nameLower, brandLower)) {
			if !found || price < best {
				best, found = price, true
			}
		}
	}
	if err := rows.Err(); err != nil {
		return 0, false, err
	}
	return best, found, nil
}

// handleFullyFreeRebates returns fully_free rebates awaiting verification for a user.
// GET /api/rebates/pending — shows deals the user accepted but hasn't verified yet.
func (s *Server) handleFullyFreeRebates(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}

	rows, err := s.db.Query(`
		SELECT sr.id, sr.amount_cents, sr.status, sr.created_at, sr.verified_amount_cents,
		       sr.verified_at, bd.offer_brand, bd.offer_product, bd.upc,
		       bd.receipt_grace_days, bd.max_rebate_cents
		FROM swap_rebates sr
		JOIN brand_deals bd ON bd.id = sr.deal_id
		WHERE sr.user_id = ? AND bd.deal_type = 'fully_free' AND sr.status <> 'duplicate'
		ORDER BY sr.created_at DESC LIMIT 50`,
		session.UserID,
	)
	if err != nil {
		dbError(w, err, "Failed to load rebates")
		return
	}
	defer rows.Close()

	type fullyFreeRebate struct {
		ID                  int    `json:"id"`
		AmountCents         int    `json:"amount_cents"`
		Status              string `json:"status"`
		CreatedAt           string `json:"created_at"`
		VerifiedAmountCents int    `json:"verified_amount_cents"`
		VerifiedAt          string `json:"verified_at"`
		OfferBrand          string `json:"offer_brand"`
		OfferProduct        string `json:"offer_product"`
		UPC                 string `json:"upc"`
		ReceiptGraceDays    int    `json:"receipt_grace_days"`
		MaxRebateCents      int    `json:"max_rebate_cents"`
	}
	rebates := []fullyFreeRebate{}
	for rows.Next() {
		var r fullyFreeRebate
		var verifiedAt sql.NullString
		if err := rows.Scan(&r.ID, &r.AmountCents, &r.Status, &r.CreatedAt,
			&r.VerifiedAmountCents, &verifiedAt,
			&r.OfferBrand, &r.OfferProduct, &r.UPC,
			&r.ReceiptGraceDays, &r.MaxRebateCents); err != nil {
			log.Printf("[fully_free] scan error: %v", err)
			continue
		}
		if verifiedAt.Valid {
			r.VerifiedAt = verifiedAt.String
		}
		rebates = append(rebates, r)
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"rebates": rebates,
	})
}

