package main

// PR 160 Fable re-check (items 1 to 6), adapted from the red-team probes.
// Each test asserts the safe behaviour.

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

func fbHousehold(t *testing.T, server *Server, users ...string) int {
	t.Helper()
	var hh int
	if err := server.db.QueryRow("INSERT INTO households DEFAULT VALUES RETURNING id").Scan(&hh); err != nil {
		t.Fatalf("household: %v", err)
	}
	for _, u := range users {
		server.db.Exec("DELETE FROM household_members WHERE user_id = ?", u)
		server.db.Exec("UPDATE users SET household_id = ? WHERE id = ?", hh, u)
		if _, err := server.db.Exec("INSERT INTO household_members (household_id, user_id) VALUES (?, ?)", hh, u); err != nil {
			t.Fatalf("member: %v", err)
		}
	}
	return hh
}

func fbStubScan(server *Server) chan int {
	server.config.AnthropicAPIKey = "test"
	server.parseReceipt = func(string, []string, []ListItem) ([]string, error) { return nil, nil }
	enhanced := make(chan int, 8)
	server.receiptEnhancer = func(_ string, receiptID int, _ []string, _ []string) { enhanced <- receiptID }
	return enhanced
}

func fbScan(server *Server, cookies []*http.Cookie, image string, tripID int) map[string]interface{} {
	body := map[string]interface{}{"text": "", "is_receipt": true, "images": []string{testReceiptImage(image)}}
	if tripID != 0 {
		body["trip_id"] = tripID
	}
	rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse", body, cookies)
	out := parseJSON(rr)
	out["_code"] = float64(rr.Code)
	return out
}

// fbLine adds a printed line and dates the receipt today with a total, as
// the extraction would.
func fbLine(t *testing.T, server *Server, receiptID int, raw string, price int) int {
	t.Helper()
	var id int
	if err := server.db.QueryRow(`INSERT INTO receipt_line_items (receipt_id, raw_text, price_cents, matched_name, confidence)
		VALUES (?, ?, ?, '', 'low') RETURNING id`, receiptID, raw, price).Scan(&id); err != nil {
		t.Fatalf("line: %v", err)
	}
	server.db.Exec("UPDATE receipts SET transaction_date = ?, total_cents = 2345, store_name = 'Kroger' WHERE id = ?", todayUTC(), receiptID)
	return id
}

// fbPaperReceipt prints one paper receipt's lines on receiptID: a line that
// proves nothing first, so line ids never equal receipt ids, then the milk.
// Returns the milk line.
func fbPaperReceipt(t *testing.T, server *Server, receiptID int) int {
	t.Helper()
	fbLine(t, server, receiptID, "BANANAS", 59)
	return fbLine(t, server, receiptID, "ACME ORGANIC MILK", 399)
}

// fbTwoShoppers funds a brand deal and has two shoppers accept it.
func fbTwoShoppers(t *testing.T, server *Server, email string) (int, []reb10Shopper) {
	t.Helper()
	_, brandID := mlFundedBrand(t, server, email, 50000)
	dealID := mlSkuDeal(t, server, brandID, 200, 100000)
	return dealID, reb10Shoppers(t, server, dealID, 2)
}

func fbAcceptAll(t *testing.T, server *Server, dealID int, sh []reb10Shopper) {
	t.Helper()
	for _, s := range sh {
		if code, body := reb10Accept(server, dealID, s); code != 201 {
			t.Fatalf("accept: %d %v", code, body)
		}
	}
}

func fbRebatesPaid(t *testing.T, server *Server, dealID int) int {
	t.Helper()
	return mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE deal_id = ? AND type = 'rebate_paid'", dealID)
}

