package main

// Lane privacy-trust: FIX_LIST rows 6, 7, 14, 15, 16 and 48, and Build
// requirements 1, 4 and 6.

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// ptUser inserts a user with the given sponsored-deals and learning settings
// and returns a session cookie for them.
func ptUser(t *testing.T, server *Server, id string, deals, learning int) []*http.Cookie {
	t.Helper()
	if _, err := server.db.Exec("INSERT INTO users (id, name, penny_slider, penny_deals, penny_autotune) VALUES (?, ?, 50, ?, ?)",
		id, "Name "+id, deals, learning); err != nil {
		t.Fatalf("insert user %s: %v", id, err)
	}
	token, err := server.sessions.CreateSession(id, "", "test")
	if err != nil {
		t.Fatalf("session for %s: %v", id, err)
	}
	return []*http.Cookie{{Name: "session", Value: token}}
}

func ptCount(t *testing.T, server *Server, query string, args ...interface{}) int {
	t.Helper()
	var n int
	if err := server.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// =============================================================================
// Row 6 / Build req 1: frozen share copy, never an invite
// =============================================================================

func ptShare(t *testing.T, server *Server, cookies []*http.Cookie) string {
	t.Helper()
	rr := doRequest(server.handleShareList, "POST", "/api/list/share", nil, cookies)
	if rr.Code != http.StatusCreated {
		t.Fatalf("share: got %d: %s", rr.Code, rr.Body.String())
	}
	return parseJSON(rr)["code"].(string)
}

func ptItemNames(m map[string]interface{}) []string {
	var names []string
	items, _ := m["items"].([]interface{})
	for _, it := range items {
		names = append(names, it.(map[string]interface{})["name"].(string))
	}
	return names
}

func TestShareLink_ShowsFrozenCopy(t *testing.T) {
	server := newTestServer(t)
	cookies := ptUser(t, server, "pt-a", 0, 1)
	server.db.Exec("INSERT INTO list_items (id, user_id, name, department) VALUES (701, 'pt-a', 'Milk', 'Dairy & Eggs')")
	code := ptShare(t, server, cookies)

	// Edits after the share never reach the link.
	server.db.Exec("UPDATE list_items SET name = 'Secret Gift' WHERE id = 701")
	server.db.Exec("INSERT INTO list_items (user_id, name, department) VALUES ('pt-a', 'Pregnancy test', 'Health')")

	rr := doRequest(server.handleSharedView, "GET", "/api/shared/"+code, nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("view: got %d: %s", rr.Code, rr.Body.String())
	}
	names := ptItemNames(parseJSON(rr))
	if len(names) != 1 || names[0] != "Milk" {
		t.Errorf("shared items = %v, want the frozen [Milk]", names)
	}
}

func TestShareLink_NeverCarriesInvite(t *testing.T) {
	server := newTestServer(t)
	server.db.Exec("INSERT INTO households (id) VALUES (71)")
	cookies := ptUser(t, server, "pt-a", 0, 1)
	server.db.Exec("UPDATE users SET household_id = 71 WHERE id = 'pt-a'")
	server.db.Exec("INSERT INTO household_members (household_id, user_id, role) VALUES (71, 'pt-a', 'owner')")
	code := ptShare(t, server, cookies)

	if n := ptCount(t, server, "SELECT COUNT(*) FROM invites WHERE created_by = 'pt-a'"); n != 0 {
		t.Errorf("sharing minted %d household invites, want 0", n)
	}
	viewer := ptUser(t, server, "pt-viewer", 0, 1)
	for name, c := range map[string][]*http.Cookie{"signed in": viewer, "anonymous": nil} {
		rr := doRequest(server.handleSharedView, "GET", "/api/shared/"+code, nil, c)
		body := parseJSON(rr)
		if _, ok := body["invite_code"]; ok {
			t.Errorf("%s viewer got an invite_code: %s", name, rr.Body.String())
		}
		if _, ok := body["can_join"]; ok {
			t.Errorf("%s viewer got can_join: %s", name, rr.Body.String())
		}
	}
}

func TestShareLink_LegacyLinkWithoutCopyIsGone(t *testing.T) {
	server := newTestServer(t)
	ptUser(t, server, "pt-a", 0, 1)
	server.db.Exec("INSERT INTO list_items (user_id, name, department) VALUES ('pt-a', 'Milk', 'Dairy & Eggs')")
	server.db.Exec("INSERT INTO shared_links (code, user_id, expires_at) VALUES ('legacy-code', 'pt-a', NOW() + INTERVAL '1 day')")

	rr := doRequest(server.handleSharedView, "GET", "/api/shared/legacy-code", nil, nil)
	if rr.Code != http.StatusGone {
		t.Errorf("legacy link without a frozen copy: got %d, want 410: %s", rr.Code, rr.Body.String())
	}
}

// ptJoinSetup makes an inviter in household 81 with an invite, and a joiner
// in household 82, shared with a housemate when shared is true.
func ptJoinSetup(t *testing.T, server *Server, shared bool) []*http.Cookie {
	t.Helper()
	server.db.Exec("INSERT INTO households (id) VALUES (81), (82)")
	ptUser(t, server, "pt-inviter", 0, 1)
	joiner := ptUser(t, server, "pt-joiner", 0, 1)
	server.db.Exec("UPDATE users SET household_id = 81 WHERE id = 'pt-inviter'")
	server.db.Exec("UPDATE users SET household_id = 82 WHERE id = 'pt-joiner'")
	server.db.Exec("INSERT INTO household_members (household_id, user_id, role) VALUES (81, 'pt-inviter', 'owner'), (82, 'pt-joiner', 'owner')")
	if shared {
		ptUser(t, server, "pt-housemate", 0, 1)
		server.db.Exec("UPDATE users SET household_id = 82 WHERE id = 'pt-housemate'")
		server.db.Exec("INSERT INTO household_members (household_id, user_id, role) VALUES (82, 'pt-housemate', 'member')")
	}
	server.db.Exec("INSERT INTO invites (household_id, code, created_by, expires_at) VALUES (81, 'pt-invite', 'pt-inviter', NOW() + INTERVAL '1 day')")
	return joiner
}

func TestJoin_LeavingSharedHouseholdNeedsConfirm(t *testing.T) {
	server := newTestServer(t)
	joiner := ptJoinSetup(t, server, true)

	rr := doRequest(server.handleJoin, "POST", "/api/join", map[string]interface{}{"code": "pt-invite"}, joiner)
	if rr.Code != http.StatusConflict || parseJSON(rr)["needs_confirm"] != true {
		t.Fatalf("join without confirm: got %d %s, want 409 needs_confirm", rr.Code, rr.Body.String())
	}
	if hid := getUserHouseholdID(server.db, "pt-joiner"); hid != 82 {
		t.Errorf("unconfirmed join moved the joiner to household %d", hid)
	}
	if n := ptCount(t, server, "SELECT COUNT(*) FROM invites WHERE code = 'pt-invite' AND used_by IS NOT NULL"); n != 0 {
		t.Errorf("unconfirmed join used the invite")
	}

	rr = doRequest(server.handleJoin, "POST", "/api/join", map[string]interface{}{"code": "pt-invite", "confirm_leave": true}, joiner)
	if rr.Code != http.StatusOK {
		t.Fatalf("confirmed join: got %d %s", rr.Code, rr.Body.String())
	}
	if hid := getUserHouseholdID(server.db, "pt-joiner"); hid != 81 {
		t.Errorf("confirmed join: household = %d, want 81", hid)
	}
}

func TestJoin_SoloHouseholdJoinsWithoutConfirm(t *testing.T) {
	server := newTestServer(t)
	joiner := ptJoinSetup(t, server, false)
	rr := doRequest(server.handleJoin, "POST", "/api/join", map[string]interface{}{"code": "pt-invite"}, joiner)
	if rr.Code != http.StatusOK {
		t.Fatalf("solo join: got %d %s, want 200", rr.Code, rr.Body.String())
	}
}

// =============================================================================
// Row 7 + Row 48 / Build req 4: one eligibility rule for show, restore, accept
// =============================================================================

// ptSwapSetup makes user pt-s (deals as given) with item 801 "Jif Peanut
// Butter" and deal 880 (competitor "jif", allergen notes as given), and
// records the offer.
func ptSwapSetup(t *testing.T, server *Server, deals int, notes string) []*http.Cookie {
	t.Helper()
	cookies := ptUser(t, server, "pt-s", deals, 1)
	if _, err := server.db.Exec(`INSERT INTO brand_deals (id, competitor_product, offer_brand, offer_product, discount_cents, total_budget_cents, status, allergen_notes)
		VALUES (880, 'jif', 'Acme', 'Acme Sunflower Butter', 150, 100000, 'active', ?)`, notes); err != nil {
		t.Fatalf("insert deal: %v", err)
	}
	server.db.Exec("INSERT INTO list_items (id, user_id, name, brand, department, checked) VALUES (801, 'pt-s', 'Peanut Butter', 'Jif', 'Pantry & Dry Goods', 0)")
	seedSwapOffer(t, server, "pt-s", 880, 801)
	return cookies
}

func ptRestored(t *testing.T, server *Server, cookies []*http.Cookie) []interface{} {
	t.Helper()
	rr := doRequest(server.handleListSwaps, "GET", "/api/list/swaps", nil, cookies)
	if rr.Code != http.StatusOK {
		t.Fatalf("list swaps: got %d %s", rr.Code, rr.Body.String())
	}
	var out []interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode swaps: %v", err)
	}
	return out
}

