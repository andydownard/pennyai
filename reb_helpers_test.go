package main

import "testing"

// seedSwapOffer records that Penny offered dealID on itemID to userID, the
// row checkDealsForItems logs before it returns a swap. accept_swap requires
// such an unresolved offer (REB-1), so every test that accepts a swap seeds one.
func seedSwapOffer(t *testing.T, server *Server, userID string, dealID, itemID int) {
	t.Helper()
	if _, err := server.db.Exec(
		"INSERT INTO swap_events (user_id, deal_id, item_id, action) VALUES (?, ?, ?, 'offered')",
		userID, dealID, itemID,
	); err != nil {
		t.Fatalf("seedSwapOffer(%s, deal %d, item %d): %v", userID, dealID, itemID, err)
	}
}
