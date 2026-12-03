package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// LST-11: PATCH /api/list/{id} records history only for an item the caller's
// household owns, and caps field lengths.

func l26ItemNotes(t *testing.T, server *Server, itemID int64) (string, string) {
	t.Helper()
	var name, notes string
	if err := server.db.QueryRow("SELECT name, COALESCE(notes,'') FROM list_items WHERE id = ?", itemID).Scan(&name, &notes); err != nil {
		t.Fatalf("read item: %v", err)
	}
	return name, notes
}

func TestListEdit_OtherHouseholdItem_NoHistoryRow(t *testing.T) {
	server := newTestServer(t)
	_, userA := loginUser(t, server, "5552610001")
	cookieX, _ := loginUser(t, server, "5552610002")
	itemID := createListItem(t, server.db, userA, "Milk", "Dairy & Eggs")

	rr := l26Patch(server, fmt.Sprintf("/api/list/%d", itemID), map[string]string{"notes": "x"}, cookieX)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404; body=%s", rr.Code, rr.Body.String())
	}
	if _, notes := l26ItemNotes(t, server, itemID); notes != "" {
		t.Errorf("notes = %q, want unchanged", notes)
	}
	if n := l26ModCount(t, server, itemID, ""); n != 0 {
		t.Errorf("item_modifications rows = %d, want 0", n)
	}
}

func TestListEdit_OwnItem_RecordsOneModification(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552610003")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")

	rr := l26Patch(server, fmt.Sprintf("/api/list/%d", itemID), map[string]string{"notes": "2%"}, cookie)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d, body=%s", rr.Code, rr.Body.String())
	}
	if _, notes := l26ItemNotes(t, server, itemID); notes != "2%" {
		t.Errorf("notes = %q, want 2%%", notes)
	}
	if n := l26ModCount(t, server, itemID, "updated"); n != 1 {
		t.Errorf("'updated' rows = %d, want 1", n)
	}
}

func TestListEdit_HouseholdMemberCanEdit(t *testing.T) {
	server := newTestServer(t)
	_, userA := loginUser(t, server, "5552610004")
	cookieB, userB := loginUser(t, server, "5552610005")
	l26JoinHousehold(t, server, userA, userB)
	itemID := createListItem(t, server.db, userA, "Milk", "Dairy & Eggs")

	rr := l26Patch(server, fmt.Sprintf("/api/list/%d", itemID), map[string]string{"name": "Oat milk"}, cookieB)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d, body=%s", rr.Code, rr.Body.String())
	}
	if name, _ := l26ItemNotes(t, server, itemID); name != "Oat milk" {
		t.Errorf("name = %q, want Oat milk", name)
	}
}

func TestListEdit_NameTooLong400(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552610006")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")

	rr := l26Patch(server, fmt.Sprintf("/api/list/%d", itemID), map[string]string{"name": strings.Repeat("a", 201)}, cookie)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rr.Code)
	}
	if name, _ := l26ItemNotes(t, server, itemID); name != "Milk" {
		t.Errorf("name = %q, want unchanged", name)
	}
	if n := l26ModCount(t, server, itemID, ""); n != 0 {
		t.Errorf("item_modifications rows = %d, want 0", n)
	}
}

func TestListEdit_NotesTooLong400(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552610007")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")

	rr := l26Patch(server, fmt.Sprintf("/api/list/%d", itemID), map[string]string{"notes": strings.Repeat("n", 501)}, cookie)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rr.Code)
	}
	if _, notes := l26ItemNotes(t, server, itemID); notes != "" {
		t.Errorf("notes changed to %d bytes, want unchanged", len(notes))
	}
}

func TestListEdit_BrandAndSizeTooLong400(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552610008")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")

	for _, field := range []string{"brand", "size"} {
		rr := l26Patch(server, fmt.Sprintf("/api/list/%d", itemID), map[string]string{field: strings.Repeat("b", 101)}, cookie)
		if rr.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", field, rr.Code)
		}
	}
}

func TestListEdit_AtLimitsAccepted(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552610009")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")

	rr := l26Patch(server, fmt.Sprintf("/api/list/%d", itemID), map[string]string{
		"name":  strings.Repeat("a", 200),
		"brand": strings.Repeat("b", 100),
		"size":  strings.Repeat("s", 100),
		"notes": strings.Repeat("n", 500),
	}, cookie)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d, want 200; body=%s", rr.Code, rr.Body.String())
	}
}

func TestListEdit_SameEditTwice(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552610010")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	path := fmt.Sprintf("/api/list/%d", itemID)
	body := map[string]string{"name": "Whole milk", "notes": "gallon"}

	for i := 0; i < 2; i++ {
		rr := l26Patch(server, path, body, cookie)
		if rr.Code != http.StatusOK {
			t.Fatalf("call %d: status %d, body=%s", i+1, rr.Code, rr.Body.String())
		}
		item := l26Item(t, rr)
		if item.Name != "Whole milk" || item.Notes != "gallon" {
			t.Errorf("call %d: item = %q/%q", i+1, item.Name, item.Notes)
		}
	}
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM list_items WHERE user_id = ?", userID).Scan(&n)
	if n != 1 {
		t.Errorf("list_items rows = %d, want 1", n)
	}
}

func TestListEdit_Unauthenticated401(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "5552610011")
	itemID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")

	rr := l26Patch(server, fmt.Sprintf("/api/list/%d", itemID), map[string]string{"notes": "x"}, nil)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", rr.Code)
	}
	if n := l26ModCount(t, server, itemID, ""); n != 0 {
		t.Errorf("item_modifications rows = %d, want 0", n)
	}
}