func TestSwapRestore_ShowsEligibleOffer(t *testing.T) {
	server := newTestServer(t)
	cookies := ptSwapSetup(t, server, 1, "Free of top 9 allergens")
	if got := ptRestored(t, server, cookies); len(got) != 1 {
		t.Fatalf("eligible offer: restored %d swaps, want 1", len(got))
	}
}

func TestSwapRestore_WithholdsAfterAllergenDeclared(t *testing.T) {
	server := newTestServer(t)
	cookies := ptSwapSetup(t, server, 1, "Contains peanuts")
	server.db.Exec(`INSERT INTO user_dietary_profiles (user_id, allergens, diets) VALUES ('pt-s', '["peanut"]', '[]')`)
	if got := ptRestored(t, server, cookies); len(got) != 0 {
		t.Errorf("restore showed a swap that conflicts with a household allergen: %v", got)
	}
}

func TestSwapRestore_WithholdsWhenEvidenceMissing(t *testing.T) {
	server := newTestServer(t)
	cookies := ptSwapSetup(t, server, 1, "")
	server.db.Exec(`INSERT INTO user_dietary_profiles (user_id, allergens, diets) VALUES ('pt-s', '["soy"]', '[]')`)
	if got := ptRestored(t, server, cookies); len(got) != 0 {
		t.Errorf("restore showed a swap with no allergen notes to an allergic household: %v", got)
	}
}

func TestSwapRestore_WithholdsWhenSponsoredDealsOff(t *testing.T) {
	server := newTestServer(t)
	cookies := ptSwapSetup(t, server, 0, "Free of top 9 allergens")
	if got := ptRestored(t, server, cookies); len(got) != 0 {
		t.Errorf("restore showed a swap with Show sponsored deals off: %v", got)
	}
}

func TestSwapRestore_DropsOfferOnChangedItem(t *testing.T) {
	server := newTestServer(t)
	cookies := ptSwapSetup(t, server, 1, "Free of top 9 allergens")
	server.db.Exec("UPDATE list_items SET name = 'Bananas', brand = '' WHERE id = 801")
	if got := ptRestored(t, server, cookies); len(got) != 0 {
		t.Errorf("restore showed a stale offer on a changed item: %v", got)
	}
}

func TestSwapShow_NothingWhenSponsoredDealsOff(t *testing.T) {
	server := newTestServer(t)
	ptSwapSetup(t, server, 0, "Free of top 9 allergens")
	if swap := server.checkDealsForItems("pt-s", []ListItem{{ID: 801, Name: "Peanut Butter", Brand: "Jif"}}); swap != nil {
		t.Errorf("Show sponsored deals off: offered %+v", swap)
	}
}

func TestSwapShow_SavingsEndOfSliderShowsDeals(t *testing.T) {
	server := newTestServer(t)
	ptSwapSetup(t, server, 1, "Free of top 9 allergens")
	server.db.Exec("UPDATE users SET penny_slider = 100, penny_autotune = 0 WHERE id = 'pt-s'")
	if swap := server.checkDealsForItems("pt-s", []ListItem{{ID: 801, Name: "Peanut Butter", Brand: "Jif"}}); swap == nil || swap.DealID != 880 {
		t.Errorf("slider at Savings (100): want deal 880 offered, got %+v", swap)
	}
}

func TestSwapAllergen_SingularDeclaredMatchesPluralNotes(t *testing.T) {
	if !dealBlockedByAllergens([]string{"peanut"}, "Contains peanuts", "Granola", "Acme") {
		t.Error("allergen 'peanut' vs notes 'Contains peanuts': got offered, want blocked")
	}
	if !dealBlockedByAllergens([]string{"Peanuts"}, "made with peanut oil", "Granola", "Acme") {
		t.Error("allergen 'Peanuts' vs notes 'made with peanut oil': got offered, want blocked")
	}
}

func ptAccept(server *Server, cookies []*http.Cookie) (int, string) {
	rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse",
		map[string]interface{}{"text": "accept_swap", "swap_deal_id": 880, "swap_item_id": 801}, cookies)
	return rr.Code, rr.Body.String()
}

func ptAssertNotAccepted(t *testing.T, server *Server) {
	t.Helper()
	if n := ptCount(t, server, "SELECT COUNT(*) FROM swap_events WHERE user_id = 'pt-s' AND action = 'accepted'"); n != 0 {
		t.Errorf("accepted swap_events = %d, want 0", n)
	}
	if n := ptCount(t, server, "SELECT COUNT(*) FROM swap_rebates WHERE user_id = 'pt-s'"); n != 0 {
		t.Errorf("swap_rebates = %d, want 0", n)
	}
	if n := ptCount(t, server, "SELECT budget_spent_cents FROM brand_deals WHERE id = 880"); n != 0 {
		t.Errorf("budget_spent_cents = %d, want 0", n)
	}
}

func TestSwapAccept_RefusedWhenSponsoredDealsOff(t *testing.T) {
	server := newTestServer(t)
	cookies := ptSwapSetup(t, server, 0, "Free of top 9 allergens")
	if code, body := ptAccept(server, cookies); code != http.StatusBadRequest {
		t.Errorf("accept with deals off: got %d %s, want 400", code, body)
	}
	ptAssertNotAccepted(t, server)
}

