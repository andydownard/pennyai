package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// REB-10 / G32 (owner decision 2026-12-05): a fully_free accept reserves the
// deal's budget for 24 hours. The accept reserves max_rebate_cents plus
// platform_fee_cents with one conditional UPDATE in the accept transaction;
// verification consumes the reservation; a reservation that is not consumed
// within 24 hours is released exactly once.

// reb10Shopper is an eligible fully_free shopper: a Clerk identity, an account
// older than 72 hours, no household, a list item and Penny's offer on it.
type reb10Shopper struct {
	id      string
	itemID  int
	cookies []*http.Cookie
}

var reb10ItemSeq = 9100

func reb10Shoppers(t *testing.T, server *Server, dealID, n int) []reb10Shopper {
	t.Helper()
	out := make([]reb10Shopper, n)
	for i := range out {
		reb10ItemSeq++
		id := fmt.Sprintf("r10-%d-%d", dealID, reb10ItemSeq)
		if _, err := server.db.Exec(
			"INSERT INTO users (id, clerk_user_id, created_at, penny_deals) VALUES (?, ?, datetime('now', '-4 days'), 1)",
			id, "clerk-"+id,
		); err != nil {
			t.Fatalf("insert user %s: %v", id, err)
		}
		tok, err := server.sessions.CreateSession(id, "", "test")
		if err != nil {
			t.Fatalf("session for %s: %v", id, err)
		}
		if _, err := server.db.Exec(
			"INSERT INTO list_items (id, user_id, name, department) VALUES (?, ?, 'Milk', 'Dairy')",
			reb10ItemSeq, id,
		); err != nil {
			t.Fatalf("insert item for %s: %v", id, err)
		}
		seedSwapOffer(t, server, id, dealID, reb10ItemSeq)
		out[i] = reb10Shopper{id: id, itemID: reb10ItemSeq, cookies: []*http.Cookie{{Name: "session", Value: tok}}}
	}
	return out
}

func reb10Accept(server *Server, dealID int, s reb10Shopper) (int, map[string]interface{}) {
	rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse",
		map[string]interface{}{"text": "accept_swap", "swap_deal_id": dealID, "swap_item_id": s.itemID}, s.cookies)
	return rr.Code, parseJSON(rr)
}

func reb10Verify(server *Server, rebateID int, s reb10Shopper) (int, map[string]interface{}) {
	rr := doRequest(server.handleFullyFreeReceiptVerify, "POST", "/api/receipt/verify",
		map[string]interface{}{"rebate_id": rebateID}, s.cookies)
	return rr.Code, parseJSON(rr)
}

func reb10RebateID(t *testing.T, server *Server, dealID int, userID string) int {
	t.Helper()
	var id int
	if err := server.db.QueryRow("SELECT id FROM swap_rebates WHERE deal_id = ? AND user_id = ?", dealID, userID).Scan(&id); err != nil {
		t.Fatalf("rebate for %s on deal %d: %v", userID, dealID, err)
	}
	return id
}

type reb10DealMoney struct{ spent, reserved, total int }

func reb10Deal(t *testing.T, server *Server, dealID int) reb10DealMoney {
	t.Helper()
	var m reb10DealMoney
	if err := server.db.QueryRow(
		"SELECT budget_spent_cents, budget_reserved_cents, total_budget_cents FROM brand_deals WHERE id = ?", dealID,
	).Scan(&m.spent, &m.reserved, &m.total); err != nil {
		t.Fatalf("load deal %d money: %v", dealID, err)
	}
	return m
}

// reb10HeldSum is the sum of the reservations the rebate rows still hold for a
// deal; it must always equal brand_deals.budget_reserved_cents.
func reb10HeldSum(t *testing.T, server *Server, dealID int) int {
	t.Helper()
	var n int
	server.db.QueryRow("SELECT COALESCE(SUM(reserved_cents), 0) FROM swap_rebates WHERE deal_id = ?", dealID).Scan(&n)
	return n
}

func reb10Decode(t *testing.T, rr *httptest.ResponseRecorder, v interface{}) {
	t.Helper()
	if err := json.Unmarshal(rr.Body.Bytes(), v); err != nil {
		t.Fatalf("decode %s: %v", rr.Body.String(), err)
	}
}

