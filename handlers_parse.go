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

// handleSwapAction processes swap accept/decline requests.
// Returns true if handled (caller should return), false if not a swap request.
func (s *Server) handleSwapAction(w http.ResponseWriter, req ParseAndAddRequest, session Session) {
	resp := ParseResponse{Items: []ListItem{}, Skipped: []SkippedItem{}}

	if req.Text == "accept_swap" {
		// An accept pays only for a live offer on a household list item (REB-1).
		if req.SwapItemID <= 0 {
			writeBadRequest(w, "Deal no longer available")
			return
		}

		// 1-swap-per-user-per-campaign (B14). Fast path only: the authoritative
		// guard is the unique-index claim that is the first mutation inside the
		// transaction below. This check alone raced, because it ran before
		// tx.Begin — two concurrent accepts both passed it and both got paid.
		var priorAccepts int
		s.db.QueryRow(
			"SELECT COUNT(*) FROM swap_events WHERE user_id = ? AND deal_id = ? AND action = 'accepted'",
			session.UserID, req.SwapDealID,
		).Scan(&priorAccepts)
		if priorAccepts > 0 {
			writeConflict(w, "Swap already accepted")
			return
		}

		// Money moves only while its unique-index guards exist.
		if !s.moneyGuardsOK(w) {
			return
		}

		// The shopper's deals setting and household allergens, read before the
		// transaction so the accept never holds a pooled connection while it
		// waits for a second one (REB-2).
		viewer := loadSwapViewer(s.db, session.UserID)
		if !viewer.ok || !viewer.optedIn {
			writeBadRequest(w, "Deal no longer available")
			return
		}

		// Release this deal's lapsed fully_free reservations first (REB-10), in
		// their own transactions, so budget freed at 24 hours is usable now
		// rather than at the next background sweep.
		if req.SwapDealID > 0 { // 0 would sweep every deal
			s.reconcileExpiredHolds(req.SwapDealID)
		}

		// Wrap entire accept in a transaction — budget check + mutations are atomic (B11 fix)
		tx, err := s.db.Begin()
		if err != nil {
			log.Printf("[swaps] failed to begin tx: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process swap"})
			return
		}
		defer tx.Rollback()

		// Lock first, before any item: the users rows of the caller and every
		// housemate, FOR UPDATE in id order. Every accept in a household takes
		// them in the same order, so housemates accepting at once queue rather
		// than deadlock, and nobody can join or leave until the swap is
		// written. The caller's row is the one the counters below update.
		if err := lockHouseholdUsers(tx, session.UserID); err != nil {
			log.Printf("[swaps] failed to lock household for accept: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process swap"})
			return
		}
		if refuseDeletedAccount(w, tx, session.UserID) {
			return
		}
		// Read the deals setting and the household's allergens again under the
		// lock: a change made after the fast check above still counts.
		viewer = loadSwapViewer(tx, session.UserID)
		if !viewer.ok || !viewer.optedIn {
			writeBadRequest(w, "Deal no longer available")
			return
		}

		// Verify deal is active and read deal data — inside tx for atomicity
		var offerBrand, offerProduct, status, dealType, trialProductName, trialSize, allergenNotes, competitorProduct string
		var discountCents, budgetTotal, budgetSpent, quantityOffered, maxRebateCents, requireVerifiedIdentity, platformFeeCents int
		var brandUserID, receiptGraceDays int
		var dealEndsAt string
		err = tx.QueryRow(
			`SELECT offer_brand, offer_product, discount_cents, total_budget_cents, budget_spent_cents, status,
			        deal_type, quantity_offered, trial_product_name, trial_size, max_rebate_cents,
			        COALESCE(allergen_notes, ''), require_verified_identity, platform_fee_cents,
			        COALESCE(brand_user_id, 0), receipt_grace_days, COALESCE(competitor_product, ''), COALESCE(ends_at, '')
			 FROM brand_deals WHERE id = ?
			   AND (starts_at <= datetime('now') OR starts_at IS NULL)
			   AND (ends_at IS NULL OR ends_at >= datetime('now'))
			 FOR UPDATE`, // the terms read here are the terms charged and held (no edit can slip between)
			req.SwapDealID,
		).Scan(&offerBrand, &offerProduct, &discountCents, &budgetTotal, &budgetSpent, &status,
			&dealType, &quantityOffered, &trialProductName, &trialSize, &maxRebateCents,
			&allergenNotes, &requireVerifiedIdentity, &platformFeeCents, &brandUserID, &receiptGraceDays, &competitorProduct, &dealEndsAt)
		if err != nil || status != "active" {
			writeBadRequest(w, "Deal no longer available")
			return
		}
		if budgetTotal > 0 && budgetSpent >= budgetTotal {
			writeBadRequest(w, "Deal budget exhausted")
			return
		}

		// The item must be on the caller's household list (REB-1). Any error,
		// including no row, fails closed before anything is written.
		// It must also be unchanged since the offer: still unchecked and still
		// the product the deal swaps out. Membership is checked in this
		// statement, not from a list read before the transaction: the item is
		// locked for update, and the caller's and the owner's users rows for
		// share, so nobody can leave or join a household until the swap is
		// written.
		var itemName, itemBrand string
		if err := tx.QueryRow(`SELECT li.name, COALESCE(li.brand, '')
			FROM list_items li
			JOIN users owner ON owner.id = li.user_id
			JOIN users me ON me.id = ?
			WHERE li.id = ? AND li.checked = 0
			  AND (li.user_id = me.id OR (me.household_id IS NOT NULL AND owner.household_id = me.household_id))
			FOR NO KEY UPDATE OF li, me FOR SHARE OF owner`,
			session.UserID, req.SwapItemID).Scan(&itemName, &itemBrand); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeBadRequest(w, "Deal no longer available")
				return
			}
			dbError(w, err, "Failed to process swap")
			return
		}
		if !dealMatchesItem(competitorProduct, itemBrand, itemName) {
			writeBadRequest(w, "Deal no longer available")
			return
		}

		// Penny must have offered exactly this deal on exactly this item, at
		// its current revision (offerItemKey), to this user, and the user must
		// not have declined it since (REB-1).
		var offered int
		if err := tx.QueryRow(
			`SELECT 1 FROM swap_events se
			 WHERE se.user_id = ? AND se.deal_id = ? AND se.item_id = ? AND se.action = 'offered'
			   AND se.item_key = ?
			   AND NOT EXISTS (
			     SELECT 1 FROM swap_events se2
			     WHERE se2.user_id = se.user_id AND se2.deal_id = se.deal_id AND se2.item_id = se.item_id
			       AND se2.action = 'declined' AND se2.id > se.id
			   )
			 LIMIT 1`,
			session.UserID, req.SwapDealID, req.SwapItemID, offerItemKey(itemName, itemBrand),
		).Scan(&offered); err != nil {
			writeBadRequest(w, "Deal no longer available")
			return
		}

		// Every offer-time gate holds again at accept (REB-2): swapEligible,
		// the rule offer and restore use, runs below. An allergen declared
		// after the offer is honoured.
		if dealType == "fully_free" {
			// Serialise fully_free accepts per household and deal, so the
			// one-per-household count below is read after any concurrent
			// accept has committed. The lock releases at COMMIT/ROLLBACK.
			lockKey := fmt.Sprintf("swap_ff:u:%s:%d", session.UserID, req.SwapDealID)
			if hid := getUserHouseholdID(tx, session.UserID); hid != 0 {
				lockKey = fmt.Sprintf("swap_ff:h:%d:%d", hid, req.SwapDealID)
			}
			if _, err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", lockKey); err != nil {
				log.Printf("[swaps] failed to lock fully_free accept: %v", err)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process swap"})
				return
			}
		}
		if !swapEligible(tx, session.UserID, viewer, swapDealGate{
			id: req.SwapDealID, dealType: dealType, allergenNotes: allergenNotes,
			offerProduct: offerProduct, offerBrand: offerBrand, trialProductName: trialProductName,
			requireVerifiedIdentity: requireVerifiedIdentity,
		}) {
			writeBadRequest(w, "Deal no longer available")
			return
		}

		// Claim the one accept this user gets for this campaign. This is the
		// FIRST mutation in the transaction, and ON CONFLICT DO NOTHING against
		// idx_swap_events_one_accept makes storage pick the winner. A loser
		// affects zero rows, gets a 409, and the deferred Rollback undoes
		// nothing — no budget debit, no rebate, no credit.
		whyTappedInt := 0
		if req.WhyTapped {
			whyTappedInt = 1
		}
		// The acceptance records the household it was made in (locked above):
		// one purchase pays once per household even when a housemate leaves
		// before any trip is saved (samePurchaseClaimedSQL).
		// It also records the shopper's UTC offset: a receipt proves it only on
		// or after this moment in their local date (purchasedAfterAcceptance).
		result, err := tx.Exec(`INSERT INTO swap_events (user_id, deal_id, item_id, action, time_to_action_ms, why_tapped, household_id, utc_offset_minutes)
			VALUES (?, ?, ?, 'accepted', ?, ?, (SELECT household_id FROM users WHERE id = ?), ?) ON CONFLICT DO NOTHING`,
			session.UserID, req.SwapDealID, req.SwapItemID, req.TimeToActionMs, whyTappedInt, session.UserID, acceptOffsetMinutes(req.TzOffsetMinutes))
		if err != nil {
			log.Printf("[swaps] failed to insert swap event: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process swap"})
			return
		}
		// RowsAffected must be read before LastInsertId: on a skipped insert the
		// driver's LastInsertId is stale, not zero.
		claimed, err := result.RowsAffected()
		if err != nil {
			log.Printf("[swaps] failed to read swap event insert result: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process swap"})
			return
		}
		if claimed != 1 {
			writeConflict(w, "Swap already accepted")
			return
		}
		swapEventID, _ := result.LastInsertId()

		// fully_free deals spend the $1.50 fee at accept and reserve only the
		// most the rebate can cost for 24 hours (REB-10); verification moves the
		// reservation to spent and expiry gives back only the rebate. The
		// conditional UPDATE counts every live reservation, so a budget for one
		// rebate takes one accept however many arrive at once.
		isFullyFree := dealType == "fully_free"
		reserveCents := 0
		if isFullyFree {
			reserveCents = maxRebateCents
			result, err := tx.Exec(
				`UPDATE brand_deals SET budget_reserved_cents = budget_reserved_cents + ?, budget_spent_cents = budget_spent_cents + ?
				 WHERE id = ? AND (total_budget_cents = 0 OR budget_spent_cents + budget_reserved_cents + ? <= total_budget_cents)`,
				reserveCents, swapAcceptFeeCents, req.SwapDealID, reserveCents+swapAcceptFeeCents,
			)
			if err != nil {
				log.Printf("[swaps] failed to reserve deal %d budget: %v", req.SwapDealID, err)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process swap"})
				return
			}
			if rows, _ := result.RowsAffected(); rows == 0 {
				writeBadRequest(w, "Deal budget exhausted")
				return // deferred tx.Rollback() discards the accepted event
			}
		} else {
			// Atomic budget increment — conditional UPDATE prevents overspend under concurrency.
			// Budget other accepts hold counts too (release review #2). The
			// deal's budget caps what the brand pays per deal, so a brand-owned
			// deal charges it the fee plus the rebate held (owner decision).
			charge := discountCents
			if brandUserID > 0 {
				charge += swapAcceptFeeCents
			}
			if budgetTotal > 0 {
				result, err := tx.Exec(
					"UPDATE brand_deals SET budget_spent_cents = budget_spent_cents + ? WHERE id = ? AND (total_budget_cents = 0 OR budget_spent_cents + budget_reserved_cents + ? <= total_budget_cents)",
					charge, req.SwapDealID, charge,
				)
				if err != nil {
					log.Printf("[swaps] failed to update deal %d budget: %v", req.SwapDealID, err)
					writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process swap"})
					return
				}
				rows, _ := result.RowsAffected()
				if rows == 0 {
					writeBadRequest(w, "Deal budget exhausted")
					return
				}
			} else {
				if _, err := tx.Exec("UPDATE brand_deals SET budget_spent_cents = budget_spent_cents + ? WHERE id = ?",
					charge, req.SwapDealID); err != nil {
					log.Printf("[swaps] failed to update deal %d budget: %v", req.SwapDealID, err)
					writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process swap"})
					return // deferred tx.Rollback() discards every write above
				}
			}
		}

		// Brand money (FIX_LIST 1, build requirement 2): charge the fee and
		// hold the rebate cap from the brand's funds against this acceptance,
		// in this transaction. Every deal type, fully_free included, takes
		// this one path. Short funds refuse the accept and change nothing.
		if brandUserID > 0 {
			// One rule for the hold and the shown deadline (swapReceiptWindow).
			capCents, window := discountCents, swapReceiptWindow(dealType, receiptGraceDays)
			if isFullyFree {
				capCents = maxRebateCents
			}
			if err := ledgerHoldAtAccept(tx, brandUserID, req.SwapDealID, int(swapEventID), capCents, window, s.config.BrandFundsRequired); err != nil {
				if errors.Is(err, errLedgerNoFunds) {
					writeBadRequest(w, "Deal no longer available")
					return // deferred tx.Rollback() discards every write above
				}
				log.Printf("[swaps] failed to hold brand funds for deal %d: %v", req.SwapDealID, err)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process swap"})
				return
			}
		}

		// Apply deal to list — behavior varies by deal_type
		if req.SwapItemID > 0 {
			switch dealType {
			case "bogo":
				qty := quantityOffered
				if qty < 2 {
					qty = 2
				}
				updateArgs := []interface{}{offerProduct, offerBrand, qty, req.SwapItemID}
				res, err := tx.Exec(
					"UPDATE list_items SET name = ?, brand = ?, quantity = ? WHERE id = ? AND checked = 0", // the item and its household are locked above
					updateArgs...,
				)
				if err != nil {
					log.Printf("[swaps] bogo accept update error: %v", err)
					writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process swap"})
					return // deferred tx.Rollback() discards every write above
				}
				if n, _ := res.RowsAffected(); n == 0 {
					writeBadRequest(w, "Deal no longer available")
					return // deferred tx.Rollback() discards every write above
				}
			case "trial":
				trialResult, trialErr := tx.Exec(
					"INSERT INTO list_items (user_id, name, brand, size, quantity, department, source, swap_savings_cents) VALUES (?, ?, ?, ?, 1, 'Other', 'swap', ?)",
					session.UserID, trialProductName, offerBrand, trialSize, discountCents,
				)
				if trialErr != nil {
					log.Printf("[swaps] trial accept insert error: %v", trialErr)
					writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process swap"})
					return // deferred tx.Rollback() discards every write above
				}
				if err := recordAddedItem(tx, trialResult, swapEventID); err != nil {
					log.Printf("[swaps] trial accept added item error: %v", err)
					writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process swap"})
					return // deferred tx.Rollback() discards every write above
				}
			case "fully_free":
				// For fully_free: add the free product to the list (like trial)
				freeResult, freeErr := tx.Exec(
					"INSERT INTO list_items (user_id, name, brand, quantity, department, source, swap_savings_cents) VALUES (?, ?, ?, 1, 'Other', 'swap', ?)",
					session.UserID, offerProduct, offerBrand, maxRebateCents,
				)
				if freeErr != nil {
					log.Printf("[swaps] fully_free accept insert error: %v", freeErr)
					writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process swap"})
					return // deferred tx.Rollback() discards every write above
				}
				if err := recordAddedItem(tx, freeResult, swapEventID); err != nil {
					log.Printf("[swaps] fully_free accept added item error: %v", err)
					writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process swap"})
					return // deferred tx.Rollback() discards every write above
				}
			default:
				updateArgs := []interface{}{offerProduct, offerBrand, req.SwapItemID}
				res, err := tx.Exec(
					"UPDATE list_items SET name = ?, brand = ? WHERE id = ? AND checked = 0", // the item and its household are locked above
					updateArgs...,
				)
				if err != nil {
					log.Printf("[swaps] accept update error: %v", err)
					writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process swap"})
					return // deferred tx.Rollback() discards every write above
				}
				if n, _ := res.RowsAffected(); n == 0 {
					writeBadRequest(w, "Deal no longer available")
					return // deferred tx.Rollback() discards every write above
				}
			}

			// Record savings on the swapped list item
			if dealType != "trial" && dealType != "fully_free" {
				savingsArgs := []interface{}{discountCents, req.SwapItemID}
				if _, err := tx.Exec(
					"UPDATE list_items SET swap_savings_cents = ? WHERE id = ?",
					savingsArgs...,
				); err != nil {
					log.Printf("[swaps] failed to set swap_savings_cents on item %d: %v", req.SwapItemID, err)
					writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process swap"})
					return // deferred tx.Rollback() discards every write above
				}
			}
		}

		// The accepted swap_events row was already claimed at the top of this
		// transaction; swapEventID comes from there.

		// Insert rebate ledger entry — fully_free uses 'pending_purchase' status
		// and records the reservation it holds (budget debit deferred to verification)
		rebateStatus := "pending"
		rebateAmount := discountCents
		if isFullyFree {
			rebateStatus = "pending_purchase"
			rebateAmount = maxRebateCents // will be adjusted on receipt verification
		}
		// reserved_until is on the database clock, the clock the sweep compares
		// against; NULL when the rebate holds nothing.
		if _, err := tx.Exec(
			`INSERT INTO swap_rebates (user_id, swap_event_id, deal_id, amount_cents, status, reserved_cents, reserved_until,
			                           accept_fee_cents, fee_booked, ledger_required)
			 VALUES (?, ?, ?, ?, ?, ?, CASE WHEN ? > 0 THEN NOW() + make_interval(secs => ?) END, ?, ?, TRUE)`,
			session.UserID, swapEventID, req.SwapDealID, rebateAmount, rebateStatus, reserveCents,
			reserveCents, fullyFreeReservationTTL.Seconds(), swapAcceptFeeCents, 1,
		); err != nil {
			log.Printf("[swaps] failed to insert rebate: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process swap"})
			return // deferred tx.Rollback() discards every write above
		}

		// Update user counters — for fully_free, don't credit until verified
		if isFullyFree {
			if _, err := tx.Exec("UPDATE users SET deal_accept_count = deal_accept_count + 1 WHERE id = ?",
				session.UserID); err != nil {
				log.Printf("[swaps] failed to update user accept count for user %s: %v", session.UserID, err)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process swap"})
				return // deferred tx.Rollback() discards every write above
			}
		} else {
			if _, err := tx.Exec("UPDATE users SET deal_accept_count = deal_accept_count + 1, swap_credits_cents = swap_credits_cents + ? WHERE id = ?",
				discountCents, session.UserID); err != nil {
				log.Printf("[swaps] failed to update user credits for user %s: %v", session.UserID, err)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process swap"})
				return // deferred tx.Rollback() discards every write above
			}
		}

		// Auto-pause the deal once its spent budget leaves no room for one more
		// full accept. Reserved money is not counted: it may come back.
		if res, err := tx.Exec(autoPauseDealSQL, req.SwapDealID); err != nil {
			log.Printf("[swaps] failed to auto-pause deal %d: %v", req.SwapDealID, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process swap"})
			return // deferred tx.Rollback() discards every write above
		} else if n, _ := res.RowsAffected(); n > 0 {
			log.Printf("[swaps] deal %d auto-paused: budget left is below one accept", req.SwapDealID)
		}

		if err := tx.Commit(); err != nil {
			log.Printf("[swaps] failed to commit accept tx: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to process swap"})
			return
		}

		// Read updated balance for cumulative total in response
		var newBalance int
		s.db.QueryRow("SELECT swap_credits_cents FROM users WHERE id = ?", session.UserID).Scan(&newBalance)

		// Record learning signal
		safeGo("recordSignal", func() {
			s.recordSignal(session.UserID, "swap_accepted", offerBrand, fmt.Sprintf("%d", discountCents), map[string]interface{}{
				"deal_id": req.SwapDealID, "deal_type": dealType, "discount_cents": discountCents,
			})
		})

		resp.Action = "swap_accepted"
		resp.SwapCreditsCents = newBalance
		// The real deadline, from the moment of accept (the card's was from offer time).
		resp.ReceiptBy = swapReceiptBy(time.Now().UTC(), dealType, receiptGraceDays, dealEndsAt).Format(time.RFC3339)
		switch dealType {
		case "bogo":
			resp.Message = fmt.Sprintf("BOGO! Get %d for the price of 1. You save $%.2f. ($%.2f total saved!)", quantityOffered, float64(discountCents)/100, float64(newBalance)/100)
		case "trial":
			resp.Message = fmt.Sprintf("Free trial added! %s (%s). You save $%.2f. ($%.2f total saved!)", trialProductName, trialSize, float64(discountCents)/100, float64(newBalance)/100)
		case "fully_free":
			// Penny types this line (PANEL-C C): the shopper hears the window
			// the moment they accept. penny_line is set for fully_free only,
			// so every other accept still types "Nice swap!".
			resp.Message = fullyFreeAcceptMessage(fullyFreeReservationTTL)
			resp.PennyLine = resp.Message
		default:
			resp.Message = fmt.Sprintf("Swapped! You save $%.2f. ($%.2f total saved!)", float64(discountCents)/100, float64(newBalance)/100)
		}
		if req.SwapItemID > 0 {
			if item, err := getItemByID(s.db, req.SwapItemID, session.UserID); err == nil {
				resp.Updated = []ListItem{item}
			}
		}
	} else {
		// decline_swap
		declineWhyTapped := 0
		if req.WhyTapped {
			declineWhyTapped = 1
		}
		s.db.Exec("INSERT INTO swap_events (user_id, deal_id, item_id, action, decline_reason, time_to_action_ms, why_tapped) VALUES (?, ?, ?, 'declined', ?, ?, ?)",
			session.UserID, req.SwapDealID, req.SwapItemID, req.DeclineReason, req.TimeToActionMs, declineWhyTapped)
		s.db.Exec(`INSERT INTO swap_suppressions (user_id, deal_id, decline_count) VALUES (?, ?, 1)
			ON CONFLICT(user_id, deal_id) DO UPDATE SET decline_count = swap_suppressions.decline_count + 1`,
			session.UserID, req.SwapDealID)

		safeGo("recordSignal", func() {
			s.recordSignal(session.UserID, "swap_declined", "", req.DeclineReason, map[string]interface{}{
				"deal_id": req.SwapDealID, "reason": req.DeclineReason,
			})
		})

		resp.Action = "swap_declined"
		resp.Message = "No problem, keeping your original choice."
	}

	writeJSON(w, http.StatusCreated, resp)
	s.goBroadcastListUpdate(getUserHouseholdID(s.db, session.UserID), session.UserID)
}

