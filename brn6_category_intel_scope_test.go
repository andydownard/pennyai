package main

// BRN-6: GET /brand/category-intel/{q} counts live (active) deals only, and
// treats '%', '_' and '\' in the search term literally. FIX_LIST row 15: it
// returns category totals only (never another brand's per-deal counts) and
// nothing for a group of fewer than five shoppers.

import (
	"fmt"
	"net/http"
	"testing"
)

// createPendingDeal creates a deal through POST /brand/deals and leaves it in
// pending_review, as a real brand's new deal is.
func createPendingDeal(t *testing.T, server *Server, cookie *http.Cookie, competitor, offerProduct string) int {
	t.Helper()
	rr := doRequest(server.handleBrandDeals, "POST", "/brand/deals", map[string]interface{}{
		"competitor_product":     competitor,
		"offer_brand":            "ZetaBrand",
		"offer_product":          offerProduct,
		"discount_cents":         150,
		"daily_budget_cents":     10000,
		"offer_price_cents":      499,
		"competitor_price_cents": 599,
	}, []*http.Cookie{cookie})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create deal: expected 201, got %d: %s", rr.Code, rr.Body.String())
	}
	var id int
	switch v := parseJSON(rr)["id"].(type) {
	case float64:
		id = int(v)
	case string:
		fmt.Sscanf(v, "%d", &id)
	}
	return id
}

// brn6Offer records an offer of dealID to n new shoppers.
func brn6Offer(t *testing.T, server *Server, dealID, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		uid := fmt.Sprintf("brn6-shopper-%d-%d", dealID, i)
		server.db.Exec("INSERT INTO users (id) VALUES (?) ON CONFLICT DO NOTHING", uid)
		if _, err := server.db.Exec("INSERT INTO swap_events (user_id, deal_id, action) VALUES (?, ?, 'offered')", uid, dealID); err != nil {
			t.Fatalf("insert swap event: %v", err)
		}
	}
}

// intelBody GETs path and returns the decoded reply.
func intelBody(t *testing.T, server *Server, cookie *http.Cookie, path string) map[string]interface{} {
	t.Helper()
	rr := doRequest(server.handleCategoryIntel, "GET", path, nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("GET %s: expected 200, got %d: %s", path, rr.Code, rr.Body.String())
	}
	body := parseJSON(rr)
	if d, _ := body["details"].([]interface{}); len(d) != 0 {
		t.Errorf("GET %s: per-deal details returned: %v", path, d)
	}
	if b, _ := body["top_brands"].([]interface{}); len(b) != 0 {
		t.Errorf("GET %s: per-brand counts returned: %v", path, b)
	}
	return body
}

func intelOffered(t *testing.T, server *Server, cookie *http.Cookie, path string) float64 {
	t.Helper()
	v, _ := intelBody(t, server, cookie, path)["total_offered"].(float64)
	return v
}

func TestCategoryIntel_HidesUnapprovedDealsOfOtherBrands(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := brandRegister(t, server, "brn6-a@brand.com", "password1234", "ZetaCo")
	cookieB, _ := brandRegister(t, server, "brn6-b@brand.com", "password1234", "SpyCo")

	dealID := createPendingDeal(t, server, cookieA, "Zeta Cola", "Zeta Secret Cola 6pk")
	brn6Offer(t, server, dealID, 5)

	if n := intelOffered(t, server, cookieB, "/brand/category-intel/cola"); n != 0 {
		t.Errorf("brand B counts brand A's pending_review deal: total_offered = %v", n)
	}
}

func TestCategoryIntel_HidesRejectedAndPaused(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := brandRegister(t, server, "brn6-rej-a@brand.com", "password1234", "ZetaCo")
	cookieB, _ := brandRegister(t, server, "brn6-rej-b@brand.com", "password1234", "SpyCo")

	dealID := createPendingDeal(t, server, cookieA, "Zeta Cola", "Zeta Secret Cola 6pk")
	brn6Offer(t, server, dealID, 5)

	for _, status := range []string{"rejected", "paused", "deleted"} {
		if _, err := server.db.Exec("UPDATE brand_deals SET status = ? WHERE id = ?", status, dealID); err != nil {
			t.Fatalf("set status %s: %v", status, err)
		}
		if n := intelOffered(t, server, cookieB, "/brand/category-intel/cola"); n != 0 {
			t.Errorf("status %s: brand B counts brand A's deal: %v", status, n)
		}
	}
}

func TestCategoryIntel_CountsActiveDeals(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := brandRegister(t, server, "brn6-act-a@brand.com", "password1234", "TestBrandCo")
	cookieB, _ := brandRegister(t, server, "brn6-act-b@brand.com", "password1234", "OtherCo")

	cookieC, _ := brandRegister(t, server, "brn6-act-c@brand.com", "password1234", "ThirdCo")

	dealA := createTestDeal(t, server, cookieA) // active, competitor "Competitor Cola 12pk"
	dealC := createTestDeal(t, server, cookieC)
	brn6Offer(t, server, dealA, 3)
	brn6Offer(t, server, dealC, 3)

	if n := intelOffered(t, server, cookieB, "/brand/category-intel/cola"); n != 6 {
		t.Errorf("active deals of two rivals: total_offered = %v, want 6", n)
	}
	// Case-insensitive match still works.
	if n := intelOffered(t, server, cookieB, "/brand/category-intel/COLA"); n != 6 {
		t.Errorf("upper-case term: total_offered = %v, want 6", n)
	}
}

