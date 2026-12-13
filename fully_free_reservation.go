package main

import (
	"database/sql"
	"log"
	"strconv"
	"time"
)

// fully_free budget reservations (REB-10 / G32, owner decision 2026-12-05).
//
// A fully_free accept reserves max_rebate_cents + platform_fee_cents of the
// deal's budget for fullyFreeReservationTTL, in the accept transaction, with a
// conditional UPDATE on brand_deals (budget_spent_cents + budget_reserved_cents
// never passes total_budget_cents). The rebate row records what it holds in
// swap_rebates.reserved_cents and until when in reserved_until.
//
// Invariant: brand_deals.budget_reserved_cents = SUM(swap_rebates.reserved_cents)
// over the deal's rebates. Every write that changes one changes the other in the
// same transaction, and a rebate row's reservation is cleared only while that
// row is locked, so a reservation is consumed (verify) or released (sweep)
// exactly once. Lock order is always the swap_rebates row, then brand_deals.
//
// On expiry the rebate stays pending_purchase without a reservation: a later
// verification is paid only from free budget.
const fullyFreeReservationTTL = 24 * time.Hour

// fullyFreeAcceptMessage is what Penny says on a fully_free accept (PANEL-C
// C), built from the reservation window so the number lives in one place.
func fullyFreeAcceptMessage(ttl time.Duration) string {
	return "Nice swap! Snap your receipt within " + fullyFreeWindowText(ttl) + " to get your rebate."
}

// fullyFreeWindowText writes a window as "24 hours", "1 hour" or, when it is
// not a whole number of hours, "90 minutes".
func fullyFreeWindowText(ttl time.Duration) string {
	if ttl%time.Hour == 0 {
		if h := int(ttl / time.Hour); h != 1 {
			return strconv.Itoa(h) + " hours"
		}
		return "1 hour"
	}
	if m := int(ttl / time.Minute); m != 1 {
		return strconv.Itoa(m) + " minutes"
	}
	return "1 minute"
}

// fullyFreeReservationSweepEvery is how often the background sweep runs. An
// accept also sweeps its own deal first, so freed budget is usable at once.
const fullyFreeReservationSweepEvery = 5 * time.Minute

// releaseExpiredFullyFreeReservations releases every reservation that has
// lapsed (reserved_until passed) or whose rebate is no longer pending_purchase,
// for one deal, or for all deals when dealID is 0. Each release runs in its own
// transaction: the rebate row is locked and re-checked, its hold cleared, and
// the deal's counter lowered by exactly that hold. A reservation consumed or
// released concurrently fails the re-check and is skipped. Returns the number
// released. Safe to run any number of times, concurrently.
func (s *Server) releaseExpiredFullyFreeReservations(dealID int) int {
	if !s.moneyGuardsOK(nil) {
		return 0
	}
	// A lapsed hold whose shopper sent a receipt before it lapsed, and that
	// receipt is still being read, is kept until the read resolves (release
	// review #4).
	due := `reserved_cents > 0 AND (status <> 'pending_purchase' OR reserved_until IS NULL OR (reserved_until <= NOW() AND NOT ` +
		holdProtectedSQL("swap_rebates.swap_event_id", "swap_rebates.reserved_until") + `))`
	q := "SELECT id FROM swap_rebates WHERE " + due
	args := []interface{}{}
	if dealID > 0 {
		q += " AND deal_id = ?"
		args = append(args, dealID)
	}
	q += " ORDER BY id LIMIT 500"
	rows, err := s.db.Query(q, args...)
	if err != nil {
		log.Printf("[fully_free] reservation sweep query failed: %v", err)
		return 0
	}
	var ids []int
	for rows.Next() {
		var id int
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()

	released := 0
	for _, id := range ids {
		ok, err := s.releaseFullyFreeReservation(id, due)
		if err != nil {
			log.Printf("[fully_free] failed to release reservation on rebate %d: %v", id, err)
			continue
		}
		if ok {
			released++
		}
	}
	return released
}

func (s *Server) releaseFullyFreeReservation(rebateID int, due string) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	var dealID, held int
	err = tx.QueryRow("SELECT deal_id, reserved_cents FROM swap_rebates WHERE id = ? AND "+due+" FOR UPDATE", rebateID).
		Scan(&dealID, &held)
	if err == sql.ErrNoRows {
		return false, nil // consumed or released by someone else, or not due
	}
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec("UPDATE swap_rebates SET reserved_cents = 0, reservation_released_at = NOW() WHERE id = ?", rebateID); err != nil {
		return false, err
	}
	if _, err := tx.Exec("UPDATE brand_deals SET budget_reserved_cents = budget_reserved_cents - ? WHERE id = ?", held, dealID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	log.Printf("[fully_free] released %d cents reserved by rebate %d on deal %d", held, rebateID, dealID)
	return true, nil
}

// startFullyFreeReservationSweep releases lapsed reservations at boot and then
// every fullyFreeReservationSweepEvery. A panic in one sweep is logged and the
// next tick runs again.
func (s *Server) startFullyFreeReservationSweep() {
	sweep := func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[fully_free] reservation sweep panicked: %v", r)
			}
		}()
		s.releaseExpiredFullyFreeReservations(0)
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
