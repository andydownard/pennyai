package main

import (
	"fmt"
	"net/http"
	"testing"
)

// Edge cases of durable trips, proof and settlement (PR 160).

// The saved-list overwrite clears through clearListSavingTrip: the swaps on
// the items it removes are saved in a trip, in the same transaction.
func TestSavedListOverwrite_SavesTheTripOfTheRemovedItems(t *testing.T) {
	f := newReceiptFixture(t)
	eventID := f.accept(t, f.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0))
	var savedID int
	if err := f.server.db.QueryRow("INSERT INTO saved_lists (user_id, name) VALUES (?, 'Weekly') RETURNING id", f.userID).Scan(&savedID); err != nil {
		t.Fatalf("insert saved list: %v", err)
	}
	f.server.db.Exec("INSERT INTO saved_list_items (saved_list_id, name, department, quantity) VALUES (?, 'Bread', 'Bakery & Deli', 1)", savedID)

	rr := doRequest(func(w http.ResponseWriter, r *http.Request) { f.server.handleSavedListLoad(w, r, savedID) },
		"POST", fmt.Sprintf("/api/saved-lists/%d/load?mode=overwrite", savedID), nil, f.cookies)
	if rr.Code >= 300 {
		t.Fatalf("overwrite load: %d %s", rr.Code, rr.Body.String())
	}
	if n := f.count(t, "SELECT COUNT(*) FROM trip_swaps WHERE swap_event_id = ?", eventID); n != 1 {
		t.Fatalf("acceptance on an overwritten item in %d trips, want 1", n)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM list_items WHERE user_id = ? AND name = 'Bread'", f.userID); n != 1 {
		t.Fatal("saved list items were not loaded")
	}
}

// "Done shopping" saves the trip and returns its id for the receipt.
func TestDoneShopping_ReturnsTheTrip(t *testing.T) {
	f := newReceiptFixture(t)
	f.server.config.AnthropicAPIKey = "test"
	f.server.parseCommand = func(_, _ string, _ []ListItem, _, _ string) (*ParsedCommand, error) {
		return &ParsedCommand{Action: "done_shopping"}, nil
	}
	eventID := f.accept(t, f.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0))
	rr := doRequest(f.server.handleParseAndAdd, "POST", "/api/list/parse", map[string]interface{}{"text": "done shopping"}, f.cookies)
	if rr.Code >= 300 {
		t.Fatalf("done shopping: %d %s", rr.Code, rr.Body.String())
	}
	tripID, _ := parseJSON(rr)["trip_id"].(float64)
	if tripID == 0 {
		t.Fatalf("no trip_id in %s", rr.Body.String())
	}
	if n := f.count(t, "SELECT COUNT(*) FROM trip_swaps WHERE trip_id = ? AND swap_event_id = ?", int(tripID), eventID); n != 1 {
		t.Fatal("the acceptance is not in the returned trip")
	}
}

// A clear limited to the ids the shopper saw snapshots only those items.
func TestListClear_WithIDsSnapshotsOnlyThoseItems(t *testing.T) {
	f := newReceiptFixture(t)
	seen := f.item(t, f.userID, "Oat Milk", true)
	unseen := f.item(t, f.userID, "Mayo", true)
	seenEvent := f.acceptOn(t, f.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0), seen)
	unseenEvent := f.acceptOn(t, f.userID, f.deal(t, "Hellmanns", "Light Mayo", "", "sku_swap", 0), unseen)

	rr := doRequest(f.server.handleListClear, "POST", "/api/list/clear", map[string]interface{}{"ids": []int{seen}}, f.cookies)
	if rr.Code != http.StatusOK {
		t.Fatalf("clear: %d %s", rr.Code, rr.Body.String())
	}
	if n := f.count(t, "SELECT COUNT(*) FROM trip_swaps WHERE swap_event_id = ?", seenEvent); n != 1 {
		t.Fatal("the cleared item's acceptance is not in a trip")
	}
	if n := f.count(t, "SELECT COUNT(*) FROM trip_swaps WHERE swap_event_id = ?", unseenEvent); n != 0 {
		t.Fatal("an item the shopper did not clear was put in the trip")
	}
	// An empty id list clears nothing and saves nothing.
	rr = doRequest(f.server.handleListClear, "POST", "/api/list/clear", map[string]interface{}{"ids": []int{}}, f.cookies)
	if _, has := parseJSON(rr)["trip_id"]; has {
		t.Fatalf("empty clear returned a trip: %s", rr.Body.String())
	}
}

