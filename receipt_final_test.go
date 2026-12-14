package main

// PR 160 final three-model review at d043f86 (items A to I). Each test asserts
// the safe behaviour and was written to fail first. Claude's probes
// (TestClaudeF2_*) are adapted here.

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

// fnLockWaiters is how many statements of this test's database that read
// table wait for a lock (a background job waiting on something else does not
// count).
func fnLockWaiters(t *testing.T, server *Server, table string) int {
	t.Helper()
	return mlCount(t, server, `SELECT COUNT(*) FROM pg_locks l JOIN pg_stat_activity a ON a.pid = l.pid
		WHERE NOT l.granted AND a.datname = current_database() AND a.query LIKE '%' || ? || '%'`, table)
}

// fnHoldRow holds a FOR UPDATE lock on one row of table in its own
// transaction; the returned function releases it.
func fnHoldRow(t *testing.T, server *Server, table string, id interface{}) func() {
	t.Helper()
	tx, err := server.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("SELECT id FROM "+table+" WHERE id = ? FOR UPDATE", id); err != nil {
		t.Fatal(err)
	}
	return func() { tx.Rollback() }
}

// fnRowLocked reports whether another transaction holds a lock on the row.
func fnRowLocked(t *testing.T, server *Server, table string, id interface{}) bool {
	t.Helper()
	probe, err := server.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Rollback()
	_, err = probe.Exec("SELECT id FROM "+table+" WHERE id = ? FOR UPDATE NOWAIT", id)
	return err != nil
}

// =============================================================================
// A. Purchase identity: a canonical date and the claimed offer, never the
// model-read line text and price.
// =============================================================================

func TestFinal_RephotoReadWithTaxFlagPaysOnce(t *testing.T) {
	server := newTestServer(t)
	enhanced := fbStubScan(server)
	dealID, sh := fbTwoShoppers(t, server, "f2taxflag@fb.com")
	fbHousehold(t, server, sh[0].id, sh[1].id)
	fbAcceptAll(t, server, dealID, sh)
	for i, milk := range []string{"ACME ORGANIC MILK", "ACME ORGANIC MILK F"} { // the second read kept the tax flag
		if out := fbScan(server, sh[i].cookies, fmt.Sprintf("paper-receipt-photo-%d", i), 0); out["_code"] != float64(201) {
			t.Fatalf("scan %d = %v", i, out)
		}
		r := <-enhanced
		fbLine(t, server, r, "BANANAS", 59)
		fbLine(t, server, r, milk, 399)
		server.verifySwapPurchases(sh[i].id, r)
	}
	if paid := fbRebatesPaid(t, server, dealID); paid != 1 {
		t.Fatalf("one purchase paid %d rebates: the second read differs only by a printed tax flag", paid)
	}
}

func TestFinal_ReceiptDatesAreCanonical(t *testing.T) {
	for in, want := range map[string]string{
		"2026-12-14": "2026-12-14", " 2026-12-14 ": "2026-12-14", "2026/12/14": "2026-12-14",
		"12/14/2026": "2026-12-14", "12/14/26": "2026-12-14", "12-14-2026": "2026-12-14",
		"2026-12-14 18:30": "2026-12-14", "Dec 14, 2026": "2026-12-14",
		"N/A": "", "": "", "14/14/2026": "", "2026-13-01": "",
	} {
		if got := canonicalReceiptDate(in); got != want {
			t.Errorf("canonicalReceiptDate(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"18:30": "18:30", "6:30 PM": "18:30", "06:30PM": "18:30", "12:05 AM": "00:05", "18:30:59": "18:30",
		"": "", "25:00": "", "noon": "",
	} {
		if got := canonicalReceiptTime(in); got != want {
			t.Errorf("canonicalReceiptTime(%q) = %q, want %q", in, got, want)
		}
	}
}

// A date that is not a canonical calendar date proves nothing, and asks no
// question a yes could answer.
func TestFinal_UnreadableDateProvesNothing(t *testing.T) {
	f := newReceiptFixture(t)
	ev := f.accept(t, f.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0))
	tripID, _ := currentTripFor(f.server.db, f.userID)
	receiptID := f.tripReceipt(t, tripID, "", "12/14/26")
	lineID := f.line(t, receiptID, "OATLY OAT MILK", 449)
	f.server.verifySwapPurchases(f.userID, receiptID)
	if n := f.count(t, "SELECT COUNT(*) FROM receipt_line_items WHERE id = ? AND review_swap_event_id IS NOT NULL", lineID); n != 0 {
		t.Fatal("a line on a receipt with an unreadable date was offered for review")
	}
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND status = 'verified'", ev); n != 0 {
		t.Fatal("a receipt with an unreadable date proved the swap")
	}
}

