package main

import (
	"encoding/json"
	"net/http"
	"testing"
)

// REB-1: accept_swap pays only for a live offer Penny made to this user, on an
// item on this user's household list, for a deal inside its date window.

type reb1Fixture struct {
	server  *Server
	dealID  int
	cookies []*http.Cookie
}

// reb1Setup makes user-1 with household item 1 (Skippy peanut butter) and
// returns the seeded skippy deal. No offer is seeded.
func reb1Setup(t *testing.T) reb1Fixture {
	t.Helper()
	server := newTestServer(t)
	server.db.Exec("INSERT INTO users (id, phone) VALUES ('user-1', '5551234567')")
	server.db.Exec("UPDATE users SET penny_deals = 1") // Show sponsored deals on (raw test insert skips new-user init)
	token, _ := server.sessions.CreateSession("user-1", "5551234567", "phone")
	server.db.Exec("INSERT INTO list_items (id, user_id, name, brand, department) VALUES (1, 'user-1', 'Peanut Butter', 'Skippy', 'Pantry & Dry Goods')")
	var dealID int
	if err := server.db.QueryRow("SELECT id FROM brand_deals WHERE competitor_product = 'skippy'").Scan(&dealID); err != nil || dealID == 0 {
		t.Fatalf("seeded skippy deal not found: %v", err)
	}
	return reb1Fixture{server: server, dealID: dealID, cookies: []*http.Cookie{{Name: "session", Value: token}}}
}

func reb1Accept(server *Server, dealID, itemID int, cookies []*http.Cookie) (int, string) {
	rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse",
		map[string]interface{}{"text": "accept_swap", "swap_deal_id": dealID, "swap_item_id": itemID}, cookies)
	return rr.Code, rr.Body.String()
}

