package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// LST-10: loading a saved list (POST /api/saved-lists/{id}/load, the
// load_saved_list command) or adding a shared one (POST
// /api/shared/{code}/add-to-list) adds missing items and never raises the
// quantity of an item already on the list. Typing an item twice still merges.

// l27Join puts member into owner's household.
func l27Join(t *testing.T, server *Server, ownerID, memberID string) {
	t.Helper()
	var hID int
	server.db.QueryRow("SELECT household_id FROM users WHERE id = ?", ownerID).Scan(&hID)
	server.db.Exec("UPDATE users SET household_id = ? WHERE id = ?", hID, memberID)
	server.db.Exec("DELETE FROM household_members WHERE user_id = ?", memberID)
	if _, err := server.db.Exec("INSERT INTO household_members (household_id, user_id, role) VALUES (?, ?, 'member')", hID, memberID); err != nil {
		t.Fatalf("join household: %v", err)
	}
}

// l27Item reads one list row by owner and name (count, quantity, checked).
func l27Item(t *testing.T, server *Server, userIDs []string, name string) (count, qty, checked int) {
	t.Helper()
	ph := strings.TrimSuffix(strings.Repeat("?,", len(userIDs)), ",")
	args := []interface{}{}
	for _, u := range userIDs {
		args = append(args, u)
	}
	args = append(args, name)
	server.db.QueryRow("SELECT COUNT(*), COALESCE(MAX(quantity), 0), COALESCE(MAX(checked), 0) FROM list_items WHERE user_id IN ("+ph+") AND LOWER(name) = LOWER(?)", args...).Scan(&count, &qty, &checked)
	return
}

func l27Load(t *testing.T, server *Server, cookie *http.Cookie, listID int, query string) *httptest.ResponseRecorder {
	t.Helper()
	return doRequest(server.handleSavedLists, "POST", fmt.Sprintf("/api/saved-lists/%d/load%s", listID, query), nil, []*http.Cookie{cookie})
}

func l27ShareCode(t *testing.T, server *Server, ownerCookie *http.Cookie, listID int) string {
	t.Helper()
	rr := doRequest(server.handleSavedLists, "POST", fmt.Sprintf("/api/saved-lists/%d/share", listID), nil, []*http.Cookie{ownerCookie})
	code, _ := parseJSON(rr)["code"].(string)
	if code == "" {
		t.Fatalf("share: status %d body=%s", rr.Code, rr.Body.String())
	}
	return code
}

func l27SharedAdd(t *testing.T, server *Server, cookie *http.Cookie, code string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "/api/shared/"+code+"/add-to-list", nil)
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rr := httptest.NewRecorder()
	server.handleSharedView(rr, req)
	return rr
}

func l27ModCountForItem(server *Server, name string) int {
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM item_modifications m JOIN list_items li ON li.id = m.item_id WHERE LOWER(li.name) = LOWER(?)", name).Scan(&n)
	return n
}

func TestSavedListLoad_TwiceKeepsQuantities(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552730001")
	server.db.Exec("INSERT INTO list_items (user_id, name, department, quantity) VALUES (?, 'Milk', 'Dairy & Eggs', 1)", userID)
	listID := createTestSavedList(t, server, userID, "Weekly", []itemData{
		{Name: "Milk", Department: "Dairy & Eggs", Quantity: 1},
		{Name: "Eggs", Department: "Dairy & Eggs", Quantity: 12},
	})

	for i := 1; i <= 2; i++ {
		if rr := l27Load(t, server, cookie, listID, ""); rr.Code != http.StatusOK {
			t.Fatalf("load %d: status %d", i, rr.Code)
		}
		if n, q, _ := l27Item(t, server, []string{userID}, "Milk"); n != 1 || q != 1 {
			t.Errorf("after load %d: Milk rows=%d qty=%d, want 1 row qty 1", i, n, q)
		}
		if n, q, _ := l27Item(t, server, []string{userID}, "Eggs"); n != 1 || q != 12 {
			t.Errorf("after load %d: Eggs rows=%d qty=%d, want 1 row qty 12", i, n, q)
		}
	}
}