// A housemate's acceptance on an item the scanner clears goes in the trip,
// with the housemate as rebate owner.
func TestListClear_HousemateAcceptanceKeepsItsOwner(t *testing.T) {
	f := newReceiptFixture(t)
	mate := f.withUser(t)
	f.household(t, f.userID, mate.userID)
	eventID := f.accept(t, mate.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0))
	rr := doRequest(f.server.handleListClear, "POST", "/api/list/clear", nil, f.cookies)
	if rr.Code != http.StatusOK {
		t.Fatalf("clear: %d", rr.Code)
	}
	var owner string
	f.server.db.QueryRow("SELECT rebate_user_id FROM trip_swaps WHERE swap_event_id = ?", eventID).Scan(&owner)
	if owner != mate.userID {
		t.Fatalf("rebate owner = %q, want the housemate %q", owner, mate.userID)
	}
}

// A snapshot skips acceptances that are already proven or past their deadline.
func TestSnapshotTripTx_SkipsProvenAndExpiredAcceptances(t *testing.T) {
	f := newReceiptFixture(t)
	provenItem := f.item(t, f.userID, "A", true)
	expiredItem := f.item(t, f.userID, "B", true)
	liveItem := f.item(t, f.userID, "C", true)
	provenDeal := f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0)
	provenEvent := f.acceptOn(t, f.userID, provenDeal, provenItem)
	expiredEvent := f.acceptOn(t, f.userID, f.deal(t, "Hellmanns", "Light Mayo", "", "sku_swap", 0), expiredItem)
	liveEvent := f.acceptOn(t, f.userID, f.deal(t, "Siete", "Tortilla Chips", "", "sku_swap", 0), liveItem)
	receiptID := f.receipt(t, "", todayUTC())
	f.server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at)
		VALUES (?, ?, ?, ?, 'verified', NOW())`, receiptID, provenEvent, provenDeal, f.userID)
	f.server.db.Exec("UPDATE swap_events SET created_at = NOW() - INTERVAL '30 days' WHERE id = ?", expiredEvent)

	tx, err := f.server.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	tripID, err := snapshotTripTx(tx, f.userID, []int{provenItem, expiredItem, liveItem})
	if err != nil || tripID == 0 {
		t.Fatalf("snapshotTripTx = %d, %v", tripID, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM trip_swaps WHERE trip_id = ?", tripID); n != 1 {
		t.Fatalf("trip holds %d acceptances, want only the live one", n)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM trip_swaps WHERE swap_event_id = ?", liveEvent); n != 1 {
		t.Fatal("the live acceptance is missing")
	}
}

func TestSnapshotTripTx_NoItemsSavesNothing(t *testing.T) {
	f := newReceiptFixture(t)
	tx, _ := f.server.db.Begin()
	defer tx.Rollback()
	if id, err := snapshotTripTx(tx, f.userID, nil); err != nil || id != 0 {
		t.Fatalf("snapshotTripTx(nil) = %d, %v; want 0", id, err)
	}
}

// A personal trip stops being usable once its creator is in a household
// that is not the trip's: visibility follows the trip's household.
func TestTripVisibleTo_PersonalAndHouseholdTrips(t *testing.T) {
	f := newReceiptFixture(t)
	f.accept(t, f.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0))
	personal, _ := currentTripFor(f.server.db, f.userID)
	if !tripVisibleTo(f.server.db, personal, f.userID) {
		t.Fatal("creator cannot see their personal trip")
	}
	stranger := f.withUser(t)
	if tripVisibleTo(f.server.db, personal, stranger.userID) {
		t.Fatal("a stranger can see a personal trip")
	}
	mate := f.withUser(t)
	f.household(t, f.userID, mate.userID)
	if tripVisibleTo(f.server.db, personal, mate.userID) {
		t.Fatal("a later housemate can see a trip saved before the household")
	}
	f.accept(t, mate.userID, f.deal(t, "Hellmanns", "Light Mayo", "", "sku_swap", 0))
	shared, _ := currentTripFor(f.server.db, mate.userID)
	if !tripVisibleTo(f.server.db, shared, f.userID) || !tripVisibleTo(f.server.db, shared, mate.userID) {
		t.Fatal("household members cannot both see the household trip")
	}
	if tripVisibleTo(f.server.db, shared, stranger.userID) {
		t.Fatal("a stranger can see a household trip")
	}
}

// Settlement rechecks the proven line before money moves.
func TestProvenLine_StillNames(t *testing.T) {
	cases := []struct {
		p              ProvenLine
		brand, product string
		want           bool
	}{
		{ProvenLine{RawText: "OATLY OAT MILK"}, "Oatly", "Oat Milk", true},
		{ProvenLine{RawText: "OATLY CHOC"}, "Oatly", "Oat Milk", true}, // brand only: the shopper confirmed it at claim time
		{ProvenLine{RawText: "OAT MLK"}, "Oatly", "Oat Milk", true},
		{ProvenLine{RawText: "BANANAS"}, "Oatly", "Oat Milk", false},
		{ProvenLine{RawText: "BANANAS", Confirmed: true}, "Oatly", "Oat Milk", true},
		{ProvenLine{RawText: "ANYTHING"}, "", "", false},
	}
	for _, c := range cases {
		if got := c.p.stillNames(c.brand, c.product); got != c.want {
			t.Errorf("stillNames(%q) = %v, want %v", c.p.RawText, got, c.want)
		}
	}
}

// settleUnsettledClaims with a user settles only that user's work.
func TestSettleUnsettledClaims_ScopedToUser(t *testing.T) {
	f := newReceiptFixture(t)
	other := f.withUser(t)
	mine := f.deal(t, "Oatly", "Oat Milk", "", "fully_free", 1000)
	theirs := f.deal(t, "Siete", "Tortilla Chips", "", "fully_free", 1000)
	myEvent := f.accept(t, f.userID, mine)
	theirEvent := f.accept(t, other.userID, theirs)
	myRebate := f.pendingRebate(t, f.userID, myEvent, mine)
	theirRebate := f.pendingRebate(t, other.userID, theirEvent, theirs)
	r1 := f.receipt(t, "", todayUTC())
	l1 := f.line(t, r1, "OATLY OAT MILK", 400)
	r2 := other.receipt(t, "", todayUTC())
	l2 := other.line(t, r2, "SIETE TORTILLA CHIPS", 300)
	for _, c := range []struct {
		receipt, event, deal, line int
		user                       string
	}{{r1, myEvent, mine, l1, f.userID}, {r2, theirEvent, theirs, l2, other.userID}} {
		f.server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at, line_item_id, needs_settle)
			VALUES (?, ?, ?, ?, 'verified', NOW(), ?, 1)`, c.receipt, c.event, c.deal, c.user, c.line)
	}
	f.server.settleUnsettledClaims(f.userID)
	if s, _ := f.rebate(t, myRebate); s != "verified" {
		t.Fatalf("my rebate = %s, want verified", s)
	}
	if s, _ := f.rebate(t, theirRebate); s != "pending_purchase" {
		t.Fatalf("another user's rebate = %s, want untouched", s)
	}
}

