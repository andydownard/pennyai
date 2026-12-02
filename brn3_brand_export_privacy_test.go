package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// BRN-3: the brand swaps CSV export carries no shopper identifier and honours
// the deal_id the portal sends.

const brn3SwapsHeader = "date,deal_id,competitor_product,offer_product,action"

// insertSwapEvent records one swap_event for userID on dealID.
func insertSwapEvent(t *testing.T, server *Server, userID string, dealID int, action string) {
	t.Helper()
	if _, err := server.db.Exec(`INSERT INTO swap_events (user_id, deal_id, item_id, action, created_at)
		VALUES (?, ?, NULL, ?, datetime('now'))`, userID, dealID, action); err != nil {
		t.Fatalf("inserting swap_event: %v", err)
	}
}

// csvLines splits a CSV body into its non-empty lines.
func csvLines(body string) []string {
	var out []string
	for _, l := range strings.Split(body, "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

func TestBrandExportSwaps_NoShopperIDs(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := brandRegister(t, server, "privacy@brand.com", "password1234", "PrivacyCo")
	dealID := createTestDeal(t, server, cookie)
	_, shopperID := loginUser(t, server, "5550001111")
	insertSwapEvent(t, server, shopperID, dealID, "offered")
	insertSwapEvent(t, server, shopperID, dealID, "accepted")

	rr := doRequest(server.handleBrandExport, "GET", "/brand/export?type=swaps", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	if strings.Contains(body, shopperID) {
		t.Errorf("export carries the shopper's user id %q:\n%s", shopperID, body)
	}
	if strings.Contains(body, "user_id") {
		t.Errorf("export header still names user_id:\n%s", body)
	}
	lines := csvLines(body)
	if len(lines) != 3 || lines[0] != brn3SwapsHeader {
		t.Errorf("want header %q plus 2 rows, got:\n%s", brn3SwapsHeader, body)
	}
}

func TestBrandExportSwaps_DealIDFilter(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := brandRegister(t, server, "dealfilter@brand.com", "password1234", "DealFilterCo")
	deal1 := createTestDeal(t, server, cookie)
	deal2 := createTestDeal(t, server, cookie)
	_, shopperID := loginUser(t, server, "5550002222")
	insertSwapEvent(t, server, shopperID, deal1, "offered")
	insertSwapEvent(t, server, shopperID, deal2, "offered")

	rr := doRequest(server.handleBrandExport, "GET", fmt.Sprintf("/brand/export?type=swaps&deal_id=%d", deal1), nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rr.Code, rr.Body.String())
	}
	lines := csvLines(rr.Body.String())
	if len(lines) != 2 {
		t.Fatalf("want header plus 1 row, got %d lines:\n%s", len(lines), rr.Body.String())
	}
	if !strings.Contains(lines[1], fmt.Sprintf(",%d,", deal1)) {
		t.Errorf("row is not for deal %d: %s", deal1, lines[1])
	}

	// Without deal_id the export still covers every deal of the brand.
	rr = doRequest(server.handleBrandExport, "GET", "/brand/export?type=swaps", nil, []*http.Cookie{cookie})
	if n := len(csvLines(rr.Body.String())); n != 3 {
		t.Errorf("unfiltered: want header plus 2 rows, got %d lines:\n%s", n, rr.Body.String())
	}
}

func TestBrandExportSwaps_DealIDOfOtherBrand_Empty(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := brandRegister(t, server, "brand-a@brand.com", "password1234", "A Co")
	cookieB, _ := brandRegister(t, server, "brand-b@brand.com", "password1234", "B Co")
	dealB := createTestDeal(t, server, cookieB)
	_, shopperID := loginUser(t, server, "5550003333")
	insertSwapEvent(t, server, shopperID, dealB, "offered")

	rr := doRequest(server.handleBrandExport, "GET", fmt.Sprintf("/brand/export?type=swaps&deal_id=%d", dealB), nil, []*http.Cookie{cookieA})
	if rr.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rr.Code, rr.Body.String())
	}
	lines := csvLines(rr.Body.String())
	if len(lines) != 1 || lines[0] != brn3SwapsHeader {
		t.Errorf("brand A sees brand B's swaps:\n%s", rr.Body.String())
	}
}

func TestBrandExportSwaps_BadDealID_400(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := brandRegister(t, server, "baddeal@brand.com", "password1234", "BadDealCo")

	for _, v := range []string{"abc", "1x", "-"} {
		rr := doRequest(server.handleBrandExport, "GET", "/brand/export?type=swaps&deal_id="+v, nil, []*http.Cookie{cookie})
		if rr.Code != http.StatusBadRequest {
			t.Errorf("deal_id=%s: got %d, want 400", v, rr.Code)
		}
		if ct := rr.Header().Get("Content-Type"); strings.Contains(ct, "csv") {
			t.Errorf("deal_id=%s: 400 served as %q, want JSON", v, ct)
		}
		if rr.Header().Get("Content-Disposition") != "" {
			t.Errorf("deal_id=%s: 400 carries an attachment header", v)
		}
		if msg, _ := parseJSON(rr)["error"].(string); msg == "" {
			t.Errorf("deal_id=%s: want a JSON error, got %s", v, rr.Body.String())
		}
	}
}

func TestBrandExport_RequiresSession(t *testing.T) {
	server := newTestServer(t)
	rr := doRequest(server.handleBrandExport, "GET", "/brand/export?type=swaps&deal_id=1", nil, nil)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("no cookie: got %d, want 401", rr.Code)
	}
}

func TestBrandExport_DealsAndTransactionsUnchanged(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := brandRegister(t, server, "compat@brand.com", "password1234", "CompatCo")

	want := map[string]string{
		"deals":        "id,competitor_product,offer_brand,offer_product,discount_cents,budget_cents,spent_cents,status,deal_type,created_at",
		"transactions": "date,type,amount_cents,description,stripe_id",
	}
	for typ, header := range want {
		rr := doRequest(server.handleBrandExport, "GET", "/brand/export?type="+typ, nil, []*http.Cookie{cookie})
		if rr.Code != http.StatusOK {
			t.Fatalf("%s: got %d", typ, rr.Code)
		}
		if lines := csvLines(rr.Body.String()); len(lines) == 0 || lines[0] != header {
			t.Errorf("%s header changed:\n%s", typ, rr.Body.String())
		}
		if ct := rr.Header().Get("Content-Type"); ct != "text/csv" {
			t.Errorf("%s Content-Type = %q", typ, ct)
		}
	}
}
