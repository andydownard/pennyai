package main

import (
	"net/http"
	"testing"
)

// LST-18 (step 3 only): POST /api/list/brand-resolve is rate limited per user.

func TestBrandResolve_RateLimited(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552620001")
	itemID := createListItem(t, server.db, userID, "Yogurt", "Dairy & Eggs")
	body := map[string]interface{}{"item_id": itemID, "brand": "Chobani", "product_category": "yogurt"}

	for i := 1; i <= 60; i++ {
		rr := doRequest(server.handleBrandResolve, "POST", "/api/list/brand-resolve", body, []*http.Cookie{cookie})
		if rr.Code != http.StatusOK {
			t.Fatalf("call %d: status %d, want 200; body=%s", i, rr.Code, rr.Body.String())
		}
	}
	var before int
	server.db.QueryRow("SELECT COUNT(*) FROM brand_choices WHERE user_id = ?", userID).Scan(&before)

	rr := doRequest(server.handleBrandResolve, "POST", "/api/list/brand-resolve", body, []*http.Cookie{cookie})
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("call 61: status %d, want 429", rr.Code)
	}
	var after int
	server.db.QueryRow("SELECT COUNT(*) FROM brand_choices WHERE user_id = ?", userID).Scan(&after)
	if after != before {
		t.Errorf("brand_choices grew from %d to %d on a limited call", before, after)
	}

	// Another user is not affected by the first user's limit.
	cookie2, user2 := loginUser(t, server, "5552620002")
	item2 := createListItem(t, server.db, user2, "Yogurt", "Dairy & Eggs")
	rr = doRequest(server.handleBrandResolve, "POST", "/api/list/brand-resolve",
		map[string]interface{}{"item_id": item2, "brand": "Fage"}, []*http.Cookie{cookie2})
	if rr.Code != http.StatusOK {
		t.Errorf("other user: status %d, want 200", rr.Code)
	}
}

func TestBrandResolve_OtherHouseholdItem404(t *testing.T) {
	server := newTestServer(t)
	_, userA := loginUser(t, server, "5552620003")
	cookieC, userC := loginUser(t, server, "5552620004")
	itemID := createListItem(t, server.db, userA, "Yogurt", "Dairy & Eggs")

	rr := doRequest(server.handleBrandResolve, "POST", "/api/list/brand-resolve",
		map[string]interface{}{"item_id": itemID, "brand": "Chobani", "product_category": "yogurt"},
		[]*http.Cookie{cookieC})
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rr.Code)
	}
	var brand string
	server.db.QueryRow("SELECT COALESCE(brand,'') FROM list_items WHERE id = ?", itemID).Scan(&brand)
	if brand != "" {
		t.Errorf("brand = %q, want unchanged", brand)
	}
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM brand_choices WHERE user_id = ?", userC).Scan(&n)
	if n != 0 {
		t.Errorf("brand_choices rows for C = %d, want 0", n)
	}
	if m := l26ModCount(t, server, itemID, ""); m != 0 {
		t.Errorf("item_modifications rows = %d, want 0", m)
	}
}
