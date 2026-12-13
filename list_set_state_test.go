package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// LST-1: check-off, urgent and claim accept an explicit target state.
// A body with "checked"/"urgent"/"claimed" sets the state; no body keeps the
// legacy flip so old clients keep working.

// l26JoinHousehold moves memberID into ownerID's household.
func l26JoinHousehold(t *testing.T, server *Server, ownerID, memberID string) {
	t.Helper()
	var hID int
	if err := server.db.QueryRow("SELECT household_id FROM users WHERE id = ?", ownerID).Scan(&hID); err != nil {
		t.Fatalf("owner household: %v", err)
	}
	if _, err := server.db.Exec("DELETE FROM household_members WHERE user_id = ?", memberID); err != nil {
		t.Fatalf("leave household: %v", err)
	}
	if _, err := server.db.Exec("UPDATE users SET household_id = ? WHERE id = ?", hID, memberID); err != nil {
		t.Fatalf("set household: %v", err)
	}
	if _, err := server.db.Exec("INSERT INTO household_members (household_id, user_id, role) VALUES (?, ?, 'member')", hID, memberID); err != nil {
		t.Fatalf("join household: %v", err)
	}
}

func l26Patch(server *Server, path string, body interface{}, cookie *http.Cookie) *httptest.ResponseRecorder {
	var cookies []*http.Cookie
	if cookie != nil {
		cookies = []*http.Cookie{cookie}
	}
	return doRequest(server.handleList, "PATCH", path, body, cookies)
}

func l26Item(t *testing.T, rr *httptest.ResponseRecorder) ListItem {
	t.Helper()
	var item ListItem
	if err := json.Unmarshal(rr.Body.Bytes(), &item); err != nil {
		t.Fatalf("decode item: %v; body=%s", err, rr.Body.String())
	}
	return item
}

func l26Column(t *testing.T, server *Server, itemID int64, column string) int {
	t.Helper()
	var v int
	if err := server.db.QueryRow("SELECT "+column+" FROM list_items WHERE id = ?", itemID).Scan(&v); err != nil {
		t.Fatalf("read %s: %v", column, err)
	}
	return v
}

func l26ModCount(t *testing.T, server *Server, itemID int64, action string) int {
	t.Helper()
	var n int
	q := "SELECT COUNT(*) FROM item_modifications WHERE item_id = ?"
	args := []interface{}{itemID}
	if action != "" {
		q += " AND action = ?"
		args = append(args, action)
	}
	if err := server.db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("count modifications: %v", err)
	}
	return n
}

func l26ClaimedBy(t *testing.T, server *Server, itemID int64) string {
	t.Helper()
	var v *string
	if err := server.db.QueryRow("SELECT claimed_by FROM list_items WHERE id = ?", itemID).Scan(&v); err != nil {
		t.Fatalf("read claimed_by: %v", err)
	}
	if v == nil {
		return ""
	}
	return *v
}

func TestListToggle_ExplicitCheckedTwice_StaysChecked(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552600001")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	path := fmt.Sprintf("/api/list/%d/toggle", itemID)

	for i := 0; i < 2; i++ {
		rr := l26Patch(server, path, map[string]bool{"checked": true}, cookie)
		if rr.Code != http.StatusOK {
			t.Fatalf("call %d: status %d, body=%s", i+1, rr.Code, rr.Body.String())
		}
		if !l26Item(t, rr).Checked {
			t.Errorf("call %d: response checked=false, want true", i+1)
		}
	}
	if got := l26Column(t, server, itemID, "checked"); got != 1 {
		t.Errorf("DB checked = %d, want 1", got)
	}
}

func TestListToggle_TwoMembersBothCheck_StaysChecked(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5552600002")
	cookieB, userB := loginUser(t, server, "5552600003")
	l26JoinHousehold(t, server, userA, userB)
	itemID := createListItem(t, server.db, userA, "Milk", "Dairy & Eggs")
	path := fmt.Sprintf("/api/list/%d/toggle", itemID)

	for _, c := range []*http.Cookie{cookieA, cookieB} {
		rr := l26Patch(server, path, map[string]bool{"checked": true}, c)
		if rr.Code != http.StatusOK {
			t.Fatalf("status %d, body=%s", rr.Code, rr.Body.String())
		}
	}
	if got := l26Column(t, server, itemID, "checked"); got != 1 {
		t.Errorf("DB checked = %d, want 1", got)
	}
}

