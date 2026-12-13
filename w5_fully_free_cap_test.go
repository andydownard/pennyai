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
// The fee is Groflo's $1.50 on every deal (owner decision); a fee the brand
// sends is ignored.

// Exact refusals, written out so a formatting change shows up here.
const (
	w5Msg599   = "Budget must be at least $7.49: one $5.99 rebate plus the $1.50 platform fee."
	w5Msg500   = "Budget must be at least $6.50: one $5.00 rebate plus the $1.50 platform fee."
	w5Msg2000  = "Budget must be at least $21.50: one $20.00 rebate plus the $1.50 platform fee."
	w5Msg1000  = "Budget must be at least $11.50: one $10.00 rebate plus the $1.50 platform fee."
	w5Msg20000 = "Budget must be at least $201.50: one $200.00 rebate plus the $1.50 platform fee."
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

	// One cent short of rebate + $1.50: exact 400 body.
	rr := doRequest(server.handleBrandDeals, "POST", "/brand/deals", w5FullyFreeBody(599, 0, 748, 0), []*http.Cookie{cookie})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("budget 748 < 599+150: got %d %s, want 400", rr.Code, rr.Body.String())
	}
	if got, want := strings.TrimSpace(rr.Body.String()), `{"error":"`+w5Msg599+`"}`; got != want {
		t.Fatalf("budget 748 body:\n got %s\nwant %s", got, want)
	}

	cases := []struct {
		name                          string
		rebate, discount, budget, fee int
		want                          string
	}{
		{"budget = rebate only", 599, 0, 599, 0, w5Msg599},
		{"a higher fee asked is still $1.50", 500, 0, 649, 300, w5Msg500},
		{"rebate, not display discount", 2000, 500, 2149, 0, w5Msg2000},
		{"a lower fee asked is still $1.50", 1000, 0, 1149, 50, w5Msg1000},
		{"one cent short with fee 250 asked", 1000, 0, 1149, 250, w5Msg1000},
	}
	for _, c := range cases {
		code, body := w5Create(server, cookie, w5FullyFreeBody(c.rebate, c.discount, c.budget, c.fee))
		if code != http.StatusBadRequest || body["error"] != c.want {
			t.Errorf("%s: got %d %v, want 400 %q", c.name, code, body, c.want)
		}
	}
	if n := w5DealCount(t, server); n != 0 {
		t.Fatalf("refused creates wrote %d deals", n)
	}

	// Boundary: exactly rebate + $1.50 is allowed, whatever fee is asked.
	code, body := w5Create(server, cookie, w5FullyFreeBody(599, 0, 749, 0))
	if code != http.StatusCreated {
		t.Fatalf("budget 749 = 599+150: got %d %v, want 201", code, body)
	}
	if code, body = w5Create(server, cookie, w5FullyFreeBody(500, 0, 650, 300)); code != http.StatusCreated {
		t.Fatalf("budget 650 = 500+150 (300 asked): got %d %v, want 201", code, body)
	}
	if code, body = w5Create(server, cookie, w5FullyFreeBody(10000, 0, 10150, 0)); code != http.StatusCreated {
		t.Fatalf("budget 10150 = 10000+150: got %d %v, want 201", code, body)
	}
	// A huge fee asked is ignored: stored as $1.50.
	if code, body = w5Create(server, cookie, w5FullyFreeBody(500, 0, 10000, 9223372036854775000)); code != http.StatusCreated {
		t.Fatalf("huge fee asked: got %d %v, want 201", code, body)
	}
	var fee int
	server.db.QueryRow("SELECT platform_fee_cents FROM brand_deals WHERE id = ?", int(body["id"].(float64))).Scan(&fee)
	if fee != 150 {
		t.Errorf("stored fee %d, want 150", fee)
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
		"daily_budget_cents": 300,
	})
	if code != http.StatusCreated {
		t.Fatalf("sku_swap budget = discount + fee: got %d %v, want 201", code, body)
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
		map[string]interface{}{"daily_budget_cents": 748}, []*http.Cookie{cookie})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("PUT budget 748: got %d %s, want 400", rr.Code, rr.Body.String())
	}
	if got, want := strings.TrimSpace(rr.Body.String()), `{"error":"`+w5Msg599+`"}`; got != want {
		t.Fatalf("PUT budget 748 body:\n got %s\nwant %s", got, want)
	}
	// Lowering further is refused too, row unchanged.
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 599}); code != http.StatusBadRequest || body["error"] != w5Msg599 {
		t.Errorf("PUT budget 599: got %d %v, want 400 %q", code, body, w5Msg599)
	}
	if r := brn9Load(t, server, dealID); r.budget != 10000 {
		t.Fatalf("budget after refused PUTs: %d, want 10000", r.budget)
	}

	// Boundary: exactly rebate + fee is allowed.
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 749}); code != http.StatusOK {
		t.Fatalf("PUT budget 749: got %d %v, want 200", code, body)
	}
	if r := brn9Load(t, server, dealID); r.budget != 749 {
		t.Fatalf("budget after PUT 749: %d", r.budget)
	}
	// Idempotent: the same edit again succeeds and leaves the same row.
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 749}); code != http.StatusOK {
		t.Fatalf("repeat PUT budget 749: got %d %v, want 200", code, body)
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
	if rebate != 599 || fee != 150 {
		t.Errorf("rebate/fee after PUT: %d/%d, want 599/150", rebate, fee)
	}
}

