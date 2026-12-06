package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// B-R5: a fully_free deal's max_rebate_cents is capped at the same $100.00 as
// a discount, even when the brand also sends a non-zero discount, and its
// budget must cover one rebate plus the platform fee, on create and on edit.

// Exact refusals, written out so a formatting change shows up here.
const (
	w5Msg599Fee100   = "Budget must be at least $6.99: one $5.99 rebate plus the $1.00 platform fee."
	w5Msg500Fee300   = "Budget must be at least $8.00: one $5.00 rebate plus the $3.00 platform fee."
	w5Msg2000Fee100  = "Budget must be at least $21.00: one $20.00 rebate plus the $1.00 platform fee."
	w5Msg1000Fee100  = "Budget must be at least $11.00: one $10.00 rebate plus the $1.00 platform fee."
	w5Msg1000Fee250  = "Budget must be at least $12.50: one $10.00 rebate plus the $2.50 platform fee."
	w5Msg20000Fee100 = "Budget must be at least $201.00: one $200.00 rebate plus the $1.00 platform fee."
	w5MsgPrefix      = "Budget must be at least $"
)

func w5FullyFreeBody(maxRebate, discount, budget, fee int) map[string]interface{} {
	body := map[string]interface{}{
		"competitor_product": "generic milk",
		"offer_brand":        "FreeBrand",
		"offer_product":      "FreeBrand Organic Milk",
		"deal_type":          "fully_free",
		"max_rebate_cents":   maxRebate,
		"daily_budget_cents": budget,
		"upc":                "012345678901",
	}
	if discount != 0 {
		body["discount_cents"] = discount
	}
	if fee != 0 {
		body["platform_fee_cents"] = fee
	}
	return body
}

func w5Create(server *Server, cookie *http.Cookie, body map[string]interface{}) (int, map[string]interface{}) {
	rr := doRequest(server.handleBrandDeals, "POST", "/brand/deals", body, []*http.Cookie{cookie})
	return rr.Code, parseJSON(rr)
}

func w5DealCount(t *testing.T, server *Server) int {
	t.Helper()
	var n int
	if err := server.db.QueryRow("SELECT COUNT(*) FROM brand_deals WHERE offer_brand = 'FreeBrand'").Scan(&n); err != nil {
		t.Fatalf("count deals: %v", err)
	}
	return n
}

func TestBR5_CreateCapsRebateWhenDiscountGiven(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "RebateCapCo")

	// Over the cap with a valid discount alongside: refused, nothing written.
	code, body := w5Create(server, cookie, w5FullyFreeBody(10001, 500, 1000000, 0))
	if code != http.StatusBadRequest || body["error"] != brn9MsgDiscountCap {
		t.Fatalf("rebate 10001 with discount 500: got %d %v, want 400 %q", code, body, brn9MsgDiscountCap)
	}
	code, body = w5Create(server, cookie, w5FullyFreeBody(5000000, 500, 100000000, 0))
	if code != http.StatusBadRequest || body["error"] != brn9MsgDiscountCap {
		t.Fatalf("rebate $50,000 with discount 500: got %d %v, want 400 %q", code, body, brn9MsgDiscountCap)
	}
	// Over the cap with no discount (discount defaults to the rebate).
	code, body = w5Create(server, cookie, w5FullyFreeBody(10001, 0, 1000000, 0))
	if code != http.StatusBadRequest || body["error"] != brn9MsgDiscountCap {
		t.Fatalf("rebate 10001 alone: got %d %v, want 400 %q", code, body, brn9MsgDiscountCap)
	}
	if n := w5DealCount(t, server); n != 0 {
		t.Fatalf("refused creates wrote %d deals", n)
	}

	// Boundary: exactly $100.00 is allowed.
	code, body = w5Create(server, cookie, w5FullyFreeBody(10000, 500, 1000000, 0))
	if code != http.StatusCreated {
		t.Fatalf("rebate 10000 with discount 500: got %d %v, want 201", code, body)
	}
	var rebate int
	server.db.QueryRow("SELECT max_rebate_cents FROM brand_deals WHERE id = ?", int(body["id"].(float64))).Scan(&rebate)
	if rebate != 10000 {
		t.Errorf("stored max_rebate_cents %d, want 10000", rebate)
	}
}