func reb10Expire(t *testing.T, server *Server, rebateID int) {
	t.Helper()
	if _, err := server.db.Exec("UPDATE swap_rebates SET reserved_until = NOW() - INTERVAL '1 minute' WHERE id = ?", rebateID); err != nil {
		t.Fatalf("expire rebate %d: %v", rebateID, err)
	}
}

// The G32 case inverted: six concurrent accepts against a budget that funds
// one rebate leave exactly one accepted and five refused with the existing
// budget-exhausted answer; the losers write nothing.
func TestREB10_ConcurrentAcceptsReserveOnlyWhatBudgetCovers(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 650)
	shoppers := reb10Shoppers(t, server, dealID, 6)

	codes := make([]int, len(shoppers))
	bodies := make([]map[string]interface{}, len(shoppers))
	hammer(t, len(shoppers), func(i int) {
		codes[i], bodies[i] = reb10Accept(server, dealID, shoppers[i])
	})
	won := 0
	for i, c := range codes {
		switch c {
		case http.StatusCreated:
			won++
		case http.StatusBadRequest:
			// A loser sees the budget exhausted, or the deal already paused
			// (the winner's accept left no room for another).
			if e := bodies[i]["error"]; e != "Deal budget exhausted" && e != "Deal no longer available" {
				t.Errorf("accept %d: refusal %v, want budget exhausted or no longer available", i, e)
			}
		default:
			t.Errorf("accept %d: got %d, want 201 or 400", i, c)
		}
	}
	if won != 1 {
		t.Fatalf("accepts that succeeded: %d, want exactly 1 (codes %v)", won, codes)
	}

	var rebates, accepted, freeItems int
	server.db.QueryRow("SELECT COUNT(*) FROM swap_rebates WHERE deal_id = ?", dealID).Scan(&rebates)
	server.db.QueryRow("SELECT COUNT(*) FROM swap_events WHERE deal_id = ? AND action = 'accepted'", dealID).Scan(&accepted)
	server.db.QueryRow("SELECT COUNT(*) FROM list_items WHERE source = 'swap' AND name = 'Acme Organic Milk'").Scan(&freeItems)
	if rebates != 1 || accepted != 1 || freeItems != 1 {
		t.Errorf("rows: %d rebates, %d accepted events, %d free items; want 1, 1, 1 (refused accepts write nothing)", rebates, accepted, freeItems)
	}
	m := reb10Deal(t, server, dealID)
	if m.spent != 150 || m.reserved != 500 {
		t.Errorf("deal money: spent %d reserved %d, want 150 (fee) and 500 (reserved, not spent)", m.spent, m.reserved)
	}
	if held := reb10HeldSum(t, server, dealID); held != m.reserved {
		t.Errorf("rebate rows hold %d, deal says %d reserved", held, m.reserved)
	}
}

// Sequential: a budget for two rebates takes two accepts and refuses the third.
func TestREB10_AcceptRefusedWhenReservationsFillBudget(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 1300)
	shoppers := reb10Shoppers(t, server, dealID, 3)
	for i, want := range []int{201, 201, 400} {
		if code, body := reb10Accept(server, dealID, shoppers[i]); code != want {
			t.Fatalf("accept %d: got %d %v, want %d", i, code, body, want)
		}
	}
	var until time.Time
	var held int
	if err := server.db.QueryRow("SELECT reserved_cents, reserved_until FROM swap_rebates WHERE user_id = ?", shoppers[0].id).Scan(&held, &until); err != nil {
		t.Fatalf("load reservation: %v", err)
	}
	if held != 500 {
		t.Errorf("rebate holds %d, want 500 (the rebate; the fee is spent)", held)
	}
	if d := time.Until(until); d < 23*time.Hour || d > 25*time.Hour {
		t.Errorf("reserved_until is %v from now, want 24h", d)
	}
	if m := reb10Deal(t, server, dealID); m.reserved != 1000 || m.spent != 300 {
		t.Errorf("deal money: spent %d reserved %d, want 300 and 1000", m.spent, m.reserved)
	}
}

