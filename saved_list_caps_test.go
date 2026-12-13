package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// LST-19: saved-list create and merge bound their item counts and name length.

func l26SavedItems(n int) []map[string]string {
	items := make([]map[string]string, n)
	for i := range items {
		items[i] = map[string]string{"name": fmt.Sprintf("Item %d", i), "department": "Pantry"}
	}
	return items
}

func l26CountSavedLists(t *testing.T, server *Server, userID string) int {
	t.Helper()
	var n int
	if err := server.db.QueryRow("SELECT COUNT(*) FROM saved_lists WHERE user_id = ?", userID).Scan(&n); err != nil {
		t.Fatalf("count saved_lists: %v", err)
	}
	return n
}

func TestSavedListsCreate_TooManyItems400(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552630001")

	rr := doRequest(server.handleSavedLists, "POST", "/api/saved-lists",
		map[string]interface{}{"name": "Big", "items": l26SavedItems(501)}, []*http.Cookie{cookie})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rr.Code)
	}
	if n := l26CountSavedLists(t, server, userID); n != 0 {
		t.Errorf("saved_lists rows = %d, want 0", n)
	}
}

func TestSavedListsCreate_AtLimitAccepted(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552630002")

	rr := doRequest(server.handleSavedLists, "POST", "/api/saved-lists",
		map[string]interface{}{"name": "Big", "items": l26SavedItems(500)}, []*http.Cookie{cookie})
	if rr.Code != http.StatusCreated {
		t.Fatalf("status %d, want 201; body=%s", rr.Code, rr.Body.String())
	}
	if n := l26CountSavedLists(t, server, userID); n != 1 {
		t.Errorf("saved_lists rows = %d, want 1", n)
	}
}

func TestSavedListsCreate_NameTooLong400(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552630003")

	rr := doRequest(server.handleSavedLists, "POST", "/api/saved-lists",
		map[string]interface{}{"name": strings.Repeat("n", 201), "items": l26SavedItems(1)}, []*http.Cookie{cookie})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rr.Code)
	}
	if n := l26CountSavedLists(t, server, userID); n != 0 {
		t.Errorf("saved_lists rows = %d, want 0", n)
	}
}

func TestSavedListsCreate_LongItemNameSkipped(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5552630004")

	items := []map[string]string{{"name": strings.Repeat("x", 201)}, {"name": "Milk"}}
	rr := doRequest(server.handleSavedLists, "POST", "/api/saved-lists",
		map[string]interface{}{"name": "Weekly", "items": items}, []*http.Cookie{cookie})
	if rr.Code != http.StatusCreated {
		t.Fatalf("status %d, want 201; body=%s", rr.Code, rr.Body.String())
	}
	if got, _ := parseJSON(rr)["item_count"].(float64); got != 1 {
		t.Errorf("item_count = %v, want 1", got)
	}
}

func TestSavedListsCreate_Unauthenticated401(t *testing.T) {
	server := newTestServer(t)
	rr := doRequest(server.handleSavedLists, "POST", "/api/saved-lists",
		map[string]interface{}{"name": "Weekly", "items": l26SavedItems(1)}, nil)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", rr.Code)
	}
}

func TestSavedListMerge_TooManyItems400(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552630005")
	result, err := server.db.Exec("INSERT INTO saved_lists (user_id, name) VALUES (?, ?)", userID, "Weekly")
	if err != nil {
		t.Fatalf("create saved list: %v", err)
	}
	listID, _ := result.LastInsertId()
	server.db.Exec("INSERT INTO saved_list_items (saved_list_id, name, department) VALUES (?, ?, ?)", listID, "Milk", "Dairy")

	rr := doRequest(server.handleSavedLists, "POST", fmt.Sprintf("/api/saved-lists/%d/merge", listID),
		map[string]interface{}{"items": l26SavedItems(501)}, []*http.Cookie{cookie})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rr.Code)
	}
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM saved_list_items WHERE saved_list_id = ?", listID).Scan(&n)
	if n != 1 {
		t.Errorf("saved_list_items rows = %d, want 1 (unchanged)", n)
	}
}

func TestSavedListMerge_LongItemNameSkipped(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552630006")
	result, _ := server.db.Exec("INSERT INTO saved_lists (user_id, name) VALUES (?, ?)", userID, "Weekly")
	listID, _ := result.LastInsertId()

	rr := doRequest(server.handleSavedLists, "POST", fmt.Sprintf("/api/saved-lists/%d/merge", listID),
		map[string]interface{}{"items": []map[string]string{{"name": strings.Repeat("x", 201)}, {"name": "Eggs"}}},
		[]*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rr.Code)
	}
	if got, _ := parseJSON(rr)["added"].(float64); got != 1 {
		t.Errorf("added = %v, want 1", got)
	}
}