func TestBR5_UpdateCrossBrand(t *testing.T) {
	server := newTestServer(t)
	owner := brn9Brand(t, server, "OwnerFreeCo")
	other := brn9Brand(t, server, "OtherFreeCo")
	dealID := w5CreateFullyFree(t, server, owner, 599, 10000)

	// Another brand cannot edit the budget, valid or not, and learns nothing
	// about the deal's rebate from the error.
	for _, b := range []int{748, 5000} {
		code, body := brn9Put(server, other, dealID, map[string]interface{}{"daily_budget_cents": b})
		if code != http.StatusNotFound {
			t.Errorf("other brand PUT budget %d: got %d %v, want 404", b, code, body)
		}
	}
	if r := brn9Load(t, server, dealID); r.budget != 10000 {
		t.Errorf("budget after cross-brand PUTs: %d, want 10000", r.budget)
	}

	// The other brand's own fully_free deal is held to its own rebate, not
	// the owner's: rebate 300 + fee 150 = 450 fits, though under 599+150.
	otherDeal := w5CreateFullyFree(t, server, other, 300, 10000)
	if code, body := brn9Put(server, other, otherDeal, map[string]interface{}{"daily_budget_cents": 450}); code != http.StatusOK {
		t.Errorf("other brand PUT own deal budget 450: got %d %v, want 200", code, body)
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

	// Budget-only edit one cent short: the stored $1.50 fee (the 250 asked was ignored).
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 1149}); code != http.StatusBadRequest || body["error"] != w5Msg1000 {
		t.Errorf("PUT budget 1149: got %d %v, want 400 %q", code, body, w5Msg1000)
	}
	// Request rebate and fee values never reach the message or the check.
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 1149, "max_rebate_cents": 1, "platform_fee_cents": 0}); code != http.StatusBadRequest || body["error"] != w5Msg1000 {
		t.Errorf("PUT budget 1149 with smuggled rebate/fee: got %d %v, want 400 %q", code, body, w5Msg1000)
	}
	if r := brn9Load(t, server, dealID); r.budget != 10000 {
		t.Fatalf("budget after refused PUTs: %d, want 10000", r.budget)
	}
	// Boundary on edit: exactly stored rebate + stored fee.
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 1150}); code != http.StatusOK {
		t.Fatalf("PUT budget 1150 = 1000+150: got %d %v, want 200", code, body)
	}
	if r := brn9Load(t, server, dealID); r.budget != 1150 {
		t.Errorf("budget after PUT 1150: %d", r.budget)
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
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 10000}); code != http.StatusBadRequest || body["error"] != w5Msg20000 {
		t.Errorf("PUT budget 10000 on legacy row: got %d %v, want 400 %q", code, body, w5Msg20000)
	}
	if r := brn9Load(t, server, dealID); r.budget != 5000 {
		t.Errorf("budget after refused raise: %d, want 5000", r.budget)
	}
	// A raise that covers it is accepted.
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 20150}); code != http.StatusOK {
		t.Errorf("PUT budget 20150 on legacy row: got %d %v, want 200", code, body)
	}
}
