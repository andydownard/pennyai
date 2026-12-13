package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// Build requirement 7 / FIX_LIST row 29: the durable offline queue sends
// "set checked to X" with an operation id and the item version it last saw.
// The server applies each operation id once, rechecks household membership on
// every replay, and answers 409 with the current item when someone else
// changed the item since that version.

func opBody(checked bool, opID string, version *int) map[string]interface{} {
	b := map[string]interface{}{"checked": checked, "op_id": opID}
	if version != nil {
		b["version"] = *version
	}
	return b
}

func intp(v int) *int { return &v }

func togglePath(id int64) string { return fmt.Sprintf("/api/list/%d/toggle", id) }

func TestCheckOp_AppliesAndBumpsVersion(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552900001")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")

	rr := l26Patch(server, togglePath(itemID), opBody(true, "op-a", intp(0)), cookie)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
	}
	item := l26Item(t, rr)
	if !item.Checked || item.CheckVersion != 1 {
		t.Fatalf("item = checked %v version %d, want checked at version 1", item.Checked, item.CheckVersion)
	}
	if v := l26Column(t, server, itemID, "version"); v != 1 {
		t.Fatalf("stored version = %d, want 1", v)
	}
}

func TestCheckOp_SameOpIDTwice_AppliesOnce(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552900002")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")

	l26Patch(server, togglePath(itemID), opBody(true, "op-dup", intp(0)), cookie)
	// Someone unchecks it in between (no op id: the plain set-state path).
	l26Patch(server, togglePath(itemID), map[string]bool{"checked": false}, cookie)

	// The first answer was lost and the queue sends the same operation again.
	rr := l26Patch(server, togglePath(itemID), opBody(true, "op-dup", intp(0)), cookie)
	if rr.Code != http.StatusOK {
		t.Fatalf("replay status = %d, body = %s", rr.Code, rr.Body.String())
	}
	if item := l26Item(t, rr); item.Checked {
		t.Fatal("a replayed operation was applied a second time; want the current (unchecked) state")
	}
	if n := l26ModCount(t, server, itemID, "checked"); n != 1 {
		t.Fatalf("checked modifications = %d, want 1", n)
	}
}

func TestCheckOp_ConcurrentSameOpID_AppliesOnce(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552900003")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")

	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l26Patch(server, togglePath(itemID), opBody(true, "op-race", intp(0)), cookie)
		}()
	}
	wg.Wait()
	if v := l26Column(t, server, itemID, "version"); v != 1 {
		t.Fatalf("version = %d after five copies of one operation, want 1", v)
	}
	if n := l26ModCount(t, server, itemID, "checked"); n != 1 {
		t.Fatalf("checked modifications = %d, want 1", n)
	}
}