func TestSwapAccept_RefusedOnChangedItem(t *testing.T) {
	server := newTestServer(t)
	cookies := ptSwapSetup(t, server, 1, "Free of top 9 allergens")
	server.db.Exec("UPDATE list_items SET name = 'Bananas', brand = '' WHERE id = 801")
	if code, body := ptAccept(server, cookies); code != http.StatusBadRequest {
		t.Errorf("accept on a changed item: got %d %s, want 400", code, body)
	}
	ptAssertNotAccepted(t, server)
}

func TestSwapAccept_RefusedOnCheckedItem(t *testing.T) {
	server := newTestServer(t)
	cookies := ptSwapSetup(t, server, 1, "Free of top 9 allergens")
	server.db.Exec("UPDATE list_items SET checked = 1 WHERE id = 801")
	if code, body := ptAccept(server, cookies); code != http.StatusBadRequest {
		t.Errorf("accept on a checked item: got %d %s, want 400", code, body)
	}
	ptAssertNotAccepted(t, server)
}

func TestSwapAccept_LiveOfferOnUnchangedItemSucceedsOnce(t *testing.T) {
	server := newTestServer(t)
	cookies := ptSwapSetup(t, server, 1, "Free of top 9 allergens")
	if code, body := ptAccept(server, cookies); code != http.StatusCreated {
		t.Fatalf("accept: got %d %s, want 201", code, body)
	}
	if code, _ := ptAccept(server, cookies); code < 400 {
		t.Errorf("second accept succeeded")
	}
	if n := ptCount(t, server, "SELECT COUNT(*) FROM swap_events WHERE user_id = 'pt-s' AND action = 'accepted'"); n != 1 {
		t.Errorf("accepted swap_events = %d, want 1", n)
	}
}

// =============================================================================
// Row 16 / Build req 6: learning off means off; forget one fact
// =============================================================================

func TestLearningOff_NoSignalsOrBrandHistory(t *testing.T) {
	server := newTestServer(t)
	ptUser(t, server, "pt-off", 0, 0)
	server.recordSignal("pt-off", "item_added", "Dairy", "Horizon", nil)
	recordBrandChoice(server.db, "pt-off", "milk", "Horizon", "command")
	if n := ptCount(t, server, "SELECT COUNT(*) FROM user_signals WHERE user_id = 'pt-off'"); n != 0 {
		t.Errorf("learning off: %d signals written", n)
	}
	if n := ptCount(t, server, "SELECT COUNT(*) FROM brand_preferences WHERE user_id = 'pt-off'"); n != 0 {
		t.Errorf("learning off: %d brand preferences written", n)
	}
	if n := ptCount(t, server, "SELECT COUNT(*) FROM brand_choices WHERE user_id = 'pt-off'"); n != 0 {
		t.Errorf("learning off: %d brand choices written", n)
	}

	// Guard: with learning on, the same calls write.
	ptUser(t, server, "pt-on", 0, 1)
	server.recordSignal("pt-on", "item_added", "Dairy", "Horizon", nil)
	recordBrandChoice(server.db, "pt-on", "milk", "Horizon", "command")
	if n := ptCount(t, server, "SELECT COUNT(*) FROM brand_preferences WHERE user_id = 'pt-on'"); n != 1 {
		t.Errorf("learning on: %d brand preferences, want 1", n)
	}
}

func TestLearningOff_ContextKeepsAllergensOnly(t *testing.T) {
	server := newTestServer(t)
	ptUser(t, server, "pt-off", 0, 0)
	server.db.Exec(`INSERT INTO user_dietary_profiles (user_id, allergens, diets) VALUES ('pt-off', '["peanut"]', '[]')`)
	server.db.Exec("INSERT INTO penny_learnings (scope, scope_id, key, value, confidence) VALUES ('user', 'pt-off', 'preferred_shopping_day', 'Thursday', 0.9)")
	server.db.Exec("INSERT INTO penny_context_cache (user_id, context_json) VALUES ('pt-off', '\"cached Thursday\"')")

	ctx := server.buildLearningContext("pt-off")
	if strings.Contains(ctx, "Thursday") {
		t.Errorf("learning off: context carries a learned fact: %q", ctx)
	}
	if !strings.Contains(ctx, "peanut") {
		t.Errorf("learning off: context dropped the allergen: %q", ctx)
	}
}

func ptSeedAdds(t *testing.T, server *Server, userID string, itemID int) {
	t.Helper()
	server.db.Exec("INSERT INTO list_items (id, user_id, name, department) VALUES (?, ?, 'Milk', 'Dairy & Eggs')", itemID, userID)
	for i := 0; i < 3; i++ {
		server.db.Exec("INSERT INTO item_modifications (item_id, user_id, action) VALUES (?, ?, 'added')", itemID, userID)
	}
}

func TestLearningOff_BackgroundJobWritesNothing(t *testing.T) {
	server := newTestServer(t)
	ptUser(t, server, "pt-off", 0, 0)
	ptUser(t, server, "pt-on", 0, 1)
	ptSeedAdds(t, server, "pt-off", 901)
	ptSeedAdds(t, server, "pt-on", 902)

	server.processLearnings()

	if n := ptCount(t, server, "SELECT COUNT(*) FROM penny_learnings WHERE scope = 'user' AND scope_id = 'pt-off'"); n != 0 {
		t.Errorf("learning off: background job wrote %d learnings", n)
	}
	if n := ptCount(t, server, "SELECT COUNT(*) FROM penny_context_cache WHERE user_id = 'pt-off'"); n != 0 {
		t.Errorf("learning off: background job rebuilt the context cache")
	}
	if n := ptCount(t, server, "SELECT COUNT(*) FROM penny_learnings WHERE scope = 'user' AND scope_id = 'pt-on' AND key = 'preferred_shopping_day'"); n != 1 {
		t.Errorf("learning on: preferred_shopping_day rows = %d, want 1", n)
	}
}

func TestForgetFact_RemovesAndStaysForgotten(t *testing.T) {
	server := newTestServer(t)
	cookies := ptUser(t, server, "pt-on", 0, 1)
	ptSeedAdds(t, server, "pt-on", 903)
	server.processLearnings()
	if n := ptCount(t, server, "SELECT COUNT(*) FROM penny_learnings WHERE scope_id = 'pt-on' AND key = 'preferred_shopping_day'"); n != 1 {
		t.Fatalf("setup: preferred_shopping_day rows = %d, want 1", n)
	}

	for i := 0; i < 2; i++ { // forgetting twice is the same as once
		rr := doRequest(server.handleForgetFact, "POST", "/api/penny/forget", map[string]interface{}{"fact": "preferred_shopping_day"}, cookies)
		if rr.Code != http.StatusOK {
			t.Fatalf("forget #%d: got %d %s", i+1, rr.Code, rr.Body.String())
		}
	}
	if n := ptCount(t, server, "SELECT COUNT(*) FROM learning_forgotten WHERE user_id = 'pt-on'"); n != 1 {
		t.Errorf("learning_forgotten rows = %d, want 1", n)
	}

	server.processLearnings()
	if n := ptCount(t, server, "SELECT COUNT(*) FROM penny_learnings WHERE scope_id = 'pt-on' AND key = 'preferred_shopping_day'"); n != 0 {
		t.Errorf("forgotten fact came back after recomputation")
	}
	// Other facts still learn.
	if n := ptCount(t, server, "SELECT COUNT(*) FROM penny_learnings WHERE scope_id = 'pt-on' AND key = 'shopping_frequency'"); n != 1 {
		t.Errorf("shopping_frequency rows = %d, want 1", n)
	}
}

