package main

import (
	"net/http"
	"testing"
)

// REB-2: every offer-time gate (fully_free fraud gates, allergen hard filter)
// is enforced again inside the accept_swap transaction. An offer alone is not
// proof the user is still eligible when they tap accept.

// reb2User inserts a user aged by ageSQL (a datetime('now', ...) modifier) with
// an optional Clerk id and household, and returns session cookies.
func reb2User(t *testing.T, server *Server, id, clerkID string, householdID int, ageModifier string) []*http.Cookie {
	t.Helper()
	var clerk interface{}
	if clerkID != "" {
		clerk = clerkID
	}
	var hh interface{}
	if householdID > 0 {
		hh = householdID
	}
	if _, err := server.db.Exec(
		"INSERT INTO users (id, clerk_user_id, household_id, created_at, penny_deals) VALUES (?, ?, ?, datetime('now', ?), 1)",
		id, clerk, hh, ageModifier,
	); err != nil {
		t.Fatalf("insert user %s: %v", id, err)
	}
	token, err := server.sessions.CreateSession(id, "", "clerk")
	if err != nil {
		t.Fatalf("session for %s: %v", id, err)
	}
	return []*http.Cookie{{Name: "session", Value: token}}
}

func reb2Accept(server *Server, dealID, itemID int, cookies []*http.Cookie) int {
	rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse",
		map[string]interface{}{"text": "accept_swap", "swap_deal_id": dealID, "swap_item_id": itemID}, cookies)
	return rr.Code
}

