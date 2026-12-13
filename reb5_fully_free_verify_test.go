package main

import (
	"net/http"
	"testing"
)

// REB-5: POST /api/receipt/verify verifies a fully_free rebate only when the
// shopper's own scanned receipt produced a server-side verified swap claim, and
// the amount is that receipt line's price capped at max_rebate_cents. The
// client's receipt_price_cents and receipt_image are accepted and ignored.

func reb5Verify(server *Server, body map[string]interface{}, cookies []*http.Cookie) (int, map[string]interface{}) {
	rr := doRequest(server.handleFullyFreeReceiptVerify, "POST", "/api/receipt/verify", body, cookies)
	return rr.Code, parseJSON(rr)
}

func reb5State(t *testing.T, server *Server, dealID, rebateID int) (status string, spent int, image string) {
	t.Helper()
	if err := server.db.QueryRow(
		"SELECT status, COALESCE(receipt_image_url, '') FROM swap_rebates WHERE id = ?", rebateID,
	).Scan(&status, &image); err != nil {
		t.Fatalf("load rebate %d: %v", rebateID, err)
	}
	if err := server.db.QueryRow(
		"SELECT budget_spent_cents FROM brand_deals WHERE id = ?", dealID,
	).Scan(&spent); err != nil {
		t.Fatalf("load deal %d: %v", dealID, err)
	}
	return status, spent, image
}

func TestREB5_VerifyWithoutReceiptClaimRejected(t *testing.T) {
	server := newTestServer(t)
	dealID, rebateID, cookies := acceptedFullyFreeRebate(t, server, 500, 50000)

	code, body := reb5Verify(server, map[string]interface{}{"rebate_id": rebateID}, cookies)
	if code != http.StatusConflict {
		t.Fatalf("verify with no receipt claim: got %d %v, want 409", code, body)
	}
	if body["error"] != "Scan your receipt first" {
		t.Errorf("error: got %v, want %q", body["error"], "Scan your receipt first")
	}
	status, spent, _ := reb5State(t, server, dealID, rebateID)
	if status != "pending_purchase" {
		t.Errorf("rebate status: got %q, want pending_purchase", status)
	}
	if spent != 150 {
		t.Errorf("budget_spent_cents: got %d, want 150 (the accept's fee only)", spent)
	}
}

func TestREB5_VerifyIgnoresClientPrice(t *testing.T) {
	server := newTestServer(t)
	dealID, rebateID, cookies := acceptedFullyFreeRebate(t, server, 500, 50000)
	seedVerifiedReceiptClaim(t, server, "user-1", rebateID, 299)

	code, body := reb5Verify(server, map[string]interface{}{"rebate_id": rebateID, "receipt_price_cents": 500}, cookies)
	if code != http.StatusOK {
		t.Fatalf("verify: got %d %v, want 200", code, body)
	}
	if got := body["verified_amount_cents"]; got != float64(299) {
		t.Errorf("verified_amount_cents: got %v, want 299 (the receipt line, not the client)", got)
	}
	_, spent, _ := reb5State(t, server, dealID, rebateID)
	if spent != 449 {
		t.Errorf("budget_spent_cents: got %d, want 449 (299 + 150 fee)", spent)
	}
}

func TestREB5_VerifyCapsAtMaxRebate(t *testing.T) {
	server := newTestServer(t)
	dealID, rebateID, cookies := acceptedFullyFreeRebate(t, server, 500, 50000)
	seedVerifiedReceiptClaim(t, server, "user-1", rebateID, 899)

	code, body := reb5Verify(server, map[string]interface{}{"rebate_id": rebateID}, cookies)
	if code != http.StatusOK {
		t.Fatalf("verify: got %d %v, want 200", code, body)
	}
	for _, k := range []string{"success", "verified_amount_cents", "payout_date", "message"} {
		if _, ok := body[k]; !ok {
			t.Errorf("response missing key %q: %v", k, body)
		}
	}
	if got := body["verified_amount_cents"]; got != float64(500) {
		t.Errorf("verified_amount_cents: got %v, want 500 (capped)", got)
	}
	status, spent, _ := reb5State(t, server, dealID, rebateID)
	if status != "verified" {
		t.Errorf("rebate status: got %q, want verified", status)
	}
	if spent != 650 {
		t.Errorf("budget_spent_cents: got %d, want 650", spent)
	}
}

