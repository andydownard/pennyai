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
// brand_balance.balance_cents is the brand's available money, moved in the
// same transaction as each row. It equals what the rows derive:
//
//	available = deposits - fees - rebates paid - open holds
//	spent     = fees + rebates paid
//
// Funds are one pool per brand; each deal's total_budget_cents caps what that
// deal may spend (fee + hold at accept). With BRAND_FUNDS_REQUIRED=1 a debit
// the balance cannot cover is refused and unfunded deals are not offered.
// Without it (the rollout default) every debit is written and the balance may
// go negative: that is money the brand owes.
//
// A shopper is never paid a rebate the brand did not pay: a rebate whose
// acceptance has a hold is payable only once a rebate_paid row exists
// (payableRebateSQL).
//
// Lock order: brand_deals (accept, verify) before brand_balance. Deals with no
// brand owner (house deals) move no brand money.

// swapAcceptFeeCents is the fee a brand pays when a shopper accepts its swap
// (owner decision: $1.50 on every deal type).
const swapAcceptFeeCents = 150

// receiptProofGrace is how long a receipt that is still being read protects
// the holds of the shopper who sent it (release review #4). Processing that
// crashes stops protecting after this.
const receiptProofGrace = time.Hour

var errLedgerNoFunds = errors.New("brand funds cannot cover the fee and rebate")

// dealFundedSQL is true for a brand_deals row (unaliased) whose owner's
// available funds cover the fee plus one rebate cap (the same amount the
// accept debits), or that has no owner.
var dealFundedSQL = dealFundedSQLFor("brand_deals")

// dealFundedSQLFor is dealFundedSQL for a brand_deals row aliased a.
func dealFundedSQLFor(a string) string {
	return `(` + a + `.brand_user_id IS NULL OR EXISTS (SELECT 1 FROM brand_balance bb
	WHERE bb.brand_user_id = ` + a + `.brand_user_id
	  AND bb.balance_cents >= ` + strconv.Itoa(swapAcceptFeeCents) + ` + ` + dealHoldCapSQL(a) + `))`
}

// dealHoldCapSQL is the rebate cap one acceptance of the deal aliased a holds
// now, as the accept charges it: a fully_free deal's max rebate, any other
// deal's discount.
func dealHoldCapSQL(a string) string {
	return `(CASE WHEN ` + a + `.deal_type = 'fully_free' THEN ` + a + `.max_rebate_cents ELSE ` + a + `.discount_cents END)`
}

// dealAcceptCostSQL is what one accept takes from the deal's budget (a is the
// brand_deals alias): a fully_free fee plus its max rebate; a brand-owned
// swap's fee plus its discount; a house swap's discount.
func dealAcceptCostSQL(a string) string {
	fee := strconv.Itoa(swapAcceptFeeCents)
	return `(CASE WHEN ` + a + `.deal_type = 'fully_free' THEN ` + a + `.max_rebate_cents + ` + fee +
		` WHEN ` + a + `.brand_user_id IS NOT NULL THEN ` + a + `.discount_cents + ` + fee +
		` ELSE ` + a + `.discount_cents END)`
}

// dealHasRoomSQL is true when the deal's budget (unlimited at 0) has room for
// one full accept, so a shopper is never offered a swap whose tap would only
// meet "Deal budget exhausted".
func dealHasRoomSQL(a string) string {
	return `(` + a + `.total_budget_cents = 0 OR ` + a + `.total_budget_cents - ` + a + `.budget_spent_cents - ` + a +
		`.budget_reserved_cents >= ` + dealAcceptCostSQL(a) + `)`
}

// autoPauseDealSQL pauses an active deal (one placeholder: its id) whose
// spent budget leaves less than one full accept. Reserved money is not
// counted as gone: an expired reservation gives it back.
var autoPauseDealSQL = `UPDATE brand_deals SET status = 'paused'
	WHERE id = ? AND status = 'active' AND total_budget_cents > 0
	  AND total_budget_cents - budget_spent_cents < ` + dealAcceptCostSQL("brand_deals")

// dealOfferableSQL is the money side of offering a deal: room in its budget
// and, with BRAND_FUNDS_REQUIRED, brand funds for one accept.
func (s *Server) dealOfferableSQL(a string) string {
	q := dealHasRoomSQL(a)
	if s.config.BrandFundsRequired {
		q += " AND " + dealFundedSQLFor(a)
	}
	return q
}

// openHoldSQL is true for a rebate_hold row aliased h with no release yet.
const openHoldSQL = `h.type = 'rebate_hold' AND NOT EXISTS (SELECT 1 FROM brand_transactions r
	WHERE r.swap_event_id = h.swap_event_id AND r.type = 'hold_release')`

// dealHoldsMoneySQL is true for a brand_deals row (unaliased) that holds
// budget or brand funds for swaps still waiting for a receipt.
const dealHoldsMoneySQL = `(brand_deals.budget_reserved_cents > 0 OR EXISTS (SELECT 1 FROM brand_transactions h
	WHERE h.deal_id = brand_deals.id AND ` + openHoldSQL + `))`

