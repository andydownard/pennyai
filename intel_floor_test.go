package main

// FIX_LIST row 15, the rest of the pattern. PR 163 put category intel behind a
// privacy floor; three sibling endpoints still pooled other brands' numbers
// with the caller's own and showed groups of any size. They now follow the
// same rule, through the same helper (rivalCategoryTotals): other brands' live
// deals only, the caller's own deals left out, and a number shown only when at
// least minIntelBrands other brand accounts and minAggregateShoppers shoppers
// stand behind it. A hidden number is 0 with its *_hidden flag set. Rank against
// rival deals, and its band, are given only when the floor passes and the
// caller's own rate shows (security review 2026-12-14).

import (
	"fmt"
	"net/http"
	"testing"
)

// intelDeal is a live deal of the brand behind cookie in the seeded category
// (competitor "Competitor Cola 12pk", discount 150), offered to offers new
// shoppers, of whom the first accepts accept.
func intelDeal(t *testing.T, server *Server, cookie *http.Cookie, category string, offers, accepts int) int {
	t.Helper()
	id := createTestDeal(t, server, cookie)
	if _, err := server.db.Exec("UPDATE brand_deals SET category_id = (SELECT id FROM categories WHERE name = ?) WHERE id = ?", category, id); err != nil {
		t.Fatalf("set category %s: %v", category, err)
	}
	brn6Offer(t, server, id, offers)
	for i := 0; i < accepts; i++ {
		if _, err := server.db.Exec("INSERT INTO swap_events (user_id, deal_id, action) VALUES (?, ?, 'accepted')", fmt.Sprintf("brn6-shopper-%d-%d", id, i), id); err != nil {
			t.Fatalf("accept: %v", err)
		}
	}
	return id
}

// intelDecline records shopper i of dealID declining it for reason.
func intelDecline(t *testing.T, server *Server, dealID, i int, reason string) {
	t.Helper()
	if _, err := server.db.Exec("INSERT INTO swap_events (user_id, deal_id, action, decline_reason) VALUES (?, ?, 'declined', ?)", fmt.Sprintf("brn6-shopper-%d-%d", dealID, i), dealID, reason); err != nil {
		t.Fatalf("decline: %v", err)
	}
}

func intelGet(t *testing.T, h http.HandlerFunc, cookie *http.Cookie, path string) map[string]interface{} {
	t.Helper()
	rr := doRequest(h, "GET", path, nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("GET %s: got %d: %s", path, rr.Code, rr.Body.String())
	}
	return parseJSON(rr)
}

func near(got interface{}, want float64) bool {
	f, ok := got.(float64)
	return ok && f > want-0.001 && f < want+0.001
}

// --- /brand/optimize/{id}: the category benchmark ---

func TestOptimizeIntel_SingleRivalBenchmarkHidden(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := brandRegister(t, server, "if-opt1-a@brand.com", "password1234", "ACo")
	cookieB, _ := brandRegister(t, server, "if-opt1-b@brand.com", "password1234", "BCo")
	dealA := intelDeal(t, server, cookieA, "Milk", 10, 0)
	intelDeal(t, server, cookieB, "Milk", 8, 6)

	m := intelGet(t, server.handleOptimizeDeal, cookieA, fmt.Sprintf("/brand/optimize/%d", dealA))["metrics"].(map[string]interface{})
	if m["category_avg_rate"].(float64) != 0 || m["category_avg_hidden"] != true {
		t.Errorf("one rival brand: want the benchmark hidden, got rate %v hidden %v", m["category_avg_rate"], m["category_avg_hidden"])
	}
}

func TestOptimizeIntel_BenchmarkFromTwoRivalsLeavesOwnOut(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := brandRegister(t, server, "if-opt2-a@brand.com", "password1234", "ACo")
	cookieB, _ := brandRegister(t, server, "if-opt2-b@brand.com", "password1234", "BCo")
	cookieC, _ := brandRegister(t, server, "if-opt2-c@brand.com", "password1234", "CCo")
	dealA := intelDeal(t, server, cookieA, "Milk", 10, 0) // own: would drag the average down
	intelDeal(t, server, cookieB, "Milk", 6, 3)
	intelDeal(t, server, cookieC, "Milk", 6, 3)

	m := intelGet(t, server.handleOptimizeDeal, cookieA, fmt.Sprintf("/brand/optimize/%d", dealA))["metrics"].(map[string]interface{})
	if !near(m["category_avg_rate"], 50) || m["category_avg_hidden"] != false {
		t.Errorf("two rivals, 6 of 12 accepted: want 50%% shown, got %v hidden %v", m["category_avg_rate"], m["category_avg_hidden"])
	}
}

// --- /brand/competitive-intel ---

