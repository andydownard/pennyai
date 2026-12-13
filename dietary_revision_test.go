package main

import (
	"net/http"
	"testing"
)

// Release review of PRs 155/156, data-loss item #3.

// --- #3: a stale dietary form must not erase what another tab saved ---

func rrPrefsRevision(t *testing.T, server *Server, cookies []*http.Cookie) float64 {
	t.Helper()
	rr := doRequest(server.handleDietaryPreferences, "GET", "/api/preferences", nil, cookies)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/preferences: %d", rr.Code)
	}
	rev, ok := parseJSON(rr)["revision"].(float64)
	if !ok {
		t.Fatalf("GET /api/preferences has no numeric revision: %s", rr.Body.String())
	}
	return rev
}

func TestPreferencesPatch_StaleRevisionIs409AndKeepsOtherTabsAllergy(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5558030001")
	cookies := []*http.Cookie{cookie}

	// Both tabs open the sheet on the same revision.
	rev := rrPrefsRevision(t, server, cookies)
	if rev != 0 {
		t.Fatalf("revision with no profile = %v, want 0", rev)
	}

	// Tab A saves an allergy.
	code, body := y13Patch(server, cookies, map[string]interface{}{"allergens": []string{"peanut"}, "revision": rev})
	if code != http.StatusOK {
		t.Fatalf("tab A PATCH: %d %v", code, body)
	}
	if newRev, _ := body["revision"].(float64); newRev <= rev {
		t.Fatalf("PATCH response revision = %v, want greater than %v", body["revision"], rev)
	}

	// Tab B, still on the old revision, saves a diet: refused.
	code, body = y13Patch(server, cookies, map[string]interface{}{"allergens": []string{}, "diets": []string{"vegan"}, "revision": rev})
	if code != http.StatusConflict {
		t.Fatalf("stale PATCH: got %d %v, want 409", code, body)
	}
	a, d, _ := y13Get(t, server, cookies)
	if !y13Equal(a, []string{"peanut"}) || len(d) != 0 {
		t.Fatalf("after stale PATCH: allergens %q diets %q, want [peanut] and []", a, d)
	}

	// Reloaded, tab B saves again on the fresh revision.
	fresh := rrPrefsRevision(t, server, cookies)
	code, _ = y13Patch(server, cookies, map[string]interface{}{"diets": []string{"vegan"}, "revision": fresh})
	if code != http.StatusOK {
		t.Fatalf("fresh PATCH: %d", code)
	}
	a, d, _ = y13Get(t, server, cookies)
	if !y13Equal(a, []string{"peanut"}) || !y13Equal(d, []string{"vegan"}) {
		t.Fatalf("after fresh PATCH: allergens %q diets %q", a, d)
	}
}

func TestPreferencesPatch_SameRevisionTwiceSecondIs409(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5558030002")
	cookies := []*http.Cookie{cookie}
	y13Patch(server, cookies, map[string]interface{}{"allergens": []string{"milk"}})
	rev := rrPrefsRevision(t, server, cookies)
	body := map[string]interface{}{"diets": []string{"halal"}, "revision": rev}
	if code, _ := y13Patch(server, cookies, body); code != http.StatusOK {
		t.Fatalf("first PATCH: %d", code)
	}
	if code, _ := y13Patch(server, cookies, body); code != http.StatusConflict {
		t.Fatalf("replayed PATCH: %d, want 409", code)
	}
	a, d, _ := y13Get(t, server, cookies)
	if !y13Equal(a, []string{"milk"}) || !y13Equal(d, []string{"halal"}) {
		t.Fatalf("allergens %q diets %q", a, d)
	}
}

func TestPreferencesPatch_NoRevisionStillMergesFields(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5558030003")
	cookies := []*http.Cookie{cookie}
	y13Patch(server, cookies, map[string]interface{}{"allergens": []string{"egg"}})
	if code, _ := y13Patch(server, cookies, map[string]interface{}{"diets": []string{"kosher"}}); code != http.StatusOK {
		t.Fatalf("PATCH without revision: %d", code)
	}
	a, d, _ := y13Get(t, server, cookies)
	if !y13Equal(a, []string{"egg"}) || !y13Equal(d, []string{"kosher"}) {
		t.Fatalf("allergens %q diets %q", a, d)
	}
}

func TestPreferencesPatch_RevisionIsPerUser(t *testing.T) {
	server := newTestServer(t)
	c1, _ := loginUser(t, server, "5558030004")
	c2, _ := loginUser(t, server, "5558030005")
	y13Patch(server, []*http.Cookie{c1}, map[string]interface{}{"allergens": []string{"soy"}, "revision": 0})
	// The other user's first save on revision 0 is not a conflict.
	if code, _ := y13Patch(server, []*http.Cookie{c2}, map[string]interface{}{"allergens": []string{"fish"}, "revision": 0}); code != http.StatusOK {
		t.Fatalf("second user's PATCH: %d", code)
	}
	a, _, _ := y13Get(t, server, []*http.Cookie{c1})
	if !y13Equal(a, []string{"soy"}) {
		t.Fatalf("first user's allergens = %q", a)
	}
}
