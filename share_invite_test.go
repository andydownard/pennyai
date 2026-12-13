package main

// POST /api/list/share makes a read-only link to a frozen copy of the list
// (FIX_LIST row 6, Build requirement 1). It never mints, stores or returns a
// household invite, for anyone, signed in or not: joining a household goes
// only through the explicit invite path. Shares are capped at 30 a day.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
)

const shareCapMessage = "You've shared a lot of links today. Try again tomorrow."

// siShare posts /api/list/share for cookie and returns the share code.
func siShare(t *testing.T, server *Server, cookie *http.Cookie) string {
	t.Helper()
	rr := doRequest(server.handleShareList, "POST", "/api/list/share", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusCreated {
		t.Fatalf("share: want 201, got %d: %s", rr.Code, rr.Body.String())
	}
	code, _ := parseJSON(rr)["code"].(string)
	if code == "" {
		t.Fatalf("share: no code in %s", rr.Body.String())
	}
	return code
}

// siView GETs /api/shared/{code}, with cookie when it is not nil.
func siView(server *Server, code string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/api/shared/"+code, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rr := httptest.NewRecorder()
	server.handleSharedView(rr, req)
	return rr
}

func siCount(t *testing.T, server *Server, query string, args ...interface{}) int {
	t.Helper()
	var n int
	if err := server.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

func siKeys(m map[string]interface{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// A share mints no invite and stores none, even when the sharer is in a
// household with someone.
func TestShareList_MintsNoInvite(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5551700011")
	cookieB, _ := loginUser(t, server, "5551700012")
	// B joins A's household through the explicit invite path.
	rr := doRequest(server.handleInvite, "POST", "/api/settings/invite", map[string]string{}, []*http.Cookie{cookieA})
	inv, _ := parseJSON(rr)["code"].(string)
	if rr := doRequest(server.handleJoin, "POST", "/api/join", map[string]interface{}{"code": inv}, []*http.Cookie{cookieB}); rr.Code != http.StatusOK {
		t.Fatalf("explicit invite join: %d %s", rr.Code, rr.Body.String())
	}
	invitesBefore := siCount(t, server, "SELECT COUNT(*) FROM invites WHERE created_by = ?", userA)

	for i := 0; i < 3; i++ {
		siShare(t, server, cookieA)
	}
	if n := siCount(t, server, "SELECT COUNT(*) FROM invites WHERE created_by = ?", userA); n != invitesBefore {
		t.Errorf("shares minted invites: %d -> %d", invitesBefore, n)
	}
	if n := siCount(t, server, "SELECT COUNT(*) FROM shared_links WHERE COALESCE(invite_code, '') <> ''"); n != 0 {
		t.Errorf("%d share links store an invite", n)
	}
}

// C5: thirty shares a day answer 201, the 31st answers 429 and writes nothing.
func TestShareList_RateLimited(t *testing.T) {
	server := newTestServer(t)
	cookie, userA := loginUser(t, server, "5551700071")

	for i := 0; i < 30; i++ {
		rr := doRequest(server.handleShareList, "POST", "/api/list/share", nil, []*http.Cookie{cookie})
		if rr.Code != http.StatusCreated {
			t.Fatalf("share %d: want 201, got %d", i+1, rr.Code)
		}
	}

	rr := doRequest(server.handleShareList, "POST", "/api/list/share", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("31st share: want 429, got %d", rr.Code)
	}
	var body map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil || len(body) != 1 || body["error"] != shareCapMessage {
		t.Fatalf("31st share body = %s, want exactly {\"error\":%q}", rr.Body.String(), shareCapMessage)
	}
	if n := siCount(t, server, "SELECT COUNT(*) FROM shared_links WHERE user_id = ?", userA); n != 30 {
		t.Errorf("shared_links rows = %d, want 30", n)
	}
}

// C5: user B's shares are unaffected by A reaching the cap.
func TestShareList_CapIsPerUser(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := loginUser(t, server, "5551700081")
	cookieB, _ := loginUser(t, server, "5551700082")

	for i := 0; i < 30; i++ {
		siShare(t, server, cookieA)
	}
	if rr := doRequest(server.handleShareList, "POST", "/api/list/share", nil, []*http.Cookie{cookieA}); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("A's 31st share: want 429, got %d", rr.Code)
	}
	siShare(t, server, cookieB)
}

// Auth: no session answers 401, writes nothing and spends no allowance.
func TestShareList_Unauthenticated401(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5551700091")

	for i := 0; i < 5; i++ {
		if rr := doRequest(server.handleShareList, "POST", "/api/list/share", nil, nil); rr.Code != http.StatusUnauthorized {
			t.Fatalf("no cookie: want 401, got %d", rr.Code)
		}
		stale := &http.Cookie{Name: "session", Value: "not-a-real-session"}
		if rr := doRequest(server.handleShareList, "POST", "/api/list/share", nil, []*http.Cookie{stale}); rr.Code != http.StatusUnauthorized {
			t.Fatalf("stale cookie: want 401, got %d", rr.Code)
		}
	}
	if n := siCount(t, server, "SELECT COUNT(*) FROM shared_links"); n != 0 {
		t.Fatalf("unauthenticated shares wrote %d rows", n)
	}
	for i := 0; i < 30; i++ {
		siShare(t, server, cookie)
	}
}

// Every viewer, anonymous, signed in or with a stale cookie, gets the same
// read-only body: items, sharer name and expiry, never a join.
func TestSharedView_SameReadOnlyBodyForEveryViewer(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5551700101")
	cookieB, _ := loginUser(t, server, "5551700102")
	server.db.Exec("UPDATE users SET name = 'Alice' WHERE id = ?", userA)
	itemID := createListItem(t, server.db, userA, "Milk", "Dairy & Eggs")
	server.db.Exec("UPDATE list_items SET brand = 'Horizon', quantity = 2 WHERE id = ?", itemID)
	code := siShare(t, server, cookieA)

	viewers := map[string]*http.Cookie{
		"anonymous": nil,
		"signed in": cookieB,
		"stale":     {Name: "session", Value: "garbage-token"},
	}
	for name, c := range viewers {
		rr := siView(server, code, c)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s: want 200, got %d", name, rr.Code)
		}
		if got := rr.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control = %q, want no-store", name, got)
		}
		resp := parseJSON(rr)
		if got, want := strings.Join(siKeys(resp), ","), "expires_at,items,sharer_name"; got != want {
			t.Errorf("%s: keys = %s, want %s", name, got, want)
		}
		if resp["sharer_name"] != "Alice" {
			t.Errorf("%s: sharer_name = %v", name, resp["sharer_name"])
		}
		items, _ := resp["items"].([]interface{})
		if len(items) != 1 {
			t.Fatalf("%s: items = %v", name, resp["items"])
		}
		item := items[0].(map[string]interface{})
		if got, want := strings.Join(siKeys(item), ","), "brand,checked,department,name,quantity"; got != want {
			t.Errorf("%s: item keys = %s, want %s", name, got, want)
		}
	}
}

// C7: the saved-list share response keeps exactly its old key set.
func TestSharedView_SavedListShareUnchanged(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5551700171")
	listID := createTestSavedList(t, server, userID, "Weekly", []itemData{
		{Name: "Milk", Brand: "Organic Valley", Department: "Dairy", Quantity: 2},
	})
	rr := doRequest(server.handleSavedLists, "POST", "/api/saved-lists/"+itoa(listID)+"/share", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusCreated {
		t.Fatalf("share saved list: %d", rr.Code)
	}
	code := parseJSON(rr)["code"].(string)

	want := "expires_at,items,list_name,saved_list_id,sharer_name,type"
	for _, c := range []*http.Cookie{nil, cookie} {
		rr := siView(server, code, c)
		if rr.Code != http.StatusOK {
			t.Fatalf("view: %d", rr.Code)
		}
		if got := strings.Join(siKeys(parseJSON(rr)), ","); got != want {
			t.Errorf("cookie=%v: saved-list keys = %s, want %s", c != nil, got, want)
		}
	}
}
