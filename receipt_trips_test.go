package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// =============================================================================
// FIX_LIST row 8: a receipt line proves a swap only when brand, product, pack
// size, store and date all match. Missing evidence goes to the shopper's
// review; a contradiction is never proof, whatever the shopper says.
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
	with := func(f func(*swapCandidate)) swapCandidate { s := sw; f(&s); return s }
	good := receiptFacts{StoreName: "KROGER #412", TransactionDate: "2026-12-11", TotalCents: 2345, KnownBrands: []string{"Silk", "Oatly", "All"}}
	line := func(text string, price int) lineCandidate {
		return lineCandidate{ID: 1, PriceCents: price, RawText: text}
	}
	confirmed := func(text string, reviewEvent int) lineCandidate {
		return lineCandidate{ID: 1, PriceCents: 499, RawText: text, ShopperConfirmed: true, ReviewEventID: reviewEvent}
	}
	cases := []struct {
		name string
		sw   swapCandidate
		ln   lineCandidate
		rc   receiptFacts
		want matchVerdict
	}{
		{"brand product size store date", sw, line("OATLY OAT MILK 64OZ", 499), good, matchProven},
		{"brand only goes to review", sw, line("OATLY CHOC MILK 64OZ", 499), good, matchReview},
		{"neither brand nor product is not this product", sw, line("SILK CHOC MILK 64OZ", 499), good, matchNone},
		{"abbreviated product goes to review", sw, line("OATLY OAT MLK 64OZ", 499), good, matchReview},
		{"product without brand goes to review", sw, line("OAT MILK 64OZ", 499), good, matchReview},
		{"another known brand is not this product", sw, line("SILK OAT MILK 64OZ", 499), good, matchNone},
		{"another known brand never verifies on a yes", sw, confirmed("SILK OAT MILK 64OZ", 1), good, matchNone},
		{"the competitor is not this product", with(func(s *swapCandidate) { s.Competitor = "Silk Oat Milk" }), line("SILK OATMILK 64OZ", 499), receiptFacts{StoreName: "Kroger", TransactionDate: "2026-12-11", TotalCents: 2345}, matchNone},
		{"the competitor's brand word alone is not this product", with(func(s *swapCandidate) { s.Competitor = "Silk Oat Milk" }), confirmed("SILK OAT MLK 64OZ", 1), receiptFacts{StoreName: "Kroger", TransactionDate: "2026-12-11", TotalCents: 2345}, matchNone},
		{"a short known brand is ignored", sw, line("ALL OATLY OAT MILK 64OZ", 499), good, matchProven},
		{"a 12-pack prints as 12PK", with(func(s *swapCandidate) { s.Size = "12-pack" }), line("OATLY OAT MILK 12PK", 499), good, matchProven},
		{"missing pack size goes to review", sw, line("OATLY OAT MILK", 499), good, matchReview},
		{"another pack size is not this product", sw, line("OATLY OAT MILK 32OZ", 499), good, matchNone},
		{"18 oz never proves 8 oz", with(func(s *swapCandidate) { s.Size = "8 oz" }), line("OATLY OAT MILK 18OZ", 499), good, matchNone},
		{"8 fl oz is printed as 8OZ", with(func(s *swapCandidate) { s.Size = "8 fl oz" }), line("OATLY OAT MILK 8OZ", 499), good, matchProven},
		{"decimal pack size", with(func(s *swapCandidate) { s.Size = "1.5 lb" }), line("OATLY OAT MILK 1.5LB", 499), good, matchProven},
		{"unreadable deal size goes to review", with(func(s *swapCandidate) { s.Size = "family size" }), line("OATLY OAT MILK 64OZ", 499), good, matchReview},
		{"unrelated line", sw, line("BANANAS", 59), good, matchNone},
		{"unpriced line proves nothing", sw, line("OATLY OAT MILK 64OZ", 0), good, matchNone},
		{"other store", sw, line("OATLY OAT MILK 64OZ", 499), receiptFacts{StoreName: "Safeway", TransactionDate: "2026-12-11", TotalCents: 2345}, matchNone},
		{"unknown store goes to review", sw, line("OATLY OAT MILK 64OZ", 499), receiptFacts{TransactionDate: "2026-12-11", TotalCents: 2345}, matchReview},
		{"no trip store skips the store check", with(func(s *swapCandidate) { s.StoreName = "" }), line("OATLY OAT MILK 64OZ", 499), receiptFacts{TransactionDate: "2026-12-11", TotalCents: 2345}, matchProven},
		{"bought before accepting", sw, line("OATLY OAT MILK 64OZ", 499), receiptFacts{StoreName: "Kroger", TransactionDate: "2026-12-01", TotalCents: 2345}, matchNone},
		{"bought after the deadline", sw, line("OATLY OAT MILK 64OZ", 499), receiptFacts{StoreName: "Kroger", TransactionDate: "2026-12-30", TotalCents: 2345}, matchNone},
		{"a receipt without its date proves nothing", sw, line("OATLY OAT MILK 64OZ", 499), receiptFacts{StoreName: "Kroger", TotalCents: 2345}, matchNone},
		{"a receipt without its total proves nothing", sw, line("OATLY OAT MILK 64OZ", 499), receiptFacts{StoreName: "Kroger", TransactionDate: "2026-12-11"}, matchNone},
		{"a date not in canonical form proves nothing (final review A)", sw, line("OATLY OAT MILK 64OZ", 499), receiptFacts{StoreName: "Kroger", TransactionDate: "12/11/26", TotalCents: 2345}, matchNone},
		// Owner decision 2026-12-14 (final review H): on or after the
		// acceptance in the shopper's local date, after its minute when the
		// receipt prints a time, with no earlier-day slack.
		{"bought the day before accepting", sw, line("OATLY OAT MILK 64OZ", 499), receiptFacts{StoreName: "Kroger", TransactionDate: "2026-12-09", TotalCents: 2345}, matchNone},
		{"bought the same day before the accept time", sw, line("OATLY OAT MILK 64OZ", 499), receiptFacts{StoreName: "Kroger", TransactionDate: "2026-12-10", TransactionTime: "14:59", TotalCents: 2345}, matchNone},
		{"bought the same day after accepting", sw, line("OATLY OAT MILK 64OZ", 499), receiptFacts{StoreName: "Kroger", TransactionDate: "2026-12-10", TransactionTime: "15:00", TotalCents: 2345}, matchProven},
		{"bought the same day, no time printed", sw, line("OATLY OAT MILK 64OZ", 499), receiptFacts{StoreName: "Kroger", TransactionDate: "2026-12-10", TotalCents: 2345}, matchProven},
		{"the shopper's local evening is the day before in UTC", with(func(s *swapCandidate) { s.AcceptedAt, s.AcceptOffset = time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC), -300 }),
			line("OATLY OAT MILK 64OZ", 499), receiptFacts{StoreName: "Kroger", TransactionDate: "2026-12-10", TransactionTime: "21:30", TotalCents: 2345}, matchProven},
		{"before the accept time in the shopper's local time", with(func(s *swapCandidate) { s.AcceptedAt, s.AcceptOffset = time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC), -300 }),
			line("OATLY OAT MILK 64OZ", 499), receiptFacts{StoreName: "Kroger", TransactionDate: "2026-12-10", TransactionTime: "20:00", TotalCents: 2345}, matchNone},
		{"the day before the shopper's local date", with(func(s *swapCandidate) { s.AcceptOffset = 600 }), // accepted 01:00 on Dec 11 local
			line("OATLY OAT MILK 64OZ", 499), receiptFacts{StoreName: "Kroger", TransactionDate: "2026-12-10", TotalCents: 2345}, matchNone},
		// Final review E: whole words however spaced, and the competitor even
		// when it shares the offer's brand.
		{"a spaced competitor name is the competitor", with(func(s *swapCandidate) { s.Brand, s.Product, s.Size, s.Competitor = "Bubly", "Sparkling Water", "", "LaCroix Sparkling Water" }),
			confirmed("LA CROIX SPARKLING WATER", 1), good, matchNone},
		{"an in-brand competitor is the competitor", with(func(s *swapCandidate) { s.Brand, s.Product, s.Size, s.Competitor = "Acme", "Organic Milk", "", "Acme Whole Milk" }),
			confirmed("ACME WHOLE MILK", 1), good, matchNone},
		{"a competitor the offer's own name contains is not checked", with(func(s *swapCandidate) { s.Brand, s.Product, s.Size, s.Competitor = "Oatly", "Oat Milk Barista", "", "Oatly Oat Milk" }),
			line("OATLY OAT MILK BARISTA", 499), good, matchProven},
		{"goat milk is not oat milk", sw, line("OATLY GOAT MILK 64OZ", 499), good, matchReview},
		{"no deal size skips the size check", with(func(s *swapCandidate) { s.Size = "" }), line("OATLY OAT MILK", 499), good, matchProven},
		{"shopper confirmed the line flagged for this swap", sw, confirmed("OATLY OAT MLK", 1), good, matchProven},
		{"shopper confirmed the server's own match naming brand and product", sw, lineCandidate{ID: 1, PriceCents: 499, RawText: "OAT MILK 64OZ", MatchedName: "Oatly Oat Milk", ShopperConfirmed: true}, good, matchProven},
		{"shopper confirmed a server match naming another product", sw, lineCandidate{ID: 1, PriceCents: 499, RawText: "OATLY MLK 64OZ", MatchedName: "Oatly Chocolate Milk", ShopperConfirmed: true}, good, matchReview},
		{"shopper confirmed a server match without the brand", sw, lineCandidate{ID: 1, PriceCents: 499, RawText: "OAT MILK 64OZ", MatchedName: "Oat Milk", ShopperConfirmed: true}, good, matchReview},
		{"shopper confirmed a line flagged for another swap", sw, confirmed("OATLY OAT MLK", 2), good, matchReview},
		{"shopper confirmation never beats another store", sw, confirmed("OATLY OAT MLK", 1), receiptFacts{StoreName: "Safeway", TransactionDate: "2026-12-11", TotalCents: 2345}, matchNone},
		{"brand-only line verifies on the shopper's yes (owner decision)", sw, confirmed("OATLY CHOC MILK 64OZ", 1), good, matchProven},
		{"brand-only line with another pack size never verifies", sw, confirmed("OATLY CHOC MILK 32OZ", 1), good, matchNone},
		{"shopper confirmation never beats a line without brand or product", sw, confirmed("SILK CHOC MILK 64OZ", 1), good, matchNone},
		{"shopper confirmation never beats another pack size", sw, confirmed("OATLY OAT MILK 32OZ", 1), good, matchNone},
		{"shopper confirmation never beats a date out of window", sw, confirmed("OATLY OAT MLK", 1), receiptFacts{StoreName: "Kroger", TransactionDate: "2026-11-01", TotalCents: 2345}, matchNone},
		{"unconfirmed abbreviation-database match is only reviewed", sw, lineCandidate{ID: 1, PriceCents: 499, RawText: "OTLY OTMLK 64OZ", MatchedName: "Oatly Oat Milk"}, good, matchNone},
		{"confirmed abbreviation-database match proves it", sw, lineCandidate{ID: 1, PriceCents: 499, RawText: "OTLY OTMLK 64OZ", MatchedName: "Oatly Oat Milk", ShopperConfirmed: true}, good, matchProven},
		{"a review label never stands in for the printed product", sw, lineCandidate{ID: 1, PriceCents: 499, RawText: "OTLY OTMLK 64OZ", MatchedName: "Oatly Oat Milk 64 oz", ShopperConfirmed: true, ReviewEventID: 1}, good, matchNone},
		{"confirmed match never beats another pack size", sw, lineCandidate{ID: 1, PriceCents: 499, RawText: "OTLY OTMLK 32OZ", MatchedName: "Oatly Oat Milk", ShopperConfirmed: true}, good, matchNone},
		{"empty brand and product match nothing", swapCandidate{EventID: 1, AcceptedAt: sw.AcceptedAt, Deadline: sw.Deadline}, line("ANYTHING", 499), good, matchNone},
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

