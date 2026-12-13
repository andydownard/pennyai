package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// Y2 (owner decision 2026-12-05): list items record who checked them off.
// Every path that checks an item sets checked_by to the acting user; every
// path that unchecks clears it. Idempotency rule: the FIRST checker is kept.
// A repeat check, by the same user or a housemate, changes nothing, because
// the conditional UPDATE only fires while the item is unchecked.
// The list JSON gains checked_by_id and checked_by_name (nullable); a name is
// shown only while the checker belongs to the item owner's household.

func cbSetName(t *testing.T, server *Server, userID, name string) {
	t.Helper()
	if _, err := server.db.Exec("UPDATE users SET name = ? WHERE id = ?", name, userID); err != nil {
		t.Fatalf("set name: %v", err)
	}
}

// cbSeedChecked marks an item checked by userID directly in the database.
func cbSeedChecked(t *testing.T, server *Server, itemID int64, userID string) {
	t.Helper()
	if _, err := server.db.Exec("UPDATE list_items SET checked = 1, checked_by = ?, checked_at = NOW() WHERE id = ?", userID, itemID); err != nil {
		t.Fatalf("seed checked: %v", err)
	}
}

// cbCheckedBy returns the stored checked_by and whether checked_at is set.
func cbCheckedBy(t *testing.T, server *Server, itemID int64) (string, bool) {
	t.Helper()
	var by *string
	var atSet bool
	if err := server.db.QueryRow("SELECT checked_by, checked_at IS NOT NULL FROM list_items WHERE id = ?", itemID).Scan(&by, &atSet); err != nil {
		t.Fatalf("read checked_by: %v", err)
	}
	if by == nil {
		return "", atSet
	}
	return *by, atSet
}

// cbListRaw fetches GET /api/list as raw JSON objects.
func cbListRaw(t *testing.T, server *Server, cookie *http.Cookie) []map[string]interface{} {
	t.Helper()
	rr := doRequest(server.handleList, "GET", "/api/list", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/list: status %d body=%s", rr.Code, rr.Body.String())
	}
	var items []map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	return items
}

func cbFind(t *testing.T, items []map[string]interface{}, itemID int64) map[string]interface{} {
	t.Helper()
	for _, it := range items {
		if id, ok := it["id"].(float64); ok && int64(id) == itemID {
			return it
		}
	}
	t.Fatalf("item %d not in list", itemID)
	return nil
}

// --- toggle endpoint ---

func TestCheckedBy_ToggleExplicitCheck_SetsActor(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5553100001")
	cbSetName(t, server, userID, "Andy")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")

	rr := l26Patch(server, fmt.Sprintf("/api/list/%d/toggle", itemID), map[string]bool{"checked": true}, cookie)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", rr.Code, rr.Body.String())
	}
	if by, at := cbCheckedBy(t, server, itemID); by != userID || !at {
		t.Errorf("checked_by=%q checked_at set=%v, want %q and set", by, at, userID)
	}
	item := l26Item(t, rr)
	if item.CheckedByID == nil || *item.CheckedByID != userID {
		t.Errorf("response checked_by_id = %v, want %q", item.CheckedByID, userID)
	}
	if item.CheckedByName == nil || *item.CheckedByName != "Andy" {
		t.Errorf("response checked_by_name = %v, want Andy", item.CheckedByName)
	}
}

func TestCheckedBy_ToggleExplicitUncheck_Clears(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5553100002")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	cbSeedChecked(t, server, itemID, userID)
	rr := l26Patch(server, fmt.Sprintf("/api/list/%d/toggle", itemID), map[string]bool{"checked": false}, cookie)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", rr.Code, rr.Body.String())
	}
	if by, at := cbCheckedBy(t, server, itemID); by != "" || at {
		t.Errorf("after uncheck checked_by=%q checked_at set=%v, want both cleared", by, at)
	}
	item := l26Item(t, rr)
	if item.CheckedByID != nil || item.CheckedByName != nil {
		t.Errorf("response after uncheck: checked_by_id=%v checked_by_name=%v, want nil", item.CheckedByID, item.CheckedByName)
	}
}

func TestCheckedBy_ToggleNoBodyFlip_SetsThenClears(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5553100003")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	path := fmt.Sprintf("/api/list/%d/toggle", itemID)

	l26Patch(server, path, nil, cookie)
	if by, at := cbCheckedBy(t, server, itemID); by != userID || !at {
		t.Fatalf("after flip on: checked_by=%q at=%v, want %q", by, at, userID)
	}
	l26Patch(server, path, nil, cookie)
	if by, at := cbCheckedBy(t, server, itemID); by != "" || at {
		t.Errorf("after flip off: checked_by=%q at=%v, want cleared", by, at)
	}
}

