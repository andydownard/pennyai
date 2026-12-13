package main

import "testing"

// Gemini #6: a released swap rebate goes back to the deal's budget as well as
// the brand's funds; the $1.50 fee stays spent.
func TestLedger_ReleasedSwapHoldReturnsDealBudget(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "budgetback@ml.com", 5000)
	dealID := mlSkuDeal(t, server, brandID, 200, 1000)
	s := reb10Shoppers(t, server, dealID, 2)
	reb10Accept(server, dealID, s[0])
	if m := reb10Deal(t, server, dealID); m.spent != 350 {
		t.Fatalf("after accept: spent %d, want 350", m.spent)
	}
	// Expiry: the whole 200 comes back; the 150 fee stays spent.
	server.db.Exec("UPDATE brand_transactions SET hold_expires_at = NOW() - INTERVAL '1 minute' WHERE type = 'rebate_hold'")
	if n := server.releaseExpiredLedgerHolds(0); n != 1 {
		t.Fatalf("released %d, want 1", n)
	}
	server.releaseExpiredLedgerHolds(0) // once only
	if m := reb10Deal(t, server, dealID); m.spent != 150 {
		t.Errorf("after expiry: spent %d, want 150 (the fee)", m.spent)
	}
	mlAssertBalanced(t, server, brandID)

	// Proof: the full cap is paid, nothing is released, budget keeps it.
	reb10Accept(server, dealID, s[1])
	ev := mlEventID(t, server, dealID, s[1].id)
	mlProve(t, server, s[1].id, dealID, ev)
	server.onSwapPurchaseProven(s[1].id, ev)
	if m := reb10Deal(t, server, dealID); m.spent != 500 {
		t.Errorf("after a proven accept: spent %d, want 500 (150 + 350)", m.spent)
	}
	mlAssertBalanced(t, server, brandID)
}

// A fully_free release returns only the rebate reservation; its own release
// path does it, and the ledger release does not return it twice.
func TestLedger_FullyFreeReleaseNotDoubleReturned(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "ffback@ml.com", 5000)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 1300)
	server.db.Exec("UPDATE brand_deals SET brand_user_id = ? WHERE id = ?", brandID, dealID)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	reb10Accept(server, dealID, s)
	reb10Expire(t, server, reb10RebateID(t, server, dealID, s.id))
	server.db.Exec("UPDATE brand_transactions SET hold_expires_at = NOW() - INTERVAL '1 minute' WHERE type = 'rebate_hold'")
	server.releaseExpiredFullyFreeReservations(0)
	server.releaseExpiredLedgerHolds(0)
	if m := reb10Deal(t, server, dealID); m.spent != 150 || m.reserved != 0 {
		t.Errorf("after expiry: spent %d reserved %d, want 150 and 0", m.spent, m.reserved)
	}
	mlAssertBalanced(t, server, brandID)
}