// holdProtectedSQL is true when the acceptance (swap event id expression ev)
// has a receipt that arrived before deadline (a timestamp expression) and
// either is still being read, already proved the purchase with a verified
// claim (release review #4), or has a line waiting for the shopper's OK.
// Expiry never takes such a hold: the proof does.
func holdProtectedSQL(ev, deadline string) string {
	// The upload or receipt may be a housemate's when the acceptance is on
	// their shared trip (receipt_trips.go).
	return fmt.Sprintf(`(EXISTS (SELECT 1 FROM swap_events pe JOIN receipt_uploads pu ON `+uploadCoversAcceptanceSQL("pu", "pe")+`
		WHERE pe.id = %[1]s AND pu.pending_until > NOW() AND pu.arrived_at < %[2]s)
	OR EXISTS (SELECT 1 FROM swap_claims pc JOIN receipts pcr ON pcr.id = pc.receipt_id AND `+claimReceiptSQL("pc", "pcr")+`
		WHERE pc.swap_event_id = %[1]s AND pc.status = 'verified' AND `+receiptArrivalSQL("pcr")+` < %[2]s)
	OR `+reviewLineProtectsSQL("%[1]s", "%[2]s")+`)`, ev, deadline)
}

// receiptArrivalSQL is when the receipts row aliased r arrived: the upload's
// arrival, recorded before parsing, or the row's creation for older rows.
func receiptArrivalSQL(r string) string {
	return "COALESCE(" + r + ".arrived_at, " + r + ".created_at)"
}

// moneyIndexes are the unique indexes that make money moves happen once.
var moneyIndexes = []string{
	"idx_swap_events_one_accept",
	"idx_brand_transactions_stripe_id",
	"idx_brand_transactions_event_type",
	"idx_swap_claims_one_verified",
	"idx_swap_claims_one_per_line",
	"idx_swap_rebates_one_per_event",
	"idx_receipts_user_hash_uniq",
}

