package main

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
)

// REB-4: receipt confirm can only promote the server's own match, once. The
// client's matched_name is accepted for compatibility and ignored.

// reb4SeedAcceptedSwap inserts a Hellmanns Light Mayo deal and an accepted
// swap for userID, and returns the deal id.
func reb4SeedAcceptedSwap(t *testing.T, server *Server, userID string) int64 {
	t.Helper()
	dealRes, err := server.db.Exec(`INSERT INTO brand_deals (competitor_product, offer_brand, offer_product, discount_cents, daily_budget_cents, status)
		VALUES ('Generic Mayo', 'Hellmanns', 'Light Mayo', 100, 10000, 'active')`)
	if err != nil {
		t.Fatalf("insert deal: %v", err)
	}
	dealID, _ := dealRes.LastInsertId()
	if _, err := server.db.Exec(`INSERT INTO swap_events (user_id, deal_id, item_id, action) VALUES (?, ?, 1, 'accepted')`, userID, dealID); err != nil {
		t.Fatalf("insert swap event: %v", err)
	}
	return dealID
}

// reb4SeedReceipt inserts a receipt for userID with one line item and returns
// (receiptID, lineItemID).
func reb4SeedReceipt(t *testing.T, server *Server, userID, hash, rawText, matchedName, confidence string) (int64, int64) {
	t.Helper()
	// Dated today with a total: since PR 160 a receipt proves a swap only
	// when it names its purchase.
	rRes, err := server.db.Exec(`INSERT INTO receipts (user_id, image_hash, status, store_name, transaction_date, total_cents)
		VALUES (?, ?, 'processed', 'Kroger', ?, ?)`, userID, hash, todayUTC(), 1000+atomic.AddInt64(&fixtureReceiptTotal, 1))
	if err != nil {
		t.Fatalf("insert receipt: %v", err)
	}
	receiptID, _ := rRes.LastInsertId()
	liRes, err := server.db.Exec(`INSERT INTO receipt_line_items (receipt_id, raw_text, price_cents, quantity, matched_name, confidence)
		VALUES (?, ?, 549, 1, ?, ?)`, receiptID, rawText, matchedName, confidence)
	if err != nil {
		t.Fatalf("insert line item: %v", err)
	}
	liID, _ := liRes.LastInsertId()
	return receiptID, liID
}

func reb4Confirm(server *Server, receiptID, lineID int64, matchedName string, cookies []*http.Cookie) (int, map[string]interface{}) {
	body := map[string]interface{}{
		"confirmations": []map[string]interface{}{
			{"line_item_id": lineID, "confirmed": true, "matched_name": matchedName},
		},
	}
	rr := doRequest(server.handleReceiptRouting, "POST",
		fmt.Sprintf("/api/receipts/%d/confirm", receiptID), body, cookies)
	return rr.Code, parseJSON(rr)
}

func reb4Int(m map[string]interface{}, key string) int {
	v, _ := m[key].(float64)
	return int(v)
}