func TestForgetFact_BrandStaysForgotten(t *testing.T) {
	server := newTestServer(t)
	cookies := ptUser(t, server, "pt-on", 0, 1)
	recordBrandChoice(server.db, "pt-on", "milk", "Horizon", "command")
	rr := doRequest(server.handleForgetFact, "POST", "/api/penny/forget", map[string]interface{}{"fact": "brand:Milk"}, cookies)
	if rr.Code != http.StatusOK {
		t.Fatalf("forget: got %d %s", rr.Code, rr.Body.String())
	}
	recordBrandChoice(server.db, "pt-on", "milk", "Horizon", "command")
	if n := ptCount(t, server, "SELECT COUNT(*) FROM brand_preferences WHERE user_id = 'pt-on'"); n != 0 {
		t.Errorf("forgotten brand preference came back: %d rows", n)
	}
}

func TestForgetFact_NeedsSignInAndFact(t *testing.T) {
	server := newTestServer(t)
	if rr := doRequest(server.handleForgetFact, "POST", "/api/penny/forget", map[string]interface{}{"fact": "x"}, nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("signed out: got %d, want 401", rr.Code)
	}
	cookies := ptUser(t, server, "pt-on", 0, 1)
	if rr := doRequest(server.handleForgetFact, "POST", "/api/penny/forget", map[string]interface{}{"fact": "  "}, cookies); rr.Code != http.StatusBadRequest {
		t.Errorf("blank fact: got %d, want 400", rr.Code)
	}
	if rr := doRequest(server.handleForgetFact, "GET", "/api/penny/forget", nil, cookies); rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: got %d, want 405", rr.Code)
	}
}

// =============================================================================
// Rows 14 and 15: brand CSV and category intel, no groups under five shoppers
// =============================================================================

// ptDealWithShoppers makes a live deal for the brand and n shoppers who were
// each offered it once.
func ptDealWithShoppers(t *testing.T, server *Server, brandUserID, dealID int, competitor, offerProduct string, n int) {
	t.Helper()
	if _, err := server.db.Exec(`INSERT INTO brand_deals (id, brand_user_id, competitor_product, offer_brand, offer_product, discount_cents, total_budget_cents, status, allergen_notes)
		VALUES (?, ?, ?, 'Acme', ?, 150, 100000, 'active', 'none')`, dealID, brandUserID, competitor, offerProduct); err != nil {
		t.Fatalf("insert deal: %v", err)
	}
	for i := 0; i < n; i++ {
		uid := fmt.Sprintf("pt-shopper-%d-%d", dealID, i)
		server.db.Exec("INSERT INTO users (id) VALUES (?)", uid)
		server.db.Exec("INSERT INTO swap_events (user_id, deal_id, action) VALUES (?, ?, 'offered')", uid, dealID)
	}
}

func TestBrandExport_CSVQuotingAndSmallGroupFloor(t *testing.T) {
	server := newTestServer(t)
	cookie, brandUserID := brandRegister(t, server, "pt-export@brand.com", "password1234", "ExportCo")
	ptDealWithShoppers(t, server, brandUserID, 951, `Big "Value", Cola`, "=HYPERLINK(1)", 5)
	ptDealWithShoppers(t, server, brandUserID, 952, "Tiny Cola", "Tiny Offer", 4)

	rr := doRequest(server.handleBrandExport, "GET", "/brand/export?type=swaps", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("export: got %d %s", rr.Code, rr.Body.String())
	}
	records, err := csv.NewReader(strings.NewReader(rr.Body.String())).ReadAll()
	if err != nil {
		t.Fatalf("export is not valid CSV: %v\n%s", err, rr.Body.String())
	}
	if len(records) != 2 {
		t.Fatalf("rows = %d, want header + one group of 5: %v", len(records), records)
	}
	row := records[1]
	if row[1] != "951" || row[2] != `Big "Value", Cola` || row[3] != "'=HYPERLINK(1)" || row[6] != "5" {
		t.Errorf("row = %q", row)
	}
	if strings.Contains(rr.Body.String(), "Tiny") {
		t.Errorf("a group of 4 shoppers was exported: %s", rr.Body.String())
	}
}

func TestCategoryIntel_TotalsOnlyWithFloor(t *testing.T) {
	server := newTestServer(t)
	_, rivalID := brandRegister(t, server, "pt-rival@brand.com", "password1234", "RivalCo")
	cookie, _ := brandRegister(t, server, "pt-spy@brand.com", "password1234", "SpyCo")
	_, rival2ID := brandRegister(t, server, "pt-rival2@brand.com", "password1234", "RivalTwoCo")
	ptDealWithShoppers(t, server, rivalID, 961, "zesty cola", "Rival Cola", 4)
	ptDealWithShoppers(t, server, rival2ID, 962, "zesty lime", "Rival Lime", 0)

	get := func() map[string]interface{} {
		rr := doRequest(server.handleCategoryIntel, "GET", "/brand/category-intel/zesty", nil, []*http.Cookie{cookie})
		if rr.Code != http.StatusOK {
			t.Fatalf("intel: got %d %s", rr.Code, rr.Body.String())
		}
		return parseJSON(rr)
	}
	body := get()
	if body["suppressed"] != true || body["total_offered"].(float64) != 0 {
		t.Errorf("4 shoppers: want suppressed totals, got %v", body)
	}

	server.db.Exec("INSERT INTO users (id) VALUES ('pt-fifth')")
	server.db.Exec("INSERT INTO swap_events (user_id, deal_id, action) VALUES ('pt-fifth', 962, 'offered')")
	body = get()
	if body["suppressed"] != false || body["total_offered"].(float64) != 5 {
		t.Errorf("5 shoppers: want total_offered 5, got %v", body)
	}
	if d, _ := body["details"].([]interface{}); len(d) != 0 {
		t.Errorf("per-deal details leaked: %v", d)
	}
	if b, _ := body["top_brands"].([]interface{}); len(b) != 0 {
		t.Errorf("per-brand counts leaked: %v", b)
	}
}

// =============================================================================
// Owner decision 2026-12-13: Show sponsored deals on by default, backfilled once
// =============================================================================

