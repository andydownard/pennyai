package main

import (
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
)

// G30 (panel B, item 2): dietary capture in onboarding. The server side is
// PATCH /api/preferences, hardened (S1 clean and cap, S2 rate limit, S3
// idempotent), and Penny's learned block carrying the household's allergens.

func y13Patch(server *Server, cookies []*http.Cookie, body interface{}) (int, map[string]interface{}) {
	rr := doRequest(server.handleDietaryPreferences, "PATCH", "/api/preferences", body, cookies)
	return rr.Code, parseJSON(rr)
}

func y13Get(t *testing.T, server *Server, cookies []*http.Cookie) (allergens, diets, avoid []string) {
	t.Helper()
	rr := doRequest(server.handleDietaryPreferences, "GET", "/api/preferences", nil, cookies)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/preferences: got %d, want 200", rr.Code)
	}
	body := parseJSON(rr)
	conv := func(k string) []string {
		out := []string{}
		for _, v := range body[k].([]interface{}) {
			out = append(out, v.(string))
		}
		return out
	}
	return conv("allergens"), conv("diets"), conv("avoid_brands")
}

func y13PeanutDeal(t *testing.T, server *Server) {
	t.Helper()
	if _, err := server.db.Exec(`INSERT INTO brand_deals (id, competitor_product, offer_brand, offer_product, discount_cents, total_budget_cents, status, deal_type, allergen_notes)
		VALUES (930, 'granola', 'Acme', 'Acme Granola', 150, 10000, 'active', 'sku_swap', 'contains peanuts')`); err != nil {
		t.Fatalf("insert deal: %v", err)
	}
}

func y13Household(t *testing.T, server *Server, hhID int, members ...string) {
	t.Helper()
	if _, err := server.db.Exec("INSERT INTO households (id) VALUES (?)", hhID); err != nil {
		t.Fatalf("household: %v", err)
	}
	for i, m := range members {
		role := "member"
		if i == 0 {
			role = "owner"
		}
		if _, err := server.db.Exec("INSERT INTO household_members (household_id, user_id, role) VALUES (?, ?, ?)", hhID, m, role); err != nil {
			t.Fatalf("member %s: %v", m, err)
		}
	}
}

func y13Equal(a, b []string) bool {
	return strings.Join(a, "|") == strings.Join(b, "|")
}

// T7 / S1: trim, lowercase, drop blanks, dedupe; order of first use is kept.
func TestPreferencesPatch_CleansEntries(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5551234567")
	cookies := []*http.Cookie{cookie}
	code, _ := y13Patch(server, cookies, map[string]interface{}{
		"allergens": []string{"  Peanut ", "", "   ", "PEANUT", "Tree Nut", "peanut"},
		"diets":     []string{"Vegan", " vegan", "", "Halal "},
	})
	if code != http.StatusOK {
		t.Fatalf("PATCH: got %d, want 200", code)
	}
	a, d, _ := y13Get(t, server, cookies)
	if !y13Equal(a, []string{"peanut", "tree nut"}) {
		t.Errorf("allergens: got %q, want [peanut tree nut]", a)
	}
	if !y13Equal(d, []string{"vegan", "halal"}) {
		t.Errorf("diets: got %q, want [vegan halal]", d)
	}
}