func TestAbbreviates(t *testing.T) {
	cases := []struct {
		short, word string
		want        bool
	}{
		{"lt", "light", true},
		{"mlk", "milk", true},
		{"milk", "milk", true},
		{"m", "milk", false},       // one letter says nothing
		{"oatly", "oat", false},    // longer than the word
		{"choc", "milk", false},    // another word
		{"lm", "milk", false},      // must start with the same letter
		{"mkl", "milk", false},     // letters out of order
		{"organic", "orig", false}, // longer than the word
	}
	for _, c := range cases {
		if got := abbreviates(c.short, c.word); got != c.want {
			t.Errorf("abbreviates(%q, %q) = %v, want %v", c.short, c.word, got, c.want)
		}
	}
}

func TestProductEvidence(t *testing.T) {
	cases := []struct {
		raw, brand, product string
		want                int
	}{
		{"OATLY OAT MILK 64OZ", "Oatly", "Oat Milk", productPrinted},
		{"OATLYOATMILK", "Oatly", "Oat Milk", productPrinted},
		{"HELLMANNS LT MAYO", "Hellmanns", "Light Mayo", productAbbrev},
		{"HELLMANNS REAL MAYO", "Hellmanns", "Light Mayo", productAbsent},
		{"OATLY CHOC MILK", "Oatly", "Oat Milk", productAbsent},
		{"ANYTHING", "Oatly", "", productAbsent},
	}
	for _, c := range cases {
		if got := productEvidence(c.raw, c.brand, c.product); got != c.want {
			t.Errorf("productEvidence(%q, %q, %q) = %d, want %d", c.raw, c.brand, c.product, got, c.want)
		}
	}
}