func TestSponsoredDeals_DefaultOnAndBackfilledOnce(t *testing.T) {
	rawDB, pgdb := openTestDB(t)

	// New users are on by default where they are created (Rally sign-in).
	newUser, _, err := upsertClerkUser(pgdb, ClerkIdentity{ClerkUserID: "clerk-pt-new", Name: "New"})
	if err != nil {
		t.Fatalf("upsertClerkUser: %v", err)
	}
	var n int
	pgdb.QueryRow("SELECT penny_deals FROM users WHERE id = ?", newUser.ID).Scan(&n)
	if n != 1 {
		t.Errorf("new user penny_deals = %d, want 1", n)
	}
	// The column itself is not altered (additive-only schema).
	var def string
	pgdb.QueryRow("SELECT COALESCE(column_default, '') FROM information_schema.columns WHERE table_name = 'users' AND column_name = 'penny_deals'").Scan(&def)
	if def != "0" {
		t.Errorf("penny_deals column default = %q, want the original 0", def)
	}

	// A user from before the change, with the backfill not yet applied.
	pgdb.Exec("INSERT INTO users (id, penny_deals) VALUES ('pt-old', 0)")
	pgdb.Exec("DELETE FROM data_migrations WHERE name = ?", sponsoredDealsBackfill)
	if err := sponsoredDealsDefaultOn(rawDB); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	pgdb.QueryRow("SELECT penny_deals FROM users WHERE id = 'pt-old'").Scan(&n)
	if n != 1 {
		t.Fatalf("existing user after backfill: penny_deals = %d, want 1", n)
	}

	// The user turns it off; later boots never flip it back.
	pgdb.Exec("UPDATE users SET penny_deals = 0 WHERE id = 'pt-old'")
	for i := 0; i < 2; i++ {
		if err := sponsoredDealsDefaultOn(rawDB); err != nil {
			t.Fatalf("re-run %d: %v", i, err)
		}
	}
	pgdb.QueryRow("SELECT penny_deals FROM users WHERE id = 'pt-old'").Scan(&n)
	if n != 0 {
		t.Errorf("re-run flipped a user who turned deals off back on")
	}
	var c int
	pgdb.QueryRow("SELECT COUNT(*) FROM data_migrations WHERE name = ?", sponsoredDealsBackfill).Scan(&c)
	if c != 1 {
		t.Errorf("data_migrations rows = %d, want 1", c)
	}
}

// =============================================================================
// Learning off: brand- and store-level aggregates exclude those users
// =============================================================================

func TestLearningOff_BrandAndStoreAggregatesExcludeUser(t *testing.T) {
	server := newTestServer(t)
	ptUser(t, server, "pt-off", 1, 0)
	server.db.Exec(`INSERT INTO brand_deals (id, competitor_product, offer_brand, offer_product, discount_cents, total_budget_cents, status, allergen_notes)
		VALUES (990, 'jif', 'Offbrand', 'Offbrand Butter', 150, 0, 'active', 'none')`)
	server.db.Exec("INSERT INTO swap_events (user_id, deal_id, action) VALUES ('pt-off', 990, 'offered'), ('pt-off', 990, 'accepted')")
	server.db.Exec("INSERT INTO receipts (user_id, image_hash, store_name, total_cents) VALUES ('pt-off', 'pt-r1', 'Offmart', 5000), ('pt-off', 'pt-r2', 'Offmart', 5000)")

	server.processLearnings()
	if n := ptCount(t, server, "SELECT COUNT(*) FROM penny_learnings WHERE scope = 'brand' AND key LIKE '%offbrand'"); n != 0 {
		t.Errorf("learning off: brand learnings counted the user's swaps (%d rows)", n)
	}
	if n := ptCount(t, server, "SELECT COUNT(*) FROM penny_learnings WHERE scope = 'store' AND key = 'price_level:offmart'"); n != 0 {
		t.Errorf("learning off: store learnings counted the user's receipts")
	}

	// Guard: with learning on, the same events are learned from.
	server.db.Exec("UPDATE users SET penny_autotune = 1 WHERE id = 'pt-off'")
	server.processLearnings()
	if n := ptCount(t, server, "SELECT COUNT(*) FROM penny_learnings WHERE scope = 'brand' AND key = 'accept_rate:offbrand'"); n != 1 {
		t.Errorf("learning on: brand accept_rate rows = %d, want 1", n)
	}
	if n := ptCount(t, server, "SELECT COUNT(*) FROM penny_learnings WHERE scope = 'store' AND key = 'price_level:offmart'"); n != 1 {
		t.Errorf("learning on: store price_level rows = %d, want 1", n)
	}
}

// =============================================================================
// PR 163 review fixes
// =============================================================================

// Review #1: a trial deal adds trial_product_name to the list; the allergen
// check covers it on restore and accept.
func TestSwapAllergen_TrialProductChecked(t *testing.T) {
	server := newTestServer(t)
	cookies := ptSwapSetup(t, server, 1, "Free of soy")
	server.db.Exec("UPDATE brand_deals SET deal_type = 'trial', trial_product_name = 'Peanut Brittle Bites' WHERE id = 880")
	server.db.Exec(`INSERT INTO user_dietary_profiles (user_id, allergens, diets) VALUES ('pt-s', '["peanuts"]', '[]')`)
	if got := ptRestored(t, server, cookies); len(got) != 0 {
		t.Errorf("restore showed a trial whose product holds a household allergen: %v", got)
	}
	if code, body := ptAccept(server, cookies); code != http.StatusBadRequest {
		t.Errorf("accept of an allergen trial: got %d %s, want 400", code, body)
	}
	if n := ptCount(t, server, "SELECT COUNT(*) FROM list_items WHERE name = 'Peanut Brittle Bites'"); n != 0 {
		t.Errorf("the allergen trial product was added to the list")
	}
}

// Review #7: an offer is bound to the item revision it was made on. An edit
// that keeps the deal's match ("Jif" stays in the name) still voids it.
func TestSwapOffer_BoundToItemRevision(t *testing.T) {
	server := newTestServer(t)
	cookies := ptSwapSetup(t, server, 1, "Free of top 9 allergens")
	server.db.Exec("UPDATE list_items SET name = 'Peanut Butter Crunchy' WHERE id = 801")
	if got := ptRestored(t, server, cookies); len(got) != 0 {
		t.Errorf("restore kept an offer on an edited item: %v", got)
	}
	if code, body := ptAccept(server, cookies); code != http.StatusBadRequest {
		t.Errorf("accept on an edited item: got %d %s, want 400", code, body)
	}
	var name string
	server.db.QueryRow("SELECT name FROM list_items WHERE id = 801").Scan(&name)
	if name != "Peanut Butter Crunchy" {
		t.Errorf("the edit was overwritten: name = %q", name)
	}
	// An offer recorded before offers carried a revision is refused too.
	server.db.Exec("UPDATE list_items SET name = 'Peanut Butter' WHERE id = 801")
	server.db.Exec("UPDATE swap_events SET item_key = NULL WHERE user_id = 'pt-s'")
	if got := ptRestored(t, server, cookies); len(got) != 0 {
		t.Errorf("restore showed a legacy offer with no item revision: %v", got)
	}
}

// Review #2: once a housemate leaves, their items drop out of restore and
// accept at once; nothing reads a household list cached earlier.
func TestSwap_DepartedHousemateItemDropsOut(t *testing.T) {
	server := newTestServer(t)
	server.db.Exec("INSERT INTO households (id) VALUES (91), (92)")
	cookies := ptUser(t, server, "pt-a", 1, 1)
	ptUser(t, server, "pt-b", 1, 1)
	server.db.Exec("UPDATE users SET household_id = 91 WHERE id IN ('pt-a', 'pt-b')")
	server.db.Exec("INSERT INTO household_members (household_id, user_id, role) VALUES (91, 'pt-a', 'owner'), (91, 'pt-b', 'member')")
	server.db.Exec(`INSERT INTO brand_deals (id, competitor_product, offer_brand, offer_product, discount_cents, total_budget_cents, status, allergen_notes)
		VALUES (880, 'jif', 'Acme', 'Acme Sunflower Butter', 150, 100000, 'active', 'none')`)
	server.db.Exec("INSERT INTO list_items (id, user_id, name, brand, department, checked) VALUES (801, 'pt-b', 'Peanut Butter', 'Jif', 'Pantry & Dry Goods', 0)")
	seedSwapOffer(t, server, "pt-a", 880, 801)
	if got := ptRestored(t, server, cookies); len(got) != 1 {
		t.Fatalf("setup: housemate's item offer restored %d, want 1", len(got))
	}

	// B leaves for household 92.
	server.db.Exec("UPDATE users SET household_id = 92 WHERE id = 'pt-b'")
	server.db.Exec("UPDATE household_members SET household_id = 92 WHERE user_id = 'pt-b'")
	if got := ptRestored(t, server, cookies); len(got) != 0 {
		t.Errorf("restore still shows a departed housemate's item: %v", got)
	}
	rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse",
		map[string]interface{}{"text": "accept_swap", "swap_deal_id": 880, "swap_item_id": 801}, cookies)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("accept on a departed housemate's item: got %d %s, want 400", rr.Code, rr.Body.String())
	}
	var name string
	server.db.QueryRow("SELECT name FROM list_items WHERE id = 801").Scan(&name)
	if name != "Peanut Butter" {
		t.Errorf("departed housemate's item was rewritten: %q", name)
	}
}

