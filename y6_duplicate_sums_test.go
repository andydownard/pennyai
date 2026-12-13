package main

// Y6: rows the REB-6 boot dedupe marks status = 'duplicate' (schema.go) are
// not real rebates or claims. Every user-facing sum and list, and the cohort
// savings metric, must count only the real row beside them.

import (
	"encoding/json"
	"net/http"
	"testing"
)

const (
	y6RealCents = 600  // below the first $10 milestone
	y6DupCents  = 1500 // real + duplicate crosses it
)

// y6Seed logs a user in and records one accepted swap with a real rebate and
// a 'duplicate' rebate on the same swap event (as the REB-6 dedupe leaves
// them; idx_swap_rebates_one_per_event ignores 'duplicate'). dealType is the
// deal's deal_type. Returns the cookie, user id, swap event id and deal id.
func y6Seed(t *testing.T, server *Server, phone, dealType, realStatus string) (*http.Cookie, string, int, int) {
	t.Helper()
	cookie, userID := loginUser(t, server, phone)
	var dealID int
	if err := server.db.QueryRow(`INSERT INTO brand_deals (competitor_product, offer_brand, offer_product, discount_cents, total_budget_cents, status, deal_type)
		VALUES ('Heinz Ketchup', 'Hunts', 'Tomato Ketchup', 150, 5000, 'active', ?) RETURNING id`, dealType).Scan(&dealID); err != nil {
		t.Fatalf("insert deal: %v", err)
	}
	var swapEventID int
	if err := server.db.QueryRow(`INSERT INTO swap_events (user_id, deal_id, action) VALUES (?, ?, 'accepted') RETURNING id`,
		userID, dealID).Scan(&swapEventID); err != nil {
		t.Fatalf("insert swap event: %v", err)
	}
	for _, r := range []struct {
		cents  int
		status string
	}{{y6RealCents, realStatus}, {y6DupCents, "duplicate"}} {
		if _, err := server.db.Exec(`INSERT INTO swap_rebates (user_id, swap_event_id, deal_id, amount_cents, status) VALUES (?, ?, ?, ?, ?)`,
			userID, swapEventID, dealID, r.cents, r.status); err != nil {
			t.Fatalf("insert %s rebate: %v", r.status, err)
		}
	}
	return cookie, userID, swapEventID, dealID
}

func y6Get(t *testing.T, h http.HandlerFunc, path string, cookie *http.Cookie, out interface{}) {
	t.Helper()
	rr := doRequest(h, "GET", path, nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("GET %s: got %d: %s", path, rr.Code, rr.Body.String())
	}
	if err := json.Unmarshal(rr.Body.Bytes(), out); err != nil {
		t.Fatalf("GET %s: decode: %v", path, err)
	}
}

func TestY6_EarningsExcludesDuplicateRebates(t *testing.T) {
	server := newTestServer(t)
	cookie, _, _, _ := y6Seed(t, server, "5550606001", "sku_swap", "pending")

	var resp EarningsResponse
	y6Get(t, server.handleEarnings, "/api/earnings", cookie, &resp)
	if len(resp.Transactions) != 1 {
		t.Fatalf("transactions: got %d, want 1 (the duplicate must not show)", len(resp.Transactions))
	}
	if resp.Transactions[0].Status == "duplicate" {
		t.Errorf("a 'duplicate' rebate is listed")
	}
	if resp.TotalCents != y6RealCents {
		t.Errorf("total_cents: got %d, want %d", resp.TotalCents, y6RealCents)
	}
	if resp.PendingCents != y6RealCents {
		t.Errorf("pending_cents: got %d, want %d", resp.PendingCents, y6RealCents)
	}
	if resp.DisplayAmount != "$6.00" {
		t.Errorf("display_amount: got %q, want $6.00", resp.DisplayAmount)
	}
}

func TestY6_RebateHistoryExcludesDuplicateRebates(t *testing.T) {
	server := newTestServer(t)
	cookie, _, _, _ := y6Seed(t, server, "5550606002", "sku_swap", "pending")

	var resp struct {
		Rebates []struct {
			Status string `json:"status"`
		} `json:"rebates"`
		TotalCents   int `json:"total_cents"`
		PendingCents int `json:"pending_cents"`
	}
	y6Get(t, server.handleRebates, "/api/rebates", cookie, &resp)
	if len(resp.Rebates) != 1 {
		t.Fatalf("rebates: got %d, want 1", len(resp.Rebates))
	}
	if resp.Rebates[0].Status == "duplicate" {
		t.Errorf("a 'duplicate' rebate is listed")
	}
	if resp.TotalCents != y6RealCents || resp.PendingCents != y6RealCents {
		t.Errorf("total/pending: got %d/%d, want %d/%d", resp.TotalCents, resp.PendingCents, y6RealCents, y6RealCents)
	}
}