func TestPackSizeEvidence(t *testing.T) {
	cases := []struct {
		raw, size string
		want      int
	}{
		{"MILK 64OZ", "64 oz", sizeMatch},
		{"MILK 64 FL OZ", "64 fl oz", sizeMatch},
		{"MILK 64OZ", "64 fl oz", sizeMatch},
		{"MILK 18OZ", "8 oz", sizeMismatch},
		{"MILK 8OZ", "18 oz", sizeMismatch},
		{"EGGS 12CT", "12 pack", sizeMatch},
		{"EGGS 18CT", "12 count", sizeMismatch},
		{"MILK 1.50LB", "1.5 lb", sizeMatch},
		{"MILK", "64 oz", sizeMissing},
		{"MILK 2LB", "64 oz", sizeMissing}, // another unit is no evidence either way
		{"MILK 64OZ", "", sizeMatch},
		{"MILK 64OZ", "large", sizeMissing},
	}
	for _, c := range cases {
		if got := packSizeEvidence(c.raw, c.size); got != c.want {
			t.Errorf("packSizeEvidence(%q, %q) = %d, want %d", c.raw, c.size, got, c.want)
		}
	}
}

func TestAssignLines_MostSpecificFirstAndOneReviewLinePerSwap(t *testing.T) {
	base := testSwapCandidate()
	base.Size, base.StoreName = "", ""
	plain := base
	plain.EventID = 1
	barista := base
	barista.EventID, barista.Product = 2, "Oat Milk Barista"
	mayo := base
	mayo.EventID, mayo.Brand, mayo.Product = 3, "Hellmanns", "Light Mayo"
	rc := receiptFacts{TransactionDate: "2026-12-11", TotalCents: 2345}
	lines := []lineCandidate{
		{ID: 10, PriceCents: 400, RawText: "OATLY OAT MILK BARISTA"},
		{ID: 11, PriceCents: 350, RawText: "OATLY OAT MILK"},
		{ID: 12, PriceCents: 500, RawText: "HELLMANNS LT MAYO"},
		{ID: 13, PriceCents: 500, RawText: "HELLMANNS LT MAYO"},
	}
	proven, review := assignLines([]swapCandidate{plain, barista, mayo}, lines, rc)
	got := map[int]int{}
	for _, a := range proven {
		got[a.swap.EventID] = a.line.ID
	}
	if got[2] != 10 || got[1] != 11 || len(proven) != 2 {
		t.Fatalf("proven = %v, want barista->10 and plain->11", got)
	}
	if len(review) != 1 || review[0].swap.EventID != 3 || review[0].line.ID != 12 {
		t.Fatalf("review = %+v, want mayo flagged on line 12 only", review)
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
	return receiptFixture{server: server}.withUser(t)
}

// withUser adds a fresh signed-in user on the same server.
func (f receiptFixture) withUser(t *testing.T) receiptFixture {
	t.Helper()
	userID := uniqueReceiptTestUser()
	if _, err := f.server.db.Exec("INSERT INTO users (id) VALUES (?)", userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	token, _ := f.server.sessions.CreateSession(userID, "", "clerk")
	return receiptFixture{server: f.server, userID: userID, cookies: []*http.Cookie{{Name: "session", Value: token}}}
}

// household puts every user in one new household.
func (f receiptFixture) household(t *testing.T, users ...string) int {
	t.Helper()
	var hh int
	if err := f.server.db.QueryRow("INSERT INTO households DEFAULT VALUES RETURNING id").Scan(&hh); err != nil {
		t.Fatalf("insert household: %v", err)
	}
	for _, u := range users {
		f.server.db.Exec("UPDATE users SET household_id = ? WHERE id = ?", hh, u)
		if _, err := f.server.db.Exec("INSERT INTO household_members (household_id, user_id) VALUES (?, ?)", hh, u); err != nil {
			t.Fatalf("insert member: %v", err)
		}
	}
	return hh
}

// leave takes userID out of its household.
func (f receiptFixture) leave(t *testing.T, userID string) {
	t.Helper()
	f.server.db.Exec("UPDATE users SET household_id = NULL WHERE id = ?", userID)
	f.server.db.Exec("DELETE FROM household_members WHERE user_id = ?", userID)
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

// item puts an item on userID's list.
func (f receiptFixture) item(t *testing.T, userID, name string, checked bool) int {
	t.Helper()
	c := 0
	if checked {
		c = 1
	}
	var id int
	if err := f.server.db.QueryRow("INSERT INTO list_items (user_id, name, department, checked) VALUES (?, ?, 'Dairy & Eggs', ?) RETURNING id",
		userID, name, c).Scan(&id); err != nil {
		t.Fatalf("insert item: %v", err)
	}
	return id
}

// accept records userID accepting dealID on a new checked item of their list.
func (f receiptFixture) accept(t *testing.T, userID string, dealID int) int {
	t.Helper()
	return f.acceptOn(t, userID, dealID, f.item(t, userID, fmt.Sprintf("item-%d", dealID), true))
}

func (f receiptFixture) acceptOn(t *testing.T, userID string, dealID, itemID int) int {
	t.Helper()
	var id int
	if err := f.server.db.QueryRow(`INSERT INTO swap_events (user_id, deal_id, item_id, action) VALUES (?, ?, ?, 'accepted') RETURNING id`,
		userID, dealID, itemID).Scan(&id); err != nil {
		t.Fatalf("insert accept: %v", err)
	}
	return id
}

// pendingRebate adds the pending_purchase rebate a fully_free accept makes.
func (f receiptFixture) pendingRebate(t *testing.T, userID string, eventID, dealID int) int {
	t.Helper()
	var id int
	if err := f.server.db.QueryRow(`INSERT INTO swap_rebates (user_id, swap_event_id, deal_id, amount_cents, status)
		VALUES (?, ?, ?, 1000, 'pending_purchase') RETURNING id`, userID, eventID, dealID).Scan(&id); err != nil {
		t.Fatalf("insert rebate: %v", err)
	}
	return id
}

// receipt stores a receipt with no trip: a receipt saved before trips.
func (f receiptFixture) receipt(t *testing.T, store, date string) int {
	t.Helper()
	return f.tripReceipt(t, 0, store, date)
}

// tripReceipt stores a receipt on tripID, sent in the user's household (0:
// a receipt saved before trips, which has neither), with its own total, as
// the extraction reads one.
func (f receiptFixture) tripReceipt(t *testing.T, tripID int, store, date string) int {
	t.Helper()
	var householdID int64
	if tripID != 0 {
		householdID = getUserHouseholdID(f.server.db, f.userID)
	}
	var id int
	if err := f.server.db.QueryRow(`INSERT INTO receipts (user_id, image_hash, store_name, transaction_date, trip_id, household_id, total_cents)
		VALUES (?, ?, ?, ?, NULLIF(?, 0), NULLIF(?, 0), ?) RETURNING id`,
		f.userID, fmt.Sprintf("h-%d", time.Now().UnixNano()), store, date, tripID, householdID, 1000+atomic.AddInt64(&fixtureReceiptTotal, 1)).Scan(&id); err != nil {
		t.Fatalf("insert receipt: %v", err)
	}
	return id
}

// fixtureReceiptTotal gives each fixture receipt its own total, so two of
// them are never one purchase by accident.
var fixtureReceiptTotal int64

// extracted dates receiptID today and gives it its own total, as the
// structured extraction does for a scanned receipt.
func (f receiptFixture) extracted(t *testing.T, receiptID int) {
	t.Helper()
	if _, err := f.server.db.Exec("UPDATE receipts SET transaction_date = ?, total_cents = ? WHERE id = ?",
		todayUTC(), 1000+atomic.AddInt64(&fixtureReceiptTotal, 1), receiptID); err != nil {
		t.Fatalf("extract receipt: %v", err)
	}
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

func (f receiptFixture) confirm(t *testing.T, receiptID, lineID int, yes bool) map[string]interface{} {
	t.Helper()
	rr := doRequest(f.server.handleReceiptRouting, "POST", fmt.Sprintf("/api/receipts/%d/confirm", receiptID),
		map[string]interface{}{"confirmations": []map[string]interface{}{{"line_item_id": lineID, "confirmed": yes}}}, f.cookies)
	if rr.Code != http.StatusOK {
		t.Fatalf("confirm: %d %s", rr.Code, rr.Body.String())
	}
	return parseJSON(rr)
}

func (f receiptFixture) count(t *testing.T, q string, args ...interface{}) int {
	t.Helper()
	var n int
	if err := f.server.db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", q, err)
	}
	return n
}

func (f receiptFixture) spent(t *testing.T, dealID int) int {
	return f.count(t, "SELECT budget_spent_cents FROM brand_deals WHERE id = ?", dealID)
}

func (f receiptFixture) rebate(t *testing.T, rebateID int) (string, int) {
	t.Helper()
	var status string
	var amount int
	f.server.db.QueryRow("SELECT status, verified_amount_cents FROM swap_rebates WHERE id = ?", rebateID).Scan(&status, &amount)
	return status, amount
}

func todayUTC() string { return time.Now().UTC().Format("2006-01-02") }

// testReceiptImage turns a test's image label into canonical base64, which
// receipt scans require; a label that already is canonical base64 or a data
// URL is kept.
func testReceiptImage(label string) string {
	if strings.HasPrefix(label, "data:") {
		return label
	}
	if _, err := base64.StdEncoding.Strict().DecodeString(label); err == nil && label != "" {
		return label
	}
	return base64.StdEncoding.EncodeToString([]byte(label))
}

// --- Row 8 against the database -------------------------------------------

func TestVerifySwapPurchases_AbbreviatedLineGoesToReviewThenVerifiesOnYes(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Hellmanns", "Light Mayo", "", "sku_swap", 0)
	eventID := f.accept(t, f.userID, dealID)
	receiptID := f.receipt(t, "", todayUTC())
	lineID := f.line(t, receiptID, "HELLMANNS LT MAYO", 549)

	if n := f.server.verifySwapPurchases(f.userID, receiptID); n != 0 {
		t.Fatalf("an abbreviated line verified %d swaps on its own, want 0", n)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ?", eventID); n != 0 {
		t.Fatalf("claims = %d, want 0", n)
	}
	var conf, matched string
	var reviewEvent int
	f.server.db.QueryRow("SELECT confidence, matched_name, COALESCE(review_swap_event_id, 0) FROM receipt_line_items WHERE id = ?", lineID).
		Scan(&conf, &matched, &reviewEvent)
	if conf != "low" || matched == "" || reviewEvent != eventID {
		t.Fatalf("line not sent to review: confidence=%q matched=%q review_event=%d", conf, matched, reviewEvent)
	}

	if sv := f.confirm(t, receiptID, lineID, true)["swaps_verified"]; sv != float64(1) {
		t.Fatalf("swaps_verified after the shopper's yes = %v, want 1", sv)
	}
	f.confirm(t, receiptID, lineID, true) // replay
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ?", eventID); n != 1 {
		t.Fatalf("claims after a replayed confirm = %d, want 1", n)
	}
}

// Owner decision 2026-12-13: a brand-only line plus the shopper's explicit
// yes verifies, fully_free included; it never verifies on its own.
func TestVerifySwapPurchases_BrandOnlyFullyFreeLineVerifiesOnlyOnYes(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Hellmanns", "Light Mayo", "", "fully_free", 1000)
	eventID := f.accept(t, f.userID, dealID)
	rebateID := f.pendingRebate(t, f.userID, eventID, dealID)
	receiptID := f.receipt(t, "", todayUTC())
	lineID := f.line(t, receiptID, "HELLMANNS REAL MAYO", 549)

	if n := f.server.verifySwapPurchases(f.userID, receiptID); n != 0 {
		t.Fatalf("a brand-only line verified %d swaps on its own, want 0", n)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM receipt_line_items WHERE id = ? AND review_swap_event_id = ?", lineID, eventID); n != 1 {
		t.Fatal("the brand-only line was not offered for review")
	}
	if s, _ := f.rebate(t, rebateID); s != "pending_purchase" || f.spent(t, dealID) != 0 {
		t.Fatalf("money moved before the shopper's yes: rebate %s spent %d", s, f.spent(t, dealID))
	}

	if sv := f.confirm(t, receiptID, lineID, true)["swaps_verified"]; sv != float64(1) {
		t.Fatalf("swaps_verified after yes = %v, want 1", sv)
	}
	if s, a := f.rebate(t, rebateID); s != "verified" || a != 549 {
		t.Fatalf("rebate = %s/%d, want verified/549", s, a)
	}
	if got := f.spent(t, dealID); got != 549+150 {
		t.Fatalf("spent = %d, want 699", got)
	}
}

func TestVerifySwapPurchases_BrandOnlyLineWithAnotherSizeIsNeverReviewed(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Hellmanns", "Light Mayo", "30 oz", "fully_free", 1000)
	eventID := f.accept(t, f.userID, dealID)
	receiptID := f.receipt(t, "", todayUTC())
	lineID := f.line(t, receiptID, "HELLMANNS REAL MAYO 15OZ", 549)

	f.server.verifySwapPurchases(f.userID, receiptID)
	if n := f.count(t, "SELECT COUNT(*) FROM receipt_line_items WHERE id = ? AND review_swap_event_id IS NOT NULL", lineID); n != 0 {
		t.Fatal("a line with another pack size was offered for review")
	}
	f.confirm(t, receiptID, lineID, true)
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ?", eventID); n != 0 {
		t.Fatalf("claims = %d, want 0", n)
	}
}

func TestVerifySwapPurchases_RejectedReviewLineIsNotFlaggedAgain(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Hellmanns", "Light Mayo", "", "sku_swap", 0)
	f.accept(t, f.userID, dealID)
	receiptID := f.receipt(t, "", todayUTC())
	lineID := f.line(t, receiptID, "HELLMANNS LT MAYO", 549)
	f.server.verifySwapPurchases(f.userID, receiptID)

	f.confirm(t, receiptID, lineID, false)
	f.server.verifySwapPurchases(f.userID, receiptID)
	var conf string
	f.server.db.QueryRow("SELECT confidence FROM receipt_line_items WHERE id = ?", lineID).Scan(&conf)
	if conf != "rejected" {
		t.Fatalf("rejected line came back as %q", conf)
	}
}

// Release review item 1: each claim gets its own positive-priced line, the
// most specific product first, and each rebate is priced by its line alone.
func TestVerifySwapPurchases_DistinctPricedLinesMostSpecificFirst(t *testing.T) {
	f := newReceiptFixture(t)
	plain := f.deal(t, "Oatly", "Oat Milk", "", "fully_free", 1000)
	barista := f.deal(t, "Oatly", "Oat Milk Barista", "", "fully_free", 1000)
	plainEvent := f.accept(t, f.userID, plain)
	baristaEvent := f.accept(t, f.userID, barista)
	plainRebate := f.pendingRebate(t, f.userID, plainEvent, plain)
	baristaRebate := f.pendingRebate(t, f.userID, baristaEvent, barista)
	receiptID := f.receipt(t, "", todayUTC())
	f.line(t, receiptID, "OATLY OAT MILK BARISTA", 400)
	f.line(t, receiptID, "OATLY OAT MILK FREE", 0) // unpriced: proves nothing
	plainLine := f.line(t, receiptID, "OATLY OAT MILK", 350)

	if n := f.server.verifySwapPurchases(f.userID, receiptID); n != 2 {
		t.Fatalf("verified %d, want 2", n)
	}
	if p, ok, err := provenLineForAcceptance(f.server.db, plainEvent); err != nil || !ok || p.LineItemID != plainLine || p.PriceCents != 350 {
		t.Fatalf("plain proven line = %+v ok=%v err=%v, want line %d at 350", p, ok, err, plainLine)
	}
	if s, a := f.rebate(t, baristaRebate); s != "verified" || a != 400 {
		t.Fatalf("barista rebate = %s/%d, want verified/400", s, a)
	}
	if s, a := f.rebate(t, plainRebate); s != "verified" || a != 350 {
		t.Fatalf("plain rebate = %s/%d, want verified/350", s, a)
	}
	if f.spent(t, barista) != 400+150 || f.spent(t, plain) != 350+150 {
		t.Fatalf("spent barista=%d plain=%d, want 550 and 500", f.spent(t, barista), f.spent(t, plain))
	}
}

func TestVerifySwapPurchases_OneUnpricedAndOnePricedLinePayOnce(t *testing.T) {
	f := newReceiptFixture(t)
	a := f.deal(t, "Oatly", "Oat Milk", "", "fully_free", 1000)
	b := f.deal(t, "Oatly", "Oat Milk", "", "fully_free", 1000)
	ea, eb := f.accept(t, f.userID, a), f.accept(t, f.userID, b)
	ra, rb := f.pendingRebate(t, f.userID, ea, a), f.pendingRebate(t, f.userID, eb, b)
	receiptID := f.receipt(t, "", todayUTC())
	f.line(t, receiptID, "OATLY OAT MILK", 0)
	f.line(t, receiptID, "OATLY OAT MILK", 400)

	if n := f.server.verifySwapPurchases(f.userID, receiptID); n != 1 {
		t.Fatalf("verified %d, want 1 (one priced line, one claim)", n)
	}
	sa, _ := f.rebate(t, ra)
	sb, _ := f.rebate(t, rb)
	if (sa == "verified") == (sb == "verified") {
		t.Fatalf("rebates = %s and %s, want exactly one verified", sa, sb)
	}
	if total := f.spent(t, a) + f.spent(t, b); total != 400+150 {
		t.Fatalf("brands debited %d cents, want one $4 rebate plus one fee (550)", total)
	}
}

// --- Release review item 6 and the deploy-time sweep (item 1 of PR 160) ----

func TestSettle_NewClaimSettlesOncePendingRebate(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "fully_free", 1000)
	eventID := f.accept(t, f.userID, dealID)
	rebateID := f.pendingRebate(t, f.userID, eventID, dealID)
	receiptID := f.receipt(t, "", todayUTC())
	f.line(t, receiptID, "OATLY OAT MILK", 400)

	f.server.verifySwapPurchases(f.userID, receiptID)
	f.server.verifySwapPurchases(f.userID, receiptID)
	f.server.retryProvenSettlements()

	if s, a := f.rebate(t, rebateID); s != "verified" || a != 400 {
		t.Fatalf("rebate = %s/%d, want verified/400", s, a)
	}
	if got := f.spent(t, dealID); got != 550 {
		t.Fatalf("spent = %d, want 550 (debited once)", got)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND line_proof = 1", eventID); n != 1 {
		t.Fatal("claim not marked as line proof")
	}
}

