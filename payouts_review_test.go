package main

import (
	"net/http"
	"testing"
)

// PR 165 review fixes: claim before sending, retired Mark Paid, confirmed
// destination, idempotent cash out, strict formats, un-capped balances.

// The old one-step Mark Paid is retired: a stale admin tab gets 410 and
// starts nothing.
func TestPayout_LegacyMarkPaidIsGone(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557300030")
	a := seedProvenPendingRebate(t, server, userID, 100)

	rr := doRequest(server.handleAdminPayouts, "POST", "/api/admin/payouts", map[string]interface{}{"user_id": userID}, []*http.Cookie{admin})
	if rr.Code != http.StatusGone {
		t.Errorf("legacy POST: got %d, want 410", rr.Code)
	}
	if payRebatePayoutID(t, server, a).Valid || payCount(t, server, "SELECT COUNT(*) FROM payouts") != 0 {
		t.Error("legacy POST started a payout")
	}
}

// One admin at a time: a payout must be claimed before it is marked sent,
// and another admin's active claim blocks both Mark sent and Mark failed.
func TestPayout_ClaimBeforeSending(t *testing.T) {
	server := newTestServer(t)
	adminA := loginAdmin(t, server)
	adminB := loginSecondAdmin(t, server)
	cookie, userID := loginUser(t, server, "5557300031")
	payoutID, rebateID := payStartPayout(t, server, cookie, userID, 400)
	ref := map[string]interface{}{"transfer_ref": "2000000000000000001"}

	if code, body := payPost(server, adminA, payoutID, "sent", ref); code != http.StatusConflict {
		t.Errorf("sent without a claim: got %d %v, want 409", code, body)
	}
	if code, body := payPost(server, adminA, payoutID, "claim", nil); code != http.StatusOK {
		t.Fatalf("A claims: got %d %v", code, body)
	}
	if code, _ := payPost(server, adminA, payoutID, "claim", nil); code != http.StatusOK {
		t.Errorf("A claims again: got %d, want 200", code)
	}
	if code, _ := payPost(server, adminB, payoutID, "claim", nil); code != http.StatusConflict {
		t.Errorf("B claims A's payout: got %d, want 409", code)
	}
	if code, _ := payPost(server, adminB, payoutID, "sent", ref); code != http.StatusConflict {
		t.Errorf("B marks sent: got %d, want 409", code)
	}
	if code, _ := payPost(server, adminB, payoutID, "failed", map[string]interface{}{"reason": "other"}); code != http.StatusConflict {
		t.Errorf("B marks failed during A's claim: got %d, want 409", code)
	}
	if s := reb7Status(t, server, rebateID); s != "issued" {
		t.Errorf("rebate: got %q, want issued", s)
	}

	rr := doRequest(server.handleAdminPayoutAction, "GET", "/api/admin/payouts/open", nil, []*http.Cookie{adminB})
	list := parseJSONArray(t, rr)
	if len(list) != 1 || list[0]["claim"] != "other" {
		t.Errorf("B's open list: got %v", list)
	}

	// A's claim expires. A cannot record anything on an expired claim, and B
	// takes over only after confirming, with a listed reason, that it was
	// not sent.
	server.db.Exec("UPDATE payouts SET claimed_at = NOW() - INTERVAL '31 minutes' WHERE id = ?", payoutID)
	if code, _ := payPost(server, adminA, payoutID, "sent", ref); code != http.StatusConflict {
		t.Errorf("A marks sent on an expired claim: got %d, want 409", code)
	}
	list = parseJSONArray(t, doRequest(server.handleAdminPayoutAction, "GET", "/api/admin/payouts/open", nil, []*http.Cookie{adminB}))
	if list[0]["claim"] != "other_expired" {
		t.Errorf("B's list after expiry: got %v, want other_expired", list[0]["claim"])
	}
	if code, body := payPost(server, adminB, payoutID, "claim", nil); code != http.StatusConflict || body["code"] != "takeover_needs_reason" {
		t.Errorf("B takes over with no reason: got %d %v, want 409 takeover_needs_reason", code, body)
	}
	if code, _ := payPost(server, adminB, payoutID, "claim", map[string]interface{}{"takeover_reason": "it was fine"}); code != http.StatusConflict {
		t.Errorf("B takes over with a free-text reason: got %d, want 409", code)
	}
	if code, body := payPost(server, adminB, payoutID, "claim", map[string]interface{}{"takeover_reason": "venmo_checked_not_sent"}); code != http.StatusOK {
		t.Fatalf("B takes over: got %d %v", code, body)
	}
	var from, why string
	server.db.QueryRow("SELECT taken_over_from, takeover_reason FROM payouts WHERE id = ?", payoutID).Scan(&from, &why)
	if from == "" || why != "venmo_checked_not_sent" {
		t.Errorf("takeover audit: got %q %q", from, why)
	}
	if code, body := payPost(server, adminB, payoutID, "sent", ref); code != http.StatusOK {
		t.Errorf("B marks sent: got %d %v", code, body)
	}
	if s := reb7Status(t, server, rebateID); s != "paid" {
		t.Errorf("rebate: got %q, want paid", s)
	}
}