func reb1Count(t *testing.T, server *Server, query string, args ...interface{}) int {
	t.Helper()
	var n int
	if err := server.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func reb1BudgetSpent(t *testing.T, server *Server, dealID int) int {
	return reb1Count(t, server, "SELECT budget_spent_cents FROM brand_deals WHERE id = ?", dealID)
}

// reb1AssertNothingPaid checks a rejected accept wrote nothing for userID.
func reb1AssertNothingPaid(t *testing.T, server *Server, userID string, dealID, budgetBefore int) {
	t.Helper()
	if n := reb1Count(t, server, "SELECT COUNT(*) FROM swap_events WHERE user_id = ? AND action = 'accepted'", userID); n != 0 {
		t.Errorf("accepted swap_events for %s = %d, want 0", userID, n)
	}
	if n := reb1Count(t, server, "SELECT COUNT(*) FROM swap_rebates WHERE user_id = ?", userID); n != 0 {
		t.Errorf("swap_rebates for %s = %d, want 0", userID, n)
	}
	if n := reb1Count(t, server, "SELECT swap_credits_cents FROM users WHERE id = ?", userID); n != 0 {
		t.Errorf("swap_credits_cents for %s = %d, want 0", userID, n)
	}
	if got := reb1BudgetSpent(t, server, dealID); got != budgetBefore {
		t.Errorf("budget_spent_cents = %d, want unchanged %d", got, budgetBefore)
	}
}

func reb1AssertItemUnchanged(t *testing.T, server *Server) {
	t.Helper()
	var brand string
	server.db.QueryRow("SELECT brand FROM list_items WHERE id = 1").Scan(&brand)
	if brand != "Skippy" {
		t.Errorf("item 1 brand = %q, want 'Skippy'", brand)
	}
}

func TestREB1_AcceptWithoutOfferRejected(t *testing.T) {
	f := reb1Setup(t)
	before := reb1BudgetSpent(t, f.server, f.dealID)

	code, body := reb1Accept(f.server, f.dealID, 1, f.cookies)
	if code != http.StatusBadRequest {
		t.Fatalf("accept with no offer: status %d, want 400: %s", code, body)
	}
	reb1AssertNothingPaid(t, f.server, "user-1", f.dealID, before)
	reb1AssertItemUnchanged(t, f.server)
}

func TestREB1_AcceptWithOfferSucceeds(t *testing.T) {
	f := reb1Setup(t)
	seedSwapOffer(t, f.server, "user-1", f.dealID, 1)
	var discount int
	f.server.db.QueryRow("SELECT discount_cents FROM brand_deals WHERE id = ?", f.dealID).Scan(&discount)

	rr := doRequest(f.server.handleParseAndAdd, "POST", "/api/list/parse",
		map[string]interface{}{"text": "accept_swap", "swap_deal_id": f.dealID, "swap_item_id": 1}, f.cookies)
	if rr.Code != http.StatusCreated {
		t.Fatalf("accept with offer: status %d, want 201: %s", rr.Code, rr.Body.String())
	}
	var resp ParseResponse
	json.NewDecoder(rr.Body).Decode(&resp)
	if resp.Action != "swap_accepted" {
		t.Errorf("action = %q, want swap_accepted", resp.Action)
	}
	if n := reb1Count(t, f.server, "SELECT COUNT(*) FROM swap_rebates WHERE user_id = 'user-1'"); n != 1 {
		t.Errorf("rebates = %d, want 1", n)
	}
	if n := reb1Count(t, f.server, "SELECT swap_credits_cents FROM users WHERE id = 'user-1'"); n != discount {
		t.Errorf("credits = %d, want %d", n, discount)
	}
}

func TestREB1_AcceptExpiredDealRejected(t *testing.T) {
	f := reb1Setup(t)
	seedSwapOffer(t, f.server, "user-1", f.dealID, 1)
	if _, err := f.server.db.Exec("UPDATE brand_deals SET ends_at = NOW() - INTERVAL '1 day' WHERE id = ?", f.dealID); err != nil {
		t.Fatalf("expire deal: %v", err)
	}
	before := reb1BudgetSpent(t, f.server, f.dealID)

	code, body := reb1Accept(f.server, f.dealID, 1, f.cookies)
	if code != http.StatusBadRequest {
		t.Fatalf("accept expired deal: status %d, want 400: %s", code, body)
	}
	reb1AssertNothingPaid(t, f.server, "user-1", f.dealID, before)
}

func TestREB1_AcceptNotStartedDealRejected(t *testing.T) {
	f := reb1Setup(t)
	seedSwapOffer(t, f.server, "user-1", f.dealID, 1)
	if _, err := f.server.db.Exec("UPDATE brand_deals SET starts_at = NOW() + INTERVAL '1 day' WHERE id = ?", f.dealID); err != nil {
		t.Fatalf("delay deal: %v", err)
	}
	before := reb1BudgetSpent(t, f.server, f.dealID)

	code, body := reb1Accept(f.server, f.dealID, 1, f.cookies)
	if code != http.StatusBadRequest {
		t.Fatalf("accept not-yet-started deal: status %d, want 400: %s", code, body)
	}
	reb1AssertNothingPaid(t, f.server, "user-1", f.dealID, before)
}

func TestREB1_AcceptForeignItemRejected(t *testing.T) {
	f := reb1Setup(t)
	f.server.db.Exec("INSERT INTO users (id, phone) VALUES ('user-2', '5559876543')")
	token2, _ := f.server.sessions.CreateSession("user-2", "5559876543", "phone")
	cookies2 := []*http.Cookie{{Name: "session", Value: token2}}
	// user-2 holds an offer row naming user-1's item; they share no household.
	seedSwapOffer(t, f.server, "user-2", f.dealID, 1)
	before := reb1BudgetSpent(t, f.server, f.dealID)

	code, body := reb1Accept(f.server, f.dealID, 1, cookies2)
	if code != http.StatusBadRequest {
		t.Fatalf("accept on another user's item: status %d, want 400: %s", code, body)
	}
	reb1AssertNothingPaid(t, f.server, "user-2", f.dealID, before)
	reb1AssertItemUnchanged(t, f.server)
}

func TestREB1_AcceptOfferForOtherUserRejected(t *testing.T) {
	f := reb1Setup(t)
	f.server.db.Exec("INSERT INTO users (id, phone) VALUES ('user-2', '5559876543')")
	token2, _ := f.server.sessions.CreateSession("user-2", "5559876543", "phone")
	cookies2 := []*http.Cookie{{Name: "session", Value: token2}}
	// user-2 has their own item 2, but the only offer belongs to user-1.
	f.server.db.Exec("INSERT INTO list_items (id, user_id, name, brand, department) VALUES (2, 'user-2', 'Peanut Butter', 'Skippy', 'Pantry & Dry Goods')")
	seedSwapOffer(t, f.server, "user-1", f.dealID, 1)
	seedSwapOffer(t, f.server, "user-1", f.dealID, 2)
	before := reb1BudgetSpent(t, f.server, f.dealID)

	code, body := reb1Accept(f.server, f.dealID, 2, cookies2)
	if code != http.StatusBadRequest {
		t.Fatalf("accept of another user's offer: status %d, want 400: %s", code, body)
	}
	reb1AssertNothingPaid(t, f.server, "user-2", f.dealID, before)
}

func TestREB1_AcceptAfterDeclineRejected(t *testing.T) {
	f := reb1Setup(t)
	seedSwapOffer(t, f.server, "user-1", f.dealID, 1)
	if _, err := f.server.db.Exec("INSERT INTO swap_events (user_id, deal_id, item_id, action) VALUES ('user-1', ?, 1, 'declined')", f.dealID); err != nil {
		t.Fatalf("seed decline: %v", err)
	}
	before := reb1BudgetSpent(t, f.server, f.dealID)

	code, body := reb1Accept(f.server, f.dealID, 1, f.cookies)
	if code != http.StatusBadRequest {
		t.Fatalf("accept after decline: status %d, want 400: %s", code, body)
	}
	reb1AssertNothingPaid(t, f.server, "user-1", f.dealID, before)
}

func TestREB1_AcceptMissingItemIDRejected(t *testing.T) {
	f := reb1Setup(t)
	seedSwapOffer(t, f.server, "user-1", f.dealID, 1)
	before := reb1BudgetSpent(t, f.server, f.dealID)

	code, body := reb1Accept(f.server, f.dealID, 0, f.cookies)
	if code != http.StatusBadRequest {
		t.Fatalf("accept with swap_item_id 0: status %d, want 400: %s", code, body)
	}
	reb1AssertNothingPaid(t, f.server, "user-1", f.dealID, before)
}

func TestREB1_DoubleAcceptStillOneRebate(t *testing.T) {
	f := reb1Setup(t)
	seedSwapOffer(t, f.server, "user-1", f.dealID, 1)
	var discount int
	f.server.db.QueryRow("SELECT discount_cents FROM brand_deals WHERE id = ?", f.dealID).Scan(&discount)

	if code, body := reb1Accept(f.server, f.dealID, 1, f.cookies); code != http.StatusCreated {
		t.Fatalf("first accept: status %d, want 201: %s", code, body)
	}
	if code, body := reb1Accept(f.server, f.dealID, 1, f.cookies); code != http.StatusConflict {
		t.Fatalf("second accept: status %d, want 409: %s", code, body)
	}
	if n := reb1Count(t, f.server, "SELECT COUNT(*) FROM swap_rebates WHERE user_id = 'user-1'"); n != 1 {
		t.Errorf("rebates = %d, want 1", n)
	}
	if n := reb1Count(t, f.server, "SELECT swap_credits_cents FROM users WHERE id = 'user-1'"); n != discount {
		t.Errorf("credits = %d, want %d (one credit)", n, discount)
	}
}

func TestREB1_AcceptRequiresSession(t *testing.T) {
	f := reb1Setup(t)
	seedSwapOffer(t, f.server, "user-1", f.dealID, 1)
	before := reb1BudgetSpent(t, f.server, f.dealID)

	code, body := reb1Accept(f.server, f.dealID, 1, nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("accept with no session: status %d, want 401: %s", code, body)
	}
	reb1AssertNothingPaid(t, f.server, "user-1", f.dealID, before)
}