// Review #3: an invite a list share link ever carried is never redeemable,
// and the one-time migration expires the unused ones.
func TestJoin_ShareLinkInviteRefused(t *testing.T) {
	server := newTestServer(t)
	joiner := ptJoinSetup(t, server, false)
	server.db.Exec("INSERT INTO shared_links (code, user_id, household_id, invite_code, expires_at) VALUES ('old-share', 'pt-inviter', 81, 'pt-invite', NOW() + INTERVAL '1 day')")
	rr := doRequest(server.handleJoin, "POST", "/api/join", map[string]interface{}{"code": "pt-invite"}, joiner)
	if rr.Code != http.StatusGone {
		t.Errorf("join with a share-link invite: got %d %s, want 410", rr.Code, rr.Body.String())
	}
	if hid := getUserHouseholdID(server.db, "pt-joiner"); hid != 82 {
		t.Errorf("joiner moved to household %d", hid)
	}
}

func TestMigration_ExpiresShareLinkInvitesOnce(t *testing.T) {
	rawDB, pgdb := openTestDB(t)
	pgdb.Exec("INSERT INTO users (id) VALUES ('pt-inv')")
	pgdb.Exec("INSERT INTO households (id) VALUES (95)")
	pgdb.Exec("INSERT INTO invites (household_id, code, created_by, expires_at) VALUES (95, 'leaked', 'pt-inv', NOW() + INTERVAL '1 day'), (95, 'private', 'pt-inv', NOW() + INTERVAL '1 day')")
	pgdb.Exec("INSERT INTO shared_links (code, user_id, invite_code, expires_at) VALUES ('s1', 'pt-inv', 'leaked', NOW() + INTERVAL '1 day')")
	pgdb.Exec("DELETE FROM data_migrations WHERE name = ?", shareInvitesExpiry)
	if err := expireShareLinkInvites(rawDB); err != nil {
		t.Fatalf("migration: %v", err)
	}
	live := func(code string) bool {
		var n int
		pgdb.QueryRow("SELECT COUNT(*) FROM invites WHERE code = ? AND expires_at > NOW()", code).Scan(&n)
		return n == 1
	}
	if live("leaked") {
		t.Error("an invite a share link carried is still live")
	}
	if !live("private") {
		t.Error("an invite never shared by link was expired")
	}
}

// Review #6: concurrent joins by one shopper run one at a time, so a second
// join sees the household the first one made and asks first.
func TestJoin_ConcurrentJoinsNeedConfirm(t *testing.T) {
	server := newTestServer(t)
	joiner := ptJoinSetup(t, server, false)
	server.db.Exec("INSERT INTO households (id) VALUES (83)")
	ptUser(t, server, "pt-inviter2", 0, 1)
	server.db.Exec("UPDATE users SET household_id = 83 WHERE id = 'pt-inviter2'")
	server.db.Exec("INSERT INTO household_members (household_id, user_id, role) VALUES (83, 'pt-inviter2', 'owner')")
	server.db.Exec("INSERT INTO invites (household_id, code, created_by, expires_at) VALUES (83, 'pt-invite2', 'pt-inviter2', NOW() + INTERVAL '1 day')")

	codes := []string{"pt-invite", "pt-invite2"}
	got := make([]int, 2)
	hammer(t, 2, func(i int) {
		got[i] = doRequest(server.handleJoin, "POST", "/api/join", map[string]interface{}{"code": codes[i]}, joiner).Code
	})
	ok := 0
	for _, c := range got {
		switch c {
		case http.StatusOK:
			ok++
		case http.StatusConflict:
		default:
			t.Errorf("join status %d, want 200 or 409", c)
		}
	}
	if ok != 1 {
		t.Errorf("successful joins = %d (%v), want exactly 1: the second leaves a shared household and must ask", ok, got)
	}
}

// Review #4: a learning write rechecks forgotten facts under the learner
// lock, so it never lands after a forget.
func TestLearning_WriteRechecksForgottenAndLearningOff(t *testing.T) {
	server := newTestServer(t)
	ptUser(t, server, "pt-on", 0, 1)
	server.db.Exec("INSERT INTO learning_forgotten (user_id, fact) VALUES ('pt-on', 'preferred_shopping_day')")
	server.updateLearning("user", "pt-on", "preferred_shopping_day", "Thursday", 0.9)
	server.updateLearning("user", "pt-on", "shopping_frequency", "weekly", 0.9)
	if n := ptCount(t, server, "SELECT COUNT(*) FROM penny_learnings WHERE scope_id = 'pt-on' AND key = 'preferred_shopping_day'"); n != 0 {
		t.Error("a forgotten fact was written")
	}
	if n := ptCount(t, server, "SELECT COUNT(*) FROM penny_learnings WHERE scope_id = 'pt-on' AND key = 'shopping_frequency'"); n != 1 {
		t.Error("a fact that was not forgotten was not written")
	}
	server.db.Exec("UPDATE users SET penny_autotune = 0 WHERE id = 'pt-on'")
	server.updateLearning("user", "pt-on", "items_per_month", "12", 0.9)
	if n := ptCount(t, server, "SELECT COUNT(*) FROM penny_learnings WHERE scope_id = 'pt-on' AND key = 'items_per_month'"); n != 0 {
		t.Error("a fact was written with learning off")
	}
}

// Claude review (a): the population brand default reads no history from
// users with learning off.
func TestLearningOff_GlobalBrandDefaultSkipsUser(t *testing.T) {
	server := newTestServer(t)
	for _, id := range []string{"pt-g1", "pt-g2", "pt-g3"} {
		ptUser(t, server, id, 0, 0)
		server.db.Exec("INSERT INTO brand_choices (user_id, product_category, brand) VALUES (?, 'yogurt', 'Fage')", id)
	}
	if brand, ok := getGlobalBrandDefault(server.db, "yogurt"); ok {
		t.Errorf("learning-off users set the default: %q", brand)
	}
	server.db.Exec("UPDATE users SET penny_autotune = 1")
	if brand, ok := getGlobalBrandDefault(server.db, "yogurt"); !ok || brand != "Fage" {
		t.Errorf("learning on: default = %q %v, want Fage", brand, ok)
	}
}

// =============================================================================
// PR 163 Claude re-review fixes
// =============================================================================

