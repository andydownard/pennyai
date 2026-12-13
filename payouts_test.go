package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

func parseJSONArray(t *testing.T, rr *httptest.ResponseRecorder) []map[string]interface{} {
	t.Helper()
	var out []map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode array: %v (%s)", err, rr.Body.String())
	}
	return out
}

// Build requirement 3 (payouts that are real): one server path assigns only
// verified, due rebates to a payout. Paid appears only after an admin records
// the transfer reference. A failed transfer returns the money once.

// ensureTestVenmo gives a seeded shopper a Venmo username when they have
// none: a payout needs somewhere to send the money.
func ensureTestVenmo(t *testing.T, server *Server, userID string) {
	t.Helper()
	if _, err := server.db.Exec("UPDATE users SET venmo_username = 'testshopper' WHERE id = ? AND venmo_username = ''", userID); err != nil {
		t.Fatalf("set venmo: %v", err)
	}
}

func savedVenmo(server *Server, userID string) string {
	var v string
	server.db.QueryRow("SELECT COALESCE(venmo_username,'') FROM users WHERE id = ?", userID).Scan(&v)
	return v
}

var payKeySeq int

// payCashOut posts a cash out as the page does: a fresh idempotency key and,
// unless the body types a username, the saved one as the confirmed
// destination. Pass "idempotency_key" or "confirm_venmo_username" to override.
func payCashOut(t *testing.T, server *Server, cookie *http.Cookie, body map[string]interface{}) (int, map[string]interface{}) {
	t.Helper()
	server.config.ShopperCashoutEnabled = true // tests of Cash out run with it open
	if body == nil {
		body = map[string]interface{}{}
	}
	if _, ok := body["idempotency_key"]; !ok {
		payKeySeq++
		body["idempotency_key"] = fmt.Sprintf("test-key-%08d", payKeySeq)
	}
	_, typed := body["venmo_username"]
	_, confirmed := body["confirm_venmo_username"]
	if !typed && !confirmed && cookie != nil {
		if sess, ok := server.sessions.GetSession(cookie.Value); ok {
			body["confirm_venmo_username"] = savedVenmo(server, sess.UserID)
		}
	}
	rr := doRequest(server.handleEarnings, "POST", "/api/earnings/cashout", body, []*http.Cookie{cookie})
	return rr.Code, parseJSON(rr)
}

// adminStartReq posts Start payout with the user's saved Venmo username as
// the one the admin saw, unless the body names one.
// It also adds a fresh idempotency_key unless the body names one, and never
// changes the caller's map (a test may post the same body twice).
func adminStartReq(server *Server, body map[string]interface{}, cookies []*http.Cookie) *httptest.ResponseRecorder {
	if body != nil {
		sent := make(map[string]interface{}, len(body)+2)
		for k, v := range body {
			sent[k] = v
		}
		if _, ok := sent["venmo_username"]; !ok {
			if uid, ok := sent["user_id"].(string); ok {
				sent["venmo_username"] = savedVenmo(server, uid)
			}
		}
		if _, ok := sent["idempotency_key"]; !ok {
			sent["idempotency_key"] = fmt.Sprintf("admin-key-%08d", atomic.AddInt64(&adminKeySeq, 1))
		}
		body = sent
	}
	return doRequest(server.handleAdminPayoutAction, "POST", "/api/admin/payouts/start", body, cookies)
}

var adminKeySeq int64

// payAdminAction posts /api/admin/payouts/{id}/{action}. For "sent" and
// "failed" it first claims the payout as the same admin, as the admin page
// does.
func payAdminAction(t *testing.T, server *Server, cookie *http.Cookie, payoutID int64, action string, body map[string]interface{}) (int, map[string]interface{}) {
	t.Helper()
	if action == "sent" || action == "failed" {
		doRequest(server.handleAdminPayoutAction, "POST", fmt.Sprintf("/api/admin/payouts/%d/claim", payoutID), map[string]interface{}{}, []*http.Cookie{cookie})
	}
	return payPost(server, cookie, payoutID, action, body)
}

// payPost posts one admin payout action with no claim first.
func payPost(server *Server, cookie *http.Cookie, payoutID int64, action string, body map[string]interface{}) (int, map[string]interface{}) {
	if body == nil {
		body = map[string]interface{}{}
	}
	rr := doRequest(server.handleAdminPayoutAction, "POST", fmt.Sprintf("/api/admin/payouts/%d/%s", payoutID, action), body, []*http.Cookie{cookie})
	return rr.Code, parseJSON(rr)
}

// loginSecondAdmin signs in another admin (a second Clerk id in the list).
func loginSecondAdmin(t *testing.T, server *Server) *http.Cookie {
	t.Helper()
	cookie, id := loginUser(t, server, "5557399999")
	if _, err := server.db.Exec("UPDATE users SET clerk_user_id = 'user_test_admin2' WHERE id = ?", id); err != nil {
		t.Fatalf("bind second admin: %v", err)
	}
	server.config.AdminClerkUserIDs = append(server.config.AdminClerkUserIDs, "user_test_admin2")
	return cookie
}

func payEarnings(t *testing.T, server *Server, cookie *http.Cookie) map[string]interface{} {
	t.Helper()
	rr := doRequest(server.handleEarnings, "GET", "/api/earnings", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("GET earnings: got %d: %s", rr.Code, rr.Body.String())
	}
	return parseJSON(rr)
}