// Idempotency: the first checker is kept. A housemate's repeat check does
// not steal the credit, and the same user's repeat changes nothing.
func TestCheckedBy_RepeatCheck_KeepsFirstChecker(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5553100004")
	cookieB, userB := loginUser(t, server, "5553100005")
	l26JoinHousehold(t, server, userA, userB)
	itemID := createListItem(t, server.db, userA, "Milk", "Dairy & Eggs")
	path := fmt.Sprintf("/api/list/%d/toggle", itemID)

	l26Patch(server, path, map[string]bool{"checked": true}, cookieB)
	var firstAt string
	server.db.QueryRow("SELECT checked_at::text FROM list_items WHERE id = ?", itemID).Scan(&firstAt)

	l26Patch(server, path, map[string]bool{"checked": true}, cookieA)
	l26Patch(server, path, map[string]bool{"checked": true}, cookieB)

	if by, _ := cbCheckedBy(t, server, itemID); by != userB {
		t.Errorf("checked_by = %q, want first checker %q", by, userB)
	}
	var at string
	server.db.QueryRow("SELECT checked_at::text FROM list_items WHERE id = ?", itemID).Scan(&at)
	if at != firstAt {
		t.Errorf("checked_at moved on a repeat check: %q -> %q", firstAt, at)
	}
}

// --- household visibility ---

func TestCheckedBy_HousemateSeesName(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5553100006")
	cookieB, userB := loginUser(t, server, "5553100007")
	l26JoinHousehold(t, server, userA, userB)
	cbSetName(t, server, userB, "Jen")
	itemID := createListItem(t, server.db, userA, "Milk", "Dairy & Eggs")

	l26Patch(server, fmt.Sprintf("/api/list/%d/toggle", itemID), map[string]bool{"checked": true}, cookieB)

	got := cbFind(t, cbListRaw(t, server, cookieA), itemID)
	if got["checked_by_id"] != userB {
		t.Errorf("checked_by_id = %v, want %q", got["checked_by_id"], userB)
	}
	if got["checked_by_name"] != "Jen" {
		t.Errorf("checked_by_name = %v, want Jen", got["checked_by_name"])
	}
}

func TestCheckedBy_OtherHouseholdNeverSeesName(t *testing.T) {
	server := newTestServer(t)
	_, userA := loginUser(t, server, "5553100008")
	cookieB, userB := loginUser(t, server, "5553100009")
	cookieC, userC := loginUser(t, server, "5553100010")
	l26JoinHousehold(t, server, userA, userB)
	cbSetName(t, server, userA, "Zelda Secretname")
	itemID := createListItem(t, server.db, userB, "Milk", "Dairy & Eggs")

	// A checks B's item while they share a household.
	cookieA := mustCookie(t, server, userA)
	l26Patch(server, fmt.Sprintf("/api/list/%d/toggle", itemID), map[string]bool{"checked": true}, cookieA)
	if by, _ := cbCheckedBy(t, server, itemID); by != userA {
		t.Fatalf("setup: checked_by = %q, want %q", by, userA)
	}

	// An unrelated household never sees A's name.
	rr := doRequest(server.handleList, "GET", "/api/list", nil, []*http.Cookie{cookieC})
	if strings.Contains(rr.Body.String(), "Zelda Secretname") || strings.Contains(rr.Body.String(), userA) {
		t.Errorf("household C sees A's identity: %s", rr.Body.String())
	}

	// B moves to C's household, taking the item along: C's household now
	// sees the item, but not who checked it.
	l26JoinHousehold(t, server, userC, userB)
	got := cbFind(t, cbListRaw(t, server, cookieC), itemID)
	if got["checked"] != true {
		t.Fatalf("setup: item should still be checked")
	}
	if got["checked_by_id"] != nil || got["checked_by_name"] != nil {
		t.Errorf("other household sees checker: id=%v name=%v, want nil", got["checked_by_id"], got["checked_by_name"])
	}
	body := doRequest(server.handleList, "GET", "/api/list", nil, []*http.Cookie{cookieB}).Body.String()
	if strings.Contains(body, "Zelda Secretname") {
		t.Errorf("B, now outside A's household, still sees A's name: %s", body)
	}
}

