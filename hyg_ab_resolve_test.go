package main

// HYG-15: resolving an A/B test.
//
// POST /api/admin/ab-tests/{name}/resolve used to be a bare UPDATE: an unknown
// test answered 200, any winner string was accepted, and a second resolve
// silently overwrote the winner. getVariant also returned "" for a resolved
// test, so resolving with a non-control winner switched every user back to the
// default behaviour instead of serving the winner. A test now resolves once,
// with one of its own variants, and then serves that winner.

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func hyg15Exec(t *testing.T, server *Server, query string, args ...interface{}) {
	t.Helper()
	if _, err := server.db.Exec(query, args...); err != nil {
		t.Fatalf("fixture %q: %v", query, err)
	}
}

// hyg15Mux routes the A/B endpoints the way server.go does, so r.PathValue works.
func hyg15Mux(server *Server) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/admin/ab-tests/{name}/resolve", handleResolveABTest(server))
	mux.HandleFunc("GET /api/ab/variant", handleGetVariant(server))
	mux.HandleFunc("POST /api/ab/event", handleTrackABEvent(server))
	return mux
}

// hyg15CreateTest inserts an active test. variantsJSON is a JSON array.
func hyg15CreateTest(t *testing.T, server *Server, name, variantsJSON string, trafficPct int) {
	t.Helper()
	hyg15Exec(t, server, `INSERT INTO ab_tests (name, description, variants, key_metric, min_sample_per_variant, measurement_days, traffic_pct, status)
		VALUES (?, 'desc', ?, 'conversion', 100, 7, ?, 'active')`, name, variantsJSON, trafficPct)
}

func hyg15Resolve(mux *http.ServeMux, cookie *http.Cookie, name, winner string) *httptest.ResponseRecorder {
	var cookies []*http.Cookie
	if cookie != nil {
		cookies = []*http.Cookie{cookie}
	}
	return doRequestMux(mux, "POST", "/api/admin/ab-tests/"+name+"/resolve", map[string]string{"winner": winner}, cookies)
}

// hyg15State reads a test's status, winner and resolved_at ("" when NULL).
func hyg15State(t *testing.T, server *Server, name string) (status, winner, resolvedAt string) {
	t.Helper()
	err := server.db.QueryRow(`SELECT status, COALESCE(winner, ''), COALESCE(CAST(resolved_at AS TEXT), '') FROM ab_tests WHERE name = ?`, name).
		Scan(&status, &winner, &resolvedAt)
	if err != nil {
		t.Fatalf("reading ab_tests row %q: %v", name, err)
	}
	return status, winner, resolvedAt
}

func hyg15EventCount(t *testing.T, server *Server, name string) int {
	t.Helper()
	var n int
	if err := server.db.QueryRow("SELECT COUNT(*) FROM ab_events WHERE test_name = ?", name).Scan(&n); err != nil {
		t.Fatalf("counting ab_events for %q: %v", name, err)
	}
	return n
}

func TestResolveABTest_UnknownTestIs404(t *testing.T) {
	server := newTestServer(t)
	cookie := loginAdmin(t, server)
	mux := hyg15Mux(server)

	var before int
	if err := server.db.QueryRow("SELECT COUNT(*) FROM ab_tests").Scan(&before); err != nil {
		t.Fatal(err)
	}

	rr := hyg15Resolve(mux, cookie, "nope", "control")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("resolving an unknown test: got %d, want 404: %s", rr.Code, rr.Body.String())
	}
	var after int
	if err := server.db.QueryRow("SELECT COUNT(*) FROM ab_tests").Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Errorf("ab_tests rows %d -> %d: an unknown test must not create or change a row", before, after)
	}
}