// Verification consumes the reservation: it moves from reserved to spent in
// the verify transaction, and the unused part of it (here 1 cent) is freed.
func TestREB10_VerifyConsumesReservation(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 650)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, body := reb10Accept(server, dealID, s); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	rebateID := reb10RebateID(t, server, dealID, s.id)
	seedVerifiedReceiptClaim(t, server, s.id, rebateID, 499)

	if code, body := reb10Verify(server, rebateID, s); code != 200 {
		t.Fatalf("verify: %d %v", code, body)
	}
	m := reb10Deal(t, server, dealID)
	if m.spent != 649 || m.reserved != 0 {
		t.Errorf("deal money: spent %d reserved %d, want 649 and 0", m.spent, m.reserved)
	}
	var held int
	var released *string
	server.db.QueryRow("SELECT reserved_cents, reservation_released_at::text FROM swap_rebates WHERE id = ?", rebateID).Scan(&held, &released)
	if held != 0 {
		t.Errorf("verified rebate still holds %d", held)
	}
	if released != nil {
		t.Errorf("a consumed reservation is not a released one: reservation_released_at = %v", *released)
	}
	// The job finds nothing to release afterwards: no double counting.
	if n := server.releaseExpiredFullyFreeReservations(0); n != 0 {
		t.Errorf("release after verify released %d, want 0", n)
	}
	if m2 := reb10Deal(t, server, dealID); m2 != m {
		t.Errorf("deal money moved after release: %+v -> %+v", m, m2)
	}
}

// A live reservation is a promise: it pays even if the budget was cut below
// what is already committed after the accept.
func TestREB10_LiveReservationHonouredAfterBudgetCut(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 1300)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, body := reb10Accept(server, dealID, s); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	server.db.Exec("UPDATE brand_deals SET total_budget_cents = 300 WHERE id = ?", dealID)
	rebateID := reb10RebateID(t, server, dealID, s.id)
	seedVerifiedReceiptClaim(t, server, s.id, rebateID, 500)
	if code, body := reb10Verify(server, rebateID, s); code != 200 {
		t.Fatalf("verify with a live reservation: %d %v, want 200", code, body)
	}
	if m := reb10Deal(t, server, dealID); m.spent != 650 || m.reserved != 0 {
		t.Errorf("deal money: spent %d reserved %d, want 650 and 0", m.spent, m.reserved)
	}
}

// An admin raising the rebate after the accept does not change the accepted
// terms: the rebate is capped at what was held, and the hold pays it.
func TestREB10_VerifyCostAboveReservationNeedsFreeBudget(t *testing.T) {
	for _, tc := range []struct {
		budget, wantCode, wantSpent, wantReserved int
	}{
		{budget: 650, wantCode: 200, wantSpent: 650, wantReserved: 0},
		{budget: 900, wantCode: 200, wantSpent: 650, wantReserved: 0},
	} {
		t.Run(fmt.Sprintf("budget_%d", tc.budget), func(t *testing.T) {
			server := newTestServer(t)
			dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, tc.budget)
			s := reb10Shoppers(t, server, dealID, 1)[0]
			if code, body := reb10Accept(server, dealID, s); code != 201 {
				t.Fatalf("accept: %d %v", code, body)
			}
			server.db.Exec("UPDATE brand_deals SET max_rebate_cents = 800 WHERE id = ?", dealID)
			rebateID := reb10RebateID(t, server, dealID, s.id)
			seedVerifiedReceiptClaim(t, server, s.id, rebateID, 800)
			if code, body := reb10Verify(server, rebateID, s); code != tc.wantCode {
				t.Fatalf("verify: %d %v, want %d", code, body, tc.wantCode)
			}
			if m := reb10Deal(t, server, dealID); m.spent != tc.wantSpent || m.reserved != tc.wantReserved {
				t.Errorf("deal money: spent %d reserved %d, want %d and %d", m.spent, m.reserved, tc.wantSpent, tc.wantReserved)
			}
			if held := reb10HeldSum(t, server, dealID); held != tc.wantReserved {
				t.Errorf("rebate rows hold %d, want %d", held, tc.wantReserved)
			}
		})
	}
}