// mustCookie mints a session for an existing user.
func mustCookie(t *testing.T, server *Server, userID string) *http.Cookie {
	t.Helper()
	token, err := server.sessions.CreateSession(userID, "", "test")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return &http.Cookie{Name: "session", Value: token}
}

// --- JSON shape ---

func TestCheckedBy_JSONShapeBackwardCompatible(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5553100011")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")

	got := cbFind(t, cbListRaw(t, server, cookie), itemID)
	for _, k := range []string{"id", "name", "brand", "department", "quantity", "size", "notes", "source",
		"checked", "urgent", "created_at", "added_by_name", "claimed_by_id", "claimed_by_name",
		"swap_savings_cents", "emoji", "checked_by_id", "checked_by_name"} {
		if _, ok := got[k]; !ok {
			t.Errorf("list item JSON lacks key %q", k)
		}
	}
	if got["checked_by_id"] != nil || got["checked_by_name"] != nil {
		t.Errorf("unchecked item: checked_by_id=%v checked_by_name=%v, want null", got["checked_by_id"], got["checked_by_name"])
	}
	if got["claimed_by_name"] != "" {
		t.Errorf("claimed_by_name = %v, want \"\" (unchanged shape)", got["claimed_by_name"])
	}
}

// No backfill: a row checked before the column existed stays NULL.
func TestCheckedBy_LegacyCheckedRowStaysNull(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5553100012")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	server.db.Exec("UPDATE list_items SET checked = 1 WHERE id = ?", itemID)

	got := cbFind(t, cbListRaw(t, server, cookie), itemID)
	if got["checked"] != true || got["checked_by_id"] != nil || got["checked_by_name"] != nil {
		t.Errorf("legacy row: checked=%v id=%v name=%v, want true/null/null", got["checked"], got["checked_by_id"], got["checked_by_name"])
	}
	if by, at := cbCheckedBy(t, server, itemID); by != "" || at {
		t.Errorf("legacy row backfilled: checked_by=%q at=%v", by, at)
	}
}

// --- chat check / uncheck ---

func cbChat(server *Server, cookie *http.Cookie, action, name string) *http.Response {
	server.parseCommand = func(apiKey, text string, items []ListItem, n, learningContext string) (*ParsedCommand, error) {
		return &ParsedCommand{Action: action, Items: []ParsedItem{{Name: name}}, Message: "ok"}, nil
	}
	rr := doRequest(server.handleList, "POST", "/api/list/parse", map[string]string{"text": "got " + name}, []*http.Cookie{cookie})
	return rr.Result()
}

func TestCheckedBy_ChatCheck_SetsActor_UncheckClears(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5553100013")
	cookieB, userB := loginUser(t, server, "5553100014")
	l26JoinHousehold(t, server, userA, userB)
	itemID := createListItem(t, server.db, userA, "Milk", "Dairy & Eggs")

	if res := cbChat(server, cookieB, "check", "Milk"); res.StatusCode != http.StatusCreated {
		t.Fatalf("chat check status %d", res.StatusCode)
	}
	if by, at := cbCheckedBy(t, server, itemID); by != userB || !at {
		t.Errorf("chat check: checked_by=%q at=%v, want %q", by, at, userB)
	}

	cbSeedChecked(t, server, itemID, userB) // independent of the check path above
	if res := cbChat(server, cookieA, "uncheck", "Milk"); res.StatusCode != http.StatusCreated {
		t.Fatalf("chat uncheck status %d", res.StatusCode)
	}
	if by, at := cbCheckedBy(t, server, itemID); by != "" || at {
		t.Errorf("chat uncheck: checked_by=%q at=%v, want cleared", by, at)
	}
}

// --- receipt check-off ---

func TestCheckedBy_ReceiptCheckOff_SetsActor(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5553100015")
	cookieB, userB := loginUser(t, server, "5553100016")
	_ = cookieA
	l26JoinHousehold(t, server, userA, userB)
	milk := createListItem(t, server.db, userA, "Whole Milk", "Dairy & Eggs")
	bread := createListItem(t, server.db, userA, "Bread", "Bakery & Deli")

	server.receiptEnhancer = func(string, int, []string, []string) {}
	server.parseReceipt = func(apiKey string, images []string, currentItems []ListItem) ([]string, error) {
		return []string{"Whole Milk"}, nil
	}
	rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse",
		map[string]interface{}{"text": "", "is_receipt": true, "images": []string{testReceiptImage("y2-checked-by-receipt")}},
		[]*http.Cookie{cookieB})
	if rr.Code != http.StatusCreated {
		t.Fatalf("receipt status %d body=%s", rr.Code, rr.Body.String())
	}
	if by, at := cbCheckedBy(t, server, milk); by != userB || !at {
		t.Errorf("receipt check: checked_by=%q at=%v, want %q", by, at, userB)
	}
	if by, _ := cbCheckedBy(t, server, bread); by != "" {
		t.Errorf("unmatched item got checked_by=%q", by)
	}
}

