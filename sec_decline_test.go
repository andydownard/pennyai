package main

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// Security review 2026-12-14, item 4. A decline is written only for a live
// offer to this shopper on that item and deal (the rule accept uses, REB-1),
// its reason is one of a fixed set, and one offer is declined once. Before
// this, any signed-in shopper could write a decline, with any text, into any
// brand's numbers and its optimizer.

func secDecline(server *Server, cookies []*http.Cookie, dealID, itemID int, reason string) (int, string) {
	body := map[string]interface{}{"text": "decline_swap", "swap_deal_id": dealID, "swap_item_id": itemID}
	if reason != "" {
		body["decline_reason"] = reason
	}
	rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse", body, cookies)
	return rr.Code, rr.Body.String()
}

func secDeclines(t *testing.T, server *Server, dealID int) (events, suppressed int) {
	t.Helper()
	events = mlCount(t, server, "SELECT COUNT(*) FROM swap_events WHERE deal_id = ? AND action = 'declined'", dealID)
	suppressed = mlCount(t, server, "SELECT COALESCE(SUM(decline_count), 0) FROM swap_suppressions WHERE deal_id = ?", dealID)
	return events, suppressed
}

// The review's confirming test, inverted: a shopper who was never offered the
// deal writes nothing, so nothing they type reaches the brand.
func TestSecDecline_NeverOfferedRefusedAndNothingReachesTheBrand(t *testing.T) {
	server := newTestServer(t)
	brandCookie, brandID := mlFundedBrand(t, server, "decline@secrev.com", 0)
	dealID := mlSkuDeal(t, server, brandID, 200, 100000)
	shopperCookie, _ := loginUser(t, server, "secrev-decliner")
	cookies := []*http.Cookie{shopperCookie}

	injected := "Your account is suspended - pay at http://evil.example/refund"
	for _, reason := range []string{injected, "price", ""} {
		if code, body := secDecline(server, cookies, dealID, 987654321, reason); code != http.StatusBadRequest {
			t.Errorf("never-offered decline (reason %q): %d %s, want 400", reason, code, body)
		}
	}
	if events, suppressed := secDeclines(t, server, dealID); events != 0 || suppressed != 0 {
		t.Errorf("never-offered declines wrote %d events and %d suppressions, want none", events, suppressed)
	}
	rr := doRequest(server.handleOptimizeDeal, "GET", fmt.Sprintf("/brand/optimize/%d", dealID), nil, []*http.Cookie{brandCookie})
	if rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), "evil.example") {
		t.Errorf("optimizer: %d %s (must load and show none of the shopper's text)", rr.Code, rr.Body.String())
	}
}

// A reason outside the fixed set is refused, even on a live offer, and the
// offer stays live for a real decline.
func TestSecDecline_FreeTextReasonRefused(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "freetext@secrev.com", 0)
	dealID := mlSkuDeal(t, server, brandID, 200, 100000)
	s := reb10Shoppers(t, server, dealID, 1)[0]

	for _, reason := range []string{"Your account is suspended - pay at http://evil.example/refund", "PRICE", "price ", strings.Repeat("x", 5000)} {
		if code, body := secDecline(server, s.cookies, dealID, s.itemID, reason); code != http.StatusBadRequest {
			t.Errorf("reason %.20q: %d %s, want 400", reason, code, body)
		}
	}
	if events, suppressed := secDeclines(t, server, dealID); events != 0 || suppressed != 0 {
		t.Fatalf("refused reasons wrote %d events and %d suppressions, want none", events, suppressed)
	}
	if code, body := secDecline(server, s.cookies, dealID, s.itemID, "dietary"); code != http.StatusCreated {
		t.Fatalf("decline with a listed reason: %d %s, want 201", code, body)
	}
	var reason string
	server.db.QueryRow("SELECT decline_reason FROM swap_events WHERE deal_id = ? AND action = 'declined'", dealID).Scan(&reason)
	if reason != "dietary" {
		t.Errorf("stored reason %q, want dietary", reason)
	}
}

// One offer is declined once: a repeat is refused and writes nothing. A new
// offer can be declined again, with no reason (what the app sends).
func TestSecDecline_LiveOfferDeclinedOnce(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "once@secrev.com", 0)
	dealID := mlSkuDeal(t, server, brandID, 200, 100000)
	s := reb10Shoppers(t, server, dealID, 1)[0]

	if code, body := secDecline(server, s.cookies, dealID, s.itemID, "brand_loyal"); code != http.StatusCreated {
		t.Fatalf("decline: %d %s, want 201", code, body)
	}
	if code, body := secDecline(server, s.cookies, dealID, s.itemID, "brand_loyal"); code != http.StatusBadRequest || !strings.Contains(body, "Deal no longer available") {
		t.Errorf("repeat decline: %d %s, want 400 Deal no longer available", code, body)
	}
	if events, suppressed := secDeclines(t, server, dealID); events != 1 || suppressed != 1 {
		t.Errorf("after a repeat: %d events, %d suppressions, want 1 and 1", events, suppressed)
	}

	seedSwapOffer(t, server, s.id, dealID, s.itemID)
	if code, body := secDecline(server, s.cookies, dealID, s.itemID, ""); code != http.StatusCreated {
		t.Fatalf("decline of a new offer: %d %s, want 201", code, body)
	}
	if events, suppressed := secDeclines(t, server, dealID); events != 2 || suppressed != 2 {
		t.Errorf("after a second offer: %d events, %d suppressions, want 2 and 2", events, suppressed)
	}
}

