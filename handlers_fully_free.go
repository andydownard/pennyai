package main

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
)

// handleFullyFreeReceiptVerify processes POST /api/receipt/verify for fully_free deals.
// The work is verifyFullyFreeRebate, which the receipt scan job also runs
// (PANEL-C A0). The client's receipt_price_cents and receipt_image are accepted
// for old callers and ignored (REB-5).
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

	// Ownership and status first, so the rate limit below is consumed only by
	// a real attempt. verifyFullyFreeRebate checks both again.
	var rebateUserID, rebateStatus string
	err := s.db.QueryRow(
		"SELECT user_id, status FROM swap_rebates WHERE id = ?", req.RebateID,
	).Scan(&rebateUserID, &rebateStatus)
	if err != nil {
		writeNotFound(w, "Rebate not found")
		return
	}
	if rebateUserID != session.UserID {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Not your rebate"})
		return
	}

	// Only pending_purchase rebates can be verified. Fast path only: the
	// authoritative guard is the locked, conditional write in verifyFullyFreeRebate.
	if rebateStatus != "pending_purchase" {
		writeConflict(w, "Rebate is not awaiting purchase verification")
		return
	}

	// Rate limit: max 5 fully_free verifications per user per day. Consumed only
	// after ownership and status check out, so a 403 or 404 does not burn one of
	// the user's attempts — otherwise anyone could exhaust a victim's daily quota
	// by guessing rebate ids.
	if checkRateLimitBucket(&s.earningsUploadLimiter, fmt.Sprintf("ff_%s", session.UserID), 24*time.Hour, 5) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Verification rate limit exceeded. Try again tomorrow."})
		return
	}

	res, err := s.verifyFullyFreeRebate(session.UserID, req.RebateID)
	if err != nil {
		log.Printf("[fully_free] verification of rebate %d failed: %v", req.RebateID, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process verification"})
		return
	}
	switch res.outcome {
	case ffVerified:
	case ffNotFound:
		writeNotFound(w, "Rebate not found")
		return
	case ffNotOwner:
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Not your rebate"})
		return
	case ffNotPending:
		writeConflict(w, "Rebate is not awaiting purchase verification")
		return
	case ffNotFullyFree:
		writeBadRequest(w, "Deal is not a fully free trial")
		return
	case ffNoProof:
		writeConflict(w, "Scan your receipt first")
		return
	case ffBudgetRefused, ffEnded:
		// The answer is unchanged; an 'ended' rebate shows on Earnings.
		writeBadRequest(w, "Deal budget exhausted — rebate cannot be verified")
		return
	}

	// 30-day hold: payout will be processed after 30 days (existing payout mechanism handles this)
	payoutDate := time.Now().Add(rebateHoldDays * 24 * time.Hour).Format("January 2, 2006")
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success":              true,
		"verified_amount_cents": res.amountCents,
		"payout_date":          payoutDate,
		"message":              fmt.Sprintf("Rebate confirmed! $%.2f will be credited on %s.", float64(res.amountCents)/100, payoutDate),
	})
}

// rebateCountsTowardSavingsSQL keeps a swap_rebates row (unaliased) in a
// shopper's savings sums: neither a 'duplicate' nor an 'ended' rebate (one
// whose swap ended before the receipt came in) is money the shopper has.
const rebateCountsTowardSavingsSQL = "status NOT IN ('duplicate', 'ended')"

// ffOutcome is what one fully_free verification did.
type ffOutcome int

const (
	ffVerified      ffOutcome = iota // paid: verified, budget debited, hold consumed
	ffNotFound                       // no such rebate
	ffNotOwner                       // the rebate belongs to another user
	ffNotPending                     // not pending_purchase (verified, ended, ... or lost a race)
	ffNotFullyFree                   // the deal is not fully_free
	ffNoProof                        // no verified claim with a qualifying receipt line
	ffBudgetRefused                  // no budget, but the rebate's own hold is live: left as it was
	ffEnded                          // no budget after the hold lapsed: the rebate is now 'ended'
)