// The admin who claimed a payout may mark it failed.
func TestPayout_ClaimerCanMarkFailed(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	cookie, userID := loginUser(t, server, "5557300032")
	payoutID, rebateID := payStartPayout(t, server, cookie, userID, 400)
	payPost(server, admin, payoutID, "claim", nil)
	if code, body := payPost(server, admin, payoutID, "failed", map[string]interface{}{"reason": "username_not_found"}); code != http.StatusOK {
		t.Fatalf("failed: got %d %v", code, body)
	}
	if s := reb7Status(t, server, rebateID); s != "pending" {
		t.Errorf("rebate: got %q, want pending", s)
	}
}

// Transfer ids are long digit strings (never a phone number) and failure
// reasons come from a fixed list (no free text).
func TestPayout_TransferRefAndReasonFormats(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	cookie, userID := loginUser(t, server, "5557300033")
	payoutID, _ := payStartPayout(t, server, cookie, userID, 400)
	for _, ref := range []string{"5551234567", "555-123-4567", "abc1234567890123456", "123456789012345"} {
		if code, _ := payAdminAction(t, server, admin, payoutID, "sent", map[string]interface{}{"transfer_ref": ref}); code != http.StatusBadRequest {
			t.Errorf("transfer_ref %q: got %d, want 400", ref, code)
		}
	}
	for _, reason := range []string{"", "call 555-123-4567", "Venmo said no"} {
		if code, _ := payPost(server, admin, payoutID, "failed", map[string]interface{}{"reason": reason}); code != http.StatusBadRequest {
			t.Errorf("reason %q: got %d, want 400", reason, code)
		}
	}
	var status string
	server.db.QueryRow("SELECT status FROM payouts WHERE id = ?", payoutID).Scan(&status)
	if status != "sending" {
		t.Errorf("payout: got %q, want sending", status)
	}
}

// Phone numbers with separators or an extension are not Venmo usernames.
func TestNormalizeVenmoUsername_RejectsPhoneShapes(t *testing.T) {
	for _, in := range []string{"202-555-0142x9", "202-555-0142ext9", "202_555_0142", "1-202-555-0142", "ab2025550142", "alex2025550142bob", "alex1234567"} {
		if got, err := normalizeVenmoUsername(in); err == nil {
			t.Errorf("normalizeVenmoUsername(%q) = %q, want an error", in, got)
		}
	}
	for _, in := range []string{"alex123456", "Alex-Morgan-1990", "alexm"} {
		if _, err := normalizeVenmoUsername(in); err != nil {
			t.Errorf("normalizeVenmoUsername(%q): %v, want ok", in, err)
		}
	}
}

// A retry of the same cash out after its payout failed answers with that
// failed payout and does not put the returned money in a new one.
func TestPayout_SameKeyAfterFailureDoesNotRequeue(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	cookie, userID := loginUser(t, server, "5557300034")
	server.db.Exec("UPDATE users SET venmo_username = 'alexm' WHERE id = ?", userID)
	rebateID := seedProvenPendingRebate(t, server, userID, 400)
	code, first := payCashOut(t, server, cookie, map[string]interface{}{"idempotency_key": "attempt-0001"})
	if code != http.StatusOK {
		t.Fatalf("cash out: got %d %v", code, first)
	}
	payAdminAction(t, server, admin, payNum(first, "payout_id"), "failed", map[string]interface{}{"reason": "returned"})

	code, again := payCashOut(t, server, cookie, map[string]interface{}{"idempotency_key": "attempt-0001"})
	if code != http.StatusOK || payNum(again, "payout_id") != payNum(first, "payout_id") || again["status"] != "failed" {
		t.Errorf("retry: got %d %v, want the failed payout", code, again)
	}
	if payRebatePayoutID(t, server, rebateID).Valid || payCount(t, server, "SELECT COUNT(*) FROM payouts WHERE user_id = ?", userID) != 1 {
		t.Error("the retry put the returned money in a new payout")
	}
	if code, _ := payCashOut(t, server, cookie, map[string]interface{}{"idempotency_key": "x"}); code != http.StatusBadRequest {
		t.Errorf("short key: got %d, want 400", code)
	}
}

