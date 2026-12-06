package main

import (
	"net/http"
	"testing"
)

// B-R5: a fully_free deal's max_rebate_cents is capped at the same $100.00 as
// a discount, even when the brand also sends a non-zero discount, and its
// budget must cover one rebate plus the platform fee, on create and on edit.

const w5MsgBudgetRebateFee = "Budget must cover at least one rebate plus the platform fee."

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

	// Default fee 100: rebate 599 needs a budget of 699.
	code, body := w5Create(server, cookie, w5FullyFreeBody(599, 0, 698, 0))
	if code != http.StatusBadRequest || body["error"] != w5MsgBudgetRebateFee {
		t.Fatalf("budget 698 < 599+100: got %d %v, want 400 %q", code, body, w5MsgBudgetRebateFee)
	}
	// Budget equal to the rebate alone (passes the old discount check) is refused.
	code, body = w5Create(server, cookie, w5FullyFreeBody(599, 0, 599, 0))
	if code != http.StatusBadRequest || body["error"] != w5MsgBudgetRebateFee {
		t.Fatalf("budget 599 = rebate only: got %d %v, want 400 %q", code, body, w5MsgBudgetRebateFee)
	}
	// A brand-raised fee counts: rebate 500 + fee 300 needs 800.
	code, body = w5Create(server, cookie, w5FullyFreeBody(500, 0, 799, 300))
	if code != http.StatusBadRequest || body["error"] != w5MsgBudgetRebateFee {
		t.Fatalf("budget 799 < 500+300: got %d %v, want 400 %q", code, body, w5MsgBudgetRebateFee)
	}
	// A fee near the int limit must not overflow the check into a pass.
	code, body = w5Create(server, cookie, w5FullyFreeBody(500, 0, 10000, 9223372036854775000))
	if code != http.StatusBadRequest || body["error"] != w5MsgBudgetRebateFee {
		t.Fatalf("huge fee: got %d %v, want 400 %q", code, body, w5MsgBudgetRebateFee)
	}
	// The rebate, not a smaller display discount, is what the budget must cover.
	code, body = w5Create(server, cookie, w5FullyFreeBody(2000, 500, 2099, 0))
	if code != http.StatusBadRequest || body["error"] != w5MsgBudgetRebateFee {
		t.Fatalf("budget 2099 < 2000+100 with discount 500: got %d %v, want 400 %q", code, body, w5MsgBudgetRebateFee)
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

	// Lowering the budget under rebate + fee is refused, row unchanged.
	for _, b := range []int{698, 599} {
		code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": b})
		if code != http.StatusBadRequest || body["error"] != w5MsgBudgetRebateFee {
			t.Errorf("PUT budget %d: got %d %v, want 400 %q", b, code, body, w5MsgBudgetRebateFee)
		}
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