func TestREB5_VerifyRejectsClaimWithoutMatchingLine(t *testing.T) {
	server := newTestServer(t)
	dealID, rebateID, cookies := acceptedFullyFreeRebate(t, server, 500, 50000)
	receiptID := seedVerifiedReceiptClaim(t, server, "user-1", rebateID, 299)
	// The receipt's only priced line is something else.
	if _, err := server.db.Exec("UPDATE receipt_line_items SET matched_name = 'Bananas', raw_text = 'BANANAS' WHERE receipt_id = ?", receiptID); err != nil {
		t.Fatal(err)
	}

	code, body := reb5Verify(server, map[string]interface{}{"rebate_id": rebateID, "receipt_price_cents": 299}, cookies)
	if code != http.StatusConflict {
		t.Fatalf("verify with no matching line: got %d %v, want 409", code, body)
	}
	status, spent, _ := reb5State(t, server, dealID, rebateID)
	if status != "pending_purchase" || spent != 150 {
		t.Errorf("state changed: status %q spent %d, want pending_purchase 150 (the accept's fee)", status, spent)
	}
}

func TestREB5_VerifyIgnoresAnotherUsersClaim(t *testing.T) {
	server := newTestServer(t)
	server.db.Exec("INSERT INTO users (id, clerk_user_id, created_at) VALUES ('user-2', 'clerk-user-2', datetime('now', '-4 days'))")
	server.db.Exec("UPDATE users SET penny_deals = 1") // Show sponsored deals on (raw test insert skips new-user init)
	dealID, rebateID, cookies := acceptedFullyFreeRebate(t, server, 500, 50000)
	// user-2 holds a verified claim on user-1's swap event; it is not user-1's proof.
	seedVerifiedReceiptClaim(t, server, "user-2", rebateID, 299)

	code, body := reb5Verify(server, map[string]interface{}{"rebate_id": rebateID}, cookies)
	if code != http.StatusConflict {
		t.Fatalf("verify with only another user's claim: got %d %v, want 409", code, body)
	}
	status, spent, _ := reb5State(t, server, dealID, rebateID)
	if status != "pending_purchase" || spent != 150 {
		t.Errorf("state changed: status %q spent %d, want pending_purchase 150 (the accept's fee)", status, spent)
	}
}

func TestREB5_VerifyDoesNotStoreClientImage(t *testing.T) {
	server := newTestServer(t)
	dealID, rebateID, cookies := acceptedFullyFreeRebate(t, server, 500, 50000)
	seedVerifiedReceiptClaim(t, server, "user-1", rebateID, 299)

	code, body := reb5Verify(server, map[string]interface{}{"rebate_id": rebateID, "receipt_image": "AAAA"}, cookies)
	if code != http.StatusOK {
		t.Fatalf("verify: got %d %v, want 200", code, body)
	}
	_, _, image := reb5State(t, server, dealID, rebateID)
	if image != "" {
		t.Errorf("receipt_image_url: got %q, want empty (client image is not stored)", image)
	}
}

func TestREB5_VerifyTwiceDebitsOnce(t *testing.T) {
	server := newTestServer(t)
	dealID, rebateID, cookies := acceptedFullyFreeRebate(t, server, 500, 50000)
	seedVerifiedReceiptClaim(t, server, "user-1", rebateID, 299)

	if code, body := reb5Verify(server, map[string]interface{}{"rebate_id": rebateID}, cookies); code != http.StatusOK {
		t.Fatalf("first verify: got %d %v, want 200", code, body)
	}
	if code, body := reb5Verify(server, map[string]interface{}{"rebate_id": rebateID}, cookies); code != http.StatusConflict {
		t.Fatalf("second verify: got %d %v, want 409", code, body)
	}
	_, spent, _ := reb5State(t, server, dealID, rebateID)
	if spent != 449 {
		t.Errorf("budget_spent_cents: got %d, want 449 (debited once)", spent)
	}
}