// T7 / S1: more than 20 entries in a field, or an entry over 40 characters,
// answers 400 "Too many entries." and stores nothing.
func TestPreferencesPatch_CapsEntries(t *testing.T) {
	server := newTestServer(t)
	cookie, uid := loginUser(t, server, "5551234567")
	cookies := []*http.Cookie{cookie}

	twenty := make([]string, 20)
	for i := range twenty {
		twenty[i] = fmt.Sprintf("item%d", i)
	}
	if code, _ := y13Patch(server, cookies, map[string]interface{}{"allergens": twenty}); code != http.StatusOK {
		t.Fatalf("20 entries: got %d, want 200", code)
	}
	// 20 distinct after duplicates and blanks are dropped is still allowed.
	withDupes := append(append([]string{}, twenty...), "ITEM0", " ", "")
	if code, _ := y13Patch(server, cookies, map[string]interface{}{"diets": withDupes}); code != http.StatusOK {
		t.Fatalf("20 distinct with duplicates: got %d, want 200", code)
	}

	cases := map[string]map[string]interface{}{
		"21 allergens":    {"allergens": append(append([]string{}, twenty...), "item20")},
		"21 diets":        {"diets": append(append([]string{}, twenty...), "item20")},
		"21 avoid_brands": {"avoid_brands": append(append([]string{}, twenty...), "item20")},
		"41-char entry":   {"allergens": []string{strings.Repeat("a", 41)}},
	}
	for name, body := range cases {
		code, resp := y13Patch(server, cookies, body)
		if code != http.StatusBadRequest {
			t.Errorf("%s: got %d, want 400", name, code)
		}
		if resp["error"] != "Too many entries." {
			t.Errorf("%s: error %q, want %q", name, resp["error"], "Too many entries.")
		}
	}
	var allergens string
	server.db.QueryRow("SELECT allergens::text FROM user_dietary_profiles WHERE user_id = ?", uid).Scan(&allergens)
	if strings.Contains(allergens, "item20") || strings.Contains(allergens, "aaaa") {
		t.Errorf("a refused PATCH was stored: %s", allergens)
	}
	// Exactly 40 characters is allowed.
	if code, _ := y13Patch(server, cookies, map[string]interface{}{"allergens": []string{strings.Repeat("b", 40)}}); code != http.StatusOK {
		t.Errorf("40-char entry: got %d, want 200", code)
	}
}

// T7 / S2: 30 PATCHes per user per hour; the 31st answers 429. Another user
// is not affected. GET is not limited.
func TestPreferencesPatch_RateLimited(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := loginUser(t, server, "5551234567")
	cookieB, _ := loginUser(t, server, "5559876543")
	for i := 0; i < 30; i++ {
		if code, _ := y13Patch(server, []*http.Cookie{cookieA}, map[string]interface{}{"allergens": []string{"peanut"}}); code != http.StatusOK {
			t.Fatalf("PATCH %d: got %d, want 200", i+1, code)
		}
	}
	code, resp := y13Patch(server, []*http.Cookie{cookieA}, map[string]interface{}{"allergens": []string{"soy"}})
	if code != http.StatusTooManyRequests {
		t.Fatalf("31st PATCH: got %d, want 429", code)
	}
	if resp["error"] != "Too many requests. Give Penny a moment." {
		t.Errorf("429 error: got %q", resp["error"])
	}
	a, _, _ := y13Get(t, server, []*http.Cookie{cookieA})
	if !y13Equal(a, []string{"peanut"}) {
		t.Errorf("the limited PATCH was stored: %q", a)
	}
	if code, _ := y13Patch(server, []*http.Cookie{cookieB}, map[string]interface{}{"allergens": []string{"soy"}}); code != http.StatusOK {
		t.Errorf("other user's PATCH: got %d, want 200", code)
	}
}

// T7 / S3: the same body twice leaves one row with the same values.
func TestPreferencesPatch_Idempotent(t *testing.T) {
	server := newTestServer(t)
	cookie, uid := loginUser(t, server, "5551234567")
	body := map[string]interface{}{"allergens": []string{"peanut"}, "diets": []string{"vegan"}}
	for i := 0; i < 2; i++ {
		if code, _ := y13Patch(server, []*http.Cookie{cookie}, body); code != http.StatusOK {
			t.Fatalf("PATCH %d: got %d", i+1, code)
		}
	}
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM user_dietary_profiles WHERE user_id = ?", uid).Scan(&n)
	if n != 1 {
		t.Errorf("profile rows: got %d, want 1", n)
	}
	a, d, _ := y13Get(t, server, []*http.Cookie{cookie})
	if !y13Equal(a, []string{"peanut"}) || !y13Equal(d, []string{"vegan"}) {
		t.Errorf("after two PATCHes: allergens %q diets %q", a, d)
	}
}

// The sheet sends allergens and diets only; avoid_brands is kept.
func TestPreferencesPatch_SheetBodyKeepsAvoidBrands(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5551234567")
	cookies := []*http.Cookie{cookie}
	y13Patch(server, cookies, map[string]interface{}{"avoid_brands": []string{"acme"}})
	if code, _ := y13Patch(server, cookies, map[string]interface{}{"allergens": []string{"peanut"}, "diets": []string{}}); code != http.StatusOK {
		t.Fatalf("PATCH: got %d", code)
	}
	_, _, ab := y13Get(t, server, cookies)
	if !y13Equal(ab, []string{"acme"}) {
		t.Errorf("avoid_brands: got %q, want [acme]", ab)
	}
}

