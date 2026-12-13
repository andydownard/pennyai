package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// =============================================================================
// FIX_LIST row 8: a receipt line proves a swap only when product, pack/size,
// store and date all match. Anything uncertain goes to the shopper's review.
// =============================================================================

func testSwapCandidate() swapCandidate {
	accepted := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
	return swapCandidate{
		EventID: 1, DealID: 1, OwnerID: "u1",
		Brand: "Oatly", Product: "Oat Milk", Size: "64 oz",
		StoreName:  "Kroger",
		AcceptedAt: accepted, Deadline: accepted.Add(7 * 24 * time.Hour),
	}
}

func TestMatchSwapLine(t *testing.T) {
	sw := testSwapCandidate()
	goodReceipt := receiptFacts{StoreName: "KROGER #412", TransactionDate: "2026-12-11"}
	line := func(text string, price int) lineCandidate {
		return lineCandidate{ID: 1, PriceCents: price, RawText: text}
	}
	cases := []struct {
		name string
		sw   swapCandidate
		ln   lineCandidate
		rc   receiptFacts
		want matchVerdict
	}{
		{"brand product size store date", sw, line("OATLY OAT MILK 64OZ", 499), goodReceipt, matchProven},
		{"brand only goes to review", sw, line("OATLY CHOC MILK 64OZ", 499), goodReceipt, matchReview},
		{"product without brand goes to review", sw, line("SILK OAT MILK 64OZ", 499), goodReceipt, matchReview},
		{"missing pack size goes to review", sw, line("OATLY OAT MILK", 499), goodReceipt, matchReview},
		{"wrong pack size goes to review", sw, line("OATLY OAT MILK 32OZ", 499), goodReceipt, matchReview},
		{"unrelated line", sw, line("BANANAS", 59), goodReceipt, matchNone},
		{"unpriced line proves nothing", sw, line("OATLY OAT MILK 64OZ", 0), goodReceipt, matchNone},
		{"other store", sw, line("OATLY OAT MILK 64OZ", 499), receiptFacts{StoreName: "Safeway", TransactionDate: "2026-12-11"}, matchNone},
		{"unknown store goes to review", sw, line("OATLY OAT MILK 64OZ", 499), receiptFacts{TransactionDate: "2026-12-11"}, matchReview},
		{"no trip store skips the store check", func() swapCandidate { s := sw; s.StoreName = ""; return s }(), line("OATLY OAT MILK 64OZ", 499), receiptFacts{TransactionDate: "2026-12-11"}, matchProven},
		{"bought before accepting", sw, line("OATLY OAT MILK 64OZ", 499), receiptFacts{StoreName: "Kroger", TransactionDate: "2026-12-01"}, matchNone},
		{"bought after the deadline", sw, line("OATLY OAT MILK 64OZ", 499), receiptFacts{StoreName: "Kroger", TransactionDate: "2026-12-30"}, matchNone},
		{"unknown date goes to review", sw, line("OATLY OAT MILK 64OZ", 499), receiptFacts{StoreName: "Kroger"}, matchReview},
		{"no deal size skips the size check", func() swapCandidate { s := sw; s.Size = ""; return s }(), line("OATLY OAT MILK", 499), goodReceipt, matchProven},
		{"shopper confirmed review line for this swap", sw, lineCandidate{ID: 1, PriceCents: 499, RawText: "OATLY OATMLK", ShopperConfirmed: true, ReviewEventID: 1}, goodReceipt, matchProven},
		{"shopper confirmed review line for another swap", sw, lineCandidate{ID: 1, PriceCents: 499, RawText: "OATLY OATMLK", ShopperConfirmed: true, ReviewEventID: 2}, goodReceipt, matchReview},
		{"shopper confirmation never beats another store", sw, lineCandidate{ID: 1, PriceCents: 499, RawText: "OATLY OATMLK", ShopperConfirmed: true, ReviewEventID: 1}, receiptFacts{StoreName: "Safeway", TransactionDate: "2026-12-11"}, matchNone},
		{"empty brand and product match nothing", swapCandidate{EventID: 1, AcceptedAt: sw.AcceptedAt, Deadline: sw.Deadline}, line("ANYTHING", 499), goodReceipt, matchNone},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, _ := matchSwapLine(c.sw, c.ln, c.rc)
			if got != c.want {
				t.Errorf("matchSwapLine = %v, want %v", got, c.want)
			}
		})
	}
}

