package main

// Lane swap-ux (FIX_LIST rows 46 and 47).
// Row 46: the header shows one stable number, the available balance: proven
// rebates past their hold that have not been paid. Accepting a swap never
// moves it.
// Row 47: a swap is called a saving only when its unit price is lower.

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func swapuxRebate(t *testing.T, server *Server, userID string, cents int, status, verifiedAt string) {
	t.Helper()
	var dealID, eventID int
	if err := server.db.QueryRow(`INSERT INTO brand_deals (competitor_product, offer_brand, offer_product, discount_cents, total_budget_cents, status, deal_type)
		VALUES ('Jif', 'Justins', 'Classic Peanut Butter', 80, 5000, 'active', 'fully_free') RETURNING id`).Scan(&dealID); err != nil {
		t.Fatalf("insert deal: %v", err)
	}
	if err := server.db.QueryRow(`INSERT INTO swap_events (user_id, deal_id, action) VALUES (?, ?, 'accepted') RETURNING id`,
		userID, dealID).Scan(&eventID); err != nil {
		t.Fatalf("insert swap event: %v", err)
	}
	var va interface{}
	if verifiedAt != "" {
		va = verifiedAt
	}
	if _, err := server.db.Exec(`INSERT INTO swap_rebates (user_id, swap_event_id, deal_id, amount_cents, status, verified_at) VALUES (?, ?, ?, ?, ?, ?)`,
		userID, eventID, dealID, cents, status, va); err != nil {
		t.Fatalf("insert rebate: %v", err)
	}
	if status == "verified" {
		// Verified from its line-proven claim.
		seedSwapClaim(t, server, userID, int64(eventID), int64(dealID), "verified", "-1 days")
	}
}

func TestSwapUX_EarningsAvailableIsOnlyPayableRebates(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5550464601")
	_, otherID := loginUser(t, server, "5550464602")
	past := time.Now().UTC().Add(-31 * 24 * time.Hour).Format("2006-01-02 15:04:05")
	recent := time.Now().UTC().Add(-1 * time.Hour).Format("2006-01-02 15:04:05")

	swapuxRebate(t, server, userID, 400, "verified", past)      // proven, hold over: available
	swapuxRebate(t, server, userID, 300, "verified", recent)    // proven, still on hold
	swapuxRebate(t, server, userID, 80, "pending_purchase", "") // accepted, no receipt yet
	swapuxRebate(t, server, userID, 500, "paid", past)          // already paid
	swapuxRebate(t, server, otherID, 900, "verified", past)     // someone else's

	var resp EarningsResponse
	y6Get(t, server.handleEarnings, "/api/earnings", cookie, &resp)
	if resp.AvailableCents != 400 {
		t.Errorf("available_cents: got %d, want 400 (only the proven rebate past its hold)", resp.AvailableCents)
	}
}

func TestSwapUX_EarningsAvailableZeroWithNothingProven(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5550464603")
	swapuxRebate(t, server, userID, 80, "pending_purchase", "")
	var resp EarningsResponse
	y6Get(t, server.handleEarnings, "/api/earnings", cookie, &resp)
	if resp.AvailableCents != 0 {
		t.Errorf("available_cents: got %d, want 0 before any proof", resp.AvailableCents)
	}
}

