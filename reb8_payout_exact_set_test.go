package main

import (
	"database/sql"
	"net/http"
	"testing"
)

// REB-8: admin 'Mark Paid' issues exactly the rebates the admin saw, in one
// transaction, and records which admin issued them and when.

func reb8Post(t *testing.T, server *Server, cookie *http.Cookie, body map[string]interface{}) (int, map[string]interface{}) {
	t.Helper()
	rr := doRequest(server.handleAdminPayouts, "POST", "/api/admin/payouts", body, []*http.Cookie{cookie})
	return rr.Code, parseJSON(rr)
}

func reb8Amount(t *testing.T, server *Server, rebateID int64) int {
	t.Helper()
	var amount int
	if err := server.db.QueryRow("SELECT amount_cents FROM swap_rebates WHERE id = ?", rebateID).Scan(&amount); err != nil {
		t.Fatalf("read amount: %v", err)
	}
	return amount
}

func TestREB8_GetReturnsRebateIDs(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557080001")
	a := seedProvenPendingRebate(t, server, userID, 100)
	b := seedProvenPendingRebate(t, server, userID, 250)

	payouts := reb7GetPayouts(t, server, admin)
	if len(payouts) != 1 {
		t.Fatalf("payout entries: got %d, want 1", len(payouts))
	}
	for _, k := range []string{"user_id", "name", "email", "total_cents", "swap_count", "oldest_swap", "rebate_ids"} {
		if _, ok := payouts[0][k]; !ok {
			t.Errorf("payout entry missing key %q", k)
		}
	}
	ids, _ := payouts[0]["rebate_ids"].([]interface{})
	if len(ids) != 2 || ids[0].(float64) != float64(a) || ids[1].(float64) != float64(b) {
		t.Errorf("rebate_ids: got %v, want [%d %d]", payouts[0]["rebate_ids"], a, b)
	}
	if payouts[0]["total_cents"].(float64) != 350 {
		t.Errorf("total_cents: got %v, want 350", payouts[0]["total_cents"])
	}
}

func TestREB8_PostIssuesOnlyListedIDs(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557080002")
	a := seedProvenPendingRebate(t, server, userID, 100)
	b := seedProvenPendingRebate(t, server, userID, 250)

	code, body := reb8Post(t, server, admin, map[string]interface{}{"user_id": userID, "rebate_ids": []int64{a}})
	if code != http.StatusOK {
		t.Fatalf("POST: got %d (%v), want 200", code, body)
	}
	if body["updated"].(float64) != 1 {
		t.Errorf("updated: got %v, want 1", body["updated"])
	}
	if body["total_cents"] == nil || body["total_cents"].(float64) != 100 {
		t.Errorf("total_cents: got %v, want 100", body["total_cents"])
	}
	if s := reb7Status(t, server, a); s != "issued" {
		t.Errorf("listed rebate: got %q, want issued", s)
	}
	if s := reb7Status(t, server, b); s != "pending" {
		t.Errorf("unlisted rebate: got %q, want pending", s)
	}
}

func TestREB8_PostRejectsWhenTotalChanged(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557080003")
	a := seedProvenPendingRebate(t, server, userID, 100)

	code, body := reb8Post(t, server, admin, map[string]interface{}{
		"user_id": userID, "rebate_ids": []int64{a}, "expected_total_cents": reb8Amount(t, server, a) + 1,
	})
	if code != http.StatusConflict {
		t.Errorf("POST: got %d (%v), want 409", code, body)
	}
	if s := reb7Status(t, server, a); s != "pending" {
		t.Errorf("status: got %q, want pending", s)
	}
}

func TestREB8_PostRejectsIDsOfAnotherUser(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, user1 := loginUser(t, server, "5557080004")
	_, user2 := loginUser(t, server, "5557080014")
	own := seedProvenPendingRebate(t, server, user1, 100)
	theirs := seedProvenPendingRebate(t, server, user2, 200)

	code, body := reb8Post(t, server, admin, map[string]interface{}{"user_id": user1, "rebate_ids": []int64{theirs}})
	if code != http.StatusConflict {
		t.Errorf("POST: got %d (%v), want 409", code, body)
	}
	code, body = reb8Post(t, server, admin, map[string]interface{}{"user_id": user1, "rebate_ids": []int64{own, theirs}})
	if code != http.StatusConflict {
		t.Errorf("POST mixed: got %d (%v), want 409", code, body)
	}
	if s := reb7Status(t, server, own); s != "pending" {
		t.Errorf("user-1 rebate: got %q, want pending", s)
	}
	if s := reb7Status(t, server, theirs); s != "pending" {
		t.Errorf("user-2 rebate: got %q, want pending", s)
	}
}

func TestREB8_PostTwiceIssuesOnce(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557080005")
	a := seedProvenPendingRebate(t, server, userID, 100)
	req := map[string]interface{}{"user_id": userID, "rebate_ids": []int64{a}, "expected_total_cents": 100}

	if code, body := reb8Post(t, server, admin, req); code != http.StatusOK {
		t.Fatalf("first POST: got %d (%v), want 200", code, body)
	}
	var first sql.NullString
	server.db.QueryRow("SELECT CAST(issued_at AS TEXT) FROM swap_rebates WHERE id = ?", a).Scan(&first)
	if code, body := reb8Post(t, server, admin, req); code != http.StatusConflict {
		t.Errorf("second POST: got %d (%v), want 409", code, body)
	}
	var second sql.NullString
	server.db.QueryRow("SELECT CAST(issued_at AS TEXT) FROM swap_rebates WHERE id = ?", a).Scan(&second)
	if !first.Valid || first != second {
		t.Errorf("issued_at: first %v, second %v; want set and unchanged", first, second)
	}
	if n := reb4Count(t, server, "SELECT COUNT(*) FROM swap_rebates WHERE user_id = ?", userID); n != 1 {
		t.Errorf("rebate rows: got %d, want 1", n)
	}
}

