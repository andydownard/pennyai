package main

// BRN-6: GET /brand/category-intel/{q} shows live (active) deals only, and
// treats '%', '_' and '\' in the search term literally.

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

func intelDetails(t *testing.T, server *Server, cookie *http.Cookie, path string) []map[string]interface{} {
	t.Helper()
	rr := doRequest(server.handleCategoryIntel, "GET", path, nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("GET %s: expected 200, got %d: %s", path, rr.Code, rr.Body.String())
	}
	raw, ok := parseJSON(rr)["details"].([]interface{})
	if !ok {
		t.Fatalf("GET %s: details is not an array: %s", path, rr.Body.String())
	}
	out := make([]map[string]interface{}, 0, len(raw))
	for _, d := range raw {
		if m, ok := d.(map[string]interface{}); ok {
			out = append(out, m)
		}
	}
	return out
}

func hasOfferProduct(details []map[string]interface{}, product string) bool {
	for _, d := range details {
		if d["offer_product"] == product {
			return true
		}
	}
	return false
}

func TestCategoryIntel_HidesUnapprovedDealsOfOtherBrands(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := brandRegister(t, server, "brn6-a@brand.com", "password1234", "ZetaCo")
	cookieB, _ := brandRegister(t, server, "brn6-b@brand.com", "password1234", "SpyCo")

	createPendingDeal(t, server, cookieA, "Zeta Cola", "Zeta Secret Cola 6pk")

	details := intelDetails(t, server, cookieB, "/brand/category-intel/cola")
	if hasOfferProduct(details, "Zeta Secret Cola 6pk") {
		t.Errorf("brand B can see brand A's pending_review deal: %v", details)
	}
}

func TestCategoryIntel_HidesRejectedAndPaused(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := brandRegister(t, server, "brn6-rej-a@brand.com", "password1234", "ZetaCo")
	cookieB, _ := brandRegister(t, server, "brn6-rej-b@brand.com", "password1234", "SpyCo")

	dealID := createPendingDeal(t, server, cookieA, "Zeta Cola", "Zeta Secret Cola 6pk")

	for _, status := range []string{"rejected", "paused", "deleted"} {
		if _, err := server.db.Exec("UPDATE brand_deals SET status = ? WHERE id = ?", status, dealID); err != nil {
			t.Fatalf("set status %s: %v", status, err)
		}
		details := intelDetails(t, server, cookieB, "/brand/category-intel/cola")
		if hasOfferProduct(details, "Zeta Secret Cola 6pk") {
			t.Errorf("status %s: brand B can see brand A's deal", status)
		}
	}
}

func TestCategoryIntel_ShowsActiveDeals(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := brandRegister(t, server, "brn6-act-a@brand.com", "password1234", "TestBrandCo")
	cookieB, _ := brandRegister(t, server, "brn6-act-b@brand.com", "password1234", "OtherCo")

	createTestDeal(t, server, cookieA) // active, competitor "Competitor Cola 12pk"

	details := intelDetails(t, server, cookieB, "/brand/category-intel/cola")
	if !hasOfferProduct(details, "TestBrand Cola 12pk") {
		t.Errorf("active deal missing from intel: %v", details)
	}
	// Case-insensitive match still works.
	details = intelDetails(t, server, cookieB, "/brand/category-intel/COLA")
	if !hasOfferProduct(details, "TestBrand Cola 12pk") {
		t.Errorf("active deal missing from intel for upper-case term: %v", details)
	}
}

func TestCategoryIntel_PercentIsLiteral(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := brandRegister(t, server, "brn6-pct-a@brand.com", "password1234", "TestBrandCo")
	cookieB, _ := brandRegister(t, server, "brn6-pct-b@brand.com", "password1234", "OtherCo")

	createTestDeal(t, server, cookieA) // active, "Competitor Cola 12pk"

	for _, path := range []string{
		"/brand/category-intel/%25%25", // "%%"
		"/brand/category-intel/__",
		"/brand/category-intel/C_la",
		"/brand/category-intel/%5C%25", // `\%`
	} {
		if details := intelDetails(t, server, cookieB, path); len(details) != 0 {
			t.Errorf("GET %s: wildcard matched %d deals, want 0", path, len(details))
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