func TestResolveABTest_WinnerMustBeAVariant(t *testing.T) {
	server := newTestServer(t)
	cookie := loginAdmin(t, server)
	mux := hyg15Mux(server)
	hyg15CreateTest(t, server, "pick_one", `["control","b"]`, 100)

	rr := hyg15Resolve(mux, cookie, "pick_one", "zzz")
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("a winner that is not a variant: got %d, want 400: %s", rr.Code, rr.Body.String())
	}
	status, winner, resolvedAt := hyg15State(t, server, "pick_one")
	if status != "active" || winner != "" || resolvedAt != "" {
		t.Errorf("after a rejected resolve: status %q, winner %q, resolved_at %q; want active, none, none", status, winner, resolvedAt)
	}

	// Variant names match exactly: a different case is not the variant.
	if rr := hyg15Resolve(mux, cookie, "pick_one", "B"); rr.Code != http.StatusBadRequest {
		t.Errorf("winner %q: got %d, want 400", "B", rr.Code)
	}
	if status, _, _ := hyg15State(t, server, "pick_one"); status != "active" {
		t.Errorf("status = %q after a rejected resolve, want active", status)
	}
}

// Deterministic negative test for the overwrite: a second resolve with another
// winner is refused and the first winner stays.
func TestResolveABTest_SecondResolveWithDifferentWinnerIs409(t *testing.T) {
	server := newTestServer(t)
	cookie := loginAdmin(t, server)
	mux := hyg15Mux(server)
	hyg15CreateTest(t, server, "once_only", `["control","b"]`, 100)

	if rr := hyg15Resolve(mux, cookie, "once_only", "b"); rr.Code != http.StatusOK {
		t.Fatalf("first resolve: got %d, want 200: %s", rr.Code, rr.Body.String())
	}
	_, _, firstResolvedAt := hyg15State(t, server, "once_only")

	rr := hyg15Resolve(mux, cookie, "once_only", "control")
	if rr.Code != http.StatusConflict {
		t.Fatalf("second resolve with another winner: got %d, want 409: %s", rr.Code, rr.Body.String())
	}
	body := parseJSON(rr)
	if body["error"] != "already resolved" || body["winner"] != "b" {
		t.Errorf("409 body = %v, want error 'already resolved' and the stored winner 'b'", body)
	}
	status, winner, resolvedAt := hyg15State(t, server, "once_only")
	if status != "resolved" || winner != "b" || resolvedAt != firstResolvedAt {
		t.Errorf("after the refused resolve: status %q, winner %q, resolved_at %q; want resolved, b, %q", status, winner, resolvedAt, firstResolvedAt)
	}
}

// Idempotency: the same winner twice is a retry, not an overwrite.
func TestResolveABTest_RepeatSameWinnerIsIdempotent(t *testing.T) {
	server := newTestServer(t)
	cookie := loginAdmin(t, server)
	mux := hyg15Mux(server)
	hyg15CreateTest(t, server, "retry_me", `["control","b"]`, 100)

	first := hyg15Resolve(mux, cookie, "retry_me", "b")
	if first.Code != http.StatusOK {
		t.Fatalf("first resolve: got %d, want 200: %s", first.Code, first.Body.String())
	}
	_, _, firstResolvedAt := hyg15State(t, server, "retry_me")
	if firstResolvedAt == "" {
		t.Fatal("resolved_at not set by the first resolve")
	}

	time.Sleep(5 * time.Millisecond) // so an overwrite would show as a later timestamp
	second := hyg15Resolve(mux, cookie, "retry_me", "b")
	if second.Code != http.StatusOK {
		t.Fatalf("repeat resolve with the same winner: got %d, want 200: %s", second.Code, second.Body.String())
	}
	if first.Body.String() != second.Body.String() {
		t.Errorf("repeat body %q differs from the first %q", second.Body.String(), first.Body.String())
	}
	body := parseJSON(second)
	if body["status"] != "resolved" || body["winner"] != "b" {
		t.Errorf("repeat body = %v, want status resolved and winner b", body)
	}
	status, winner, resolvedAt := hyg15State(t, server, "retry_me")
	if status != "resolved" || winner != "b" {
		t.Errorf("status %q, winner %q after the repeat; want resolved, b", status, winner)
	}
	if resolvedAt != firstResolvedAt {
		t.Errorf("resolved_at %q -> %q: the repeat must not rewrite it", firstResolvedAt, resolvedAt)
	}
}