// Re-review (1): restore lists a fully_free offer only while the deal has
// room for one more reservation (max rebate + platform fee), as at offer time.
func TestSwapRestore_FullyFreeNeedsRoomForReservation(t *testing.T) {
	server := newTestServer(t)
	cookies := ptUser(t, server, "pt-ff", 1, 1)
	server.db.Exec("UPDATE users SET clerk_user_id = 'clerk-pt-ff', created_at = NOW() - INTERVAL '4 days' WHERE id = 'pt-ff'")
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 1000) // needs 600
	server.db.Exec("INSERT INTO list_items (id, user_id, name, department) VALUES (811, 'pt-ff', 'Milk', 'Dairy')")
	seedSwapOffer(t, server, "pt-ff", dealID, 811)
	if got := ptRestored(t, server, cookies); len(got) != 1 {
		t.Fatalf("setup: room for a reservation, restored %d, want 1", len(got))
	}
	// 500 left: short of max rebate + fee, though above zero.
	server.db.Exec("UPDATE brand_deals SET budget_reserved_cents = 500 WHERE id = ?", dealID)
	if got := ptRestored(t, server, cookies); len(got) != 0 {
		t.Errorf("restore listed a fully_free offer the budget cannot reserve: %v", got)
	}
}

// Re-review (2)(3): accepts by one shopper and by housemates on each other's
// items, all at once, never deadlock (40P01 would surface as a 500).
func TestSwapAccept_ConcurrentHousematesNoDeadlock(t *testing.T) {
	server := newTestServer(t)
	for round := 0; round < 8; round++ {
		hh := 9100 + round
		a, b := fmt.Sprintf("pt-dl-a%d", round), fmt.Sprintf("pt-dl-b%d", round)
		server.db.Exec("INSERT INTO households (id) VALUES (?)", hh)
		ca := ptUser(t, server, a, 1, 1)
		cb := ptUser(t, server, b, 1, 1)
		server.db.Exec("UPDATE users SET household_id = ? WHERE id IN (?, ?)", hh, a, b)
		server.db.Exec("INSERT INTO household_members (household_id, user_id, role) VALUES (?, ?, 'owner'), (?, ?, 'member')", hh, a, hh, b)
		deal1, deal2 := 9200+round*2, 9201+round*2
		for _, d := range []int{deal1, deal2} {
			server.db.Exec(`INSERT INTO brand_deals (id, competitor_product, offer_brand, offer_product, discount_cents, total_budget_cents, status, allergen_notes)
				VALUES (?, 'jif', 'Acme', 'Acme Sunflower Butter', 150, 100000, 'active', 'none')`, d)
		}
		itemA, itemB, itemA2 := 9300+round*3, 9301+round*3, 9302+round*3
		server.db.Exec("INSERT INTO list_items (id, user_id, name, brand, department) VALUES (?, ?, 'Peanut Butter', 'Jif', 'Pantry'), (?, ?, 'Peanut Butter', 'Jif', 'Pantry'), (?, ?, 'Peanut Butter', 'Jif', 'Pantry')",
			itemA, a, itemB, b, itemA2, a)
		// A accepts on B's item, B on A's item, and A twice more at once.
		seedSwapOffer(t, server, a, deal1, itemB)
		seedSwapOffer(t, server, b, deal1, itemA)
		seedSwapOffer(t, server, a, deal2, itemA2)
		calls := []struct {
			cookies []*http.Cookie
			deal    int
			item    int
		}{{ca, deal1, itemB}, {cb, deal1, itemA}, {ca, deal2, itemA2}, {ca, deal2, itemA2}}
		codes := make([]int, len(calls))
		hammer(t, len(calls), func(i int) {
			rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse",
				map[string]interface{}{"text": "accept_swap", "swap_deal_id": calls[i].deal, "swap_item_id": calls[i].item}, calls[i].cookies)
			codes[i] = rr.Code
		})
		for i, c := range codes {
			if c >= 500 {
				t.Fatalf("round %d accept %d: status %d (deadlock or failure); all %v", round, i, c, codes)
			}
		}
		if codes[0] != http.StatusCreated || codes[1] != http.StatusCreated {
			t.Errorf("round %d: housemate accepts = %v, want both 201", round, codes[:2])
		}
	}
}

// Re-review (4): deals with no brand account (admin-made) do not count as a
// second brand for category intel.
func TestCategoryIntel_AdminDealsDoNotCountAsBrand(t *testing.T) {
	server := newTestServer(t)
	_, rivalID := brandRegister(t, server, "pt-ad-rival@brand.com", "password1234", "RivalCo")
	cookie, _ := brandRegister(t, server, "pt-ad-spy@brand.com", "password1234", "SpyCo")
	ptDealWithShoppers(t, server, rivalID, 971, "zippy cola", "Rival Cola", 3)
	if _, err := server.db.Exec(`INSERT INTO brand_deals (id, competitor_product, offer_brand, offer_product, discount_cents, total_budget_cents, status, allergen_notes)
		VALUES (972, 'zippy lime', 'House', 'House Lime', 150, 100000, 'active', 'none')`); err != nil {
		t.Fatalf("insert admin deal: %v", err)
	}
	for i := 0; i < 3; i++ {
		uid := fmt.Sprintf("pt-ad-%d", i)
		server.db.Exec("INSERT INTO users (id) VALUES (?)", uid)
		server.db.Exec("INSERT INTO swap_events (user_id, deal_id, action) VALUES (?, 972, 'offered')", uid)
	}
	rr := doRequest(server.handleCategoryIntel, "GET", "/brand/category-intel/zippy", nil, []*http.Cookie{cookie})
	body := parseJSON(rr)
	if body["suppressed"] != true || body["total_offered"].(float64) != 0 {
		t.Errorf("one rival brand plus an admin deal: want suppressed, got %v", body)
	}
}

// =============================================================================
// PR 163 Gemini red-team fixes
// =============================================================================

// Gemini #1: two people joining each other's households at the same moment
// lock both users rows in one order; neither deadlocks (a 500).
func TestJoin_CrossJoinsNoDeadlock(t *testing.T) {
	server := newTestServer(t)
	for round := 0; round < 6; round++ {
		a, b := fmt.Sprintf("pt-xj-a%d", round), fmt.Sprintf("pt-xj-b%d", round)
		ha, hb := 9500+round*2, 9501+round*2
		server.db.Exec("INSERT INTO households (id) VALUES (?), (?)", ha, hb)
		ca := ptUser(t, server, a, 0, 1)
		cb := ptUser(t, server, b, 0, 1)
		server.db.Exec("UPDATE users SET household_id = ? WHERE id = ?", ha, a)
		server.db.Exec("UPDATE users SET household_id = ? WHERE id = ?", hb, b)
		server.db.Exec("INSERT INTO household_members (household_id, user_id, role) VALUES (?, ?, 'owner'), (?, ?, 'owner')", ha, a, hb, b)
		invA, invB := fmt.Sprintf("pt-xj-ia%d", round), fmt.Sprintf("pt-xj-ib%d", round)
		server.db.Exec("INSERT INTO invites (household_id, code, created_by, expires_at) VALUES (?, ?, ?, NOW() + INTERVAL '1 day'), (?, ?, ?, NOW() + INTERVAL '1 day')", ha, invA, a, hb, invB, b)
		codes := make([]int, 2)
		hammer(t, 2, func(i int) {
			c, code := ca, invB
			if i == 1 {
				c, code = cb, invA
			}
			codes[i] = doRequest(server.handleJoin, "POST", "/api/join", map[string]interface{}{"code": code}, c).Code
		})
		for _, c := range codes {
			if c >= 500 {
				t.Fatalf("round %d: join status %d (deadlock or failure): %v", round, c, codes)
			}
		}
	}
}

