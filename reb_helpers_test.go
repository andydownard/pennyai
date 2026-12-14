package main

import (
	"fmt"
	"testing"
	"time"
)

// seedSwapOffer records that Penny offered dealID on itemID to userID, the
// row checkDealsForItems logs before it returns a swap. accept_swap requires
// such an unresolved offer (REB-1), so every test that accepts a swap seeds one.
func seedSwapOffer(t *testing.T, server *Server, userID string, dealID, itemID int) {
	t.Helper()
	// Bind the offer to the item as it stands now, as checkDealsForItems does.
	var name, brand string
	server.db.QueryRow("SELECT name, COALESCE(brand, '') FROM list_items WHERE id = ?", itemID).Scan(&name, &brand)
	if _, err := server.db.Exec(
		"INSERT INTO swap_events (user_id, deal_id, item_id, action, item_key) VALUES (?, ?, ?, 'offered', ?)",
		userID, dealID, itemID, offerItemKey(name, brand),
	); err != nil {
		t.Fatalf("seedSwapOffer(%s, deal %d, item %d): %v", userID, dealID, itemID, err)
	}
}

// seedVerifiedReceiptClaim records the server-side proof a fully_free rebate
// needs (REB-5): a scanned receipt owned by userID whose line names the deal's
// product at priceCents, and the verified swap_claims row verifySwapPurchases
// writes for the rebate's accepted swap event. Returns the receipt id.
func seedVerifiedReceiptClaim(t *testing.T, server *Server, userID string, rebateID, priceCents int) int {
	t.Helper()
	var swapEventID, dealID int
	var offerProduct string
	if err := server.db.QueryRow(
		`SELECT sr.swap_event_id, sr.deal_id, bd.offer_product
		 FROM swap_rebates sr JOIN brand_deals bd ON bd.id = sr.deal_id WHERE sr.id = ?`,
		rebateID,
	).Scan(&swapEventID, &dealID, &offerProduct); err != nil {
		t.Fatalf("seedVerifiedReceiptClaim: load rebate %d: %v", rebateID, err)
	}
	var receiptID int
	if err := server.db.QueryRow(
		"INSERT INTO receipts (user_id, image_hash) VALUES (?, ?) RETURNING id",
		userID, fmt.Sprintf("seed-%s-%d-%d", userID, rebateID, priceCents),
	).Scan(&receiptID); err != nil {
		t.Fatalf("seedVerifiedReceiptClaim: insert receipt: %v", err)
	}
	var lineID int
	if err := server.db.QueryRow(
		`INSERT INTO receipt_line_items (receipt_id, raw_text, price_cents, matched_name, confidence)
		 VALUES (?, ?, ?, ?, 'high') RETURNING id`,
		receiptID, offerProduct, priceCents, offerProduct,
	).Scan(&lineID); err != nil {
		t.Fatalf("seedVerifiedReceiptClaim: insert line item: %v", err)
	}
	// The claim names its own line: settlement prices the rebate from it
	// alone (ProvenLine).
	if _, err := server.db.Exec(
		`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at, payout_held_until, line_item_id, line_proof)
		 VALUES (?, ?, ?, ?, 'verified', CURRENT_TIMESTAMP, ?, ?, 1)`,
		receiptID, swapEventID, dealID, userID,
		time.Now().Add(30*24*time.Hour).UTC().Format("2006-01-02 15:04:05"), lineID,
	); err != nil {
		t.Fatalf("seedVerifiedReceiptClaim: insert swap claim: %v", err)
	}
	return receiptID
}
