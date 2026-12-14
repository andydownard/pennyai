package main

import (
	"fmt"
	"net/http"
	"testing"
)

// REB-9: a 'pending' swap rebate is payable only after the shopper's receipt
// verified the purchase (a 'verified' swap_claims row for the same swap
// event and user) and the claim's payout hold has passed.

// seedPayoutClaim adds a receipt and a swap_claims row for the rebate
// rebateID. heldUntil is a datetime() modifier for payout_held_until, such as
// "-1 days" (hold over) or "+29 days" (inside the hold). claimUserID, when
// not "", writes the claim under another user.
func seedPayoutClaim(t *testing.T, server *Server, rebateID int64, status, heldUntil, claimUserID string) {
	t.Helper()
	var userID string
	var swapEventID, dealID int64
	if err := server.db.QueryRow("SELECT user_id, swap_event_id, deal_id FROM swap_rebates WHERE id = ?", rebateID).
		Scan(&userID, &swapEventID, &dealID); err != nil {
		t.Fatalf("read rebate %d: %v", rebateID, err)
	}
	if claimUserID != "" {
		userID = claimUserID
	}
	seedSwapClaim(t, server, userID, swapEventID, dealID, status, heldUntil)
}

// seedSwapClaim adds a receipt and a swap_claims row for one swap event, as
// the verified-line matcher writes it (line_proof = 1): only such a claim
// pays a shopper (provenClaimSQL).
func seedSwapClaim(t *testing.T, server *Server, userID string, swapEventID, dealID int64, status, heldUntil string) {
	t.Helper()
	ensureTestVenmo(t, server, userID)
	receiptRes, err := server.db.Exec(`INSERT INTO receipts (user_id, image_hash, status) VALUES (?, ?, 'processed')`,
		userID, fmt.Sprintf("payout_claim_%d_%s", swapEventID, userID))
	if err != nil {
		t.Fatalf("insert receipt: %v", err)
	}
	receiptID, _ := receiptRes.LastInsertId()
	if _, err := server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at, payout_held_until, line_proof)
		VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP, datetime('now', ?), 1)`,
		receiptID, swapEventID, dealID, userID, status, heldUntil); err != nil {
		t.Fatalf("insert swap claim: %v", err)
	}
}

// seedPayableClaim adds a verified claim past its hold for one swap event,
// which makes that event's 'pending' rebate payable.
func seedPayableClaim(t *testing.T, server *Server, userID string, swapEventID, dealID int64) {
	t.Helper()
	seedSwapClaim(t, server, userID, swapEventID, dealID, "verified", "-1 days")
}

// seedProvenPendingRebate seeds a 'pending' rebate whose verified claim is
// past its hold, so it is payable now. Returns the rebate id.
func seedProvenPendingRebate(t *testing.T, server *Server, userID string, amount int) int64 {
	t.Helper()
	id := reb7SeedRebate(t, server, userID, amount, "pending", "")
	seedPayoutClaim(t, server, id, "verified", "-1 days", "")
	return id
}

func TestREB9_PendingWithoutClaimNotListed(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557090001")
	reb7SeedRebate(t, server, userID, 150, "pending", "")

	if payouts := reb7GetPayouts(t, server, admin); len(payouts) != 0 {
		t.Errorf("payout entries: got %d (%v), want 0", len(payouts), payouts)
	}
}

func TestREB9_PendingWithClaimInsideHoldNotListed(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557090002")
	id := reb7SeedRebate(t, server, userID, 150, "pending", "")
	seedPayoutClaim(t, server, id, "verified", "+29 days", "")

	if payouts := reb7GetPayouts(t, server, admin); len(payouts) != 0 {
		t.Errorf("payout entries: got %d (%v), want 0", len(payouts), payouts)
	}
}

func TestREB9_PendingWithUnverifiedClaimNotListed(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557090007")
	id := reb7SeedRebate(t, server, userID, 150, "pending", "")
	seedPayoutClaim(t, server, id, "pending", "-1 days", "")

	if payouts := reb7GetPayouts(t, server, admin); len(payouts) != 0 {
		t.Errorf("payout entries: got %d (%v), want 0", len(payouts), payouts)
	}
}

func TestREB9_PendingWithClaimPastHoldListedAndIssued(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557090003")
	id := seedProvenPendingRebate(t, server, userID, 150)

	payouts := reb7GetPayouts(t, server, admin)
	if len(payouts) != 1 {
		t.Fatalf("payout entries: got %d, want 1", len(payouts))
	}
	if payouts[0]["user_id"] != userID || payouts[0]["total_cents"].(float64) != 150 {
		t.Errorf("payout entry: got %v", payouts[0])
	}
	if got := reb7PostPayout(t, server, admin, userID); got != 1 {
		t.Errorf("updated: got %d, want 1", got)
	}
	if s := reb7Status(t, server, id); s != "issued" {
		t.Errorf("status: got %q, want issued", s)
	}
}

func TestREB9_PostDoesNotIssueUnprovenRebate(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557090004")
	proven := seedProvenPendingRebate(t, server, userID, 150)
	unproven := reb7SeedRebate(t, server, userID, 300, "pending", "")

	if got := reb7PostPayout(t, server, admin, userID); got != 1 {
		t.Errorf("updated: got %d, want 1", got)
	}
	if s := reb7Status(t, server, proven); s != "issued" {
		t.Errorf("proven rebate: got %q, want issued", s)
	}
	if s := reb7Status(t, server, unproven); s != "pending" {
		t.Errorf("unproven rebate: got %q, want pending", s)
	}
}

func TestREB9_ExactSetRejectsUnprovenRebate(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557090008")
	unproven := reb7SeedRebate(t, server, userID, 300, "pending", "")

	rr := adminStartReq(server,
		map[string]interface{}{"user_id": userID, "rebate_ids": []int64{unproven}}, []*http.Cookie{admin})
	if rr.Code != http.StatusConflict {
		t.Errorf("POST unproven id: got %d, want 409: %s", rr.Code, rr.Body.String())
	}
	if s := reb7Status(t, server, unproven); s != "pending" {
		t.Errorf("unproven rebate: got %q, want pending", s)
	}
}

func TestREB9_ClaimOfAnotherUserDoesNotUnlock(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557090005")
	_, otherID := loginUser(t, server, "5557090015")
	id := reb7SeedRebate(t, server, userID, 150, "pending", "")
	seedPayoutClaim(t, server, id, "verified", "-1 days", otherID)

	if payouts := reb7GetPayouts(t, server, admin); len(payouts) != 0 {
		t.Errorf("payout entries: got %d (%v), want 0", len(payouts), payouts)
	}
	if got := reb7PostPayout(t, server, admin, userID); got != 0 {
		t.Errorf("updated: got %d, want 0", got)
	}
	if s := reb7Status(t, server, id); s != "pending" {
		t.Errorf("status: got %q, want pending", s)
	}
}

func TestREB9_PostTwiceIssuesOnce(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557090006")
	id := seedProvenPendingRebate(t, server, userID, 150)

	if got := reb7PostPayout(t, server, admin, userID); got != 1 {
		t.Fatalf("first POST updated: got %d, want 1", got)
	}
	if got := reb7PostPayout(t, server, admin, userID); got != 0 {
		t.Errorf("second POST updated: got %d, want 0", got)
	}
	if s := reb7Status(t, server, id); s != "issued" {
		t.Errorf("status: got %q, want issued", s)
	}
}