// Concurrent resolves with different winners: exactly one wins, the rest are
// refused, and the stored winner is the one that got the 200. (Paired with the
// deterministic 409 test above; the guard itself is the conditional UPDATE.)
func TestResolveABTest_ConcurrentResolvesOneWinner(t *testing.T) {
	server := newTestServer(t)
	cookie := loginAdmin(t, server)
	mux := hyg15Mux(server)
	variants := []string{"v0", "v1", "v2", "v3", "v4", "v5"}
	hyg15CreateTest(t, server, "race", `["v0","v1","v2","v3","v4","v5"]`, 100)

	codes := make([]int, len(variants))
	hammer(t, len(variants), func(i int) {
		codes[i] = hyg15Resolve(mux, cookie, "race", variants[i]).Code
	})

	won := -1
	for i, code := range codes {
		switch code {
		case http.StatusOK:
			if won != -1 {
				t.Errorf("more than one resolve answered 200: %v", codes)
			}
			won = i
		case http.StatusConflict:
		default:
			t.Errorf("resolve %d answered %d, want 200 or 409: %v", i, code, codes)
		}
	}
	if won == -1 {
		t.Fatalf("no resolve answered 200: %v", codes)
	}
	if _, winner, _ := hyg15State(t, server, "race"); winner != variants[won] {
		t.Errorf("stored winner %q, want %q (the resolve that answered 200)", winner, variants[won])
	}
}

// Auth: only an admin resolves, and a refused call changes nothing.
func TestResolveABTest_RequiresAdmin(t *testing.T) {
	server := newTestServer(t)
	userCookie, _ := loginUser(t, server, "5550321001")
	mux := hyg15Mux(server)
	hyg15CreateTest(t, server, "admin_only", `["control","b"]`, 100)

	if rr := hyg15Resolve(mux, userCookie, "admin_only", "b"); rr.Code != http.StatusForbidden {
		t.Errorf("normal user: got %d, want 403", rr.Code)
	}
	if rr := hyg15Resolve(mux, nil, "admin_only", "b"); rr.Code != http.StatusUnauthorized {
		t.Errorf("no session: got %d, want 401", rr.Code)
	}
	status, winner, resolvedAt := hyg15State(t, server, "admin_only")
	if status != "active" || winner != "" || resolvedAt != "" {
		t.Errorf("after refused calls: status %q, winner %q, resolved_at %q; want active, none, none", status, winner, resolvedAt)
	}
}

// Once resolved, everyone gets the winner, including users the active test kept
// outside its traffic share.
func TestGetVariant_ResolvedTestServesWinner(t *testing.T) {
	server := newTestServer(t)
	cookie := loginAdmin(t, server)
	mux := hyg15Mux(server)
	hyg15CreateTest(t, server, "serve_winner", `["control","b","c"]`, 10)
	users := []string{"user-1", "user-7", "user-42", "user-100", "user-250", "user-999", "user-1234", "user-5678"}

	notWinnerWhileActive := 0
	for _, uid := range users {
		v, err := getVariant(server.db, "serve_winner", uid)
		if err != nil {
			t.Fatalf("getVariant while active, %s: %v", uid, err)
		}
		if v != "b" {
			notWinnerWhileActive++
		}
	}
	if notWinnerWhileActive == 0 {
		t.Fatal("fixture: every user already gets 'b' while the test is active, so serving the winner proves nothing")
	}

	if rr := hyg15Resolve(mux, cookie, "serve_winner", "b"); rr.Code != http.StatusOK {
		t.Fatalf("resolve: got %d, want 200: %s", rr.Code, rr.Body.String())
	}
	for _, uid := range users {
		v, err := getVariant(server.db, "serve_winner", uid)
		if err != nil {
			t.Fatalf("getVariant after resolve, %s: %v", uid, err)
		}
		if v != "b" {
			t.Errorf("getVariant(%s) = %q after resolving with winner b, want b", uid, v)
		}
	}

	// And over HTTP, for a signed-in user.
	userCookie, _ := loginUser(t, server, "5550321002")
	rr := doRequestMux(mux, "GET", "/api/ab/variant?test=serve_winner", nil, []*http.Cookie{userCookie})
	if rr.Code != http.StatusOK || parseJSON(rr)["variant"] != "b" {
		t.Errorf("GET /api/ab/variant after resolve: %d %s, want 200 with variant b", rr.Code, rr.Body.String())
	}
}