func competitiveDeal(t *testing.T, body map[string]interface{}, dealID int) map[string]interface{} {
	t.Helper()
	for _, d := range body["deals"].([]interface{}) {
		deal := d.(map[string]interface{})
		if int(deal["deal_id"].(float64)) == dealID {
			return deal
		}
	}
	t.Fatalf("deal %d not in %v", dealID, body["deals"])
	return nil
}

func TestCompetitiveIntel_SingleRivalHidden(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := brandRegister(t, server, "if-ci1-a@brand.com", "password1234", "ACo")
	cookieB, _ := brandRegister(t, server, "if-ci1-b@brand.com", "password1234", "BCo")
	dealA := intelDeal(t, server, cookieA, "Milk", 10, 5)
	intelDeal(t, server, cookieB, "Milk", 8, 6)

	body := intelGet(t, server.handleCompetitiveIntel, cookieA, "/brand/competitive-intel")
	deal := competitiveDeal(t, body, dealA)
	// The caller's own numbers show with five shoppers behind them.
	if deal["total_offered"].(float64) != 10 || deal["total_accepted"].(float64) != 5 {
		t.Errorf("own totals: got %v offered, %v accepted", deal["total_offered"], deal["total_accepted"])
	}
	if deal["category_avg_rate"].(float64) != 0 || deal["category_avg_hidden"] != true {
		t.Errorf("category average with one rival: got %v hidden %v", deal["category_avg_rate"], deal["category_avg_hidden"])
	}
	if deal["competing_deals"].(float64) != 0 || deal["competing_deals_hidden"] != true {
		t.Errorf("competing deals with one rival: got %v hidden %v", deal["competing_deals"], deal["competing_deals_hidden"])
	}
	if deal["category_rank"].(float64) != 0 || deal["category_rank_band"] != "" {
		t.Errorf("rank with one rival: want neither rank nor band, got rank %v band %v", deal["category_rank"], deal["category_rank_band"])
	}
	dairy := body["category_summary"].(map[string]interface{})["Dairy"].(map[string]interface{})
	if dairy["total_deals"].(float64) != 0 || dairy["total_deals_hidden"] != true ||
		dairy["avg_acceptance_rate"].(float64) != 0 || dairy["avg_acceptance_hidden"] != true ||
		dairy["your_deals"].(float64) != 1 {
		t.Errorf("Dairy summary with one rival: got %v", dairy)
	}
}

func TestCompetitiveIntel_TwoRivalsShownOwnDealsLeftOut(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := brandRegister(t, server, "if-ci2-a@brand.com", "password1234", "ACo")
	cookieB, _ := brandRegister(t, server, "if-ci2-b@brand.com", "password1234", "BCo")
	cookieC, _ := brandRegister(t, server, "if-ci2-c@brand.com", "password1234", "CCo")
	dealA := intelDeal(t, server, cookieA, "Milk", 12, 5) // 0.42
	dealA2 := intelDeal(t, server, cookieA, "Milk", 5, 5) // 1.0, own: not a rival
	intelDeal(t, server, cookieB, "Milk", 6, 3)           // 0.5
	intelDeal(t, server, cookieC, "Milk", 6, 3)           // 0.5

	body := intelGet(t, server.handleCompetitiveIntel, cookieA, "/brand/competitive-intel")
	deal := competitiveDeal(t, body, dealA)
	if !near(deal["category_avg_rate"], 0.5) || deal["category_avg_hidden"] != false {
		t.Errorf("category average of two rivals: got %v hidden %v, want 0.5", deal["category_avg_rate"], deal["category_avg_hidden"])
	}
	if deal["competing_deals"].(float64) != 2 || deal["competing_deals_hidden"] != false {
		t.Errorf("competing deals: got %v hidden %v, want the 2 rival deals", deal["competing_deals"], deal["competing_deals_hidden"])
	}
	if deal["category_rank"].(float64) != 3 || deal["category_rank_band"] != "top 3" {
		t.Errorf("rank behind two better rival deals: got %v (%v), want 3", deal["category_rank"], deal["category_rank_band"])
	}
	if top := competitiveDeal(t, body, dealA2); top["category_rank"].(float64) != 1 {
		t.Errorf("own best deal ranks against rivals only: got %v, want 1", top["category_rank"])
	}
	dairy := body["category_summary"].(map[string]interface{})["Dairy"].(map[string]interface{})
	if dairy["total_deals"].(float64) != 2 || dairy["total_deals_hidden"] != false ||
		!near(dairy["avg_acceptance_rate"], 0.5) || dairy["avg_acceptance_hidden"] != false ||
		dairy["your_deals"].(float64) != 2 {
		t.Errorf("Dairy summary with two rivals: got %v", dairy)
	}
}