// One rival's deal alone is never shown, however many shoppers it reached:
// a narrow search must not isolate a single competitor.
func TestCategoryIntel_SingleRivalSuppressed(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := brandRegister(t, server, "brn6-one-a@brand.com", "password1234", "TestBrandCo")
	cookieB, _ := brandRegister(t, server, "brn6-one-b@brand.com", "password1234", "OtherCo")
	brn6Offer(t, server, createTestDeal(t, server, cookieA), 8)
	body := intelBody(t, server, cookieB, "/brand/category-intel/cola")
	if body["suppressed"] != true || body["total_offered"].(float64) != 0 {
		t.Errorf("one rival: want suppressed, got %v", body)
	}
}

// The caller's own deals are left out of the totals.
func TestCategoryIntel_ExcludesCallersOwnDeals(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := brandRegister(t, server, "brn6-own-a@brand.com", "password1234", "TestBrandCo")
	cookieB, _ := brandRegister(t, server, "brn6-own-b@brand.com", "password1234", "OtherCo")
	cookieC, _ := brandRegister(t, server, "brn6-own-c@brand.com", "password1234", "ThirdCo")
	brn6Offer(t, server, createTestDeal(t, server, cookieA), 3)
	brn6Offer(t, server, createTestDeal(t, server, cookieC), 3)
	// A's own deal would make a second brand, but it does not count for A.
	if n := intelOffered(t, server, cookieA, "/brand/category-intel/cola"); n != 0 {
		t.Errorf("A sees C alone (A's own deal excluded): total_offered = %v, want 0", n)
	}
	brn6Offer(t, server, createTestDeal(t, server, cookieB), 3)
	if n := intelOffered(t, server, cookieA, "/brand/category-intel/cola"); n != 6 {
		t.Errorf("A sees B and C: total_offered = %v, want 6 (A's own 3 left out)", n)
	}
}

// Each action has its own floor: five shoppers offered but four accepting
// shows the offers and hides the accepts.
func TestCategoryIntel_FloorPerAction(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := brandRegister(t, server, "brn6-act2-a@brand.com", "password1234", "TestBrandCo")
	cookieB, _ := brandRegister(t, server, "brn6-act2-b@brand.com", "password1234", "OtherCo")
	cookieC, _ := brandRegister(t, server, "brn6-act2-c@brand.com", "password1234", "ThirdCo")
	dealA := createTestDeal(t, server, cookieA)
	brn6Offer(t, server, dealA, 3)
	brn6Offer(t, server, createTestDeal(t, server, cookieC), 3)
	for i := 0; i < 4; i++ {
		server.db.Exec("INSERT INTO swap_events (user_id, deal_id, action) VALUES (?, ?, 'accepted')", fmt.Sprintf("brn6-shopper-%d-%d", dealA, i%3), dealA)
	}
	body := intelBody(t, server, cookieB, "/brand/category-intel/cola")
	if body["total_offered"].(float64) != 6 || body["total_swap_outs"].(float64) != 0 {
		t.Errorf("accepts from 3 shoppers must be hidden: got %v", body)
	}
}

func TestCategoryIntel_SmallGroupSuppressed(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := brandRegister(t, server, "brn6-small-a@brand.com", "password1234", "TestBrandCo")
	cookieB, _ := brandRegister(t, server, "brn6-small-b@brand.com", "password1234", "OtherCo")

	dealID := createTestDeal(t, server, cookieA)
	brn6Offer(t, server, dealID, 4)
	body := intelBody(t, server, cookieB, "/brand/category-intel/cola")
	if body["suppressed"] != true || body["total_offered"].(float64) != 0 || body["total_swap_outs"].(float64) != 0 {
		t.Errorf("4 shoppers: want suppressed zero totals, got %v", body)
	}
}

func TestCategoryIntel_PercentIsLiteral(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := brandRegister(t, server, "brn6-pct-a@brand.com", "password1234", "TestBrandCo")
	cookieB, _ := brandRegister(t, server, "brn6-pct-b@brand.com", "password1234", "OtherCo")

	dealID := createTestDeal(t, server, cookieA) // active, "Competitor Cola 12pk"
	brn6Offer(t, server, dealID, 5)

	for _, path := range []string{
		"/brand/category-intel/%25%25", // "%%"
		"/brand/category-intel/__",
		"/brand/category-intel/C_la",
		"/brand/category-intel/%5C%25", // `\%`
	} {
		if n := intelOffered(t, server, cookieB, path); n != 0 {
			t.Errorf("GET %s: wildcard matched, total_offered = %v, want 0", path, n)
		}
	}
}

func TestCategoryIntel_ShortTermRejected(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := brandRegister(t, server, "brn6-short@brand.com", "password1234", "ShortCo")

	for _, path := range []string{"/brand/category-intel/a", "/brand/category-intel/%20a%20", "/brand/category-intel/"} {
		rr := doRequest(server.handleCategoryIntel, "GET", path, nil, []*http.Cookie{cookie})
		if rr.Code != http.StatusBadRequest {
			t.Errorf("GET %s: expected 400, got %d", path, rr.Code)
		}
	}
}

func TestCategoryIntel_RequiresBrandSession(t *testing.T) {
	server := newTestServer(t)
	rr := doRequest(server.handleCategoryIntel, "GET", "/brand/category-intel/cola", nil, nil)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 without a brand session, got %d", rr.Code)
	}
}