func TestListToggle_ExplicitRepeat_RecordsOneModification(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552600004")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	path := fmt.Sprintf("/api/list/%d/toggle", itemID)

	l26Patch(server, path, map[string]bool{"checked": true}, cookie)
	l26Patch(server, path, map[string]bool{"checked": true}, cookie)

	if n := l26ModCount(t, server, itemID, ""); n != 1 {
		t.Errorf("item_modifications rows = %d, want 1", n)
	}
	if n := l26ModCount(t, server, itemID, "unchecked"); n != 0 {
		t.Errorf("'unchecked' rows = %d, want 0", n)
	}
}

func TestListToggle_ExplicitUncheckWhenAlreadyUnchecked_NoChange(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552600005")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")

	rr := l26Patch(server, fmt.Sprintf("/api/list/%d/toggle", itemID), map[string]bool{"checked": false}, cookie)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d, body=%s", rr.Code, rr.Body.String())
	}
	if l26Item(t, rr).Checked {
		t.Error("response checked=true, want false")
	}
	if got := l26Column(t, server, itemID, "checked"); got != 0 {
		t.Errorf("DB checked = %d, want 0", got)
	}
	if n := l26ModCount(t, server, itemID, ""); n != 0 {
		t.Errorf("item_modifications rows = %d, want 0", n)
	}
}

// Backward-compatibility guard: no body keeps the legacy flip.
func TestListToggle_NoBodyStillFlips(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552600006")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	path := fmt.Sprintf("/api/list/%d/toggle", itemID)

	rr := l26Patch(server, path, nil, cookie)
	if rr.Code != http.StatusOK || !l26Item(t, rr).Checked {
		t.Fatalf("first flip: status %d checked=%v", rr.Code, l26Item(t, rr).Checked)
	}
	rr = l26Patch(server, path, nil, cookie)
	if rr.Code != http.StatusOK || l26Item(t, rr).Checked {
		t.Fatalf("second flip: status %d checked=%v", rr.Code, l26Item(t, rr).Checked)
	}
}

// A body that is not JSON is a 400, never a silent flip (PR 164 review #7):
// a retried flip would undo itself.
func TestListToggle_InvalidBodyIs400(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552600014")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")

	req := httptest.NewRequest("PATCH", fmt.Sprintf("/api/list/%d/toggle", itemID), strings.NewReader("not json"))
	req.AddCookie(cookie)
	rr := httptest.NewRecorder()
	server.handleList(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status %d body=%s, want 400", rr.Code, rr.Body.String())
	}
	if l26Column(t, server, itemID, "checked") != 0 {
		t.Fatal("a malformed body flipped the item")
	}
}

func TestListToggle_ExplicitChecked_OtherHousehold404(t *testing.T) {
	server := newTestServer(t)
	_, userA := loginUser(t, server, "5552600007")
	cookieC, _ := loginUser(t, server, "5552600008")
	itemID := createListItem(t, server.db, userA, "Milk", "Dairy & Eggs")

	rr := l26Patch(server, fmt.Sprintf("/api/list/%d/toggle", itemID), map[string]bool{"checked": true}, cookieC)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404; body=%s", rr.Code, rr.Body.String())
	}
	if got := l26Column(t, server, itemID, "checked"); got != 0 {
		t.Errorf("DB checked = %d, want 0", got)
	}
	if n := l26ModCount(t, server, itemID, ""); n != 0 {
		t.Errorf("item_modifications rows = %d, want 0", n)
	}
}

func TestListToggle_Unauthenticated401(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "5552600009")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")

	rr := l26Patch(server, fmt.Sprintf("/api/list/%d/toggle", itemID), map[string]bool{"checked": true}, nil)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", rr.Code)
	}
	if got := l26Column(t, server, itemID, "checked"); got != 0 {
		t.Errorf("DB checked = %d, want 0", got)
	}
}

func TestListUrgent_ExplicitTwice_StaysUrgent(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552600010")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	path := fmt.Sprintf("/api/list/%d/urgent", itemID)

	for i := 0; i < 2; i++ {
		rr := l26Patch(server, path, map[string]bool{"urgent": true}, cookie)
		if rr.Code != http.StatusOK {
			t.Fatalf("call %d: status %d, body=%s", i+1, rr.Code, rr.Body.String())
		}
		if !l26Item(t, rr).Urgent {
			t.Errorf("call %d: response urgent=false, want true", i+1)
		}
	}
	if got := l26Column(t, server, itemID, "urgent"); got != 1 {
		t.Errorf("DB urgent = %d, want 1", got)
	}
	if n := l26ModCount(t, server, itemID, ""); n != 1 {
		t.Errorf("item_modifications rows = %d, want 1", n)
	}
}

