package main

// LST-4 (L17-share-invite): POST /api/list/share mints household invites only
// under the inviter's daily cap, a double tap reuses one invite, shares are
// capped at 30 a day, and GET /api/shared/{code} hands the invite code only to
// signed-in viewers and only while the invite can still be used.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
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

// siStoredInvite returns shared_links.invite_code for a share code.
func siStoredInvite(t *testing.T, server *Server, shareCode string) string {
	t.Helper()
	var inv string
	if err := server.db.QueryRow("SELECT COALESCE(invite_code,'') FROM shared_links WHERE code = ?", shareCode).Scan(&inv); err != nil {
		t.Fatalf("read shared_links: %v", err)
	}
	return inv
}

func siCount(t *testing.T, server *Server, query string, args ...interface{}) int {
	t.Helper()
	var n int
	if err := server.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

func siInviteCount(t *testing.T, server *Server, userID string) int {
	return siCount(t, server, "SELECT COUNT(*) FROM invites WHERE created_by = ?", userID)
}

// siAgeShares moves every share of userID two minutes into the past, so the
// next share is not a double tap.
func siAgeShares(t *testing.T, server *Server, userID string) {
	t.Helper()
	if _, err := server.db.Exec("UPDATE shared_links SET created_at = NOW() - INTERVAL '2 minutes' WHERE user_id = ?", userID); err != nil {
		t.Fatalf("age shares: %v", err)
	}
}

func siJoin(server *Server, cookie *http.Cookie, code string) *httptest.ResponseRecorder {
	return doRequest(server.handleJoin, "POST", "/api/join", map[string]string{"code": code}, []*http.Cookie{cookie})
}

func siKeys(m map[string]interface{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Five rapid taps on "Share my list" mint one invite; every link carries it.
func TestShareList_RapidTapsReuseOneInvite(t *testing.T) {
	server := newTestServer(t)
	cookie, userA := loginUser(t, server, "5551700001")

	var codes []string
	for i := 0; i < 5; i++ {
		codes = append(codes, siShare(t, server, cookie))
	}
	if n := siInviteCount(t, server, userA); n != 1 {
		t.Fatalf("five rapid shares minted %d invites, want 1", n)
	}
	first := siStoredInvite(t, server, codes[0])
	if first == "" {
		t.Fatal("first share stored no invite_code")
	}
	for _, c := range codes[1:] {
		if got := siStoredInvite(t, server, c); got != first {
			t.Errorf("share %s carries invite %q, want %q", c, got, first)
		}
	}
}

// C1: two links sent a minute apart to two people are both joinable.
func TestShareList_SeparateSharesAreBothJoinable(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5551700011")
	cookieB, _ := loginUser(t, server, "5551700012")
	cookieC, userC := loginUser(t, server, "5551700013")
	createListItem(t, server.db, userA, "Milk", "Dairy & Eggs")

	link1 := siShare(t, server, cookieA)
	siAgeShares(t, server, userA)
	link2 := siShare(t, server, cookieA)

	inv1, inv2 := siStoredInvite(t, server, link1), siStoredInvite(t, server, link2)
	if inv1 == "" || inv2 == "" || inv1 == inv2 {
		t.Fatalf("want two distinct invites, got %q and %q", inv1, inv2)
	}

	if rr := siJoin(server, cookieB, inv1); rr.Code != http.StatusOK {
		t.Fatalf("B joins with link 1: want 200, got %d: %s", rr.Code, rr.Body.String())
	}

	rr := siView(server, link2, cookieC)
	if rr.Code != http.StatusOK {
		t.Fatalf("C views link 2: want 200, got %d", rr.Code)
	}
	got, _ := parseJSON(rr)["invite_code"].(string)
	if got == "" {
		t.Fatalf("C (signed in) got no invite_code on link 2: %s", rr.Body.String())
	}
	if rr := siJoin(server, cookieC, got); rr.Code != http.StatusOK {
		t.Fatalf("C joins with link 2: want 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if getUserHouseholdID(server.db, userC) != getUserHouseholdID(server.db, userA) {
		t.Error("C is not in A's household after joining through link 2")
	}
}

// Five parallel shares by one user mint one invite.
func TestShareList_ConcurrentSharesMintOneInvite(t *testing.T) {
	server := newTestServer(t)
	cookie, userA := loginUser(t, server, "5551700021")

	var wg sync.WaitGroup
	statuses := make([]int, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rr := doRequest(server.handleShareList, "POST", "/api/list/share", nil, []*http.Cookie{cookie})
			statuses[i] = rr.Code
		}(i)
	}
	wg.Wait()
	for i, st := range statuses {
		if st != http.StatusCreated {
			t.Errorf("share %d: want 201, got %d", i, st)
		}
	}
	if n := siInviteCount(t, server, userA); n != 1 {
		t.Fatalf("five parallel shares minted %d invites, want 1", n)
	}
	if n := siCount(t, server, "SELECT COUNT(DISTINCT invite_code) FROM shared_links WHERE user_id = ?", userA); n != 1 {
		t.Errorf("five parallel shares carry %d distinct invite codes, want 1", n)
	}
}

// With every invite of the day spent through Settings, a share mints none,
// stores no invite and its public view is read-only.
func TestShareList_DoesNotBypassInviteCap(t *testing.T) {
	server := newTestServer(t)
	cookie, userA := loginUser(t, server, "5551700031")
	createListItem(t, server.db, userA, "Eggs", "Dairy & Eggs")

	for i := 0; i < inviteLinksPerInviterPerDay; i++ {
		rr := doRequest(server.handleInvite, "POST", "/api/settings/invite", nil, []*http.Cookie{cookie})
		if rr.Code != http.StatusOK {
			t.Fatalf("invite %d: want 200, got %d", i, rr.Code)
		}
	}
	if _, err := server.db.Exec("UPDATE invites SET expires_at = NOW() - INTERVAL '1 hour' WHERE created_by = ?", userA); err != nil {
		t.Fatal(err)
	}
	before := siInviteCount(t, server, userA)

	code := siShare(t, server, cookie)
	if n := siInviteCount(t, server, userA); n != before {
		t.Fatalf("share past the cap minted an invite: %d -> %d", before, n)
	}
	if inv := siStoredInvite(t, server, code); inv != "" {
		t.Fatalf("share past the cap stored invite_code %q, want ''", inv)
	}

	rr := siView(server, code, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("anonymous view: want 200, got %d", rr.Code)
	}
	resp := parseJSON(rr)
	if items, _ := resp["items"].([]interface{}); len(items) != 1 {
		t.Errorf("anonymous view: want 1 item, got %v", resp["items"])
	}
	if _, ok := resp["invite_code"]; ok {
		t.Error("anonymous view of an over-cap share carries invite_code")
	}
	if _, ok := resp["can_join"]; ok {
		t.Error("anonymous view of an over-cap share carries can_join")
	}
}

// Past the cap, a share reuses the sharer's latest live share invite.
func TestShareList_OverCapReusesLatestShareInvite(t *testing.T) {
	server := newTestServer(t)
	cookie, userA := loginUser(t, server, "5551700041")

	first := siShare(t, server, cookie)
	firstInv := siStoredInvite(t, server, first)
	if firstInv == "" {
		t.Fatal("first share stored no invite")
	}
	for i := 0; i < inviteLinksPerInviterPerDay-1; i++ {
		rr := doRequest(server.handleInvite, "POST", "/api/settings/invite", nil, []*http.Cookie{cookie})
		if rr.Code != http.StatusOK {
			t.Fatalf("invite %d: want 200, got %d", i, rr.Code)
		}
	}
	// The cap is now reached, counted together with Settings invites.
	rr := doRequest(server.handleInvite, "POST", "/api/settings/invite", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("eleventh invite: want 429, got %d", rr.Code)
	}
	siAgeShares(t, server, userA)
	before := siInviteCount(t, server, userA)

	second := siShare(t, server, cookie)
	if n := siInviteCount(t, server, userA); n != before {
		t.Fatalf("over-cap share minted an invite: %d -> %d", before, n)
	}
	if got := siStoredInvite(t, server, second); got != firstInv {
		t.Fatalf("over-cap share stored %q, want the live share invite %q", got, firstInv)
	}
}

// Past the cap, a share never borrows an invite made in Settings.
func TestShareList_OverCapNeverReusesSettingsInvite(t *testing.T) {
	server := newTestServer(t)
	cookie, userA := loginUser(t, server, "5551700051")

	for i := 0; i < inviteLinksPerInviterPerDay; i++ {
		rr := doRequest(server.handleInvite, "POST", "/api/settings/invite", nil, []*http.Cookie{cookie})
		if rr.Code != http.StatusOK {
			t.Fatalf("invite %d: want 200, got %d", i, rr.Code)
		}
	}
	code := siShare(t, server, cookie)
	if inv := siStoredInvite(t, server, code); inv != "" {
		t.Fatalf("over-cap share stored %q; it must not reuse a Settings invite", inv)
	}
	if n := siInviteCount(t, server, userA); n != inviteLinksPerInviterPerDay {
		t.Errorf("invites = %d, want %d", n, inviteLinksPerInviterPerDay)
	}
}

// A share never hands out the invite the user made in Settings for someone.
func TestShareList_DoesNotReuseSettingsInvite(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := loginUser(t, server, "5551700061")
	cookieB, _ := loginUser(t, server, "5551700062")
	cookieC, userC := loginUser(t, server, "5551700063")

	rr := doRequest(server.handleInvite, "POST", "/api/settings/invite", nil, []*http.Cookie{cookieA})
	if rr.Code != http.StatusOK {
		t.Fatalf("settings invite: %d", rr.Code)
	}
	settingsCode, _ := parseJSON(rr)["code"].(string)

	share := siShare(t, server, cookieA)
	shareInv := siStoredInvite(t, server, share)
	if shareInv == "" || shareInv == settingsCode {
		t.Fatalf("share invite %q must be its own, not the Settings code %q", shareInv, settingsCode)
	}
	if rr := siJoin(server, cookieB, shareInv); rr.Code != http.StatusOK {
		t.Fatalf("B joins through the share: %d %s", rr.Code, rr.Body.String())
	}
	if n := siCount(t, server, "SELECT COUNT(*) FROM invites WHERE code = ? AND used_by IS NULL", settingsCode); n != 1 {
		t.Fatal("the Settings invite was used by the share join")
	}
	if rr := siJoin(server, cookieC, settingsCode); rr.Code != http.StatusOK {
		t.Fatalf("C joins with the Settings invite: %d %s", rr.Code, rr.Body.String())
	}
	_ = userC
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
	invBefore := siInviteCount(t, server, userA)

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
	if n := siInviteCount(t, server, userA); n != invBefore {
		t.Errorf("429 changed invites: %d -> %d", invBefore, n)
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

// LST-4 step 4 and C6: an anonymous viewer gets the list and can_join, never
// the invite code anywhere in the body.
func TestSharedView_AnonymousGetsNoInviteCode(t *testing.T) {
	server := newTestServer(t)
	cookie, userA := loginUser(t, server, "5551700101")
	server.db.Exec("UPDATE users SET name = 'Alice' WHERE id = ?", userA)
	itemID := createListItem(t, server.db, userA, "Milk", "Dairy & Eggs")
	server.db.Exec("UPDATE list_items SET brand = 'Horizon', quantity = 2 WHERE id = ?", itemID)

	code := siShare(t, server, cookie)
	inv := siStoredInvite(t, server, code)
	if inv == "" {
		t.Fatal("share stored no invite")
	}

	rr := siView(server, code, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("anonymous view: want 200, got %d", rr.Code)
	}
	if strings.Contains(rr.Body.String(), inv) {
		t.Fatal("anonymous response body contains the invite code")
	}
	resp := parseJSON(rr)
	if got, want := strings.Join(siKeys(resp), ","), "can_join,expires_at,items,sharer_name"; got != want {
		t.Errorf("anonymous keys = %s, want %s", got, want)
	}
	if resp["can_join"] != true {
		t.Errorf("can_join = %v, want true", resp["can_join"])
	}
	if resp["sharer_name"] != "Alice" {
		t.Errorf("sharer_name = %v", resp["sharer_name"])
	}
	items, _ := resp["items"].([]interface{})
	if len(items) != 1 {
		t.Fatalf("items = %v", resp["items"])
	}
	item := items[0].(map[string]interface{})
	if got, want := strings.Join(siKeys(item), ","), "brand,checked,department,name,quantity"; got != want {
		t.Errorf("item keys = %s, want %s", got, want)
	}
}

// Signed-in viewers keep every older key, get the code and can join with it.
func TestSharedView_SignedInViewerGetsInviteCodeAndCanJoin(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5551700111")
	cookieB, userB := loginUser(t, server, "5551700112")
	createListItem(t, server.db, userA, "Bread", "Bakery & Deli")

	code := siShare(t, server, cookieA)
	inv := siStoredInvite(t, server, code)

	rr := siView(server, code, cookieB)
	if rr.Code != http.StatusOK {
		t.Fatalf("signed-in view: want 200, got %d", rr.Code)
	}
	resp := parseJSON(rr)
	for _, k := range []string{"items", "sharer_name", "expires_at", "invite_code", "can_join"} {
		if _, ok := resp[k]; !ok {
			t.Errorf("signed-in view lacks %q", k)
		}
	}
	if len(resp) != 5 {
		t.Errorf("signed-in keys = %v; can_join is the only key added", siKeys(resp))
	}
	if resp["invite_code"] != inv {
		t.Fatalf("invite_code = %v, want %q", resp["invite_code"], inv)
	}
	if resp["can_join"] != true {
		t.Errorf("can_join = %v", resp["can_join"])
	}
	if rr := siJoin(server, cookieB, inv); rr.Code != http.StatusOK {
		t.Fatalf("join: want 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if getUserHouseholdID(server.db, userB) != getUserHouseholdID(server.db, userA) {
		t.Error("B is not in A's household")
	}
}

// A share with no invite offers neither key.
func TestSharedView_NoInviteOffersNoJoin(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5551700121")
	cookieB, _ := loginUser(t, server, "5551700122")
	createListItem(t, server.db, userA, "Rice", "Pantry")

	code := siShare(t, server, cookieA)
	server.db.Exec("UPDATE shared_links SET invite_code = '' WHERE code = ?", code)

	for _, c := range []*http.Cookie{nil, cookieB} {
		resp := parseJSON(siView(server, code, c))
		if _, ok := resp["invite_code"]; ok {
			t.Errorf("cookie=%v: invite_code present", c != nil)
		}
		if _, ok := resp["can_join"]; ok {
			t.Errorf("cookie=%v: can_join present", c != nil)
		}
	}
}

func siAssertNoJoinOffer(t *testing.T, server *Server, code string, signedIn *http.Cookie) {
	t.Helper()
	rr := siView(server, code, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("anonymous view: want 200, got %d", rr.Code)
	}
	resp := parseJSON(rr)
	if _, ok := resp["can_join"]; ok {
		t.Error("anonymous view still offers can_join")
	}
	if items, _ := resp["items"].([]interface{}); len(items) == 0 {
		t.Error("anonymous view lost the items")
	}
	rr = siView(server, code, signedIn)
	if rr.Code != http.StatusOK {
		t.Fatalf("signed-in view: want 200, got %d", rr.Code)
	}
	resp = parseJSON(rr)
	if _, ok := resp["invite_code"]; ok {
		t.Error("signed-in view still offers invite_code")
	}
	if _, ok := resp["can_join"]; ok {
		t.Error("signed-in view still offers can_join")
	}
}

// C2: once the invite is used, the link no longer offers a join.
func TestSharedView_UsedInviteOffersNoJoin(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5551700131")
	cookieB, _ := loginUser(t, server, "5551700132")
	cookieC, _ := loginUser(t, server, "5551700133")
	createListItem(t, server.db, userA, "Apples", "Produce")

	code := siShare(t, server, cookieA)
	if rr := siJoin(server, cookieB, siStoredInvite(t, server, code)); rr.Code != http.StatusOK {
		t.Fatalf("B join: %d", rr.Code)
	}
	siAssertNoJoinOffer(t, server, code, cookieC)
}

// C2: once the invite expires, the link no longer offers a join.
func TestSharedView_ExpiredInviteOffersNoJoin(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5551700141")
	cookieC, _ := loginUser(t, server, "5551700142")
	createListItem(t, server.db, userA, "Pears", "Produce")

	code := siShare(t, server, cookieA)
	server.db.Exec("UPDATE invites SET expires_at = NOW() - INTERVAL '1 minute' WHERE code = ?", siStoredInvite(t, server, code))
	siAssertNoJoinOffer(t, server, code, cookieC)
}

// The response varies by cookie, so it must not be cached.
func TestSharedView_CacheHeaders(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5551700151")
	cookieB, _ := loginUser(t, server, "5551700152")
	createListItem(t, server.db, userA, "Tea", "Beverages")
	code := siShare(t, server, cookieA)

	for _, c := range []*http.Cookie{nil, cookieB} {
		rr := siView(server, code, c)
		if got := rr.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("cookie=%v: Cache-Control = %q, want no-store", c != nil, got)
		}
		if got := rr.Header().Get("Vary"); !strings.Contains(got, "Cookie") {
			t.Errorf("cookie=%v: Vary = %q, want Cookie", c != nil, got)
		}
	}
}

// A stale or garbage cookie is treated as anonymous, never 401.
func TestSharedView_StaleCookieIsAnonymous(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5551700161")
	createListItem(t, server.db, userA, "Salt", "Pantry")
	code := siShare(t, server, cookieA)
	inv := siStoredInvite(t, server, code)

	rr := siView(server, code, &http.Cookie{Name: "session", Value: "garbage-token"})
	if rr.Code != http.StatusOK {
		t.Fatalf("stale cookie: want 200, got %d", rr.Code)
	}
	if strings.Contains(rr.Body.String(), inv) {
		t.Fatal("stale-cookie response contains the invite code")
	}
	resp := parseJSON(rr)
	if items, _ := resp["items"].([]interface{}); len(items) != 1 {
		t.Errorf("items = %v", resp["items"])
	}
	if _, ok := resp["invite_code"]; ok {
		t.Error("stale cookie got invite_code")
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
