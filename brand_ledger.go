package main

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"
)

// One ledger for brand money (FIX_LIST row 1, build requirement 2, owner
// decision: $1.50 fee at accept plus the rebate held from the brand's funds).
//
// Every movement of a brand's money is one brand_transactions row:
//
//	deposit       money in (Stripe or the TEST_MODE credit); may name a deal
//	swap_fee      the $1.50 charged when a shopper accepts a swap
//	rebate_hold   the rebate cap held against the acceptance (swap_event_id)
//	rebate_paid   the proven amount paid out of the hold (or, late, from funds)
//	hold_release  closes a hold: what the proof did not use, or all of it on
//	              expiry. One per acceptance (unique index), so proof and
//	              expiry compete for the same open hold and it closes once.
//
// brand_balance.balance_cents is the available figure, moved by a conditional
// UPDATE in the same transaction as each row so it never goes negative. It
// always equals what the rows derive:
//
//	available = deposits - fees - rebates paid - open holds
//	spent     = fees + rebates paid
//
// Lock order: brand_deals (accept, verify) before brand_balance. Deals with no
// brand owner (house deals) move no brand money.
const (
	ledgerDeposit = "deposit"
	ledgerFee     = "swap_fee"
	ledgerHold    = "rebate_hold"
	ledgerRebate  = "rebate_paid"
	ledgerRelease = "hold_release"
)

// swapAcceptFeeCents is the fee a brand pays when a shopper accepts its swap.
const swapAcceptFeeCents = 150

// receiptProofGrace is how long a receipt that is still being read protects
// the holds of the shopper who sent it (release review #4). Processing that
// crashes stops protecting after this.
const receiptProofGrace = time.Hour

var errLedgerNoFunds = errors.New("brand funds cannot cover the fee and rebate")

// dealFundedSQL is true for a brand_deals row (unaliased) whose owner's
// available funds cover the fee plus one rebate cap, or that has no owner.
// Offers use it, so new swaps pause while funds are short and resume on
// deposit without touching the deal's status.
var dealFundedSQL = `(brand_deals.brand_user_id IS NULL OR EXISTS (SELECT 1 FROM brand_balance bb
	WHERE bb.brand_user_id = brand_deals.brand_user_id
	  AND bb.balance_cents >= ` + strconv.Itoa(swapAcceptFeeCents) + ` + CASE WHEN brand_deals.deal_type = 'fully_free' THEN brand_deals.max_rebate_cents ELSE brand_deals.discount_cents END))`

// openHoldSQL is true for a rebate_hold row aliased h with no release yet.
const openHoldSQL = `h.type = 'rebate_hold' AND NOT EXISTS (SELECT 1 FROM brand_transactions r
	WHERE r.swap_event_id = h.swap_event_id AND r.type = 'hold_release')`

// dealHoldsMoneySQL is true for a brand_deals row (unaliased) that holds
// budget or brand funds for swaps still waiting for a receipt.
const dealHoldsMoneySQL = `(brand_deals.budget_reserved_cents > 0 OR EXISTS (SELECT 1 FROM brand_transactions h
	WHERE h.deal_id = brand_deals.id AND ` + openHoldSQL + `))`

// receiptProtectsSQL is true when the shopper who owns the acceptance (swap
// event id in the first placeholder) sent a receipt before deadline (second
// placeholder, a timestamp expression) that is still being read.
const receiptProtectsSQL = `EXISTS (SELECT 1 FROM swap_events pe JOIN receipts pr ON pr.user_id = pe.user_id
	WHERE pe.id = %s AND pr.proof_pending_until > NOW() AND pr.created_at < %s)`

