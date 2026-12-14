package main

import (
	"encoding/json"
	"net/http"
	"testing"
)

// REB-7: verified fully_free rebates become payable after the 30-day hold,
// and the admin dashboard reports verified and pending_purchase liability.

// reb7SeedRebate inserts a deal, an accepted swap and one swap_rebates row
// for userID. verifiedAgo is a datetime() modifier such as "-31 days", or ""
// for a NULL verified_at. Returns the rebate id.
func reb7SeedRebate(t *testing.T, server *Server, userID string, amount int, status, verifiedAgo string) int64 {
	t.Helper()
	ensureTestVenmo(t, server, userID)
	dealRes, err := server.db.Exec(`INSERT INTO brand_deals (competitor_product, offer_brand, offer_product, discount_cents, daily_budget_cents, status, deal_type)
		VALUES ('Brand A', 'Brand B', 'Product B', 150, 10000, 'active', 'fully_free')`)
	if err != nil {
		t.Fatalf("insert deal: %v", err)
	}
	dealID, _ := dealRes.LastInsertId()
	swapRes, err := server.db.Exec(`INSERT INTO swap_events (user_id, deal_id, item_id, action) VALUES (?, ?, 1, 'accepted')`, userID, dealID)
	if err != nil {
		t.Fatalf("insert swap event: %v", err)
	}
	swapEventID, _ := swapRes.LastInsertId()
	var res interface{ LastInsertId() (int64, error) }
	if verifiedAgo == "" {
		res, err = server.db.Exec(`INSERT INTO swap_rebates (user_id, swap_event_id, deal_id, amount_cents, status) VALUES (?, ?, ?, ?, ?)`,
			userID, swapEventID, dealID, amount, status)
	} else {
		res, err = server.db.Exec(`INSERT INTO swap_rebates (user_id, swap_event_id, deal_id, amount_cents, status, verified_at) VALUES (?, ?, ?, ?, ?, datetime('now', ?))`,
			userID, swapEventID, dealID, amount, status, verifiedAgo)
	}
	if err != nil {
		t.Fatalf("insert rebate: %v", err)
	}
	id, _ := res.LastInsertId()
	if status == "verified" {
		// A verified fully_free rebate was verified from its line-proven claim.
		seedSwapClaim(t, server, userID, swapEventID, dealID, "verified", "-1 days")
	}
	return id
}

func reb7Status(t *testing.T, server *Server, rebateID int64) string {
	t.Helper()
	var status string
	if err := server.db.QueryRow("SELECT status FROM swap_rebates WHERE id = ?", rebateID).Scan(&status); err != nil {
		t.Fatalf("read status: %v", err)
	}
	return status
}

func reb7GetPayouts(t *testing.T, server *Server, cookie *http.Cookie) []map[string]interface{} {
	t.Helper()
	rr := doRequest(server.handleAdminPayouts, "GET", "/api/admin/payouts", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("GET payouts: got %d: %s", rr.Code, rr.Body.String())
	}
	var payouts []map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &payouts); err != nil {
		t.Fatalf("decode payouts: %v", err)
	}
	return payouts
}

func reb7PostPayout(t *testing.T, server *Server, cookie *http.Cookie, userID string) int {
	t.Helper()
	rr := adminStartReq(server,
		map[string]interface{}{"user_id": userID}, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("POST payouts: got %d: %s", rr.Code, rr.Body.String())
	}
	v, _ := parseJSON(rr)["updated"].(float64)
	return int(v)
}

func TestREB7_VerifiedRebatePastHoldIsListed(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557070001")
	reb7SeedRebate(t, server, userID, 400, "verified", "-31 days")

	payouts := reb7GetPayouts(t, server, admin)
	if len(payouts) != 1 {
		t.Fatalf("payout entries: got %d, want 1", len(payouts))
	}
	if payouts[0]["total_cents"].(float64) != 400 {
		t.Errorf("total_cents: got %v, want 400", payouts[0]["total_cents"])
	}
	if payouts[0]["swap_count"].(float64) != 1 {
		t.Errorf("swap_count: got %v, want 1", payouts[0]["swap_count"])
	}
}

func TestREB7_VerifiedRebateInsideHoldNotListed(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557070002")
	reb7SeedRebate(t, server, userID, 400, "verified", "-1 days")
	reb7SeedRebate(t, server, userID, 300, "verified", "") // verified with no timestamp: never payable
	reb7SeedRebate(t, server, userID, 500, "pending_purchase", "")

	if payouts := reb7GetPayouts(t, server, admin); len(payouts) != 0 {
		t.Errorf("payout entries: got %d (%v), want 0", len(payouts), payouts)
	}
}