// =============================================================================
// B. A fully_free acceptance settles on the terms it was accepted on.
// =============================================================================

func TestFinal_FullyFreeEditedAfterSnapshotStillSettles(t *testing.T) {
	server := newTestServer(t)
	enhanced := fbStubScan(server)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 1200)
	s, rebateID := y14AcceptedRebate(t, server, dealID)
	if out := fbScan(server, s.cookies, "ff-edited-later", 0); out["_code"] != float64(201) {
		t.Fatalf("scan = %v", out)
	}
	r := <-enhanced
	fbLine(t, server, r, "ACME ORGANIC MILK", 450)
	server.db.Exec("UPDATE brand_deals SET offer_brand = 'Zeta', offer_product = 'Zeta Oat Milk' WHERE id = ?", dealID) // an admin edit
	server.verifySwapPurchases(s.id, r)
	if got := y14LoadRebate(t, server, rebateID); got.status != "verified" || got.verified != 450 {
		t.Fatalf("rebate after an edit to the deal = %+v, want verified at 450 on the accepted terms", got)
	}
}

// =============================================================================
// C. The household of an acceptance made before the deploy, and the orphan
// backfill.
// =============================================================================

func TestFinal_HousematesWhoAcceptedBeforeTheDeployPayOnce(t *testing.T) {
	server := newTestServer(t)
	enhanced := fbStubScan(server)
	dealID, sh := fbTwoShoppers(t, server, "predeploy@fb.com")
	fbHousehold(t, server, sh[0].id, sh[1].id)
	fbAcceptAll(t, server, dealID, sh)
	server.db.Exec("UPDATE swap_events SET household_id = NULL WHERE deal_id = ?", dealID) // accepted before the deploy
	server.db.Exec("DELETE FROM data_migrations WHERE name LIKE 'pr160_%'")
	if err := initReceiptTripSchema(server.db.DB); err != nil {
		t.Fatal(err)
	}
	if rr := doRequest(server.handleLeaveHousehold, "POST", "/api/settings/leave-household", nil, sh[1].cookies); rr.Code != 200 {
		t.Fatalf("leave: %d %s", rr.Code, rr.Body.String())
	}
	for i := range sh {
		if out := fbScan(server, sh[i].cookies, fmt.Sprintf("predeploy-photo-%d", i), 0); out["_code"] != float64(201) {
			t.Fatalf("scan %d = %v", i, out)
		}
		r := <-enhanced
		fbPaperReceipt(t, server, r)
		server.verifySwapPurchases(sh[i].id, r)
	}
	if paid := fbRebatesPaid(t, server, dealID); paid != 1 {
		t.Fatalf("one purchase by housemates who accepted before the deploy paid %d rebates", paid)
	}
}

