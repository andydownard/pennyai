package main

import (
	"fmt"
	"testing"
	"time"
)

// PR 160 Gemini re-check, items 2 to 6 (item 1 and the matcher cases of
// item 4 are in receipt_rereview_test.go and receipt_trips_test.go).

// 2. A fully_free accept records the item it added; clearing that item puts
// the acceptance in a trip even when the trigger item is gone.
func TestAccept_FullyFreeRecordsAddedItemAndItsClearSnapshots(t *testing.T) {
	server := newTestServer(t)
	dealID, _, cookies := acceptedFullyFreeRebate(t, server, 500, 50000)
	var eventID, addedID int
	if err := server.db.QueryRow(`SELECT id, COALESCE(added_item_id, 0) FROM swap_events WHERE deal_id = ? AND action = 'accepted'`, dealID).
		Scan(&eventID, &addedID); err != nil || addedID == 0 {
		t.Fatalf("accept did not record the added item: id %d, %v", addedID, err)
	}
	var name string
	if err := server.db.QueryRow("SELECT name FROM list_items WHERE id = ?", addedID).Scan(&name); err != nil || name != "Acme Organic Milk" {
		t.Fatalf("added item %d = %q, %v; want the free product", addedID, name, err)
	}
	// The trigger item leaves the list on its own; the free item is checked
	// and cleared.
	server.db.Exec("DELETE FROM list_items WHERE id = 1")
	server.db.Exec("UPDATE list_items SET checked = 1 WHERE id = ?", addedID)
	rr := doRequest(server.handleListClear, "POST", "/api/list/clear", nil, cookies)
	if rr.Code != 200 {
		t.Fatalf("clear: %d %s", rr.Code, rr.Body.String())
	}
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM trip_swaps WHERE swap_event_id = ?", eventID).Scan(&n)
	if n != 1 {
		t.Fatal("clearing the added free item did not snapshot the acceptance")
	}
}

func TestSnapshotTripTx_MatchesAddedItem(t *testing.T) {
	f := newReceiptFixture(t)
	trigger := f.item(t, f.userID, "Milk", false)
	added := f.item(t, f.userID, "Oatly Oat Milk", true)
	eventID := f.acceptOn(t, f.userID, f.deal(t, "Oatly", "Oat Milk", "", "trial", 0), trigger)
	f.server.db.Exec("UPDATE swap_events SET added_item_id = ? WHERE id = ?", added, eventID)
	tx, _ := f.server.db.Begin()
	tripID, err := snapshotTripTx(tx, f.userID, []int{added})
	if err != nil || tripID == 0 {
		tx.Rollback()
		t.Fatalf("snapshotTripTx(added item) = %d, %v", tripID, err)
	}
	tx.Commit()
	if n := f.count(t, "SELECT COUNT(*) FROM trip_swaps WHERE trip_id = ? AND swap_event_id = ?", tripID, eventID); n != 1 {
		t.Fatal("acceptance not snapshotted by its added item")
	}
}

// 3. A valid trip id from the device is kept, and the receipt proves open
// acceptances on any of the scanner's trips: clearing twice strands nothing.
func TestReceiptScan_KeepsDeviceTripAndProvesEarlierTrips(t *testing.T) {
	f := newReceiptFixture(t)
	enhanced := stubReceiptScan(f)
	first := f.accept(t, f.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0))
	doRequest(f.server.handleListClear, "POST", "/api/list/clear", nil, f.cookies) // trip A
	second := f.accept(t, f.userID, f.deal(t, "Hellmanns", "Light Mayo", "", "sku_swap", 0))
	rr := doRequest(f.server.handleListClear, "POST", "/api/list/clear", nil, f.cookies) // trip B
	tripB := int(parseJSON(rr)["trip_id"].(float64))
	// A newer swap still on the list is snapshotted at scan time.
	third := f.acceptOn(t, f.userID, f.deal(t, "Siete", "Tortilla Chips", "", "sku_swap", 0), f.item(t, f.userID, "Chips", false))

	out := scanTripReceipt(f, "img-two-clears", tripB)
	if out["_code"] != float64(201) || out["trip_id"] != float64(tripB) {
		t.Fatalf("scan = %v, want the device's trip %d kept", out, tripB)
	}
	receiptID := <-enhanced
	f.server.db.Exec("UPDATE receipts SET transaction_date = ? WHERE id = ?", todayUTC(), receiptID)
	f.line(t, receiptID, "OATLY OAT MILK", 400)
	f.line(t, receiptID, "HELLMANNS LIGHT MAYO", 500)
	f.line(t, receiptID, "SIETE TORTILLA CHIPS", 300)
	if n := f.server.verifySwapPurchases(f.userID, receiptID); n != 3 {
		t.Fatalf("verified %d, want all 3 (both cleared trips and the newer snapshot)", n)
	}
	for _, ev := range []int{first, second, third} {
		if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND status = 'verified'", ev); n != 1 {
			t.Fatalf("acceptance %d not proven", ev)
		}
	}
}