// When the floor fails neither the rank nor its band is given (security review
// 2026-12-14): one rival brand with four better deals would put the caller
// fifth, and even "4 to 10" places a rate among a handful of deals.
func TestCompetitiveIntel_NoRankBelowTheFloor(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := brandRegister(t, server, "if-ci3-a@brand.com", "password1234", "ACo")
	cookieB, _ := brandRegister(t, server, "if-ci3-b@brand.com", "password1234", "BCo")
	dealA := intelDeal(t, server, cookieA, "Milk", 10, 5)
	for i := 0; i < 4; i++ {
		intelDeal(t, server, cookieB, "Milk", 2, 2)
	}
	deal := competitiveDeal(t, intelGet(t, server.handleCompetitiveIntel, cookieA, "/brand/competitive-intel"), dealA)
	if deal["category_rank"].(float64) != 0 || deal["category_rank_band"] != "" {
		t.Errorf("below the floor: want neither rank nor band, got %v (%v)", deal["category_rank"], deal["category_rank_band"])
	}
}

func TestRankBand(t *testing.T) {
	for _, c := range []struct {
		rank int
		want string
	}{{0, ""}, {1, "top 3"}, {3, "top 3"}, {4, "4 to 10"}, {10, "4 to 10"}, {11, "below 10"}} {
		if got := rankBand(c.rank); got != c.want {
			t.Errorf("rankBand(%d) = %q, want %q", c.rank, got, c.want)
		}
	}
}

// --- /brand/category-report/{parent} ---

func TestCategoryReport_SingleRivalHidden(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := brandRegister(t, server, "if-cr1-a@brand.com", "password1234", "ACo")
	cookieB, _ := brandRegister(t, server, "if-cr1-b@brand.com", "password1234", "BCo")
	intelDeal(t, server, cookieA, "Milk", 5, 5)
	intelDeal(t, server, cookieB, "Milk", 8, 6)

	body := intelGet(t, server.handleCategoryReport, cookieA, "/brand/category-report/Dairy")
	if body["total_deals"].(float64) != 0 || body["total_deals_hidden"] != true ||
		body["total_swaps"].(float64) != 0 || body["total_swaps_hidden"] != true {
		t.Errorf("free report with one rival: got %v", body)
	}
}

func TestCategoryReport_TwoRivalsShownOwnDealsLeftOut(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := brandRegister(t, server, "if-cr2-a@brand.com", "password1234", "ACo")
	cookieB, _ := brandRegister(t, server, "if-cr2-b@brand.com", "password1234", "BCo")
	cookieC, _ := brandRegister(t, server, "if-cr2-c@brand.com", "password1234", "CCo")
	intelDeal(t, server, cookieA, "Milk", 5, 5) // own: left out
	intelDeal(t, server, cookieB, "Milk", 6, 3)
	intelDeal(t, server, cookieC, "Milk", 6, 3)

	body := intelGet(t, server.handleCategoryReport, cookieA, "/brand/category-report/Dairy")
	if body["tier"] != "free" || body["total_deals"].(float64) != 2 || body["total_deals_hidden"] != false ||
		body["total_swaps"].(float64) != 6 || body["total_swaps_hidden"] != false {
		t.Errorf("free report with two rivals: want 2 deals and 6 swaps shown, got %v", body)
	}
}

