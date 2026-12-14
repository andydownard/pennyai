package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Every count a brand sees comes with the five-shopper floor
// (minAggregateShoppers, shownCount): a count with 1 to 4 different shoppers
// behind it is sent as null, shown as "Fewer than 5", and so is any rate or
// amount that would reveal it. Zero describes no one and is shown. Coordinator
// decision for PR 171: the Deals list, the dashboard, the deal's daily chart,
// decline reasons and the numbers beside them, and the weekly recap.

// floorEvents records action on dealID once for each shopper, at when (a SQL
// time expression), creating the shoppers as needed.
func floorEvents(t *testing.T, server *Server, dealID int, action, when string, shoppers ...string) {
	t.Helper()
	reason := ""
	if action == "declined" {
		reason = "price"
	}
	for _, u := range shoppers {
		server.db.Exec("INSERT INTO users (id) VALUES (?) ON CONFLICT (id) DO NOTHING", u)
		if _, err := server.db.Exec("INSERT INTO swap_events (user_id, deal_id, action, decline_reason, created_at) VALUES (?, ?, ?, ?, "+when+")",
			u, dealID, action, reason); err != nil {
			t.Fatalf("insert %s event for %s: %v", action, u, err)
		}
	}
}

func intRef(n int) *int { return &n }

func floorShoppers(prefix string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%s-%d", prefix, i+1)
	}
	return out
}

// floorBrandWithDeal registers a brand with one approved, live deal.
func floorBrandWithDeal(t *testing.T, server *Server, email string) (*http.Cookie, int, int) {
	t.Helper()
	cookie, brandID := mlFundedBrand(t, server, email, 0)
	return cookie, brandID, mlSkuDeal(t, server, brandID, 200, 0)
}

// The Deals list and the dashboard: six shoppers offered (one twice), five
// accepted, one declined. A second brand's three shoppers stay under five.
func TestFloor_DealsListAndDashboard(t *testing.T) {
	server := newTestServer(t)
	cookie, _, dealID := floorBrandWithDeal(t, server, "floor-a@camp.com")
	six := floorShoppers("fa", 6)
	floorEvents(t, server, dealID, "offered", "NOW()", append(six, six[0])...)
	floorEvents(t, server, dealID, "accepted", "NOW()", six[:5]...)
	floorEvents(t, server, dealID, "declined", "NOW()", six[5])

	small, _, smallDeal := floorBrandWithDeal(t, server, "floor-b@camp.com")
	three := floorShoppers("fb", 3)
	floorEvents(t, server, smallDeal, "offered", "NOW()", three...)
	floorEvents(t, server, smallDeal, "accepted", "NOW()", three[0])

	deals := func(c *http.Cookie) map[string]interface{} {
		t.Helper()
		rr := doRequest(server.handleBrandDeals, "GET", "/brand/deals", nil, []*http.Cookie{c})
		var list []map[string]interface{}
		if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil || len(list) != 1 {
			t.Fatalf("deals list: %d %s", rr.Code, rr.Body.String())
		}
		return list[0]
	}
	want := func(where string, got map[string]interface{}, fields map[string]interface{}) {
		t.Helper()
		for k, v := range fields {
			if g, ok := got[k]; !ok || g != v {
				t.Errorf("%s: %s = %v (present %v), want %v", where, k, g, ok, v)
			}
		}
	}
	want("deals list", deals(cookie), map[string]interface{}{"offered": 7.0, "accepted": 5.0, "declined": nil, "accept_rate": 71.0})
	want("deals list, small", deals(small), map[string]interface{}{"offered": nil, "accepted": nil, "declined": 0.0, "accept_rate": nil})

	dash := func(c *http.Cookie) map[string]interface{} {
		t.Helper()
		rr := doRequest(server.handleBrandDashboard, "GET", "/brand/dashboard", nil, []*http.Cookie{c})
		if rr.Code != http.StatusOK {
			t.Fatalf("dashboard: %d %s", rr.Code, rr.Body.String())
		}
		return parseJSON(rr)
	}
	big := dash(cookie)
	want("dashboard", big, map[string]interface{}{
		"total_swaps": 7.0, "total_accepted": 5.0, "total_declined": nil, "accept_rate": 71.0,
		"verified_purchases": 0.0, "pending_claims": 0.0, "purchase_rate": 0.0,
	})
	if days, _ := big["daily"].([]interface{}); len(days) != 1 {
		t.Errorf("daily %v, want one day", big["daily"])
	} else {
		want("dashboard day", days[0].(map[string]interface{}), map[string]interface{}{"offered": 7.0, "accepted": 5.0})
	}
	little := dash(small)
	want("dashboard, small", little, map[string]interface{}{
		"total_swaps": nil, "total_accepted": nil, "total_declined": 0.0, "accept_rate": nil, "purchase_rate": nil,
	})
	if days, _ := little["daily"].([]interface{}); len(days) != 1 {
		t.Errorf("small daily %v, want one day", little["daily"])
	} else {
		want("dashboard day, small", days[0].(map[string]interface{}), map[string]interface{}{"offered": nil, "accepted": nil})
	}
}