func TestSavedListLoad_TwoHouseholdMembersLoad(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5552730002")
	cookieB, userB := loginUser(t, server, "5552730003")
	_, userC := loginUser(t, server, "5552730004") // another household
	l27Join(t, server, userA, userB)
	server.db.Exec("INSERT INTO list_items (user_id, name, department, quantity) VALUES (?, 'Milk', 'Dairy & Eggs', 1)", userA)
	server.db.Exec("INSERT INTO list_items (user_id, name, department, quantity) VALUES (?, 'Milk', 'Dairy & Eggs', 5)", userC)
	listID := createTestSavedList(t, server, userA, "Weekly", []itemData{
		{Name: "Milk", Department: "Dairy & Eggs", Quantity: 1},
		{Name: "Eggs", Department: "Dairy & Eggs", Quantity: 12},
	})

	if rr := l27Load(t, server, cookieA, listID, ""); rr.Code != http.StatusOK {
		t.Fatalf("A load: %d", rr.Code)
	}
	if rr := l27Load(t, server, cookieB, listID, ""); rr.Code != http.StatusOK {
		t.Fatalf("B load: %d", rr.Code)
	}
	hh := []string{userA, userB}
	if n, q, _ := l27Item(t, server, hh, "Milk"); n != 1 || q != 1 {
		t.Errorf("Milk rows=%d qty=%d, want 1 row qty 1", n, q)
	}
	if n, q, _ := l27Item(t, server, hh, "Eggs"); n != 1 || q != 12 {
		t.Errorf("Eggs rows=%d qty=%d, want 1 row qty 12", n, q)
	}
	var qc int
	server.db.QueryRow("SELECT COUNT(*) FROM item_modifications WHERE action = 'quantity_changed'").Scan(&qc)
	if qc != 0 {
		t.Errorf("quantity_changed modifications = %d, want 0", qc)
	}
	// The other household's list is untouched.
	if n, q, _ := l27Item(t, server, []string{userC}, "Milk"); n != 1 || q != 5 {
		t.Errorf("other household Milk rows=%d qty=%d, want 1 row qty 5", n, q)
	}
	if n, _, _ := l27Item(t, server, []string{userC}, "Eggs"); n != 0 {
		t.Errorf("other household got %d Eggs rows, want 0", n)
	}
}

func TestSharedAddToList_ExistingItemQuantityUnchanged(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5552730005")
	cookieB, userB := loginUser(t, server, "5552730006")
	server.db.Exec("INSERT INTO list_items (user_id, name, department, quantity) VALUES (?, 'Milk', 'Dairy', 1)", userB)
	listID := createTestSavedList(t, server, userA, "Costco", []itemData{
		{Name: "Milk", Department: "Dairy", Quantity: 2},
		{Name: "Bread", Department: "Bakery", Quantity: 1},
	})
	code := l27ShareCode(t, server, cookieA, listID)

	for i := 1; i <= 2; i++ {
		rr := l27SharedAdd(t, server, cookieB, code)
		if rr.Code != http.StatusOK {
			t.Fatalf("add-to-list %d: %d %s", i, rr.Code, rr.Body.String())
		}
		if i == 1 {
			body := parseJSON(rr)
			if body["added"] != float64(1) || body["already_on_list"] != float64(1) {
				t.Errorf("reply added=%v already_on_list=%v, want 1 and 1", body["added"], body["already_on_list"])
			}
		}
		if n, q, _ := l27Item(t, server, []string{userB}, "Milk"); n != 1 || q != 1 {
			t.Errorf("after add %d: Milk rows=%d qty=%d, want 1 row qty 1", i, n, q)
		}
		if n, q, _ := l27Item(t, server, []string{userB}, "Bread"); n != 1 || q != 1 {
			t.Errorf("after add %d: Bread rows=%d qty=%d, want 1 row qty 1", i, n, q)
		}
	}
	// The sharer's own list is untouched.
	if n, _, _ := l27Item(t, server, []string{userA}, "Bread"); n != 0 {
		t.Errorf("sharer got %d Bread rows, want 0", n)
	}
}