// Expiry releases a reservation exactly once, however many sweeps run, and
// never one that is still live.
func TestREB10_ExpiryReleasesExactlyOnce(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 1300)
	shoppers := reb10Shoppers(t, server, dealID, 2)
	for _, s := range shoppers {
		if code, body := reb10Accept(server, dealID, s); code != 201 {
			t.Fatalf("accept: %d %v", code, body)
		}
	}
	expired := reb10RebateID(t, server, dealID, shoppers[0].id)
	live := reb10RebateID(t, server, dealID, shoppers[1].id)
	reb10Expire(t, server, expired)

	if n := server.releaseExpiredFullyFreeReservations(0); n != 1 {
		t.Errorf("first sweep released %d, want 1", n)
	}
	for i := 0; i < 3; i++ {
		if n := server.releaseExpiredFullyFreeReservations(0); n != 0 {
			t.Errorf("sweep %d released %d, want 0 (idempotent)", i+2, n)
		}
	}
	var heldExpired, heldLive int
	var releasedAt *string
	server.db.QueryRow("SELECT reserved_cents, reservation_released_at::text FROM swap_rebates WHERE id = ?", expired).Scan(&heldExpired, &releasedAt)
	server.db.QueryRow("SELECT reserved_cents FROM swap_rebates WHERE id = ?", live).Scan(&heldLive)
	if heldExpired != 0 || releasedAt == nil {
		t.Errorf("expired rebate: holds %d, released_at %v; want 0 and set", heldExpired, releasedAt)
	}
	if heldLive != 500 {
		t.Errorf("live rebate holds %d, want 500 (never released early)", heldLive)
	}
	if m := reb10Deal(t, server, dealID); m.reserved != 500 || m.spent != 300 {
		t.Errorf("deal money: spent %d reserved %d, want 300 and 500", m.spent, m.reserved)
	}
	// The rebate itself stays pending_purchase.
	var status string
	server.db.QueryRow("SELECT status FROM swap_rebates WHERE id = ?", expired).Scan(&status)
	if status != "pending_purchase" {
		t.Errorf("expired rebate status %q, want pending_purchase", status)
	}
}

// Concurrent sweeps release one expired reservation once.
func TestREB10_ConcurrentSweepsReleaseOnce(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 650)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, body := reb10Accept(server, dealID, s); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	reb10Expire(t, server, reb10RebateID(t, server, dealID, s.id))

	var mu sync.Mutex
	total := 0
	hammer(t, 6, func(int) {
		n := server.releaseExpiredFullyFreeReservations(0)
		mu.Lock()
		total += n
		mu.Unlock()
	})
	if total != 1 {
		t.Errorf("concurrent sweeps released %d reservations, want 1", total)
	}
	if m := reb10Deal(t, server, dealID); m.reserved != 0 || m.spent != 150 {
		t.Errorf("deal money: spent %d reserved %d, want 150 (the fee stays spent) and 0", m.spent, m.reserved)
	}
}

// A release racing a verification: the reservation is released or consumed,
// never both, and the deal's counters stay exact.
func TestREB10_ConcurrentReleaseAndVerify(t *testing.T) {
	for round := 0; round < 4; round++ {
		server := newTestServer(t)
		dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 650)
		s := reb10Shoppers(t, server, dealID, 1)[0]
		if code, body := reb10Accept(server, dealID, s); code != 201 {
			t.Fatalf("accept: %d %v", code, body)
		}
		rebateID := reb10RebateID(t, server, dealID, s.id)
		seedVerifiedReceiptClaim(t, server, s.id, rebateID, 500)
		reb10Expire(t, server, rebateID)

		var verifyCode int
		var mu sync.Mutex
		releases := 0
		hammer(t, 4, func(i int) {
			if i == 0 {
				verifyCode, _ = reb10Verify(server, rebateID, s)
				return
			}
			n := server.releaseExpiredFullyFreeReservations(0)
			mu.Lock()
			releases += n
			mu.Unlock()
		})
		// The budget is free either way, so the late receipt is paid.
		if verifyCode != 200 {
			t.Errorf("round %d: verify %d, want 200 (budget free)", round, verifyCode)
		}
		if releases > 1 {
			t.Errorf("round %d: released %d times", round, releases)
		}
		m := reb10Deal(t, server, dealID)
		if m.spent != 650 || m.reserved != 0 {
			t.Errorf("round %d: deal money spent %d reserved %d, want 650 and 0", round, m.spent, m.reserved)
		}
		if held := reb10HeldSum(t, server, dealID); held != 0 {
			t.Errorf("round %d: rebate rows hold %d, want 0", round, held)
		}
	}
}