func reb4Count(t *testing.T, server *Server, query string, args ...interface{}) int {
	t.Helper()
	var n int
	if err := server.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

func TestREB4_ConfirmCannotForgeMatchedName(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5554040001")
	reb4SeedAcceptedSwap(t, server, userID)
	receiptID, liID := reb4SeedReceipt(t, server, userID, "reb4_forge", "BANANAS", "", "low")

	code, res := reb4Confirm(server, receiptID, liID, "Hellmanns Light Mayo", []*http.Cookie{cookie})
	if code != http.StatusOK {
		t.Fatalf("status: got %d, want 200", code)
	}
	if got := reb4Int(res, "confirmed"); got != 0 {
		t.Errorf("confirmed: got %d, want 0", got)
	}
	if got := reb4Int(res, "swaps_verified"); got != 0 {
		t.Errorf("swaps_verified: got %d, want 0", got)
	}

	var name, conf string
	server.db.QueryRow("SELECT matched_name, confidence FROM receipt_line_items WHERE id = ?", liID).Scan(&name, &conf)
	if name != "" || conf != "low" {
		t.Errorf("line item: got (%q, %q), want (\"\", \"low\")", name, conf)
	}
	if n := reb4Count(t, server, "SELECT COUNT(*) FROM swap_claims WHERE user_id = ?", userID); n != 0 {
		t.Errorf("swap_claims: got %d, want 0", n)
	}
	if n := reb4Count(t, server, "SELECT COUNT(*) FROM retailer_abbreviations"); n != 0 {
		t.Errorf("retailer_abbreviations: got %d, want 0", n)
	}
}

func TestREB4_ConfirmCannotOverwriteServerMatch(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5554040002")
	reb4SeedAcceptedSwap(t, server, userID)
	receiptID, liID := reb4SeedReceipt(t, server, userID, "reb4_overwrite", "BANANAS", "Bananas", "low")

	code, res := reb4Confirm(server, receiptID, liID, "Light Mayo", []*http.Cookie{cookie})
	if code != http.StatusOK {
		t.Fatalf("status: got %d, want 200", code)
	}
	if got := reb4Int(res, "swaps_verified"); got != 0 {
		t.Errorf("swaps_verified: got %d, want 0", got)
	}
	var name string
	server.db.QueryRow("SELECT matched_name FROM receipt_line_items WHERE id = ?", liID).Scan(&name)
	if name != "Bananas" {
		t.Errorf("matched_name: got %q, want Bananas", name)
	}
	if n := reb4Count(t, server, "SELECT COUNT(*) FROM swap_claims WHERE user_id = ?", userID); n != 0 {
		t.Errorf("swap_claims: got %d, want 0", n)
	}
	// The abbreviation table learns only the server's name.
	if n := reb4Count(t, server, "SELECT COUNT(*) FROM retailer_abbreviations WHERE full_name = 'Light Mayo'"); n != 0 {
		t.Errorf("retailer_abbreviations with client name: got %d, want 0", n)
	}
}

func TestREB4_ConfirmPromotesServerMatch(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5554040003")
	dealID := reb4SeedAcceptedSwap(t, server, userID)
	receiptID, liID := reb4SeedReceipt(t, server, userID, "reb4_promote", "HELLMANNS LT MAYO", "Hellmanns Light Mayo", "low")

	code, res := reb4Confirm(server, receiptID, liID, "Light Mayo", []*http.Cookie{cookie})
	if code != http.StatusOK {
		t.Fatalf("status: got %d, want 200", code)
	}
	if got := reb4Int(res, "confirmed"); got != 1 {
		t.Errorf("confirmed: got %d, want 1", got)
	}
	if got := reb4Int(res, "swaps_verified"); got != 1 {
		t.Errorf("swaps_verified: got %d, want 1", got)
	}
	if n := reb4Count(t, server, "SELECT COUNT(*) FROM swap_claims WHERE user_id = ? AND deal_id = ?", userID, dealID); n != 1 {
		t.Errorf("swap_claims: got %d, want 1", n)
	}
	var conf string
	server.db.QueryRow("SELECT confidence FROM receipt_line_items WHERE id = ?", liID).Scan(&conf)
	if conf != "high" {
		t.Errorf("confidence: got %q, want high", conf)
	}
}

func TestREB4_ConfirmTwiceCountsOnce(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5554040004")
	reb4SeedAcceptedSwap(t, server, userID)
	receiptID, liID := reb4SeedReceipt(t, server, userID, "reb4_twice", "HELLMANNS LT MAYO", "Hellmanns Light Mayo", "low")

	if code, res := reb4Confirm(server, receiptID, liID, "Light Mayo", []*http.Cookie{cookie}); code != http.StatusOK || reb4Int(res, "confirmed") != 1 {
		t.Fatalf("first confirm: got %d %v, want 200 confirmed 1", code, res)
	}
	code, res := reb4Confirm(server, receiptID, liID, "Light Mayo", []*http.Cookie{cookie})
	if code != http.StatusOK {
		t.Fatalf("second confirm status: got %d, want 200", code)
	}
	if got := reb4Int(res, "confirmed"); got != 0 {
		t.Errorf("second confirmed: got %d, want 0", got)
	}
	var confirmations int
	server.db.QueryRow("SELECT confirmations FROM retailer_abbreviations WHERE abbreviation = 'HELLMANNS LT MAYO'").Scan(&confirmations)
	if confirmations != 1 {
		t.Errorf("retailer_abbreviations.confirmations: got %d, want 1", confirmations)
	}
	if n := reb4Count(t, server, "SELECT COUNT(*) FROM swap_claims WHERE user_id = ?", userID); n != 1 {
		t.Errorf("swap_claims: got %d, want 1", n)
	}
}

func TestREB4_ConfirmForeignLineItemDoesNotFeedAbbreviations(t *testing.T) {
	server := newTestServer(t)
	_, userA := loginUser(t, server, "5554040005")
	cookieB, userB := loginUser(t, server, "5554040006")

	_, liA := reb4SeedReceipt(t, server, userA, "reb4_foreign_a", "SECRET ITEM A", "Secret Item", "low")
	receiptB, _ := reb4SeedReceipt(t, server, userB, "reb4_foreign_b", "BREAD", "Bread", "low")

	code, res := reb4Confirm(server, receiptB, liA, "Secret Item", []*http.Cookie{cookieB})
	if code != http.StatusOK {
		t.Fatalf("status: got %d, want 200", code)
	}
	if got := reb4Int(res, "confirmed"); got != 0 {
		t.Errorf("confirmed: got %d, want 0", got)
	}
	if n := reb4Count(t, server, "SELECT COUNT(*) FROM retailer_abbreviations WHERE abbreviation = 'SECRET ITEM A'"); n != 0 {
		t.Errorf("retailer_abbreviations with A's raw_text: got %d, want 0", n)
	}
	var conf string
	server.db.QueryRow("SELECT confidence FROM receipt_line_items WHERE id = ?", liA).Scan(&conf)
	if conf != "low" {
		t.Errorf("A's line confidence: got %q, want low", conf)
	}
}

func TestREB4_ConfirmRequiresAuthAndOwnership(t *testing.T) {
	server := newTestServer(t)
	_, userA := loginUser(t, server, "5554040007")
	cookieB, _ := loginUser(t, server, "5554040008")
	receiptA, liA := reb4SeedReceipt(t, server, userA, "reb4_auth_a", "HELLMANNS LT MAYO", "Light Mayo", "low")

	if code, _ := reb4Confirm(server, receiptA, liA, "Light Mayo", nil); code != http.StatusUnauthorized {
		t.Errorf("no cookie: got %d, want 401", code)
	}
	if code, _ := reb4Confirm(server, receiptA, liA, "Light Mayo", []*http.Cookie{cookieB}); code != http.StatusNotFound {
		t.Errorf("other user's receipt: got %d, want 404", code)
	}
	var conf string
	server.db.QueryRow("SELECT confidence FROM receipt_line_items WHERE id = ?", liA).Scan(&conf)
	if conf != "low" {
		t.Errorf("line confidence: got %q, want low", conf)
	}
}

// Rate limit: the confirm endpoint is capped at 30 per user per hour.
func TestREB4_ConfirmRateLimited(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5554040009")
	receiptID, liID := reb4SeedReceipt(t, server, userID, "reb4_rate", "BREAD", "Bread", "low")

	for i := 0; i < 30; i++ {
		if code, _ := reb4Confirm(server, receiptID, liID, "", []*http.Cookie{cookie}); code != http.StatusOK {
			t.Fatalf("request %d: got %d, want 200", i+1, code)
		}
	}
	if code, _ := reb4Confirm(server, receiptID, liID, "", []*http.Cookie{cookie}); code != http.StatusTooManyRequests {
		t.Errorf("31st request: got %d, want 429", code)
	}
}