// An acceptance whose household is unknown never pays for a purchase
// someone already claimed.
func TestFinal_AcceptanceOfUnknownHouseholdIsWithheld(t *testing.T) {
	server := newTestServer(t)
	enhanced := fbStubScan(server)
	dealID, sh := fbTwoShoppers(t, server, "unknownorigin@fb.com")
	fbHousehold(t, server, sh[0].id)
	fbHousehold(t, server, sh[1].id)
	fbAcceptAll(t, server, dealID, sh)
	server.db.Exec("UPDATE swap_events SET household_id = NULL WHERE deal_id = ? AND user_id = ?", dealID, sh[1].id)
	for i := range sh {
		if out := fbScan(server, sh[i].cookies, fmt.Sprintf("unknown-origin-%d", i), 0); out["_code"] != float64(201) {
			t.Fatalf("scan %d = %v", i, out)
		}
		r := <-enhanced
		fbPaperReceipt(t, server, r)
		server.verifySwapPurchases(sh[i].id, r)
	}
	if paid := fbRebatesPaid(t, server, dealID); paid != 1 {
		t.Fatalf("a purchase already claimed paid %d rebates for an acceptance of unknown household", paid)
	}
}

func TestFinal_OrphanBackfillRecordsNoHouseholdAndRunsOnce(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "orphans@fb.com", 50000)
	dealID := mlSkuDeal(t, server, brandID, 200, 100000)
	sh := reb10Shoppers(t, server, dealID, 3)
	fbHousehold(t, server, sh[0].id)
	for _, s := range sh {
		if code, body := reb10Accept(server, dealID, s); code != 201 {
			t.Fatalf("accept: %d %v", code, body)
		}
		server.db.Exec("DELETE FROM list_items WHERE id = ?", s.itemID) // cleared before trips existed
	}
	server.db.Exec("INSERT INTO account_deletions (user_id, purge_after) VALUES (?, NOW() + INTERVAL '30 days')", sh[1].id)
	server.db.Exec("UPDATE swap_rebates SET status = 'ended' WHERE user_id = ?", sh[2].id)
	server.db.Exec("DELETE FROM data_migrations WHERE name LIKE 'pr160_%'")
	server.backfillOrphanAcceptances()

	live := mlEventID(t, server, dealID, sh[0].id)
	if n := mlCount(t, server, "SELECT COUNT(*) FROM trip_swaps ts JOIN trips t ON t.id = ts.trip_id WHERE ts.swap_event_id = ? AND t.household_id IS NULL", live); n != 1 {
		t.Fatal("the backfilled trip records a household its acceptance may not have been made in")
	}
	for i, why := range map[int]string{1: "a deleted account's", 2: "an ended rebate's"} {
		if n := mlCount(t, server, "SELECT COUNT(*) FROM trip_swaps WHERE swap_event_id = ?", mlEventID(t, server, dealID, sh[i].id)); n != 0 {
			t.Fatalf("%s acceptance was put in a trip", why)
		}
	}
	server.db.Exec("DELETE FROM trip_swaps WHERE swap_event_id = ?", live)
	server.backfillOrphanAcceptances()
	if n := mlCount(t, server, "SELECT COUNT(*) FROM trip_swaps WHERE swap_event_id = ?", live); n != 0 {
		t.Fatal("the backfill ran again on a later boot")
	}
}

// =============================================================================
// D. Every unit a BOGO counts proves the product on its own.
// =============================================================================

func TestFinal_BOGOUnitsMustEachProveTheProduct(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Acme", "Chips", "15 oz", "bogo", 0)
	f.server.db.Exec("UPDATE brand_deals SET quantity_offered = 2 WHERE id = ?", dealID)
	f.accept(t, f.userID, dealID)
	tripID, _ := currentTripFor(f.server.db, f.userID)
	receiptID := f.tripReceipt(t, tripID, "", todayUTC())
	f.line(t, receiptID, "ACME CHIPS 15 OZ", 399)
	f.line(t, receiptID, "ACME CHIPS 1.5 OZ", 399) // another size: not a second unit
	if n := f.server.verifySwapPurchases(f.userID, receiptID); n != 0 {
		t.Fatalf("a BOGO with one qualifying unit verified %d", n)
	}
}

// =============================================================================
// E. The competitor, however it is spaced, and in-brand swaps.
// =============================================================================