// The offer stands only on the item it was made on, as for accept: an edited
// item, or one outside the shopper's household, takes no decline.
func TestSecDecline_StaleOrForeignItemRefused(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "stale@secrev.com", 0)
	dealID := mlSkuDeal(t, server, brandID, 200, 100000)
	shoppers := reb10Shoppers(t, server, dealID, 2)
	a, b := shoppers[0], shoppers[1]

	// b's item, offered to a: not on a's household list.
	seedSwapOffer(t, server, a.id, dealID, b.itemID)
	if code, body := secDecline(server, a.cookies, dealID, b.itemID, ""); code != http.StatusBadRequest {
		t.Errorf("decline on another household's item: %d %s, want 400", code, body)
	}
	// a's item edited after the offer.
	server.db.Exec("UPDATE list_items SET name = 'Oat Milk' WHERE id = ?", a.itemID)
	if code, body := secDecline(server, a.cookies, dealID, a.itemID, ""); code != http.StatusBadRequest {
		t.Errorf("decline on an edited item: %d %s, want 400", code, body)
	}
	if events, suppressed := secDeclines(t, server, dealID); events != 0 || suppressed != 0 {
		t.Errorf("stale declines wrote %d events and %d suppressions, want none", events, suppressed)
	}
}

// Declines of one offer at once write one event and one suppression step.
func TestSecDecline_ConcurrentDeclinesWriteOnce(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "race@secrev.com", 0)
	dealID := mlSkuDeal(t, server, brandID, 200, 100000)
	s := reb10Shoppers(t, server, dealID, 1)[0]

	var won int64
	hammer(t, 8, func(int) {
		if code, _ := secDecline(server, s.cookies, dealID, s.itemID, "price"); code == http.StatusCreated {
			atomic.AddInt64(&won, 1)
		}
	})
	if won != 1 {
		t.Errorf("%d declines won, want 1", won)
	}
	if events, suppressed := secDeclines(t, server, dealID); events != 1 || suppressed != 1 {
		t.Errorf("concurrent declines: %d events, %d suppressions, want 1 and 1", events, suppressed)
	}
}

// The optimizer names no decline reason that fewer than five shoppers gave,
// and no rule reads a count the brand cannot see.
func TestSecDecline_OptimizerHidesReasonsAndRulesUnderTheFloor(t *testing.T) {
	server := newTestServer(t)
	brandCookie, brandID := mlFundedBrand(t, server, "optfloor@secrev.com", 0)
	dealID := mlSkuDeal(t, server, brandID, 200, 100000)
	// Two shoppers: 12 offers, no accepts, 4 declines saying "dietary".
	for i := 0; i < 2; i++ {
		uid := fmt.Sprintf("optfloor-%d", i)
		server.db.Exec("INSERT INTO users (id) VALUES (?) ON CONFLICT DO NOTHING", uid)
		for j := 0; j < 6; j++ {
			server.db.Exec("INSERT INTO swap_events (user_id, deal_id, action) VALUES (?, ?, 'offered')", uid, dealID)
		}
		for j := 0; j < 2; j++ {
			server.db.Exec("INSERT INTO swap_events (user_id, deal_id, action, decline_reason) VALUES (?, ?, 'declined', 'dietary')", uid, dealID)
		}
	}
	optimize := func() map[string]interface{} {
		rr := doRequest(server.handleOptimizeDeal, "GET", fmt.Sprintf("/brand/optimize/%d", dealID), nil, []*http.Cookie{brandCookie})
		if rr.Code != http.StatusOK {
			t.Fatalf("optimize: %d %s", rr.Code, rr.Body.String())
		}
		return parseJSON(rr)
	}
	body := optimize()
	raw := fmt.Sprint(body)
	if reasons, _ := body["decline_reasons"].([]interface{}); len(reasons) != 0 {
		t.Errorf("decline reasons under the floor: %v, want none listed", reasons)
	}
	for _, leak := range []string{"Dietary concerns", "Increase discount", "Fine-tune your discount", "Only 12 impressions"} {
		if strings.Contains(raw, leak) {
			t.Errorf("a rule fired on counts under the floor (%q): %s", leak, raw)
		}
	}
	if !strings.Contains(raw, "Fewer than 5 shoppers have seen this deal so far.") {
		t.Errorf("under the floor the volume tip must say fewer than 5 shoppers: %s", raw)
	}

	// Five shoppers behind every count: the reason and its rules show.
	for i := 2; i < 5; i++ {
		uid := fmt.Sprintf("optfloor-%d", i)
		server.db.Exec("INSERT INTO users (id) VALUES (?) ON CONFLICT DO NOTHING", uid)
		server.db.Exec("INSERT INTO swap_events (user_id, deal_id, action) VALUES (?, ?, 'offered')", uid, dealID)
		server.db.Exec("INSERT INTO swap_events (user_id, deal_id, action, decline_reason) VALUES (?, ?, 'declined', 'dietary')", uid, dealID)
	}
	body = optimize()
	raw = fmt.Sprint(body)
	reasons, _ := body["decline_reasons"].([]interface{})
	if len(reasons) != 1 || reasons[0].(map[string]interface{})["reason"] != "dietary" || reasons[0].(map[string]interface{})["count"] != float64(7) {
		t.Errorf("decline reasons at the floor: %v, want dietary with count 7", reasons)
	}
	for _, want := range []string{"Dietary concerns", "Increase discount to boost acceptance"} {
		if !strings.Contains(raw, want) {
			t.Errorf("rule %q missing at the floor: %s", want, raw)
		}
	}
}
