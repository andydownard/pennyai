package main

// Lane swap-ux (FIX_LIST rows 46 and 47).
// Row 46: the header shows one stable number, the available balance: proven
// rebates past their hold that have not been paid. Accepting a swap never
// moves it.
// Row 47: a swap is called a saving only when its unit price is lower.

import (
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
		want                  int
	}{
		{"cheaper per unit", 449, 399, "16 oz", "12 oz", "$0.28/oz", "$0.33/oz", 15},
		// The seeded cookie deal: lower shelf price, worse unit price.
		{"pricier per unit is no saving", 399, 449, "10 oz", "14 oz", "$0.40/oz", "$0.32/oz", 0},
		{"same size, lower price", 300, 400, "16 oz", "16 oz", "", "", 25},
		{"same size, higher price", 500, 400, "16 oz", "16 oz", "", "", 0},
		{"sizes differ and no unit prices", 300, 400, "10 oz", "16 oz", "", "", 0},
		{"no prices", 0, 0, "", "", "", "", 0},
	}
	for _, c := range cases {
		got := unitSavingsPercent(c.offerCents, c.compCents, c.offerSize, c.compSize, c.offerUnit, c.compUnit)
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