func TestY6_FullyFreeRebatesExcludesDuplicates(t *testing.T) {
	server := newTestServer(t)
	cookie, _, _, _ := y6Seed(t, server, "5550606003", "fully_free", "pending_purchase")

	var resp struct {
		Rebates []struct {
			Status      string `json:"status"`
			AmountCents int    `json:"amount_cents"`
		} `json:"rebates"`
	}
	y6Get(t, server.handleFullyFreeRebates, "/api/rebates/pending", cookie, &resp)
	if len(resp.Rebates) != 1 {
		t.Fatalf("rebates: got %d, want 1", len(resp.Rebates))
	}
	if resp.Rebates[0].Status != "pending_purchase" || resp.Rebates[0].AmountCents != y6RealCents {
		t.Errorf("listed rebate: got %+v, want the real pending_purchase one", resp.Rebates[0])
	}
}

func TestY6_WrappedExcludesDuplicateRebates(t *testing.T) {
	server := newTestServer(t)
	cookie, _, _, _ := y6Seed(t, server, "5550606004", "sku_swap", "pending")

	var resp struct {
		TotalSavingsCents int    `json:"total_savings_cents"`
		ShareText         string `json:"share_text"`
	}
	y6Get(t, server.handleWrapped, "/api/wrapped", cookie, &resp)
	if resp.TotalSavingsCents != y6RealCents {
		t.Errorf("total_savings_cents: got %d, want %d", resp.TotalSavingsCents, y6RealCents)
	}
}

func TestY6_MilestoneIgnoresDuplicateRebates(t *testing.T) {
	server := newTestServer(t)
	cookie, userID, _, _ := y6Seed(t, server, "5550606005", "sku_swap", "pending")

	var resp struct {
		Milestone interface{} `json:"milestone"`
	}
	y6Get(t, server.handleMilestoneCheck, "/api/milestones/check", cookie, &resp)
	if resp.Milestone != nil {
		t.Errorf("milestone: got %v, want none ($6 real savings is below $10)", resp.Milestone)
	}
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM savings_milestones WHERE user_id = ?", userID).Scan(&n)
	if n != 0 {
		t.Errorf("savings_milestones rows: got %d, want 0", n)
	}
}

func TestY6_CohortSavingsExcludesDuplicateRebates(t *testing.T) {
	server := newTestServer(t)
	_, userID, _, _ := y6Seed(t, server, "5550606006", "sku_swap", "pending")

	server.processUserCohorts()

	var got int
	if err := server.db.QueryRow("SELECT total_savings_cents FROM user_cohorts WHERE user_id = ?", userID).Scan(&got); err != nil {
		t.Fatalf("read cohort row: %v", err)
	}
	if got != y6RealCents {
		t.Errorf("total_savings_cents: got %d, want %d", got, y6RealCents)
	}
}

func TestY6_SwapClaimsExcludesDuplicateClaims(t *testing.T) {
	server := newTestServer(t)
	cookie, userID, swapEventID, dealID := y6Seed(t, server, "5550606007", "sku_swap", "pending")

	var receiptID int
	if err := server.db.QueryRow("INSERT INTO receipts (user_id, image_hash) VALUES (?, 'y6-receipt') RETURNING id", userID).Scan(&receiptID); err != nil {
		t.Fatalf("insert receipt: %v", err)
	}
	for _, status := range []string{"verified", "duplicate"} {
		if _, err := server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at, payout_held_until)
			VALUES (?, ?, ?, ?, ?, NOW(), NOW())`, receiptID, swapEventID, dealID, userID, status); err != nil {
			t.Fatalf("insert %s claim: %v", status, err)
		}
	}

	var claims []struct {
		Status string `json:"status"`
	}
	y6Get(t, server.handleSwapClaims, "/api/receipts/claims", cookie, &claims)
	if len(claims) != 1 {
		t.Fatalf("claims: got %d, want 1 (the duplicate must not show)", len(claims))
	}
	if claims[0].Status != "verified" {
		t.Errorf("claim status: got %q, want verified", claims[0].Status)
	}
}
