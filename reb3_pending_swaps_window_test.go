package main

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"
)

// REB-3: GET /api/list/swaps lists a pending offer only while its deal is active,
// inside its starts_at..ends_at window, and not out of budget. Accepting such an
// offer can only fail, so the list must not show it. Seeds are direct INSERTs so
// this file depends on no other test helper beyond newTestServer and loginUser.

// reb3Deal describes the deal behind an offer. endsAt is nil (no end) or a time.Time.
// total is brand_deals.total_budget_cents (0 means unlimited); spent is budget_spent_cents.
type reb3Deal struct {
	status   string
	startsAt time.Time
	endsAt   interface{}
	total    int
	spent    int
}

// reb3Live is a deal that started yesterday, never ends and has budget left.
func reb3Live() reb3Deal {
	return reb3Deal{status: "active", startsAt: time.Now().Add(-24 * time.Hour), total: 10000}
}

// reb3Offer gives userID an unchecked list item, a deal described by d, and an
// 'offered' swap event joining them. It returns the item and deal ids.
func reb3Offer(t *testing.T, server *Server, userID, itemName string, d reb3Deal) (itemID, dealID int64) {
	t.Helper()
	server.db.Exec("UPDATE users SET penny_deals = 1 WHERE id = ?", userID) // Show sponsored deals on (opt-in)
	itemID = createListItem(t, server.db, userID, itemName, "Pantry & Dry Goods")
	res, err := server.db.Exec(`INSERT INTO brand_deals
		(competitor_product, offer_brand, offer_product, discount_cents,
		 total_budget_cents, budget_spent_cents, status, starts_at, ends_at)
		VALUES (?, 'Primal Kitchen', 'Organic Ketchup', 100, ?, ?, ?, ?, ?)`,
		itemName, d.total, d.spent, d.status, d.startsAt, d.endsAt)
	if err != nil {
		t.Fatalf("seeding deal for %s: %v", itemName, err)
	}
	dealID, _ = res.LastInsertId()
	if _, err := server.db.Exec(
		"INSERT INTO swap_events (user_id, deal_id, item_id, action, item_key) VALUES (?, ?, ?, 'offered', ?)",
		userID, dealID, itemID, offerItemKey(itemName, "")); err != nil {
		t.Fatalf("seeding offer for %s: %v", itemName, err)
	}
	return itemID, dealID
}

// reb3Swaps calls GET /api/list/swaps and returns the raw body and the decoded array.
func reb3Swaps(t *testing.T, server *Server, cookie *http.Cookie) (string, []map[string]interface{}) {
	t.Helper()
	rr := doRequest(server.handleListSwaps, "GET", "/api/list/swaps", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/list/swaps: status = %d, want 200 (body %s)", rr.Code, rr.Body.String())
	}
	var swaps []map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &swaps); err != nil {
		t.Fatalf("decoding %s: %v", rr.Body.String(), err)
	}
	return strings.TrimSpace(rr.Body.String()), swaps
}

// An offer whose deal ended yesterday is not listed, and the list is still a
// JSON array. Fails on the base: the expired offer is returned.
func TestREB3_PendingSwapsHideExpiredDeal(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5558003001")
	d := reb3Live()
	d.endsAt = time.Now().Add(-24 * time.Hour)
	reb3Offer(t, server, userID, "Heinz Ketchup", d)

	body, swaps := reb3Swaps(t, server, cookie)
	if len(swaps) != 0 {
		t.Fatalf("expired deal listed: %s", body)
	}
	if body != "[]" {
		t.Errorf("empty list body = %q, want []", body)
	}
}

// An offer whose deal has spent its whole budget is not listed even though its
// status is still 'active' (no job flips it). Fails on the base.
func TestREB3_PendingSwapsHideExhaustedDeal(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5558003002")
	d := reb3Live()
	d.total, d.spent = 100, 100
	reb3Offer(t, server, userID, "Heinz Ketchup", d)

	body, swaps := reb3Swaps(t, server, cookie)
	if len(swaps) != 0 {
		t.Fatalf("exhausted deal listed: %s", body)
	}
}

// A deal that has not started yet is not listed. Fails on the base.
func TestREB3_PendingSwapsHideNotYetStartedDeal(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5558003003")
	d := reb3Live()
	d.startsAt = time.Now().Add(24 * time.Hour)
	reb3Offer(t, server, userID, "Heinz Ketchup", d)

	body, swaps := reb3Swaps(t, server, cookie)
	if len(swaps) != 0 {
		t.Fatalf("not-yet-started deal listed: %s", body)
	}
}