// --- re-adding a checked item unchecks it ---

func TestCheckedBy_ReAddCheckedItem_Clears(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5553100017")
	_ = cookie
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	cbSeedChecked(t, server, itemID, userID)

	if _, _, err := upsertListItem(server.db, userID, "Milk", "", "Dairy & Eggs", "", 1, "app", "", ""); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if l26Column(t, server, itemID, "checked") != 0 {
		t.Fatalf("setup: re-add should uncheck")
	}
	if by, at := cbCheckedBy(t, server, itemID); by != "" || at {
		t.Errorf("re-add: checked_by=%q at=%v, want cleared", by, at)
	}
}

// --- restore (undo of clear) ---

func TestCheckedBy_Restore_CheckedItemGetsRestorer(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5553100018")

	rr := doRequest(server.handleListRestore, "POST", "/api/list/restore", []map[string]interface{}{
		{"name": "Milk", "checked": true},
		{"name": "Bread", "checked": false},
	}, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("restore status %d body=%s", rr.Code, rr.Body.String())
	}
	var milk, bread int64
	server.db.QueryRow("SELECT id FROM list_items WHERE user_id = ? AND name = 'Milk'", userID).Scan(&milk)
	server.db.QueryRow("SELECT id FROM list_items WHERE user_id = ? AND name = 'Bread'", userID).Scan(&bread)
	if by, at := cbCheckedBy(t, server, milk); by != userID || !at {
		t.Errorf("restored checked item: checked_by=%q at=%v, want %q", by, at, userID)
	}
	if by, at := cbCheckedBy(t, server, bread); by != "" || at {
		t.Errorf("restored unchecked item: checked_by=%q at=%v, want NULL", by, at)
	}
}

// Two housemates check the same item at once: exactly one wins, the stored
// checker is that one, and one "checked" modification is recorded.
func TestCheckedBy_ConcurrentChecks_OneWinner(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5553100019")
	cookieB, userB := loginUser(t, server, "5553100020")
	l26JoinHousehold(t, server, userA, userB)
	itemID := createListItem(t, server.db, userA, "Milk", "Dairy & Eggs")
	path := fmt.Sprintf("/api/list/%d/toggle", itemID)

	var wg sync.WaitGroup
	for _, c := range []*http.Cookie{cookieA, cookieB, cookieA, cookieB} {
		wg.Add(1)
		go func(c *http.Cookie) {
			defer wg.Done()
			l26Patch(server, path, map[string]bool{"checked": true}, c)
		}(c)
	}
	wg.Wait()

	by, at := cbCheckedBy(t, server, itemID)
	if (by != userA && by != userB) || !at {
		t.Errorf("checked_by=%q at=%v, want one of the two housemates", by, at)
	}
	if n := l26ModCount(t, server, itemID, "checked"); n != 1 {
		t.Errorf("'checked' modifications = %d, want 1", n)
	}
}

// The chat uncheck reply does not carry the old checker.
func TestCheckedBy_ChatUncheckResponse_HasNoChecker(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5553100021")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	cbSeedChecked(t, server, itemID, userID)

	server.parseCommand = func(apiKey, text string, items []ListItem, n, learningContext string) (*ParsedCommand, error) {
		return &ParsedCommand{Action: "uncheck", Items: []ParsedItem{{Name: "Milk"}}, Message: "ok"}, nil
	}
	rr := doRequest(server.handleList, "POST", "/api/list/parse", map[string]string{"text": "uncheck milk"}, []*http.Cookie{cookie})
	var resp ParseResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil || len(resp.Checked) != 1 {
		t.Fatalf("decode: %v body=%s", err, rr.Body.String())
	}
	if resp.Checked[0].CheckedByID != nil || resp.Checked[0].CheckedByName != nil {
		t.Errorf("uncheck reply carries checker id=%v name=%v", resp.Checked[0].CheckedByID, resp.Checked[0].CheckedByName)
	}
}