func fnCompetitorLineNeverPays(t *testing.T, offerBrand, offerProduct, competitor, line string) {
	t.Helper()
	f := newReceiptFixture(t)
	dealID := f.deal(t, offerBrand, offerProduct, "", "sku_swap", 0)
	f.server.db.Exec("UPDATE brand_deals SET competitor_product = ? WHERE id = ?", competitor, dealID)
	ev := f.accept(t, f.userID, dealID)
	tripID, _ := currentTripFor(f.server.db, f.userID)
	receiptID := f.tripReceipt(t, tripID, "", todayUTC())
	lineID := f.line(t, receiptID, line, 349)
	f.server.verifySwapPurchases(f.userID, receiptID)
	if n := f.count(t, "SELECT COUNT(*) FROM receipt_line_items WHERE id = ? AND review_swap_event_id IS NOT NULL", lineID); n != 0 {
		t.Fatalf("the competitor's line %q was offered for review", line)
	}
	f.confirm(t, receiptID, lineID, true)
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND status = 'verified'", ev); n != 0 {
		t.Fatalf("the competitor's line %q paid the swap on a yes", line)
	}
}

func TestFinal_SpacedCompetitorNeverPays(t *testing.T) {
	fnCompetitorLineNeverPays(t, "Waterloo", "Sparkling Water Variety Pack", "LaCroix", "LA CROIX SPARKLING WATER VARIETY PACK")
}

func TestFinal_SameBrandCompetitorLineNeverPays(t *testing.T) {
	fnCompetitorLineNeverPays(t, "Acme", "Organic Milk", "Acme Whole Milk", "ACME WHOLE MILK")
}

// =============================================================================
// F. Lock order and household membership read under the locks.
// =============================================================================

func TestFinal_ConfirmLocksLinesInIDOrder(t *testing.T) {
	f := newReceiptFixture(t)
	receiptID := f.receipt(t, "", todayUTC())
	low, high := f.line(t, receiptID, "BANANAS", 59), f.line(t, receiptID, "APPLES", 99)
	f.server.db.Exec("UPDATE receipt_line_items SET matched_name = 'Fruit' WHERE receipt_id = ?", receiptID)
	release := fnHoldRow(t, f.server, "receipt_line_items", high)
	done := make(chan struct{})
	go func() {
		defer close(done)
		doRequest(f.server.handleReceiptRouting, "POST", fmt.Sprintf("/api/receipts/%d/confirm", receiptID),
			map[string]interface{}{"confirmations": []map[string]interface{}{{"line_item_id": high, "confirmed": true}, {"line_item_id": low, "confirmed": true}}},
			f.cookies)
	}()
	cxWaitFor(t, "the confirm to wait for a line", func() bool { return fnLockWaiters(t, f.server, "receipt_line_items") >= 1 })
	lowLocked := fnRowLocked(t, f.server, "receipt_line_items", low)
	release()
	<-done
	if !lowLocked {
		t.Fatal("the confirm locked the higher line before the lower one: two confirms can deadlock")
	}
}

func TestFinal_ClaimLocksItsLinesInIDOrder(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Magic Spoon", "Cereal", "7 oz", "bogo", 0)
	f.server.db.Exec("UPDATE brand_deals SET quantity_offered = 2 WHERE id = ?", dealID)
	ev := f.accept(t, f.userID, dealID)
	tripID, _ := currentTripFor(f.server.db, f.userID)
	receiptID := f.tripReceipt(t, tripID, "", todayUTC())
	low := f.line(t, receiptID, "MAGIC SPOON CEREAL 7OZ", 449)
	high := f.line(t, receiptID, "MAGIC SPOON CEREAL 7OZ", 449)
	release := fnHoldRow(t, f.server, "receipt_line_items", low)
	done := make(chan struct{})
	held := time.Now().Add(30 * 24 * time.Hour).UTC().Format("2006-01-02 15:04:05")
	go func() {
		defer close(done)
		f.server.recordVerifiedClaim(receiptID, ev, dealID, f.userID, held, high, []int{low})
	}()
	cxWaitFor(t, "the claim to wait for a line", func() bool { return fnLockWaiters(t, f.server, "receipt_line_items") >= 1 })
	highLocked := fnRowLocked(t, f.server, "receipt_line_items", high)
	release()
	<-done
	if highLocked {
		t.Fatal("the claim held its higher line while it waited for a lower one: it can deadlock with a confirm")
	}
}