func reb2Count(t *testing.T, server *Server, query string, args ...interface{}) int {
	t.Helper()
	var n int
	if err := server.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

func TestREB2_FullyFreeAcceptBlockedUnder72h(t *testing.T) {
	server := newTestServer(t)
	cookies := reb2User(t, server, "user-1", "clerk-user-1", 0, "-1 minutes")
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Free Product", "product", 500, 5000)
	server.db.Exec("INSERT INTO list_items (id, user_id, name, department) VALUES (1, 'user-1', 'Product', 'Other')")
	seedSwapOffer(t, server, "user-1", dealID, 1)

	if code := reb2Accept(server, dealID, 1, cookies); code != http.StatusBadRequest {
		t.Fatalf("accept by an account under 72h old: got %d, want 400", code)
	}
	if n := reb2Count(t, server, "SELECT COUNT(*) FROM swap_events WHERE deal_id = ? AND action = 'accepted'", dealID); n != 0 {
		t.Errorf("accepted swap_events rows: got %d, want 0", n)
	}
	if n := reb2Count(t, server, "SELECT COUNT(*) FROM swap_rebates WHERE deal_id = ?", dealID); n != 0 {
		t.Errorf("swap_rebates rows: got %d, want 0", n)
	}
}

func TestREB2_FullyFreeAcceptBlockedWithoutVerifiedIdentity(t *testing.T) {
	server := newTestServer(t)
	cookies := reb2User(t, server, "user-1", "", 0, "-4 days")
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Free Product", "product", 500, 5000)
	server.db.Exec("INSERT INTO list_items (id, user_id, name, department) VALUES (1, 'user-1', 'Product', 'Other')")
	seedSwapOffer(t, server, "user-1", dealID, 1)

	if code := reb2Accept(server, dealID, 1, cookies); code != http.StatusBadRequest {
		t.Fatalf("accept without a verified identity: got %d, want 400", code)
	}
	if n := reb2Count(t, server, "SELECT COUNT(*) FROM swap_rebates WHERE deal_id = ?", dealID); n != 0 {
		t.Errorf("swap_rebates rows: got %d, want 0", n)
	}
}

func reb2Household(t *testing.T, server *Server) (int, []*http.Cookie, []*http.Cookie) {
	t.Helper()
	server.db.Exec("INSERT INTO households (id) VALUES (1)")
	c1 := reb2User(t, server, "user-1", "clerk-user-1", 1, "-4 days")
	c2 := reb2User(t, server, "user-2", "clerk-user-2", 1, "-4 days")
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Free Product", "product", 500, 5000)
	server.db.Exec("INSERT INTO list_items (id, user_id, name, department) VALUES (1, 'user-1', 'Product', 'Other')")
	server.db.Exec("INSERT INTO list_items (id, user_id, name, department) VALUES (2, 'user-2', 'Product', 'Other')")
	seedSwapOffer(t, server, "user-1", dealID, 1)
	seedSwapOffer(t, server, "user-2", dealID, 2)
	return dealID, c1, c2
}

func TestREB2_FullyFreeSecondHouseholdMemberBlocked(t *testing.T) {
	server := newTestServer(t)
	dealID, c1, c2 := reb2Household(t, server)

	if code := reb2Accept(server, dealID, 1, c1); code != http.StatusCreated {
		t.Fatalf("first member accept: got %d, want 201", code)
	}
	if code := reb2Accept(server, dealID, 2, c2); code != http.StatusBadRequest {
		t.Fatalf("second member accept of the same fully_free deal: got %d, want 400", code)
	}
	if n := reb2Count(t, server, "SELECT COUNT(*) FROM swap_rebates WHERE deal_id = ?", dealID); n != 1 {
		t.Errorf("swap_rebates rows for the deal: got %d, want 1", n)
	}
}

func TestREB2_FullyFreeConcurrentHouseholdAcceptsOneWins(t *testing.T) {
	server := newTestServer(t)
	dealID, c1, c2 := reb2Household(t, server)

	const n = 8
	codes := make([]int, n)
	hammer(t, n, func(i int) {
		if i%2 == 0 {
			codes[i] = reb2Accept(server, dealID, 1, c1)
		} else {
			codes[i] = reb2Accept(server, dealID, 2, c2)
		}
	})

	wins := 0
	for i, c := range codes {
		switch c {
		case http.StatusCreated:
			wins++
		case http.StatusBadRequest, http.StatusConflict:
		default:
			t.Errorf("accept %d: unexpected status %d", i, c)
		}
	}
	if wins != 1 {
		t.Errorf("accepts that succeeded: got %d, want exactly 1 per household", wins)
	}
	if got := reb2Count(t, server, "SELECT COUNT(*) FROM swap_rebates WHERE deal_id = ?", dealID); got != 1 {
		t.Errorf("swap_rebates rows for the deal: got %d, want 1", got)
	}
	if got := reb2Count(t, server, "SELECT COUNT(*) FROM swap_events WHERE deal_id = ? AND action = 'accepted'", dealID); got != 1 {
		t.Errorf("accepted swap_events rows: got %d, want 1", got)
	}
}

func TestREB2_AcceptBlockedByAllergenDeclaredAfterOffer(t *testing.T) {
	server := newTestServer(t)
	cookies := reb2User(t, server, "user-1", "clerk-user-1", 0, "-4 days")
	server.db.Exec(`INSERT INTO brand_deals (id, competitor_product, offer_brand, offer_product, discount_cents, total_budget_cents, status, deal_type, allergen_notes)
		VALUES (900, 'creamer', 'Acme', 'Acme Creamer', 75, 10000, 'active', 'sku_swap', 'Contains dairy proteins')`)
	server.db.Exec("INSERT INTO list_items (id, user_id, name, brand, department) VALUES (1, 'user-1', 'Creamer', 'Generic', 'Dairy & Eggs')")
	seedSwapOffer(t, server, "user-1", 900, 1)

	// The allergen is declared after Penny made the offer.
	server.db.Exec(`INSERT INTO user_dietary_profiles (user_id, allergens, diets) VALUES ('user-1', '["dairy"]', '[]')`)

	if code := reb2Accept(server, 900, 1, cookies); code != http.StatusBadRequest {
		t.Fatalf("accept of a deal that matches a declared allergen: got %d, want 400", code)
	}
	var name, brand string
	server.db.QueryRow("SELECT name, COALESCE(brand,'') FROM list_items WHERE id = 1").Scan(&name, &brand)
	if name != "Creamer" || brand != "Generic" {
		t.Errorf("list item changed: got %q/%q, want Creamer/Generic", name, brand)
	}
	if n := reb2Count(t, server, "SELECT COUNT(*) FROM swap_rebates WHERE deal_id = 900"); n != 0 {
		t.Errorf("swap_rebates rows: got %d, want 0", n)
	}
}

func TestREB2_FullyFreeEligibleUserAccepts(t *testing.T) {
	server := newTestServer(t)
	cookies := reb2User(t, server, "user-1", "clerk-user-1", 0, "-4 days")
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Free Product", "product", 500, 5000)
	server.db.Exec("INSERT INTO list_items (id, user_id, name, department) VALUES (1, 'user-1', 'Product', 'Other')")
	seedSwapOffer(t, server, "user-1", dealID, 1)

	if code := reb2Accept(server, dealID, 1, cookies); code != http.StatusCreated {
		t.Fatalf("eligible accept: got %d, want 201", code)
	}
	if n := reb2Count(t, server, "SELECT COUNT(*) FROM swap_rebates WHERE deal_id = ? AND status = 'pending_purchase'", dealID); n != 1 {
		t.Errorf("pending_purchase rebates: got %d, want 1", n)
	}
}

// Negative/idempotency: a second accept by the same eligible user pays nothing more.
func TestREB2_FullyFreeSameUserTwiceNoDuplicate(t *testing.T) {
	server := newTestServer(t)
	cookies := reb2User(t, server, "user-1", "clerk-user-1", 0, "-4 days")
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Free Product", "product", 500, 5000)
	server.db.Exec("INSERT INTO list_items (id, user_id, name, department) VALUES (1, 'user-1', 'Product', 'Other')")
	seedSwapOffer(t, server, "user-1", dealID, 1)

	if code := reb2Accept(server, dealID, 1, cookies); code != http.StatusCreated {
		t.Fatalf("first accept: got %d, want 201", code)
	}
	if code := reb2Accept(server, dealID, 1, cookies); code == http.StatusCreated {
		t.Fatalf("second accept: got 201, want a refusal")
	}
	if n := reb2Count(t, server, "SELECT COUNT(*) FROM swap_rebates WHERE deal_id = ?", dealID); n != 1 {
		t.Errorf("swap_rebates rows: got %d, want 1", n)
	}
}

// Auth: no session gets 401 and writes nothing.
func TestREB2_AcceptWithoutSessionUnauthorized(t *testing.T) {
	server := newTestServer(t)
	reb2User(t, server, "user-1", "clerk-user-1", 0, "-4 days")
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Free Product", "product", 500, 5000)
	server.db.Exec("INSERT INTO list_items (id, user_id, name, department) VALUES (1, 'user-1', 'Product', 'Other')")
	seedSwapOffer(t, server, "user-1", dealID, 1)

	if code := reb2Accept(server, dealID, 1, nil); code != http.StatusUnauthorized {
		t.Fatalf("accept without a session: got %d, want 401", code)
	}
	if n := reb2Count(t, server, "SELECT COUNT(*) FROM swap_rebates WHERE deal_id = ?", dealID); n != 0 {
		t.Errorf("swap_rebates rows: got %d, want 0", n)
	}
}

// Cross-household: an accept in one household does not block another household.
func TestREB2_FullyFreeOtherHouseholdNotBlocked(t *testing.T) {
	server := newTestServer(t)
	server.db.Exec("INSERT INTO households (id) VALUES (1)")
	server.db.Exec("INSERT INTO households (id) VALUES (2)")
	c1 := reb2User(t, server, "user-1", "clerk-user-1", 1, "-4 days")
	c2 := reb2User(t, server, "user-2", "clerk-user-2", 2, "-4 days")
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Free Product", "product", 500, 5000)
	server.db.Exec("INSERT INTO list_items (id, user_id, name, department) VALUES (1, 'user-1', 'Product', 'Other')")
	server.db.Exec("INSERT INTO list_items (id, user_id, name, department) VALUES (2, 'user-2', 'Product', 'Other')")
	seedSwapOffer(t, server, "user-1", dealID, 1)
	seedSwapOffer(t, server, "user-2", dealID, 2)

	if code := reb2Accept(server, dealID, 1, c1); code != http.StatusCreated {
		t.Fatalf("household 1 accept: got %d, want 201", code)
	}
	if code := reb2Accept(server, dealID, 2, c2); code != http.StatusCreated {
		t.Fatalf("household 2 accept: got %d, want 201", code)
	}
}

// A created_at that cannot be read (here: no user row at all) must block,
// not let the user through as the old inline gate did.
func TestREB2_OfferGateUnparseableCreatedAtBlocks(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Free Product", "product", 500, 5000)
	if !fullyFreeBlocked(server.db, "no-such-user", dealID, 0) {
		t.Fatal("fullyFreeBlocked for an unknown user: got false, want true (fail closed)")
	}
	reb2User(t, server, "user-1", "clerk-user-1", 0, "-4 days")
	if fullyFreeBlocked(server.db, "user-1", dealID, 1) {
		t.Fatal("fullyFreeBlocked for an eligible user: got true, want false")
	}
}
