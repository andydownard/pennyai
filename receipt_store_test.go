package main

import (
	"net/http"
	"testing"
)

// Owner decision 2026-12-13: a trip records the household's Store Mode
// store; with none chosen, the store check is skipped for that trip.
func TestTripSnapshot_RecordsStoreModeStoreAndChecksIt(t *testing.T) {
	f := newReceiptFixture(t)
	mate := f.withUser(t)
	f.household(t, f.userID, mate.userID)
	rr := doRequest(f.server.handleHouseholdStore, "PUT", "/api/household/store", map[string]interface{}{"store_name": "Kroger"}, f.cookies)
	if rr.Code != http.StatusOK {
		t.Fatalf("choose store: %d %s", rr.Code, rr.Body.String())
	}
	eventID := f.accept(t, f.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0))
	tripID, err := currentTripFor(f.server.db, f.userID)
	if err != nil || tripID == 0 {
		t.Fatalf("currentTripFor = %d, %v", tripID, err)
	}
	var store string
	f.server.db.QueryRow("SELECT store_name FROM trips WHERE id = ?", tripID).Scan(&store)
	if store != "Kroger" {
		t.Fatalf("trip store = %q, want Kroger", store)
	}

	// A receipt from another store proves nothing; one from Kroger does.
	other := f.tripReceipt(t, tripID, "Safeway", todayUTC())
	f.line(t, other, "OATLY OAT MILK", 400)
	if n := f.server.verifySwapPurchases(f.userID, other); n != 0 {
		t.Fatalf("a Safeway receipt proved a Kroger trip's swap (%d)", n)
	}
	kroger := f.tripReceipt(t, tripID, "KROGER #412", todayUTC())
	f.line(t, kroger, "OATLY OAT MILK", 400)
	if n := f.server.verifySwapPurchases(f.userID, kroger); n != 1 {
		t.Fatalf("the Kroger receipt verified %d, want 1", n)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND status = 'verified'", eventID); n != 1 {
		t.Fatal("no claim from the right store")
	}
}

func TestTripSnapshot_NoOrStaleStoreSkipsTheCheck(t *testing.T) {
	f := newReceiptFixture(t)
	mate := f.withUser(t)
	hh := f.household(t, f.userID, mate.userID)
	f.accept(t, f.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0))
	first, _ := currentTripFor(f.server.db, f.userID)
	var store string
	f.server.db.QueryRow("SELECT store_name FROM trips WHERE id = ?", first).Scan(&store)
	if store != "" {
		t.Fatalf("no store chosen, trip store = %q", store)
	}

	// A choice made days ago says nothing about today's trip.
	f.server.db.Exec("UPDATE households SET store_name = 'Kroger', store_set_at = NOW() - INTERVAL '3 days' WHERE id = ?", hh)
	f.accept(t, f.userID, f.deal(t, "Hellmanns", "Light Mayo", "", "sku_swap", 0))
	second, _ := currentTripFor(f.server.db, f.userID)
	f.server.db.QueryRow("SELECT store_name FROM trips WHERE id = ?", second).Scan(&store)
	if second == first || store != "" {
		t.Fatalf("stale store choice: trip %d store %q, want a new trip with no store", second, store)
	}
	if name, id := tripStore(f.server.db, 0); name != "" || id != 0 {
		t.Fatal("a user with no household got a store")
	}
}
