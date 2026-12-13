package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Regression tests for the PR 164 review (FIX_LIST row 29, Build requirement 7).

func opHousehold(t *testing.T, server *Server, userID string) int64 {
	t.Helper()
	var h int64
	if err := server.db.QueryRow("SELECT household_id FROM users WHERE id = ?", userID).Scan(&h); err != nil {
		t.Fatalf("household of %s: %v", userID, err)
	}
	return h
}

func scopedOp(checked bool, opID, userID string, household int64, version *int) map[string]interface{} {
	b := opBody(checked, opID, version)
	b["user_id"] = userID
	b["household_id"] = household
	return b
}

func decodeConflict(t *testing.T, rr *httptest.ResponseRecorder) (reason string, item *ListItem) {
	t.Helper()
	var body struct {
		Reason string    `json:"reason"`
		Item   *ListItem `json:"item"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode 409: %v; body=%s", err, rr.Body.String())
	}
	return body.Reason, body.Item
}

// Review #1: an op queued under one account is refused under another session.
func TestCheckOp_OtherAccountsOp_409Scope(t *testing.T) {
	server := newTestServer(t)
	_, userA := loginUser(t, server, "5552910001")
	cookieB, userB := loginUser(t, server, "5552910002")
	l26JoinHousehold(t, server, userA, userB)
	itemID := createListItem(t, server.db, userA, "Milk", "Dairy & Eggs")

	// A stale tab queued this as A; B's session now sends it.
	rr := l26Patch(server, togglePath(itemID), scopedOp(true, "op-a", userA, opHousehold(t, server, userA), intp(0)), cookieB)
	if rr.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body=%s", rr.Code, rr.Body.String())
	}
	if reason, _ := decodeConflict(t, rr); reason != "scope" {
		t.Fatalf("reason = %q, want scope", reason)
	}
	if l26Column(t, server, itemID, "checked") != 0 {
		t.Fatal("another account's op changed the item")
	}
}

// Review #1: an op queued in a household the caller has since left is refused.
func TestCheckOp_OldHouseholdOp_409Scope(t *testing.T) {
	server := newTestServer(t)
	_, ownerA := loginUser(t, server, "5552910003")
	cookieM, member := loginUser(t, server, "5552910004")
	_, ownerB := loginUser(t, server, "5552910005")
	l26JoinHousehold(t, server, ownerA, member)
	oldHousehold := opHousehold(t, server, member)
	l26JoinHousehold(t, server, ownerB, member)
	itemID := createListItem(t, server.db, ownerB, "Milk", "Dairy & Eggs") // an item the member can reach now

	rr := l26Patch(server, togglePath(itemID), scopedOp(true, "op-old", member, oldHousehold, nil), cookieM)
	if rr.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", rr.Code)
	}
	if l26Column(t, server, itemID, "checked") != 0 {
		t.Fatal("an op from the old household changed an item of the new one")
	}
}

func TestCheckOp_MatchingScope_Applies(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552910006")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	rr := l26Patch(server, togglePath(itemID), scopedOp(true, "op-ok", userID, opHousehold(t, server, userID), intp(0)), cookie)
	if rr.Code != http.StatusOK || !l26Item(t, rr).Checked {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
}

// Review #2: membership is read and locked inside the transaction. A leave
// that is in progress (holding the member's row) finishes first; the
// check-off then sees the member gone and changes nothing.
func TestCheckOp_LeaveInProgress_RevalidatedInsideTransaction(t *testing.T) {
	server := newTestServer(t)
	_, ownerID := loginUser(t, server, "5552910007")
	memberCookie, memberID := loginUser(t, server, "5552910008")
	_, otherID := loginUser(t, server, "5552910009")
	l26JoinHousehold(t, server, ownerID, memberID)
	itemID := createListItem(t, server.db, ownerID, "Milk", "Dairy & Eggs")
	newHousehold := opHousehold(t, server, otherID)

	tx, err := server.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("SELECT id FROM users WHERE id = ? FOR UPDATE", memberID); err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- l26Patch(server, togglePath(itemID), opBody(true, "op-race", nil), memberCookie) }()
	time.Sleep(400 * time.Millisecond) // the check-off reaches the lock and waits

	tx.Exec("DELETE FROM household_members WHERE user_id = ?", memberID)
	tx.Exec("UPDATE users SET household_id = ? WHERE id = ?", newHousehold, memberID)
	tx.Exec("INSERT INTO household_members (household_id, user_id, role) VALUES (?, ?, 'member')", newHousehold, memberID)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	rr := <-done
	if rr.Code == http.StatusOK {
		t.Fatalf("a member who left while the check-off waited still changed the item: %s", rr.Body.String())
	}
	if l26Column(t, server, itemID, "checked") != 0 {
		t.Fatal("item changed by a former member")
	}
}

// Review #4: a replayed op reports the version it committed, not a newer
// version a housemate made since, so a dependent op cannot ride on it.
func TestCheckOp_DuplicateReportsCommittedVersion(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5552910010")
	cookieB, userB := loginUser(t, server, "5552910011")
	l26JoinHousehold(t, server, userA, userB)
	itemID := createListItem(t, server.db, userA, "Milk", "Dairy & Eggs")

	first := l26Patch(server, togglePath(itemID), opBody(true, "op-a", intp(0)), cookieA)
	if got := l26Item(t, first).OpVersion; got == nil || *got != 1 {
		t.Fatalf("applied op_version = %v, want 1", got)
	}
	// A housemate unchecks and checks again: version 3.
	l26Patch(server, togglePath(itemID), map[string]bool{"checked": false}, cookieB)
	l26Patch(server, togglePath(itemID), map[string]bool{"checked": true}, cookieB)

	replay := l26Patch(server, togglePath(itemID), opBody(true, "op-a", intp(0)), cookieA)
	item := l26Item(t, replay)
	if item.CheckVersion != 3 || item.OpVersion == nil || *item.OpVersion != 1 {
		t.Fatalf("replay = version %d op_version %v, want 3 and 1", item.CheckVersion, item.OpVersion)
	}
	// The queued undo made on top of op-a carries version 1 and loses to the housemate.
	undo := l26Patch(server, togglePath(itemID), opBody(false, "op-undo", item.OpVersion), cookieA)
	if undo.Code != http.StatusConflict {
		t.Fatalf("dependent undo status = %d, want 409", undo.Code)
	}
	if l26Column(t, server, itemID, "checked") != 1 {
		t.Fatal("an old undo overwrote the housemate's check")
	}
}

func TestCheckOp_NoopReportsCurrentVersion(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552910012")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	l26Patch(server, togglePath(itemID), map[string]bool{"checked": true}, cookie)
	rr := l26Patch(server, togglePath(itemID), opBody(true, "op-noop", intp(0)), cookie)
	if v := l26Item(t, rr).OpVersion; v == nil || *v != 1 {
		t.Fatalf("noop op_version = %v, want 1", v)
	}
}

func TestCheckOp_StaleVersionConflictReason(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552910013")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	l26Patch(server, togglePath(itemID), map[string]bool{"checked": true}, cookie)
	l26Patch(server, togglePath(itemID), map[string]bool{"checked": false}, cookie)
	rr := l26Patch(server, togglePath(itemID), opBody(true, "op-v", intp(0)), cookie)
	reason, item := decodeConflict(t, rr)
	if rr.Code != http.StatusConflict || reason != "version" || item == nil {
		t.Fatalf("status %d reason %q item %v", rr.Code, reason, item)
	}
}

// Review #7: a malformed body is a 400, never a silent flip.
func TestCheckOp_MalformedBodies_400(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552910014")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	for _, body := range []string{
		`{"checked": true, "op_id": "a", "version": "3"}`,
		`{"checked": "yes", "op_id": "b"}`,
		`{"op_id": "c"}`,
		`{"checked": true, "op_id": 7}`,
		`{"checked": true, "household_id": "x"}`,
		`not json`,
		`[true]`,
	} {
		req := httptest.NewRequest("PATCH", togglePath(itemID), strings.NewReader(body))
		req.AddCookie(cookie)
		rr := httptest.NewRecorder()
		server.handleList(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Errorf("body %s: status = %d, want 400", body, rr.Code)
		}
	}
	if l26Column(t, server, itemID, "checked") != 0 || l26Column(t, server, itemID, "version") != 0 {
		t.Fatal("a malformed request changed the item")
	}
}

// Review #7: the legacy shapes still work: no body or {} flips, {"checked": x} sets.
func TestCheckOp_LegacyShapesStillWork(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552910015")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	for i, body := range []string{``, `{}`, `{"checked": true}`} {
		req := httptest.NewRequest("PATCH", togglePath(itemID), strings.NewReader(body))
		req.AddCookie(cookie)
		rr := httptest.NewRecorder()
		server.handleList(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("legacy body %d %q: status %d", i, body, rr.Code)
		}
	}
	// flip (checked), flip (unchecked), set checked.
	if l26Column(t, server, itemID, "checked") != 1 {
		t.Fatal("legacy sequence did not end checked")
	}
}

// Review #5: /auth/me says null, never 0, when the account has no household.
func TestMe_NoHousehold_IsNullNotZero(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552910016")
	if _, err := server.db.Exec("UPDATE users SET household_id = NULL WHERE id = ?", userID); err != nil {
		t.Fatal(err)
	}
	rr := doRequest(server.handleMe, "GET", "/auth/me", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d", rr.Code)
	}
	var me map[string]interface{}
	json.Unmarshal(rr.Body.Bytes(), &me)
	if v, ok := me["household_id"]; !ok || v != nil {
		t.Fatalf("household_id = %v (present %v), want null", v, ok)
	}
}

// Review #5: a failed account lookup is an error, not an answer with household 0.
func TestMe_LookupFailure_IsAnError(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5552910017")
	// Make the lookup fail: rename the column for this test database only.
	if _, err := server.db.Exec("ALTER TABLE users RENAME COLUMN login_count TO login_count_gone"); err != nil {
		t.Fatal(err)
	}
	rr := doRequest(server.handleMe, "GET", "/auth/me", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body=%s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "household_id") {
		t.Fatalf("an error answer named a household: %s", rr.Body.String())
	}
}

// Review (e): the hourly job prunes delivered ops older than 30 days, for everyone.
func TestPruneListItemOps_RemovesOnlyOldOps(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "5552910018")
	server.db.Exec("INSERT INTO list_item_ops (user_id, op_id, item_id, created_at) VALUES (?, 'old', 1, NOW() - INTERVAL '31 days')", userID)
	server.db.Exec("INSERT INTO list_item_ops (user_id, op_id, item_id) VALUES (?, 'new', 1)", userID)
	pruneListItemOps(server.db)
	var ids []string
	rows, _ := server.db.Query("SELECT op_id FROM list_item_ops WHERE user_id = ? ORDER BY op_id", userID)
	for rows.Next() {
		var id string
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	if fmt.Sprint(ids) != "[new]" {
		t.Fatalf("ops left = %v, want [new]", ids)
	}
}