// T7: auth. No session, no read and no write.
func TestPreferencesPatch_Unauthenticated(t *testing.T) {
	server := newTestServer(t)
	if code, _ := y13Patch(server, nil, map[string]interface{}{"allergens": []string{"peanut"}}); code != http.StatusUnauthorized {
		t.Errorf("PATCH without a session: got %d, want 401", code)
	}
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM user_dietary_profiles").Scan(&n)
	if n != 0 {
		t.Errorf("profile rows after an unauthenticated PATCH: got %d, want 0", n)
	}
}

// T7: cross-user. User B's GET never shows user A's profile, and B's PATCH
// does not touch A's row.
func TestPreferences_CrossUser(t *testing.T) {
	server := newTestServer(t)
	cookieA, _ := loginUser(t, server, "5551234567")
	cookieB, _ := loginUser(t, server, "5559876543")
	y13Patch(server, []*http.Cookie{cookieA}, map[string]interface{}{"allergens": []string{"peanut"}, "diets": []string{"vegan"}})
	a, d, _ := y13Get(t, server, []*http.Cookie{cookieB})
	if len(a) != 0 || len(d) != 0 {
		t.Errorf("user B sees allergens %q diets %q, want none", a, d)
	}
	y13Patch(server, []*http.Cookie{cookieB}, map[string]interface{}{"allergens": []string{"soy"}})
	a, _, _ = y13Get(t, server, []*http.Cookie{cookieA})
	if !y13Equal(a, []string{"peanut"}) {
		t.Errorf("user A's allergens after B's PATCH: %q, want [peanut]", a)
	}
}

// T4: after PATCH {"allergens":["peanut"]}, a deal noted "contains peanuts" is
// not offered on add and accepting it is refused; the same for a housemate.
func TestPreferencesPatch_AllergenBlocksSwapForUserAndHousemate(t *testing.T) {
	server := newTestServer(t)
	cookies1 := reb2User(t, server, "user-1", "clerk-user-1", 1, "-4 days")
	cookies2 := reb2User(t, server, "user-2", "clerk-user-2", 1, "-4 days")
	y13Household(t, server, 1, "user-1", "user-2")
	y13PeanutDeal(t, server)
	items := func(uid string, id int) []ListItem {
		server.db.Exec("INSERT INTO list_items (id, user_id, name, brand, department, checked) VALUES (?, ?, 'Granola', 'Generic', 'Pantry & Dry Goods', 0) ON CONFLICT DO NOTHING", id, uid)
		return []ListItem{{ID: id, Name: "Granola", Department: "Pantry & Dry Goods"}}
	}

	// Control: before any allergen is declared, the deal is offered.
	if swap := server.checkDealsForItems("user-1", items("user-1", 1)); swap == nil || swap.DealID != 930 {
		t.Fatalf("control: want deal 930 offered before the PATCH, got %+v", swap)
	}
	server.db.Exec("DELETE FROM swap_events")

	if code, _ := y13Patch(server, cookies1, map[string]interface{}{"allergens": []string{"peanut"}}); code != http.StatusOK {
		t.Fatalf("PATCH: got %d", code)
	}
	for _, c := range []struct {
		uid     string
		itemID  int
		cookies []*http.Cookie
	}{{"user-1", 1, cookies1}, {"user-2", 2, cookies2}} {
		if swap := server.checkDealsForItems(c.uid, items(c.uid, c.itemID)); swap != nil && swap.DealID == 930 {
			t.Errorf("%s was offered deal 930 (contains peanuts)", c.uid)
		}
		seedSwapOffer(t, server, c.uid, 930, c.itemID)
		if code := reb2Accept(server, 930, c.itemID, c.cookies); code != http.StatusBadRequest {
			t.Errorf("%s accept of deal 930: got %d, want 400", c.uid, code)
		}
	}
	if n := reb2Count(t, server, "SELECT COUNT(*) FROM swap_rebates WHERE deal_id = 930"); n != 0 {
		t.Errorf("swap_rebates rows: got %d, want 0", n)
	}
}