// The destination must be the username the shopper (or admin) saw.
func TestPayout_DestinationMustMatchSaved(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	cookie, userID := loginUser(t, server, "5557300035")
	server.db.Exec("UPDATE users SET venmo_username = 'alexm' WHERE id = ?", userID)
	a := seedProvenPendingRebate(t, server, userID, 400)

	if code, body := payCashOut(t, server, cookie, map[string]interface{}{"confirm_venmo_username": "old-name"}); code != http.StatusConflict {
		t.Errorf("stale shopper page: got %d %v, want 409", code, body)
	}
	if rr := adminStartReq(server, map[string]interface{}{"user_id": userID, "venmo_username": "old-name"}, []*http.Cookie{admin}); rr.Code != http.StatusConflict {
		t.Errorf("stale admin page: got %d, want 409", rr.Code)
	}
	if payRebatePayoutID(t, server, a).Valid {
		t.Error("rebate assigned to a destination nobody confirmed")
	}
}

// Available is over every due rebate, not just the 200 listed rows, so it
// always equals what Cash out assigns.
func TestPayout_AvailableIsNotCappedByTheList(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557300036")
	server.db.Exec("UPDATE users SET venmo_username = 'alexm' WHERE id = ?", userID)
	var dealID int64
	if err := server.db.QueryRow(`INSERT INTO brand_deals (competitor_product, offer_brand, offer_product, discount_cents, daily_budget_cents, status, deal_type)
		VALUES ('A', 'B', 'C', 100, 100000, 'active', 'fully_free') RETURNING id`).Scan(&dealID); err != nil {
		t.Fatalf("deal: %v", err)
	}
	for i := 1; i <= 205; i++ {
		var ev int64
		if err := server.db.QueryRow(`INSERT INTO swap_events (user_id, deal_id, item_id, action) VALUES (?, ?, ?, 'shown') RETURNING id`, userID, dealID, i).Scan(&ev); err != nil {
			t.Fatalf("event %d: %v", i, err)
		}
		if _, err := server.db.Exec(`INSERT INTO swap_rebates (user_id, swap_event_id, deal_id, amount_cents, status, verified_at)
			VALUES (?, ?, ?, 10, 'verified', NOW() - INTERVAL '31 days')`, userID, ev, dealID); err != nil {
			t.Fatalf("rebate %d: %v", i, err)
		}
		seedSwapClaim(t, server, userID, ev, dealID, "verified", "-1 days")
	}
	e := payEarnings(t, server, cookie)
	if payNum(e, "available_cents") != 2050 {
		t.Errorf("available: got %v, want 2050", e["available_cents"])
	}
	if txs, _ := e["transactions"].([]interface{}); len(txs) != 200 {
		t.Errorf("listed rows: got %d, want 200", len(txs))
	}
	code, body := payCashOut(t, server, cookie, map[string]interface{}{"expected_total_cents": 2050})
	if code != http.StatusOK || payNum(body, "total_cents") != 2050 {
		t.Errorf("cash out: got %d %v, want 2050", code, body)
	}
}

// Mark failed also needs the caller's own active claim.
func TestPayout_FailedNeedsOwnClaim(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	cookie, userID := loginUser(t, server, "5557300038")
	payoutID, rebateID := payStartPayout(t, server, cookie, userID, 400)
	if code, _ := payPost(server, admin, payoutID, "failed", map[string]interface{}{"reason": "other"}); code != http.StatusConflict {
		t.Errorf("failed without a claim: got %d, want 409", code)
	}
	if s := reb7Status(t, server, rebateID); s != "issued" {
		t.Errorf("rebate: got %q, want issued", s)
	}
}

