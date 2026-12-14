package main

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// Owner decision (b), Andy 2026-12-14: the $1.50 fee stays at accept, with a
// cap against fee farming. A shopper accepts at most
// sponsoredAcceptsPerBrandPerWeek sponsored swaps of one brand in a rolling
// sponsoredAcceptWindow, and an account younger than
// sponsoredSwapMinAccountAge is offered no sponsored swap and cannot accept
// one, so no fee is charged. House deals (no brand account) are unaffected.

// capShopper makes one shopper whose account is age old, with one Milk item
// per deal, each offered that deal (the offer accept requires, REB-1).
func capShopper(t *testing.T, server *Server, id string, age time.Duration, dealIDs ...int) ([]*http.Cookie, []int) {
	t.Helper()
	if _, err := server.db.Exec("INSERT INTO users (id, clerk_user_id, created_at, penny_deals) VALUES (?, ?, NOW() - make_interval(secs => ?), 1)",
		id, "clerk-"+id, age.Seconds()); err != nil {
		t.Fatalf("insert user %s: %v", id, err)
	}
	tok, err := server.sessions.CreateSession(id, "", "test")
	if err != nil {
		t.Fatalf("session for %s: %v", id, err)
	}
	items := make([]int, len(dealIDs))
	for i, dealID := range dealIDs {
		items[i] = capItem(t, server, id, "Milk")
		seedSwapOffer(t, server, id, dealID, items[i])
	}
	return []*http.Cookie{{Name: "session", Value: tok}}, items
}

func capItem(t *testing.T, server *Server, userID, name string) int {
	t.Helper()
	reb10ItemSeq++
	if _, err := server.db.Exec("INSERT INTO list_items (id, user_id, name, department) VALUES (?, ?, ?, 'Dairy')", reb10ItemSeq, userID, name); err != nil {
		t.Fatalf("insert item for %s: %v", userID, err)
	}
	return reb10ItemSeq
}

func capAccept(server *Server, cookies []*http.Cookie, dealID, itemID int) (int, string) {
	rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse",
		map[string]interface{}{"text": "accept_swap", "swap_deal_id": dealID, "swap_item_id": itemID}, cookies)
	return rr.Code, rr.Body.String()
}

func capDeals(t *testing.T, server *Server, brandID, n int) []int {
	t.Helper()
	ids := make([]int, n)
	for i := range ids {
		ids[i] = mlSkuDeal(t, server, brandID, 200, 100000)
	}
	return ids
}

func TestSponsoredCap_ThreeAcceptsPerBrandPerWeek(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "cap@cap.com", 100000)
	deals := capDeals(t, server, brandID, 4)
	_, otherBrand := mlFundedBrand(t, server, "cap-other@cap.com", 100000)
	otherDeal := mlSkuDeal(t, server, otherBrand, 200, 100000)
	cookies, items := capShopper(t, server, "cap-shopper", 4*24*time.Hour, append(deals, otherDeal)...)

	for i := 0; i < sponsoredAcceptsPerBrandPerWeek; i++ {
		if code, body := capAccept(server, cookies, deals[i], items[i]); code != http.StatusCreated {
			t.Fatalf("accept %d: %d %s, want 201", i+1, code, body)
		}
	}
	if code, body := capAccept(server, cookies, deals[3], items[3]); code != http.StatusBadRequest {
		t.Fatalf("fourth accept of one brand in a week: %d %s, want 400", code, body)
	}
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE brand_user_id = ? AND type = 'swap_fee'", brandID); n != 3 {
		t.Errorf("swap fees charged %d, want 3", n)
	}
	for q, want := range map[string]int{
		"SELECT COUNT(*) FROM swap_events WHERE deal_id = ? AND action = 'accepted'": 0,
		"SELECT COUNT(*) FROM brand_transactions WHERE deal_id = ?":                  0,
		"SELECT COUNT(*) FROM swap_rebates WHERE deal_id = ?":                        0,
		"SELECT budget_spent_cents FROM brand_deals WHERE id = ?":                    0,
	} {
		if n := mlCount(t, server, q, deals[3]); n != want {
			t.Errorf("refused accept: %s = %d, want %d", q, n, want)
		}
	}
	mlAssertBalanced(t, server, brandID)

	// Another brand is its own count.
	if code, body := capAccept(server, cookies, otherDeal, items[4]); code != http.StatusCreated {
		t.Errorf("another brand's swap: %d %s, want 201", code, body)
	}
	// The capped brand is not offered either: Penny shows no swap the
	// shopper could not accept.
	fresh := capItem(t, server, "cap-shopper", "Milk")
	if swap := server.checkDealsForItems("cap-shopper", []ListItem{{ID: fresh, Name: "Milk", Department: "Dairy"}}); swap != nil {
		t.Errorf("offered deal %d although the shopper is at the cap for brand %d", swap.DealID, brandID)
	}
}

// The window rolls: accepts older than sponsoredAcceptWindow no longer count.
func TestSponsoredCap_OlderAcceptsDoNotCount(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "cap-window@cap.com", 100000)
	deals := capDeals(t, server, brandID, 4)
	cookies, items := capShopper(t, server, "cap-window", 30*24*time.Hour, deals...)
	for i := 0; i < 3; i++ {
		if code, body := capAccept(server, cookies, deals[i], items[i]); code != http.StatusCreated {
			t.Fatalf("accept %d: %d %s", i+1, code, body)
		}
	}
	server.db.Exec("UPDATE swap_events SET created_at = NOW() - INTERVAL '8 days' WHERE user_id = 'cap-window' AND action = 'accepted'")
	if code, body := capAccept(server, cookies, deals[3], items[3]); code != http.StatusCreated {
		t.Errorf("accept after the window rolled: %d %s, want 201", code, body)
	}
}