func TestSettle_StrandedNewClaimIsRetriedOnce(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "fully_free", 1000)
	eventID := f.accept(t, f.userID, dealID)
	rebateID := f.pendingRebate(t, f.userID, eventID, dealID)
	receiptID := f.receipt(t, "", todayUTC())
	lineID := f.line(t, receiptID, "OATLY OAT MILK", 400)
	// The claim was written by the verified-line path, then the process died.
	if _, err := f.server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at, line_item_id, line_proof)
		VALUES (?, ?, ?, ?, 'verified', NOW(), ?, 1)`, receiptID, eventID, dealID, f.userID, lineID); err != nil {
		t.Fatalf("insert claim: %v", err)
	}
	f.server.retryProvenSettlements()
	f.server.retryProvenSettlements()
	if s, a := f.rebate(t, rebateID); s != "verified" || a != 400 {
		t.Fatalf("rebate = %s/%d, want verified/400", s, a)
	}
	if got := f.spent(t, dealID); got != 550 {
		t.Fatalf("spent = %d, want 550 (debited once)", got)
	}
}

// Owner decision 2026-12-14: a claim written before the verified-line path
// settles as before, by the rule of then: only a confident server match
// naming the product or brand prices it. A line without one proves nothing.
func TestSettle_PrePRClaimSettlesOnlyByTheOldRule(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "fully_free", 1000)
	eventID := f.accept(t, f.userID, dealID)
	rebateID := f.pendingRebate(t, f.userID, eventID, dealID)
	receiptID := f.receipt(t, "", todayUTC())
	lineID := f.line(t, receiptID, "OATLY BRAND ANYTHING", 900)
	if _, err := f.server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at, line_item_id)
		VALUES (?, ?, ?, ?, 'verified', NOW(), ?)`, receiptID, eventID, dealID, f.userID, lineID); err != nil {
		t.Fatalf("insert legacy claim: %v", err)
	}
	f.server.retryProvenSettlements()
	if s, _ := f.rebate(t, rebateID); s != "pending_purchase" {
		t.Fatalf("a claim without a qualifying line settled the rebate: %s", s)
	}
	if got := f.spent(t, dealID); got != 0 {
		t.Fatalf("a claim without a qualifying line debited the brand %d cents", got)
	}
	// Nor can the shopper-triggered verify use it.
	if res, err := f.server.verifyFullyFreeRebate(f.userID, rebateID); err != nil || res.outcome != ffNoProof {
		t.Fatalf("verify on a claim without a qualifying line = %+v, %v; want no proof", res, err)
	}
}

