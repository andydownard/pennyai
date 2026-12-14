package main

// Security review 2026-12-14, item 1. A brand reads only alerts about its own
// live deals, keyed by its brand account (category_alerts.brand_user_id), and
// only when every number in the alert has at least five shoppers behind it.
// The free-text offer_brand never grants access: any brand can type a rival's
// name on a deal it never gets approved.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

// secAlertDeal creates a deal through the portal, offering offerBrand's yogurt
// in place of Yoplait, and returns its id (pending review).
func secAlertDeal(t *testing.T, server *Server, cookie *http.Cookie, offerBrand string) int {
	t.Helper()
	rr := doRequest(server.handleBrandDeals, "POST", "/brand/deals", map[string]interface{}{
		"competitor_product": "Yoplait Yogurt",
		"offer_brand":        offerBrand,
		"offer_product":      "Greek Yogurt Plain",
		"discount_cents":     300,
		"daily_budget_cents": 100000,
	}, []*http.Cookie{cookie})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create deal: %d %s", rr.Code, rr.Body.String())
	}
	return int(parseJSON(rr)["id"].(float64))
}

func secAlertLive(t *testing.T, server *Server, dealID int) {
	t.Helper()
	if _, err := server.db.Exec("UPDATE brand_deals SET status = 'active', review_status = 'approved' WHERE id = ?", dealID); err != nil {
		t.Fatal(err)
	}
}

// secAlertSurge gives dealID a rising-star pattern from `shoppers` different
// shoppers, each offered `offersEach` times in both windows: none accepted
// 8 to 30 days ago, and all but one accepted in the last week.
func secAlertSurge(t *testing.T, server *Server, dealID, shoppers, offersEach int) {
	t.Helper()
	for i := 0; i < shoppers; i++ {
		uid := fmt.Sprintf("secalert-%d-%d", dealID, i)
		if _, err := server.db.Exec("INSERT INTO users (id) VALUES (?)", uid); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < offersEach; j++ {
			server.db.Exec("INSERT INTO swap_events (user_id, deal_id, action, created_at) VALUES (?, ?, 'offered', NOW() - INTERVAL '10 days')", uid, dealID)
			server.db.Exec("INSERT INTO swap_events (user_id, deal_id, action, created_at) VALUES (?, ?, 'offered', NOW() - INTERVAL '2 days')", uid, dealID)
		}
		if i > 0 {
			server.db.Exec("INSERT INTO swap_events (user_id, deal_id, action, created_at) VALUES (?, ?, 'accepted', NOW() - INTERVAL '2 days')", uid, dealID)
		}
	}
}

func secBrandAlerts(t *testing.T, server *Server, cookie *http.Cookie) []map[string]interface{} {
	t.Helper()
	rr := doRequest(server.handleCategoryAlerts, "GET", "/brand/category-alerts", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /brand/category-alerts: %d %s", rr.Code, rr.Body.String())
	}
	var got []map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode %s: %v", rr.Body.String(), err)
	}
	return got
}

// secAdminAlertCount is how many rising_star alerts the admin sees (the
// surges also raise a category-wide alert, which is admin only anyway).
func secAdminAlertCount(t *testing.T, server *Server) int {
	t.Helper()
	admin, _ := loginUser(t, server, testAdminPhone)
	rr := doRequest(server.handleCategoryAlerts, "GET", "/api/admin/category-alerts", nil, []*http.Cookie{admin})
	var got []map[string]interface{}
	json.Unmarshal(rr.Body.Bytes(), &got)
	n := 0
	for _, a := range got {
		if a["alert_type"] == "rising_star" {
			n++
		}
	}
	return n
}