// After expiry a late receipt is still paid when the budget is free.
func TestREB10_VerifyAfterExpiryWithFreeBudget(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 650)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, body := reb10Accept(server, dealID, s); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	rebateID := reb10RebateID(t, server, dealID, s.id)
	reb10Expire(t, server, rebateID)
	if n := server.releaseExpiredFullyFreeReservations(dealID); n != 1 {
		t.Fatalf("release: %d, want 1", n)
	}
	seedVerifiedReceiptClaim(t, server, s.id, rebateID, 450)
	if code, body := reb10Verify(server, rebateID, s); code != 200 {
		t.Fatalf("late verify: %d %v, want 200", code, body)
	}
	if m := reb10Deal(t, server, dealID); m.spent != 600 || m.reserved != 0 {
		t.Errorf("deal money: spent %d reserved %d, want 600 and 0", m.spent, m.reserved)
	}
}

// After expiry, money another shopper has reserved is not free: the late
// receipt is refused with the existing answer, the rebate is ended (PANEL-C),
// and the other shopper's reservation is untouched.
func TestREB10_VerifyAfterExpiryWhenBudgetReservedByAnother(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 800)
	shoppers := reb10Shoppers(t, server, dealID, 2)
	if code, body := reb10Accept(server, dealID, shoppers[0]); code != 201 {
		t.Fatalf("accept 1: %d %v", code, body)
	}
	late := reb10RebateID(t, server, dealID, shoppers[0].id)
	reb10Expire(t, server, late)
	// The second accept sweeps the deal's expired reservation itself, without
	// waiting for the job, and takes the freed budget.
	if code, body := reb10Accept(server, dealID, shoppers[1]); code != 201 {
		t.Fatalf("accept 2 after expiry: %d %v, want 201", code, body)
	}
	seedVerifiedReceiptClaim(t, server, shoppers[0].id, late, 500)
	code, body := reb10Verify(server, late, shoppers[0])
	if code != 400 || body["error"] != "Deal budget exhausted — rebate cannot be verified" {
		t.Fatalf("late verify: %d %v, want 400 budget exhausted", code, body)
	}
	// PANEL-C A1 (decision 8): the refused late rebate is ended.
	var status string
	server.db.QueryRow("SELECT status FROM swap_rebates WHERE id = ?", late).Scan(&status)
	if status != "ended" {
		t.Errorf("late rebate status %q, want ended", status)
	}
	if m := reb10Deal(t, server, dealID); m.spent != 300 || m.reserved != 500 {
		t.Errorf("deal money: spent %d reserved %d, want 300 and 500", m.spent, m.reserved)
	}
	var otherHeld int
	server.db.QueryRow("SELECT reserved_cents FROM swap_rebates WHERE user_id = ?", shoppers[1].id).Scan(&otherHeld)
	if otherHeld != 500 {
		t.Errorf("other shopper's reservation %d, want 500", otherHeld)
	}
}

// A user cannot verify, and so cannot consume, another user's reservation.
func TestREB10_CrossUserVerifyLeavesReservation(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 1300)
	shoppers := reb10Shoppers(t, server, dealID, 2)
	if code, body := reb10Accept(server, dealID, shoppers[0]); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	rebateID := reb10RebateID(t, server, dealID, shoppers[0].id)
	seedVerifiedReceiptClaim(t, server, shoppers[0].id, rebateID, 500)
	if code, _ := reb10Verify(server, rebateID, shoppers[1]); code != http.StatusForbidden {
		t.Fatalf("other user's verify: %d, want 403", code)
	}
	if m := reb10Deal(t, server, dealID); m.spent != 150 || m.reserved != 500 {
		t.Errorf("deal money: spent %d reserved %d, want 150 and 500", m.spent, m.reserved)
	}
	if held := reb10HeldSum(t, server, dealID); held != 500 {
		t.Errorf("rebate rows hold %d, want 500", held)
	}
}