func TestSettle_RejectedLineNeverDebits(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "fully_free", 1000)
	eventID := f.accept(t, f.userID, dealID)
	rebateID := f.pendingRebate(t, f.userID, eventID, dealID)
	receiptID := f.receipt(t, "", todayUTC())
	lineID := f.line(t, receiptID, "OATLY OAT MILK", 400)
	f.server.db.Exec("UPDATE receipt_line_items SET matched_name = 'Oat Milk' WHERE id = ?", lineID)
	// A claim written but not yet settled, as after a crash.
	f.server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at, line_item_id, line_proof)
		VALUES (?, ?, ?, ?, 'verified', NOW(), ?, 1)`, receiptID, eventID, dealID, f.userID, lineID)

	f.confirm(t, receiptID, lineID, false)
	f.server.retryProvenSettlements()

	if s, _ := f.rebate(t, rebateID); s != "pending_purchase" {
		t.Fatalf("rebate = %s after its line was rejected, want pending_purchase", s)
	}
	if got := f.spent(t, dealID); got != 0 {
		t.Fatalf("spent = %d from a rejected line", got)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND status = 'verified'", eventID); n != 0 {
		t.Fatal("the claim on a rejected line is still verified")
	}
}

func TestSettle_SettledClaimLineCannotBeRejected(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "fully_free", 1000)
	eventID := f.accept(t, f.userID, dealID)
	f.pendingRebate(t, f.userID, eventID, dealID)
	receiptID := f.receipt(t, "", todayUTC())
	lineID := f.line(t, receiptID, "OATLY OAT MILK", 400)
	f.server.verifySwapPurchases(f.userID, receiptID)

	f.confirm(t, receiptID, lineID, false)
	var conf string
	f.server.db.QueryRow("SELECT confidence FROM receipt_line_items WHERE id = ?", lineID).Scan(&conf)
	if conf == "rejected" {
		t.Fatal("a line whose claim already paid was rejected")
	}
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND status = 'verified'", eventID); n != 1 {
		t.Fatal("a settled claim was withdrawn")
	}
}

// PR 160 review item 5: a refusal while the rebate's own hold is live is not
// terminal: the claim stays work for the next pass.
func TestSettle_BudgetRefusedWhileHoldLiveStaysWork(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "fully_free", 1000)
	f.server.db.Exec("UPDATE brand_deals SET total_budget_cents = 200, budget_reserved_cents = 100 WHERE id = ?", dealID)
	eventID := f.accept(t, f.userID, dealID)
	rebateID := f.pendingRebate(t, f.userID, eventID, dealID)
	f.server.db.Exec("UPDATE swap_rebates SET reserved_cents = 100, reserved_until = NOW() + INTERVAL '1 hour' WHERE id = ?", rebateID)
	receiptID := f.receipt(t, "", todayUTC())
	f.line(t, receiptID, "OATLY OAT MILK", 400)

	f.server.verifySwapPurchases(f.userID, receiptID)
	if s, _ := f.rebate(t, rebateID); s != "pending_purchase" {
		t.Fatalf("rebate = %s, want pending_purchase", s)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND status = 'verified'", eventID); n != 1 {
		t.Fatal("the claim was lost after a refused settlement")
	}
	if got := f.spent(t, dealID); got != 0 {
		t.Fatalf("spent = %d after a refusal", got)
	}
}

// =============================================================================
// Build requirement 5: durable trips.
// =============================================================================

// PR 160 review item 7: a clear snapshots only the acceptances on the items
// it removed, in the same transaction.
func TestListClear_SnapshotsOnlyTheClearedItemsAcceptances(t *testing.T) {
	f := newReceiptFixture(t)
	bought := f.deal(t, "Oatly", "Oat Milk", "64 oz", "sku_swap", 0)
	notYet := f.deal(t, "Hellmanns", "Light Mayo", "", "sku_swap", 0)
	boughtEvent := f.acceptOn(t, f.userID, bought, f.item(t, f.userID, "Oat Milk", true))
	notYetEvent := f.acceptOn(t, f.userID, notYet, f.item(t, f.userID, "Mayo", false))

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
		FROM trip_swaps WHERE trip_id = ? AND swap_event_id = ?`, int(tripID), boughtEvent).Scan(&owner, &product, &size, &deadlineOK); err != nil {
		t.Fatalf("cleared item's acceptance not snapshotted: %v", err)
	}
	if owner != f.userID || product != "Oat Milk" || size != "64 oz" || !deadlineOK {
		t.Fatalf("snapshot = %s/%s/%s deadline ok %v", owner, product, size, deadlineOK)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM trip_swaps WHERE swap_event_id = ?", notYetEvent); n != 0 {
		t.Fatal("an acceptance on an item still on the list was put in the trip")
	}

	// A clear that removes nothing saves no trip.
	trips := f.count(t, "SELECT COUNT(*) FROM trips")
	rr = doRequest(f.server.handleListClear, "POST", "/api/list/clear", nil, f.cookies)
	if _, has := parseJSON(rr)["trip_id"]; has {
		t.Fatalf("an empty clear returned a trip: %s", rr.Body.String())
	}
	if got := f.count(t, "SELECT COUNT(*) FROM trips"); got != trips {
		t.Fatalf("an empty clear made %d trips", got-trips)
	}
}