// The seeded onboarding test: resolving it with brand_defaults turns brand
// defaults on for everyone (handlers_parse_helpers.go reads this variant).
func TestGetVariant_ResolvedOnboardingServesBrandDefaults(t *testing.T) {
	server := newTestServer(t)
	cookie := loginAdmin(t, server)
	mux := hyg15Mux(server)

	if rr := hyg15Resolve(mux, cookie, "onboarding_v2", "brand_defaults"); rr.Code != http.StatusOK {
		t.Fatalf("resolve onboarding_v2: got %d, want 200: %s", rr.Code, rr.Body.String())
	}
	for _, uid := range []string{"user-1", "user-2", "user-3", "user-4", "user-5", "user-6"} {
		if v, err := getVariant(server.db, "onboarding_v2", uid); err != nil || v != "brand_defaults" {
			t.Errorf("getVariant(onboarding_v2, %s) = %q, %v; want brand_defaults", uid, v, err)
		}
	}
}

// Guard, passes before and after: a test that is not active and has no recorded
// winner still serves nothing, and so does any other non-active status.
func TestGetVariant_NonActiveWithoutWinnerServesNothing(t *testing.T) {
	server := newTestServer(t)
	hyg15Exec(t, server, `INSERT INTO ab_tests (name, description, variants, key_metric, min_sample_per_variant, measurement_days, traffic_pct, status)
		VALUES ('resolved_no_winner', 'desc', '["control","b"]', 'conversion', 100, 7, 100, 'resolved')`)
	hyg15Exec(t, server, `INSERT INTO ab_tests (name, description, variants, key_metric, min_sample_per_variant, measurement_days, traffic_pct, status, winner)
		VALUES ('paused_with_winner', 'desc', '["control","b"]', 'conversion', 100, 7, 100, 'paused', 'b')`)

	for _, name := range []string{"resolved_no_winner", "paused_with_winner", "no_such_test"} {
		for _, uid := range []string{"user-1", "user-2", "user-3"} {
			if v, err := getVariant(server.db, name, uid); err != nil || v != "" {
				t.Errorf("getVariant(%s, %s) = %q, %v; want an empty variant", name, uid, v, err)
			}
		}
	}
}

// Negative: a resolved test collects no more events, even though getVariant now
// returns a variant for it. An active test still records them.
func TestTrackABEvent_ResolvedTestRecordsNothing(t *testing.T) {
	server := newTestServer(t)
	cookie := loginAdmin(t, server)
	mux := hyg15Mux(server)
	hyg15CreateTest(t, server, "stop_counting", `["control","b"]`, 100)

	if err := trackABEvent(server.db, "stop_counting", "user-1", "conversion", 1); err != nil {
		t.Fatalf("trackABEvent while active: %v", err)
	}
	if n := hyg15EventCount(t, server, "stop_counting"); n != 1 {
		t.Fatalf("events while active = %d, want 1", n)
	}

	if rr := hyg15Resolve(mux, cookie, "stop_counting", "b"); rr.Code != http.StatusOK {
		t.Fatalf("resolve: got %d, want 200: %s", rr.Code, rr.Body.String())
	}
	if err := trackABEvent(server.db, "stop_counting", "user-1", "conversion", 1); err != nil {
		t.Errorf("trackABEvent after resolve returned %v, want nil (a silent skip)", err)
	}
	if n := hyg15EventCount(t, server, "stop_counting"); n != 1 {
		t.Errorf("events after resolve = %d, want still 1", n)
	}

	// The HTTP path answers 200 as before and records nothing.
	userCookie, _ := loginUser(t, server, "5550321003")
	rr := doRequestMux(mux, "POST", "/api/ab/event", map[string]interface{}{"test": "stop_counting", "event": "conversion", "value": 1.0}, []*http.Cookie{userCookie})
	if rr.Code != http.StatusOK {
		t.Errorf("POST /api/ab/event for a resolved test: got %d, want 200", rr.Code)
	}
	if n := hyg15EventCount(t, server, "stop_counting"); n != 1 {
		t.Errorf("events after the HTTP call = %d, want still 1", n)
	}
}