type ffVerifyResult struct {
	outcome     ffOutcome
	amountCents int
}

// verifyFullyFreeRebate verifies one of userID's pending_purchase fully_free
// rebates. POST /api/receipt/verify and the receipt scan job
// (verifySwapPurchases) both call it.
//
// Proof of purchase is server-side only (REB-5): userID's own scanned receipt
// must have produced a verified swap_claims row for the rebate's swap event,
// with a priced line naming the deal's product or brand. The rebate is that
// line's price capped at max_rebate_cents. Then the brand's budget is debited
// (rebate + platform fee), consuming the reservation the accept made (REB-10),
// and the rebate is marked verified. Verifying moves no money to the shopper:
// a verified rebate becomes payable only through the admin payout rules
// (payableRebateSQL) after rebateHoldDays.
//
// When the debit is refused after the rebate's hold has lapsed (decision 8,
// PANEL-C), the rebate is marked 'ended' in the same transaction and any stale
// hold it still has is released. A refusal while its own hold is live leaves
// it as it was. Nothing is sent to anyone.
//
// The rebate row is locked FOR UPDATE and every write is conditional on
// status = 'pending_purchase', so concurrent callers verify or end it once.
func (s *Server) verifyFullyFreeRebate(userID string, rebateID int) (ffVerifyResult, error) {
	var rebateUserID, rebateStatus string
	var dealID, swapEventID, acceptedCapCents, acceptFeeCents, feeBooked int
	err := s.db.QueryRow(
		"SELECT user_id, deal_id, status, swap_event_id, amount_cents, accept_fee_cents, fee_booked FROM swap_rebates WHERE id = ?", rebateID,
	).Scan(&rebateUserID, &dealID, &rebateStatus, &swapEventID, &acceptedCapCents, &acceptFeeCents, &feeBooked)
	if err == sql.ErrNoRows {
		return ffVerifyResult{outcome: ffNotFound}, nil
	}
	if err != nil {
		return ffVerifyResult{}, fmt.Errorf("load rebate: %w", err)
	}
	if rebateUserID != userID {
		return ffVerifyResult{outcome: ffNotOwner}, nil
	}
	// Fast path only: the authoritative guard is the locked, conditional
	// write below.
	if rebateStatus != "pending_purchase" {
		return ffVerifyResult{outcome: ffNotPending}, nil
	}

	// The terms are the ones accepted: a pending_purchase rebate is a
	// fully_free acceptance whatever the deal says now, its cap is the
	// rebate row's amount, its fee is the one recorded at accept, and the
	// offer its receipt must show is the one its trip froze (trip_swaps),
	// never a later edit of the deal (final review B). Only an acceptance in
	// no trip, such as a claim made before trips, reads the deal's.
	var maxRebateCents, platformFeeCents, budgetTotal int
	var offerBrand, offerProduct string
	if err := s.db.QueryRow(
		`SELECT bd.max_rebate_cents, bd.platform_fee_cents, bd.total_budget_cents,
		        COALESCE(ts.offer_brand, bd.offer_brand), COALESCE(ts.offer_product, bd.offer_product)
		 FROM brand_deals bd LEFT JOIN trip_swaps ts ON ts.swap_event_id = ? WHERE bd.id = ?`,
		swapEventID, dealID,
	).Scan(&maxRebateCents, &platformFeeCents, &budgetTotal, &offerBrand, &offerProduct); err != nil {
		return ffVerifyResult{}, fmt.Errorf("load deal: %w", err)
	}
	if acceptedCapCents > 0 {
		maxRebateCents = acceptedCapCents
	}
	if acceptFeeCents >= 0 {
		platformFeeCents = acceptFeeCents
	}

	// Server proof of purchase (REB-5): the line on this event's own verified
	// claim (ProvenLine), priced alone; a claim made before receipt proof
	// shipped is priced as before.
	receiptPrice, found, err := s.fullyFreeReceiptPrice(userID, swapEventID, offerBrand, offerProduct)
	if err != nil {
		return ffVerifyResult{}, fmt.Errorf("load receipt proof: %w", err)
	}
	if !found {
		return ffVerifyResult{outcome: ffNoProof}, nil
	}
	actualRebate := receiptPrice
	if actualRebate > maxRebateCents {
		actualRebate = maxRebateCents
	}
	// The fee was spent at accept on current rebates; a rebate accepted
	// before that holds it in its reservation, at the fee it was accepted at.
	totalDebit := actualRebate
	if feeBooked == 0 {
		totalDebit += platformFeeCents
	}

	if !s.moneyGuardsOK(nil) {
		return ffVerifyResult{}, errors.New("money-critical indexes missing")
	}

	// Other shoppers' lapsed, unswept holds must not refuse this rebate
	// (release review #5): release them before deciding.
	s.reconcileExpiredHolds(dealID)

	tx, err := s.db.Begin()
	if err != nil {
		return ffVerifyResult{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback()

	// Lock the rebate row FIRST and read the reservation it still holds
	// (REB-10). The row lock serialises this verification with any other
	// verification of the same rebate and with the reservation sweep, so the
	// hold read here is consumed or released exactly once. Lock order is the
	// rebate row, then brand_deals, as in the sweep.
	var heldCents int
	var holdLive bool
	// A hold is live until it lapses, or past that when the receipt proving
	// it arrived before it lapsed (release review #4).
	err = tx.QueryRow(
		`SELECT reserved_cents, (reserved_cents > 0 AND (reserved_until > NOW() OR EXISTS (
		        SELECT 1 FROM swap_claims sc JOIN receipts r ON r.id = sc.receipt_id AND `+claimReceiptSQL("sc", "r")+`
		        WHERE sc.swap_event_id = swap_rebates.swap_event_id AND sc.user_id = swap_rebates.user_id
		          AND sc.status = 'verified' AND `+receiptArrivalSQL("r")+` < swap_rebates.reserved_until)))
		 FROM swap_rebates WHERE id = ? AND user_id = ? AND status = 'pending_purchase' FOR UPDATE`,
		rebateID, userID,
	).Scan(&heldCents, &holdLive)
	if err == sql.ErrNoRows {
		return ffVerifyResult{outcome: ffNotPending}, nil
	}
	if err != nil {
		return ffVerifyResult{}, fmt.Errorf("lock rebate: %w", err)
	}
	// Recheck the proof inside this transaction with its line locked: a
	// rejection that committed after the price was read wins, and one that
	// comes later waits for this commit (PR 160 re-review 3). A claim made
	// before receipt proof shipped verifies as before (owner decision
	// 2026-12-14).
	lockedPrice, proven, err := lockProvenLine(tx, swapEventID)
	if err != nil {
		return ffVerifyResult{}, fmt.Errorf("lock proof: %w", err)
	}
	if proven && lockedPrice != receiptPrice {
		return ffVerifyResult{outcome: ffNoProof}, nil
	}
	if !proven {
		if pre, err := hasPreProofClaim(tx, swapEventID); err != nil {
			return ffVerifyResult{}, fmt.Errorf("lock proof: %w", err)
		} else if !pre {
			return ffVerifyResult{outcome: ffNoProof}, nil
		}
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
		return ffVerifyResult{}, fmt.Errorf("debit deal %d: %w", dealID, err)
	}
	if rows, _ := result.RowsAffected(); rows == 0 {
		if holdLive {
			// Its own hold is still live (A4): never ended. The deferred
			// rollback leaves the rebate and its hold where they were.
			return ffVerifyResult{outcome: ffBudgetRefused}, nil
		}
		return s.endFullyFreeRebate(tx, rebateID, userID, dealID, heldCents)
	}

	verifiedAt := time.Now().UTC().Format("2006-01-02 15:04:05")
	claim, err := tx.Exec(
		`UPDATE swap_rebates SET status = 'verified', amount_cents = ?, verified_amount_cents = ?, verified_at = ?, receipt_image_url = ?,
		        reserved_cents = 0
		 WHERE id = ? AND user_id = ? AND status = 'pending_purchase'`,
		actualRebate, actualRebate, verifiedAt, "", rebateID, userID,
	)
	if err != nil {
		return ffVerifyResult{}, fmt.Errorf("update rebate: %w", err)
	}
	if claimed, err := claim.RowsAffected(); err != nil {
		return ffVerifyResult{}, fmt.Errorf("read rebate update: %w", err)
	} else if claimed != 1 {
		return ffVerifyResult{outcome: ffNotPending}, nil // deferred rollback undoes the debit
	}

	// Brand funds: pay the proven amount from the acceptance's hold and
	// release the rest, in this transaction.
	if out, _, err := ledgerSettle(tx, swapEventID, actualRebate, s.config.BrandFundsRequired); err != nil {
		return ffVerifyResult{}, fmt.Errorf("settle brand hold: %w", err)
	} else if out == ledgerRefused {
		if holdLive {
			return ffVerifyResult{outcome: ffBudgetRefused}, nil
		}
		tx.Rollback()
		return s.endFullyFreeRebateAfterRefusal(rebateID, userID, dealID)
	}

	// Auto-pause the deal once its spent budget leaves no room for one accept.
	if res, err := tx.Exec(autoPauseDealSQL, dealID); err != nil {
		return ffVerifyResult{}, fmt.Errorf("auto-pause deal %d: %w", dealID, err)
	} else if n, _ := res.RowsAffected(); n > 0 {
		log.Printf("[fully_free] deal %d auto-paused: budget left is below one accept", dealID)
	}

	if err := tx.Commit(); err != nil {
		return ffVerifyResult{}, fmt.Errorf("commit: %w", err)
	}
	log.Printf("[fully_free] verified rebate %d for user %s: actual_rebate=%d, platform_fee=%d, total_debit=%d",
		rebateID, userID, actualRebate, platformFeeCents, totalDebit)
	return ffVerifyResult{outcome: ffVerified, amountCents: actualRebate}, nil
}

// endFullyFreeRebate marks a late rebate 'ended' (terminal) inside tx, which
// holds its row lock, and releases the stale hold it still has: the deal's
// counter goes down by exactly that hold, so budget_reserved_cents keeps
// equal to SUM(swap_rebates.reserved_cents). The UPDATE is conditional on
// pending_purchase and on the hold having lapsed, so the row flips once and
// never while its own hold is live.
func (s *Server) endFullyFreeRebate(tx *PGTx, rebateID int, userID string, dealID, heldCents int) (ffVerifyResult, error) {
	res, err := tx.Exec(
		`UPDATE swap_rebates SET status = 'ended', reserved_cents = 0, ended_reason = 'not_paid',
		        reservation_released_at = CASE WHEN reserved_cents > 0 THEN NOW() ELSE reservation_released_at END
		 WHERE id = ? AND user_id = ? AND status = 'pending_purchase'
		   AND (reserved_cents = 0 OR reserved_until IS NULL OR reserved_until <= NOW())`,
		rebateID, userID,
	)
	if err != nil {
		return ffVerifyResult{}, fmt.Errorf("end rebate %d: %w", rebateID, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return ffVerifyResult{}, fmt.Errorf("read end result: %w", err)
	} else if n != 1 {
		return ffVerifyResult{outcome: ffBudgetRefused}, nil
	}
	if heldCents > 0 {
		if _, err := tx.Exec("UPDATE brand_deals SET budget_reserved_cents = budget_reserved_cents - ? WHERE id = ?", heldCents, dealID); err != nil {
			return ffVerifyResult{}, fmt.Errorf("release stale hold on deal %d: %w", dealID, err)
		}
	}
	// The ended rebate's brand hold, if still open, goes back to the brand.
	var ev int
	if tx.QueryRow("SELECT swap_event_id FROM swap_rebates WHERE id = ?", rebateID).Scan(&ev) == nil {
		if _, err := ledgerReleaseHold(tx, ev, false); err != nil {
			return ffVerifyResult{}, fmt.Errorf("release brand hold of rebate %d: %w", rebateID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return ffVerifyResult{}, fmt.Errorf("commit end: %w", err)
	}
	log.Printf("[fully_free] rebate %d ended: deal %d budget exhausted after its hold lapsed (released %d cents)", rebateID, dealID, heldCents)
	return ffVerifyResult{outcome: ffEnded}, nil
}

// endFullyFreeRebateAfterRefusal ends a late rebate whose brand could not pay
// it, in a fresh transaction holding the rebate row (the refused one rolled
// back). A rebate verified or ended meanwhile is left alone.
func (s *Server) endFullyFreeRebateAfterRefusal(rebateID int, userID string, dealID int) (ffVerifyResult, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return ffVerifyResult{}, fmt.Errorf("begin end: %w", err)
	}
	defer tx.Rollback()
	var heldCents int
	err = tx.QueryRow("SELECT reserved_cents FROM swap_rebates WHERE id = ? AND user_id = ? AND status = 'pending_purchase' FOR UPDATE",
		rebateID, userID).Scan(&heldCents)
	if err == sql.ErrNoRows {
		return ffVerifyResult{outcome: ffNotPending}, nil
	}
	if err != nil {
		return ffVerifyResult{}, fmt.Errorf("lock rebate for end: %w", err)
	}
	return s.endFullyFreeRebate(tx, rebateID, userID, dealID, heldCents)
}

// fullyFreeReceiptPrice returns the price of the one receipt line that proves
// userID bought the product for swapEventID: the line on the acceptance's own
// verified claim (provenLineForAcceptance). Each claim has its own
// positive-priced line, so two claims on one receipt can never both be priced
// from the same line (release review item 1). offerBrand and offerProduct are
// rechecked against the line before any money moves. A claim made before
// receipt proof shipped is priced as before (preProofReceiptPrice).
func (s *Server) fullyFreeReceiptPrice(userID string, swapEventID int, offerBrand, offerProduct string) (int, bool, error) {
	p, found, err := provenLineForAcceptance(s.db, swapEventID)
	if err != nil {
		return 0, false, err
	}
	if !found {
		return s.preProofReceiptPrice(userID, swapEventID, offerBrand, offerProduct)
	}
	if p.UserID != userID || !p.stillNames(offerBrand, offerProduct) {
		return 0, false, nil
	}
	return p.PriceCents, true, nil
}

// preProofReceiptPrice prices a claim made before receipt proof shipped as
// it was priced then (owner decision 2026-12-14): the smallest price on a
// line of a receipt userID scanned that holds that verified claim for
// swapEventID, whose server-extracted matched_name contains the offer product
// or brand. Empty needles never match, so a deal with a blank brand cannot
// match any line.
func (s *Server) preProofReceiptPrice(userID string, swapEventID int, offerBrand, offerProduct string) (int, bool, error) {
	rows, err := s.db.Query(
		`SELECT rli.matched_name, rli.price_cents
		 FROM swap_claims sc
		 JOIN receipts r ON r.id = sc.receipt_id AND r.user_id = sc.user_id
		 JOIN receipt_line_items rli ON rli.receipt_id = sc.receipt_id
		 WHERE sc.swap_event_id = ? AND sc.user_id = ? AND sc.status = 'verified' AND sc.line_proof = 0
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