func TestListClear_ConcurrentClearsPutEachAcceptanceInOneTrip(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0)
	eventID := f.accept(t, f.userID, dealID)
	hammer(t, 6, func(int) { doRequest(f.server.handleListClear, "POST", "/api/list/clear", nil, f.cookies) })
	if n := f.count(t, "SELECT COUNT(*) FROM trip_swaps WHERE swap_event_id = ?", eventID); n != 1 {
		t.Fatalf("acceptance in %d trips, want 1", n)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM trips t WHERE NOT EXISTS (SELECT 1 FROM trip_swaps ts WHERE ts.trip_id = t.id) AND t.user_id = ?", f.userID); n != 0 {
		t.Fatalf("%d empty trips left behind", n)
	}
}

func TestClearListSavingTrip_OverwriteSnapshotsTheWholeList(t *testing.T) {
	f := newReceiptFixture(t)
	a := f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0)
	b := f.deal(t, "Hellmanns", "Light Mayo", "", "sku_swap", 0)
	ea := f.acceptOn(t, f.userID, a, f.item(t, f.userID, "Oat Milk", false))
	eb := f.acceptOn(t, f.userID, b, f.item(t, f.userID, "Mayo", true))
	if err := f.server.clearListSavingTrip(f.userID); err != nil {
		t.Fatalf("clearListSavingTrip: %v", err)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM list_items WHERE user_id = ?", f.userID); n != 0 {
		t.Fatalf("%d items left", n)
	}
	if n := f.count(t, "SELECT COUNT(DISTINCT trip_id) FROM trip_swaps WHERE swap_event_id IN (?, ?)", ea, eb); n != 1 {
		t.Fatalf("acceptances in %d trips, want both in one", n)
	}
}