// Premium: each number has its own floor. Rows for decline reasons show only
// reasons enough shoppers and brands gave; a subcategory row keeps its name and
// hides what fails.
func TestCategoryReport_PremiumEachNumberBehindTheFloor(t *testing.T) {
	server := newTestServer(t)
	cookieA, brandA := brandRegister(t, server, "if-cr3-a@brand.com", "password1234", "ACo")
	cookieB, _ := brandRegister(t, server, "if-cr3-b@brand.com", "password1234", "BCo")
	cookieC, _ := brandRegister(t, server, "if-cr3-c@brand.com", "password1234", "CCo")
	if _, err := server.db.Exec("INSERT INTO brand_subscriptions (brand_user_id, tier) VALUES (?, 'premium')", brandA); err != nil {
		t.Fatalf("premium: %v", err)
	}
	own := intelDeal(t, server, cookieA, "Milk", 5, 5)
	server.db.Exec("UPDATE brand_deals SET discount_cents = 999 WHERE id = ?", own) // own: left out of the average
	dealB := intelDeal(t, server, cookieB, "Milk", 6, 3)
	dealC := intelDeal(t, server, cookieC, "Milk", 6, 3)
	server.db.Exec("UPDATE brand_deals SET discount_cents = 250 WHERE id = ?", dealC)
	intelDeal(t, server, cookieB, "Yogurt", 4, 0) // one brand in Yogurt
	server.db.Exec("UPDATE swap_events SET time_to_action_ms = 1000 WHERE deal_id = ? AND action = 'offered'", dealB)
	server.db.Exec("UPDATE swap_events SET time_to_action_ms = 3000 WHERE deal_id = ? AND action = 'offered'", dealC)
	for _, i := range []int{3, 4} {
		intelDecline(t, server, dealB, i, "price")
	}
	intelDecline(t, server, dealB, 5, "brand_loyal")
	for _, i := range []int{3, 4, 5} {
		intelDecline(t, server, dealC, i, "price")
	}

	body := intelGet(t, server.handleCategoryReport, cookieA, "/brand/category-report/Dairy")
	if body["tier"] != "premium" {
		t.Fatalf("tier: got %v", body["tier"])
	}
	// Rivals in Dairy: B Milk 6/3, C Milk 6/3, B Yogurt 4/0.
	if body["total_deals"].(float64) != 3 || body["total_swaps"].(float64) != 6 || !near(body["avg_acceptance_rate"], 6.0/16) || body["avg_acceptance_hidden"] != false {
		t.Errorf("totals: got deals %v swaps %v rate %v hidden %v", body["total_deals"], body["total_swaps"], body["avg_acceptance_rate"], body["avg_acceptance_hidden"])
	}
	reasons := body["top_decline_reasons"].([]interface{})
	if len(reasons) != 1 || reasons[0].(map[string]interface{})["reason"] != "price" || reasons[0].(map[string]interface{})["count"].(float64) != 5 {
		t.Errorf("decline reasons: want only price (5 shoppers, 2 brands), got %v", reasons)
	}
	if !near(body["avg_discount_cents"], (150+250+150)/3.0) || body["avg_discount_hidden"] != false {
		t.Errorf("average discount of rival deals: got %v hidden %v", body["avg_discount_cents"], body["avg_discount_hidden"])
	}
	if !near(body["avg_time_to_action_ms"], 2000) || body["avg_time_to_action_hidden"] != false {
		t.Errorf("time to action: got %v hidden %v", body["avg_time_to_action_ms"], body["avg_time_to_action_hidden"])
	}
	if body["propagation_rate"].(float64) != 0 || body["propagation_hidden"] != true {
		t.Errorf("no propagations: want hidden, got %v hidden %v", body["propagation_rate"], body["propagation_hidden"])
	}
	subs := map[string]map[string]interface{}{}
	for _, s := range body["subcategories"].([]interface{}) {
		row := s.(map[string]interface{})
		subs[row["name"].(string)] = row
	}
	if milk := subs["Milk"]; milk == nil || milk["deals"].(float64) != 2 || !near(milk["acceptance_rate"], 0.5) || milk["deals_hidden"] != false || milk["acceptance_hidden"] != false {
		t.Errorf("Milk row: got %v", subs["Milk"])
	}
	if yog := subs["Yogurt"]; yog == nil || yog["deals"].(float64) != 0 || yog["deals_hidden"] != true || yog["acceptance_hidden"] != true {
		t.Errorf("Yogurt row (one brand): want hidden, got %v", subs["Yogurt"])
	}
}

func TestCategoryReport_PremiumSingleRivalShowsNothing(t *testing.T) {
	server := newTestServer(t)
	cookieA, brandA := brandRegister(t, server, "if-cr4-a@brand.com", "password1234", "ACo")
	cookieB, _ := brandRegister(t, server, "if-cr4-b@brand.com", "password1234", "BCo")
	server.db.Exec("INSERT INTO brand_subscriptions (brand_user_id, tier) VALUES (?, 'premium')", brandA)
	dealB := intelDeal(t, server, cookieB, "Milk", 8, 6)
	server.db.Exec("UPDATE swap_events SET time_to_action_ms = 1000 WHERE deal_id = ?", dealB)
	for i := 0; i < 8; i++ {
		intelDecline(t, server, dealB, i, "price")
	}

	body := intelGet(t, server.handleCategoryReport, cookieA, "/brand/category-report/Dairy")
	for _, flag := range []string{"total_deals_hidden", "total_swaps_hidden", "avg_acceptance_hidden", "avg_discount_hidden", "avg_time_to_action_hidden", "propagation_hidden"} {
		if body[flag] != true {
			t.Errorf("%s: got %v, want true with one rival brand", flag, body[flag])
		}
	}
	for _, n := range []string{"total_deals", "total_swaps", "avg_acceptance_rate", "avg_discount_cents", "avg_time_to_action_ms", "propagation_rate"} {
		if body[n].(float64) != 0 {
			t.Errorf("%s: got %v, want 0 when hidden", n, body[n])
		}
	}
	if r := body["top_decline_reasons"].([]interface{}); len(r) != 0 {
		t.Errorf("decline reasons from one brand: got %v", r)
	}
}