// A sku_swap claim has nothing to settle and is marked done at once.
func TestSettle_NonFullyFreeClaimIsDoneImmediately(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0)
	eventID := f.accept(t, f.userID, dealID)
	receiptID := f.receipt(t, "", todayUTC())
	f.line(t, receiptID, "OATLY OAT MILK", 400)
	if n := f.server.verifySwapPurchases(f.userID, receiptID); n != 1 {
		t.Fatalf("verified %d, want 1", n)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND needs_settle = 0 AND settled_at IS NOT NULL", eventID); n != 1 {
		t.Fatal("a claim with nothing to settle is still marked as work")
	}
	if got := f.spent(t, dealID); got != 0 {
		t.Fatalf("sku_swap claim moved %d cents", got)
	}
}

// The claims list shows a claim written for the housemate who owns the rebate.
func TestSwapClaims_ListedForTheRebateOwner(t *testing.T) {
	f := newReceiptFixture(t)
	mate := f.withUser(t)
	f.household(t, f.userID, mate.userID)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0)
	f.accept(t, mate.userID, dealID)
	tripID, _ := currentTripFor(f.server.db, f.userID)
	receiptID := f.tripReceipt(t, tripID, "", todayUTC())
	f.line(t, receiptID, "OATLY OAT MILK", 450)
	if n := f.server.verifySwapPurchases(f.userID, receiptID); n != 1 {
		t.Fatalf("verified %d, want 1", n)
	}
	rr := doRequest(f.server.handleReceiptRouting, "GET", "/api/receipts/claims", nil, mate.cookies)
	if rr.Code != http.StatusOK || !containsStr(rr.Body.String(), `"deal_id":`+fmt.Sprint(dealID)) {
		t.Fatalf("owner's claims = %d %s", rr.Code, rr.Body.String())
	}
	rr = doRequest(f.server.handleReceiptRouting, "GET", "/api/receipts/claims", nil, f.cookies)
	if containsStr(rr.Body.String(), `"deal_id":`+fmt.Sprint(dealID)) {
		t.Fatal("the scanner sees the housemate's claim as their own")
	}
}