func TestClaimableSwaps_OnlyAcceptancesBeforeArrivalAndOpen(t *testing.T) {
	f := newReceiptFixture(t)
	early := f.accept(t, f.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0))
	expired := f.accept(t, f.userID, f.deal(t, "Siete", "Tortilla Chips", "", "sku_swap", 0))
	tripID, _ := currentTripFor(f.server.db, f.userID)
	f.server.db.Exec("UPDATE trip_swaps SET deadline = NOW() - INTERVAL '3 days' WHERE swap_event_id = ?", expired)
	receiptID := f.tripReceipt(t, tripID, "", todayUTC())
	f.server.db.Exec("UPDATE receipts SET arrived_at = NOW() WHERE id = ?", receiptID)
	late := f.accept(t, f.userID, f.deal(t, "Hellmanns", "Light Mayo", "", "sku_swap", 0))
	f.server.db.Exec("UPDATE swap_events SET created_at = NOW() + INTERVAL '1 hour' WHERE id = ?", late)
	currentTripFor(f.server.db, f.userID)
	f.server.db.Exec("UPDATE trip_swaps SET accepted_at = NOW() + INTERVAL '1 hour' WHERE swap_event_id = ?", late)

	swaps, err := claimableSwaps(f.server.db, receiptID, f.userID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[int]bool{}
	for _, s := range swaps {
		got[s.EventID] = true
	}
	if !got[early] || got[expired] || got[late] {
		t.Fatalf("claimable = %v; want only %d (not expired %d, not accepted after arrival %d)", got, early, expired, late)
	}
}

// 4. A review label never feeds the shared abbreviation table.
func TestReceiptConfirm_ReviewLabelSkipsAbbreviations(t *testing.T) {
	f := newReceiptFixture(t)
	f.accept(t, f.userID, f.deal(t, "Hellmanns", "Light Mayo", "", "sku_swap", 0))
	receiptID := f.receipt(t, "Kroger", todayUTC())
	lineID := f.line(t, receiptID, "HELLMANNS LT MAYO", 549)
	f.server.verifySwapPurchases(f.userID, receiptID) // flags the line for review
	f.confirm(t, receiptID, lineID, true)
	if n := f.count(t, "SELECT COUNT(*) FROM retailer_abbreviations WHERE abbreviation = 'HELLMANNS LT MAYO'"); n != 0 {
		t.Fatal("a review label was written to retailer_abbreviations")
	}
}

// 5. A shopper always keeps their own acceptances, whatever household they
// join or leave; a housemate's still needs the shared household.
func TestOwnAcceptancesSurviveHouseholdChanges(t *testing.T) {
	f := newReceiptFixture(t)
	mate := f.withUser(t)
	f.household(t, f.userID, mate.userID)
	mine := f.accept(t, f.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0))
	theirs := f.accept(t, mate.userID, f.deal(t, "Hellmanns", "Light Mayo", "", "sku_swap", 0))
	tripID, _ := currentTripFor(f.server.db, f.userID)
	f.leave(t, f.userID)
	other := f.withUser(t)
	f.household(t, f.userID, other.userID) // joins another household

	if !tripVisibleTo(f.server.db, tripID, f.userID) {
		t.Fatal("the shopper lost sight of a trip holding their own acceptance")
	}
	receiptID := f.tripReceipt(t, tripID, "", todayUTC())
	f.line(t, receiptID, "OATLY OAT MILK", 400)
	f.line(t, receiptID, "HELLMANNS LIGHT MAYO", 500)
	f.server.verifySwapPurchases(f.userID, receiptID)
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND status = 'verified'", mine); n != 1 {
		t.Fatal("the shopper could not prove their own acceptance after changing household")
	}
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ?", theirs); n != 0 {
		t.Fatal("a former housemate's acceptance was claimed")
	}
	held := time.Now().Add(30 * 24 * time.Hour).UTC().Format("2006-01-02 15:04:05")
	lineID := f.line(t, receiptID, "HELLMANNS LIGHT MAYO", 500)
	if n, err := f.server.recordVerifiedClaim(receiptID, theirs, 0, mate.userID, held, lineID); err != nil || n != 0 {
		t.Fatalf("recordVerifiedClaim for a former housemate = %d, %v; want 0", n, err)
	}
}

// 6. A line waiting in review on an on-time receipt protects the hold until
// a day past the deadline.
func TestHoldProtected_ByPendingReviewLine(t *testing.T) {
	f := newReceiptFixture(t)
	eventID := f.accept(t, f.userID, f.deal(t, "Hellmanns", "Light Mayo", "", "sku_swap", 0))
	receiptID := f.receipt(t, "", todayUTC())
	lineID := f.line(t, receiptID, "HELLMANNS LT MAYO", 549)
	f.server.db.Exec("UPDATE receipt_line_items SET review_swap_event_id = ? WHERE id = ?", eventID, lineID)
	f.server.db.Exec("UPDATE receipts SET arrived_at = NOW() - INTERVAL '2 hours' WHERE id = ?", receiptID)

	protected := func(deadline string) bool {
		var ok bool
		if err := f.server.db.QueryRow("SELECT " + holdProtectedSQL(fmt.Sprint(eventID), deadline)).Scan(&ok); err != nil {
			t.Fatalf("holdProtectedSQL: %v", err)
		}
		return ok
	}
	if !protected("NOW() - INTERVAL '1 hour'") {
		t.Fatal("an on-time receipt waiting in review did not protect the hold just after the deadline")
	}
	if protected("NOW() - INTERVAL '25 hours'") {
		t.Fatal("review protection outlived a day past the deadline")
	}
	f.server.db.Exec("UPDATE receipts SET arrived_at = NOW() WHERE id = ?", receiptID)
	if protected("NOW() - INTERVAL '1 hour'") {
		t.Fatal("a receipt that arrived after the deadline protected the hold")
	}
	f.server.db.Exec("UPDATE receipts SET arrived_at = NOW() - INTERVAL '2 hours' WHERE id = ?", receiptID)
	f.server.db.Exec("UPDATE receipt_line_items SET confidence = 'rejected' WHERE id = ?", lineID)
	if protected("NOW() - INTERVAL '1 hour'") {
		t.Fatal("a rejected review line protected the hold")
	}
}