func TestREB5_VerifyOtherUsersRebateForbidden(t *testing.T) {
	server := newTestServer(t)
	server.db.Exec("INSERT INTO users (id, clerk_user_id, created_at) VALUES ('user-2', 'clerk-user-2', datetime('now', '-4 days'))")
	server.db.Exec("UPDATE users SET penny_deals = 1") // Show sponsored deals on (raw test insert skips new-user init)
	token2, _ := server.sessions.CreateSession("user-2", "", "clerk")
	cookies2 := []*http.Cookie{{Name: "session", Value: token2}}
	dealID, rebateID, _ := acceptedFullyFreeRebate(t, server, 500, 50000)
	// user-2 has a verified claim of their own, on this very swap event.
	seedVerifiedReceiptClaim(t, server, "user-2", rebateID, 299)

	code, body := reb5Verify(server, map[string]interface{}{"rebate_id": rebateID, "receipt_price_cents": 500}, cookies2)
	if code != http.StatusForbidden {
		t.Fatalf("user-2 verifying user-1's rebate: got %d %v, want 403", code, body)
	}
	status, spent, _ := reb5State(t, server, dealID, rebateID)
	if status != "pending_purchase" || spent != 150 {
		t.Errorf("state changed: status %q spent %d, want pending_purchase 150 (the accept's fee)", status, spent)
	}
}

func TestREB5_VerifyRequiresSession(t *testing.T) {
	server := newTestServer(t)
	dealID, rebateID, _ := acceptedFullyFreeRebate(t, server, 500, 50000)
	seedVerifiedReceiptClaim(t, server, "user-1", rebateID, 299)

	code, _ := reb5Verify(server, map[string]interface{}{"rebate_id": rebateID}, nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("no session: got %d, want 401", code)
	}
	status, spent, _ := reb5State(t, server, dealID, rebateID)
	if status != "pending_purchase" || spent != 150 {
		t.Errorf("state changed: status %q spent %d, want pending_purchase 150 (the accept's fee)", status, spent)
	}
}

// TestREB5_VerifyBudgetExhaustedWritesNothing: a valid receipt claim on a deal
// whose remaining budget cannot cover rebate + fee is refused, no money moves,
// and the rebate is marked 'ended' (PANEL-C A1). Since REB-10 a live
// reservation always pays, so the accept's 24-hour reservation is lapsed first.
func TestREB5_VerifyBudgetExhaustedWritesNothing(t *testing.T) {
	server := newTestServer(t)
	dealID, rebateID, cookies := acceptedFullyFreeRebate(t, server, 500, 650)
	seedVerifiedReceiptClaim(t, server, "user-1", rebateID, 500)
	server.db.Exec("UPDATE swap_rebates SET reserved_until = NOW() - INTERVAL '1 minute' WHERE id = ?", rebateID)
	server.db.Exec("UPDATE brand_deals SET budget_spent_cents = 200 WHERE id = ?", dealID)

	code, body := reb5Verify(server, map[string]interface{}{"rebate_id": rebateID}, cookies)
	if code != http.StatusBadRequest {
		t.Fatalf("verify over budget: got %d %v, want 400", code, body)
	}
	// Since PANEL-C (decision 8) a refusal after the hold lapsed ends the
	// rebate; no money moves.
	status, spent, _ := reb5State(t, server, dealID, rebateID)
	if status != "ended" || spent != 200 {
		t.Errorf("state changed: status %q spent %d, want ended 200", status, spent)
	}
}