// The deal's daily chart: today has enough shoppers behind each count;
// yesterday's two shoppers are withheld, with the fees that would count them.
func TestFloor_DealDailyChart(t *testing.T) {
	server := newTestServer(t)
	cookie, _, dealID := floorBrandWithDeal(t, server, "floor-perf@camp.com")
	today := time.Now().Format("2006-01-02")
	yesterday := time.Now().AddDate(0, 0, -1).Format("2006-01-02")
	server.db.Exec(`INSERT INTO deal_performance_daily (deal_id, date, impressions, accepts, declines, revenue_cents, verified_count)
		VALUES (?, ?, 50, 20, 10, 3000, 5), (?, ?, 3, 2, 1, 300, 1)`, dealID, today, dealID, yesterday)
	five := floorShoppers("fp", 5)
	floorEvents(t, server, dealID, "offered", "NOW()", five...)
	floorEvents(t, server, dealID, "declined", "NOW()", five...)
	floorEvents(t, server, dealID, "offered", "NOW() - INTERVAL '1 day'", five[:2]...)
	floorEvents(t, server, dealID, "declined", "NOW() - INTERVAL '1 day'", five[0])

	rr := doRequest(server.handleBrandDealPerformance, "GET", fmt.Sprintf("/brand/deal-performance/%d", dealID), nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("performance: %d %s", rr.Code, rr.Body.String())
	}
	rows, _ := parseJSON(rr)["performance"].([]interface{})
	if len(rows) != 2 {
		t.Fatalf("performance rows %v, want 2", rows)
	}
	byDate := map[string]map[string]interface{}{}
	for _, r := range rows {
		m := r.(map[string]interface{})
		byDate[m["date"].(string)] = m
	}
	for k, v := range map[string]interface{}{"impressions": 50.0, "accepts": 20.0, "declines": 10.0, "revenue_cents": 3000.0, "verified_count": 5.0} {
		if got := byDate[today][k]; got != v {
			t.Errorf("today %s = %v, want %v", k, got, v)
		}
	}
	for _, k := range []string{"impressions", "accepts", "declines", "revenue_cents", "verified_count"} {
		if got, ok := byDate[yesterday][k]; !ok || got != nil {
			t.Errorf("yesterday %s = %v (present %v), want null", k, got, ok)
		}
	}
}