// Gemini #2: a clear and an accept by housemates at the same moment take
// users before list_items and never deadlock.
func TestClearAndAccept_ConcurrentNoDeadlock(t *testing.T) {
	server := newTestServer(t)
	for round := 0; round < 6; round++ {
		hh := 9600 + round
		a, b := fmt.Sprintf("pt-ca-a%d", round), fmt.Sprintf("pt-ca-b%d", round)
		server.db.Exec("INSERT INTO households (id) VALUES (?)", hh)
		ca := ptUser(t, server, a, 1, 1)
		cb := ptUser(t, server, b, 1, 1)
		server.db.Exec("UPDATE users SET household_id = ? WHERE id IN (?, ?)", hh, a, b)
		server.db.Exec("INSERT INTO household_members (household_id, user_id, role) VALUES (?, ?, 'owner'), (?, ?, 'member')", hh, a, hh, b)
		deal, item := 9700+round, 9800+round
		server.db.Exec(`INSERT INTO brand_deals (id, competitor_product, offer_brand, offer_product, discount_cents, total_budget_cents, status, allergen_notes)
			VALUES (?, 'jif', 'Acme', 'Acme Sunflower Butter', 150, 100000, 'active', 'none')`, deal)
		server.db.Exec("INSERT INTO list_items (id, user_id, name, brand, department, checked) VALUES (?, ?, 'Peanut Butter', 'Jif', 'Pantry', 1)", item, b)
		server.db.Exec("UPDATE list_items SET checked = 0 WHERE id = ?", item)
		seedSwapOffer(t, server, a, deal, item)
		codes := make([]int, 2)
		hammer(t, 2, func(i int) {
			if i == 0 {
				codes[0] = doRequest(server.handleParseAndAdd, "POST", "/api/list/parse",
					map[string]interface{}{"text": "accept_swap", "swap_deal_id": deal, "swap_item_id": item}, ca).Code
			} else {
				codes[1] = doRequest(server.handleListClear, "POST", "/api/list/clear?all=true", nil, cb).Code
			}
		})
		for _, c := range codes {
			if c >= 500 {
				t.Fatalf("round %d: status %d (deadlock or failure): %v", round, c, codes)
			}
		}
	}
}

// Gemini #3: a rebuild with nothing to say removes the old cache.
func TestLearning_EmptyRebuildDeletesCache(t *testing.T) {
	server := newTestServer(t)
	ptUser(t, server, "pt-ec", 0, 1) // slider 50: no slider line
	server.db.Exec("INSERT INTO penny_learnings (scope, scope_id, key, value, confidence) VALUES ('user', 'pt-ec', 'preferred_shopping_day', 'Thursday', 0.9)")
	if err := server.refreshContextCache("pt-ec"); err != nil {
		t.Fatal(err)
	}
	if n := ptCount(t, server, "SELECT COUNT(*) FROM penny_context_cache WHERE user_id = 'pt-ec'"); n != 1 {
		t.Fatalf("setup: cache rows = %d, want 1", n)
	}
	// Nothing left to say: the next rebuild removes the old cache.
	server.db.Exec("DELETE FROM penny_learnings WHERE scope_id = 'pt-ec'")
	if err := server.refreshContextCache("pt-ec"); err != nil {
		t.Fatal(err)
	}
	if n := ptCount(t, server, "SELECT COUNT(*) FROM penny_context_cache WHERE user_id = 'pt-ec'"); n != 0 {
		t.Errorf("an empty rebuild left the old cache (%d rows)", n)
	}
}

// Gemini #5: each action needs at least two other brands behind it.
// Accepts from one brand stay hidden even with five shoppers.
func TestCategoryIntel_BrandFloorPerAction(t *testing.T) {
	server := newTestServer(t)
	_, r1 := brandRegister(t, server, "pt-bf-r1@brand.com", "password1234", "RivalOne")
	_, r2 := brandRegister(t, server, "pt-bf-r2@brand.com", "password1234", "RivalTwo")
	cookie, _ := brandRegister(t, server, "pt-bf-spy@brand.com", "password1234", "SpyCo")
	ptDealWithShoppers(t, server, r1, 981, "brisk cola", "One Cola", 3)
	ptDealWithShoppers(t, server, r2, 982, "brisk lime", "Two Lime", 3)
	for i := 0; i < 3; i++ {
		server.db.Exec("INSERT INTO swap_events (user_id, deal_id, action) VALUES (?, 981, 'accepted')", fmt.Sprintf("pt-shopper-981-%d", i))
		server.db.Exec("INSERT INTO swap_events (user_id, deal_id, action) VALUES (?, 981, 'accepted')", fmt.Sprintf("pt-shopper-982-%d", i))
	}
	body := parseJSON(doRequest(server.handleCategoryIntel, "GET", "/brand/category-intel/brisk", nil, []*http.Cookie{cookie}))
	if body["total_offered"].(float64) != 6 {
		t.Errorf("offers from two brands and six shoppers: total_offered = %v, want 6", body["total_offered"])
	}
	if body["swap_outs_suppressed"] != true || body["total_swap_outs"].(float64) != 0 {
		t.Errorf("accepts all on one brand's deal must be hidden: %v", body)
	}
}

// Gemini #6: offers the shopper can no longer see do not count toward the
// three-offer cap.
func TestSwapShow_HiddenOffersDoNotBlockCap(t *testing.T) {
	server := newTestServer(t)
	ptSwapSetup(t, server, 1, "Free of top 9 allergens")
	// Three stale offers on items that have since been edited.
	for i := 0; i < 3; i++ {
		id := 8100 + i
		server.db.Exec("INSERT INTO list_items (id, user_id, name, brand, department, checked) VALUES (?, 'pt-s', 'Peanut Butter', 'Jif', 'Pantry', 0)", id)
		seedSwapOffer(t, server, "pt-s", 880, id)
		server.db.Exec("UPDATE list_items SET name = 'Edited Peanut Butter' WHERE id = ?", id)
	}
	server.db.Exec("DELETE FROM swap_events WHERE item_id = 801")
	if swap := server.checkDealsForItems("pt-s", []ListItem{{ID: 801, Name: "Peanut Butter", Brand: "Jif"}}); swap == nil {
		t.Error("three hidden offers blocked a new one")
	}
}

// Gemini #7: the slider runs from Convenience (0) to Savings (100), and
// Penny's context says so.
func TestLearningContext_SliderMatchesLabels(t *testing.T) {
	server := newTestServer(t)
	ptUser(t, server, "pt-sl", 0, 1)
	for _, c := range []struct {
		slider int
		want   string
	}{{0, "Prefers convenience over savings"}, {100, "Prefers savings over convenience"}} {
		server.db.Exec("UPDATE users SET penny_slider = ? WHERE id = 'pt-sl'", c.slider)
		server.db.Exec("DELETE FROM penny_context_cache WHERE user_id = 'pt-sl'")
		if ctx := server.buildLearningContext("pt-sl"); !strings.Contains(ctx, c.want) {
			t.Errorf("slider %d: context %q lacks %q", c.slider, ctx, c.want)
		}
	}
	server.db.Exec("UPDATE users SET penny_slider = 50 WHERE id = 'pt-sl'")
	if ctx := server.buildLearningContext("pt-sl"); strings.Contains(ctx, "Prefers") {
		t.Errorf("slider 50: context should state no preference: %q", ctx)
	}
}