func TestListUrgent_ExplicitOtherHousehold404(t *testing.T) {
	server := newTestServer(t)
	_, userA := loginUser(t, server, "5552600015")
	cookieC, _ := loginUser(t, server, "5552600016")
	itemID := createListItem(t, server.db, userA, "Milk", "Dairy & Eggs")

	rr := l26Patch(server, fmt.Sprintf("/api/list/%d/urgent", itemID), map[string]bool{"urgent": true}, cookieC)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rr.Code)
	}
	if got := l26Column(t, server, itemID, "urgent"); got != 0 {
		t.Errorf("DB urgent = %d, want 0", got)
	}
	if n := l26ModCount(t, server, itemID, ""); n != 0 {
		t.Errorf("item_modifications rows = %d, want 0", n)
	}
}

func TestListClaim_ExplicitTwice_StaysClaimed(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552600011")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	path := fmt.Sprintf("/api/list/%d/claim", itemID)

	for i := 0; i < 2; i++ {
		rr := l26Patch(server, path, map[string]bool{"claimed": true}, cookie)
		if rr.Code != http.StatusOK {
			t.Fatalf("call %d: status %d, body=%s", i+1, rr.Code, rr.Body.String())
		}
	}
	if got := l26ClaimedBy(t, server, itemID); got != userID {
		t.Errorf("claimed_by = %q, want %q", got, userID)
	}
	if n := l26ModCount(t, server, itemID, ""); n != 1 {
		t.Errorf("item_modifications rows = %d, want 1", n)
	}
}

func TestListClaim_ReleaseByNonClaimer_NoChange(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5552600012")
	cookieB, userB := loginUser(t, server, "5552600013")
	l26JoinHousehold(t, server, userA, userB)
	itemID := createListItem(t, server.db, userA, "Milk", "Dairy & Eggs")
	path := fmt.Sprintf("/api/list/%d/claim", itemID)

	if rr := l26Patch(server, path, map[string]bool{"claimed": true}, cookieA); rr.Code != http.StatusOK {
		t.Fatalf("claim: status %d", rr.Code)
	}
	rr := l26Patch(server, path, map[string]bool{"claimed": false}, cookieB)
	if rr.Code != http.StatusOK {
		t.Fatalf("release: status %d, body=%s", rr.Code, rr.Body.String())
	}
	if got := l26ClaimedBy(t, server, itemID); got != userA {
		t.Errorf("claimed_by = %q, want %q", got, userA)
	}
	if n := l26ModCount(t, server, itemID, "unclaimed"); n != 0 {
		t.Errorf("'unclaimed' rows = %d, want 0", n)
	}
}

func TestListClaim_ExplicitReleaseByClaimer(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552600017")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	path := fmt.Sprintf("/api/list/%d/claim", itemID)

	l26Patch(server, path, map[string]bool{"claimed": true}, cookie)
	for i := 0; i < 2; i++ {
		if rr := l26Patch(server, path, map[string]bool{"claimed": false}, cookie); rr.Code != http.StatusOK {
			t.Fatalf("release %d: status %d", i+1, rr.Code)
		}
	}
	if got := l26ClaimedBy(t, server, itemID); got != "" {
		t.Errorf("claimed_by = %q, want empty", got)
	}
	if n := l26ModCount(t, server, itemID, "unclaimed"); n != 1 {
		t.Errorf("'unclaimed' rows = %d, want 1", n)
	}
}

func TestListClaim_ExplicitOtherHousehold404(t *testing.T) {
	server := newTestServer(t)
	_, userA := loginUser(t, server, "5552600018")
	cookieC, _ := loginUser(t, server, "5552600019")
	itemID := createListItem(t, server.db, userA, "Milk", "Dairy & Eggs")

	for _, claimed := range []bool{true, false} {
		rr := l26Patch(server, fmt.Sprintf("/api/list/%d/claim", itemID), map[string]bool{"claimed": claimed}, cookieC)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("claimed=%v: status %d, want 404", claimed, rr.Code)
		}
	}
	if got := l26ClaimedBy(t, server, itemID); got != "" {
		t.Errorf("claimed_by = %q, want empty", got)
	}
	if n := l26ModCount(t, server, itemID, ""); n != 0 {
		t.Errorf("item_modifications rows = %d, want 0", n)
	}
}

func TestListClaim_Unauthenticated401(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "5552600020")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	for _, p := range []string{"claim", "urgent"} {
		rr := l26Patch(server, fmt.Sprintf("/api/list/%d/%s", itemID, p), map[string]bool{"claimed": true, "urgent": true}, nil)
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", p, rr.Code)
		}
	}
}