// Decline reasons and the numbers beside them on the deal page: three
// shoppers' offers and declines are withheld, a reason fewer than five
// shoppers gave is not listed at all, and no recommendation fires on a
// withheld count, since whether it fires would reveal it (security review
// 2026-12-14).
func TestFloor_DeclineReasonsAndRecommendations(t *testing.T) {
	server := newTestServer(t)
	cookie, brandID, dealID := floorBrandWithDeal(t, server, "floor-opt@camp.com")
	optimize := func(id int) (map[string]interface{}, string) {
		t.Helper()
		rr := doRequest(server.handleOptimizeDeal, "GET", fmt.Sprintf("/brand/optimize/%d", id), nil, []*http.Cookie{cookie})
		if rr.Code != http.StatusOK {
			t.Fatalf("optimize: %d %s", rr.Code, rr.Body.String())
		}
		return parseJSON(rr), rr.Body.String()
	}

	// Seven offers and three declines from three shoppers; nobody accepted.
	three := floorShoppers("fo", 3)
	floorEvents(t, server, dealID, "offered", "NOW()", append(three, three[0], three[0], three[1], three[1])...)
	floorEvents(t, server, dealID, "declined", "NOW()", three[0], three[0], three[1])
	body, raw := optimize(dealID)
	metrics := body["metrics"].(map[string]interface{})
	for k, v := range map[string]interface{}{"offered": nil, "accepted": 0.0, "declined": nil, "accept_rate": nil, "category_avg_rate": 0.0, "category_avg_hidden": true} {
		if got, ok := metrics[k]; !ok || got != v {
			t.Errorf("metrics %s = %v (present %v), want %v", k, got, ok, v)
		}
	}
	if reasons, _ := body["decline_reasons"].([]interface{}); len(reasons) != 0 {
		t.Errorf("decline reasons %v, want none listed under the floor", reasons)
	}
	if strings.Contains(raw, `"reason"`) {
		t.Errorf("the reason three shoppers gave is named: %s", raw)
	}
	if strings.Contains(raw, "7 impressions") || !strings.Contains(raw, "Fewer than 5 shoppers have seen this deal so far.") {
		t.Errorf("the impressions recommendation shows a withheld count: %s", raw)
	}

	// Ten offers from three shoppers and one acceptance: no low-rate advice,
	// which would say the hidden rate is under 20%, and no 10%.
	lowDeal := mlSkuDeal(t, server, brandID, 200, 0)
	floorEvents(t, server, lowDeal, "offered", "NOW()", append(three, three[0], three[0], three[0], three[1], three[1], three[2], three[2])...)
	floorEvents(t, server, lowDeal, "accepted", "NOW()", three[2])
	body, raw = optimize(lowDeal)
	if strings.Contains(raw, "10%") {
		t.Errorf("a recommendation shows the rate of one acceptance: %s", raw)
	}
	for _, rec := range body["recommendations"].([]interface{}) {
		switch title := rec.(map[string]interface{})["title"]; title {
		case "Increase discount to boost acceptance", "Fine-tune your discount":
			t.Errorf("rate advice %q fired under the floor: %s", title, raw)
		}
	}
	if !strings.Contains(raw, "Fewer than 5 shoppers have seen this deal so far.") {
		t.Errorf("ten offers from three shoppers: the volume tip must say fewer than 5 shoppers: %s", raw)
	}
}

// The category average beside a deal pools other brands only, and only when
// at least two of them and five shoppers are behind it (the intel floors).
func TestFloor_CategoryAverageNeedsTwoOtherBrandsAndFiveShoppers(t *testing.T) {
	server := newTestServer(t)
	cookie, _, dealID := floorBrandWithDeal(t, server, "floor-own@camp.com")
	_, _, rivalX := floorBrandWithDeal(t, server, "floor-x@camp.com")
	shoppers := floorShoppers("fc", 5)
	floorEvents(t, server, rivalX, "offered", "NOW()", shoppers...)
	floorEvents(t, server, rivalX, "accepted", "NOW()", shoppers[:3]...)
	floorEvents(t, server, dealID, "offered", "NOW()", "fc-own") // the brand's own swaps never count
	avg := func() interface{} {
		t.Helper()
		rr := doRequest(server.handleOptimizeDeal, "GET", fmt.Sprintf("/brand/optimize/%d", dealID), nil, []*http.Cookie{cookie})
		return parseJSON(rr)["metrics"].(map[string]interface{})["category_avg_rate"]
	}
	if got := avg(); got != 0.0 {
		t.Errorf("one other brand: category average %v, want 0 (hidden)", got)
	}
	_, _, rivalY := floorBrandWithDeal(t, server, "floor-y@camp.com")
	// Main's floor also needs two brands and five shoppers behind the accepts.
	more := []string{"fc-6", "fc-7", "fc-8", "fc-9", "fc-10"}
	floorEvents(t, server, rivalY, "offered", "NOW()", more...)
	floorEvents(t, server, rivalY, "accepted", "NOW()", more[:2]...)
	if got := avg(); got != 50.0 {
		t.Errorf("two other brands, ten offers, five accepted by five shoppers: category average %v, want 50", got)
	}
}