// T5: after the PATCH, the learned-context block contains "- Allergens:" with
// peanut, even when a context was cached before the PATCH.
func TestPreferencesPatch_LearnedContextHasAllergen(t *testing.T) {
	server := newTestServer(t)
	cookies := reb2User(t, server, "user-1", "clerk-user-1", 0, "-4 days")
	server.db.Exec("UPDATE users SET penny_autotune = 1 WHERE id = 'user-1'")
	stale := encodeContextCache(learningContextHeader + "\n- Usually shops on: Monday")
	server.db.Exec("INSERT INTO penny_context_cache (user_id, context_json, computed_at) VALUES ('user-1', ?, datetime('now'))", stale)

	if code, _ := y13Patch(server, cookies, map[string]interface{}{"allergens": []string{"peanut"}}); code != http.StatusOK {
		t.Fatalf("PATCH: got %d", code)
	}
	ctx := server.buildLearningContext("user-1")
	line := lineContaining(t, ctx, "- Allergens:")
	if !strings.Contains(line, "peanut") {
		t.Errorf("allergens line lacks peanut: %q", line)
	}
}

// Priya's follow-up: Penny's learned block uses the household's allergens,
// as the swap filter does. A housemate's peanut allergy reaches the prompt
// as a fact inside <learned_data>, with the rule outside the fence. A user in
// another household never sees it.
func TestLearnedContext_HousemateAllergenOutsideFenceRule(t *testing.T) {
	server := newTestServer(t)
	reb2User(t, server, "user-1", "clerk-user-1", 1, "-4 days")
	cookies2 := reb2User(t, server, "user-2", "clerk-user-2", 1, "-4 days")
	reb2User(t, server, "user-3", "clerk-user-3", 2, "-4 days")
	y13Household(t, server, 1, "user-1", "user-2")
	y13Household(t, server, 2, "user-3")
	server.db.Exec("UPDATE users SET penny_autotune = 1")
	// A context cached for user-1 before the housemate's PATCH must not hide it.
	stale := encodeContextCache(learningContextHeader + "\n- Usually shops on: Monday")
	server.db.Exec("INSERT INTO penny_context_cache (user_id, context_json, computed_at) VALUES ('user-1', ?, datetime('now'))", stale)

	if code, _ := y13Patch(server, cookies2, map[string]interface{}{"allergens": []string{"peanut"}}); code != http.StatusOK {
		t.Fatalf("housemate PATCH: got %d", code)
	}

	ctx := server.buildLearningContext("user-1")
	line := lineContaining(t, ctx, "- Allergens:")
	if !strings.Contains(line, "peanut") {
		t.Fatalf("user-1's allergens line lacks the housemate's peanut: %q", line)
	}

	_, body := stubAnthropic(t, 200, `{"action":"add","items":[{"name":"Milk"}],"message":"Added!"}`)
	if _, err := parseCommandWithClaude("test-key", "add milk", nil, "", ctx); err != nil {
		t.Fatalf("parseCommandWithClaude: %v", err)
	}
	sys := systemPromptOf(t, *body)
	open := strings.Index(sys, "<learned_data>")
	if open < 0 {
		t.Fatal("no <learned_data> fence")
	}
	rule := strings.Index(strings.ToLower(sys), "never suggest products containing")
	if rule < 0 || rule > open {
		t.Errorf("allergen rule missing or inside the fence (rule at %d, fence at %d)", rule, open)
	}
	if p := strings.Index(sys, "peanut"); p < open {
		t.Errorf("housemate's allergen not inside the fence (at %d, fence at %d)", p, open)
	}

	// Scoped to the household: user-3 (another household) does not get it.
	if ctx3 := server.rebuildLearningContext(server.db, "user-3"); strings.Contains(ctx3, "peanut") {
		t.Errorf("user in another household sees the peanut allergy: %q", ctx3)
	}
}

// Without a household, the learned block still carries the user's own
// allergens (unchanged behavior).
func TestLearnedContext_NoHouseholdUsesOwnAllergens(t *testing.T) {
	server := newTestServer(t)
	reb2User(t, server, "user-1", "clerk-user-1", 0, "-4 days")
	reb2User(t, server, "user-2", "clerk-user-2", 0, "-4 days")
	server.db.Exec("UPDATE users SET penny_autotune = 1")
	server.db.Exec(`INSERT INTO user_dietary_profiles (user_id, allergens, diets) VALUES ('user-1', '["sesame"]', '[]'), ('user-2', '["peanut"]', '[]')`)
	ctx := server.rebuildLearningContext(server.db, "user-1")
	line := lineContaining(t, ctx, "- Allergens:")
	if !strings.Contains(line, "sesame") || strings.Contains(line, "peanut") {
		t.Errorf("allergens line: %q, want sesame only", line)
	}
}