// handleReceiptScan processes receipt photo scanning and cross-references against the list.
//
// tripID names the trip the receipt proves (build requirement 5). 0 means the
// household's current trip, snapshotted now. A trip outside the caller's
// household is refused before anything runs. One upload per image: a replay
// returns the receipt already stored, and spends no scan slot.
func (s *Server) handleReceiptScan(w http.ResponseWriter, session Session, images []string, tripID int) {
	if s.config.AnthropicAPIKey == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "AI parsing not configured"})
		return
	}

	// A negative trip id is malformed. A trip id the caller cannot use (a
	// stale one kept on the device) falls back to the current trip rather
	// than refusing the receipt (Fable re-check item 3).
	if tripID < 0 {
		writeBadRequest(w, "Invalid trip")
		return
	}
	if tripID != 0 && !tripVisibleTo(s.db, tripID, session.UserID) {
		tripID = 0
	}

	// One upload per image, by its decoded bytes (Gemini re-check item 1):
	// an image that is not canonical base64 is refused, the same photo twice
	// in one request counts once, and a photo already stored for this user or
	// household, alone or among others, answers with the stored receipt.
	imageHashes, uniqueImages, err := receiptImageHashes(images)
	if err != nil {
		writeBadRequest(w, "That photo couldn't be read. Try taking it again.")
		return
	}
	images = uniqueImages
	imageHash := receiptSetHash(imageHashes)
	householdID := getUserHouseholdID(s.db, session.UserID)
	imageKeys := receiptImageOwnerKeys(session.UserID, householdID)

	if s.writeExistingReceipt(w, session.UserID, imageHash, householdID, imageKeys, imageHashes) {
		return
	}

	// Every new receipt names a trip. If the trip cannot be saved, nothing
	// is scanned. The household's swaps still on the list are snapshotted
	// now; a valid trip id from the device is kept as the receipt's trip
	// (Gemini item 3), and the receipt can prove any open acceptance on the
	// scanner's visible trips (claimableSwaps).
	snap, err := currentTripFor(s.db, session.UserID)
	if err != nil || snap == 0 {
		log.Printf("[receipt] trip for user %s unavailable: %v", session.UserID, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Couldn't read the receipt. Try again?"})
		return
	}
	if tripID == 0 {
		tripID = snap
	}

	// Rate limit: receipt slots (3/day, 10/week) and verdict attempts
	// (10/day, 20/week). A provider-side receipt_unverified gives its slot
	// back below.
	slot, blocked := reserveReceiptSlot(session.UserID)
	if blocked {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "You've reached the receipt scanning limit. Try again tomorrow."})
		return
	}

	// Record the receipt's arrival before parsing (release review #4): from
	// now until it is read, expiry cannot take a hold this receipt arrived in
	// time for. Every return below ends the protection, except the hand-off to
	// the async reader, which ends it when the read finishes.
	uploadID := s.beginReceiptUpload(session.UserID)
	handedOff := false
	defer func() {
		if !handedOff {
			s.endReceiptUpload(uploadID)
		}
	}()

	// Pre-check: image dimension heuristics for AI-generated images
	for _, img := range images {
		if flags := checkImageDimensions(img); len(flags) > 0 {
			log.Printf("[receipt-fraud] Image dimension flags for user %s: %v", session.UserID, flags)
			// Don't reject outright — just log. Claude's visual analysis is more reliable.
			// But if the image is a perfect square (strong AI signal), add extra scrutiny.
		}
	}

	// Load current unchecked list items
	hhIDs, _ := getHouseholdUserIDs(s.db, session.UserID)
	whereClause, whereArgs := householdItemsWhereClause(s.db, session.UserID, hhIDs)
	rows, err := s.db.Query(
		"SELECT "+listItemColumns+" FROM "+listItemJoins+" WHERE li."+whereClause+" AND li.checked = 0 ORDER BY li.name",
		whereArgs...,
	)
	var currentItems []ListItem
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			item, err := scanListItem(rows)
			if err == nil {
				currentItems = append(currentItems, item)
			}
		}
	}

	// Parse receipt
	receiptParser := s.parseReceipt
	if receiptParser == nil {
		receiptParser = parseReceiptWithClaude
	}
	matchedNames, err := receiptParser(s.config.AnthropicAPIKey, images, currentItems)
	if err != nil {
		if err.Error() == "receipt_forgery_detected" {
			log.Printf("[receipt-fraud] BLOCKED receipt from user %s — AI forgery detected", session.UserID)
			writeJSON(w, http.StatusOK, ParseResponse{
				Items:   []ListItem{},
				Skipped: []SkippedItem{},
				Action:  "receipt_rejected",
				Message: "Hmm, I couldn't verify this receipt. Please try scanning a clear photo of a physical receipt.",
			})
			return
		}
		// receipt_unverified (no usable verdict from the model that saw the
		// photo) takes the generic failure reply: nothing is checked off and
		// no receipt is recorded, so no swap is verified from it.
		// A failure of the provider or its account, not the image, does not
		// use one of the day's slots; the attempt still counts. A refusal, a
		// content 4xx or an unusable reply keeps the slot (the image can
		// cause each).
		if errors.Is(err, errReceiptUnverified) {
			if receiptFailureIsProviderSide(err) {
				releaseReceiptSlot(session.UserID, slot)
			}
			class := "none" // no provider error: a transport failure or an unusable reply
			var pe *providerError
			if errors.As(err, &pe) {
				class = aiFailureClass(err)
			}
			log.Printf("[receipt] no verdict for user %s (class=%s): %v", session.UserID, class, err)
		} else {
			log.Printf("[receipt] parse error for user %s: %v", session.UserID, err)
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Couldn't read the receipt. Try again?"})
		return
	}

	// Claim the receipt before touching the list. idx_receipts_user_hash_uniq
	// makes storage pick one winner when the same image is sent twice at once
	// (REB-6); a loser checks nothing off, starts no verification, and gets the
	// duplicate answer. RowsAffected is read before LastInsertId, which is
	// stale on a skipped insert.
	// idx_receipts_household_hash_uniq and idx_receipts_trip_hash_uniq do the
	// same across the household and the trip, so two housemates cannot each
	// claim from one photo. arrived_at is when the upload began (ledger).
	receiptID, stored, insertErr := s.storeReceipt(session.UserID, imageHash, len(matchedNames), tripID, householdID, uploadID, imageKeys, imageHashes)
	if insertErr != nil {
		// Nothing was stored, so nothing is checked off or proven: the
		// shopper sends it again, and the failed store does not use one of
		// the day's slots (ChatGPT re-check item 7).
		log.Printf("[receipt] failed to store receipt for user %s: %v", session.UserID, insertErr)
		releaseReceiptSlot(session.UserID, slot)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Couldn't save the receipt. Try again?"})
		return
	}
	if !stored {
		if !s.writeExistingReceipt(w, session.UserID, imageHash, householdID, imageKeys, imageHashes) {
			writeJSON(w, http.StatusOK, ParseResponse{
				Items:   []ListItem{},
				Skipped: []SkippedItem{},
				Action:  "receipt_duplicate",
				Message: "Looks like I've already processed this receipt!",
				TripID:  tripID,
			})
		}
		return
	}

	// Check off matched items
	// The model answers with the labels it was sent, each naming one item, so
	// only those labels match.
	byLabel := map[string]ListItem{}
	for _, e := range receiptPromptEntries(currentItems) {
		byLabel[strings.ToLower(e.Label)] = e.Item
	}
	var checkedItems []ListItem
	done := map[int]bool{}
	for _, matchName := range matchedNames {
		item, ok := byLabel[strings.ToLower(strings.TrimSpace(matchName))]
		if !ok || item.Checked || done[item.ID] {
			continue
		}
		done[item.ID] = true
		s.db.Exec("UPDATE list_items SET checked = 1, checked_by = ?, checked_at = CURRENT_TIMESTAMP, version = version + 1 WHERE id = ? AND checked = 0", session.UserID, item.ID)
		recordModification(s.db, item.ID, session.UserID, "checked", "receipt scan", "app")
		item.Checked = true
		checkedItems = append(checkedItems, item)
	}

	// Enhanced receipt processing (structured extraction + swap verification) — async
	s.db.Exec("UPDATE receipts SET items_matched = ? WHERE id = ?", len(checkedItems), receiptID)
	enhance := s.receiptEnhancer
	if enhance == nil {
		enhance = s.processReceiptEnhanced
	}
	// The reader ends the arrival protection when it finishes.
	handedOff = true
	safeGo("receiptEnhancer", func() {
		defer s.endReceiptUpload(uploadID)
		enhance(session.UserID, receiptID, matchedNames, images)
	})

	resp := ParseResponse{
		Items:     []ListItem{},
		Skipped:   []SkippedItem{},
		Checked:   checkedItems,
		Action:    "receipt_processed",
		ReceiptID: receiptID,
		TripID:    tripID,
	}
	if len(checkedItems) > 0 {
		resp.Message = fmt.Sprintf("Found %d items on your receipt and checked them off!", len(checkedItems))
	} else {
		resp.Message = "I couldn't match any receipt items to your list. You might have already checked them off!"
	}
	writeJSON(w, http.StatusCreated, resp)
	s.goBroadcastListUpdate(getUserHouseholdID(s.db, session.UserID), session.UserID)
}

