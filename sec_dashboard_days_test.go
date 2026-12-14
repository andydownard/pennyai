package main

// Security review 2026-12-14, item 6. /brand/dashboard?days took any positive
// number, and each window is floored on its own, so ?days=N minus ?days=N-1
// gave one day's counts under five shoppers. The window is now one of a fixed
// set: 7, 30 or 90 days, or all time ("all", or no days at all).

import (
	"net/http"
	"testing"
)

func TestSec_BrandDashboardDaysAllowlist(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := brandRegister(t, server, "sec-days@brand.com", "password1234", "DaysCo")

	for _, q := range []string{"", "?days=7", "?days=30", "?days=90", "?days=all"} {
		rr := doRequest(server.handleBrandDashboard, "GET", "/brand/dashboard"+q, nil, []*http.Cookie{cookie})
		if rr.Code != http.StatusOK {
			t.Errorf("GET /brand/dashboard%s: %d %s, want 200", q, rr.Code, rr.Body.String())
		}
	}
	for _, q := range []string{"?days=1", "?days=6", "?days=8", "?days=14", "?days=29", "?days=31", "?days=365", "?days=0", "?days=-7", "?days=abc", "?days=7.0", "?days=07"} {
		rr := doRequest(server.handleBrandDashboard, "GET", "/brand/dashboard"+q, nil, []*http.Cookie{cookie})
		if rr.Code != http.StatusBadRequest {
			t.Errorf("GET /brand/dashboard%s: %d, want 400", q, rr.Code)
		}
	}
}

// ?days=all is the same window as no days at all.
func TestSec_BrandDashboardDaysAllIsAllTime(t *testing.T) {
	server := newTestServer(t)
	cookie, brandID := brandRegister(t, server, "sec-days-all@brand.com", "password1234", "AllCo")
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	floorEvents(t, server, dealID, "offered", "datetime('now')", floorShoppers("sda", 5)...)
	floorEvents(t, server, dealID, "offered", "datetime('now', '-200 days')", "sda-old")

	all := parseJSON(doRequest(server.handleBrandDashboard, "GET", "/brand/dashboard?days=all", nil, []*http.Cookie{cookie}))
	none := parseJSON(doRequest(server.handleBrandDashboard, "GET", "/brand/dashboard", nil, []*http.Cookie{cookie}))
	if all["total_swaps"] != float64(6) || none["total_swaps"] != float64(6) {
		t.Errorf("all time: days=all %v, no days %v, want 6 each", all["total_swaps"], none["total_swaps"])
	}
}