func payRebatePayoutID(t *testing.T, server *Server, rebateID int64) sql.NullInt64 {
	t.Helper()
	var id sql.NullInt64
	if err := server.db.QueryRow("SELECT payout_id FROM swap_rebates WHERE id = ?", rebateID).Scan(&id); err != nil {
		t.Fatalf("read payout_id: %v", err)
	}
	return id
}

func payCount(t *testing.T, server *Server, query string, args ...interface{}) int {
	t.Helper()
	var n int
	if err := server.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

func payNum(body map[string]interface{}, key string) int64 {
	v, _ := body[key].(float64)
	return int64(v)
}

func TestNormalizeVenmoUsername(t *testing.T) {
	good := map[string]string{
		"alexm":             "alexm",
		"@alexm":            "alexm",
		"  @Alex-Morgan_1 ": "Alex-Morgan_1",
	}
	for in, want := range good {
		got, err := normalizeVenmoUsername(in)
		if err != nil || got != want {
			t.Errorf("normalizeVenmoUsername(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := []string{"", "@", "abc", "5551234567", "555-123-4567", "+15551234567", "(555) 123-4567",
		"alex m", "alex@x.com", "alex.m", "abcdefghijklmnopqrstuvwxyz12345", "@@alexm"}
	for _, in := range bad {
		if got, err := normalizeVenmoUsername(in); err == nil {
			t.Errorf("normalizeVenmoUsername(%q) = %q, want an error", in, got)
		}
	}
}

func TestPayout_FirstCashOutNeedsVenmoUsername(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557300001")
	a := seedProvenPendingRebate(t, server, userID, 400)
	server.db.Exec("UPDATE users SET venmo_username = '' WHERE id = ?", userID)

	code, body := payCashOut(t, server, cookie, nil)
	if code != http.StatusBadRequest || body["code"] != "venmo_required" {
		t.Fatalf("no username: got %d %v, want 400 venmo_required", code, body)
	}
	code, body = payCashOut(t, server, cookie, map[string]interface{}{"venmo_username": "5551234567"})
	if code != http.StatusBadRequest {
		t.Fatalf("phone as username: got %d %v, want 400", code, body)
	}
	if n := payCount(t, server, "SELECT COUNT(*) FROM payouts WHERE user_id = ?", userID); n != 0 {
		t.Errorf("payouts after refusals: got %d, want 0", n)
	}
	if s := reb7Status(t, server, a); s != "pending" {
		t.Errorf("rebate after refusals: got %q, want pending", s)
	}

	code, body = payCashOut(t, server, cookie, map[string]interface{}{"venmo_username": "@alexm", "expected_total_cents": 400})
	if code != http.StatusOK {
		t.Fatalf("cash out: got %d %v, want 200", code, body)
	}
	if payNum(body, "total_cents") != 400 || payNum(body, "payout_id") == 0 || body["venmo_username"] != "alexm" || body["status"] != "sending" {
		t.Errorf("cash out body: got %v", body)
	}
	var saved string
	server.db.QueryRow("SELECT venmo_username FROM users WHERE id = ?", userID).Scan(&saved)
	if saved != "alexm" {
		t.Errorf("saved username: got %q, want alexm", saved)
	}
	if s := reb7Status(t, server, a); s != "issued" {
		t.Errorf("rebate status: got %q, want issued (sending, not paid)", s)
	}
	if id := payRebatePayoutID(t, server, a); !id.Valid || id.Int64 != payNum(body, "payout_id") {
		t.Errorf("rebate payout_id: got %v, want %d", id, payNum(body, "payout_id"))
	}
}

func TestPayout_LaterCashOutUsesSavedUsername(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557300002")
	server.db.Exec("UPDATE users SET venmo_username = 'alexm' WHERE id = ?", userID)
	seedProvenPendingRebate(t, server, userID, 250)

	code, body := payCashOut(t, server, cookie, nil)
	if code != http.StatusOK || body["venmo_username"] != "alexm" || payNum(body, "total_cents") != 250 {
		t.Fatalf("cash out: got %d %v", code, body)
	}
}

func TestPayout_CashOutAssignsOnlyVerifiedDueRebates(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557300003")
	server.db.Exec("UPDATE users SET venmo_username = 'alexm' WHERE id = ?", userID)
	due := seedProvenPendingRebate(t, server, userID, 100)
	ffDue := reb7SeedRebate(t, server, userID, 300, "verified", "-31 days")
	noClaim := reb7SeedRebate(t, server, userID, 150, "pending", "")
	inHold := reb7SeedRebate(t, server, userID, 160, "pending", "")
	seedPayoutClaim(t, server, inHold, "verified", "+29 days", "")
	ffHold := reb7SeedRebate(t, server, userID, 170, "verified", "-2 days")
	noReceipt := reb7SeedRebate(t, server, userID, 180, "pending_purchase", "")

	code, body := payCashOut(t, server, cookie, nil)
	if code != http.StatusOK || payNum(body, "total_cents") != 400 {
		t.Fatalf("cash out: got %d %v, want 200 with 400 cents", code, body)
	}
	for _, id := range []int64{due, ffDue} {
		if !payRebatePayoutID(t, server, id).Valid {
			t.Errorf("due rebate %d not assigned", id)
		}
	}
	for _, id := range []int64{noClaim, inHold, ffHold, noReceipt} {
		if payRebatePayoutID(t, server, id).Valid {
			t.Errorf("rebate %d assigned before it was verified and due", id)
		}
	}
}

func TestPayout_CashOutTwiceReturnsSamePayout(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557300004")
	server.db.Exec("UPDATE users SET venmo_username = 'alexm' WHERE id = ?", userID)
	seedProvenPendingRebate(t, server, userID, 100)

	_, first := payCashOut(t, server, cookie, map[string]interface{}{"expected_total_cents": 100})
	code, second := payCashOut(t, server, cookie, map[string]interface{}{"expected_total_cents": 100})
	if code != http.StatusOK || payNum(second, "payout_id") != payNum(first, "payout_id") {
		t.Errorf("second cash out: got %d %v, want 200 with payout %v", code, second, first["payout_id"])
	}
	if n := payCount(t, server, "SELECT COUNT(*) FROM payouts WHERE user_id = ?", userID); n != 1 {
		t.Errorf("payouts: got %d, want 1", n)
	}
}

func TestPayout_CashOutWithNothingDue(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557300005")
	server.db.Exec("UPDATE users SET venmo_username = 'alexm' WHERE id = ?", userID)
	reb7SeedRebate(t, server, userID, 150, "pending", "")

	code, body := payCashOut(t, server, cookie, nil)
	if code != http.StatusConflict {
		t.Errorf("cash out: got %d %v, want 409", code, body)
	}
	if n := payCount(t, server, "SELECT COUNT(*) FROM payouts"); n != 0 {
		t.Errorf("payouts: got %d, want 0", n)
	}
}

func TestPayout_UsernameSavedEvenWithNothingDue(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557300021")

	code, body := payCashOut(t, server, cookie, map[string]interface{}{"venmo_username": "alexm"})
	if code != http.StatusConflict {
		t.Errorf("cash out: got %d %v, want 409", code, body)
	}
	var saved string
	server.db.QueryRow("SELECT venmo_username FROM users WHERE id = ?", userID).Scan(&saved)
	if saved != "alexm" {
		t.Errorf("saved username: got %q, want alexm", saved)
	}
}

func TestPayout_CashOutRejectsChangedTotal(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557300006")
	server.db.Exec("UPDATE users SET venmo_username = 'alexm' WHERE id = ?", userID)
	a := seedProvenPendingRebate(t, server, userID, 100)

	code, _ := payCashOut(t, server, cookie, map[string]interface{}{"expected_total_cents": 999})
	if code != http.StatusConflict {
		t.Errorf("cash out: got %d, want 409", code)
	}
	if payRebatePayoutID(t, server, a).Valid {
		t.Error("rebate assigned despite the changed total")
	}
}

func TestPayout_CashOutNeedsSession(t *testing.T) {
	server := newTestServer(t)
	rr := doRequest(server.handleEarnings, "POST", "/api/earnings/cashout", map[string]interface{}{}, nil)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("no session: got %d, want 401", rr.Code)
	}
}

func TestPayout_CashOutIsRateLimited(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5557300007")
	var last int
	for i := 0; i <= cashOutMax; i++ {
		last, _ = payCashOut(t, server, cookie, nil)
	}
	if last != http.StatusTooManyRequests {
		t.Errorf("request %d: got %d, want 429", cashOutMax+1, last)
	}
}

// The shopper's cash out and the admin's payout race for the same rebates:
// each rebate lands in exactly one payout and no empty payout is written.
func TestPayout_ConcurrentAssignNeverDoubleAssigns(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	cookie, userID := loginUser(t, server, "5557300008")
	server.db.Exec("UPDATE users SET venmo_username = 'alexm' WHERE id = ?", userID)
	var ids []int64
	for i := 0; i < 5; i++ {
		ids = append(ids, seedProvenPendingRebate(t, server, userID, 100+i))
	}

	server.config.ShopperCashoutEnabled = true
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				doRequest(server.handleEarnings, "POST", "/api/earnings/cashout", map[string]interface{}{"idempotency_key": fmt.Sprintf("race-key-%04d", i), "confirm_venmo_username": "alexm"}, []*http.Cookie{cookie})
			} else {
				adminStartReq(server, map[string]interface{}{"user_id": userID}, []*http.Cookie{admin})
			}
		}(i)
	}
	wg.Wait()

	if n := payCount(t, server, "SELECT COUNT(*) FROM payouts WHERE user_id = ?", userID); n != 1 {
		t.Errorf("payouts: got %d, want 1", n)
	}
	if n := payCount(t, server, "SELECT COUNT(DISTINCT payout_id) FROM swap_rebates WHERE user_id = ? AND payout_id IS NOT NULL", userID); n != 1 {
		t.Errorf("distinct payout ids on rebates: got %d, want 1", n)
	}
	var sum int
	server.db.QueryRow("SELECT amount_cents FROM payouts WHERE user_id = ?", userID).Scan(&sum)
	if sum != 510 {
		t.Errorf("payout amount: got %d, want 510", sum)
	}
	for _, id := range ids {
		if !payRebatePayoutID(t, server, id).Valid {
			t.Errorf("rebate %d not assigned", id)
		}
	}
}