// Cash out stays closed until SHOPPER_CASHOUT_ENABLED=1; the admin's Start
// payout works either way.
func TestPayout_ShopperCashOutClosedByDefault(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	cookie, userID := loginUser(t, server, "5557300039")
	a := seedProvenPendingRebate(t, server, userID, 400)

	rr := doRequest(server.handleEarnings, "POST", "/api/earnings/cashout",
		map[string]interface{}{"idempotency_key": "closed-0001", "confirm_venmo_username": "testshopper"}, []*http.Cookie{cookie})
	if rr.Code != http.StatusForbidden || parseJSON(rr)["code"] != "cashout_closed" {
		t.Errorf("cash out while closed: got %d %s, want 403 cashout_closed", rr.Code, rr.Body.String())
	}
	if e := payEarnings(t, server, cookie); e["cashout_enabled"] != false || payNum(e, "available_cents") != 400 {
		t.Errorf("earnings while closed: cashout_enabled %v available %v", e["cashout_enabled"], e["available_cents"])
	}
	if payRebatePayoutID(t, server, a).Valid {
		t.Fatal("closed cash out assigned the rebate")
	}
	if rr := adminStartReq(server, map[string]interface{}{"user_id": userID}, []*http.Cookie{admin}); rr.Code != http.StatusOK {
		t.Errorf("admin start while closed: got %d %s", rr.Code, rr.Body.String())
	}
}

// Every successful attempt is remembered by the SHA-256 digest of its key,
// including one answered with an already open payout, and the key itself is
// never stored.
func TestPayout_AttemptKeysStoredAsDigests(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	cookie, userID := loginUser(t, server, "5557300040")
	server.db.Exec("UPDATE users SET venmo_username = 'alexm' WHERE id = ?", userID)
	rebateID := seedProvenPendingRebate(t, server, userID, 400)

	_, first := payCashOut(t, server, cookie, map[string]interface{}{"idempotency_key": "202-555-0142"})
	_, second := payCashOut(t, server, cookie, map[string]interface{}{"idempotency_key": "second-attempt"})
	if payNum(second, "payout_id") != payNum(first, "payout_id") {
		t.Fatalf("second attempt: got %v, want the open payout %v", second, first)
	}
	if n := payCount(t, server, "SELECT COUNT(*) FROM payout_attempts WHERE key_digest IN ('202-555-0142', 'second-attempt')"); n != 0 {
		t.Errorf("raw keys stored: %d rows", n)
	}
	if n := payCount(t, server, "SELECT COUNT(*) FROM payout_attempts WHERE actor = ? AND key_digest = ?", userID, keyDigest("second-attempt")); n != 1 {
		t.Errorf("second attempt digest rows: got %d, want 1", n)
	}

	// The money comes back; the second attempt's key still answers with the
	// failed payout instead of requeueing it.
	payAdminAction(t, server, admin, payNum(first, "payout_id"), "failed", map[string]interface{}{"reason": "returned"})
	code, again := payCashOut(t, server, cookie, map[string]interface{}{"idempotency_key": "second-attempt"})
	if code != http.StatusOK || again["status"] != "failed" || payRebatePayoutID(t, server, rebateID).Valid {
		t.Errorf("retry of the second attempt: got %d %v; rebate requeued %v", code, again, payRebatePayoutID(t, server, rebateID).Valid)
	}
}

// Admin starts take a key too: a repeat answers with the same payout.
func TestPayout_AdminStartIsIdempotent(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557300041")
	seedProvenPendingRebate(t, server, userID, 400)
	body := map[string]interface{}{"user_id": userID, "idempotency_key": "admin-attempt-1"}

	rr := adminStartReq(server, body, []*http.Cookie{admin})
	first := parseJSON(rr)
	rr = adminStartReq(server, body, []*http.Cookie{admin})
	again := parseJSON(rr)
	if rr.Code != http.StatusOK || payNum(again, "payout_id") != payNum(first, "payout_id") || payNum(first, "payout_id") == 0 {
		t.Errorf("repeat start: got %d %v, want payout %v", rr.Code, again, first["payout_id"])
	}
	if n := payCount(t, server, "SELECT COUNT(*) FROM payouts"); n != 1 {
		t.Errorf("payouts: got %d, want 1", n)
	}
	missing := doRequest(server.handleAdminPayoutAction, "POST", "/api/admin/payouts/start",
		map[string]interface{}{"user_id": userID, "venmo_username": "testshopper"}, []*http.Cookie{admin})
	if missing.Code != http.StatusBadRequest {
		t.Errorf("start without a key: got %d, want 400", missing.Code)
	}
}