// 1. One purchase, one claim: a housemate's retaken photo of one paper
// receipt (new bytes) never pays a second acceptance.
func TestFable_RephotoOfOnePurchasePaysOnce(t *testing.T) {
	server := newTestServer(t)
	enhanced := fbStubScan(server)
	dealID, sh := fbTwoShoppers(t, server, "rephoto@fb.com")
	fbHousehold(t, server, sh[0].id, sh[1].id)
	fbAcceptAll(t, server, dealID, sh)
	if out := fbScan(server, sh[0].cookies, "paper-receipt-photo-1", 0); out["_code"] != float64(201) {
		t.Fatalf("scan 1 = %v", out)
	}
	r1 := <-enhanced
	fbPaperReceipt(t, server, r1)
	if n := server.verifySwapPurchases(sh[0].id, r1); n != 1 {
		t.Fatalf("first photo verified %d, want 1", n)
	}
	if out := fbScan(server, sh[1].cookies, "paper-receipt-photo-2", 0); out["_code"] != float64(201) {
		t.Fatalf("scan 2 = %v", out)
	}
	r2 := <-enhanced
	fbPaperReceipt(t, server, r2)
	if n := server.verifySwapPurchases(sh[1].id, r2); n != 0 {
		t.Fatalf("a retaken photo of the same purchase verified %d", n)
	}
	if paid := fbRebatesPaid(t, server, dealID); paid != 1 {
		t.Fatalf("one purchase paid %d rebates", paid)
	}
}

// The rule is per household: two households whose receipts happen to share
// date, total, line and price each bought their own.
func TestFable_TwoHouseholdsWithTheSamePurchaseFactsEachPay(t *testing.T) {
	server := newTestServer(t)
	enhanced := fbStubScan(server)
	dealID, sh := fbTwoShoppers(t, server, "twohouseholds@fb.com")
	fbHousehold(t, server, sh[0].id)
	fbHousehold(t, server, sh[1].id)
	fbAcceptAll(t, server, dealID, sh)
	for i, s := range sh {
		if out := fbScan(server, s.cookies, fmt.Sprintf("own-receipt-%d", i), 0); out["_code"] != float64(201) {
			t.Fatalf("scan %d = %v", i, out)
		}
		r := <-enhanced
		fbPaperReceipt(t, server, r)
		if n := server.verifySwapPurchases(s.id, r); n != 1 {
			t.Fatalf("household %d's own receipt verified %d, want 1", i, n)
		}
	}
	if paid := fbRebatesPaid(t, server, dealID); paid != 2 {
		t.Fatalf("two households' purchases paid %d rebates, want 2", paid)
	}
}

// A second unit on the same receipt is a second purchase and may pay.
func TestFable_TwoUnitsOnOneReceiptPayTwice(t *testing.T) {
	server := newTestServer(t)
	enhanced := fbStubScan(server)
	dealID, sh := fbTwoShoppers(t, server, "twounits@fb.com")
	fbHousehold(t, server, sh[0].id, sh[1].id)
	fbAcceptAll(t, server, dealID, sh)
	if out := fbScan(server, sh[0].cookies, "two-units", 0); out["_code"] != float64(201) {
		t.Fatalf("scan = %v", out)
	}
	r := <-enhanced
	fbPaperReceipt(t, server, r)
	fbLine(t, server, r, "ACME ORGANIC MILK", 399)
	if n := server.verifySwapPurchases(sh[0].id, r); n != 2 {
		t.Fatalf("two printed units verified %d, want 2", n)
	}
}

// A housemate who leaves cannot claim the household's purchase again from
// their new household, with the same photo or a new one.
func TestFable_PhotoAfterLeavingHouseholdPaysOnce(t *testing.T) {
	for _, photo := range []string{"one-photo", "another-photo"} {
		t.Run(photo, func(t *testing.T) {
			server := newTestServer(t)
			enhanced := fbStubScan(server)
			dealID, sh := fbTwoShoppers(t, server, photo+"@fb.com")
			fbHousehold(t, server, sh[0].id, sh[1].id)
			fbAcceptAll(t, server, dealID, sh)
			if out := fbScan(server, sh[0].cookies, "one-photo", 0); out["_code"] != float64(201) {
				t.Fatalf("scan 1 = %v", out)
			}
			r1 := <-enhanced
			fbPaperReceipt(t, server, r1)
			if n := server.verifySwapPurchases(sh[0].id, r1); n != 1 {
				t.Fatalf("first photo verified %d, want 1", n)
			}
			if rr := doRequest(server.handleLeaveHousehold, "POST", "/api/settings/leave-household", nil, sh[1].cookies); rr.Code != 200 {
				t.Fatalf("leave: %d %s", rr.Code, rr.Body.String())
			}
			// The same bytes may be answered as the stored receipt; a new
			// photo is read, and its purchase is the household's.
			if out := fbScan(server, sh[1].cookies, photo, 0); out["action"] != "receipt_duplicate" {
				if out["_code"] != float64(201) {
					t.Fatalf("scan after leaving = %v", out)
				}
				r2 := <-enhanced
				fbPaperReceipt(t, server, r2)
				if n := server.verifySwapPurchases(sh[1].id, r2); n != 0 {
					t.Fatalf("the household's purchase verified %d more after a housemate left", n)
				}
			}
			if paid := fbRebatesPaid(t, server, dealID); paid != 1 {
				t.Fatalf("one purchase paid %d rebates", paid)
			}
		})
	}
}