// Positive: a deal ending tomorrow and a deal that never ends are both listed,
// with the same JSON keys as before. Passes on the base and after the fix.
func TestREB3_PendingSwapsShowLiveDeal(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5558003004")
	endsTomorrow := reb3Live()
	endsTomorrow.endsAt = time.Now().Add(24 * time.Hour)
	itemDated, dealDated := reb3Offer(t, server, userID, "Heinz Ketchup", endsTomorrow)
	itemOpen, dealOpen := reb3Offer(t, server, userID, "French's Mustard", reb3Live())

	body, swaps := reb3Swaps(t, server, cookie)
	if len(swaps) != 2 {
		t.Fatalf("listed %d offers, want 2: %s", len(swaps), body)
	}
	byItem := map[int64]map[string]interface{}{}
	for _, sw := range swaps {
		id, ok := sw["item_id"].(float64)
		if !ok {
			t.Fatalf("item_id missing or not a number in %v", sw)
		}
		byItem[int64(id)] = sw
	}
	dated, open := byItem[itemDated], byItem[itemOpen]
	if dated == nil || open == nil {
		t.Fatalf("offers for items %d and %d not both listed: %s", itemDated, itemOpen, body)
	}
	if got, _ := dated["deal_id"].(float64); int64(got) != dealDated {
		t.Errorf("dated offer deal_id = %v, want %d", dated["deal_id"], dealDated)
	}
	if got, _ := open["deal_id"].(float64); int64(got) != dealOpen {
		t.Errorf("open-ended offer deal_id = %v, want %d", open["deal_id"], dealOpen)
	}
	if endsAt, _ := dated["ends_at"].(string); endsAt == "" {
		t.Errorf("dated offer lost its ends_at key: %v", dated)
	}
	if endsAt, _ := open["ends_at"].(string); endsAt != "" {
		t.Errorf("open-ended offer has ends_at = %q, want none", endsAt)
	}

	// Reading is idempotent: a second GET lists the same offers.
	_, again := reb3Swaps(t, server, cookie)
	if len(again) != 2 {
		t.Errorf("second GET listed %d offers, want 2", len(again))
	}
}

// Cross-user: user-1's offer is in user-1's list and never in user-2's. Passes on
// the base; it stays so the WHERE edit cannot widen scope.
func TestREB3_PendingSwapsCrossUser(t *testing.T) {
	server := newTestServer(t)
	cookie1, user1 := loginUser(t, server, "5558003005")
	cookie2, _ := loginUser(t, server, "5558003006")
	reb3Offer(t, server, user1, "Heinz Ketchup", reb3Live())

	if _, mine := reb3Swaps(t, server, cookie1); len(mine) != 1 {
		t.Fatalf("owner sees %d offers, want 1", len(mine))
	}
	body, theirs := reb3Swaps(t, server, cookie2)
	if len(theirs) != 0 {
		t.Errorf("another user sees the offer: %s", body)
	}
}

// Each case is one offer on one item for one user; the list must return exactly
// the ones marked shown. On the base the rows that expect "listed" and the paused
// row already pass; the rows that expect "hidden" because of a window or budget fail.
func TestREB3_PendingSwapsWindowAndBudgetMatrix(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	ahead := func(d time.Duration) time.Time { return now.Add(d) }
	with := func(f func(*reb3Deal)) reb3Deal { d := reb3Live(); f(&d); return d }

	cases := []struct {
		name  string
		deal  reb3Deal
		shown bool
	}{
		{"live, no end, budget left", reb3Live(), true},
		{"ends in a minute", with(func(d *reb3Deal) { d.endsAt = ahead(time.Minute) }), true},
		{"ended a minute ago", with(func(d *reb3Deal) { d.endsAt = ago(time.Minute) }), false},
		{"ended last week", with(func(d *reb3Deal) { d.endsAt = ago(7 * 24 * time.Hour) }), false},
		{"starts in a minute", with(func(d *reb3Deal) { d.startsAt = ahead(time.Minute) }), false},
		{"started a minute ago", with(func(d *reb3Deal) { d.startsAt = ago(time.Minute) }), true},
		{"budget unlimited (0) with spend", with(func(d *reb3Deal) { d.total, d.spent = 0, 5000 }), true},
		{"budget partly spent", with(func(d *reb3Deal) { d.total, d.spent = 300, 199 }), true},
		{"budget left below one accept", with(func(d *reb3Deal) { d.total, d.spent = 100, 99 }), false},
		{"budget exactly spent", with(func(d *reb3Deal) { d.total, d.spent = 100, 100 }), false},
		{"budget overspent", with(func(d *reb3Deal) { d.total, d.spent = 100, 150 }), false},
		{"expired and exhausted", with(func(d *reb3Deal) { d.endsAt = ago(time.Hour); d.total, d.spent = 100, 100 }), false},
		{"paused deal in window", with(func(d *reb3Deal) { d.status = "paused" }), false},
	}

	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5558003007")
	wantShown := map[int64]string{}
	allItems := map[int64]string{}
	for i, c := range cases {
		itemID, _ := reb3Offer(t, server, userID, "Item "+string(rune('A'+i)), c.deal)
		allItems[itemID] = c.name
		if c.shown {
			wantShown[itemID] = c.name
		}
	}

	_, swaps := reb3Swaps(t, server, cookie)
	gotShown := map[int64]bool{}
	for _, sw := range swaps {
		id, _ := sw["item_id"].(float64)
		gotShown[int64(id)] = true
	}

	var problems []string
	for id, name := range allItems {
		_, want := wantShown[id]
		if got := gotShown[id]; got != want {
			verdict := "listed but should be hidden"
			if want {
				verdict = "hidden but should be listed"
			}
			problems = append(problems, name+": "+verdict)
		}
	}
	sort.Strings(problems)
	for _, p := range problems {
		t.Error(p)
	}
}
