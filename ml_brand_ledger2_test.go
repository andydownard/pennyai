package main

import (
	"fmt"
	"testing"
)

// Gemini #2: concurrent settlements never fund more rebates than collected
// deposits cover (per-brand ledger lock).
func TestLedger_ConcurrentSettlementsFundOnlyWhatDepositsCover(t *testing.T) {
	for round := 0; round < 3; round++ {
		server := newTestServer(t)
		_, brandID := mlFundedBrand(t, server, fmt.Sprintf("fundrace%d@ml.com", round), 0)
		dealID := mlSkuDeal(t, server, brandID, 200, 0)
		shoppers := reb10Shoppers(t, server, dealID, 6)
		evs := make([]int, len(shoppers))
		for i, s := range shoppers {
			if code, body := reb10Accept(server, dealID, s); code != 201 {
				t.Fatalf("accept: %d %v", code, body)
			}
			evs[i] = mlEventID(t, server, dealID, s.id)
			mlProve(t, server, s.id, dealID, evs[i])
		}
		// Six fees (900) plus exactly one rebate (200).
		server.creditBrandDeposit(fmt.Sprint(brandID), fmt.Sprintf("pi_race_%d", round), 1100, 0)
		hammer(t, len(shoppers), func(i int) { server.onSwapPurchaseProven(shoppers[i].id, evs[i]) })
		if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE brand_user_id = ? AND type = 'rebate_paid' AND funded_at IS NOT NULL", brandID); n != 1 {
			t.Errorf("round %d: %d funded rebates, want 1", round, n)
		}
		mlAssertBalanced(t, server, brandID)
	}
}

// Gemini #4: a brand deal's budget must cover one discount plus the fee; an
// offer needs room for one full accept; a deal pauses when its spent budget
// leaves less than one accept.
func TestLedger_BudgetCoversOneFullAccept(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "RoomCo")
	if code, body := w5Create(server, cookie, map[string]interface{}{
		"competitor_product": "Competitor Cola 12pk", "offer_brand": "RoomCo", "offer_product": "RoomCo Cola 12pk",
		"discount_cents": 200, "daily_budget_cents": 349,
	}); code != 400 || body["error"] != msgBrandBudgetDiscount {
		t.Errorf("budget 349 < 200 + 150: %d %v", code, body)
	}
	_, brandID := mlFundedBrand(t, server, "room@ml.com", 5000)
	dealID := mlSkuDeal(t, server, brandID, 200, 700) // two accepts
	offered := func(id string) bool {
		server.db.Exec("INSERT INTO users (id, penny_slider, created_at) VALUES (?, 0, datetime('now', '-2 days'))", id) // older than sponsoredSwapMinAccountAge
		server.db.Exec("UPDATE users SET penny_deals = 1") // Show sponsored deals on (raw test insert skips new-user init)
		reb10ItemSeq++
		server.db.Exec("INSERT INTO list_items (id, user_id, name, department, checked) VALUES (?, ?, 'Milk', 'Dairy', 0)", reb10ItemSeq, id)
		swap := server.checkDealsForItems(id, []ListItem{{ID: reb10ItemSeq, Name: "Milk", Department: "Dairy"}})
		return swap != nil && swap.DealID == dealID
	}
	server.db.Exec("UPDATE brand_deals SET budget_spent_cents = 400 WHERE id = ?", dealID) // 300 left < 350
	if offered("room-1") {
		t.Error("offered with less room than one accept")
	}
	server.db.Exec("UPDATE brand_deals SET budget_spent_cents = 0 WHERE id = ?", dealID)
	if !offered("room-2") {
		t.Error("not offered with room for one accept")
	}
	s := reb10Shoppers(t, server, dealID, 2)
	reb10Accept(server, dealID, s[0])
	var status string
	server.db.QueryRow("SELECT status FROM brand_deals WHERE id = ?", dealID).Scan(&status)
	if status != "active" {
		t.Errorf("paused with room for one more accept: %q", status)
	}
	reb10Accept(server, dealID, s[1])
	server.db.QueryRow("SELECT status FROM brand_deals WHERE id = ?", dealID).Scan(&status)
	if status != "paused" {
		t.Errorf("not paused when spent budget leaves no room: %q", status)
	}
}

// Gemini #5: the digest's spend comes from the ledger, and money prints
// signed.
func TestLedger_DigestSpendAndSignedMoney(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "digest@ml.com", 5000)
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	reb10Accept(server, dealID, s)
	ev := mlEventID(t, server, dealID, s.id)
	mlProve(t, server, s.id, dealID, ev)
	server.onSwapPurchaseProven(s.id, ev)
	if got := server.brandLedgerSpendCents(fmt.Sprint(brandID), "2000-01-01", "2100-01-01"); got != 350 {
		t.Errorf("spend %d, want 350 (fee + rebate paid)", got)
	}
	for cents, want := range map[int]string{-150: "-$1.50", -50: "-$0.50", 0: "$0.00", 1234: "$12.34"} {
		if got := signedDollars(cents); got != want {
			t.Errorf("signedDollars(%d) = %q, want %q", cents, got, want)
		}
	}
}
