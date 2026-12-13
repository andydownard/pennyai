package main

import "testing"

// A trip id kept on the device stays the receipt's trip (Gemini re-check
// item 3); a swap accepted since is snapshotted into a newer trip and the
// receipt can still prove it.
func TestReceiptScan_StaleDeviceTripIsKeptAndNewerSwapsStayProvable(t *testing.T) {
	f := newReceiptFixture(t)
	enhanced := stubReceiptScan(f)
	f.accept(t, f.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0))
	old, _ := currentTripFor(f.server.db, f.userID)
	newEvent := f.accept(t, f.userID, f.deal(t, "Hellmanns", "Light Mayo", "", "sku_swap", 0))

	out := scanTripReceipt(f, "img-stale-trip", old)
	if out["_code"] != float64(201) || out["trip_id"] != float64(old) {
		t.Fatalf("scan = %v, want the device's trip %d kept", out, old)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM trip_swaps WHERE swap_event_id = ?", newEvent); n != 1 {
		t.Fatal("the new acceptance was not snapshotted at scan time")
	}
	receiptID := <-enhanced
	f.server.db.Exec("UPDATE receipts SET transaction_date = ? WHERE id = ?", todayUTC(), receiptID)
	f.line(t, receiptID, "HELLMANNS LIGHT MAYO", 500)
	if n := f.server.verifySwapPurchases(f.userID, receiptID); n != 1 {
		t.Fatalf("verified %d, want the newer acceptance proven", n)
	}
}

// A device trip that is still the newest is kept.
func TestReceiptScan_CurrentDeviceTripIsKept(t *testing.T) {
	f := newReceiptFixture(t)
	enhanced := stubReceiptScan(f)
	f.accept(t, f.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0))
	tripID, _ := currentTripFor(f.server.db, f.userID)
	out := scanTripReceipt(f, "img-current-trip", tripID)
	if out["_code"] != float64(201) || out["trip_id"] != float64(tripID) {
		t.Fatalf("scan = %v, want trip %d", out, tripID)
	}
	<-enhanced
}

// Release review: no proof (the claim's line cannot price it right now) is
// not terminal; the claim stays work and is never stamped settled.
func TestSettle_NoProofIsNotSettled(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "fully_free", 1000)
	eventID := f.accept(t, f.userID, dealID)
	f.pendingRebate(t, f.userID, eventID, dealID)
	receiptID := f.receipt(t, "", todayUTC())
	// A claim whose line carries no price: settlement finds no proof.
	lineID := f.line(t, receiptID, "OATLY OAT MILK", 0)
	f.server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at, line_item_id, line_proof)
		VALUES (?, ?, ?, ?, 'verified', NOW(), ?, 1)`, receiptID, eventID, dealID, f.userID, lineID)
	f.server.retryProvenSettlements()
	if n := f.count(t, "SELECT COUNT(*) FROM swap_rebates WHERE swap_event_id = ? AND status = 'pending_purchase'", eventID); n != 1 {
		t.Fatal("a rebate without proof left pending_purchase")
	}
	if got := f.spent(t, dealID); got != 0 {
		t.Fatalf("spent = %d without proof", got)
	}
}