func TestParse_LoadSavedListTwice(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552730007")
	server.db.Exec("INSERT INTO list_items (user_id, name, department, quantity) VALUES (?, 'Milk', 'Dairy & Eggs', 1)", userID)
	createTestSavedList(t, server, userID, "Weekly", []itemData{
		{Name: "Milk", Department: "Dairy & Eggs", Quantity: 1},
		{Name: "Eggs", Department: "Dairy & Eggs", Quantity: 12},
	})
	server.parseCommand = func(apiKey, text string, items []ListItem, name, learningContext string) (*ParsedCommand, error) {
		return &ParsedCommand{Action: "load_saved_list", SavedListName: "Weekly", Message: "Loaded!"}, nil
	}
	for i := 1; i <= 2; i++ {
		rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse", map[string]string{"text": "load weekly"}, []*http.Cookie{cookie})
		if rr.Code != http.StatusOK && rr.Code != http.StatusCreated {
			t.Fatalf("parse %d: %d %s", i, rr.Code, rr.Body.String())
		}
		// ParseResponse.Added keeps its meaning for load_saved_list: items processed.
		if got := parseJSON(rr)["added"]; got != float64(2) {
			t.Errorf("parse %d: added=%v, want 2", i, got)
		}
		if n, q, _ := l27Item(t, server, []string{userID}, "Milk"); n != 1 || q != 1 {
			t.Errorf("after parse %d: Milk rows=%d qty=%d, want 1 row qty 1", i, n, q)
		}
		if n, q, _ := l27Item(t, server, []string{userID}, "Eggs"); n != 1 || q != 12 {
			t.Errorf("after parse %d: Eggs rows=%d qty=%d, want 1 row qty 12", i, n, q)
		}
	}
}

func TestSavedListLoad_OverwriteReadFailureKeepsList(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552730008")
	server.db.Exec("INSERT INTO list_items (user_id, name, department, quantity) VALUES (?, 'Milk', 'Dairy & Eggs', 3)", userID)
	server.db.Exec("INSERT INTO list_items (user_id, name, department, quantity) VALUES (?, 'Bread', 'Bakery', 1)", userID)
	result, _ := server.db.Exec("INSERT INTO saved_lists (user_id, name) VALUES (?, 'Test')", userID)
	listID, _ := result.LastInsertId()
	server.db.Exec("DROP TABLE saved_list_items") // the read fails

	rr := l27Load(t, server, cookie, int(listID), "?mode=overwrite")
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("status %d, want 500", rr.Code)
	}
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM list_items WHERE user_id = ?", userID).Scan(&n)
	if n != 2 {
		t.Errorf("list rows after failed overwrite = %d, want 2 (kept)", n)
	}
}

func TestListAdd_ReAddStillMergesQuantity(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552730009")
	for i := 0; i < 2; i++ {
		doRequest(server.handleList, "POST", "/api/list", map[string]string{"name": "Milk", "department": "Dairy & Eggs"}, []*http.Cookie{cookie})
	}
	if n, q, _ := l27Item(t, server, []string{userID}, "Milk"); n != 1 || q != 2 {
		t.Errorf("Milk rows=%d qty=%d, want 1 row qty 2", n, q)
	}
}

func TestSavedListLoad_WrongHouseholdOverwriteKeepsList(t *testing.T) {
	server := newTestServer(t)
	_, owner := loginUser(t, server, "5552730010")
	cookieX, outsider := loginUser(t, server, "5552730011")
	server.db.Exec("INSERT INTO list_items (user_id, name, department, quantity) VALUES (?, 'Milk', 'Dairy & Eggs', 3)", outsider)
	server.db.Exec("INSERT INTO list_items (user_id, name, department, quantity) VALUES (?, 'Rice', 'Pantry', 1)", owner)
	listID := createTestSavedList(t, server, owner, "Private", []itemData{{Name: "Eggs", Department: "Dairy & Eggs", Quantity: 12}})

	for _, q := range []string{"", "?mode=overwrite"} {
		rr := l27Load(t, server, cookieX, listID, q)
		if rr.Code != http.StatusNotFound {
			t.Errorf("load%s by outsider: status %d, want 404", q, rr.Code)
		}
	}
	if n, qty, _ := l27Item(t, server, []string{outsider}, "Milk"); n != 1 || qty != 3 {
		t.Errorf("outsider Milk rows=%d qty=%d, want 1 row qty 3", n, qty)
	}
	if n, _, _ := l27Item(t, server, []string{outsider}, "Eggs"); n != 0 {
		t.Errorf("outsider got %d Eggs rows, want 0", n)
	}
	if n, _, _ := l27Item(t, server, []string{owner}, "Rice"); n != 1 {
		t.Errorf("owner Rice rows=%d, want 1", n)
	}
}