// A shopper who has just left a household deletes nothing of a former
// housemate's: the household is read under the users locks.
func TestFinal_DeleteAfterLeavingLeavesAFormerHousematesItem(t *testing.T) {
	f := newReceiptFixture(t)
	mate := f.withUser(t)
	f.household(t, f.userID, mate.userID)
	itemID := f.item(t, mate.userID, "Oat Milk", false)
	ev := f.acceptOn(t, mate.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0), itemID)
	leaving, err := f.server.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := leaving.Exec("SELECT id FROM users WHERE id = ? FOR UPDATE", f.userID); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() {
		done <- doRequest(f.server.handleList, "DELETE", fmt.Sprintf("/api/list/%d", itemID), nil, f.cookies).Code
	}()
	cxWaitFor(t, "the delete to wait for the users row", func() bool { return fnLockWaiters(t, f.server, "users") >= 1 })
	leaving.Exec("UPDATE users SET household_id = NULL WHERE id = ?", f.userID)
	leaving.Exec("DELETE FROM household_members WHERE user_id = ?", f.userID)
	if err := leaving.Commit(); err != nil {
		t.Fatal(err)
	}
	<-done
	if f.count(t, "SELECT COUNT(*) FROM list_items WHERE id = ?", itemID) == 0 && f.count(t, "SELECT COUNT(*) FROM trip_swaps WHERE swap_event_id = ?", ev) == 0 {
		t.Fatal("a former housemate's swapped item was deleted and its swap stranded")
	}
	if n := f.count(t, "SELECT COUNT(*) FROM list_items WHERE id = ?", itemID); n != 1 {
		t.Fatal("a shopper who had left the household deleted a former housemate's item")
	}
}

// =============================================================================
// G. A fully_free receipt is due within its 24 hours.
// =============================================================================

func TestFinal_FullyFreeReceiptAfterItsWindowPaysNothing(t *testing.T) {
	server := newTestServer(t)
	enhanced := fbStubScan(server)
	_, brandID := mlFundedBrand(t, server, "f2ffwindow@fb.com", 5000)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 6000)
	server.db.Exec("UPDATE brand_deals SET brand_user_id = ? WHERE id = ?", brandID, dealID)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, body := reb10Accept(server, dealID, s); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	ev := mlEventID(t, server, dealID, s.id)
	// Three days pass; the 24-hour hold and reservation lapse and are swept.
	server.db.Exec("UPDATE swap_events SET created_at = NOW() - INTERVAL '3 days' WHERE id = ?", ev)
	server.db.Exec("UPDATE brand_transactions SET hold_expires_at = NOW() - INTERVAL '2 days' WHERE swap_event_id = ? AND type = 'rebate_hold'", ev)
	server.db.Exec("UPDATE swap_rebates SET reserved_until = NOW() - INTERVAL '2 days' WHERE swap_event_id = ?", ev)
	server.releaseExpiredLedgerHolds(0)
	server.releaseExpiredFullyFreeReservations(0)
	before := mlBalance(t, server, brandID)
	if out := fbScan(server, s.cookies, "ff-three-days-late", 0); out["_code"] != float64(201) {
		t.Fatalf("scan = %v", out)
	}
	r := <-enhanced
	fbLine(t, server, r, "ACME ORGANIC MILK", 399)
	server.verifySwapPurchases(s.id, r)
	if paid := fbRebatesPaid(t, server, dealID); paid != 0 {
		t.Fatalf("a fully_free receipt two days past its 24-hour window was paid (brand balance %d -> %d)", before, mlBalance(t, server, brandID))
	}
}

// =============================================================================
// H. A purchase proves a swap only on or after the acceptance, in the
// shopper's local date and, when the receipt prints it, time.
// =============================================================================