// missingMoneyIndexes returns the money-critical unique indexes that do not
// exist as valid indexes (or all of them when the check itself fails).
func missingMoneyIndexes(db *PGDB) []string {
	var missing []string
	for _, name := range moneyIndexes {
		var ok bool
		err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_class c JOIN pg_index i ON i.indexrelid = c.oid
			WHERE c.relname = ? AND i.indisunique AND i.indisvalid)`, name).Scan(&ok)
		if err != nil || !ok {
			missing = append(missing, name)
		}
	}
	return missing
}

// moneyGuardsOK reports whether money may move; when not, it answers 503.
func (s *Server) moneyGuardsOK(w http.ResponseWriter) bool {
	if len(s.moneyIndexesMissing) == 0 {
		return true
	}
	if w != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Payments are paused. Try again later."})
	}
	return false
}

// beginReceiptUpload records a receipt's arrival before it is parsed; until
// endReceiptUpload (or receiptProofGrace), it protects the sender's holds
// that had not lapsed when it arrived. Returns 0 if it could not record.
func (s *Server) beginReceiptUpload(userID string) int {
	var id int
	if err := s.db.QueryRow(`INSERT INTO receipt_uploads (user_id, arrived_at, pending_until)
		VALUES (?, NOW(), NOW() + make_interval(secs => ?)) RETURNING id`, userID, receiptProofGrace.Seconds()).Scan(&id); err != nil {
		log.Printf("[ledger] could not record receipt arrival for %s: %v", userID, err)
		return 0
	}
	return id
}

func (s *Server) endReceiptUpload(uploadID int) {
	if uploadID > 0 {
		s.db.Exec("DELETE FROM receipt_uploads WHERE id = ?", uploadID)
	}
}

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
	addColumnIfNotExists(db, "receipts", "arrived_at", "TIMESTAMPTZ DEFAULT NULL")
	db.Exec(`CREATE TABLE IF NOT EXISTS receipt_uploads (
		id            SERIAL PRIMARY KEY,
		user_id       TEXT NOT NULL,
		arrived_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		pending_until TIMESTAMPTZ NOT NULL
	)`)
	createIndexIfNotExists(db, "CREATE INDEX IF NOT EXISTS idx_receipt_uploads_user ON receipt_uploads(user_id)")
	addColumnIfNotExists(db, "swap_rebates", "ended_reason", "TEXT NOT NULL DEFAULT ''")
	// Accepted terms on the rebate: the fee charged at accept (-1: accepted
	// before this, use the deal's stored fee) and whether the deal budget
	// already spent it at accept (fully_free reserves only the rebate then).
	addColumnIfNotExists(db, "swap_rebates", "accept_fee_cents", "INTEGER NOT NULL DEFAULT -1")
	addColumnIfNotExists(db, "swap_rebates", "fee_booked", "INTEGER NOT NULL DEFAULT 0")
	// A rebate_paid row is funded once the brand's collected deposits cover
	// every fee and every earlier rebate (fees are collected first). Only a
	// funded payment makes the shopper's rebate payable: Groflo never fronts
	// brand money.
	addColumnIfNotExists(db, "brand_transactions", "funded_at", "TIMESTAMPTZ DEFAULT NULL")
	// One deposit attempt per brand and idempotency key.
	db.Exec(`CREATE TABLE IF NOT EXISTS brand_deposit_requests (
		brand_user_id INTEGER NOT NULL,
		idem_key      TEXT NOT NULL,
		amount_cents  INTEGER NOT NULL,
		checkout_url  TEXT NOT NULL DEFAULT '',
		created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		PRIMARY KEY (brand_user_id, idem_key)
	)`)
	// The deal an attempt is for (a replay must name the same one) and when
	// Stripe's payment for it was credited (GET /brand/deposit-status).
	addColumnIfNotExists(db, "brand_deposit_requests", "deal_id", "INTEGER NOT NULL DEFAULT 0")
	addColumnIfNotExists(db, "brand_deposit_requests", "credited_at", "TIMESTAMPTZ DEFAULT NULL")
}

// brandLedgerLockClass namespaces the per-brand ledger advisory lock.
const brandLedgerLockClass = 7301

// lockBrandLedger serialises one brand's ledger writes for the rest of tx.
// Every path that adds a fee, rebate payment or deposit row takes it before
// it inserts, so markFundedRebates always sees every earlier row committed
// (review: two concurrent settlements could each fund against the same
// deposit). Taken before any brand_balance row lock in the same tx.
func lockBrandLedger(q dbExecer, brandUserID int) error {
	if _, err := q.Exec("SELECT pg_advisory_xact_lock(?, ?)", brandLedgerLockClass, brandUserID); err != nil {
		return fmt.Errorf("lock brand %d ledger: %w", brandUserID, err)
	}
	return nil
}

// ledgerDebit takes cents from the brand's balance in tx. With enforce, a
// balance that cannot cover it refuses (false); without, the balance may go
// negative (owed).
func ledgerDebit(tx *PGTx, brandUserID, cents int, enforce bool) (bool, error) {
	if !enforce {
		_, err := tx.Exec(`INSERT INTO brand_balance (brand_user_id, balance_cents) VALUES (?, ?)
			ON CONFLICT (brand_user_id) DO UPDATE SET balance_cents = brand_balance.balance_cents - ?`,
			brandUserID, -cents, cents)
		return err == nil, err
	}
	res, err := tx.Exec("UPDATE brand_balance SET balance_cents = balance_cents - ? WHERE brand_user_id = ? AND balance_cents >= ?",
		cents, brandUserID, cents)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// ledgerHoldAtAccept charges the fee and holds capCents for one acceptance,
// inside the accept transaction. errLedgerNoFunds (only with enforce) means
// the brand's funds cannot cover both; nothing was written.
func ledgerHoldAtAccept(tx *PGTx, brandUserID, dealID, swapEventID, capCents int, window time.Duration, enforce bool) error {
	if capCents < 0 {
		return fmt.Errorf("negative rebate cap %d", capCents)
	}
	if err := lockBrandLedger(tx, brandUserID); err != nil {
		return err
	}
	ok, err := ledgerDebit(tx, brandUserID, swapAcceptFeeCents+capCents, enforce)
	if err != nil {
		return fmt.Errorf("debit brand %d: %w", brandUserID, err)
	}
	if !ok {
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
	ledgerRefused                      // the hold was released and the funds cannot pay it now; nothing written
)

// ledgerSettle pays provenCents, capped at the hold, for swapEventID inside tx
// and releases the rest of the hold, once. If expiry already released the
// hold, the payment comes from the balance (refused, with enforce, when the
// balance cannot cover it).
func ledgerSettle(tx *PGTx, swapEventID, provenCents int, enforce bool) (ledgerOutcome, int, error) {
	var brandUserID, dealID, capCents int
	err := tx.QueryRow("SELECT brand_user_id, COALESCE(deal_id, 0), amount_cents FROM brand_transactions WHERE swap_event_id = ? AND type = 'rebate_hold'",
		swapEventID).Scan(&brandUserID, &dealID, &capCents)
	if err == sql.ErrNoRows {
		return ledgerNoHold, 0, nil
	}
	if err != nil {
		return 0, 0, fmt.Errorf("load hold: %w", err)
	}
	// Lock order as at accept: the deal row, then the brand's ledger lock,
	// then its balance (a released amount returns to the deal's budget).
	if dealID > 0 {
		if _, err := tx.Exec("SELECT 1 FROM brand_deals WHERE id = ? FOR UPDATE", dealID); err != nil {
			return 0, 0, fmt.Errorf("lock deal %d: %w", dealID, err)
		}
	}
	if err := lockBrandLedger(tx, brandUserID); err != nil {
		return 0, 0, err
	}
	// The hold carries the terms accepted; a negative proof means "all of it".
	paid := provenCents
	if paid < 0 || paid > capCents {
		paid = capCents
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
	// already left the balance, so only the unused part comes back.
	res, err = tx.Exec(`INSERT INTO brand_transactions (brand_user_id, type, amount_cents, description, deal_id, swap_event_id)
		VALUES (?, 'hold_release', ?, 'Unused hold released', ?, ?) ON CONFLICT DO NOTHING`, brandUserID, capCents-paid, dealID, swapEventID)
	if err != nil {
		return 0, 0, fmt.Errorf("record release: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 1 {
		if err := moveSwapBudget(tx, swapEventID, dealID, -(capCents - paid)); err != nil {
			return 0, 0, err
		}
		if _, err := tx.Exec("UPDATE brand_balance SET balance_cents = balance_cents + ? WHERE brand_user_id = ?", capCents-paid, brandUserID); err != nil {
			return 0, 0, fmt.Errorf("return unused hold: %w", err)
		}
		if err := markFundedRebates(tx, brandUserID); err != nil {
			return 0, 0, err
		}
		return ledgerPaid, paid, nil
	}
	// Expiry closed the hold first: pay late from the balance, or not at all.
	ok, err := ledgerDebit(tx, brandUserID, paid, enforce)
	if err != nil {
		return 0, 0, fmt.Errorf("late debit: %w", err)
	}
	if !ok {
		// Take back this transaction's payment row so the caller may commit
		// other writes (the rebate's end) without it.
		if _, err := tx.Exec("DELETE FROM brand_transactions WHERE swap_event_id = ? AND type = 'rebate_paid'", swapEventID); err != nil {
			return 0, 0, fmt.Errorf("undo rebate row: %w", err)
		}
		return ledgerRefused, 0, nil
	}
	// Expiry gave the hold back to the deal's budget; the late payment takes
	// what it paid again, and the deal pauses if that leaves no room for one
	// more swap (the deal row is locked above).
	if err := moveSwapBudget(tx, swapEventID, dealID, paid); err != nil {
		return 0, 0, err
	}
	if dealID > 0 {
		if _, err := tx.Exec(autoPauseDealSQL, dealID); err != nil {
			return 0, 0, fmt.Errorf("auto-pause deal %d: %w", dealID, err)
		}
	}
	if err := markFundedRebates(tx, brandUserID); err != nil {
		return 0, 0, err
	}
	return ledgerPaid, paid, nil
}

// markFundedRebates marks, inside q's transaction, every unfunded rebate_paid
// row of the brand that its collected deposits now cover: deposits must cover
// all fees first, then rebates in the order they were paid. Run after every
// rebate payment and every deposit, so a rebate becomes payable as soon as
// the brand's money for it has arrived.
func markFundedRebates(q dbExecer, brandUserID int) error {
	_, err := q.Exec(`UPDATE brand_transactions p SET funded_at = NOW()
		WHERE p.brand_user_id = ? AND p.type = 'rebate_paid' AND p.funded_at IS NULL
		  AND (SELECT COALESCE(SUM(d.amount_cents), 0) FROM brand_transactions d WHERE d.brand_user_id = p.brand_user_id AND d.type = 'deposit')
		   >= (SELECT COALESCE(SUM(f.amount_cents), 0) FROM brand_transactions f WHERE f.brand_user_id = p.brand_user_id AND f.type = 'swap_fee')
		    + (SELECT COALESCE(SUM(e.amount_cents), 0) FROM brand_transactions e WHERE e.brand_user_id = p.brand_user_id AND e.type = 'rebate_paid'
		         AND (e.id <= p.id OR e.funded_at IS NOT NULL))`,
		brandUserID)
	if err != nil {
		return fmt.Errorf("mark funded rebates: %w", err)
	}
	return nil
}

// moveSwapBudget changes what a swap acceptance spent from its deal's budget
// by delta: a released rebate amount gives it back (negative), a proof paid
// after expiry takes it again (positive). A swap accept spent fee + rebate
// from the budget; the fee stays spent. A fully_free acceptance is skipped:
// its budget holds the rebate as a reservation (reserved_until set), which
// its own release returns. Runs before the brand_balance update, keeping the
// deal-then-balance lock order.
func moveSwapBudget(tx *PGTx, swapEventID, dealID, delta int) error {
	if delta == 0 || dealID <= 0 {
		return nil
	}
	if _, err := tx.Exec(`UPDATE brand_deals SET budget_spent_cents = GREATEST(budget_spent_cents + ?, 0)
		WHERE id = ? AND EXISTS (SELECT 1 FROM swap_rebates sr WHERE sr.swap_event_id = ? AND sr.reserved_until IS NULL)`,
		delta, dealID, swapEventID); err != nil {
		return fmt.Errorf("move deal budget: %w", err)
	}
	return nil
}

// ledgerReleaseHold closes swapEventID's hold in full inside tx, if it is
// still open (and, with onlyExpired, past its expiry and not protected by an
// on-time receipt). Returns whether it released.
func ledgerReleaseHold(tx *PGTx, swapEventID int, onlyExpired bool) (bool, error) {
	cond := ""
	if onlyExpired {
		cond = " AND h.hold_expires_at <= NOW() AND NOT " + holdProtectedSQL("h.swap_event_id", "h.hold_expires_at")
	}
	var brandUserID, dealID, capCents int
	err := tx.QueryRow(`INSERT INTO brand_transactions (brand_user_id, type, amount_cents, description, deal_id, swap_event_id)
		SELECT h.brand_user_id, 'hold_release', h.amount_cents, 'Hold released', h.deal_id, h.swap_event_id
		FROM brand_transactions h WHERE h.swap_event_id = ? AND h.type = 'rebate_hold'`+cond+`
		ON CONFLICT DO NOTHING RETURNING brand_user_id, COALESCE(deal_id, 0), amount_cents`, swapEventID).Scan(&brandUserID, &dealID, &capCents)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := moveSwapBudget(tx, swapEventID, dealID, -capCents); err != nil {
		return false, err
	}
	if _, err := tx.Exec("UPDATE brand_balance SET balance_cents = balance_cents + ? WHERE brand_user_id = ?", capCents, brandUserID); err != nil {
		return false, err
	}
	return true, nil
}

// releaseExpiredLedgerHolds releases every open hold past its expiry, for one
// brand or all brands (0), except holds an on-time receipt protects (those
// are not even selected, so they never crowd out releasable ones). Each
// release is its own transaction and closes the hold once. Returns how many
// it released.
func (s *Server) releaseExpiredLedgerHolds(brandUserID int) int {
	if !s.moneyGuardsOK(nil) {
		return 0
	}
	q := `SELECT h.swap_event_id FROM brand_transactions h WHERE ` + openHoldSQL + ` AND h.hold_expires_at <= NOW()
		AND NOT ` + holdProtectedSQL("h.swap_event_id", "h.hold_expires_at")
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

// settleSwapInTx settles a non-fully_free acceptance inside tx: the brand
// pays the rebate cap held at accept (the accepted terms, not the deal's
// current discount). When the brand cannot pay it (enforced
// funds, hold already released), the shopper's rebate is ended in tx with a
// reason, so it is never paid.
func (s *Server) settleSwapInTx(tx *PGTx, swapEventID int) (ledgerOutcome, error) {
	// Lock the shopper's rebate first and require it is still pending: an
	// ended (or paid) rebate never charges the brand.
	var rebateID int
	err := tx.QueryRow("SELECT id FROM swap_rebates WHERE swap_event_id = ? AND status = 'pending' FOR UPDATE", swapEventID).Scan(&rebateID)
	if err == sql.ErrNoRows {
		return ledgerAlready, nil
	}
	if err != nil {
		return 0, fmt.Errorf("lock rebate: %w", err)
	}
	// A verified-line claim pays only while its line is not rejected; the line
	// row is locked so a rejection waits (PR 160 re-review 3). A claim made
	// before receipt proof shipped settles as before, with no line proof
	// (owner decision 2026-12-14).
	if _, proven, err := lockProvenLine(tx, swapEventID); err != nil {
		return 0, fmt.Errorf("lock proof: %w", err)
	} else if !proven {
		if pre, err := hasPreProofClaim(tx, swapEventID); err != nil {
			return 0, err
		} else if !pre {
			return ledgerAlready, nil
		}
	}
	out, paid, err := ledgerSettle(tx, swapEventID, -1, s.config.BrandFundsRequired)
	if err != nil {
		return 0, err
	}
	switch out {
	case ledgerRefused:
		if _, err := tx.Exec(`UPDATE swap_rebates SET status = 'ended', ended_reason = 'brand_unpaid'
			WHERE swap_event_id = ? AND status = 'pending'`, swapEventID); err != nil {
			return 0, fmt.Errorf("end unpaid rebate: %w", err)
		}
		log.Printf("[ledger] swap event %d proven after its hold was released; brand cannot pay, rebate ended", swapEventID)
	case ledgerPaid:
		log.Printf("[ledger] swap event %d settled: paid %d cents", swapEventID, paid)
	}
	return out, nil
}

// recordVerifiedClaim writes the receipt pipeline's verified claim and, for a
// non-fully_free swap, settles the brand's hold in the same transaction.
// unitLineIDs are the further lines a BOGO counts (unitLines); they are
// reserved in this transaction (reserveClaimUnits). Returns the rows the
// claim INSERT wrote (0: a conflict, the claim or a line is taken, the units
// fall short, or the receipt arrived before the acceptance and cannot prove
// it). A fully_free swap is settled by its verification afterwards.
func (s *Server) recordVerifiedClaim(receiptID, swapEventID, dealID int, userID, payoutHeldUntil string, lineItemID int, unitLineIDs []int) (int64, error) {
	if !s.moneyGuardsOK(nil) {
		return 0, errors.New("money-critical indexes missing")
	}
	// Lapsed holds are released before any decision about this deal's money.
	s.reconcileExpiredHolds(dealID)
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// One purchase, one claim: claims on the same purchase take turns.
	if err := lockPurchaseClaims(tx, receiptID); err != nil {
		return 0, err
	}
	// Lock the scanner, the owner and every line the claim counts; recheck
	// membership and that the line is still priced and not rejected (PR 160
	// re-review 3, 4).
	if ok, err := lockClaimParties(tx, receiptID, swapEventID, userID, lineItemID, unitLineIDs); err != nil || !ok {
		return 0, err
	}
	// Proof is a priced line on a receipt that arrived at or after the
	// acceptance; an unpriced line never consumes the swap's one claim. The
	// claim belongs to the acceptance's owner (userID), who may be a
	// housemate of the receipt's scanner on the same trip (receipt_trips.go
	// decides who may prove what). line_proof marks a claim written by the
	// verified-line matcher: only those price a rebate (ProvenLine).
	var claimID int
	err = tx.QueryRow(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at, payout_held_until, line_item_id, line_proof)
		SELECT ?, ?, ?, ?, 'verified', CURRENT_TIMESTAMP, ?, ?, 1
		WHERE EXISTS (SELECT 1 FROM receipts r JOIN swap_events se ON se.id = ? AND se.user_id = ?
		              WHERE r.id = ? AND `+receiptArrivalSQL("r")+` >= se.created_at)
		  AND EXISTS (SELECT 1 FROM receipt_line_items li WHERE li.id = ? AND li.receipt_id = ? AND li.price_cents > 0
		              AND NOT `+lineSpentSQL("li")+`)
		  AND NOT `+samePurchaseClaimedSQL("?", "?")+`
		ON CONFLICT DO NOTHING RETURNING id`,
		receiptID, swapEventID, dealID, userID, payoutHeldUntil, lineItemID, swapEventID, userID, receiptID, lineItemID, receiptID,
		receiptID, swapEventID).Scan(&claimID)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	// A BOGO's further boxes are this claim's alone, and its lines must show
	// the units it needs.
	if ok, err := reserveClaimUnits(tx, claimID, swapEventID, lineItemID, unitLineIDs); err != nil || !ok {
		return 0, err
	}
	// Routed by the accepted terms, not the deal's type now: a fully_free
	// acceptance has a pending_purchase rebate and is settled by its
	// verification afterwards.
	if !acceptedFullyFree(tx, swapEventID) {
		if _, err := s.settleSwapInTx(tx, swapEventID); err != nil {
			return 0, err
		}
	}
	return 1, tx.Commit()
}