// T6: every onboarding chip allergen value is a key of allergenSynonyms, so
// each chip matches all of its synonyms in the swap filter.
func TestOnboardingAllergenChipsAreSynonymKeys(t *testing.T) {
	src, err := os.ReadFile("frontend/src/dietaryChoices.ts")
	if err != nil {
		t.Fatalf("read chip list: %v", err)
	}
	block := regexp.MustCompile(`(?s)export const ALLERGEN_CHOICES[^\[]*\[(.*?)\n\]`).FindSubmatch(src)
	if block == nil {
		t.Fatal("ALLERGEN_CHOICES not found")
	}
	values := regexp.MustCompile(`value:\s*'([^']+)'`).FindAllSubmatch(block[1], -1)
	want := []string{"peanut", "tree nut", "milk", "egg", "gluten", "soy", "fish", "shellfish", "sesame"}
	var got []string
	for _, v := range values {
		got = append(got, string(v[1]))
	}
	if !y13Equal(got, want) {
		t.Errorf("allergen chip values: got %q, want %q", got, want)
	}
	for _, v := range got {
		if _, ok := allergenSynonyms[v]; !ok {
			t.Errorf("chip value %q is not a key of allergenSynonyms", v)
		}
	}
}

// y13Warm caches the user's learned context, as the nightly job does.
func y13Warm(t *testing.T, server *Server, uid string) {
	t.Helper()
	enc := encodeContextCache(server.rebuildLearningContext(server.db, uid))
	if _, err := server.db.Exec(`INSERT INTO penny_context_cache (user_id, context_json, computed_at)
		VALUES (?, ?, datetime('now')) ON CONFLICT(user_id) DO UPDATE SET context_json = ?`, uid, enc, enc); err != nil {
		t.Fatalf("warm cache for %s: %v", uid, err)
	}
}

func y13Allergens(server *Server, uid string) string {
	for _, line := range strings.Split(server.buildLearningContext(uid), "\n") {
		if strings.HasPrefix(line, "- Allergens:") {
			return line
		}
	}
	return ""
}

// Review blocking 1: a cached context must not keep a former household's
// allergens after a leave, and a joiner must get the new household's.
func TestLearnedContext_LeaveClearsHouseholdAllergens(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5551730001")
	cookieB, userB := loginUser(t, server, "5551730002")
	cookieC, userC := loginUser(t, server, "5551730003")
	hbJoin(t, server, cookieB, hbInvite(t, server, cookieA), http.StatusOK)
	hbJoin(t, server, cookieC, hbInvite(t, server, cookieA), http.StatusOK)
	y13Patch(server, []*http.Cookie{cookieA}, map[string]interface{}{"allergens": []string{"peanut"}})
	y13Patch(server, []*http.Cookie{cookieB}, map[string]interface{}{"allergens": []string{"sesame"}})
	for _, u := range []string{userA, userB, userC} {
		y13Warm(t, server, u)
	}
	if line := y13Allergens(server, userB); !strings.Contains(line, "peanut") {
		t.Fatalf("precondition: B's context lacks A's peanut: %q", line)
	}

	hbLeave(t, server, cookieB)

	if line := y13Allergens(server, userB); strings.Contains(line, "peanut") {
		t.Errorf("leaver B still carries the former household's peanut: %q", line)
	}
	if line := y13Allergens(server, userB); !strings.Contains(line, "sesame") {
		t.Errorf("leaver B lost its own sesame: %q", line)
	}
	for _, u := range []string{userA, userC} {
		if line := y13Allergens(server, u); strings.Contains(line, "sesame") {
			t.Errorf("former housemate %s still carries the leaver's sesame: %q", u, line)
		}
	}
}