func TestBR5_CreateBudgetMustCoverRebatePlusFee(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "BudgetCoverCo")

	// One cent short, default fee 100: exact 400 body.
	rr := doRequest(server.handleBrandDeals, "POST", "/brand/deals", w5FullyFreeBody(599, 0, 698, 0), []*http.Cookie{cookie})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("budget 698 < 599+100: got %d %s, want 400", rr.Code, rr.Body.String())
	}
	if got, want := strings.TrimSpace(rr.Body.String()), `{"error":"`+w5Msg599Fee100+`"}`; got != want {
		t.Fatalf("budget 698 body:\n got %s\nwant %s", got, want)
	}

	cases := []struct {
		name                          string
		rebate, discount, budget, fee int
		want                          string
	}{
		{"budget = rebate only", 599, 0, 599, 0, w5Msg599Fee100},
		{"raised fee counts", 500, 0, 799, 300, w5Msg500Fee300},
		{"rebate, not display discount", 2000, 500, 2099, 0, w5Msg2000Fee100},
		{"fee under $1 uses the effective $1", 1000, 0, 1099, 50, w5Msg1000Fee100},
		{"one cent short with fee 250", 1000, 0, 1249, 250, w5Msg1000Fee250},
	}
	for _, c := range cases {
		code, body := w5Create(server, cookie, w5FullyFreeBody(c.rebate, c.discount, c.budget, c.fee))
		if code != http.StatusBadRequest || body["error"] != c.want {
			t.Errorf("%s: got %d %v, want 400 %q", c.name, code, body, c.want)
		}
	}
	// A fee near the int limit must not overflow the check into a pass.
	code, body := w5Create(server, cookie, w5FullyFreeBody(500, 0, 10000, 9223372036854775000))
	if msg, _ := body["error"].(string); code != http.StatusBadRequest || !strings.HasPrefix(msg, w5MsgPrefix) {
		t.Fatalf("huge fee: got %d %v, want 400 %q...", code, body, w5MsgPrefix)
	}
	if n := w5DealCount(t, server); n != 0 {
		t.Fatalf("refused creates wrote %d deals", n)
	}

	// Boundary: exactly rebate + fee is allowed.
	if code, body = w5Create(server, cookie, w5FullyFreeBody(599, 0, 699, 0)); code != http.StatusCreated {
		t.Fatalf("budget 699 = 599+100: got %d %v, want 201", code, body)
	}
	if code, body = w5Create(server, cookie, w5FullyFreeBody(500, 0, 800, 300)); code != http.StatusCreated {
		t.Fatalf("budget 800 = 500+300: got %d %v, want 201", code, body)
	}
	if code, body = w5Create(server, cookie, w5FullyFreeBody(10000, 0, 10100, 0)); code != http.StatusCreated {
		t.Fatalf("budget 10100 = 10000+100: got %d %v, want 201", code, body)
	}
	if code, body = w5Create(server, cookie, w5FullyFreeBody(1000, 0, 1250, 250)); code != http.StatusCreated {
		t.Fatalf("budget 1250 = 1000+250: got %d %v, want 201", code, body)
	}
	// A fee under $1 is raised to $1, and the boundary follows the raised fee.
	if code, body = w5Create(server, cookie, w5FullyFreeBody(1000, 0, 1100, 50)); code != http.StatusCreated {
		t.Fatalf("budget 1100 = 1000+effective 100: got %d %v, want 201", code, body)
	}
}

func TestBR5_SkuSwapUnaffected(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "SwapCo")
	// A sku_swap with budget equal to its discount stays valid, and a stray
	// max_rebate_cents on it is not the swap's concern.
	code, body := w5Create(server, cookie, map[string]interface{}{
		"competitor_product": "Competitor Cola 12pk",
		"offer_brand":        "SwapCo",
		"offer_product":      "SwapCo Cola 12pk",
		"discount_cents":     150,
		"daily_budget_cents": 150,
	})
	if code != http.StatusCreated {
		t.Fatalf("sku_swap budget = discount: got %d %v, want 201", code, body)
	}
}