func TestSavedListLoad_NoSession401(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5552730012")
	listID := createTestSavedList(t, server, userA, "Weekly", []itemData{{Name: "Eggs", Department: "Dairy & Eggs", Quantity: 12}})
	rr := doRequest(server.handleSavedLists, "POST", fmt.Sprintf("/api/saved-lists/%d/load", listID), nil, nil)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("load without session: %d, want 401", rr.Code)
	}
	code := l27ShareCode(t, server, cookieA, listID)
	if rr := l27SharedAdd(t, server, nil, code); rr.Code != http.StatusUnauthorized {
		t.Errorf("add-to-list without session: %d, want 401", rr.Code)
	}
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM list_items").Scan(&n)
	if n != 0 {
		t.Errorf("list rows = %d, want 0", n)
	}
}

func TestSavedListLoad_KeptItemWritesNoModification(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552730013")
	listID := createTestSavedList(t, server, userID, "Weekly", []itemData{{Name: "Milk", Department: "Dairy & Eggs", Quantity: 2}})
	if rr := l27Load(t, server, cookie, listID, ""); rr.Code != http.StatusOK {
		t.Fatalf("first load: %d", rr.Code)
	}
	before := l27ModCountForItem(server, "Milk")
	if rr := l27Load(t, server, cookie, listID, ""); rr.Code != http.StatusOK {
		t.Fatalf("second load: %d", rr.Code)
	}
	if after := l27ModCountForItem(server, "Milk"); after != before {
		t.Errorf("item_modifications for Milk went %d -> %d, want unchanged", before, after)
	}
	var qc int
	server.db.QueryRow("SELECT COUNT(*) FROM item_modifications WHERE action = 'quantity_changed'").Scan(&qc)
	if qc != 0 {
		t.Errorf("quantity_changed rows = %d, want 0", qc)
	}
}