// Reservations are per deal: one brand's reservations never touch another's
// budget, and each brand's views show only its own reserved money.
func TestREB10_CrossBrandReservationsAndViews(t *testing.T) {
	server := newTestServer(t)
	cookieA, brandA := brandRegister(t, server, "a@reb10.com", "password123", "Acme")
	cookieB, brandB := brandRegister(t, server, "b@reb10.com", "password123", "Bolt")
	dealA := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 650)
	dealB := createFullyFreeDeal(t, server, "Bolt", "Bolt Oat Milk", "oat milk", 500, 650)
	server.db.Exec("UPDATE brand_deals SET brand_user_id = ? WHERE id = ?", brandA, dealA)
	server.db.Exec("UPDATE brand_deals SET brand_user_id = ? WHERE id = ?", brandB, dealB)
	server.creditTestDeposit(fmt.Sprint(brandA), 10000)
	server.creditTestDeposit(fmt.Sprint(brandB), 10000)

	s := reb10Shoppers(t, server, dealA, 1)[0]
	if code, body := reb10Accept(server, dealA, s); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	if m := reb10Deal(t, server, dealB); m.reserved != 0 || m.spent != 0 {
		t.Errorf("brand B's deal: spent %d reserved %d, want 0 and 0", m.spent, m.reserved)
	}

	dealReserved := func(cookie *http.Cookie, dealID int) (float64, float64, bool) {
		rr := doRequest(server.handleBrandDeals, "GET", "/brand/deals", nil, []*http.Cookie{cookie})
		if rr.Code != 200 {
			t.Fatalf("GET /brand/deals: %d %s", rr.Code, rr.Body.String())
		}
		var deals []map[string]interface{}
		reb10Decode(t, rr, &deals)
		for _, d := range deals {
			if int(d["id"].(float64)) == dealID {
				r, ok := d["budget_reserved_cents"].(float64)
				return r, d["budget_spent_cents"].(float64), ok
			}
		}
		return 0, 0, false
	}
	if r, sp, ok := dealReserved(cookieA, dealA); !ok || r != 500 || sp != 150 {
		t.Errorf("brand A deal view: reserved %v (present %v) spent %v, want 500 and 150", r, ok, sp)
	}
	if r, _, ok := dealReserved(cookieB, dealB); !ok || r != 0 {
		t.Errorf("brand B deal view: reserved %v (present %v), want 0", r, ok)
	}
	if _, _, ok := dealReserved(cookieB, dealA); ok {
		t.Error("brand B sees brand A's deal")
	}

	dash := func(cookie *http.Cookie) map[string]interface{} {
		rr := doRequest(server.handleBrandDashboard, "GET", "/brand/dashboard", nil, []*http.Cookie{cookie})
		if rr.Code != 200 {
			t.Fatalf("brand dashboard: %d %s", rr.Code, rr.Body.String())
		}
		return parseJSON(rr)
	}
	a, b := dash(cookieA), dash(cookieB)
	if a["total_reserved_cents"] != float64(500) || a["total_spent_cents"] != float64(150) {
		t.Errorf("brand A dashboard: reserved %v spent %v, want 500 and 150", a["total_reserved_cents"], a["total_spent_cents"])
	}
	if b["total_reserved_cents"] != float64(0) {
		t.Errorf("brand B dashboard: reserved %v, want 0", b["total_reserved_cents"])
	}

	// After verification the money is spent, not reserved, and counted once.
	rebateID := reb10RebateID(t, server, dealA, s.id)
	seedVerifiedReceiptClaim(t, server, s.id, rebateID, 500)
	if code, body := reb10Verify(server, rebateID, s); code != 200 {
		t.Fatalf("verify: %d %v", code, body)
	}
	a = dash(cookieA)
	if a["total_reserved_cents"] != float64(0) || a["total_spent_cents"] != float64(650) {
		t.Errorf("brand A dashboard after verify: reserved %v spent %v, want 0 and 650", a["total_reserved_cents"], a["total_spent_cents"])
	}
}