func initBrandLedgerSchema(db dbExecer) {
	addColumnIfNotExists(db, "brand_transactions", "deal_id", "INTEGER DEFAULT NULL")
	addColumnIfNotExists(db, "brand_transactions", "swap_event_id", "INTEGER DEFAULT NULL")
	addColumnIfNotExists(db, "brand_transactions", "hold_expires_at", "TIMESTAMPTZ DEFAULT NULL")
	createIndexIfNotExists(db, `CREATE UNIQUE INDEX IF NOT EXISTS idx_brand_transactions_event_type
		ON brand_transactions(swap_event_id, type) WHERE swap_event_id IS NOT NULL`)
	createIndexIfNotExists(db, `CREATE INDEX IF NOT EXISTS idx_brand_transactions_deal
		ON brand_transactions(deal_id) WHERE deal_id IS NOT NULL`)
	createIndexIfNotExists(db, `CREATE INDEX IF NOT EXISTS idx_brand_transactions_hold_expiry
		ON brand_transactions(hold_expires_at) WHERE type = 'rebate_hold'`)
	addColumnIfNotExists(db, "receipts", "proof_pending_until", "TIMESTAMPTZ DEFAULT NULL")
}

// ledgerHoldAtAccept charges the fee and holds capCents for one acceptance,
// inside the accept transaction. errLedgerNoFunds means the brand's funds
// cannot cover both; nothing was written.
func ledgerHoldAtAccept(tx *PGTx, brandUserID, dealID, swapEventID, capCents int, window time.Duration) error {
	need := swapAcceptFeeCents + capCents
	res, err := tx.Exec("UPDATE brand_balance SET balance_cents = balance_cents - ? WHERE brand_user_id = ? AND balance_cents >= ?",
		need, brandUserID, need)
	if err != nil {
		return fmt.Errorf("debit brand %d: %w", brandUserID, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return errLedgerNoFunds
	}
	if _, err := tx.Exec(`INSERT INTO brand_transactions (brand_user_id, type, amount_cents, description, deal_id, swap_event_id)
		VALUES (?, 'swap_fee', ?, 'Swap fee', ?, ?)`, brandUserID, swapAcceptFeeCents, dealID, swapEventID); err != nil {
		return fmt.Errorf("record fee: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO brand_transactions (brand_user_id, type, amount_cents, description, deal_id, swap_event_id, hold_expires_at)
		VALUES (?, 'rebate_hold', ?, 'Rebate held', ?, ?, NOW() + make_interval(secs => ?))`,
		brandUserID, capCents, dealID, swapEventID, window.Seconds()); err != nil {
		return fmt.Errorf("record hold: %w", err)
	}
	return nil
}

type ledgerOutcome int

const (
	ledgerNoHold  ledgerOutcome = iota // the acceptance holds no brand money (house deal, or accepted before the ledger)
	ledgerPaid                         // the proven amount was paid now
	ledgerAlready                      // already paid earlier: nothing to do
	ledgerRefused                      // the hold was released and the funds cannot pay it now
)

// ledgerSettle pays provenCents, capped at the hold, for swapEventID inside tx
// and releases the rest of the hold, once. If expiry already released the hold,
// the payment comes from available funds when they cover it (ledgerRefused
// otherwise; the caller rolls back).
func ledgerSettle(tx *PGTx, swapEventID, provenCents int) (ledgerOutcome, int, error) {
	var brandUserID, dealID, capCents int
	err := tx.QueryRow("SELECT brand_user_id, COALESCE(deal_id, 0), amount_cents FROM brand_transactions WHERE swap_event_id = ? AND type = 'rebate_hold'",
		swapEventID).Scan(&brandUserID, &dealID, &capCents)
	if err == sql.ErrNoRows {
		return ledgerNoHold, 0, nil
	}
	if err != nil {
		return 0, 0, fmt.Errorf("load hold: %w", err)
	}
	paid := provenCents
	if paid > capCents {
		paid = capCents
	}
	if paid < 0 {
		paid = 0
	}
	// The payment row is the idempotency token: one per acceptance.
	res, err := tx.Exec(`INSERT INTO brand_transactions (brand_user_id, type, amount_cents, description, deal_id, swap_event_id)
		VALUES (?, 'rebate_paid', ?, 'Rebate paid', ?, ?) ON CONFLICT DO NOTHING`, brandUserID, paid, dealID, swapEventID)
	if err != nil {
		return 0, 0, fmt.Errorf("record rebate: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ledgerAlready, 0, nil
	}
	// Close the hold. Winning the release means the hold was open: the cap
	// already left available funds, so only the unused part comes back.
	res, err = tx.Exec(`INSERT INTO brand_transactions (brand_user_id, type, amount_cents, description, deal_id, swap_event_id)
		VALUES (?, 'hold_release', ?, 'Unused hold released', ?, ?) ON CONFLICT DO NOTHING`, brandUserID, capCents-paid, dealID, swapEventID)
	if err != nil {
		return 0, 0, fmt.Errorf("record release: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 1 {
		if _, err := tx.Exec("UPDATE brand_balance SET balance_cents = balance_cents + ? WHERE brand_user_id = ?", capCents-paid, brandUserID); err != nil {
			return 0, 0, fmt.Errorf("return unused hold: %w", err)
		}
		return ledgerPaid, paid, nil
	}
	// Expiry closed the hold first: pay late from available funds, or not at all.
	res, err = tx.Exec("UPDATE brand_balance SET balance_cents = balance_cents - ? WHERE brand_user_id = ? AND balance_cents >= ?", paid, brandUserID, paid)
	if err != nil {
		return 0, 0, fmt.Errorf("late debit: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ledgerRefused, 0, nil
	}
	return ledgerPaid, paid, nil
}

// ledgerReleaseHold closes swapEventID's hold in full inside tx, if it is
// still open. Returns whether it released.
func ledgerReleaseHold(tx *PGTx, swapEventID int, onlyUnprotected bool) (bool, error) {
	cond := ""
	if onlyUnprotected {
		cond = " AND h.hold_expires_at <= NOW() AND NOT " + fmt.Sprintf(receiptProtectsSQL, "h.swap_event_id", "h.hold_expires_at")
	}
	var brandUserID, capCents int
	err := tx.QueryRow(`INSERT INTO brand_transactions (brand_user_id, type, amount_cents, description, deal_id, swap_event_id)
		SELECT h.brand_user_id, 'hold_release', h.amount_cents, 'Hold released', h.deal_id, h.swap_event_id
		FROM brand_transactions h WHERE h.swap_event_id = ? AND h.type = 'rebate_hold'`+cond+`
		ON CONFLICT DO NOTHING RETURNING brand_user_id, amount_cents`, swapEventID).Scan(&brandUserID, &capCents)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec("UPDATE brand_balance SET balance_cents = balance_cents + ? WHERE brand_user_id = ?", capCents, brandUserID); err != nil {
		return false, err
	}
	return true, nil
}

// releaseExpiredLedgerHolds releases every open hold past its expiry, for one
// brand or all brands (0), except holds an on-time receipt is still proving.
// Each release is its own transaction and closes the hold once. Returns how
// many it released.
func (s *Server) releaseExpiredLedgerHolds(brandUserID int) int {
	q := `SELECT h.swap_event_id FROM brand_transactions h WHERE ` + openHoldSQL + ` AND h.hold_expires_at <= NOW()`
	args := []interface{}{}
	if brandUserID > 0 {
		q += " AND h.brand_user_id = ?"
		args = append(args, brandUserID)
	}
	rows, err := s.db.Query(q+" ORDER BY h.id LIMIT 500", args...)
	if err != nil {
		log.Printf("[ledger] hold sweep query failed: %v", err)
		return 0
	}
	var events []int
	for rows.Next() {
		var id int
		if rows.Scan(&id) == nil {
			events = append(events, id)
		}
	}
	rows.Close()
	released := 0
	for _, ev := range events {
		tx, err := s.db.Begin()
		if err != nil {
			continue
		}
		ok, err := ledgerReleaseHold(tx, ev, true)
		if err == nil && ok {
			err = tx.Commit()
			if err == nil {
				released++
			}
		}
		if err != nil {
			log.Printf("[ledger] release of hold for swap event %d failed: %v", ev, err)
		}
		tx.Rollback()
	}
	return released
}

// reconcileExpiredHolds releases a deal's lapsed budget reservations and its
// brand's lapsed holds, so a decision about the deal never counts money that
// is only waiting for the sweep (release review #5).
func (s *Server) reconcileExpiredHolds(dealID int) {
	if dealID <= 0 {
		return
	}
	s.releaseExpiredFullyFreeReservations(dealID)
	var brandUserID int
	if s.db.QueryRow("SELECT COALESCE(brand_user_id, 0) FROM brand_deals WHERE id = ?", dealID).Scan(&brandUserID) == nil && brandUserID > 0 {
		s.releaseExpiredLedgerHolds(brandUserID)
	}
}

// onSwapPurchaseProven is what the receipt pipeline calls once a verified
// claim exists for userID's acceptance swapEventID. A fully_free rebate is
// verified (which settles its hold); any other swap pays its rebate cap from
// the hold. Safe to call any number of times.
func (s *Server) onSwapPurchaseProven(userID string, swapEventID int) {
	var dealType string
	var discountCents int
	if err := s.db.QueryRow(`SELECT bd.deal_type, bd.discount_cents FROM swap_events se JOIN brand_deals bd ON bd.id = se.deal_id
		WHERE se.id = ? AND se.user_id = ? AND se.action = 'accepted'`, swapEventID, userID).Scan(&dealType, &discountCents); err != nil {
		return
	}
	if dealType == "fully_free" {
		s.verifyFullyFreeRebatesForEvent(userID, swapEventID)
		return
	}
	var proven int
	if s.db.QueryRow("SELECT 1 FROM swap_claims WHERE swap_event_id = ? AND user_id = ? AND status = 'verified' LIMIT 1",
		swapEventID, userID).Scan(&proven) != nil {
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback()
	out, paid, err := ledgerSettle(tx, swapEventID, discountCents)
	if err != nil {
		log.Printf("[ledger] settle swap event %d failed: %v", swapEventID, err)
		return
	}
	if out != ledgerPaid {
		if out == ledgerRefused {
			log.Printf("[ledger] swap event %d proven after its hold was released; brand funds cannot pay it", swapEventID)
		}
		return
	}
	if err := tx.Commit(); err != nil {
		log.Printf("[ledger] commit settle of swap event %d failed: %v", swapEventID, err)
		return
	}
	log.Printf("[ledger] swap event %d settled: paid %d cents", swapEventID, paid)
}

// markReceiptProofPending protects the sender's holds while the receipt is
// read; resolveReceiptProof ends that protection.
func (s *Server) markReceiptProofPending(receiptID int) {
	s.db.Exec("UPDATE receipts SET proof_pending_until = NOW() + make_interval(secs => ?) WHERE id = ?", receiptProofGrace.Seconds(), receiptID)
}

func (s *Server) resolveReceiptProof(receiptID int) {
	s.db.Exec("UPDATE receipts SET proof_pending_until = NULL WHERE id = ?", receiptID)
}

// brandFunding is what a brand's (or one deal's) entries add up to.
type brandFunding struct {
	DepositedCents   int `json:"deposited_cents"`
	SpentCents       int `json:"spent_cents"`
	HeldCents        int `json:"held_cents"`
	AvailableCents   int `json:"available_cents"`
	FeesCents        int `json:"fees_cents"`
	RebatesPaidCents int `json:"rebates_paid_cents"`
	ReleasedCents    int `json:"released_cents"`
}

// brandFundingTotals derives the totals from brand_transactions, for the whole
// brand (dealID 0) or for one deal's entries.
func (s *Server) brandFundingTotals(brandUserID, dealID int) (brandFunding, error) {
	where := "h.brand_user_id = ?"
	args := []interface{}{brandUserID}
	if dealID > 0 {
		where += " AND h.deal_id = ?"
		args = append(args, dealID)
	}
	var f brandFunding
	err := s.db.QueryRow(`SELECT
		COALESCE(SUM(CASE WHEN h.type = 'deposit' THEN h.amount_cents END), 0),
		COALESCE(SUM(CASE WHEN h.type = 'swap_fee' THEN h.amount_cents END), 0),
		COALESCE(SUM(CASE WHEN h.type = 'rebate_paid' THEN h.amount_cents END), 0),
		COALESCE(SUM(CASE WHEN h.type = 'hold_release' THEN h.amount_cents END), 0),
		COALESCE(SUM(CASE WHEN `+openHoldSQL+` THEN h.amount_cents END), 0)
		FROM brand_transactions h WHERE `+where, args...).
		Scan(&f.DepositedCents, &f.FeesCents, &f.RebatesPaidCents, &f.ReleasedCents, &f.HeldCents)
	if err != nil {
		return f, err
	}
	f.SpentCents = f.FeesCents + f.RebatesPaidCents
	f.AvailableCents = f.DepositedCents - f.SpentCents - f.HeldCents
	return f, nil
}

// handleBrandFunding is GET /brand/funding: the brand's four funding numbers
// (deposited, spent, held, available) and their breakdown.
func (s *Server) handleBrandFunding(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	bs, ok := s.requireBrandSession(w, r)
	if !ok {
		return
	}
	id, _ := strconv.Atoi(bs.BrandUserID)
	f, err := s.brandFundingTotals(id, 0)
	if err != nil {
		dbError(w, err, "Failed to load funding")
		return
	}
	writeJSON(w, http.StatusOK, f)
}

// handleBrandStatement is GET /brand/statement?deal_id=N: one deal's ledger
// entries and the totals they add up to. Another brand's deal is not found.
func (s *Server) handleBrandStatement(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	bs, ok := s.requireBrandSession(w, r)
	if !ok {
		return
	}
	brandID, _ := strconv.Atoi(bs.BrandUserID)
	dealID, err := strconv.Atoi(r.URL.Query().Get("deal_id"))
	if err != nil || dealID <= 0 {
		writeBadRequest(w, "deal_id is required")
		return
	}
	var funded bool
	if err := s.db.QueryRow("SELECT "+dealFundedSQL+" FROM brand_deals WHERE id = ? AND brand_user_id = ?", dealID, brandID).Scan(&funded); err != nil {
		writeNotFound(w, "Deal not found")
		return
	}
	f, err := s.brandFundingTotals(brandID, dealID)
	if err != nil {
		dbError(w, err, "Failed to load statement")
		return
	}
	rows, err := s.db.Query(`SELECT id, type, amount_cents, description, COALESCE(swap_event_id, 0),
		COALESCE(hold_expires_at::text, ''), created_at::text
		FROM brand_transactions WHERE brand_user_id = ? AND deal_id = ? ORDER BY id DESC LIMIT 500`, brandID, dealID)
	if err != nil {
		dbError(w, err, "Failed to load statement")
		return
	}
	defer rows.Close()
	type entry struct {
		ID            int    `json:"id"`
		Type          string `json:"type"`
		AmountCents   int    `json:"amount_cents"`
		Description   string `json:"description"`
		AcceptanceID  int    `json:"acceptance_id,omitempty"`
		HoldExpiresAt string `json:"hold_expires_at,omitempty"`
		CreatedAt     string `json:"created_at"`
	}
	entries := []entry{}
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.ID, &e.Type, &e.AmountCents, &e.Description, &e.AcceptanceID, &e.HoldExpiresAt, &e.CreatedAt); err != nil {
			dbError(w, err, "Failed to load statement")
			return
		}
		entries = append(entries, e)
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"deal_id":            dealID,
		"deposited_cents":    f.DepositedCents,
		"spent_cents":        f.SpentCents,
		"held_cents":         f.HeldCents,
		"fees_cents":         f.FeesCents,
		"rebates_paid_cents": f.RebatesPaidCents,
		"released_cents":     f.ReleasedCents,
		"funded":             funded, // false: new swaps are paused until a deposit covers fee + rebate
		"entries":            entries,
	})
}

// startLedgerHoldSweep releases lapsed holds at boot and on the same cadence
// as the fully_free reservation sweep.
func (s *Server) startLedgerHoldSweep() {
	sweep := func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[ledger] hold sweep panicked: %v", r)
			}
		}()
		s.releaseExpiredLedgerHolds(0)
	}
	go func() {
		sweep()
		ticker := time.NewTicker(fullyFreeReservationSweepEvery)
		defer ticker.Stop()
		for range ticker.C {
			sweep()
		}
	}()
}