// Accepts at once by one shopper never pass the cap: the accept transaction
// locks the shopper's users row before it counts.
func TestSponsoredCap_ConcurrentAcceptsStopAtTheCap(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "cap-race@cap.com", 100000)
	deals := capDeals(t, server, brandID, 6)
	cookies, items := capShopper(t, server, "cap-race", 4*24*time.Hour, deals...)

	var won int64
	hammer(t, len(deals), func(i int) {
		if code, _ := capAccept(server, cookies, deals[i], items[i]); code == http.StatusCreated {
			atomic.AddInt64(&won, 1)
		}
	})
	if won != sponsoredAcceptsPerBrandPerWeek {
		t.Errorf("%d concurrent accepts won, want %d", won, sponsoredAcceptsPerBrandPerWeek)
	}
	if n := mlCount(t, server, "SELECT COUNT(*) FROM swap_events WHERE user_id = 'cap-race' AND action = 'accepted'"); n != 3 {
		t.Errorf("accepted events %d, want 3", n)
	}
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE brand_user_id = ? AND type = 'swap_fee'", brandID); n != 3 {
		t.Errorf("swap fees %d, want 3", n)
	}
	mlAssertBalanced(t, server, brandID)
}

// An account younger than a day is offered no sponsored swap and cannot
// accept one (no fee is charged); a house deal is still offered. A day later
// the sponsored swap is offered and accepted.
func TestSponsoredCap_NewAccountGetsNoSponsoredSwap(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "cap-new@cap.com", 100000)
	dealID := mlSkuDeal(t, server, brandID, 200, 100000)
	var houseDeal int
	if err := server.db.QueryRow(`INSERT INTO brand_deals (competitor_product, offer_brand, offer_product, discount_cents,
		total_budget_cents, status, deal_type, review_status)
		VALUES ('bread', 'House', 'House Bread', 200, 0, 'active', 'sku_swap', 'approved') RETURNING id`).Scan(&houseDeal); err != nil {
		t.Fatalf("insert house deal: %v", err)
	}
	cookies, items := capShopper(t, server, "cap-new", time.Hour, dealID)

	if swap := server.checkDealsForItems("cap-new", []ListItem{{ID: capItem(t, server, "cap-new", "Milk"), Name: "Milk", Department: "Dairy"}}); swap != nil {
		t.Errorf("a new account was offered sponsored deal %d", swap.DealID)
	}
	if swap := server.checkDealsForItems("cap-new", []ListItem{{ID: capItem(t, server, "cap-new", "Bread"), Name: "Bread", Department: "Bakery"}}); swap == nil || swap.DealID != houseDeal {
		t.Errorf("a new account must still be offered the house deal, got %+v", swap)
	}
	if code, body := capAccept(server, cookies, dealID, items[0]); code != http.StatusBadRequest {
		t.Fatalf("new account accepts a sponsored swap: %d %s, want 400", code, body)
	}
	for q, want := range map[string]int{
		"SELECT COUNT(*) FROM swap_events WHERE deal_id = ? AND action = 'accepted'": 0,
		"SELECT COUNT(*) FROM brand_transactions WHERE deal_id = ?":                  0,
		"SELECT COUNT(*) FROM swap_rebates WHERE deal_id = ?":                        0,
		"SELECT budget_spent_cents FROM brand_deals WHERE id = ?":                    0,
	} {
		if n := mlCount(t, server, q, dealID); n != want {
			t.Errorf("refused accept: %s = %d, want %d", q, n, want)
		}
	}

	server.db.Exec("UPDATE users SET created_at = NOW() - INTERVAL '25 hours' WHERE id = 'cap-new'")
	if swap := server.checkDealsForItems("cap-new", []ListItem{{ID: capItem(t, server, "cap-new", "Milk"), Name: "Milk", Department: "Dairy"}}); swap == nil || swap.DealID != dealID {
		t.Errorf("a day-old account must be offered the sponsored deal, got %+v", swap)
	}
	if code, body := capAccept(server, cookies, dealID, items[0]); code != http.StatusCreated {
		t.Errorf("a day-old account accepts: %d %s, want 201", code, body)
	}
}

// The cap is per brand account, whatever name its deals carry.
func TestSponsoredCap_CountsTheBrandAccountNotTheName(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "cap-names@cap.com", 100000)
	deals := capDeals(t, server, brandID, 4)
	for i, name := range []string{"Acme", "Acme Farms", "Other Name", "Yet Another"} {
		server.db.Exec("UPDATE brand_deals SET offer_brand = ? WHERE id = ?", name, deals[i])
	}
	cookies, items := capShopper(t, server, "cap-names", 4*24*time.Hour, deals...)
	accepted := 0
	for i := range deals {
		if code, _ := capAccept(server, cookies, deals[i], items[i]); code == http.StatusCreated {
			accepted++
		}
	}
	if accepted != 3 {
		t.Errorf("%d accepts across one brand account's differently named deals, want 3", accepted)
	}
}