func TestFinal_PurchaseFromBeforeTheAcceptancePaysNothing(t *testing.T) {
	f := newReceiptFixture(t)
	eventID := f.accept(t, f.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0)) // accepted now
	tripID, _ := currentTripFor(f.server.db, f.userID)
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")
	r := f.tripReceipt(t, tripID, "", yesterday) // bought yesterday, scanned after accepting
	f.line(t, r, "OATLY OAT MILK", 449)
	f.server.verifySwapPurchases(f.userID, r)
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND status = 'verified'", eventID); n != 0 {
		t.Fatalf("a purchase dated the day before the acceptance proved the swap (%d claims)", n)
	}
}

func TestFinal_AcceptRecordsTheShoppersUTCOffset(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 1200)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse",
		map[string]interface{}{"text": "accept_swap", "swap_deal_id": dealID, "swap_item_id": s.itemID, "tz_offset_minutes": -300}, s.cookies)
	if rr.Code != http.StatusCreated {
		t.Fatalf("accept: %d %s", rr.Code, rr.Body.String())
	}
	if n := mlCount(t, server, "SELECT COALESCE(utc_offset_minutes, 999) FROM swap_events WHERE deal_id = ? AND user_id = ? AND action = 'accepted'", dealID, s.id); n != -300 {
		t.Fatalf("utc_offset_minutes = %d, want -300", n)
	}
}

// =============================================================================
// I. A scan stamps today's store only on swaps whose item was bought.
// =============================================================================

func TestFinal_UnboughtSwapIsNotPinnedToTodaysStore(t *testing.T) {
	f := newReceiptFixture(t)
	mate := f.withUser(t)
	hh := f.household(t, f.userID, mate.userID)
	f.server.db.Exec("UPDATE households SET store_name = 'Kroger', store_set_at = NOW() WHERE id = ?", hh)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0)
	unbought := f.item(t, f.userID, "Oat Milk", false) // still unchecked: not bought at Kroger
	eventID := f.acceptOn(t, f.userID, dealID, unbought)
	if krogerTrip, err := currentTripFor(f.server.db, f.userID); err != nil || krogerTrip == 0 {
		t.Fatalf("currentTripFor = %d, %v", krogerTrip, err)
	}
	// Later the household buys the oat milk at Target and scans.
	f.server.db.Exec("UPDATE households SET store_name = 'Target', store_set_at = NOW() WHERE id = ?", hh)
	targetTrip, _ := currentTripFor(f.server.db, f.userID)
	r := f.tripReceipt(t, targetTrip, "TARGET T-1234", todayUTC())
	f.line(t, r, "OATLY OAT MILK", 449)
	f.server.verifySwapPurchases(f.userID, r)
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND status = 'verified'", eventID); n != 1 {
		t.Fatal("the Target purchase of a swap never bought at Kroger was refused")
	}
}

// The extraction stores the date and time in one form, whatever the model
// returned, so two photos of one receipt name one purchase.
func TestFinal_ExtractionStoresCanonicalDateAndTime(t *testing.T) {
	server := newTestServer(t)
	stubAnthropic(t, 200, `{"store_name":"Kroger","transaction_date":"12/14/26","transaction_time":"6:42 PM","total_cents":2699,"line_items":[]}`)
	got := server.extractReceiptStructure([]string{"AAAA"})
	if got == nil || got.TransactionDate != "2026-12-14" || got.TransactionTime != "18:42" {
		t.Fatalf("extracted %+v, want date 2026-12-14 and time 18:42", got)
	}
	stubAnthropic(t, 200, `{"store_name":"Kroger","transaction_date":"sometime","transaction_time":"later","total_cents":2699,"line_items":[]}`)
	if got := server.extractReceiptStructure([]string{"AAAA"}); got == nil || got.TransactionDate != "" || got.TransactionTime != "" {
		t.Fatalf("extracted %+v, want no date and no time", got)
	}
}