// onSwapPurchaseProven settles userID's acceptance swapEventID once a verified
// claim exists: a fully_free rebate is verified (which settles its hold); any
// other swap pays its rebate cap from the hold. The receipt pipeline and the
// retry sweep call it. Safe to call any number of times.
func (s *Server) onSwapPurchaseProven(userID string, swapEventID int) {
	if !s.moneyGuardsOK(nil) {
		return
	}
	var dealID int
	if err := s.db.QueryRow(`SELECT deal_id FROM swap_events WHERE id = ? AND user_id = ? AND action = 'accepted'`,
		swapEventID, userID).Scan(&dealID); err != nil {
		return
	}
	s.reconcileExpiredHolds(dealID)
	if acceptedFullyFree(s.db, swapEventID) {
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
	out, err := s.settleSwapInTx(tx, swapEventID)
	if err != nil {
		log.Printf("[ledger] settle swap event %d failed: %v", swapEventID, err)
		return
	}
	if out == ledgerPaid || out == ledgerRefused {
		if err := tx.Commit(); err != nil {
			log.Printf("[ledger] commit settle of swap event %d failed: %v", swapEventID, err)
		}
	}
}

// retryProvenSettlements settles verified claims a crash or error left
// unsettled: an acceptance with a hold but no rebate_paid row and a rebate not
// ended, or a fully_free rebate still pending_purchase. Returns how many it
// tried.
func (s *Server) retryProvenSettlements() int {
	if !s.moneyGuardsOK(nil) {
		return 0
	}
	rows, err := s.db.Query(`SELECT DISTINCT sc.swap_event_id, sc.user_id FROM swap_claims sc
		WHERE sc.status = 'verified' AND (
		  (EXISTS (SELECT 1 FROM brand_transactions h WHERE h.swap_event_id = sc.swap_event_id AND h.type = 'rebate_hold')
		   AND NOT EXISTS (SELECT 1 FROM brand_transactions p WHERE p.swap_event_id = sc.swap_event_id AND p.type = 'rebate_paid')
		   AND NOT EXISTS (SELECT 1 FROM swap_rebates sr WHERE sr.swap_event_id = sc.swap_event_id AND sr.status = 'ended'))
		  OR EXISTS (SELECT 1 FROM swap_rebates sr WHERE sr.swap_event_id = sc.swap_event_id AND sr.user_id = sc.user_id AND sr.status = 'pending_purchase'))
		LIMIT 500`)
	if err != nil {
		log.Printf("[ledger] settlement retry query failed: %v", err)
		return 0
	}
	type pair struct {
		ev   int
		user string
	}
	var todo []pair
	for rows.Next() {
		var p pair
		if rows.Scan(&p.ev, &p.user) == nil {
			todo = append(todo, p)
		}
	}
	rows.Close()
	for _, p := range todo {
		s.onSwapPurchaseProven(p.user, p.ev)
	}
	return len(todo)
}

// acceptedFullyFree reports whether the acceptance was a fully_free one: its
// rebate is pending_purchase. (A settled one, either way, needs nothing more:
// both settle paths act only on a rebate still pending.)
func acceptedFullyFree(q dbExecer, swapEventID int) bool {
	var n int
	q.QueryRow("SELECT COUNT(*) FROM swap_rebates WHERE swap_event_id = ? AND status = 'pending_purchase'", swapEventID).Scan(&n)
	return n > 0
}

// brandFunding is a brand's (or one deal's) money. Available is the stored
// balance, what an accept checks. Collected is what the brand deposited; owed
// is what its fees and paid rebates exceed that by (collected from the next
// deposit, fees first); unfunded rebates are not payable to shoppers yet.
type brandFunding struct {
	DepositedCents       int `json:"deposited_cents"`
	CollectedCents       int `json:"collected_cents"`
	SpentCents           int `json:"spent_cents"`
	HeldCents            int `json:"held_cents"`
	AvailableCents       int `json:"available_cents"`
	OwedCents            int `json:"owed_cents"`
	UnfundedRebatesCents int `json:"unfunded_rebates_cents"`
	FeesCents            int `json:"fees_cents"`
	RebatesPaidCents     int `json:"rebates_paid_cents"`
	ReleasedCents        int `json:"released_cents"`
	// ledgerAvailable is what the entries derive; it equals AvailableCents
	// for the whole brand (logged at boot when it does not).
	ledgerAvailable int
}

// brandFundingTotals derives the totals from brand_transactions, for the whole
// brand (dealID 0) or for one deal's entries. For the whole brand, available
// is the stored balance.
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
		COALESCE(SUM(CASE WHEN `+openHoldSQL+` THEN h.amount_cents END), 0),
		COALESCE(SUM(CASE WHEN h.type = 'rebate_paid' AND h.funded_at IS NULL THEN h.amount_cents END), 0)
		FROM brand_transactions h WHERE `+where, args...).
		Scan(&f.DepositedCents, &f.FeesCents, &f.RebatesPaidCents, &f.ReleasedCents, &f.HeldCents, &f.UnfundedRebatesCents)
	if err != nil {
		return f, err
	}
	f.SpentCents = f.FeesCents + f.RebatesPaidCents
	f.ledgerAvailable = f.DepositedCents - f.SpentCents - f.HeldCents
	f.AvailableCents = f.ledgerAvailable
	if dealID == 0 {
		var bal sql.NullInt64
		s.db.QueryRow("SELECT balance_cents FROM brand_balance WHERE brand_user_id = ?", brandUserID).Scan(&bal)
		f.AvailableCents = int(bal.Int64)
	}
	f.CollectedCents = f.DepositedCents
	if owed := f.SpentCents - f.DepositedCents; owed > 0 {
		f.OwedCents = owed
	}
	return f, nil
}

// logLedgerGaps logs every brand whose stored balance differs from what its
// ledger entries derive (brandFundingTotals, so a hold a proof paid from is
// counted once). It changes nothing.
func (s *Server) logLedgerGaps() int {
	rows, err := s.db.Query("SELECT brand_user_id FROM brand_balance")
	if err != nil {
		log.Printf("[ledger] gap check failed: %v", err)
		return 0
	}
	var brands []int
	for rows.Next() {
		var id int
		if rows.Scan(&id) == nil {
			brands = append(brands, id)
		}
	}
	rows.Close()
	gaps := 0
	for _, id := range brands {
		f, err := s.brandFundingTotals(id, 0)
		if err != nil {
			log.Printf("[ledger] gap check for brand %d failed: %v", id, err)
			continue
		}
		if f.AvailableCents != f.ledgerAvailable {
			gaps++
			log.Printf("[ledger] WARNING brand %d balance %d cents, ledger derives %d (gap %d)", id, f.AvailableCents, f.ledgerAvailable, f.AvailableCents-f.ledgerAvailable)
		}
	}
	return gaps
}

// handleBrandFunding is GET /brand/funding: the brand's four funding numbers
// (deposited, spent, held, available), what it owes, and the breakdown.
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

// statementLine is one row of a deal's statement as the brand reads it: one
// money event and what it did to the brand's available funds (ChangeCents).
// An acceptance's fee and hold are one "accepted" line. A proof's payment and
// the unused hold it returned are one "paid" line. A hold released with no
// proof by its deadline is a "released" line, and a proof after that is paid
// from the brand's funds (a "paid" line, Late). A deposit is "deposit". The
// lines add up to the deal's deposits less what it spent and holds.
type statementLine struct {
	Kind          string `json:"kind"`
	AcceptanceID  int    `json:"acceptance_id,omitempty"`
	CreatedAt     string `json:"created_at"` // RFC 3339, UTC
	FeeCents      int    `json:"fee_cents"`
	HeldCents     int    `json:"held_cents"` // the acceptance's hold
	PaidCents     int    `json:"paid_cents"`
	ReleasedCents int    `json:"released_cents"`
	Late          bool   `json:"late,omitempty"`
	// Owed: a payment the brand's deposits do not cover yet (funded_at is
	// unset); the shopper is paid once they do.
	Owed        bool `json:"owed,omitempty"`
	ChangeCents int  `json:"change_cents"`
}

// statementLines is the deal's statement, newest first, from its latest 500
// ledger rows. Each row brings its acceptance's hold, payment and release.
func (s *Server) statementLines(brandID, dealID int) ([]statementLine, error) {
	rows, err := s.db.Query(`SELECT t.type, t.amount_cents, COALESCE(t.swap_event_id, 0),
		to_char(t.created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'),
		COALESCE(h.amount_cents, 0), COALESCE(p.amount_cents, -1), COALESCE(r.amount_cents, -1),
		t.type = 'rebate_paid' AND t.funded_at IS NULL
		FROM brand_transactions t
		LEFT JOIN brand_transactions h ON h.swap_event_id = t.swap_event_id AND h.type = 'rebate_hold'
		LEFT JOIN brand_transactions p ON p.swap_event_id = t.swap_event_id AND p.type = 'rebate_paid'
		LEFT JOIN brand_transactions r ON r.swap_event_id = t.swap_event_id AND r.type = 'hold_release'
		WHERE t.brand_user_id = ? AND t.deal_id = ? AND t.type IN ('deposit', 'swap_fee', 'rebate_paid', 'hold_release')
		ORDER BY t.id DESC LIMIT 500`, brandID, dealID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	lines := []statementLine{}
	for rows.Next() {
		var typ, at string
		var amount, ev, held, paid, released int // paid, released: -1 when none
		var owed bool
		if err := rows.Scan(&typ, &amount, &ev, &at, &held, &paid, &released, &owed); err != nil {
			return nil, err
		}
		// Expiry releases the whole hold and a proof releases only what it did
		// not pay, so a payment beside a whole-hold release came after expiry,
		// from the brand's funds.
		late := paid > 0 && released == held
		l := statementLine{AcceptanceID: ev, CreatedAt: at, HeldCents: held, Owed: owed}
		switch {
		case typ == "deposit":
			l.Kind, l.ChangeCents = "deposit", amount
		case typ == "swap_fee":
			l.Kind, l.FeeCents, l.ChangeCents = "accepted", amount, -(amount + held)
		case typ == "rebate_paid" && late:
			l.Kind, l.PaidCents, l.Late, l.ChangeCents = "paid", amount, true, -amount
		case typ == "rebate_paid":
			l.Kind, l.PaidCents = "paid", amount
			if released > 0 {
				l.ReleasedCents, l.ChangeCents = released, released
			}
		case paid >= 0 && !late:
			continue // a proof's own release: its payment's line shows it
		default:
			l.Kind, l.ReleasedCents, l.ChangeCents = "released", amount, amount
		}
		lines = append(lines, l)
	}
	return lines, rows.Err()
}

// dealResultCounts is what a deal's acceptances achieved. Each count is nil
// (null) when withheld under the five-shopper floor.
type dealResultCounts struct {
	Accepted, Proven, Paid, CostPerProven *int
}

// dealResults reads the deal's results: acceptances (one fee each, and one
// acceptance per shopper per deal), purchases a receipt proved (a verified
// claim on one of those acceptances, paid or not), rebates paid (payments the
// brand's deposits cover), and the cost per proven purchase (everything the
// deal spent over proven purchases). Proof and payment are counted apart: a
// proof can wait for its payment, and a payment for the brand's funds. A
// count under minAggregateShoppers is withheld, and so is what derives from it.
func (s *Server) dealResults(brandID, dealID, spentCents int) (dealResultCounts, error) {
	var a, p, pr int
	if err := s.db.QueryRow(`SELECT COUNT(CASE WHEN type = 'swap_fee' THEN 1 END),
		COUNT(CASE WHEN type = 'rebate_paid' AND funded_at IS NOT NULL THEN 1 END)
		FROM brand_transactions WHERE brand_user_id = ? AND deal_id = ?`, brandID, dealID).Scan(&a, &p); err != nil {
		return dealResultCounts{}, err
	}
	if err := s.db.QueryRow(`SELECT COUNT(DISTINCT sc.swap_event_id) FROM swap_claims sc
		WHERE sc.deal_id = ? AND sc.status = 'verified' AND EXISTS (SELECT 1 FROM brand_transactions f
		  WHERE f.swap_event_id = sc.swap_event_id AND f.type = 'swap_fee' AND f.brand_user_id = ?)`,
		dealID, brandID).Scan(&pr); err != nil {
		return dealResultCounts{}, err
	}
	// Each acceptance, proof and payment is one shopper's.
	var r dealResultCounts
	if r.Accepted = shownCount(a, a); r.Accepted == nil {
		return dealResultCounts{}, nil
	}
	r.Paid = shownCount(p, p)
	if r.Proven = shownCount(pr, pr); r.Proven != nil && pr > 0 {
		cost := (spentCents + pr/2) / pr
		r.CostPerProven = &cost
	}
	return r, nil
}

// handleBrandStatement is GET /brand/statement?deal_id=N: one deal's ledger
// entries and the totals they add up to, plus what the portal's deal page
// shows: the swap fee and the rebate cap one swap holds now, whether new swaps
// are paused for funds or the deal's budget is used up, the statement lines
// and the results. Another brand's deal is not found.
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
	var funded, hasRoom bool
	var holdCap, graceDays int
	var dealType, endsAt string
	if err := s.db.QueryRow("SELECT "+dealFundedSQL+", "+dealHasRoomSQL("brand_deals")+", "+dealHoldCapSQL("brand_deals")+
		", deal_type, receipt_grace_days, COALESCE(ends_at, '') FROM brand_deals WHERE id = ? AND brand_user_id = ?",
		dealID, brandID).Scan(&funded, &hasRoom, &holdCap, &dealType, &graceDays, &endsAt); err != nil {
		writeNotFound(w, "Deal not found")
		return
	}
	f, err := s.brandFundingTotals(brandID, dealID)
	if err != nil {
		dbError(w, err, "Failed to load statement")
		return
	}
	lines, err := s.statementLines(brandID, dealID)
	if err != nil {
		dbError(w, err, "Failed to load statement")
		return
	}
	results, err := s.dealResults(brandID, dealID, f.SpentCents)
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
		"funded":             funded, // false: the brand's funds cannot cover fee + rebate (with BRAND_FUNDS_REQUIRED, new swaps pause)
		"entries":            entries,
		"swap_fee_cents":     swapAcceptFeeCents,
		"hold_cap_cents":     holdCap,
		"paused_for_funds":   s.config.BrandFundsRequired && !funded,
		"out_of_budget":      !hasRoom, // the deal's budget has no room for one more swap: it is not offered
		// The receipt deadline a shopper who swaps now is shown, for the
		// portal's preview of the shopper's card.
		"receipt_by": swapReceiptBy(time.Now().UTC(), dealType, graceDays, endsAt).Format(time.RFC3339),
		"lines":      lines,
		// nil (null) when under minAggregateShoppers: withheld.
		"accepted":              results.Accepted,
		"proven":                results.Proven,
		"paid":                  results.Paid,
		"cost_per_proven_cents": results.CostPerProven,
	})
}

// startLedgerHoldSweep logs any balance/ledger gap at boot, then releases
// lapsed holds and retries unsettled proofs on the fully_free sweep cadence.
func (s *Server) startLedgerHoldSweep() {
	sweep := func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[ledger] hold sweep panicked: %v", r)
			}
		}()
		s.retryProvenSettlements()
		s.releaseExpiredLedgerHolds(0)
		s.db.Exec("DELETE FROM receipt_uploads WHERE pending_until < NOW() - INTERVAL '1 day'")
	}
	go func() {
		s.logLedgerGaps()
		sweep()
		ticker := time.NewTicker(fullyFreeReservationSweepEvery)
		defer ticker.Stop()
		for range ticker.C {
			sweep()
		}
	}()
}