func TestSavedListLoad_ExistingNotesAndEmojiKept(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5552730014")
	cookieB, userB := loginUser(t, server, "5552730015")
	// A's list: Milk with notes and an emoji; Bread with brand X and notes; Rice with blank brand and size.
	server.db.Exec("INSERT INTO list_items (user_id, name, department, quantity, notes, emoji) VALUES (?, 'Milk', 'Dairy & Eggs', 1, 'for Sam', '🐄')", userA)
	server.db.Exec("INSERT INTO list_items (user_id, name, brand, department, quantity, notes) VALUES (?, 'Bread', 'X', 'Bakery', 1, 'nut-free only')", userA)
	server.db.Exec("INSERT INTO list_items (user_id, name, brand, department, quantity, size) VALUES (?, 'Rice', '', 'Pantry', 1, '')", userA)

	items := []itemData{
		{Name: "Milk", Department: "Dairy & Eggs", Quantity: 3, Notes: "any"},
		{Name: "Bread", Brand: "Y", Department: "Bakery", Quantity: 2, Notes: "any"},
		{Name: "Rice", Brand: "Lundberg", Department: "Pantry", Quantity: 1, Size: "2 lb"},
	}
	own := createTestSavedList(t, server, userA, "Weekly", items)
	shared := createTestSavedList(t, server, userB, "Shared", items)
	code := l27ShareCode(t, server, cookieB, shared)
	_ = cookieA

	check := func(stage string) {
		t.Helper()
		var qty int
		var notes, emoji, brand, size string
		server.db.QueryRow("SELECT quantity, COALESCE(notes,''), COALESCE(emoji,'') FROM list_items WHERE user_id = ? AND name = 'Milk'", userA).Scan(&qty, &notes, &emoji)
		if qty != 1 || notes != "for Sam" || emoji != "🐄" {
			t.Errorf("%s: Milk qty=%d notes=%q emoji=%q, want 1 'for Sam' 🐄", stage, qty, notes, emoji)
		}
		server.db.QueryRow("SELECT quantity, COALESCE(brand,''), COALESCE(notes,'') FROM list_items WHERE user_id = ? AND name = 'Bread'", userA).Scan(&qty, &brand, &notes)
		if qty != 1 || brand != "X" || notes != "nut-free only" {
			t.Errorf("%s: Bread qty=%d brand=%q notes=%q, want 1 X 'nut-free only'", stage, qty, brand, notes)
		}
		server.db.QueryRow("SELECT quantity, COALESCE(brand,''), COALESCE(size,'') FROM list_items WHERE user_id = ? AND name = 'Rice'", userA).Scan(&qty, &brand, &size)
		if qty != 1 || brand != "Lundberg" || size != "2 lb" {
			t.Errorf("%s: Rice qty=%d brand=%q size=%q, want 1 Lundberg '2 lb' (blank filled)", stage, qty, brand, size)
		}
	}
	if rr := l27Load(t, server, cookieA, own, ""); rr.Code != http.StatusOK {
		t.Fatalf("load: %d", rr.Code)
	}
	check("after saved load")
	if rr := l27SharedAdd(t, server, cookieA, code); rr.Code != http.StatusOK {
		t.Fatalf("shared add: %d %s", rr.Code, rr.Body.String())
	}
	check("after shared add")
}

func TestSavedListLoad_BlankNotesFilledFromSharedList(t *testing.T) {
	server := newTestServer(t)
	_, userA := loginUser(t, server, "5552730016")
	cookieB, userB := loginUser(t, server, "5552730017")
	server.db.Exec("INSERT INTO list_items (user_id, name, department, quantity) VALUES (?, 'Bread', 'Bakery', 1)", userB)
	listID := createTestSavedList(t, server, userA, "Shared", []itemData{{Name: "Bread", Department: "Bakery", Quantity: 2, Notes: "nut-free only"}})
	cookieA, _ := loginUser(t, server, "5552730016")
	code := l27ShareCode(t, server, cookieA, listID)
	if rr := l27SharedAdd(t, server, cookieB, code); rr.Code != http.StatusOK {
		t.Fatalf("shared add: %d", rr.Code)
	}
	var qty int
	var notes string
	server.db.QueryRow("SELECT quantity, COALESCE(notes,'') FROM list_items WHERE user_id = ? AND name = 'Bread'", userB).Scan(&qty, &notes)
	if qty != 1 || notes != "nut-free only" {
		t.Errorf("Bread qty=%d notes=%q, want 1 'nut-free only'", qty, notes)
	}
}

func TestSavedListLoad_CheckedItemReAddedOnceThenStable(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552730018")
	server.db.Exec("INSERT INTO list_items (user_id, name, department, quantity, checked) VALUES (?, 'Milk', 'Dairy & Eggs', 1, 1)", userID)
	listID := createTestSavedList(t, server, userID, "Weekly", []itemData{{Name: "Milk", Department: "Dairy & Eggs", Quantity: 2}})
	for i := 1; i <= 2; i++ {
		if rr := l27Load(t, server, cookie, listID, ""); rr.Code != http.StatusOK {
			t.Fatalf("load %d: %d", i, rr.Code)
		}
		if n, q, c := l27Item(t, server, []string{userID}, "Milk"); n != 1 || q != 2 || c != 0 {
			t.Errorf("after load %d: Milk rows=%d qty=%d checked=%d, want 1 row qty 2 unchecked", i, n, q, c)
		}
	}
}