func TestCurrentTripFor_ScanBeforeClearSnapshotsListAcceptances(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0)
	eventID := f.accept(t, f.userID, dealID)
	tripID, err := currentTripFor(f.server.db, f.userID)
	if err != nil || tripID == 0 {
		t.Fatalf("currentTripFor = %d, %v", tripID, err)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM trip_swaps WHERE trip_id = ? AND swap_event_id = ?", tripID, eventID); n != 1 {
		t.Fatal("acceptance on the list not in the current trip")
	}
	again, err := currentTripFor(f.server.db, f.userID)
	if err != nil || again != tripID {
		t.Fatalf("second currentTripFor = %d, %v; want the same trip %d", again, err, tripID)
	}
}

func scanTripReceipt(f receiptFixture, image string, tripID int) map[string]interface{} {
	body := map[string]interface{}{"text": "", "is_receipt": true, "images": []string{testReceiptImage(image)}}
	if tripID > 0 {
		body["trip_id"] = tripID
	}
	rr := doRequest(f.server.handleParseAndAdd, "POST", "/api/list/parse", body, f.cookies)
	out := parseJSON(rr)
	out["_code"] = float64(rr.Code)
	return out
}

func stubReceiptScan(f receiptFixture) chan int {
	f.server.config.AnthropicAPIKey = "test"
	f.server.parseReceipt = func(string, []string, []ListItem) ([]string, error) { return nil, nil }
	enhanced := make(chan int, 8)
	f.server.receiptEnhancer = func(_ string, receiptID int, _ []string, _ []string) { enhanced <- receiptID }
	return enhanced
}

func TestReceiptScan_UsesTripAndPaysTheRebateOwner(t *testing.T) {
	f := newReceiptFixture(t)
	enhanced := stubReceiptScan(f)
	mate := f.withUser(t)
	f.household(t, f.userID, mate.userID)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0)
	eventID := f.accept(t, mate.userID, dealID)

	tripID, err := currentTripFor(f.server.db, f.userID)
	if err != nil || tripID == 0 {
		t.Fatalf("currentTripFor = %d, %v", tripID, err)
	}
	out := scanTripReceipt(f, "img-trip-1", tripID)
	if out["_code"] != float64(201) || out["trip_id"] != float64(tripID) {
		t.Fatalf("scan = %v", out)
	}
	receiptID := <-enhanced
	f.extracted(t, receiptID)
	f.line(t, receiptID, "OATLY OAT MILK", 450)
	if n := f.server.verifySwapPurchases(f.userID, receiptID); n != 1 {
		t.Fatalf("verified %d, want 1", n)
	}
	var claimUser string
	f.server.db.QueryRow("SELECT user_id FROM swap_claims WHERE swap_event_id = ? AND status = 'verified'", eventID).Scan(&claimUser)
	if claimUser != mate.userID {
		t.Fatalf("claim belongs to %q, want the rebate owner %q", claimUser, mate.userID)
	}

	// The same photo again returns the existing result and spends no slot.
	again := scanTripReceipt(f, "img-trip-1", tripID)
	if again["action"] != "receipt_duplicate" || again["receipt_id"] != float64(receiptID) || again["swaps_verified"] != float64(1) {
		t.Fatalf("replay = %v, want the existing receipt %d with 1 swap verified", again, receiptID)
	}
}

// PR 160 review item 4: one photo is one upload for the whole household,
// whichever trip each housemate names.
func TestReceiptScan_HousemateCannotReuseTheSamePhoto(t *testing.T) {
	f := newReceiptFixture(t)
	enhanced := stubReceiptScan(f)
	mate := f.withUser(t)
	f.household(t, f.userID, mate.userID)
	f.accept(t, f.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0))
	tripA, _ := currentTripFor(f.server.db, f.userID)
	if out := scanTripReceipt(f, "img-shared", tripA); out["_code"] != float64(201) {
		t.Fatalf("first scan = %v", out)
	}
	first := <-enhanced

	f.accept(t, mate.userID, f.deal(t, "Hellmanns", "Light Mayo", "", "sku_swap", 0))
	tripB, _ := currentTripFor(f.server.db, mate.userID)
	if tripB == tripA {
		t.Fatal("expected a second trip for the new acceptance")
	}
	out := scanTripReceipt(mate, "img-shared", tripB)
	if out["action"] != "receipt_duplicate" || out["receipt_id"] != float64(first) {
		t.Fatalf("housemate's replay = %v, want the stored receipt %d", out, first)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM receipts WHERE household_id IS NOT NULL AND image_hash = (SELECT image_hash FROM receipts WHERE id = ?)", first); n != 1 {
		t.Fatalf("%d receipts stored for one photo", n)
	}
}