// The spoof the review confirmed: a rival names the victim's brand on a deal
// (pending, or even approved) and reads nothing of the victim's. The victim
// still sees its own alert.
func TestSec_CategoryAlerts_OfferBrandNameGrantsNothing(t *testing.T) {
	server := newTestServer(t)
	victimCookie, _ := brandRegister(t, server, "victim@secalerts.com", "password1234", "Chobani Inc")
	pendingCookie, _ := brandRegister(t, server, "pending@secalerts.com", "password1234", "Rival Inc")
	liveCookie, _ := brandRegister(t, server, "live@secalerts.com", "password1234", "Other Rival Inc")

	victimDeal := secAlertDeal(t, server, victimCookie, "Chobani")
	secAlertLive(t, server, victimDeal)
	secAlertSurge(t, server, victimDeal, 6, 1)
	server.processCategoryAlerts()

	secAlertDeal(t, server, pendingCookie, "Chobani") // never approved
	secAlertLive(t, server, secAlertDeal(t, server, liveCookie, "Chobani"))

	for name, cookie := range map[string]*http.Cookie{"pending rival": pendingCookie, "live rival": liveCookie} {
		if got := secBrandAlerts(t, server, cookie); len(got) != 0 {
			t.Errorf("%s reads the victim's alerts: %v", name, got)
		}
	}
	got := secBrandAlerts(t, server, victimCookie)
	if len(got) != 1 || got[0]["brand"] != "Chobani" || got[0]["alert_type"] != "rising_star" {
		t.Errorf("victim sees %v, want its own rising_star alert", got)
	}
	if n := secAdminAlertCount(t, server); n != 1 {
		t.Errorf("admin sees %d alerts, want 1", n)
	}
}

// Under the floor (four shoppers behind the numbers, however many offers) the
// alert is raised for the admin only.
func TestSec_CategoryAlerts_UnderFiveShoppersAdminOnly(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := brandRegister(t, server, "small@secalerts.com", "password1234", "Small Inc")
	dealID := secAlertDeal(t, server, cookie, "SmallCo")
	secAlertLive(t, server, dealID)
	secAlertSurge(t, server, dealID, 4, 2) // 8 offers in each window, 4 shoppers
	server.processCategoryAlerts()

	if n := secAdminAlertCount(t, server); n != 1 {
		t.Fatalf("admin sees %d alerts, want the rising_star alert", n)
	}
	if got := secBrandAlerts(t, server, cookie); len(got) != 0 {
		t.Errorf("brand sees an alert from 4 shoppers: %v", got)
	}
}

// An alert drawn from a deal that is not live (paused here) stays admin only.
func TestSec_CategoryAlerts_NotLiveDealAdminOnly(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := brandRegister(t, server, "paused@secalerts.com", "password1234", "Paused Inc")
	dealID := secAlertDeal(t, server, cookie, "PausedCo")
	secAlertLive(t, server, dealID)
	server.db.Exec("UPDATE brand_deals SET status = 'paused' WHERE id = ?", dealID)
	secAlertSurge(t, server, dealID, 6, 1)
	server.processCategoryAlerts()

	if n := secAdminAlertCount(t, server); n != 1 {
		t.Fatalf("admin sees %d alerts, want 1", n)
	}
	if got := secBrandAlerts(t, server, cookie); len(got) != 0 {
		t.Errorf("brand sees an alert from a paused deal: %v", got)
	}
}

// Two accounts selling under the same name never share an alert: each is
// raised and deduplicated per account.
func TestSec_CategoryAlerts_PerAccountNotPerName(t *testing.T) {
	server := newTestServer(t)
	aCookie, _ := brandRegister(t, server, "a@secalerts.com", "password1234", "A Inc")
	bCookie, _ := brandRegister(t, server, "b@secalerts.com", "password1234", "B Inc")
	aDeal := secAlertDeal(t, server, aCookie, "Same")
	bDeal := secAlertDeal(t, server, bCookie, "Same")
	secAlertLive(t, server, aDeal)
	secAlertLive(t, server, bDeal)
	secAlertSurge(t, server, aDeal, 6, 1)
	secAlertSurge(t, server, bDeal, 7, 1)
	server.processCategoryAlerts()
	server.processCategoryAlerts() // a rerun adds nothing

	if n := secAdminAlertCount(t, server); n != 2 {
		t.Errorf("admin sees %d alerts, want one per account", n)
	}
	for name, c := range map[string]*http.Cookie{"A": aCookie, "B": bCookie} {
		if got := secBrandAlerts(t, server, c); len(got) != 1 {
			t.Errorf("brand %s sees %d alerts, want its own one", name, len(got))
		}
	}
}