// The weekly recap carries the same floor.
func TestFloor_WeeklyRecap(t *testing.T) {
	server := newTestServer(t)
	_, brandID, dealID := floorBrandWithDeal(t, server, "floor-recap@camp.com")
	three := floorShoppers("fr", 3)
	floorEvents(t, server, dealID, "offered", "NOW() - INTERVAL '1 day'", three...)
	d := server.brandDigestFor(fmt.Sprint(brandID), "Acme", time.Now())
	if d.TotalOffered != nil || d.TotalAccepted == nil || *d.TotalAccepted != 0 || d.AcceptRate != nil {
		t.Errorf("recap counts %v %v %v, want offered withheld, accepted 0, rate withheld", d.TotalOffered, d.TotalAccepted, d.AcceptRate)
	}
	html := buildBrandDigestHTML(d)
	if !strings.Contains(html, "Fewer than 5") {
		t.Error("recap does not say Fewer than 5 for a withheld count")
	}
	if strings.Contains(html, "%!") {
		t.Errorf("recap has a formatting error: %s", html)
	}

	more := floorShoppers("fr", 6)
	floorEvents(t, server, dealID, "offered", "NOW() - INTERVAL '1 day'", more[3:]...)
	floorEvents(t, server, dealID, "accepted", "NOW() - INTERVAL '1 day'", more[:5]...)
	d = server.brandDigestFor(fmt.Sprint(brandID), "Acme", time.Now())
	if d.TotalOffered == nil || *d.TotalOffered != 6 || d.TotalAccepted == nil || *d.TotalAccepted != 5 || d.AcceptRate == nil || *d.AcceptRate != 83 {
		t.Errorf("recap counts %v %v %v, want 6, 5, 83", d.TotalOffered, d.TotalAccepted, d.AcceptRate)
	}
}

// Category alerts name one brand and give that brand's own rate, so a brand
// sees only the alerts keyed to its own account (security review 2026-12-14:
// never matched by the free-text brand name). Alerts about a rival, unkeyed
// alerts (under the floor, or raised before the key existed) and
// category-wide alerts are admin only.
func TestFloor_CategoryAlertsOnlyOwnBrand(t *testing.T) {
	server := newTestServer(t)
	cookie, ownBrand, dealID := floorBrandWithDeal(t, server, "floor-alert-own@camp.com")
	_, rivalBrand, rivalID := floorBrandWithDeal(t, server, "floor-alert-rival@camp.com")
	server.db.Exec(`UPDATE brand_deals SET offer_brand = 'OwnCo', category_id = 7 WHERE id = ?`, dealID)
	server.db.Exec(`UPDATE brand_deals SET offer_brand = 'RivalCo', category_id = 7 WHERE id = ?`, rivalID)
	for _, a := range []struct {
		brand string
		owner interface{}
	}{{"OwnCo", ownBrand}, {"RivalCo", rivalBrand}, {"", nil}, {"OwnCo", nil}} {
		if _, err := server.db.Exec(`INSERT INTO category_alerts (alert_type, brand, category_id, severity, message, data_json, brand_user_id) VALUES ('rate_drop', ?, 7, 'high', ?, '{}', ?)`, a.brand, a.brand+" alert", a.owner); err != nil {
			t.Fatalf("seed alert %q: %v", a.brand, err)
		}
	}
	rr := doRequest(server.handleCategoryAlerts, "GET", "/brand/category-alerts", nil, []*http.Cookie{cookie})
	var got []map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode %s: %v", rr.Body.String(), err)
	}
	if len(got) != 1 || got[0]["brand"] != "OwnCo" {
		t.Errorf("brand sees %v, want only its own OwnCo alert", got)
	}
}