func TestREB8_PostRecordsAuditTrail(t *testing.T) {
	server := newTestServer(t)
	admin, adminID := loginUser(t, server, testAdminPhone)
	_, userID := loginUser(t, server, "5557080006")
	a := seedProvenPendingRebate(t, server, userID, 100)

	if code, body := reb8Post(t, server, admin, map[string]interface{}{"user_id": userID, "rebate_ids": []int64{a}}); code != http.StatusOK {
		t.Fatalf("POST: got %d (%v), want 200", code, body)
	}
	var issuedBy string
	var issuedAt sql.NullString
	if err := server.db.QueryRow("SELECT issued_by, CAST(issued_at AS TEXT) FROM swap_rebates WHERE id = ?", a).Scan(&issuedBy, &issuedAt); err != nil {
		t.Fatalf("read audit columns: %v", err)
	}
	if issuedBy != adminID {
		t.Errorf("issued_by: got %q, want %q", issuedBy, adminID)
	}
	if !issuedAt.Valid {
		t.Error("issued_at: got NULL, want a timestamp")
	}
}

func TestREB8_LegacyBodyStillWorks_BackCompat(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557080007")
	a := seedProvenPendingRebate(t, server, userID, 100)
	b := seedProvenPendingRebate(t, server, userID, 250)

	code, body := reb8Post(t, server, admin, map[string]interface{}{"user_id": userID})
	if code != http.StatusOK {
		t.Fatalf("POST: got %d (%v), want 200", code, body)
	}
	if body["success"] != true || body["updated"].(float64) != 2 {
		t.Errorf("body: got %v, want success true and updated 2", body)
	}
	for _, id := range []int64{a, b} {
		if s := reb7Status(t, server, id); s != "issued" {
			t.Errorf("rebate %d: got %q, want issued", id, s)
		}
	}
}

func TestREB8_LegacyBodyRecordsAuditTrail(t *testing.T) {
	server := newTestServer(t)
	admin, adminID := loginUser(t, server, testAdminPhone)
	_, userID := loginUser(t, server, "5557080010")
	a := seedProvenPendingRebate(t, server, userID, 100)

	if code, body := reb8Post(t, server, admin, map[string]interface{}{"user_id": userID}); code != http.StatusOK {
		t.Fatalf("POST: got %d (%v), want 200", code, body)
	}
	var issuedBy string
	server.db.QueryRow("SELECT issued_by FROM swap_rebates WHERE id = ?", a).Scan(&issuedBy)
	if issuedBy != adminID {
		t.Errorf("legacy issued_by: got %q, want %q", issuedBy, adminID)
	}
}

func TestREB8_PostEmptyUserIDIs400(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)

	if code, body := reb8Post(t, server, admin, map[string]interface{}{"user_id": ""}); code != http.StatusBadRequest {
		t.Errorf("POST empty user_id: got %d (%v), want 400", code, body)
	}
}

func TestREB8_PostRejectsBadRebateIDs(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557080008")
	a := seedProvenPendingRebate(t, server, userID, 100)

	tooMany := make([]int64, 501)
	for i := range tooMany {
		tooMany[i] = int64(i + 1)
	}
	for name, ids := range map[string][]int64{
		"zero":      {0},
		"negative":  {-a},
		"duplicate": {a, a},
		"over cap":  tooMany,
	} {
		code, body := reb8Post(t, server, admin, map[string]interface{}{"user_id": userID, "rebate_ids": ids})
		if code != http.StatusBadRequest {
			t.Errorf("%s: got %d (%v), want 400", name, code, body)
		}
	}
	if s := reb7Status(t, server, a); s != "pending" {
		t.Errorf("status: got %q, want pending", s)
	}
}

func TestREB8_PostRequiresAdmin(t *testing.T) {
	server := newTestServer(t)
	userCookie, userID := loginUser(t, server, "5557080009")
	a := seedProvenPendingRebate(t, server, userID, 100)

	body := map[string]interface{}{"user_id": userID, "rebate_ids": []int64{a}}
	if rr := doRequest(server.handleAdminPayouts, "POST", "/api/admin/payouts", body, nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("no session: got %d, want 401", rr.Code)
	}
	if rr := doRequest(server.handleAdminPayouts, "POST", "/api/admin/payouts", body, []*http.Cookie{userCookie}); rr.Code != http.StatusForbidden {
		t.Errorf("normal user: got %d, want 403", rr.Code)
	}
	if s := reb7Status(t, server, a); s != "pending" {
		t.Errorf("status: got %q, want pending", s)
	}
}

func TestREB8_PostRateLimitedPerAdmin(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)

	const allowed = 60 // POSTs per admin per 10 minutes
	for i := 0; i < allowed; i++ {
		if code, body := reb8Post(t, server, admin, map[string]interface{}{"user_id": "nobody"}); code != http.StatusOK {
			t.Fatalf("call %d: got %d (%v), want 200", i+1, code, body)
		}
	}
	if code, _ := reb8Post(t, server, admin, map[string]interface{}{"user_id": "nobody"}); code != http.StatusTooManyRequests {
		t.Errorf("call %d: got %d, want 429", allowed+1, code)
	}

	// Another admin session for another server keeps its own allowance; GET is not limited.
	if rr := doRequest(server.handleAdminPayouts, "GET", "/api/admin/payouts", nil, []*http.Cookie{admin}); rr.Code != http.StatusOK {
		t.Errorf("GET after limit: got %d, want 200", rr.Code)
	}
}