func w5CreateFullyFree(t *testing.T, server *Server, cookie *http.Cookie, maxRebate, budget int) int {
	t.Helper()
	code, body := w5Create(server, cookie, w5FullyFreeBody(maxRebate, 0, budget, 0))
	if code != http.StatusCreated {
		t.Fatalf("create fully_free: got %d %v", code, body)
	}
	return int(body["id"].(float64))
}

func TestBR5_UpdateBudgetMustCoverRebatePlusFee(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "UpdBudgetCo")
	dealID := w5CreateFullyFree(t, server, cookie, 599, 10000)

	// One cent short: exact 400 body.
	rr := doRequest(server.handleBrandDeals, "PUT", fmt.Sprintf("/brand/deals/%d", dealID),
		map[string]interface{}{"daily_budget_cents": 698}, []*http.Cookie{cookie})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("PUT budget 698: got %d %s, want 400", rr.Code, rr.Body.String())
	}
	if got, want := strings.TrimSpace(rr.Body.String()), `{"error":"`+w5Msg599Fee100+`"}`; got != want {
		t.Fatalf("PUT budget 698 body:\n got %s\nwant %s", got, want)
	}
	// Lowering further is refused too, row unchanged.
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 599}); code != http.StatusBadRequest || body["error"] != w5Msg599Fee100 {
		t.Errorf("PUT budget 599: got %d %v, want 400 %q", code, body, w5Msg599Fee100)
	}
	if r := brn9Load(t, server, dealID); r.budget != 10000 {
		t.Fatalf("budget after refused PUTs: %d, want 10000", r.budget)
	}

	// Boundary: exactly rebate + fee is allowed.
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 699}); code != http.StatusOK {
		t.Fatalf("PUT budget 699: got %d %v, want 200", code, body)
	}
	if r := brn9Load(t, server, dealID); r.budget != 699 {
		t.Fatalf("budget after PUT 699: %d", r.budget)
	}
	// Idempotent: the same edit again succeeds and leaves the same row.
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 699}); code != http.StatusOK {
		t.Fatalf("repeat PUT budget 699: got %d %v, want 200", code, body)
	}

	// An edit that leaves the budget alone is not blocked by the rule.
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"allergen_notes": "Contains milk"}); code != http.StatusOK {
		t.Fatalf("PUT allergen_notes: got %d %v, want 200", code, body)
	}
}

func TestBR5_UpdateCannotChangeRebate(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "UpdRebateCo")
	dealID := w5CreateFullyFree(t, server, cookie, 599, 10000)

	// PUT does not accept max_rebate_cents or platform_fee_cents: a request
	// naming only them changes nothing.
	code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"max_rebate_cents": 5000000, "platform_fee_cents": 0})
	if code != http.StatusBadRequest {
		t.Errorf("PUT max_rebate_cents only: got %d %v, want 400", code, body)
	}
	// Smuggled alongside a valid edit, they are ignored.
	if code, body = brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 9000, "max_rebate_cents": 5000000, "platform_fee_cents": 0}); code != http.StatusOK {
		t.Fatalf("PUT budget with smuggled rebate: got %d %v, want 200", code, body)
	}
	var rebate, fee int
	server.db.QueryRow("SELECT max_rebate_cents, platform_fee_cents FROM brand_deals WHERE id = ?", dealID).Scan(&rebate, &fee)
	if rebate != 599 || fee != 100 {
		t.Errorf("rebate/fee after PUT: %d/%d, want 599/100", rebate, fee)
	}
}