func TestReceiptScan_HouseholdImageIndexIsAtomic(t *testing.T) {
	f := newReceiptFixture(t)
	mate := f.withUser(t)
	hh := f.household(t, f.userID, mate.userID)
	ins := func(user string) (int64, error) {
		res, err := f.server.db.Exec(`INSERT INTO receipts (user_id, image_hash, household_id) VALUES (?, 'same-hash', ?) ON CONFLICT DO NOTHING`, user, hh)
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	}
	if n, err := ins(f.userID); err != nil || n != 1 {
		t.Fatalf("first insert = %d, %v", n, err)
	}
	if n, err := ins(mate.userID); err != nil || n != 0 {
		t.Fatalf("housemate's insert of the same image = %d, %v; want 0", n, err)
	}
}

// PR 160 review item 3: household trips need current membership.
func TestReceiptScan_FormerMemberCannotUseTheHouseholdTrip(t *testing.T) {
	f := newReceiptFixture(t)
	stubReceiptScan(f)
	mate := f.withUser(t)
	f.household(t, f.userID, mate.userID)
	f.accept(t, mate.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0))
	tripID, _ := currentTripFor(f.server.db, f.userID) // the leaver saved it
	f.leave(t, f.userID)

	if tripVisibleTo(f.server.db, tripID, f.userID) {
		t.Fatal("a former member can still see the household trip")
	}
	// The receipt is still read (Fable re-check item 3), on the scanner's
	// own current trip, never the household trip they left.
	out := scanTripReceipt(f, "img-leaver", tripID)
	if out["_code"] != float64(201) || out["trip_id"] == float64(tripID) {
		t.Fatalf("former member's scan = %v, want 201 on a trip other than %d", out, tripID)
	}
}

func TestVerifySwapPurchases_FormerHousematesSwapIsNotClaimable(t *testing.T) {
	f := newReceiptFixture(t)
	mate := f.withUser(t)
	f.household(t, f.userID, mate.userID)
	eventID := f.accept(t, mate.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0))
	tripID, _ := currentTripFor(f.server.db, f.userID)
	f.leave(t, mate.userID)

	receiptID := f.tripReceipt(t, tripID, "", todayUTC())
	f.line(t, receiptID, "OATLY OAT MILK", 450)
	if n := f.server.verifySwapPurchases(f.userID, receiptID); n != 0 {
		t.Fatalf("verified %d swaps of a former housemate, want 0", n)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ?", eventID); n != 0 {
		t.Fatal("claim written for a former housemate")
	}
}

func TestReceiptScan_OtherHouseholdsTripFallsBackAndProvesNothingOfIt(t *testing.T) {
	f := newReceiptFixture(t)
	enhanced := stubReceiptScan(f)
	other := f.withUser(t)
	theirs := other.accept(t, other.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0))
	tripID, _ := currentTripFor(f.server.db, other.userID)
	if tripID == 0 {
		t.Fatal("no trip")
	}
	// A trip the caller cannot see is ignored (Fable re-check item 3): the
	// receipt is read on the caller's own trip and proves nothing of theirs.
	out := scanTripReceipt(f, "img-foreign", tripID)
	if out["_code"] != float64(201) || out["trip_id"] == float64(tripID) {
		t.Fatalf("foreign trip scan = %v, want 201 on the caller's own trip", out)
	}
	receiptID := <-enhanced
	f.extracted(t, receiptID)
	f.line(t, receiptID, "OATLY OAT MILK", 400)
	if n := f.server.verifySwapPurchases(f.userID, receiptID); n != 0 {
		t.Fatalf("a stranger's receipt proved %d swaps", n)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ?", theirs); n != 0 {
		t.Fatal("claim written for another household's swap")
	}
}

// PR 160 review item 6: every new receipt names a trip, so it can only prove
// that trip's acceptances, never every acceptance the scanner has.
func TestReceiptScan_NewReceiptAlwaysHasATripAndStaysInsideIt(t *testing.T) {
	f := newReceiptFixture(t)
	enhanced := stubReceiptScan(f)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0)
	itemID := f.item(t, f.userID, "Oat Milk", false)
	eventID := f.acceptOn(t, f.userID, dealID, itemID)
	// The item leaves the list without a clear: its acceptance is in no trip.
	f.server.db.Exec("DELETE FROM list_items WHERE id = ?", itemID)

	if out := scanTripReceipt(f, "img-no-trip", 0); out["_code"] != float64(201) {
		t.Fatalf("scan = %v", out)
	}
	receiptID := <-enhanced
	if n := f.count(t, "SELECT COUNT(*) FROM receipts WHERE id = ? AND trip_id IS NOT NULL", receiptID); n != 1 {
		t.Fatal("a new receipt was stored without a trip")
	}
	f.extracted(t, receiptID)
	f.line(t, receiptID, "OATLY OAT MILK", 450)
	if n := f.server.verifySwapPurchases(f.userID, receiptID); n != 0 {
		t.Fatalf("a receipt proved %d acceptances outside its trip", n)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ?", eventID); n != 0 {
		t.Fatal("claim written outside the trip")
	}
}

func TestReceiptScan_DuplicateDoesNotSpendASlot(t *testing.T) {
	f := newReceiptFixture(t)
	stubReceiptScan(f)
	if out := scanTripReceipt(f, "img-dup-slot", 0); out["_code"] != float64(201) {
		t.Fatalf("first scan = %v", out)
	}
	for i := 0; i < receiptSlotsPerDay+1; i++ {
		if out := scanTripReceipt(f, "img-dup-slot", 0); out["action"] != "receipt_duplicate" {
			t.Fatalf("replay %d = %v, want receipt_duplicate", i, out)
		}
	}
	if out := scanTripReceipt(f, "img-dup-slot-2", 0); out["_code"] != float64(201) {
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

func TestClaimPhotoCapture_OncePerDay(t *testing.T) {
	f := newReceiptFixture(t)
	h := photoCaptureHash("", []string{"x"})
	if ok, err := claimPhotoCapture(f.server.db, f.userID, h); err != nil || !ok {
		t.Fatalf("first claim = %v, %v", ok, err)
	}
	if ok, _ := claimPhotoCapture(f.server.db, f.userID, h); ok {
		t.Fatal("second claim within a day succeeded")
	}
	f.server.db.Exec("UPDATE photo_captures SET created_at = NOW() - INTERVAL '25 hours' WHERE user_id = ?", f.userID)
	if ok, err := claimPhotoCapture(f.server.db, f.userID, h); err != nil || !ok {
		t.Fatalf("claim after a day = %v, %v; want true", ok, err)
	}
	if photoCaptureHash("a", []string{"b"}) == photoCaptureHash("ab", nil) {
		t.Fatal("capture hashes collide across text and image boundaries")
	}
}