// Two photos of one purchase proven at the same moment take turns: the
// second claim waits for the first and then sees it.
func TestFable_ConcurrentClaimsOnOnePurchaseTakeTurns(t *testing.T) {
	server := newTestServer(t)
	enhanced := fbStubScan(server)
	dealID, sh := fbTwoShoppers(t, server, "race@fb.com")
	fbHousehold(t, server, sh[0].id, sh[1].id)
	fbAcceptAll(t, server, dealID, sh)
	var receipts, lines []int
	for i, s := range sh {
		if out := fbScan(server, s.cookies, fmt.Sprintf("race-photo-%d", i), 0); out["_code"] != float64(201) {
			t.Fatalf("scan %d = %v", i, out)
		}
		r := <-enhanced
		receipts = append(receipts, r)
		lines = append(lines, fbPaperReceipt(t, server, r))
	}
	ev0, ev1 := mlEventID(t, server, dealID, sh[0].id), mlEventID(t, server, dealID, sh[1].id)

	// The first claim is being written and has not committed.
	tx, err := server.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := lockPurchaseClaims(tx, receipts[0], lines[0]); err != nil {
		t.Fatalf("lock: %v", err)
	}
	if _, err := tx.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at, line_item_id, line_proof)
		VALUES (?, ?, ?, ?, 'verified', NOW(), ?, 1)`, receipts[0], ev0, dealID, sh[0].id, lines[0]); err != nil {
		t.Fatalf("first claim: %v", err)
	}
	second := make(chan int64, 1)
	go func() {
		n, err := server.recordVerifiedClaim(receipts[1], ev1, dealID, sh[1].id, "2099-01-01 00:00:00", lines[1])
		if err != nil {
			t.Errorf("second claim: %v", err)
		}
		second <- n
	}()
	time.Sleep(300 * time.Millisecond)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if n := <-second; n != 0 {
		t.Fatalf("the second photo of one purchase wrote %d claims while the first was in flight", n)
	}
}

// 2. The competitor's own product never pays on a yes.
func TestFable_CompetitorLineNeverPays(t *testing.T) {
	f := newReceiptFixture(t)
	var dealID int
	if err := f.server.db.QueryRow(`INSERT INTO brand_deals (competitor_product, offer_brand, offer_product, offer_size, discount_cents,
		daily_budget_cents, status, deal_type, max_rebate_cents, platform_fee_cents, total_budget_cents)
		VALUES ('Skippy Peanut Butter', 'Jif', 'Peanut Butter', '', 100, 10000, 'active', 'sku_swap', 0, 150, 100000) RETURNING id`).Scan(&dealID); err != nil {
		t.Fatalf("deal: %v", err)
	}
	ev := f.accept(t, f.userID, dealID)
	tripID, _ := currentTripFor(f.server.db, f.userID)
	receiptID := f.tripReceipt(t, tripID, "", todayUTC())
	lineID := f.line(t, receiptID, "SKIPPY PEANUT BUTTER 16OZ", 349)
	f.server.verifySwapPurchases(f.userID, receiptID)
	if n := f.count(t, "SELECT COUNT(*) FROM receipt_line_items WHERE id = ? AND review_swap_event_id IS NOT NULL", lineID); n != 0 {
		t.Fatal("the competitor's line was offered for review")
	}
	f.confirm(t, receiptID, lineID, true)
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND status = 'verified'", ev); n != 0 {
		t.Fatal("the competitor's own product paid the swap on a yes")
	}
}

// 3. A negative trip id is refused; a stale one falls back to the current
// trip; only trip_id IS NULL is a receipt saved before trips.
func TestFable_NegativeTripIDIs400(t *testing.T) {
	f := newReceiptFixture(t)
	stubReceiptScan(f)
	if out := fbScan(f.server, f.cookies, "neg-trip", -1); out["_code"] != float64(400) {
		t.Fatalf("trip_id -1 = %v, want 400", out)
	}
}

func TestFable_StaleDeviceTripFallsBackInsteadOf404(t *testing.T) {
	server := newTestServer(t)
	enhanced := fbStubScan(server)
	_, brandID := mlFundedBrand(t, server, "stale@fb.com", 50000)
	dealID := mlSkuDeal(t, server, brandID, 200, 100000)
	sh := reb10Shoppers(t, server, dealID, 2)
	if _, err := createSoloHousehold(server.db, sh[0].id); err != nil {
		t.Fatalf("solo household: %v", err)
	}
	deviceTrip, err := currentTripFor(server.db, sh[0].id)
	if err != nil || deviceTrip == 0 {
		t.Fatalf("currentTripFor = %d, %v", deviceTrip, err)
	}
	fbHousehold(t, server, sh[0].id, sh[1].id)
	if code, body := reb10Accept(server, dealID, sh[0]); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	out := fbScan(server, sh[0].cookies, "stale-trip-receipt", deviceTrip)
	if out["_code"] != float64(201) {
		t.Fatalf("scan with a stale device trip = %v, want 201", out)
	}
	r := <-enhanced
	fbLine(t, server, r, "ACME ORGANIC MILK", 399)
	if n := server.verifySwapPurchases(sh[0].id, r); n != 1 {
		t.Fatalf("verified %d, want the new acceptance proven", n)
	}
}

// A receipt that arrives more than a day past the deadline proves nothing,
// once the hold is released: only trip_id IS NULL skips the trip window, and
// no trip id a device sends can make a new receipt one saved before trips.
func TestFable_LateReceiptProvesNothing(t *testing.T) {
	server := newTestServer(t)
	enhanced := fbStubScan(server)
	_, brandID := mlFundedBrand(t, server, "late@fb.com", 50000)
	dealID := mlSkuDeal(t, server, brandID, 200, 100000)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	fbAcceptAll(t, server, dealID, []reb10Shopper{s})
	ev := mlEventID(t, server, dealID, s.id)
	server.db.Exec("UPDATE list_items SET checked = 1 WHERE id = ?", s.itemID)
	if rr := doRequest(server.handleListClear, "POST", "/api/list/clear", nil, s.cookies); rr.Code != 200 {
		t.Fatalf("clear: %d %s", rr.Code, rr.Body.String())
	}
	// Ten days pass: the seven-day window ended three days ago.
	server.db.Exec("UPDATE swap_events SET created_at = NOW() - INTERVAL '10 days' WHERE id = ?", ev)
	server.db.Exec("UPDATE trip_swaps SET accepted_at = NOW() - INTERVAL '10 days', deadline = NOW() - INTERVAL '3 days' WHERE swap_event_id = ?", ev)
	server.db.Exec("UPDATE brand_transactions SET hold_expires_at = NOW() - INTERVAL '3 days' WHERE swap_event_id = ? AND type = 'rebate_hold'", ev)
	if n := server.releaseExpiredLedgerHolds(0); n != 1 {
		t.Fatalf("expired hold not released: %d", n)
	}
	if out := fbScan(server, s.cookies, "late-receipt", 0); out["_code"] != float64(201) {
		t.Fatalf("scan = %v", out)
	}
	r := <-enhanced
	fbPaperReceipt(t, server, r)
	server.db.Exec("UPDATE receipts SET transaction_date = to_char(NOW() - INTERVAL '4 days', 'YYYY-MM-DD') WHERE id = ?", r)
	if n := server.verifySwapPurchases(s.id, r); n != 0 {
		t.Fatalf("a receipt three days past the deadline proved %d swaps", n)
	}
	if paid := fbRebatesPaid(t, server, dealID); paid != 0 {
		t.Fatalf("a late receipt paid %d rebates", paid)
	}
}

func TestFable_TripIDZeroIsNotLegacy(t *testing.T) {
	f := newReceiptFixture(t)
	f.accept(t, f.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0))
	var receiptID int
	f.server.db.QueryRow(`INSERT INTO receipts (user_id, image_hash, transaction_date, total_cents, trip_id) VALUES (?, 'zero-trip', ?, 2345, 0) RETURNING id`,
		f.userID, todayUTC()).Scan(&receiptID)
	f.line(t, receiptID, "OATLY OAT MILK", 400)
	if n := f.server.verifySwapPurchases(f.userID, receiptID); n != 0 {
		t.Fatalf("a receipt with trip_id 0 was treated as one saved before trips (%d verified)", n)
	}
}

// 4. Earnings counts an item waiting for the shopper's OK as needs_ok.
func TestFable_EarningsCountsItemsWaitingForOK(t *testing.T) {
	server := newTestServer(t)
	enhanced := fbStubScan(server)
	_, brandID := mlFundedBrand(t, server, "needsok@fb.com", 50000)
	dealID := mlSkuDeal(t, server, brandID, 200, 100000)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	reb10Accept(server, dealID, s)
	if out := fbScan(server, s.cookies, "needs-ok", 0); out["_code"] != float64(201) {
		t.Fatalf("scan = %v", out)
	}
	r := <-enhanced
	fbLine(t, server, r, "ACME ORG MLK", 399) // abbreviated: review
	server.verifySwapPurchases(s.id, r)
	rr := doRequest(server.handleEarnings, "GET", "/api/earnings", nil, s.cookies)
	out := parseJSON(rr)
	if out["needs_ok_count"] != float64(1) || out["needs_ok_receipt_id"] != float64(r) {
		t.Fatalf("earnings = needs_ok_count %v receipt %v, want 1 and %d", out["needs_ok_count"], out["needs_ok_receipt_id"], r)
	}
	if out["needs_receipt_cents"] != float64(0) {
		t.Fatalf("an item waiting for an OK still says it needs a receipt: %v", out["needs_receipt_cents"])
	}
}

// Only the shopper who sent a receipt can answer its question: when a
// housemate's receipt waits for their OK, the swap's owner reads "checking"
// and gets no link to a receipt they cannot open.
func TestFable_EarningsHousematesReceiptWaitingForOKReadsAsChecking(t *testing.T) {
	server := newTestServer(t)
	enhanced := fbStubScan(server)
	dealID, sh := fbTwoShoppers(t, server, "housemateok@fb.com")
	fbHousehold(t, server, sh[0].id, sh[1].id)
	fbAcceptAll(t, server, dealID, sh[1:])
	if out := fbScan(server, sh[0].cookies, "housemate-needs-ok", 0); out["_code"] != float64(201) {
		t.Fatalf("scan = %v", out)
	}
	r := <-enhanced
	line := fbLine(t, server, r, "ACME ORG MLK", 399) // abbreviated: review
	server.verifySwapPurchases(sh[0].id, r)
	if ev := mlEventID(t, server, dealID, sh[1].id); mlCount(t, server, "SELECT COALESCE(review_swap_event_id, 0) FROM receipt_line_items WHERE id = ?", line) != ev {
		t.Fatal("the housemate's line was not flagged for the owner's swap")
	}
	out := parseJSON(doRequest(server.handleEarnings, "GET", "/api/earnings", nil, sh[1].cookies))
	if out["needs_ok_count"] != float64(0) || out["needs_ok_receipt_id"] != nil {
		t.Fatalf("owner told to OK a receipt they cannot open: count %v receipt %v", out["needs_ok_count"], out["needs_ok_receipt_id"])
	}
	if out["needs_receipt_cents"] != float64(0) {
		t.Fatalf("a receipt is in, yet the owner is asked for one: %v", out["needs_receipt_cents"])
	}
	txs, _ := out["transactions"].([]interface{})
	if len(txs) != 1 || txs[0].(map[string]interface{})["state"] != "checking" {
		t.Fatalf("transactions = %v, want one in state checking", txs)
	}
}

// 5. Both delete paths keep the swapped item's rebate provable.
func TestFable_SwipeDeletedSwapItemStaysProvable(t *testing.T) {
	server := newTestServer(t)
	enhanced := fbStubScan(server)
	_, brandID := mlFundedBrand(t, server, "swipe@fb.com", 50000)
	dealID := mlSkuDeal(t, server, brandID, 200, 100000)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, body := reb10Accept(server, dealID, s); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	ev := mlEventID(t, server, dealID, s.id)
	if rr := doRequest(server.handleList, "DELETE", fmt.Sprintf("/api/list/%d", s.itemID), nil, s.cookies); rr.Code != 200 {
		t.Fatalf("swipe delete: %d %s", rr.Code, rr.Body.String())
	}
	if n := mlCount(t, server, "SELECT COUNT(*) FROM trip_swaps WHERE swap_event_id = ?", ev); n != 1 {
		t.Fatal("swipe delete did not save the trip")
	}
	if out := fbScan(server, s.cookies, "swipe-receipt", 0); out["_code"] != float64(201) {
		t.Fatalf("scan = %v", out)
	}
	r := <-enhanced
	fbLine(t, server, r, "ACME ORGANIC MILK", 399)
	if n := server.verifySwapPurchases(s.id, r); n != 1 {
		t.Fatalf("verified %d after a swipe delete, want 1", n)
	}
}

func TestFable_PennyRemoveKeepsTheTrip(t *testing.T) {
	f := newReceiptFixture(t)
	f.server.config.AnthropicAPIKey = "test"
	itemID := f.item(t, f.userID, "Oat Milk", false)
	ev := f.acceptOn(t, f.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0), itemID)
	f.server.parseCommand = func(_, _ string, _ []ListItem, _, _ string) (*ParsedCommand, error) {
		return &ParsedCommand{Action: "remove", Items: []ParsedItem{{Name: "Oat Milk"}}}, nil
	}
	rr := doRequest(f.server.handleParseAndAdd, "POST", "/api/list/parse", map[string]interface{}{"text": "remove oat milk"}, f.cookies)
	if rr.Code >= 300 {
		t.Fatalf("remove: %d %s", rr.Code, rr.Body.String())
	}
	if n := f.count(t, "SELECT COUNT(*) FROM list_items WHERE id = ?", itemID); n != 0 {
		t.Fatal("Penny did not remove the item")
	}
	if n := f.count(t, "SELECT COUNT(*) FROM trip_swaps WHERE swap_event_id = ?", ev); n != 1 {
		t.Fatal("Penny's remove did not save the trip")
	}
}

func TestFable_DeployBackfillPutsClearedAcceptancesInATrip(t *testing.T) {
	server := newTestServer(t)
	enhanced := fbStubScan(server)
	_, brandID := mlFundedBrand(t, server, "deploy@fb.com", 50000)
	dealID := mlSkuDeal(t, server, brandID, 200, 100000)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	reb10Accept(server, dealID, s)
	ev := mlEventID(t, server, dealID, s.id)
	server.db.Exec("DELETE FROM list_items WHERE id = ?", s.itemID) // cleared before trips existed
	server.backfillOrphanAcceptances()
	server.backfillOrphanAcceptances() // idempotent
	if n := mlCount(t, server, "SELECT COUNT(*) FROM trip_swaps WHERE swap_event_id = ?", ev); n != 1 {
		t.Fatalf("acceptance in %d trips after backfill, want 1", n)
	}
	if n := mlCount(t, server, "SELECT COUNT(*) FROM trips t WHERE t.user_id = ? AND NOT EXISTS (SELECT 1 FROM trip_swaps ts WHERE ts.trip_id = t.id)", s.id); n != 0 {
		t.Fatalf("%d empty trips left by the backfill", n)
	}
	if out := fbScan(server, s.cookies, "after-deploy", 0); out["_code"] != float64(201) {
		t.Fatalf("scan = %v", out)
	}
	r := <-enhanced
	fbLine(t, server, r, "ACME ORGANIC MILK", 399)
	if n := server.verifySwapPurchases(s.id, r); n != 1 {
		t.Fatalf("verified %d, want 1", n)
	}
}

// 6. Unsettled pre-PR claims are set aside once, never paid on old proof.
func TestFable_MigrationSupersedesUnsettledLegacyClaimsOnce(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "fully_free", 1000)
	pendingEv := f.accept(t, f.userID, dealID)
	f.pendingRebate(t, f.userID, pendingEv, dealID)
	paidEv := f.accept(t, f.userID, f.deal(t, "Siete", "Chips", "", "fully_free", 1000))
	paidRebate := f.pendingRebate(t, f.userID, paidEv, dealID)
	f.server.db.Exec("UPDATE swap_rebates SET status = 'paid' WHERE id = ?", paidRebate)
	// A verified fully_free rebate has not reached the shopper: its claim is
	// set aside too (ChatGPT re-check item 1).
	verifiedEv := f.accept(t, f.userID, f.deal(t, "Siete", "Salsa", "", "fully_free", 1000))
	verifiedRebate := f.pendingRebate(t, f.userID, verifiedEv, dealID)
	f.server.db.Exec("UPDATE swap_rebates SET status = 'verified' WHERE id = ?", verifiedRebate)
	receiptID := f.receipt(t, "", todayUTC())
	for _, ev := range []int{pendingEv, paidEv, verifiedEv} {
		f.server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at)
			VALUES (?, ?, ?, ?, 'verified', NOW())`, receiptID, ev, dealID, f.userID)
	}
	f.server.db.Exec("DELETE FROM data_migrations WHERE name = 'pr160_supersede_unsettled_legacy_claims'")
	if err := initReceiptTripSchema(f.server.db); err != nil {
		t.Fatal(err)
	}
	status := func(ev int) string {
		var s string
		f.server.db.QueryRow("SELECT status FROM swap_claims WHERE swap_event_id = ?", ev).Scan(&s)
		return s
	}
	if status(pendingEv) != "superseded" {
		t.Fatalf("unsettled legacy claim = %q, want superseded", status(pendingEv))
	}
	if status(paidEv) != "verified" {
		t.Fatalf("a claim whose rebate was paid = %q, want left verified", status(paidEv))
	}
	if status(verifiedEv) != "superseded" {
		t.Fatalf("a verified fully_free rebate's legacy claim = %q, want superseded", status(verifiedEv))
	}
	// The acceptance can be proven again by the new matcher.
	lineReceipt := f.receipt(t, "", todayUTC())
	f.line(t, lineReceipt, "OATLY OAT MILK", 400)
	if n := f.server.verifySwapPurchases(f.userID, lineReceipt); n != 1 {
		t.Fatalf("the superseded acceptance proved %d, want 1", n)
	}
	// Runs once: a legacy claim written later is not touched by a reboot.
	laterEv := f.accept(t, f.userID, f.deal(t, "Hellmanns", "Mayo", "", "sku_swap", 0))
	f.server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at)
		VALUES (?, ?, ?, ?, 'verified', NOW())`, receiptID, laterEv, dealID, f.userID)
	if err := initReceiptTripSchema(f.server.db); err != nil {
		t.Fatal(err)
	}
	if status(laterEv) != "verified" {
		t.Fatalf("the migration ran twice: %q", status(laterEv))
	}
}

// 6, continued: a receipt sent before the deploy proves its acceptance
// again from its own line, without a new photo (the same photo would be
// answered as already read). The set-aside claim stops counting at once,
// and the receipts are read again only once.
func TestFable_SupersededClaimIsProvenAgainFromItsOwnReceipt(t *testing.T) {
	f := newReceiptFixture(t)
	legacy := func(dealID int) (int, int, int) {
		ev := f.accept(t, f.userID, dealID)
		f.pendingRebate(t, f.userID, ev, dealID)
		receiptID := f.receipt(t, "", todayUTC())
		f.line(t, receiptID, "BANANAS", 59)
		line := f.line(t, receiptID, "OATLY OAT MILK", 400)
		f.server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at)
			VALUES (?, ?, ?, ?, 'verified', NOW())`, receiptID, ev, dealID, f.userID)
		f.server.db.Exec("UPDATE receipts SET swaps_verified = 1 WHERE id = ?", receiptID)
		return ev, receiptID, line
	}
	ev, receiptID, line := legacy(f.deal(t, "Oatly", "Oat Milk", "", "fully_free", 1000))
	f.server.db.Exec("DELETE FROM data_migrations WHERE name LIKE 'pr160_%'")
	if err := initReceiptTripSchema(f.server.db); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, "SELECT swaps_verified FROM receipts WHERE id = ?", receiptID); n != 0 {
		t.Fatalf("the receipt still counts %d verified swaps after its claim was set aside", n)
	}

	f.server.reproveSupersededClaims()
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND status = 'verified' AND line_proof = 1 AND line_item_id = ?", ev, line); n != 1 {
		t.Fatalf("the stored receipt proved the acceptance %d times by its line, want 1", n)
	}
	if n := f.count(t, "SELECT swaps_verified FROM receipts WHERE id = ?", receiptID); n != 1 {
		t.Fatalf("swaps_verified = %d, want 1", n)
	}

	// Once: a claim set aside later is not read again by a reboot.
	laterEv, _, _ := legacy(f.deal(t, "Oatly", "Oat Milk", "", "fully_free", 1000))
	f.server.db.Exec("UPDATE swap_claims SET status = 'superseded' WHERE swap_event_id = ?", laterEv)
	f.server.reproveSupersededClaims()
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND status = 'verified'", laterEv); n != 0 {
		t.Fatalf("the receipts were read again on a later boot (%d claims)", n)
	}
}