func TestPayout_AdminPostCreatesPayout(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557300009")
	a := seedProvenPendingRebate(t, server, userID, 100)

	code, body := reb8Post(t, server, admin, map[string]interface{}{"user_id": userID, "rebate_ids": []int64{a}, "expected_total_cents": 100})
	if code != http.StatusOK || payNum(body, "payout_id") == 0 {
		t.Fatalf("POST: got %d %v, want 200 with payout_id", code, body)
	}
	if id := payRebatePayoutID(t, server, a); !id.Valid || id.Int64 != payNum(body, "payout_id") {
		t.Errorf("rebate payout_id: got %v, want %v", id, body["payout_id"])
	}
	var status string
	server.db.QueryRow("SELECT status FROM payouts WHERE id = ?", payNum(body, "payout_id")).Scan(&status)
	if status != "sending" {
		t.Errorf("payout status: got %q, want sending", status)
	}
}

func payStartPayout(t *testing.T, server *Server, cookie *http.Cookie, userID string, cents int) (int64, int64) {
	t.Helper()
	server.db.Exec("UPDATE users SET venmo_username = 'alexm' WHERE id = ?", userID)
	rebateID := seedProvenPendingRebate(t, server, userID, cents)
	code, body := payCashOut(t, server, cookie, nil)
	if code != http.StatusOK {
		t.Fatalf("cash out: got %d %v", code, body)
	}
	return payNum(body, "payout_id"), rebateID
}