func TestCheckOp_StaleVersion_Returns409WithCurrentItem(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552900004")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")

	// A household member checks it and unchecks it again while this phone is offline.
	l26Patch(server, togglePath(itemID), map[string]bool{"checked": true}, cookie)
	l26Patch(server, togglePath(itemID), map[string]bool{"checked": false}, cookie)

	rr := l26Patch(server, togglePath(itemID), opBody(true, "op-stale", intp(0)), cookie)
	if rr.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body = %s", rr.Code, rr.Body.String())
	}
	var body struct {
		Item ListItem `json:"item"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Item.ID != int(itemID) || body.Item.Checked || body.Item.CheckVersion != 2 {
		t.Fatalf("conflict item = %+v, want the current unchecked item at version 2", body.Item)
	}
	if l26Column(t, server, itemID, "checked") != 0 {
		t.Fatal("a stale operation changed the item")
	}
	// A conflict is not recorded, so it cannot later count as already applied.
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM list_item_ops WHERE op_id = ?", "op-stale").Scan(&n)
	if n != 0 {
		t.Fatalf("list_item_ops rows for a rejected op = %d, want 0", n)
	}
}

func TestCheckOp_StaleVersionButSameState_IsOK(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552900005")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	l26Patch(server, togglePath(itemID), map[string]bool{"checked": true}, cookie)

	rr := l26Patch(server, togglePath(itemID), opBody(true, "op-same", intp(0)), cookie)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (already in the wanted state)", rr.Code)
	}
	if v := l26Column(t, server, itemID, "version"); v != 1 {
		t.Fatalf("version = %d, want 1 (nothing changed)", v)
	}
}

func TestCheckOp_NotInHousehold_404AndUnchanged(t *testing.T) {
	server := newTestServer(t)
	_, ownerID := loginUser(t, server, "5552900006")
	strangerCookie, _ := loginUser(t, server, "5552900007")
	itemID := createListItem(t, server.db, ownerID, "Milk", "Dairy & Eggs")

	rr := l26Patch(server, togglePath(itemID), opBody(true, "op-x", intp(0)), strangerCookie)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rr.Code)
	}
	if l26Column(t, server, itemID, "checked") != 0 {
		t.Fatal("someone outside the household checked the item")
	}
}

func TestCheckOp_LeftHousehold_ReplayIsRefused(t *testing.T) {
	server := newTestServer(t)
	_, ownerID := loginUser(t, server, "5552900008")
	memberCookie, memberID := loginUser(t, server, "5552900009")
	_, otherID := loginUser(t, server, "5552900010")
	l26JoinHousehold(t, server, ownerID, memberID)
	itemID := createListItem(t, server.db, ownerID, "Milk", "Dairy & Eggs")

	// The member queued a check-off, then left for another household before it synced.
	l26JoinHousehold(t, server, otherID, memberID)
	rr := l26Patch(server, togglePath(itemID), opBody(true, "op-left", intp(0)), memberCookie)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 for a former member", rr.Code)
	}
	if l26Column(t, server, itemID, "checked") != 0 {
		t.Fatal("a former household member changed the item")
	}
}

func TestCheckOp_OpIDsAreScopedPerUser(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5552900011")
	cookieB, userB := loginUser(t, server, "5552900012")
	l26JoinHousehold(t, server, userA, userB)
	milk := createListItem(t, server.db, userA, "Milk", "Dairy & Eggs")
	eggs := createListItem(t, server.db, userA, "Eggs", "Dairy & Eggs")

	l26Patch(server, togglePath(milk), opBody(true, "same-id", nil), cookieA)
	rr := l26Patch(server, togglePath(eggs), opBody(true, "same-id", nil), cookieB)
	if rr.Code != http.StatusOK || !l26Item(t, rr).Checked {
		t.Fatalf("another user's operation with the same id was dropped: %d %s", rr.Code, rr.Body.String())
	}
}

func TestCheckOp_OverlongOpID_400(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552900013")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")

	rr := l26Patch(server, togglePath(itemID), opBody(true, strings.Repeat("x", 65), nil), cookie)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rr.Code)
	}
	if l26Column(t, server, itemID, "checked") != 0 {
		t.Fatal("a rejected request changed the item")
	}
}

func TestCheckOp_RateLimited(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552900014")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	for i := 0; i < checkOpsPerMinute; i++ {
		checkRateLimitBucket(&server.parseLimiter, "list-toggle:"+userID, time.Minute, checkOpsPerMinute)
	}
	rr := l26Patch(server, togglePath(itemID), opBody(true, "op-rl", nil), cookie)
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", rr.Code)
	}
	if l26Column(t, server, itemID, "checked") != 0 {
		t.Fatal("a rate-limited request changed the item")
	}
}

func TestCheckOp_LegacyFlipAndPlainSetBumpVersion(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552900015")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")

	l26Patch(server, togglePath(itemID), nil, cookie)                               // flip: checked
	l26Patch(server, togglePath(itemID), map[string]bool{"checked": false}, cookie) // set: unchecked
	l26Patch(server, togglePath(itemID), map[string]bool{"checked": false}, cookie) // repeat: no change
	if v := l26Column(t, server, itemID, "version"); v != 2 {
		t.Fatalf("version = %d, want 2 (two real changes)", v)
	}
}

func TestListGet_IncludesVersion(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552900016")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	l26Patch(server, togglePath(itemID), map[string]bool{"checked": true}, cookie)

	rr := doRequest(server.handleList, "GET", "/api/list", nil, []*http.Cookie{cookie})
	if !strings.Contains(rr.Body.String(), `"check_version":1`) {
		t.Fatalf("GET /api/list does not carry the item version: %s", rr.Body.String())
	}
}

// The client scopes its offline queue to account and household, so /auth/me
// names the household.
func TestMe_IncludesHouseholdID(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552900017")
	var hID int
	if err := server.db.QueryRow("SELECT household_id FROM users WHERE id = ?", userID).Scan(&hID); err != nil {
		t.Fatalf("household: %v", err)
	}
	rr := doRequest(server.handleMe, "GET", "/auth/me", nil, []*http.Cookie{cookie})
	var me struct {
		HouseholdID int `json:"household_id"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &me); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if hID == 0 || me.HouseholdID != hID {
		t.Fatalf("household_id = %d, want %d", me.HouseholdID, hID)
	}
}
