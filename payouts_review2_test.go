package main

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"
)

// PR 165 Gemini red-team fixes: legacy report and demo deals, the
// ledger_required migration, same-key races, the user row lock, failed
// payouts on the Balance page, and the waiting-on-funding state.

// A swap accepted now writes ledger_required = TRUE itself, not by relying
// on the column default.
func TestPayout_SwapAcceptWritesLedgerRequired(t *testing.T) {
	server := newTestServer(t)
	if _, err := server.db.Exec("ALTER TABLE swap_rebates ALTER COLUMN ledger_required SET DEFAULT FALSE"); err != nil {
		t.Fatalf("drop default: %v", err)
	}
	_, rebateID, _ := acceptedFullyFreeRebate(t, server, 500, 10000)
	var req bool
	server.db.QueryRow("SELECT ledger_required FROM swap_rebates WHERE id = ?", rebateID).Scan(&req)
	if !req {
		t.Error("accepted swap's rebate: ledger_required false, want true")
	}
}

// The column and its TRUE default come in one step and survive reboots.
func TestPayout_AddLedgerRequiredIsIdempotent(t *testing.T) {
	server := newTestServer(t)
	for i := 0; i < 2; i++ {
		if err := addLedgerRequired(server.db.DB); err != nil {
			t.Fatalf("addLedgerRequired #%d: %v", i+1, err)
		}
	}
	var def string
	server.db.QueryRow(`SELECT column_default FROM information_schema.columns
		WHERE table_name = 'swap_rebates' AND column_name = 'ledger_required'`).Scan(&def)
	if def != "true" {
		t.Errorf("default: got %q, want true", def)
	}
}

// retireDeal makes the rebate's deal a retired seeded demo deal.
func retireDeal(t *testing.T, server *Server, rebateID int64) {
	t.Helper()
	if _, err := server.db.Exec(`UPDATE brand_deals SET demo_retired_at = NOW()
		WHERE id = (SELECT deal_id FROM swap_rebates WHERE id = ?)`, rebateID); err != nil {
		t.Fatalf("retire deal: %v", err)
	}
}

// A retired demo deal is not a house deal: no brand funded it, so a new
// rebate on it waits for funding like any brand rebate.
func TestPayout_RetiredDemoDealIsNotAHouseDeal(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557300050")
	demo := seedProvenPendingRebate(t, server, userID, 300)
	retireDeal(t, server, demo)
	house := seedProvenPendingRebate(t, server, userID, 200)

	if e := payEarnings(t, server, cookie); payNum(e, "available_cents") != 200 {
		t.Errorf("available: got %v, want 200 (the demo rebate waits)", e["available_cents"])
	}
	if _, body := payCashOut(t, server, cookie, nil); payRebatePayoutID(t, server, demo).Valid || !payRebatePayoutID(t, server, house).Valid {
		t.Errorf("cash out %v: demo assigned %v, house assigned %v", body, payRebatePayoutID(t, server, demo).Valid, payRebatePayoutID(t, server, house).Valid)
	}
}

// The legacy report lists grandfathered brand-money 'pending' and
// 'pending_purchase' rows (they skip the funding check), including retired
// demo deals, but not house deals or rows that need the ledger.
func TestPayout_LegacyReportListsGrandfatheredPending(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557300051")
	brandPending := reb7SeedRebate(t, server, userID, 100, "pending", "")
	payLedger(t, server, brandPending, false, false, 0)
	grandfather(t, server, brandPending)
	demoPurchase := reb7SeedRebate(t, server, userID, 110, "pending_purchase", "")
	retireDeal(t, server, demoPurchase)
	grandfather(t, server, demoPurchase)
	housePending := reb7SeedRebate(t, server, userID, 120, "pending", "")
	grandfather(t, server, housePending)
	newBrand := reb7SeedRebate(t, server, userID, 130, "pending", "")
	payLedger(t, server, newBrand, false, false, 0)

	rr := doRequest(server.handleAdminPayoutAction, "GET", "/api/admin/payouts/legacy", nil, []*http.Cookie{admin})
	var report map[string][]map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &report); err != nil {
		t.Fatalf("decode: %v (%s)", err, rr.Body.String())
	}
	ids := func(group string) []int64 {
		var out []int64
		for _, r := range report[group] {
			out = append(out, int64(r["id"].(float64)))
		}
		return out
	}
	if got := ids("pending"); len(got) != 1 || got[0] != brandPending {
		t.Errorf("pending: got %v, want [%d]", got, brandPending)
	}
	if got := ids("pending_purchase"); len(got) != 1 || got[0] != demoPurchase {
		t.Errorf("pending_purchase: got %v, want [%d]", got, demoPurchase)
	}
}