func TestSwapUX_UnitSavingsPercent(t *testing.T) {
	cases := []struct {
		name                  string
		offerCents, compCents int
		offerSize, compSize   string
		offerUnit, compUnit   string
		storePriced           bool
		want                  int
	}{
		{"cheaper per unit", 449, 399, "16 oz", "12 oz", "$0.28/oz", "$0.33/oz", false, 15},
		// The seeded cookie deal: lower shelf price, worse unit price.
		{"pricier per unit is no saving", 399, 449, "10 oz", "14 oz", "$0.40/oz", "$0.32/oz", false, 0},
		{"same size, lower price", 300, 400, "16 oz", "16 oz", "", "", false, 25},
		{"same size, higher price", 500, 400, "16 oz", "16 oz", "", "", false, 0},
		{"sizes differ, no unit prices, worse per oz", 300, 400, "10 oz", "16 oz", "", "", false, 0},
		{"sizes differ, no unit prices, better per oz", 300, 400, "16 oz", "16 oz", "", "", false, 25},
		{"no prices", 0, 0, "", "", "", "", false, 0},
		// Review #2: $0.50/oz is eight times $1.00/lb, not a 50% saving.
		{"oz against lb unit prices", 0, 0, "", "", "$0.50/oz", "$1.00/lb", false, 0},
		{"lb unit price cheaper than oz", 0, 0, "", "", "$1.00/lb", "$0.10/oz", false, 37},
		{"16 oz against 1 lb sizes", 449, 599, "16 oz", "1 lb", "", "", false, 25},
		{"g against kg sizes", 250, 1200, "500 g", "2 kg", "", "", false, 16},
		{"ml against l sizes", 300, 500, "500 ml", "1 l", "", "", false, 0},
		{"fl oz against l sizes", 200, 500, "32 fl oz", "1 L", "", "", false, 57},
		{"count", 300, 400, "12 ct", "12 count", "", "", false, 25},
		{"weight against volume makes no claim", 100, 500, "16 oz", "1 l", "", "", false, 0},
		{"unknown units make no claim", 100, 500, "1 loaf", "1 loaf", "", "", false, 0},
		{"unknown unit price units make no claim", 0, 0, "", "", "$0.10/bunch", "$0.50/bunch", false, 0},
		// Store prices replaced the shelf prices: stale unit-price strings are
		// not used; sizes recompute it, or no claim is made.
		{"store prices, no sizes: no claim from stale unit prices", 500, 400, "", "", "$0.10/oz", "$0.50/oz", true, 0},
		{"store prices recomputed from sizes", 300, 400, "16 oz", "16 oz", "$0.90/oz", "$0.10/oz", true, 25},
	}
	for _, c := range cases {
		got := unitSavingsPercent(c.offerCents, c.compCents, c.offerSize, c.compSize, c.offerUnit, c.compUnit, c.storePriced)
		if got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}

func TestSwapUX_ReceiptBy(t *testing.T) {
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	if got := swapReceiptBy(now, "fully_free", 7, ""); !got.Equal(now.Add(fullyFreeReservationTTL)) {
		t.Errorf("fully_free: got %v, want now + reservation window", got)
	}
	if got := swapReceiptBy(now, "sku_swap", 8, ""); !got.Equal(now.AddDate(0, 0, 8)) {
		t.Errorf("sku_swap: got %v, want now + 8 days", got)
	}
	if got := swapReceiptBy(now, "sku_swap", 0, ""); !got.Equal(now.AddDate(0, 0, 7)) {
		t.Errorf("no grace days: got %v, want the 7-day default", got)
	}
	if got := swapReceiptBy(now, "sku_swap", 8, "2026-12-13 00:00:00"); !got.Equal(time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("deal ends sooner: got %v, want the deal's end", got)
	}
}

// Review #1: the accept answer carries the real receipt deadline, computed at
// accept time (the fully_free reservation window, or the deal's grace days).
func swapuxReceiptBy(t *testing.T, body map[string]interface{}) time.Time {
	t.Helper()
	s, _ := body["receipt_by"].(string)
	by, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("receipt_by %q: %v (body %v)", s, err, body)
	}
	return by
}

func swapuxNear(t *testing.T, what string, got, want time.Time) {
	t.Helper()
	if d := got.Sub(want); d < -2*time.Minute || d > 2*time.Minute {
		t.Errorf("%s: receipt_by %v, want about %v", what, got, want)
	}
}

func TestSwapUX_AcceptReturnsReceiptBy_FullyFree(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 5000)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	code, body := reb10Accept(server, dealID, s)
	if code != http.StatusCreated {
		t.Fatalf("accept: %d %v", code, body)
	}
	swapuxNear(t, "fully_free", swapuxReceiptBy(t, body), time.Now().Add(fullyFreeReservationTTL))
}

func TestSwapUX_AcceptReturnsReceiptBy_GraceDays(t *testing.T) {
	server := newTestServer(t)
	server.db.Exec("INSERT INTO users (id, phone) VALUES ('user-1', '5551234567')")
	server.db.Exec("UPDATE users SET penny_deals = 1") // Show sponsored deals on (raw test insert skips new-user init)
	token, _ := server.sessions.CreateSession("user-1", "5551234567", "phone")
	cookies := []*http.Cookie{{Name: "session", Value: token}}
	server.db.Exec("INSERT INTO list_items (id, user_id, name, brand, department) VALUES (1, 'user-1', 'Peanut Butter', 'Skippy', 'Pantry & Dry Goods')")
	var dealID int
	server.db.QueryRow("SELECT id FROM brand_deals WHERE competitor_product = 'skippy'").Scan(&dealID)
	server.db.Exec("UPDATE brand_deals SET receipt_grace_days = 3 WHERE id = ?", dealID)
	seedSwapOffer(t, server, "user-1", dealID, 1)
	rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse",
		map[string]interface{}{"text": "accept_swap", "swap_deal_id": dealID, "swap_item_id": 1}, cookies)
	if rr.Code != http.StatusCreated {
		t.Fatalf("accept: %d %s", rr.Code, rr.Body.String())
	}
	swapuxNear(t, "grace days", swapuxReceiptBy(t, parseJSON(rr)), time.Now().AddDate(0, 0, 3))
}