// writeExistingReceipt answers a replayed receipt with the receipt already
// stored for this photo set or for any one of its images (the caller's own,
// or a housemate's in the caller's current household) and reports whether
// there was one. Nothing is written.
func (s *Server) writeExistingReceipt(w http.ResponseWriter, userID, imageHash string, householdID int64, keys, hashes []string) bool {
	var receiptID, existingTrip, swapsVerified int
	err := s.db.QueryRow(`SELECT id, COALESCE(trip_id, 0), swaps_verified FROM receipts
		WHERE (image_hash = ? AND (user_id = ? OR (household_id IS NOT NULL AND household_id = NULLIF(?, 0))))
		   OR id = NULLIF(?, 0)
		ORDER BY (user_id = ?) DESC, id LIMIT 1`,
		imageHash, userID, householdID, storedReceiptForImages(s.db, keys, hashes), userID).Scan(&receiptID, &existingTrip, &swapsVerified)
	if err != nil {
		return false
	}
	writeJSON(w, http.StatusOK, ParseResponse{
		Items:         []ListItem{},
		Skipped:       []SkippedItem{},
		Action:        "receipt_duplicate",
		Message:       "Looks like I've already processed this receipt!",
		ReceiptID:     receiptID,
		TripID:        existingTrip,
		SwapsVerified: swapsVerified,
	})
	return true
}

// storeReceipt writes the receipt row and claims each of its images, in one
// transaction. stored is false when the photo set or any image is already
// stored for this user or household; nothing is written then.
func (s *Server) storeReceipt(userID, imageHash string, itemsFound, tripID int, householdID int64, uploadID int, keys, hashes []string) (int, bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	// idx_receipts_user_hash_uniq, idx_receipts_household_hash_uniq and
	// idx_receipts_trip_hash_uniq pick one winner for the same photo set;
	// receipt_images does the same per image. arrived_at is when the upload
	// began (ledger).
	var receiptID int
	err = tx.QueryRow(`INSERT INTO receipts (user_id, image_hash, items_found, items_matched, trip_id, household_id, arrived_at)
		VALUES (?, ?, ?, 0, NULLIF(?, 0), NULLIF(?, 0), COALESCE((SELECT arrived_at FROM receipt_uploads WHERE id = ?), NOW()))
		ON CONFLICT DO NOTHING RETURNING id`,
		userID, imageHash, itemsFound, tripID, householdID, uploadID).Scan(&receiptID)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	ok, err := claimReceiptImages(tx, receiptID, keys, hashes)
	if err != nil || !ok {
		return 0, false, err
	}
	return receiptID, true, tx.Commit()
}
