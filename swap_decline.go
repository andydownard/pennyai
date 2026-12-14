package main

import (
	"database/sql"
	"errors"
	"net/http"
)

// declineReasons is every reason a decline may carry: none (all the app
// sends) or one of the fixed set in LEARNING_LOOPS_STRATEGY.md. Free text is
// refused, because the reasons reach the brand's deal optimizer.
var declineReasons = map[string]bool{
	"": true, "price": true, "brand_loyal": true, "dietary": true, "tried_before": true, "other": true,
}

// handleSwapDecline records a shopper's "No thanks" to a swap. Like accept
// (REB-1), it needs a live offer: Penny offered this deal on this item, at the
// item's current revision, to this shopper, and it was not declined since. So
// nobody writes a decline into a deal they were not shown, and one offer is
// declined once: a repeat answers 400 and writes nothing. The app ignores the
// answer (it drops the card first).
func (s *Server) handleSwapDecline(w http.ResponseWriter, req ParseAndAddRequest, session Session) {
	if !declineReasons[req.DeclineReason] {
		writeBadRequest(w, "Unknown decline reason")
		return
	}

	tx, err := s.db.Begin()
	if err != nil {
		dbError(w, err, "Failed to process swap")
		return
	}
	defer tx.Rollback()
	// The accept's lock order: the household's users rows first. Two declines
	// of one offer run one at a time, and the second sees the first.
	if err := lockHouseholdUsers(tx, session.UserID); err != nil {
		dbError(w, err, "Failed to process swap")
		return
	}
	if refuseDeletedAccount(w, tx, session.UserID) {
		return
	}
	var itemName, itemBrand string
	if err := tx.QueryRow(householdItemSQL, session.UserID, req.SwapItemID).Scan(&itemName, &itemBrand); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeBadRequest(w, "Deal no longer available")
			return
		}
		dbError(w, err, "Failed to process swap")
		return
	}
	live, err := hasLiveOffer(tx, session.UserID, req.SwapDealID, req.SwapItemID, offerItemKey(itemName, itemBrand))
	if err != nil {
		dbError(w, err, "Failed to process swap")
		return
	}
	if !live {
		writeBadRequest(w, "Deal no longer available")
		return
	}

	whyTapped := 0
	if req.WhyTapped {
		whyTapped = 1
	}
	if _, err := tx.Exec("INSERT INTO swap_events (user_id, deal_id, item_id, action, decline_reason, time_to_action_ms, why_tapped) VALUES (?, ?, ?, 'declined', ?, ?, ?)",
		session.UserID, req.SwapDealID, req.SwapItemID, req.DeclineReason, req.TimeToActionMs, whyTapped); err != nil {
		dbError(w, err, "Failed to process swap")
		return
	}
	if _, err := tx.Exec(`INSERT INTO swap_suppressions (user_id, deal_id, decline_count) VALUES (?, ?, 1)
		ON CONFLICT(user_id, deal_id) DO UPDATE SET decline_count = swap_suppressions.decline_count + 1`,
		session.UserID, req.SwapDealID); err != nil {
		dbError(w, err, "Failed to process swap")
		return
	}
	if err := tx.Commit(); err != nil {
		dbError(w, err, "Failed to process swap")
		return
	}

	safeGo("recordSignal", func() {
		s.recordSignal(session.UserID, "swap_declined", "", req.DeclineReason, map[string]interface{}{
			"deal_id": req.SwapDealID, "reason": req.DeclineReason,
		})
	})
	writeJSON(w, http.StatusCreated, ParseResponse{
		Items:   []ListItem{},
		Skipped: []SkippedItem{},
		Action:  "swap_declined",
		Message: "No problem, keeping your original choice.",
	})
	s.goBroadcastListUpdate(getUserHouseholdID(s.db, session.UserID), session.UserID)
}