// Review #5: the receipt reminder counts only rebates still waiting for a
// receipt: not proven ones, and not ones whose receipt is already in.
func TestSwapUX_EarningsNeedsReceiptOnlyUnproven(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5550464604")
	past := time.Now().UTC().Add(-31 * 24 * time.Hour).Format("2006-01-02 15:04:05")
	swapuxRebate(t, server, userID, 400, "verified", past)
	swapuxRebate(t, server, userID, 80, "pending_purchase", "")
	swapuxRebate(t, server, userID, 150, "pending", "")
	swapuxRebate(t, server, userID, 200, "pending", "") // its receipt is in (claim below)
	var eventID, dealID int
	server.db.QueryRow("SELECT swap_event_id, deal_id FROM swap_rebates WHERE user_id = ? AND amount_cents = 200", userID).Scan(&eventID, &dealID)
	receiptID := y14Receipt(t, server, userID, "Classic Peanut Butter", 449)
	if _, err := server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status) VALUES (?, ?, ?, ?, 'pending')`,
		receiptID, eventID, dealID, userID); err != nil {
		t.Fatalf("insert claim: %v", err)
	}
	var resp EarningsResponse
	y6Get(t, server.handleEarnings, "/api/earnings", cookie, &resp)
	if resp.NeedsReceiptCents != 230 {
		t.Errorf("needs_receipt_cents: got %d, want 230 (80 + 150)", resp.NeedsReceiptCents)
	}
}

// Review #2: a reloaded offer (/api/list/swaps) follows the same unit rules
// and carries the receipt deadline.
func TestSwapUX_ListSwapsUsesUnitRules(t *testing.T) {
	server := newTestServer(t)
	server.db.Exec("INSERT INTO users (id, phone) VALUES ('user-1', '5551234567')")
	server.db.Exec("UPDATE users SET penny_deals = 1")
	token, _ := server.sessions.CreateSession("user-1", "5551234567", "phone")
	cookies := []*http.Cookie{{Name: "session", Value: token}}
	server.db.Exec("INSERT INTO list_items (id, user_id, name, brand, department) VALUES (1, 'user-1', 'Peanut Butter', 'Skippy', 'Pantry & Dry Goods')")
	var dealID int
	server.db.QueryRow("SELECT id FROM brand_deals WHERE competitor_product = 'skippy'").Scan(&dealID)
	// $0.50/oz against $1.00/lb is eight times the price, not a saving.
	server.db.Exec(`UPDATE brand_deals SET offer_price_cents = 0, competitor_price_cents = 0, offer_size = '', competitor_size = '',
		offer_unit_price = '$0.50/oz', competitor_unit_price = '$1.00/lb' WHERE id = ?`, dealID)
	seedSwapOffer(t, server, "user-1", dealID, 1)
	rr := doRequest(server.handleListSwaps, "GET", "/api/list/swaps", nil, cookies)
	var swaps []PendingSwap
	if err := json.Unmarshal(rr.Body.Bytes(), &swaps); err != nil || len(swaps) != 1 {
		t.Fatalf("swaps: %v %s", err, rr.Body.String())
	}
	if swaps[0].SavingsPercent != 0 {
		t.Errorf("savings_percent: got %d, want 0", swaps[0].SavingsPercent)
	}
	if _, err := time.Parse(time.RFC3339, swaps[0].ReceiptBy); err != nil {
		t.Errorf("receipt_by %q: %v", swaps[0].ReceiptBy, err)
	}
}

// One rule for the brand-funds hold and the shown deadline (no copied logic).
func TestSwapUX_ReceiptWindowSharedByHoldAndDeadline(t *testing.T) {
	if got := swapReceiptWindow("fully_free", 3); got != fullyFreeReservationTTL {
		t.Errorf("fully_free window: %v", got)
	}
	if got := swapReceiptWindow("sku_swap", 3); got != 3*24*time.Hour {
		t.Errorf("grace window: %v", got)
	}
	if got := swapReceiptWindow("bogo", 0); got != 7*24*time.Hour {
		t.Errorf("default window: %v", got)
	}
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	if got := swapReceiptBy(now, "sku_swap", 3, ""); !got.Equal(now.Add(swapReceiptWindow("sku_swap", 3))) {
		t.Errorf("deadline %v does not follow the window", got)
	}
}