func TestPayout_MarkSentMakesRebatesPaid(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	cookie, userID := loginUser(t, server, "5557300010")
	payoutID, rebateID := payStartPayout(t, server, cookie, userID, 400)

	if e := payEarnings(t, server, cookie); payNum(e, "paid_cents") != 0 || payNum(e, "sending_cents") != 400 {
		t.Errorf("while sending: paid %v sending %v, want 0 and 400", e["paid_cents"], e["sending_cents"])
	}

	code, body := payAdminAction(t, server, admin, payoutID, "sent", map[string]interface{}{})
	if code != http.StatusBadRequest {
		t.Errorf("sent without transfer_ref: got %d %v, want 400", code, body)
	}
	code, body = payAdminAction(t, server, admin, payoutID, "sent", map[string]interface{}{"transfer_ref": "3141592653589793238"})
	if code != http.StatusOK {
		t.Fatalf("sent: got %d %v", code, body)
	}
	if s := reb7Status(t, server, rebateID); s != "paid" {
		t.Errorf("rebate status: got %q, want paid", s)
	}
	var status, ref string
	server.db.QueryRow("SELECT status, transfer_ref FROM payouts WHERE id = ?", payoutID).Scan(&status, &ref)
	if status != "paid" || ref != "3141592653589793238" {
		t.Errorf("payout: got %q %q, want paid 3141592653", status, ref)
	}
	if e := payEarnings(t, server, cookie); payNum(e, "paid_cents") != 400 || payNum(e, "sending_cents") != 0 || payNum(e, "available_cents") != 0 {
		t.Errorf("after sent: %v", e)
	}

	// Repeat with the same reference is a no-op; failing a paid payout is refused.
	if code, body = payAdminAction(t, server, admin, payoutID, "sent", map[string]interface{}{"transfer_ref": "3141592653589793238"}); code != http.StatusOK {
		t.Errorf("repeat sent: got %d %v, want 200", code, body)
	}
	if code, body = payAdminAction(t, server, admin, payoutID, "sent", map[string]interface{}{"transfer_ref": "1000000000000000002"}); code != http.StatusConflict {
		t.Errorf("sent with another ref: got %d %v, want 409", code, body)
	}
	if code, body = payAdminAction(t, server, admin, payoutID, "failed", map[string]interface{}{"reason": "other"}); code != http.StatusConflict {
		t.Errorf("fail after paid: got %d %v, want 409", code, body)
	}
	if s := reb7Status(t, server, rebateID); s != "paid" {
		t.Errorf("rebate after refused fail: got %q, want paid", s)
	}
}

func TestPayout_TransferRefUsedOnce(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	c1, u1 := loginUser(t, server, "5557300011")
	c2, u2 := loginUser(t, server, "5557300012")
	p1, _ := payStartPayout(t, server, c1, u1, 100)
	p2, r2 := payStartPayout(t, server, c2, u2, 200)

	if code, body := payAdminAction(t, server, admin, p1, "sent", map[string]interface{}{"transfer_ref": "1000000000000000001"}); code != http.StatusOK {
		t.Fatalf("sent p1: got %d %v", code, body)
	}
	if code, body := payAdminAction(t, server, admin, p2, "sent", map[string]interface{}{"transfer_ref": "1000000000000000001"}); code != http.StatusConflict {
		t.Errorf("sent p2 with p1's ref: got %d %v, want 409", code, body)
	}
	if s := reb7Status(t, server, r2); s != "issued" {
		t.Errorf("p2 rebate: got %q, want issued", s)
	}
}