// The admin deal list and dashboard show reserved money apart from spent.
func TestREB10_AdminViewsShowReserved(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 1300)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, body := reb10Accept(server, dealID, s); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}

	rr := doRequest(server.handleAdminDeals, "GET", "/api/admin/deals", nil, []*http.Cookie{admin})
	if rr.Code != 200 {
		t.Fatalf("admin deals: %d %s", rr.Code, rr.Body.String())
	}
	var deals []map[string]interface{}
	reb10Decode(t, rr, &deals)
	found := false
	for _, d := range deals {
		if int(d["id"].(float64)) == dealID {
			found = true
			if d["budget_reserved_cents"] != float64(500) || d["budget_spent_cents"] != float64(150) {
				t.Errorf("admin deal: reserved %v spent %v, want 500 and 150", d["budget_reserved_cents"], d["budget_spent_cents"])
			}
		}
	}
	if !found {
		t.Fatal("deal missing from admin list")
	}

	rr = doRequest(server.handleAdminDashboard, "GET", "/api/admin/dashboard?days=7", nil, []*http.Cookie{admin})
	if rr.Code != 200 {
		t.Fatalf("admin dashboard: %d %s", rr.Code, rr.Body.String())
	}
	if got := parseJSON(rr)["fully_free_reserved_cents"]; got != float64(500) {
		t.Errorf("admin dashboard fully_free_reserved_cents: %v, want 500", got)
	}
}

// A deal whose budget is all reserved is not offered on the list any more.
func TestREB10_FullyReservedDealHiddenFromListSwaps(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 650)
	shoppers := reb10Shoppers(t, server, dealID, 2)
	listed := func(s reb10Shopper) bool {
		rr := doRequest(server.handleListSwaps, "GET", "/api/list/swaps", nil, s.cookies)
		if rr.Code != 200 {
			t.Fatalf("list swaps: %d %s", rr.Code, rr.Body.String())
		}
		var swaps []map[string]interface{}
		reb10Decode(t, rr, &swaps)
		for _, sw := range swaps {
			if int(sw["deal_id"].(float64)) == dealID {
				return true
			}
		}
		return false
	}
	if !listed(shoppers[1]) {
		t.Fatal("deal not listed before any accept")
	}
	if code, body := reb10Accept(server, dealID, shoppers[0]); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	if listed(shoppers[1]) {
		t.Error("a deal with its whole budget reserved is still listed")
	}
}

// Rebates that were pending_purchase before this change hold no reservation:
// the migration gives them reserved_cents 0, no sweep touches them, and their
// verification takes only free budget (today's conditional debit), never
// money another shopper has reserved.
func TestREB10_LegacyPendingRebatesHaveNoReservation(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 650)
	shoppers := reb10Shoppers(t, server, dealID, 2)

	// A pre-change accept: the accepted event and a pending_purchase rebate
	// written the old way, with no reservation columns.
	var eventID, legacyID int
	server.db.QueryRow("INSERT INTO swap_events (user_id, deal_id, item_id, action) VALUES (?, ?, ?, 'accepted') RETURNING id",
		shoppers[0].id, dealID, shoppers[0].itemID).Scan(&eventID)
	server.db.QueryRow("INSERT INTO swap_rebates (user_id, swap_event_id, deal_id, amount_cents, status) VALUES (?, ?, ?, 500, 'pending_purchase') RETURNING id",
		shoppers[0].id, eventID, dealID).Scan(&legacyID)

	// Boot again: the migration is additive and idempotent.
	if err := initDB(server.db.DB); err != nil {
		t.Fatalf("initDB rerun: %v", err)
	}
	var held int
	var until *string
	server.db.QueryRow("SELECT reserved_cents, reserved_until::text FROM swap_rebates WHERE id = ?", legacyID).Scan(&held, &until)
	if held != 0 || until != nil {
		t.Errorf("legacy rebate: holds %d until %v, want 0 and NULL", held, until)
	}
	if n := server.releaseExpiredFullyFreeReservations(0); n != 0 {
		t.Errorf("sweep released %d legacy reservations, want 0", n)
	}
	if m := reb10Deal(t, server, dealID); m.reserved != 0 {
		t.Errorf("deal reserved %d after migration, want 0", m.reserved)
	}

	// A new accept reserves the whole budget; the legacy verification cannot take it.
	if code, body := reb10Accept(server, dealID, shoppers[1]); code != 201 {
		t.Fatalf("new accept: %d %v", code, body)
	}
	seedVerifiedReceiptClaim(t, server, shoppers[0].id, legacyID, 500)
	if code, body := reb10Verify(server, legacyID, shoppers[0]); code != 400 {
		t.Fatalf("legacy verify against a reserved budget: %d %v, want 400", code, body)
	}
	if m := reb10Deal(t, server, dealID); m.spent != 150 || m.reserved != 500 {
		t.Errorf("deal money: spent %d reserved %d, want 150 and 500", m.spent, m.reserved)
	}
}

