package main

import (
	"encoding/json"
	"net/http"
	"testing"
)

// REB-12: /api/earnings shows a swapped item's name only when the item is on
// the caller's household list.

func reb12GetEarnings(t *testing.T, server *Server, path string, cookie *http.Cookie) EarningsResponse {
	t.Helper()
	rr := doRequest(server.handleEarnings, "GET", path, nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("GET %s: got %d: %s", path, rr.Code, rr.Body.String())
	}
	var resp EarningsResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode earnings: %v", err)
	}
	return resp
}

// reb12InsertItem inserts a list item owned by userID and returns its id.
func reb12InsertItem(t *testing.T, server *Server, userID, name string) int64 {
	t.Helper()
	return createListItem(t, server.db, userID, name, "Other")
}

func TestREB12_EarningsHidesForeignItemName(t *testing.T) {
	server := newTestServer(t)
	cookieB, userB, _, rebateID := setupEarningsTestData(t, server)
	_, userA := loginUser(t, server, "5551212001")
	foreignItem := reb12InsertItem(t, server, userA, "Insulin test strips")

	// Point B's swap event at A's item, as a pre-REB-1 row could.
	if _, err := server.db.Exec("UPDATE swap_events SET item_id = ? WHERE user_id = ?", foreignItem, userB); err != nil {
		t.Fatalf("repoint swap event: %v", err)
	}

	resp := reb12GetEarnings(t, server, "/api/earnings", cookieB)
	if len(resp.Transactions) != 1 {
		t.Fatalf("transactions: got %d, want 1", len(resp.Transactions))
	}
	if resp.Transactions[0].ID != rebateID {
		t.Errorf("transaction id: got %d, want %d", resp.Transactions[0].ID, rebateID)
	}
	if got := resp.Transactions[0].OriginalItemName; got != "" {
		t.Errorf("original_item_name: got %q, want \"\" (another household's item)", got)
	}
}

func TestREB12_EarningsShowsOwnItemName(t *testing.T) {
	server := newTestServer(t)
	cookie, _, _, _ := setupEarningsTestData(t, server)

	resp := reb12GetEarnings(t, server, "/api/earnings", cookie)
	if len(resp.Transactions) != 1 {
		t.Fatalf("transactions: got %d, want 1", len(resp.Transactions))
	}
	if got := resp.Transactions[0].OriginalItemName; got != "ketchup" {
		t.Errorf("original_item_name: got %q, want ketchup", got)
	}
}

func TestREB12_EarningsShowsHouseholdMemberItemName(t *testing.T) {
	server := newTestServer(t)
	cookie, userID, _, _ := setupEarningsTestData(t, server)
	_, member := loginUser(t, server, "5551212002")

	// Move member into the caller's household.
	var hID int
	if err := server.db.QueryRow("SELECT household_id FROM users WHERE id = ?", userID).Scan(&hID); err != nil {
		t.Fatalf("read household: %v", err)
	}
	server.db.Exec("UPDATE users SET household_id = ? WHERE id = ?", hID, member)
	server.db.Exec("UPDATE household_members SET household_id = ? WHERE user_id = ?", hID, member)

	memberItem := reb12InsertItem(t, server, member, "Oat milk")
	server.db.Exec("UPDATE swap_events SET item_id = ? WHERE user_id = ?", memberItem, userID)

	resp := reb12GetEarnings(t, server, "/api/earnings", cookie)
	if len(resp.Transactions) != 1 {
		t.Fatalf("transactions: got %d, want 1", len(resp.Transactions))
	}
	if got := resp.Transactions[0].OriginalItemName; got != "Oat milk" {
		t.Errorf("original_item_name: got %q, want Oat milk", got)
	}
}

func TestREB12_EarningsShape_BackCompat(t *testing.T) {
	server := newTestServer(t)
	cookie, userID, dealID, _ := setupEarningsTestData(t, server)

	// An old rebate outside the 30-day window.
	oldEvent, err := server.db.Exec("INSERT INTO swap_events (user_id, deal_id, item_id, action) VALUES (?, ?, 1, 'accept')", userID, dealID)
	if err != nil {
		t.Fatalf("insert old swap event: %v", err)
	}
	oldEventID, _ := oldEvent.LastInsertId()
	if _, err := server.db.Exec(`INSERT INTO swap_rebates (user_id, swap_event_id, deal_id, amount_cents, status, created_at)
		VALUES (?, ?, ?, 999, 'paid', datetime('now', '-60 days'))`, userID, oldEventID, dealID); err != nil {
		t.Fatalf("insert old rebate: %v", err)
	}

	rr := doRequest(server.handleEarnings, "GET", "/api/earnings", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("GET: got %d", rr.Code)
	}
	body := parseJSON(rr)
	for _, k := range []string{"transactions", "total_cents", "pending_cents", "paid_cents", "display_amount"} {
		if _, ok := body[k]; !ok {
			t.Errorf("response missing key %q", k)
		}
	}
	all := reb12GetEarnings(t, server, "/api/earnings", cookie)
	if len(all.Transactions) != 2 {
		t.Errorf("unfiltered transactions: got %d, want 2", len(all.Transactions))
	}

	recent := reb12GetEarnings(t, server, "/api/earnings?days=30", cookie)
	if len(recent.Transactions) != 1 {
		t.Fatalf("days=30 transactions: got %d, want 1", len(recent.Transactions))
	}
	if recent.Transactions[0].OriginalItemName != "ketchup" {
		t.Errorf("days=30 original_item_name: got %q, want ketchup", recent.Transactions[0].OriginalItemName)
	}
	if recent.TotalCents != 150 || recent.PendingCents != 150 || recent.PaidCents != 0 {
		t.Errorf("days=30 totals: got total=%d pending=%d paid=%d, want 150/150/0",
			recent.TotalCents, recent.PendingCents, recent.PaidCents)
	}
}
