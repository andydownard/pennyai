package main

import "testing"

// A trip id kept on the device is replaced by a newer trip, so swaps
// accepted since can still be proven.
func TestReceiptScan_StaleDeviceTripUsesTheNewerTrip(t *testing.T) {
	f := newReceiptFixture(t)
	enhanced := stubReceiptScan(f)
	f.accept(t, f.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0))
	old, _ := currentTripFor(f.server.db, f.userID)
	newEvent := f.accept(t, f.userID, f.deal(t, "Hellmanns", "Light Mayo", "", "sku_swap", 0))

	out := scanTripReceipt(f, "img-stale-trip", old)
	if out["_code"] != float64(201) {
		t.Fatalf("scan = %v", out)
	}
	tripID := int(out["trip_id"].(float64))
	if tripID <= old {
		t.Fatalf("scan used trip %d, want one newer than %d", tripID, old)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM trip_swaps WHERE trip_id = ? AND swap_event_id = ?", tripID, newEvent); n != 1 {
		t.Fatal("the new acceptance is not in the trip the receipt names")
	}
	<-enhanced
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

// PR 160 review: a claim refused again and again counts its attempts and
// goes behind newer work, which still settles.
func TestSettle_RefusedClaimCountsAttemptsAndYieldsToNewerWork(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "fully_free", 1000)
	f.server.db.Exec("UPDATE brand_deals SET total_budget_cents = 200, budget_reserved_cents = 100 WHERE id = ?", dealID)
	eventID := f.accept(t, f.userID, dealID)
	rebateID := f.pendingRebate(t, f.userID, eventID, dealID)
	f.server.db.Exec("UPDATE swap_rebates SET reserved_cents = 100, reserved_until = NOW() + INTERVAL '1 hour' WHERE id = ?", rebateID)
	receiptID := f.receipt(t, "", todayUTC())
	f.line(t, receiptID, "OATLY OAT MILK", 400)
	f.server.verifySwapPurchases(f.userID, receiptID)
	f.server.settleUnsettledClaims("")
	if n := f.count(t, "SELECT settle_attempts FROM swap_claims WHERE swap_event_id = ?", eventID); n < 2 {
		t.Fatalf("settle_attempts = %d after two refusals, want >= 2", n)
	}

	other := f.deal(t, "Hellmanns", "Light Mayo", "", "fully_free", 1000)
	otherEvent := f.accept(t, f.userID, other)
	otherRebate := f.pendingRebate(t, f.userID, otherEvent, other)
	r2 := f.receipt(t, "", todayUTC())
	l2 := f.line(t, r2, "HELLMANNS LIGHT MAYO", 300)
	if _, err := f.server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at, line_item_id, needs_settle)
		VALUES (?, ?, ?, ?, 'verified', NOW(), ?, 1)`, r2, otherEvent, other, f.userID, l2); err != nil {
		t.Fatalf("insert claim: %v", err)
	}
	f.server.settleUnsettledClaims("")
	if s, a := f.rebate(t, otherRebate); s != "verified" || a != 300 {
		t.Fatalf("newer rebate = %s/%d, want verified/300", s, a)
	}
	if s, _ := f.rebate(t, rebateID); s != "pending_purchase" {
		t.Fatalf("refused rebate = %s, want pending_purchase", s)
	}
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
	f.server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at, line_item_id, needs_settle)
		VALUES (?, ?, ?, ?, 'verified', NOW(), ?, 1)`, receiptID, eventID, dealID, f.userID, lineID)
	f.server.settleUnsettledClaims("")
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND needs_settle = 1 AND settled_at IS NULL", eventID); n != 1 {
		t.Fatal("a claim with no proof was stamped settled")
	}
	if got := f.spent(t, dealID); got != 0 {
		t.Fatalf("spent = %d without proof", got)
	}
}