func TestPayout_FailedReturnsMoneyOnce(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	cookie, userID := loginUser(t, server, "5557300013")
	payoutID, rebateID := payStartPayout(t, server, cookie, userID, 400)
	ffID := reb7SeedRebate(t, server, userID, 300, "verified", "-31 days")
	// The fully_free rebate joins a second payout so both kinds are restored.
	_, second := payCashOut(t, server, cookie, nil)
	secondID := payNum(second, "payout_id")
	if secondID == 0 || secondID == payoutID {
		t.Fatalf("second payout: got %v", second)
	}

	for i := 0; i < 2; i++ {
		code, body := payAdminAction(t, server, admin, payoutID, "failed", map[string]interface{}{"reason": "username_not_found"})
		if code != http.StatusOK {
			t.Fatalf("failed #%d: got %d %v", i+1, code, body)
		}
		if code, body = payAdminAction(t, server, admin, secondID, "failed", map[string]interface{}{"reason": "other"}); code != http.StatusOK {
			t.Fatalf("failed second #%d: got %d %v", i+1, code, body)
		}
	}
	if s := reb7Status(t, server, rebateID); s != "pending" {
		t.Errorf("rebate status: got %q, want pending", s)
	}
	if s := reb7Status(t, server, ffID); s != "verified" {
		t.Errorf("fully_free rebate status: got %q, want verified", s)
	}
	if payRebatePayoutID(t, server, rebateID).Valid {
		t.Error("rebate still points at the failed payout")
	}
	e := payEarnings(t, server, cookie)
	if payNum(e, "available_cents") != 700 || payNum(e, "sending_cents") != 0 || payNum(e, "paid_cents") != 0 {
		t.Errorf("after failure: available %v sending %v paid %v, want 700/0/0", e["available_cents"], e["sending_cents"], e["paid_cents"])
	}
	if code, body := payAdminAction(t, server, admin, payoutID, "sent", map[string]interface{}{"transfer_ref": "1000000000000000004"}); code != http.StatusConflict {
		t.Errorf("sent after failed: got %d %v, want 409", code, body)
	}

	// The money is available again: a new cash out takes it in a new payout.
	code, body := payCashOut(t, server, cookie, map[string]interface{}{"venmo_username": "alex-morgan", "expected_total_cents": 700})
	if code != http.StatusOK || payNum(body, "payout_id") == payoutID || body["venmo_username"] != "alex-morgan" {
		t.Errorf("cash out after failure: got %d %v", code, body)
	}
}

func TestPayout_AdminActionsNeedAdmin(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557300014")
	payoutID, rebateID := payStartPayout(t, server, cookie, userID, 100)

	if code, _ := payAdminAction(t, server, cookie, payoutID, "sent", map[string]interface{}{"transfer_ref": "1000000000000000005"}); code != http.StatusForbidden {
		t.Errorf("shopper marks sent: got %d, want 403", code)
	}
	if code, _ := payAdminAction(t, server, cookie, payoutID, "failed", map[string]interface{}{"reason": "other"}); code != http.StatusForbidden {
		t.Errorf("shopper marks failed: got %d, want 403", code)
	}
	if s := reb7Status(t, server, rebateID); s != "issued" {
		t.Errorf("rebate: got %q, want issued", s)
	}
	admin := loginAdmin(t, server)
	if code, _ := payAdminAction(t, server, admin, 999999, "sent", map[string]interface{}{"transfer_ref": "1000000000000000005"}); code != http.StatusNotFound {
		t.Errorf("unknown payout: got %d, want 404", code)
	}
}