func TestBR5_UpdateCrossBrand(t *testing.T) {
	server := newTestServer(t)
	owner := brn9Brand(t, server, "OwnerFreeCo")
	other := brn9Brand(t, server, "OtherFreeCo")
	dealID := w5CreateFullyFree(t, server, owner, 599, 10000)

	// Another brand cannot edit the budget, valid or not, and learns nothing
	// about the deal's rebate from the error.
	for _, b := range []int{698, 5000} {
		code, body := brn9Put(server, other, dealID, map[string]interface{}{"daily_budget_cents": b})
		if code != http.StatusNotFound {
			t.Errorf("other brand PUT budget %d: got %d %v, want 404", b, code, body)
		}
	}
	if r := brn9Load(t, server, dealID); r.budget != 10000 {
		t.Errorf("budget after cross-brand PUTs: %d, want 10000", r.budget)
	}

	// The other brand's own fully_free deal is held to its own rebate, not
	// the owner's: rebate 300 + fee 100 = 400 fits, though under 599+100.
	otherDeal := w5CreateFullyFree(t, server, other, 300, 10000)
	if code, body := brn9Put(server, other, otherDeal, map[string]interface{}{"daily_budget_cents": 400}); code != http.StatusOK {
		t.Errorf("other brand PUT own deal budget 400: got %d %v, want 200", code, body)
	}
}

func TestBR5_UpdateMessageUsesStoredFee(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "StoredFeeCo")
	code, body := w5Create(server, cookie, w5FullyFreeBody(1000, 0, 10000, 250))
	if code != http.StatusCreated {
		t.Fatalf("create rebate 1000 fee 250: got %d %v", code, body)
	}
	dealID := int(body["id"].(float64))

	// Budget-only edit one cent short: the stored $2.50 fee, not the default.
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 1249}); code != http.StatusBadRequest || body["error"] != w5Msg1000Fee250 {
		t.Errorf("PUT budget 1249: got %d %v, want 400 %q", code, body, w5Msg1000Fee250)
	}
	// Request rebate and fee values never reach the message or the check.
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 1249, "max_rebate_cents": 1, "platform_fee_cents": 0}); code != http.StatusBadRequest || body["error"] != w5Msg1000Fee250 {
		t.Errorf("PUT budget 1249 with smuggled rebate/fee: got %d %v, want 400 %q", code, body, w5Msg1000Fee250)
	}
	if r := brn9Load(t, server, dealID); r.budget != 10000 {
		t.Fatalf("budget after refused PUTs: %d, want 10000", r.budget)
	}
	// Boundary on edit: exactly stored rebate + stored fee.
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 1250}); code != http.StatusOK {
		t.Fatalf("PUT budget 1250 = 1000+250: got %d %v, want 200", code, body)
	}
	if r := brn9Load(t, server, dealID); r.budget != 1250 {
		t.Errorf("budget after PUT 1250: %d", r.budget)
	}
}

func TestBR5_LegacyViolatingRow(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "LegacyFreeCo")
	dealID := w5CreateFullyFree(t, server, cookie, 599, 10000)
	// A row stored before the rule: rebate $200.00, budget $50.00.
	if _, err := server.db.Exec("UPDATE brand_deals SET max_rebate_cents = 20000, total_budget_cents = 5000 WHERE id = ?", dealID); err != nil {
		t.Fatalf("make legacy row: %v", err)
	}

	// It still lists.
	rr := doRequest(server.handleBrandDeals, "GET", "/brand/deals", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /brand/deals: got %d %s", rr.Code, rr.Body.String())
	}
	var deals []map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &deals); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	listed := false
	for _, d := range deals {
		if id, _ := d["id"].(float64); int(id) == dealID {
			listed = true
		}
	}
	if !listed {
		t.Fatalf("legacy deal %d not listed: %s", dealID, rr.Body.String())
	}

	// It still takes non-budget edits.
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"allergen_notes": "Contains milk"}); code != http.StatusOK {
		t.Fatalf("PUT allergen_notes on legacy row: got %d %v, want 200", code, body)
	}

	// A budget raise that still falls short is refused with the stored amounts.
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 10000}); code != http.StatusBadRequest || body["error"] != w5Msg20000Fee100 {
		t.Errorf("PUT budget 10000 on legacy row: got %d %v, want 400 %q", code, body, w5Msg20000Fee100)
	}
	if r := brn9Load(t, server, dealID); r.budget != 5000 {
		t.Errorf("budget after refused raise: %d, want 5000", r.budget)
	}
	// A raise that covers it is accepted.
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 20100}); code != http.StatusOK {
		t.Errorf("PUT budget 20100 on legacy row: got %d %v, want 200", code, body)
	}
}