func TestSavedListLoad_CheckedHigherQuantityResetsToSaved(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552730019")
	server.db.Exec("INSERT INTO list_items (user_id, name, department, quantity, checked) VALUES (?, 'Milk', 'Dairy & Eggs', 3, 1)", userID)
	listID := createTestSavedList(t, server, userID, "Weekly", []itemData{{Name: "Milk", Department: "Dairy & Eggs", Quantity: 1}})
	for i := 1; i <= 2; i++ {
		if rr := l27Load(t, server, cookie, listID, ""); rr.Code != http.StatusOK {
			t.Fatalf("load %d: %d", i, rr.Code)
		}
		if n, q, c := l27Item(t, server, []string{userID}, "Milk"); n != 1 || q != 1 || c != 0 {
			t.Errorf("after load %d: Milk rows=%d qty=%d checked=%d, want 1 row qty 1 unchecked", i, n, q, c)
		}
	}
}

func TestSavedListLoad_ConcurrentLoadsKeepQuantities(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5552730020")
	cookieB, userB := loginUser(t, server, "5552730021")
	l27Join(t, server, userA, userB)
	server.db.Exec("INSERT INTO list_items (user_id, name, department, quantity) VALUES (?, 'Milk', 'Dairy & Eggs', 1)", userA)
	listID := createTestSavedList(t, server, userA, "Weekly", []itemData{
		{Name: "Milk", Department: "Dairy & Eggs", Quantity: 1},
		{Name: "Eggs", Department: "Dairy & Eggs", Quantity: 12},
		{Name: "Bread", Department: "Bakery", Quantity: 2},
	})
	codes := make([]int, 8)
	hammer(t, 8, func(i int) {
		c := cookieA
		if i%2 == 1 {
			c = cookieB
		}
		codes[i] = l27Load(t, server, c, listID, "").Code
	})
	for i, c := range codes {
		if c != http.StatusOK {
			t.Errorf("load %d: status %d", i, c)
		}
	}
	hh := []string{userA, userB}
	for name, want := range map[string]int{"Milk": 1, "Eggs": 12, "Bread": 2} {
		if n, q, _ := l27Item(t, server, hh, name); n != 1 || q != want {
			t.Errorf("%s rows=%d qty=%d, want 1 row qty %d", name, n, q, want)
		}
	}
}

func TestSavedListLoad_ReplyShapeUnchanged(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5552730022")
	cookieB, userB := loginUser(t, server, "5552730023")
	server.db.Exec("INSERT INTO list_items (user_id, name, department, quantity) VALUES (?, 'Milk', 'Dairy & Eggs', 1)", userA)
	listID := createTestSavedList(t, server, userA, "Weekly", []itemData{
		{Name: "Milk", Department: "Dairy & Eggs", Quantity: 1},
		{Name: "Eggs", Department: "Dairy & Eggs", Quantity: 12},
	})

	// /load: success and added (items processed, kept or added).
	body := parseJSON(l27Load(t, server, cookieA, listID, ""))
	if body["success"] != true || body["added"] != float64(2) {
		t.Errorf("/load reply = %v, want success=true added=2", body)
	}
	if len(body) != 2 {
		t.Errorf("/load reply keys = %v, want exactly success and added", body)
	}

	// add-to-list: success, added, already_on_list, message in the same format.
	server.db.Exec("INSERT INTO list_items (user_id, name, department, quantity) VALUES (?, 'Milk', 'Dairy & Eggs', 1)", userB)
	code := l27ShareCode(t, server, cookieA, listID)
	body = parseJSON(l27SharedAdd(t, server, cookieB, code))
	if body["success"] != true || body["added"] != float64(1) || body["already_on_list"] != float64(1) || body["message"] != "Added 1 items, 1 already on list" {
		t.Errorf("add-to-list reply = %v", body)
	}
	if len(body) != 4 {
		t.Errorf("add-to-list reply keys = %v, want 4", body)
	}
	body = parseJSON(l27SharedAdd(t, server, cookieB, code))
	if body["added"] != float64(0) || body["already_on_list"] != float64(2) || body["message"] != "Added 0 items, 2 already on list" {
		t.Errorf("second add-to-list reply = %v", body)
	}
}