func TestPayout_AdminListsOpenPayouts(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	cookie, userID := loginUser(t, server, "5557300015")
	payoutID, _ := payStartPayout(t, server, cookie, userID, 400)

	rr := doRequest(server.handleAdminPayoutAction, "GET", "/api/admin/payouts/open", nil, []*http.Cookie{admin})
	if rr.Code != http.StatusOK {
		t.Fatalf("GET open: got %d %s", rr.Code, rr.Body.String())
	}
	list := parseJSONArray(t, rr)
	if len(list) != 1 || int64(list[0]["id"].(float64)) != payoutID || list[0]["venmo_username"] != "alexm" || list[0]["amount_cents"].(float64) != 400 {
		t.Errorf("open payouts: got %v", list)
	}
	rr = doRequest(server.handleAdminPayoutAction, "GET", "/api/admin/payouts/open", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusForbidden {
		t.Errorf("shopper GET open: got %d, want 403", rr.Code)
	}
}

func TestPayout_EarningsStatesAndTotals(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557300016")
	needs := reb7SeedRebate(t, server, userID, 100, "pending", "")
	checked := reb7SeedRebate(t, server, userID, 200, "pending", "")
	seedPayoutClaim(t, server, checked, "verified", "+10 days", "")
	ffChecked := reb7SeedRebate(t, server, userID, 300, "verified", "-2 days")
	avail := seedProvenPendingRebate(t, server, userID, 400)
	paid := reb7SeedRebate(t, server, userID, 500, "paid", "")

	e := payEarnings(t, server, cookie)
	if payNum(e, "available_cents") != 400 || payNum(e, "coming_cents") != 600 || payNum(e, "paid_cents") != 500 || payNum(e, "sending_cents") != 0 {
		t.Errorf("totals: available %v coming %v paid %v sending %v, want 400/600/500/0",
			e["available_cents"], e["coming_cents"], e["paid_cents"], e["sending_cents"])
	}
	if payNum(e, "pending_cents") != 600 {
		t.Errorf("pending_cents: got %v, want 600 (same as coming)", e["pending_cents"])
	}
	want := map[int64]string{needs: "needs_receipt", checked: "checked", ffChecked: "checked", avail: "available", paid: "paid"}
	txs, _ := e["transactions"].([]interface{})
	for _, raw := range txs {
		tx := raw.(map[string]interface{})
		id := int64(tx["id"].(float64))
		if tx["state"] != want[id] {
			t.Errorf("rebate %d state: got %v, want %s", id, tx["state"], want[id])
		}
		if want[id] == "checked" && tx["available_on"] == "" {
			t.Errorf("rebate %d: checked row has no available_on date", id)
		}
	}
	if e["venmo_username"] != "testshopper" {
		t.Errorf("venmo_username: got %v, want testshopper", e["venmo_username"])
	}
}

// Row 46: an issued (sending) rebate is not counted as paid anywhere.
func TestPayout_IssuedIsNotPaid(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557300017")
	reb7SeedRebate(t, server, userID, 250, "issued", "")

	e := payEarnings(t, server, cookie)
	if payNum(e, "paid_cents") != 0 || payNum(e, "sending_cents") != 250 {
		t.Errorf("earnings: paid %v sending %v, want 0 and 250", e["paid_cents"], e["sending_cents"])
	}
	rr := doRequest(server.handleRebates, "GET", "/api/rebates", nil, []*http.Cookie{cookie})
	if body := parseJSON(rr); body["paid_cents"] != float64(0) {
		t.Errorf("/api/rebates paid_cents: got %v, want 0", body["paid_cents"])
	}
}

// payLedger makes the rebate's deal brand-owned and writes the brand ledger
// rows for its acceptance (lane/money-ledger): a rebate_hold when hold is
// true, and a rebate_paid (paidShort cents less than the rebate) when paid
// is true.
func payLedger(t *testing.T, server *Server, rebateID int64, hold, paid bool, paidShort int) {
	t.Helper()
	var brandID int64
	if err := server.db.QueryRow(`INSERT INTO brand_users (email, password_hash, company_name)
		VALUES (?, 'x', 'Acme') RETURNING id`, fmt.Sprintf("brand%d@example.com", rebateID)).Scan(&brandID); err != nil {
		t.Fatalf("insert brand: %v", err)
	}
	var dealID, eventID int64
	server.db.QueryRow("SELECT deal_id, swap_event_id FROM swap_rebates WHERE id = ?", rebateID).Scan(&dealID, &eventID)
	if _, err := server.db.Exec("UPDATE brand_deals SET brand_user_id = ? WHERE id = ?", brandID, dealID); err != nil {
		t.Fatalf("own deal: %v", err)
	}
	var amount int
	server.db.QueryRow("SELECT amount_cents FROM swap_rebates WHERE id = ?", rebateID).Scan(&amount)
	for _, row := range []struct {
		on    bool
		typ   string
		cents int
	}{{hold, "rebate_hold", amount}, {paid, "rebate_paid", amount - paidShort}} {
		if !row.on {
			continue
		}
		// A rebate_paid row is collected (funded_at set), as the ledger marks it
		// once a deposit covers it; payOwed undoes that.
		if _, err := server.db.Exec(`INSERT INTO brand_transactions (brand_user_id, type, amount_cents, swap_event_id, funded_at)
			VALUES (?, ?, ?, ?, CASE WHEN ? = 'rebate_paid' THEN NOW() END)`, brandID, row.typ, row.cents, eventID, row.typ); err != nil {
			t.Fatalf("insert %s: %v", row.typ, err)
		}
	}
}

// payOwed marks the rebate's rebate_paid as owed by the brand, not yet
// collected from its deposits (funded_at NULL).
func payOwed(t *testing.T, server *Server, rebateID int64) {
	t.Helper()
	if _, err := server.db.Exec(`UPDATE brand_transactions SET funded_at = NULL WHERE type = 'rebate_paid'
		AND swap_event_id = (SELECT swap_event_id FROM swap_rebates WHERE id = ?)`, rebateID); err != nil {
		t.Fatalf("owed: %v", err)
	}
}

// grandfather marks a rebate as accepted before the ledger (the old rules).
func grandfather(t *testing.T, server *Server, rebateID int64) {
	t.Helper()
	if _, err := server.db.Exec("UPDATE swap_rebates SET ledger_required = FALSE WHERE id = ?", rebateID); err != nil {
		t.Fatalf("grandfather: %v", err)
	}
}

// Every new brand rebate needs the ledger's rebate_paid covering it in full.
// Rebates accepted before the ledger (grandfathered, no hold) keep the old
// rules; house deals move no brand money and are not gated.
func TestPayout_BrandRebateNeedsFullLedgerPayment(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5557300022")
	server.db.Exec("UPDATE users SET venmo_username = 'alexm' WHERE id = ?", userID)
	newUnfunded := seedProvenPendingRebate(t, server, userID, 100)
	payLedger(t, server, newUnfunded, false, false, 0)
	newHeldUnpaid := seedProvenPendingRebate(t, server, userID, 110)
	payLedger(t, server, newHeldUnpaid, true, false, 0)
	newUnderpaid := seedProvenPendingRebate(t, server, userID, 120)
	payLedger(t, server, newUnderpaid, true, true, 1)
	newPaid := seedProvenPendingRebate(t, server, userID, 200)
	payLedger(t, server, newPaid, true, true, 0)
	newOwed := seedProvenPendingRebate(t, server, userID, 140)
	payLedger(t, server, newOwed, true, true, 0)
	payOwed(t, server, newOwed)
	oldNoHold := seedProvenPendingRebate(t, server, userID, 300)
	payLedger(t, server, oldNoHold, false, false, 0)
	grandfather(t, server, oldNoHold)
	oldHeldUnpaid := seedProvenPendingRebate(t, server, userID, 130)
	payLedger(t, server, oldHeldUnpaid, true, false, 0)
	grandfather(t, server, oldHeldUnpaid)
	house := reb7SeedRebate(t, server, userID, 400, "verified", "-31 days")

	if e := payEarnings(t, server, cookie); payNum(e, "available_cents") != 900 {
		t.Errorf("available: got %v, want 900", e["available_cents"])
	}
	code, body := payCashOut(t, server, cookie, nil)
	if code != http.StatusOK || payNum(body, "total_cents") != 900 {
		t.Fatalf("cash out: got %d %v, want 900 cents", code, body)
	}
	for _, id := range []int64{newUnfunded, newHeldUnpaid, newUnderpaid, newOwed, oldHeldUnpaid} {
		if payRebatePayoutID(t, server, id).Valid {
			t.Errorf("rebate %d the brand has not fully paid was assigned to a payout", id)
		}
	}
	for _, id := range []int64{newPaid, oldNoHold, house} {
		if !payRebatePayoutID(t, server, id).Valid {
			t.Errorf("rebate %d was not assigned", id)
		}
	}
}

// Rows that exist when ledger_required is added are grandfathered (FALSE);
// rows written later need the ledger (TRUE). Booting again changes neither.
func TestPayout_LedgerRequiredDefaultsForNewRowsOnly(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "5557300023")
	old := reb7SeedRebate(t, server, userID, 100, "pending", "")
	grandfather(t, server, old)
	for i := 0; i < 2; i++ {
		if err := initDB(server.db.DB); err != nil {
			t.Fatalf("initDB #%d: %v", i+1, err)
		}
	}
	fresh := reb7SeedRebate(t, server, userID, 100, "pending", "")
	var oldReq, freshReq bool
	server.db.QueryRow("SELECT ledger_required FROM swap_rebates WHERE id = ?", old).Scan(&oldReq)
	server.db.QueryRow("SELECT ledger_required FROM swap_rebates WHERE id = ?", fresh).Scan(&freshReq)
	if oldReq || !freshReq {
		t.Errorf("ledger_required: old %v, new %v; want false, true", oldReq, freshReq)
	}
}