// The resolve flow on a production-shaped handle (plain pgx driver wrapped in
// PGDB, see newPlainPgxServer): validate, resolve once, repeat, refuse another
// winner, and serve the winner.
func TestResolveABTest_PlainPgx(t *testing.T) {
	server := newPlainPgxServer(t)
	cookie := loginAdmin(t, server)
	mux := hyg15Mux(server)
	hyg15CreateTest(t, server, "plain", `["control","b"]`, 100)

	if rr := hyg15Resolve(mux, cookie, "plain", "zzz"); rr.Code != http.StatusBadRequest {
		t.Errorf("winner that is not a variant: got %d, want 400", rr.Code)
	}
	if rr := hyg15Resolve(mux, cookie, "plain", "b"); rr.Code != http.StatusOK {
		t.Fatalf("resolve: got %d, want 200: %s", rr.Code, rr.Body.String())
	}
	if rr := hyg15Resolve(mux, cookie, "plain", "b"); rr.Code != http.StatusOK {
		t.Errorf("repeat resolve with the same winner: got %d, want 200", rr.Code)
	}
	if rr := hyg15Resolve(mux, cookie, "plain", "control"); rr.Code != http.StatusConflict {
		t.Errorf("resolve with another winner: got %d, want 409", rr.Code)
	}
	if v, err := getVariant(server.db, "plain", "user-1"); err != nil || v != "b" {
		t.Errorf("getVariant after resolve = %q, %v; want b", v, err)
	}
}

// Rate limit: resolve is a write, so an admin gets abResolveMax calls per window
// and the next is refused with 429 before anything is read or written. The calls
// that fill the bucket carry an invalid winner, so none of them changes the row.
func TestResolveABTest_RateLimited(t *testing.T) {
	server := newTestServer(t)
	cookie := loginAdmin(t, server)
	mux := hyg15Mux(server)
	hyg15CreateTest(t, server, "throttled", `["control","b"]`, 100)

	for i := 0; i < abResolveMax; i++ {
		if rr := hyg15Resolve(mux, cookie, "throttled", "zzz"); rr.Code != http.StatusBadRequest {
			t.Fatalf("call %d of %d: got %d, want 400", i+1, abResolveMax, rr.Code)
		}
	}
	rr := hyg15Resolve(mux, cookie, "throttled", "b")
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("call %d: got %d, want 429: %s", abResolveMax+1, rr.Code, rr.Body.String())
	}
	if status, winner, _ := hyg15State(t, server, "throttled"); status != "active" || winner != "" {
		t.Errorf("a throttled call changed the test: status %q, winner %q", status, winner)
	}
}

// The bucket belongs to one admin: another admin is not throttled by it.
func TestResolveABTest_RateLimitIsPerAdmin(t *testing.T) {
	server := newTestServer(t)
	first := loginAdmin(t, server)
	server.config.AdminClerkUserIDs = append(server.config.AdminClerkUserIDs, "user_test_second_admin")
	secondCookie, secondID := loginUser(t, server, "5550321004")
	hyg15Exec(t, server, "UPDATE users SET clerk_user_id = ? WHERE id = ?", "user_test_second_admin", secondID)
	mux := hyg15Mux(server)
	hyg15CreateTest(t, server, "two_admins", `["control","b"]`, 100)

	for i := 0; i < abResolveMax; i++ {
		hyg15Resolve(mux, first, "two_admins", "zzz")
	}
	if rr := hyg15Resolve(mux, first, "two_admins", "b"); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("first admin past the limit: got %d, want 429", rr.Code)
	}
	if rr := hyg15Resolve(mux, secondCookie, "two_admins", "b"); rr.Code != http.StatusOK {
		t.Errorf("second admin: got %d, want 200 (a separate bucket): %s", rr.Code, rr.Body.String())
	}
}