// Gemini item 6 end to end: an on-time receipt waiting in review keeps the
// hold past the deadline, and the shopper's yes within that day settles from it.
func TestFable_ReviewYesWithinADayOfDeadlineSettlesFromHold(t *testing.T) {
	server := newTestServer(t)
	enhanced := fbStubScan(server)
	_, brandID := mlFundedBrand(t, server, "reviewday@fb.com", 50000)
	dealID := mlSkuDeal(t, server, brandID, 200, 100000)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, body := reb10Accept(server, dealID, s); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	ev := mlEventID(t, server, dealID, s.id)
	if out := fbScan(server, s.cookies, "review-day", 0); out["_code"] != float64(201) {
		t.Fatalf("scan = %v", out)
	}
	r := <-enhanced
	server.db.Exec("UPDATE swap_events SET created_at = NOW() - INTERVAL '7 days 1 hour' WHERE id = ?", ev)
	server.db.Exec("UPDATE brand_transactions SET hold_expires_at = NOW() - INTERVAL '1 hour' WHERE swap_event_id = ? AND type = 'rebate_hold'", ev)
	server.db.Exec("UPDATE trip_swaps SET accepted_at = NOW() - INTERVAL '7 days 1 hour', deadline = NOW() - INTERVAL '1 hour' WHERE swap_event_id = ?", ev)
	server.db.Exec("UPDATE receipts SET arrived_at = NOW() - INTERVAL '6 hours' WHERE id = ?", r)
	line := fbLine(t, server, r, "ACME ORG MLK", 399)
	server.db.Exec("UPDATE receipts SET transaction_date = to_char(NOW() - INTERVAL '6 hours', 'YYYY-MM-DD') WHERE id = ?", r)
	if n := server.verifySwapPurchases(s.id, r); n != 0 {
		t.Fatalf("abbreviated line verified on its own: %d", n)
	}
	if n := server.releaseExpiredLedgerHolds(0); n != 0 {
		t.Fatalf("sweep released %d holds while an on-time review line waits", n)
	}
	server.config.BrandFundsRequired = true
	server.db.Exec("UPDATE brand_balance SET balance_cents = 0 WHERE brand_user_id = ?", brandID)
	rr := doRequest(server.handleReceiptRouting, "POST", fmt.Sprintf("/api/receipts/%d/confirm", r),
		map[string]interface{}{"confirmations": []map[string]interface{}{{"line_item_id": line, "confirmed": true}}}, s.cookies)
	if rr.Code != 200 {
		t.Fatalf("confirm: %d %s", rr.Code, rr.Body.String())
	}
	if paid := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE swap_event_id = ? AND type = 'rebate_paid'", ev); paid != 1 {
		t.Fatalf("the yes inside the review day did not settle from the hold (rebate_paid=%d)", paid)
	}
}