// A receipt saved before trips may prove only the scanner's own acceptances,
// never a housemate's.
func TestClaimableSwaps_LegacyReceiptIsScannerOnly(t *testing.T) {
	f := newReceiptFixture(t)
	mate := f.withUser(t)
	f.household(t, f.userID, mate.userID)
	mine := f.accept(t, f.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0))
	f.accept(t, mate.userID, f.deal(t, "Siete", "Tortilla Chips", "", "sku_swap", 0))
	receiptID := f.receipt(t, "", todayUTC())
	swaps, err := claimableSwaps(f.server.db, receiptID, f.userID)
	if err != nil {
		t.Fatalf("claimableSwaps: %v", err)
	}
	if len(swaps) != 1 || swaps[0].EventID != mine || swaps[0].OwnerID != f.userID {
		t.Fatalf("legacy claimable = %+v, want only the scanner's %d", swaps, mine)
	}
	// Someone else's receipt id proves nothing for the caller.
	if _, err := claimableSwaps(f.server.db, receiptID, mate.userID); err == nil {
		t.Fatal("a housemate read claimable swaps from another user's receipt")
	}
}

// With no pending fully_free rebate, settlement is finished at once.
func TestVerifyFullyFreeRebatesForEvent_NothingToDoIsDone(t *testing.T) {
	f := newReceiptFixture(t)
	eventID := f.accept(t, f.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0))
	if !f.server.verifyFullyFreeRebatesForEvent(f.userID, eventID) {
		t.Fatal("no rebate to verify was reported as unfinished")
	}
}

// The response to a clear carries trip_id only when a trip was saved.
func TestClearResult(t *testing.T) {
	if _, has := clearResult(0)["trip_id"]; has {
		t.Fatal("trip_id present without a trip")
	}
	if got := clearResult(7)["trip_id"]; got != 7 {
		t.Fatalf("trip_id = %v, want 7", got)
	}
	if clearResult(0)["success"] != true {
		t.Fatal("success missing")
	}
}