// Concurrent repeats of one cash-out attempt all get the same payout: one
// payout, no 409.
func TestPayout_SameKeyConcurrentCashOut(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557300052")
	server.db.Exec("UPDATE users SET venmo_username = 'alexm' WHERE id = ?", userID)
	for i := 0; i < 3; i++ {
		seedProvenPendingRebate(t, server, userID, 100+i)
	}
	server.config.ShopperCashoutEnabled = true
	body := map[string]interface{}{"idempotency_key": "same-attempt-1", "confirm_venmo_username": "alexm"}
	codes := make([]int, 6)
	ids := make([]int64, 6)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rr := doRequest(server.handleEarnings, "POST", "/api/earnings/cashout", body, []*http.Cookie{cookie})
			codes[i], ids[i] = rr.Code, payNum(parseJSON(rr), "payout_id")
		}(i)
	}
	wg.Wait()
	for i := range codes {
		if codes[i] != http.StatusOK || ids[i] != ids[0] || ids[0] == 0 {
			t.Errorf("request %d: got %d payout %d, want 200 payout %d", i, codes[i], ids[i], ids[0])
		}
	}
	if n := payCount(t, server, "SELECT COUNT(*) FROM payouts WHERE user_id = ?", userID); n != 1 {
		t.Errorf("payouts: got %d, want 1", n)
	}
}

// Concurrent repeats of one admin start with exact rebate ids: all get the
// payout the first one made, none a 409.
func TestPayout_SameKeyConcurrentAdminStart(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557300053")
	a := seedProvenPendingRebate(t, server, userID, 100)
	body := map[string]interface{}{"user_id": userID, "rebate_ids": []int64{a}, "expected_total_cents": 100, "idempotency_key": "admin-same-1"}
	codes := make([]int, 6)
	ids := make([]int64, 6)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rr := adminStartReq(server, body, []*http.Cookie{admin})
			codes[i], ids[i] = rr.Code, payNum(parseJSON(rr), "payout_id")
		}(i)
	}
	wg.Wait()
	for i := range codes {
		if codes[i] != http.StatusOK || ids[i] != ids[0] || ids[0] == 0 {
			t.Errorf("request %d: got %d payout %d, want 200 payout %d", i, codes[i], ids[i], ids[0])
		}
	}
}

// recordAttempt refuses a key that already holds a payout.
func TestPayout_RecordAttemptChecksRowsAffected(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557300054")
	payoutID, _ := payStartPayout(t, server, cookie, userID, 100)
	tx, err := server.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := recordAttempt(tx, "actor-x", "key-00000001", payoutID); err != nil {
		t.Fatalf("first record: %v", err)
	}
	if err := recordAttempt(tx, "actor-x", "key-00000001", payoutID); err != errAttemptTaken {
		t.Errorf("second record: got %v, want errAttemptTaken", err)
	}
}