// Legacy 'issued' rows (old Mark Paid, no payout) are left alone at boot and
// listed for reconciliation with grandfathered 'verified' rows.
func TestPayout_LegacyReport(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557300024")
	legacy := reb7SeedRebate(t, server, userID, 250, "issued", "")
	oldVerified := reb7SeedRebate(t, server, userID, 300, "verified", "-40 days")
	grandfather(t, server, oldVerified)
	reb7SeedRebate(t, server, userID, 350, "verified", "-40 days") // new: the ledger checks it
	cookie, other := loginUser(t, server, "5557300037")
	payStartPayout(t, server, cookie, other, 100) // issued with a payout: not legacy

	if err := initDB(server.db.DB); err != nil {
		t.Fatalf("initDB: %v", err)
	}
	if s := reb7Status(t, server, legacy); s != "issued" {
		t.Errorf("legacy row after boot: got %q, want issued (no assumption it was paid)", s)
	}
	rr := doRequest(server.handleAdminPayoutAction, "GET", "/api/admin/payouts/legacy", nil, []*http.Cookie{admin})
	if rr.Code != http.StatusOK {
		t.Fatalf("GET legacy: got %d %s", rr.Code, rr.Body.String())
	}
	var report map[string][]map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &report); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(report["issued"]) != 1 || int64(report["issued"][0]["id"].(float64)) != legacy {
		t.Errorf("issued: got %v, want only %d", report["issued"], legacy)
	}
	if len(report["verified"]) != 1 || int64(report["verified"][0]["id"].(float64)) != oldVerified {
		t.Errorf("verified: got %v, want only %d", report["verified"], oldVerified)
	}
	if rr := doRequest(server.handleAdminPayoutAction, "GET", "/api/admin/payouts/legacy", nil, []*http.Cookie{cookie}); rr.Code != http.StatusForbidden {
		t.Errorf("shopper GET legacy: got %d, want 403", rr.Code)
	}
}

// Fixing the Venmo username redirects a sending payout no admin has claimed;
// a claimed payout keeps the recipient its admin was shown.
func TestPayout_UsernameFixUpdatesOnlyUnclaimedPayout(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	cookie, userID := loginUser(t, server, "5557300025")
	payoutID, _ := payStartPayout(t, server, cookie, userID, 400)

	code, body := payCashOut(t, server, cookie, map[string]interface{}{"venmo_username": "alex-morgan"})
	if code != http.StatusOK || payNum(body, "payout_id") != payoutID || body["venmo_username"] != "alex-morgan" {
		t.Errorf("fix: got %d %v, want the same payout to @alex-morgan", code, body)
	}
	code, claim := payPost(server, admin, payoutID, "claim", nil)
	if code != http.StatusOK || claim["venmo_username"] != "alex-morgan" || claim["amount_cents"].(float64) != 400 {
		t.Fatalf("claim: got %d %v, want the recipient @alex-morgan and 400", code, claim)
	}
	payCashOut(t, server, cookie, map[string]interface{}{"venmo_username": "alex-other"})
	var to string
	server.db.QueryRow("SELECT venmo_username FROM payouts WHERE id = ?", payoutID).Scan(&to)
	if to != "alex-morgan" {
		t.Errorf("claimed payout recipient: got %q, want alex-morgan (frozen at claim)", to)
	}
}