// A reservation left on a row that is no longer pending_purchase (the boot
// dedupe marks extra unsettled rows 'duplicate') is released by the sweep.
func TestREB10_SweepReleasesReservationOnSettledDuplicate(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 650)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, body := reb10Accept(server, dealID, s); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	rebateID := reb10RebateID(t, server, dealID, s.id)
	server.db.Exec("UPDATE swap_rebates SET status = 'duplicate' WHERE id = ?", rebateID)
	if n := server.releaseExpiredFullyFreeReservations(0); n != 1 {
		t.Errorf("sweep released %d, want 1", n)
	}
	if m := reb10Deal(t, server, dealID); m.reserved != 0 {
		t.Errorf("deal reserved %d, want 0", m.reserved)
	}
}

// Other deal types reserve nothing; an unlimited fully_free budget still
// records reservations (so the counters stay exact) and never refuses.
func TestREB10_OtherDealsAndUnlimitedBudget(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 0)
	shoppers := reb10Shoppers(t, server, dealID, 3)
	for i, s := range shoppers {
		if code, body := reb10Accept(server, dealID, s); code != 201 {
			t.Fatalf("unlimited accept %d: %d %v", i, code, body)
		}
	}
	if m := reb10Deal(t, server, dealID); m.reserved != 1500 || m.spent != 450 {
		t.Errorf("unlimited deal: spent %d reserved %d, want 450 and 1500", m.spent, m.reserved)
	}

	var skuID int
	server.db.QueryRow(`INSERT INTO brand_deals (competitor_product, offer_brand, offer_product, discount_cents, total_budget_cents, status, deal_type)
		VALUES ('milk', 'Loaf', 'Loaf Oat Milk', 100, 1000, 'active', 'sku_swap') RETURNING id`).Scan(&skuID)
	sku := reb10Shoppers(t, server, skuID, 1)[0]
	if code, body := reb10Accept(server, skuID, sku); code != 201 {
		t.Fatalf("sku accept: %d %v", code, body)
	}
	if m := reb10Deal(t, server, skuID); m.spent != 100 || m.reserved != 0 {
		t.Errorf("sku deal: spent %d reserved %d, want 100 and 0", m.spent, m.reserved)
	}
}

// Penny stops offering a fully_free deal once its free budget (total less
// spent less reserved) cannot hold one more reservation.
func TestREB10_OfferNeedsRoomForOneReservation(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 1300)
	offered := func(id string) bool {
		if _, err := server.db.Exec(
			"INSERT INTO users (id, clerk_user_id, penny_slider, created_at, penny_deals) VALUES (?, ?, 0, datetime('now', '-4 days'), 1)",
			id, "clerk-"+id,
		); err != nil {
			t.Fatalf("insert user %s: %v", id, err)
		}
		reb10ItemSeq++
		if _, err := server.db.Exec("INSERT INTO list_items (id, user_id, name, department, checked) VALUES (?, ?, 'Milk', 'Dairy', 0)", reb10ItemSeq, id); err != nil {
			t.Fatalf("insert item: %v", err)
		}
		swap := server.checkDealsForItems(id, []ListItem{{ID: reb10ItemSeq, Name: "Milk", Department: "Dairy"}})
		return swap != nil && swap.DealID == dealID
	}
	if !offered("r10-offer-1") {
		t.Fatal("deal not offered with its whole budget free")
	}
	// 1300 budget, 750 reserved: 550 free cannot hold a 650 reservation.
	server.db.Exec("UPDATE brand_deals SET budget_reserved_cents = 750 WHERE id = ?", dealID)
	if offered("r10-offer-2") {
		t.Error("deal offered although its free budget cannot hold one more reservation")
	}
	server.db.Exec("UPDATE brand_deals SET budget_reserved_cents = 650 WHERE id = ?", dealID)
	if !offered("r10-offer-3") {
		t.Error("deal not offered with exactly one reservation's room left")
	}
}
