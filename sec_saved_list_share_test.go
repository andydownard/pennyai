package main

// Security review 2026-12-14, item 3. A saved-list share link read the saved
// list live and outlived the sharer's place in the household. It now shows a
// copy frozen at share time, records the household it was shared from, ends
// (410) once the sharer leaves that household, and is revoked when they
// leave. Its view is never cached, and saved-list links count against the
// same daily limit as list links.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// secShareSavedList has bob, alice's housemate, share alice's saved list
// ("Milk") and returns the link code.
func secShareSavedList(t *testing.T, server *Server) (bobCookie *http.Cookie, bobID, aliceID string, listID int, code string) {
	t.Helper()
	_, aliceID = loginUser(t, server, "sec-share-alice")
	bobCookie, bobID = loginUser(t, server, "sec-share-bob")
	moveToHousehold(t, server, bobID, userHouseholdID(t, server, aliceID))
	listID = createTestSavedList(t, server, aliceID, "Alice weekly", []itemData{{Name: "Milk", Quantity: 1}})
	rr := doRequest(server.handleSavedLists, "POST", "/api/saved-lists/"+itoa(listID)+"/share", nil, []*http.Cookie{bobCookie})
	if rr.Code != http.StatusCreated {
		t.Fatalf("bob shares alice's saved list: %d %s", rr.Code, rr.Body.String())
	}
	return bobCookie, bobID, aliceID, listID, parseJSON(rr)["code"].(string)
}

func secSharedGet(server *Server, code string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/api/shared/"+code, nil)
	rr := httptest.NewRecorder()
	server.handleSharedView(rr, req)
	return rr
}

func secSharedAction(server *Server, code, action string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/api/shared/"+code+"/"+action, nil)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	rr := httptest.NewRecorder()
	server.handleSharedView(rr, req)
	return rr
}

// The link shows the list as it was when shared: an item added afterwards
// never appears, to viewers or to a copy. The view is never cached.
func TestSec_SavedListShare_FrozenAtShareTime(t *testing.T) {
	server := newTestServer(t)
	_, _, _, listID, code := secShareSavedList(t, server)
	server.db.Exec("INSERT INTO saved_list_items (saved_list_id, name, notes, quantity) VALUES (?, 'Pregnancy test', 'private', 1)", listID)

	rr := secSharedGet(server, code)
	if rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), "Pregnancy test") || !strings.Contains(rr.Body.String(), "Milk") {
		t.Fatalf("view after a later edit: %d %s, want only the shared copy", rr.Code, rr.Body.String())
	}
	if cc := rr.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control %q, want no-store", cc)
	}

	carol, carolID := loginUser(t, server, "sec-share-carol")
	if rr := secSharedAction(server, code, "copy", carol); rr.Code != http.StatusCreated {
		t.Fatalf("copy: %d %s", rr.Code, rr.Body.String())
	}
	var n int
	server.db.QueryRow(`SELECT COUNT(*) FROM saved_list_items sli JOIN saved_lists sl ON sl.id = sli.saved_list_id
		WHERE sl.user_id = ? AND sli.name = 'Pregnancy test'`, carolID).Scan(&n)
	if n != 0 {
		t.Error("a copy took an item added after the link was made")
	}
	if rr := secSharedAction(server, code, "add-to-list", carol); rr.Code != http.StatusOK {
		t.Fatalf("add-to-list: %d %s", rr.Code, rr.Body.String())
	}
	server.db.QueryRow("SELECT COUNT(*) FROM list_items WHERE user_id = ? AND name = 'Pregnancy test'", carolID).Scan(&n)
	if n != 0 {
		t.Error("add-to-list took an item added after the link was made")
	}
}

// The review's confirming test, inverted: once the sharer leaves, the link is
// gone for viewing, copying and adding, and it stays gone if they come back.
func TestSec_SavedListShare_EndsWhenSharerLeaves(t *testing.T) {
	server := newTestServer(t)
	bobCookie, bobID, aliceID, _, code := secShareSavedList(t, server)
	aliceHousehold := userHouseholdID(t, server, aliceID)

	rr := doRequest(server.handleLeaveHousehold, "POST", "/api/settings/leave-household", nil, []*http.Cookie{bobCookie})
	if rr.Code != http.StatusOK || userHouseholdID(t, server, bobID) == aliceHousehold {
		t.Fatalf("bob leave: %d %s", rr.Code, rr.Body.String())
	}
	if rr := secSharedGet(server, code); rr.Code != http.StatusGone {
		t.Errorf("view after the sharer left: %d %s, want 410", rr.Code, rr.Body.String())
	}
	carol, _ := loginUser(t, server, "sec-share-carol2")
	for _, action := range []string{"copy", "add-to-list"} {
		if rr := secSharedAction(server, code, action, carol); rr.Code != http.StatusGone {
			t.Errorf("%s after the sharer left: %d, want 410", action, rr.Code)
		}
	}

	// Leaving revoked the link: it does not come back with the sharer.
	moveToHousehold(t, server, bobID, aliceHousehold)
	if rr := secSharedGet(server, code); rr.Code != http.StatusGone {
		t.Errorf("view after the sharer came back: %d, want 410 (revoked at leave)", rr.Code)
	}
}

// A saved-list link made before copies existed has none: 410, never the live list.
func TestSec_SavedListShare_LegacyLinkWithoutCopyGone(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "sec-share-legacy")
	listID := createTestSavedList(t, server, userID, "Old", []itemData{{Name: "Milk", Quantity: 1}})
	server.db.Exec("INSERT INTO shared_links (code, user_id, expires_at, saved_list_id) VALUES ('sec-legacy-code', ?, NOW() + INTERVAL '3 days', ?)", userID, listID)
	if rr := secSharedGet(server, "sec-legacy-code"); rr.Code != http.StatusGone {
		t.Errorf("legacy saved-list link: %d %s, want 410", rr.Code, rr.Body.String())
	}
}

// Saved-list links share the daily limit with list links.
func TestSec_SavedListShare_RateLimited(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "sec-share-many")
	listID := createTestSavedList(t, server, userID, "Many", []itemData{{Name: "Milk", Quantity: 1}})
	for i := 0; i < shareLinksPerUserPerDay; i++ {
		if rr := doRequest(server.handleShareList, "POST", "/api/list/share", nil, []*http.Cookie{cookie}); rr.Code != http.StatusCreated {
			t.Fatalf("list share %d: %d %s", i, rr.Code, rr.Body.String())
		}
	}
	rr := doRequest(server.handleSavedLists, "POST", "/api/saved-lists/"+itoa(listID)+"/share", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusTooManyRequests {
		t.Errorf("saved-list share past the daily limit: %d, want 429", rr.Code)
	}
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM shared_links WHERE saved_list_id = ?", listID).Scan(&n)
	if n != 0 {
		t.Errorf("%d saved-list links made past the limit", n)
	}
}