// The admin cannot start a payout for a shopper with nowhere to send it.
func TestPayout_AdminRefusedWithoutVenmo(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557300026")
	a := seedProvenPendingRebate(t, server, userID, 100)
	server.db.Exec("UPDATE users SET venmo_username = '' WHERE id = ?", userID)

	code, body := reb8Post(t, server, admin, map[string]interface{}{"user_id": userID})
	if code != http.StatusConflict {
		t.Errorf("POST: got %d %v, want 409", code, body)
	}
	if payRebatePayoutID(t, server, a).Valid || reb7Status(t, server, a) != "pending" {
		t.Error("rebate changed despite the refusal")
	}
	if n := payCount(t, server, "SELECT COUNT(*) FROM payouts"); n != 0 {
		t.Errorf("payouts: got %d, want 0", n)
	}
}

// A transfer id stored twice is a unique violation, which markPayoutSent
// answers with 409 (a concurrent Mark sent can reach the UPDATE).
func TestPayout_TransferRefUniqueViolationDetected(t *testing.T) {
	server := newTestServer(t)
	c1, u1 := loginUser(t, server, "5557300027")
	c2, u2 := loginUser(t, server, "5557300028")
	p1, _ := payStartPayout(t, server, c1, u1, 100)
	p2, _ := payStartPayout(t, server, c2, u2, 100)
	if _, err := server.db.Exec("UPDATE payouts SET transfer_ref = 'dup' WHERE id = ?", p1); err != nil {
		t.Fatalf("first ref: %v", err)
	}
	_, err := server.db.Exec("UPDATE payouts SET transfer_ref = 'dup' WHERE id = ?", p2)
	if !isUniqueViolation(err) {
		t.Errorf("duplicate ref: got %v, want a unique violation", err)
	}
	if isUniqueViolation(nil) || isUniqueViolation(fmt.Errorf("other")) {
		t.Error("isUniqueViolation is true for a non-violation")
	}
}

func TestPayout_PennyCelebratesOnceAfterConfirm(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	cookie, userID := loginUser(t, server, "5557300018")
	payoutID, _ := payStartPayout(t, server, cookie, userID, 400)

	if e := payEarnings(t, server, cookie); e["celebrate"] != nil {
		t.Errorf("celebrate while sending: got %v, want none", e["celebrate"])
	}
	payAdminAction(t, server, admin, payoutID, "sent", map[string]interface{}{"transfer_ref": "1000000000000000003"})
	e := payEarnings(t, server, cookie)
	c, _ := e["celebrate"].(map[string]interface{})
	if c == nil || int64(c["payout_id"].(float64)) != payoutID || c["amount_cents"].(float64) != 400 {
		t.Fatalf("celebrate after confirm: got %v", e["celebrate"])
	}

	// Another shopper cannot mark it seen.
	other, _ := loginUser(t, server, "5557300019")
	path := fmt.Sprintf("/api/earnings/payouts/%d/seen", payoutID)
	if rr := doRequest(server.handleEarnings, "POST", path, nil, []*http.Cookie{other}); rr.Code != http.StatusNotFound {
		t.Errorf("other user seen: got %d, want 404", rr.Code)
	}
	for i := 0; i < 2; i++ {
		if rr := doRequest(server.handleEarnings, "POST", path, nil, []*http.Cookie{cookie}); rr.Code != http.StatusOK {
			t.Errorf("seen #%d: got %d %s", i+1, rr.Code, rr.Body.String())
		}
	}
	if e := payEarnings(t, server, cookie); e["celebrate"] != nil {
		t.Errorf("celebrate after seen: got %v, want none", e["celebrate"])
	}
}

func TestPayout_FailedPayoutShownToShopper(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	cookie, userID := loginUser(t, server, "5557300020")
	payoutID, _ := payStartPayout(t, server, cookie, userID, 400)
	payAdminAction(t, server, admin, payoutID, "failed", map[string]interface{}{"reason": "username_not_found"})

	e := payEarnings(t, server, cookie)
	last, _ := e["last_payout"].(map[string]interface{})
	if last == nil || last["status"] != "failed" || last["venmo_username"] != "alexm" || last["amount_cents"].(float64) != 400 {
		t.Errorf("last_payout: got %v", e["last_payout"])
	}
}

// The ledger's money guard covers the payout routes too: with a money index
// missing, Start payout and Cash out answer 503 and move nothing.
func TestPayout_MoneyGuardCoversPayoutRoutes(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	cookie, userID := loginUser(t, server, "5557300057")
	a := seedProvenPendingRebate(t, server, userID, 100)
	server.moneyIndexesMissing = []string{"idx_brand_transactions_event_type"}
	if rr := adminStartReq(server, map[string]interface{}{"user_id": userID}, []*http.Cookie{admin}); rr.Code != http.StatusServiceUnavailable {
		t.Errorf("start: got %d, want 503", rr.Code)
	}
	if code, _ := payCashOut(t, server, cookie, nil); code != http.StatusServiceUnavailable {
		t.Errorf("cash out: got %d, want 503", code)
	}
	if payRebatePayoutID(t, server, a).Valid {
		t.Error("a payout moved money with a missing index")
	}
}