func TestREB7_PostMarksVerifiedPastHoldIssued(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557070003")
	id := reb7SeedRebate(t, server, userID, 400, "verified", "-31 days")

	if got := reb7PostPayout(t, server, admin, userID); got != 1 {
		t.Errorf("updated: got %d, want 1", got)
	}
	if s := reb7Status(t, server, id); s != "issued" {
		t.Errorf("status: got %q, want issued", s)
	}
}

func TestREB7_PostDoesNotIssueInsideHoldOrUnverified(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557070004")
	fresh := reb7SeedRebate(t, server, userID, 200, "verified", "-1 days")
	unbought := reb7SeedRebate(t, server, userID, 500, "pending_purchase", "")

	if got := reb7PostPayout(t, server, admin, userID); got != 0 {
		t.Errorf("updated: got %d, want 0", got)
	}
	if s := reb7Status(t, server, fresh); s != "verified" {
		t.Errorf("rebate inside hold: got %q, want verified", s)
	}
	if s := reb7Status(t, server, unbought); s != "pending_purchase" {
		t.Errorf("pending_purchase rebate: got %q, want pending_purchase", s)
	}
}

func TestREB7_PostTwiceIssuesOnce(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557070005")
	id := reb7SeedRebate(t, server, userID, 400, "verified", "-31 days")

	if got := reb7PostPayout(t, server, admin, userID); got != 1 {
		t.Fatalf("first POST updated: got %d, want 1", got)
	}
	if got := reb7PostPayout(t, server, admin, userID); got != 0 {
		t.Errorf("second POST updated: got %d, want 0", got)
	}
	if s := reb7Status(t, server, id); s != "issued" {
		t.Errorf("status: got %q, want issued", s)
	}
	if n := reb4Count(t, server, "SELECT COUNT(*) FROM swap_rebates WHERE user_id = ?", userID); n != 1 {
		t.Errorf("rebate rows: got %d, want 1", n)
	}
}

func TestREB7_PayoutsRequireAdmin(t *testing.T) {
	server := newTestServer(t)
	userCookie, userID := loginUser(t, server, "5557070006")
	id := reb7SeedRebate(t, server, userID, 400, "verified", "-31 days")

	for _, tc := range []struct {
		name    string
		method  string
		cookies []*http.Cookie
		want    int
	}{
		{"GET no cookie", "GET", nil, http.StatusUnauthorized},
		{"POST no cookie", "POST", nil, http.StatusUnauthorized},
		{"GET normal user", "GET", []*http.Cookie{userCookie}, http.StatusForbidden},
		{"POST normal user", "POST", []*http.Cookie{userCookie}, http.StatusForbidden},
	} {
		rr := doRequest(server.handleAdminPayouts, tc.method, "/api/admin/payouts",
			map[string]interface{}{"user_id": userID}, tc.cookies)
		if rr.Code != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, rr.Code, tc.want)
		}
	}
	if s := reb7Status(t, server, id); s != "verified" {
		t.Errorf("status after unauthorized calls: got %q, want verified", s)
	}
}

func TestREB7_PendingStillListed_BackCompat(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557070007")
	seedProvenPendingRebate(t, server, userID, 75) // REB-9: pending is payable once its receipt claim clears the hold

	payouts := reb7GetPayouts(t, server, admin)
	if len(payouts) != 1 {
		t.Fatalf("payout entries: got %d, want 1", len(payouts))
	}
	for _, k := range []string{"user_id", "name", "email", "total_cents", "swap_count", "oldest_swap"} {
		if _, ok := payouts[0][k]; !ok {
			t.Errorf("payout entry missing key %q", k)
		}
	}
	if payouts[0]["user_id"] != userID || payouts[0]["total_cents"].(float64) != 75 {
		t.Errorf("payout entry: got %v", payouts[0])
	}
}

func TestREB7_DashboardReportsVerifiedLiability(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	_, userID := loginUser(t, server, "5557070008")
	reb7SeedRebate(t, server, userID, 100, "pending", "")
	reb7SeedRebate(t, server, userID, 400, "verified", "-1 days")
	reb7SeedRebate(t, server, userID, 500, "pending_purchase", "")

	rr := doRequest(server.handleAdminDashboard, "GET", "/api/admin/dashboard", nil, []*http.Cookie{admin})
	if rr.Code != http.StatusOK {
		t.Fatalf("dashboard: got %d: %s", rr.Code, rr.Body.String())
	}
	body := parseJSON(rr)
	for key, want := range map[string]float64{
		"rebates_pending_cents":          100,
		"rebates_issued_cents":           0,
		"rebates_verified_cents":         400,
		"rebates_pending_purchase_cents": 500,
	} {
		got, ok := body[key].(float64)
		if !ok || got != want {
			t.Errorf("%s: got %v, want %v", key, body[key], want)
		}
	}
}