func TestLearnedContext_JoinClearsBothHouseholds(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5551730011")
	cookieB, userB := loginUser(t, server, "5551730012")
	cookieC, userC := loginUser(t, server, "5551730013")
	cookieD, userD := loginUser(t, server, "5551730014")
	// A's household: A and B. C's household: C and D.
	hbJoin(t, server, cookieB, hbInvite(t, server, cookieA), http.StatusOK)
	hbJoin(t, server, cookieD, hbInvite(t, server, cookieC), http.StatusOK)
	y13Patch(server, []*http.Cookie{cookieA}, map[string]interface{}{"allergens": []string{"peanut"}})
	y13Patch(server, []*http.Cookie{cookieD}, map[string]interface{}{"allergens": []string{"soy"}})
	for _, u := range []string{userA, userB, userC, userD} {
		y13Warm(t, server, u)
	}

	// D moves to A's household.
	hbJoin(t, server, cookieD, hbInvite(t, server, cookieA), http.StatusOK)

	if line := y13Allergens(server, userD); !strings.Contains(line, "peanut") {
		t.Errorf("joiner D lacks the new household's peanut: %q", line)
	}
	for _, u := range []string{userA, userB} {
		if line := y13Allergens(server, u); !strings.Contains(line, "soy") {
			t.Errorf("new housemate %s lacks the joiner's soy: %q", u, line)
		}
	}
	if line := y13Allergens(server, userC); strings.Contains(line, "soy") {
		t.Errorf("D's former housemate C still carries D's soy: %q", line)
	}
}

// A reset removes the user's allergens from every housemate's cached context.
func TestPreferenceReset_ClearsHousemateCache(t *testing.T) {
	server := newTestServer(t)
	cookieA, userA := loginUser(t, server, "5551730021")
	cookieB, userB := loginUser(t, server, "5551730022")
	hbJoin(t, server, cookieB, hbInvite(t, server, cookieA), http.StatusOK)
	y13Patch(server, []*http.Cookie{cookieB}, map[string]interface{}{"allergens": []string{"peanut"}})
	y13Warm(t, server, userA)
	if rr := doRequest(server.handlePreferenceReset, "DELETE", "/api/preferences/reset", nil, []*http.Cookie{cookieB}); rr.Code != http.StatusOK {
		t.Fatalf("reset: got %d", rr.Code)
	}
	if line := y13Allergens(server, userA); strings.Contains(line, "peanut") {
		t.Errorf("housemate A still carries B's reset peanut: %q", line)
	}
	_ = userB
}

// y13BreakRead makes the profile read fail (not "no rows") while writes
// still work: a NULL avoid_brands cannot scan into a string.
func y13BreakRead(t *testing.T, server *Server, uid string) {
	t.Helper()
	if _, err := server.db.Exec("ALTER TABLE user_dietary_profiles ALTER COLUMN avoid_brands DROP NOT NULL"); err != nil {
		t.Fatalf("alter: %v", err)
	}
	if _, err := server.db.Exec("UPDATE user_dietary_profiles SET avoid_brands = NULL WHERE user_id = ?", uid); err != nil {
		t.Fatalf("null: %v", err)
	}
}

// Review blocking 2: a read error is a 500, never an empty profile. The PATCH
// no longer reads the profile (release review #3: it merges in one SQL
// statement), so a field it does not send is never overwritten.
func TestPreferences_ReadErrorIs500AndPatchKeepsUnsentFields(t *testing.T) {
	server := newTestServer(t)
	cookie, uid := loginUser(t, server, "5551730031")
	cookies := []*http.Cookie{cookie}
	y13Patch(server, cookies, map[string]interface{}{"allergens": []string{"peanut"}, "diets": []string{"vegan"}})
	y13BreakRead(t, server, uid)

	if rr := doRequest(server.handleDietaryPreferences, "GET", "/api/preferences", nil, cookies); rr.Code != http.StatusInternalServerError {
		t.Errorf("GET on a read error: got %d, want 500", rr.Code)
	}
	if code, _ := y13Patch(server, cookies, map[string]interface{}{"allergens": []string{"peanut", "soy"}}); code != http.StatusOK {
		t.Errorf("PATCH: got %d, want 200", code)
	}
	var allergens, diets string
	server.db.QueryRow("SELECT allergens::text, diets::text FROM user_dietary_profiles WHERE user_id = ?", uid).Scan(&allergens, &diets)
	if allergens != `["peanut", "soy"]` || diets != `["vegan"]` {
		t.Errorf("after PATCH: allergens %s diets %s, want the new allergens and the unsent diets kept", allergens, diets)
	}
}