// The Balance page's "Change" saves a username without cashing out (even
// while Cash out is closed), redirects an unclaimed sending payout, and
// clears the failed payouts that went to the old username.
func TestPayout_ChangeVenmoAndFailedList(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	cookie, userID := loginUser(t, server, "5557300055")
	first, _ := payStartPayout(t, server, cookie, userID, 100)
	second, _ := payStartPayout(t, server, cookie, userID, 200)
	payAdminAction(t, server, admin, first, "failed", map[string]interface{}{"reason": "username_not_found"})

	e := payEarnings(t, server, cookie)
	failed, _ := e["failed_payouts"].([]interface{})
	if len(failed) != 1 || int64(failed[0].(map[string]interface{})["payout_id"].(float64)) != first {
		t.Fatalf("failed_payouts with a newer sending payout: got %v, want [%d]", e["failed_payouts"], first)
	}
	if last := e["last_payout"].(map[string]interface{}); int64(last["payout_id"].(float64)) != second {
		t.Fatalf("last_payout: got %v, want %d", last, second)
	}

	server.config.ShopperCashoutEnabled = false
	put := func(u string) int {
		return doRequest(server.handleEarnings, "PUT", "/api/earnings/venmo", map[string]interface{}{"venmo_username": u}, []*http.Cookie{cookie}).Code
	}
	if code := put("555-123-4567"); code != http.StatusBadRequest {
		t.Errorf("phone as username: got %d, want 400", code)
	}
	if code := put("@alex-morgan"); code != http.StatusOK {
		t.Fatalf("change: got %d", code)
	}
	if v := savedVenmo(server, userID); v != "alex-morgan" {
		t.Errorf("saved: got %q", v)
	}
	var to string
	server.db.QueryRow("SELECT venmo_username FROM payouts WHERE id = ?", second).Scan(&to)
	if to != "alex-morgan" {
		t.Errorf("unclaimed sending payout: got %q, want alex-morgan", to)
	}
	e = payEarnings(t, server, cookie)
	if failed, _ := e["failed_payouts"].([]interface{}); len(failed) != 0 {
		t.Errorf("failed_payouts after the change: got %v, want none", failed)
	}
	if rr := doRequest(server.handleEarnings, "PUT", "/api/earnings/venmo", map[string]interface{}{"venmo_username": "alexm"}, nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("no session: got %d, want 401", rr.Code)
	}
}

// A proven rebate past its hold that the brand has not funded says
// waiting_funding, with no past date promised; it still counts as Coming.
func TestPayout_WaitingOnBrandFunding(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	cookie, userID := loginUser(t, server, "5557300056")
	unfunded := seedProvenPendingRebate(t, server, userID, 300)
	payLedger(t, server, unfunded, true, false, 0)
	inHold := reb7SeedRebate(t, server, userID, 100, "pending", "")
	seedPayoutClaim(t, server, inHold, "verified", "+5 days", "")
	payLedger(t, server, inHold, true, false, 0)

	e := payEarnings(t, server, cookie)
	for _, raw := range e["transactions"].([]interface{}) {
		tx := raw.(map[string]interface{})
		id := int64(tx["id"].(float64))
		if id == unfunded && (tx["state"] != "waiting_funding" || tx["available_on"] != "") {
			t.Errorf("unfunded past hold: state %v available_on %v, want waiting_funding and no date", tx["state"], tx["available_on"])
		}
		if id == inHold && (tx["state"] != "checked" || tx["available_on"] == "") {
			t.Errorf("inside hold: state %v available_on %v, want checked with a date", tx["state"], tx["available_on"])
		}
	}
	if payNum(e, "coming_cents") != 400 || payNum(e, "available_cents") != 0 {
		t.Errorf("coming %v available %v, want 400 and 0", e["coming_cents"], e["available_cents"])
	}
	if list := reb7GetPayouts(t, server, admin); len(list) != 0 {
		t.Errorf("admin payable list: got %v, want none", list)
	}
}

// A receipt already in (claim pending) is 'checking': Coming, but not
// "needs a receipt", in the same one-query earnings answer (PR 159 #5).
func TestPayout_ReceiptInIsChecking(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557300058")
	in := reb7SeedRebate(t, server, userID, 200, "pending", "")
	seedPayoutClaim(t, server, in, "pending", "+30 days", "")
	reb7SeedRebate(t, server, userID, 80, "pending", "")

	e := payEarnings(t, server, cookie)
	if payNum(e, "needs_receipt_cents") != 80 || payNum(e, "coming_cents") != 280 {
		t.Errorf("needs_receipt %v coming %v, want 80 and 280", e["needs_receipt_cents"], e["coming_cents"])
	}
	for _, raw := range e["transactions"].([]interface{}) {
		tx := raw.(map[string]interface{})
		if int64(tx["id"].(float64)) == in && tx["state"] != "checking" {
			t.Errorf("receipt in: state %v, want checking", tx["state"])
		}
	}
}