// --- DB fixtures --------------------------------------------------------------

type receiptFixture struct {
	server  *Server
	userID  string
	cookies []*http.Cookie
}

func newReceiptFixture(t *testing.T) receiptFixture {
	t.Helper()
	server := newTestServer(t)
	userID := uniqueReceiptTestUser()
	if _, err := server.db.Exec("INSERT INTO users (id) VALUES (?)", userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	token, _ := server.sessions.CreateSession(userID, "", "clerk")
	return receiptFixture{server: server, userID: userID, cookies: []*http.Cookie{{Name: "session", Value: token}}}
}

func (f receiptFixture) deal(t *testing.T, brand, product, size, dealType string, maxRebate int) int {
	t.Helper()
	var id int
	if err := f.server.db.QueryRow(`INSERT INTO brand_deals (competitor_product, offer_brand, offer_product, offer_size, discount_cents,
		daily_budget_cents, status, deal_type, max_rebate_cents, platform_fee_cents, total_budget_cents)
		VALUES ('Generic', ?, ?, ?, 100, 10000, 'active', ?, ?, 150, 100000) RETURNING id`,
		brand, product, size, dealType, maxRebate).Scan(&id); err != nil {
		t.Fatalf("insert deal: %v", err)
	}
	return id
}

func (f receiptFixture) accept(t *testing.T, userID string, dealID int) int {
	t.Helper()
	var id int
	if err := f.server.db.QueryRow(`INSERT INTO swap_events (user_id, deal_id, item_id, action) VALUES (?, ?, 0, 'accepted') RETURNING id`,
		userID, dealID).Scan(&id); err != nil {
		t.Fatalf("insert accept: %v", err)
	}
	return id
}

func (f receiptFixture) receipt(t *testing.T, store, date string) int {
	t.Helper()
	var id int
	if err := f.server.db.QueryRow(`INSERT INTO receipts (user_id, image_hash, store_name, transaction_date) VALUES (?, ?, ?, ?) RETURNING id`,
		f.userID, fmt.Sprintf("h-%d", time.Now().UnixNano()), store, date).Scan(&id); err != nil {
		t.Fatalf("insert receipt: %v", err)
	}
	return id
}

func (f receiptFixture) line(t *testing.T, receiptID int, raw string, price int) int {
	t.Helper()
	var id int
	if err := f.server.db.QueryRow(`INSERT INTO receipt_line_items (receipt_id, raw_text, price_cents, matched_name, confidence)
		VALUES (?, ?, ?, '', 'low') RETURNING id`, receiptID, raw, price).Scan(&id); err != nil {
		t.Fatalf("insert line: %v", err)
	}
	return id
}

func todayUTC() string { return time.Now().UTC().Format("2006-01-02") }

func TestVerifySwapPurchases_BrandOnlyLineGoesToReviewNotVerified(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Hellmanns", "Light Mayo", "", "sku_swap", 0)
	eventID := f.accept(t, f.userID, dealID)
	receiptID := f.receipt(t, "", todayUTC())
	lineID := f.line(t, receiptID, "HELLMANNS REAL MAYO", 549)

	if n := f.server.verifySwapPurchases(f.userID, receiptID); n != 0 {
		t.Fatalf("brand-only line verified %d swaps, want 0", n)
	}
	var claims int
	f.server.db.QueryRow("SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ?", eventID).Scan(&claims)
	if claims != 0 {
		t.Fatalf("claims = %d, want 0", claims)
	}
	var conf, matched string
	var reviewEvent int
	f.server.db.QueryRow("SELECT confidence, matched_name, COALESCE(review_swap_event_id, 0) FROM receipt_line_items WHERE id = ?", lineID).
		Scan(&conf, &matched, &reviewEvent)
	if conf != "low" || matched == "" || reviewEvent != eventID {
		t.Fatalf("line not sent to review: confidence=%q matched=%q review_event=%d", conf, matched, reviewEvent)
	}

	// The shopper says yes in the check-item review: now it is proven.
	rr := doRequest(f.server.handleReceiptRouting, "POST", fmt.Sprintf("/api/receipts/%d/confirm", receiptID),
		map[string]interface{}{"confirmations": []map[string]interface{}{{"line_item_id": lineID, "confirmed": true}}}, f.cookies)
	if rr.Code != http.StatusOK {
		t.Fatalf("confirm: %d %s", rr.Code, rr.Body.String())
	}
	if sv := parseJSON(rr)["swaps_verified"]; sv != float64(1) {
		t.Fatalf("swaps_verified after review = %v, want 1", sv)
	}
	// A replayed confirm verifies nothing more.
	rr = doRequest(f.server.handleReceiptRouting, "POST", fmt.Sprintf("/api/receipts/%d/confirm", receiptID),
		map[string]interface{}{"confirmations": []map[string]interface{}{{"line_item_id": lineID, "confirmed": true}}}, f.cookies)
	f.server.db.QueryRow("SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ?", eventID).Scan(&claims)
	if claims != 1 {
		t.Fatalf("claims after replay = %d, want 1", claims)
	}
}

func TestVerifySwapPurchases_RejectedReviewLineIsNotFlaggedAgain(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Hellmanns", "Light Mayo", "", "sku_swap", 0)
	f.accept(t, f.userID, dealID)
	receiptID := f.receipt(t, "", todayUTC())
	lineID := f.line(t, receiptID, "HELLMANNS REAL MAYO", 549)
	f.server.verifySwapPurchases(f.userID, receiptID)

	doRequest(f.server.handleReceiptRouting, "POST", fmt.Sprintf("/api/receipts/%d/confirm", receiptID),
		map[string]interface{}{"confirmations": []map[string]interface{}{{"line_item_id": lineID, "confirmed": false}}}, f.cookies)
	f.server.verifySwapPurchases(f.userID, receiptID)
	var conf string
	f.server.db.QueryRow("SELECT confidence FROM receipt_line_items WHERE id = ?", lineID).Scan(&conf)
	if conf != "rejected" {
		t.Fatalf("rejected line came back as %q", conf)
	}
}

// Release review #1: each claim gets its own positive-priced line, the most
// specific product first, and the rebate is priced by that line alone.
func TestVerifySwapPurchases_DistinctPricedLinesMostSpecificFirst(t *testing.T) {
	f := newReceiptFixture(t)
	plain := f.deal(t, "Oatly", "Oat Milk", "", "fully_free", 1000)
	barista := f.deal(t, "Oatly", "Oat Milk Barista", "", "fully_free", 1000)
	plainEvent := f.accept(t, f.userID, plain)
	baristaEvent := f.accept(t, f.userID, barista)
	receiptID := f.receipt(t, "", todayUTC())
	f.line(t, receiptID, "OATLY OAT MILK BARISTA", 400)
	f.line(t, receiptID, "OATLY OAT MILK FREE", 0) // unpriced: proves nothing
	plainLine := f.line(t, receiptID, "OATLY OAT MILK", 350)

	if n := f.server.verifySwapPurchases(f.userID, receiptID); n != 2 {
		t.Fatalf("verified %d, want 2", n)
	}
	pBarista, ok, err := provenLineForAcceptance(f.server.db, baristaEvent)
	if err != nil || !ok || pBarista.PriceCents != 400 {
		t.Fatalf("barista proven line = %+v ok=%v err=%v, want price 400", pBarista, ok, err)
	}
	pPlain, ok, err := provenLineForAcceptance(f.server.db, plainEvent)
	if err != nil || !ok || pPlain.LineItemID != plainLine || pPlain.PriceCents != 350 {
		t.Fatalf("plain proven line = %+v ok=%v err=%v, want line %d at 350", pPlain, ok, err, plainLine)
	}
}

func TestVerifySwapPurchases_UnpricedOnlyLineClaimsNothing(t *testing.T) {
	f := newReceiptFixture(t)
	a := f.deal(t, "Oatly", "Oat Milk", "", "fully_free", 1000)
	b := f.deal(t, "Oatly", "Oat Milk", "", "fully_free", 1000)
	f.accept(t, f.userID, a)
	f.accept(t, f.userID, b)
	receiptID := f.receipt(t, "", todayUTC())
	f.line(t, receiptID, "OATLY OAT MILK", 0)
	f.line(t, receiptID, "OATLY OAT MILK", 400)

	if n := f.server.verifySwapPurchases(f.userID, receiptID); n != 1 {
		t.Fatalf("verified %d, want 1 (one priced line, one claim)", n)
	}
	var debited int
	f.server.db.QueryRow("SELECT COALESCE(SUM(budget_spent_cents),0) FROM brand_deals WHERE id IN (?, ?)", a, b).Scan(&debited)
	if debited > 400+150 {
		t.Fatalf("brands debited %d cents, want at most one $4 rebate plus one fee", debited)
	}
}

// Release review #6: a claim whose settlement did not run stays on the books
// as unsettled work and is settled by the next pass, exactly once.
func TestSettleUnsettledClaims_RetriesStrandedClaimOnce(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "fully_free", 1000)
	eventID := f.accept(t, f.userID, dealID)
	var rebateID int
	if err := f.server.db.QueryRow(`INSERT INTO swap_rebates (user_id, swap_event_id, deal_id, amount_cents, status)
		VALUES (?, ?, ?, 1000, 'pending_purchase') RETURNING id`, f.userID, eventID, dealID).Scan(&rebateID); err != nil {
		t.Fatalf("insert rebate: %v", err)
	}
	receiptID := f.receipt(t, "", todayUTC())
	lineID := f.line(t, receiptID, "OATLY OAT MILK", 400)
	// The claim row was written, then the process died before settling.
	if _, err := f.server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at, line_item_id)
		VALUES (?, ?, ?, ?, 'verified', NOW(), ?)`, receiptID, eventID, dealID, f.userID, lineID); err != nil {
		t.Fatalf("insert claim: %v", err)
	}

	f.server.settleUnsettledClaims("")
	f.server.settleUnsettledClaims("")

	var status string
	var amount int
	f.server.db.QueryRow("SELECT status, verified_amount_cents FROM swap_rebates WHERE id = ?", rebateID).Scan(&status, &amount)
	if status != "verified" || amount != 400 {
		t.Fatalf("rebate = %s/%d, want verified/400", status, amount)
	}
	var spent int
	f.server.db.QueryRow("SELECT budget_spent_cents FROM brand_deals WHERE id = ?", dealID).Scan(&spent)
	if spent != 400+150 {
		t.Fatalf("budget_spent = %d, want 550 (debited once)", spent)
	}
	var unsettled int
	f.server.db.QueryRow("SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND settled_at IS NULL", eventID).Scan(&unsettled)
	if unsettled != 0 {
		t.Fatalf("claim still unsettled after a successful settle")
	}
}

// =============================================================================
// Build requirement 5: durable trips.
// =============================================================================

func TestListClear_SnapshotsTripBeforeClearing(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Oatly", "Oat Milk", "64 oz", "sku_swap", 0)
	eventID := f.accept(t, f.userID, dealID)
	f.server.db.Exec("INSERT INTO list_items (user_id, name, department, checked) VALUES (?, 'Oat Milk', 'Dairy & Eggs', 1)", f.userID)

	rr := doRequest(f.server.handleListClear, "POST", "/api/list/clear", nil, f.cookies)
	if rr.Code != http.StatusOK {
		t.Fatalf("clear: %d %s", rr.Code, rr.Body.String())
	}
	tripID, _ := parseJSON(rr)["trip_id"].(float64)
	if tripID == 0 {
		t.Fatalf("clear returned no trip_id: %s", rr.Body.String())
	}
	var owner, product, size string
	var deadlineOK bool
	if err := f.server.db.QueryRow(`SELECT rebate_user_id, offer_product, offer_size, deadline > accepted_at
		FROM trip_swaps WHERE trip_id = ? AND swap_event_id = ?`, int(tripID), eventID).Scan(&owner, &product, &size, &deadlineOK); err != nil {
		t.Fatalf("trip swap not snapshotted: %v", err)
	}
	if owner != f.userID || product != "Oat Milk" || size != "64 oz" || !deadlineOK {
		t.Fatalf("snapshot = %s/%s/%s deadline ok %v", owner, product, size, deadlineOK)
	}

	// A second clear does not move the acceptance into another trip.
	rr = doRequest(f.server.handleListClear, "POST", "/api/list/clear", nil, f.cookies)
	var rows int
	f.server.db.QueryRow("SELECT COUNT(*) FROM trip_swaps WHERE swap_event_id = ?", eventID).Scan(&rows)
	if rows != 1 {
		t.Fatalf("acceptance snapshotted %d times, want 1", rows)
	}
	if again, _ := parseJSON(rr)["trip_id"].(float64); again != tripID {
		t.Fatalf("second clear trip_id = %v, want the same trip %v", again, tripID)
	}
}

func TestSnapshotTrip_ConcurrentClearsPutEachAcceptanceInOneTrip(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0)
	eventID := f.accept(t, f.userID, dealID)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); snapshotTrip(f.server.db, f.userID) }()
	}
	wg.Wait()
	var rows int
	f.server.db.QueryRow("SELECT COUNT(*) FROM trip_swaps WHERE swap_event_id = ?", eventID).Scan(&rows)
	if rows != 1 {
		t.Fatalf("acceptance in %d trips, want 1", rows)
	}
}

func scanTripReceipt(f receiptFixture, cookies []*http.Cookie, image string, tripID int) map[string]interface{} {
	body := map[string]interface{}{"text": "", "is_receipt": true, "images": []string{image}}
	if tripID > 0 {
		body["trip_id"] = tripID
	}
	rr := doRequest(f.server.handleParseAndAdd, "POST", "/api/list/parse", body, cookies)
	out := parseJSON(rr)
	out["_code"] = float64(rr.Code)
	return out
}

func TestReceiptScan_UsesTripAndPaysTheRebateOwner(t *testing.T) {
	f := newReceiptFixture(t)
	f.server.config.AnthropicAPIKey = "test"
	f.server.parseReceipt = func(string, []string, []ListItem) ([]string, error) { return nil, nil }
	enhanced := make(chan int, 2)
	f.server.receiptEnhancer = func(userID string, receiptID int, _ []string, _ []string) { enhanced <- receiptID }

	// A housemate accepted the swap; the scanner is in the same household.
	var hh int
	f.server.db.QueryRow("INSERT INTO households DEFAULT VALUES RETURNING id").Scan(&hh)
	mate := uniqueReceiptTestUser()
	f.server.db.Exec("INSERT INTO users (id, household_id) VALUES (?, ?)", mate, hh)
	f.server.db.Exec("UPDATE users SET household_id = ? WHERE id = ?", hh, f.userID)
	f.server.db.Exec("INSERT INTO household_members (household_id, user_id) VALUES (?, ?), (?, ?)", hh, f.userID, hh, mate)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0)
	eventID := f.accept(t, mate, dealID)

	tripID, err := snapshotTrip(f.server.db, f.userID)
	if err != nil || tripID == 0 {
		t.Fatalf("snapshotTrip = %d, %v", tripID, err)
	}
	out := scanTripReceipt(f, f.cookies, "img-trip-1", tripID)
	if out["_code"] != float64(201) || out["trip_id"] != float64(tripID) {
		t.Fatalf("scan = %v", out)
	}
	receiptID := <-enhanced
	f.server.db.Exec("UPDATE receipts SET transaction_date = ? WHERE id = ?", todayUTC(), receiptID)
	f.line(t, receiptID, "OATLY OAT MILK", 450)
	if n := f.server.verifySwapPurchases(f.userID, receiptID); n != 1 {
		t.Fatalf("verified %d, want 1", n)
	}
	var claimUser string
	f.server.db.QueryRow("SELECT user_id FROM swap_claims WHERE swap_event_id = ? AND status = 'verified'", eventID).Scan(&claimUser)
	if claimUser != mate {
		t.Fatalf("claim belongs to %q, want the rebate owner %q", claimUser, mate)
	}

	// The same photo again returns the existing result, not a new upload,
	// and does not spend a scan slot.
	again := scanTripReceipt(f, f.cookies, "img-trip-1", tripID)
	if again["action"] != "receipt_duplicate" || again["receipt_id"] != float64(receiptID) || again["swaps_verified"] != float64(1) {
		t.Fatalf("replay = %v, want the existing receipt %d with 1 swap verified", again, receiptID)
	}
}

func TestReceiptScan_OtherHouseholdsTripIsRefused(t *testing.T) {
	f := newReceiptFixture(t)
	f.server.config.AnthropicAPIKey = "test"
	f.server.parseReceipt = func(string, []string, []ListItem) ([]string, error) {
		t.Fatal("parser must not run for a trip the caller cannot see")
		return nil, nil
	}
	other := newReceiptFixture(t)
	other.server = f.server
	otherUser := uniqueReceiptTestUser()
	f.server.db.Exec("INSERT INTO users (id) VALUES (?)", otherUser)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0)
	f.accept(t, otherUser, dealID)
	tripID, _ := snapshotTrip(f.server.db, otherUser)
	if tripID == 0 {
		t.Fatal("no trip")
	}
	out := scanTripReceipt(f, f.cookies, "img-foreign", tripID)
	if out["_code"] != float64(404) {
		t.Fatalf("foreign trip scan = %v, want 404", out)
	}
}

func TestReceiptScan_DuplicateDoesNotSpendASlot(t *testing.T) {
	f := newReceiptFixture(t)
	f.server.config.AnthropicAPIKey = "test"
	f.server.parseReceipt = func(string, []string, []ListItem) ([]string, error) { return nil, nil }
	f.server.receiptEnhancer = func(string, int, []string, []string) {}
	if out := scanTripReceipt(f, f.cookies, "img-dup-slot", 0); out["_code"] != float64(201) {
		t.Fatalf("first scan = %v", out)
	}
	for i := 0; i < receiptSlotsPerDay+1; i++ {
		if out := scanTripReceipt(f, f.cookies, "img-dup-slot", 0); out["action"] != "receipt_duplicate" {
			t.Fatalf("replay %d = %v, want receipt_duplicate", i, out)
		}
	}
	if out := scanTripReceipt(f, f.cookies, "img-dup-slot-2", 0); out["_code"] != float64(201) {
		t.Fatalf("a new receipt after replays = %v, want 201 (replays spent no slots)", out)
	}
}

// =============================================================================
// FIX_LIST row 31: a replayed list photo adds nothing.
// =============================================================================

func TestImageParse_ReplayedPhotoDoesNotRaiseQuantities(t *testing.T) {
	f := newReceiptFixture(t)
	f.server.config.AnthropicAPIKey = "test"
	calls := 0
	f.server.parseItems = func(_, _ string, _ []string) ([]ParsedItem, error) {
		calls++
		return []ParsedItem{{Name: "Eggs", Department: "Dairy & Eggs", Quantity: 1}}, nil
	}
	body := map[string]interface{}{"text": "", "images": []string{"list-photo-bytes"}}
	rr := doRequest(f.server.handleParseAndAdd, "POST", "/api/list/parse", body, f.cookies)
	if rr.Code != http.StatusCreated {
		t.Fatalf("first: %d %s", rr.Code, rr.Body.String())
	}
	rr = doRequest(f.server.handleParseAndAdd, "POST", "/api/list/parse", body, f.cookies)
	if rr.Code != http.StatusOK {
		t.Fatalf("replay: %d %s", rr.Code, rr.Body.String())
	}
	var resp ParseResponse
	json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp.Action != "photo_duplicate" || len(resp.Items) != 0 {
		t.Fatalf("replay response = %+v", resp)
	}
	var qty, rows int
	f.server.db.QueryRow("SELECT COUNT(*), COALESCE(MAX(quantity),0) FROM list_items WHERE user_id = ? AND name = 'Eggs'", f.userID).Scan(&rows, &qty)
	if rows != 1 || qty != 1 {
		t.Fatalf("after replay: %d rows, quantity %d; want 1 row at quantity 1", rows, qty)
	}
	if calls != 1 {
		t.Fatalf("model called %d times, want 1", calls)
	}

	// The same photo with different words is a different request.
	body["text"] = "what am I missing"
	rr = doRequest(f.server.handleParseAndAdd, "POST", "/api/list/parse", body, f.cookies)
	if rr.Code != http.StatusCreated {
		t.Fatalf("new text: %d", rr.Code)
	}
}

func TestImageParse_FailedParseReleasesThePhoto(t *testing.T) {
	f := newReceiptFixture(t)
	f.server.config.AnthropicAPIKey = "test"
	fail := true
	f.server.parseItems = func(_, _ string, _ []string) ([]ParsedItem, error) {
		if fail {
			return nil, fmt.Errorf("provider down")
		}
		return []ParsedItem{{Name: "Eggs", Department: "Dairy & Eggs", Quantity: 1}}, nil
	}
	body := map[string]interface{}{"text": "", "images": []string{"retry-photo"}}
	if rr := doRequest(f.server.handleParseAndAdd, "POST", "/api/list/parse", body, f.cookies); rr.Code < 400 {
		t.Fatalf("failing parse returned %d", rr.Code)
	}
	fail = false
	rr := doRequest(f.server.handleParseAndAdd, "POST", "/api/list/parse", body, f.cookies)
	if rr.Code != http.StatusCreated || !strings.Contains(rr.Body.String(), "Eggs") {
		t.Fatalf("retry after failure: %d %s", rr.Code, rr.Body.String())
	}
}
