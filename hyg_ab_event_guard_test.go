package main

// HYG-17: POST /api/ab/event.
//
// Any signed-in user could post any event string with any value, any number of
// times, and each call added a row to ab_events: one value of 1e9, or one user
// tapping a hundred times, decided the analysis. The endpoint now records only
// the test's key metric, clamps the value to [0, 1000], keeps one row per user
// per event (a unique index, so a raced double tap cannot add a second row) and
// rate limits each user. The client contract stays fire-and-forget: anything
// that is not recorded still answers 200.

import (
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"testing"
)

const hyg17Metric = "swap_accepted"

func hyg17Mux(server *Server) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/ab/event", handleTrackABEvent(server))
	return mux
}

// hyg17CreateTest inserts an active test with 100% traffic and key metric
// swap_accepted.
func hyg17CreateTest(t *testing.T, server *Server, name string) {
	t.Helper()
	if _, err := server.db.Exec(`INSERT INTO ab_tests (name, description, variants, key_metric, min_sample_per_variant, measurement_days, traffic_pct, status)
		VALUES (?, 'desc', '["control","b"]', ?, 100, 7, 100, 'active')`, name, hyg17Metric); err != nil {
		t.Fatalf("creating test %q: %v", name, err)
	}
}

func hyg17Post(mux *http.ServeMux, cookie *http.Cookie, body map[string]interface{}) int {
	var cookies []*http.Cookie
	if cookie != nil {
		cookies = []*http.Cookie{cookie}
	}
	return doRequestMux(mux, "POST", "/api/ab/event", body, cookies).Code
}

func hyg17Count(t *testing.T, server *Server, where string, args ...interface{}) int {
	t.Helper()
	var n int
	if err := server.db.QueryRow("SELECT COUNT(*) FROM ab_events WHERE "+where, args...).Scan(&n); err != nil {
		t.Fatalf("counting ab_events where %s: %v", where, err)
	}
	return n
}

// Positive: one key-metric event from a user in the test is stored once, under
// the user's variant, with the value sent.
func TestABEvent_KeyMetricIsStored(t *testing.T) {
	server := newTestServer(t)
	mux := hyg17Mux(server)
	hyg17CreateTest(t, server, "g_pos")
	cookie, userID := loginUser(t, server, "5550417001")

	if code := hyg17Post(mux, cookie, map[string]interface{}{"test": "g_pos", "event": hyg17Metric, "value": 2.5}); code != http.StatusOK {
		t.Fatalf("POST key metric: got %d, want 200", code)
	}
	want, err := getVariant(server.db, "g_pos", userID)
	if err != nil || want == "" {
		t.Fatalf("getVariant: %q, %v", want, err)
	}
	var variant, event string
	var value float64
	if err := server.db.QueryRow(`SELECT variant, event, value FROM ab_events WHERE test_name = 'g_pos' AND user_id = ?`, userID).
		Scan(&variant, &event, &value); err != nil {
		t.Fatalf("reading the stored event: %v", err)
	}
	if variant != want || event != hyg17Metric || value != 2.5 {
		t.Errorf("stored (%q, %q, %v), want (%q, %q, 2.5)", variant, event, value, want, hyg17Metric)
	}
}

// Negative: an event that is not the test's key metric answers 200 (the client
// fires and forgets) and writes nothing.
func TestABEvent_UnknownEventIsNotStored(t *testing.T) {
	server := newTestServer(t)
	mux := hyg17Mux(server)
	hyg17CreateTest(t, server, "g_unknown")
	cookie, _ := loginUser(t, server, "5550417002")

	for _, ev := range []string{"made_up", "swap_declined", strings.ToUpper(hyg17Metric)} {
		if code := hyg17Post(mux, cookie, map[string]interface{}{"test": "g_unknown", "event": ev, "value": 1}); code != http.StatusOK {
			t.Errorf("POST %q: got %d, want 200", ev, code)
		}
	}
	if n := hyg17Count(t, server, "test_name = 'g_unknown'"); n != 0 {
		t.Errorf("rows after non-key-metric events = %d, want 0", n)
	}
}

// Over-long names are refused before any database work.
func TestABEvent_OverlongNamesRefused(t *testing.T) {
	server := newTestServer(t)
	mux := hyg17Mux(server)
	cookie, _ := loginUser(t, server, "5550417003")
	long := strings.Repeat("x", 65)

	for _, body := range []map[string]interface{}{
		{"test": long, "event": hyg17Metric},
		{"test": "g_long", "event": long},
	} {
		if code := hyg17Post(mux, cookie, body); code != http.StatusBadRequest {
			t.Errorf("POST %v: got %d, want 400", body, code)
		}
	}
	if n := hyg17Count(t, server, "TRUE"); n != 0 {
		t.Errorf("rows after over-long names = %d, want 0", n)
	}
}

// The value is clamped to [0, 1000]; a missing value counts as 1.
func TestABEvent_ValueIsClamped(t *testing.T) {
	server := newTestServer(t)
	mux := hyg17Mux(server)
	hyg17CreateTest(t, server, "g_clamp")

	cases := []struct {
		phone string
		value interface{}
		want  float64
	}{
		{"5550417010", 1e9, 1000},
		{"5550417011", -50.0, 0},
		{"5550417012", nil, 1},
		{"5550417013", 999.5, 999.5},
	}
	for _, c := range cases {
		cookie, userID := loginUser(t, server, c.phone)
		body := map[string]interface{}{"test": "g_clamp", "event": hyg17Metric}
		if c.value != nil {
			body["value"] = c.value
		}
		if code := hyg17Post(mux, cookie, body); code != http.StatusOK {
			t.Fatalf("POST value %v: got %d, want 200", c.value, code)
		}
		var got float64
		if err := server.db.QueryRow(`SELECT value FROM ab_events WHERE test_name = 'g_clamp' AND user_id = ?`, userID).Scan(&got); err != nil {
			t.Fatalf("reading value for %v: %v", c.value, err)
		}
		if got != c.want {
			t.Errorf("value %v stored as %v, want %v", c.value, got, c.want)
		}
	}
}

func TestClampABValue(t *testing.T) {
	for _, c := range []struct{ in, want float64 }{
		{math.NaN(), 1}, {math.Inf(1), 1}, {math.Inf(-1), 1},
		{0, 0}, {-0.5, 0}, {1, 1}, {1000, 1000}, {1000.01, 1000}, {1e300, 1000},
	} {
		if got := clampABValue(c.in); got != c.want {
			t.Errorf("clampABValue(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}

// Idempotency: the same event from the same user, sent again, keeps one row
// and the first value.
func TestABEvent_SameEventTwiceWritesOneRow(t *testing.T) {
	server := newTestServer(t)
	mux := hyg17Mux(server)
	hyg17CreateTest(t, server, "g_twice")
	cookie, userID := loginUser(t, server, "5550417020")

	for i, v := range []float64{3, 7} {
		if code := hyg17Post(mux, cookie, map[string]interface{}{"test": "g_twice", "event": hyg17Metric, "value": v}); code != http.StatusOK {
			t.Fatalf("POST %d: got %d, want 200", i+1, code)
		}
	}
	if n := hyg17Count(t, server, "test_name = 'g_twice' AND user_id = ?", userID); n != 1 {
		t.Fatalf("rows after the same event twice = %d, want 1", n)
	}
	var value float64
	server.db.QueryRow(`SELECT value FROM ab_events WHERE test_name = 'g_twice' AND user_id = ?`, userID).Scan(&value)
	if value != 3 {
		t.Errorf("value = %v, want the first value 3", value)
	}
}

// Idempotency under a race: concurrent double taps still leave one row. The
// unique index decides, not a check-then-insert.
func TestABEvent_ConcurrentSameEventWritesOneRow(t *testing.T) {
	for _, plain := range []bool{false, true} {
		t.Run(fmt.Sprintf("plainPgx=%v", plain), func(t *testing.T) {
			var server *Server
			if plain {
				server = newPlainPgxServer(t)
			} else {
				server = newTestServer(t)
			}
			mux := hyg17Mux(server)
			hyg17CreateTest(t, server, "g_race")
			cookie, userID := loginUser(t, server, "5550417021")

			var wg sync.WaitGroup
			codes := make([]int, 12)
			for i := range codes {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					codes[i] = hyg17Post(mux, cookie, map[string]interface{}{"test": "g_race", "event": hyg17Metric})
				}(i)
			}
			wg.Wait()
			for i, c := range codes {
				if c != http.StatusOK {
					t.Errorf("request %d: got %d, want 200", i, c)
				}
			}
			if n := hyg17Count(t, server, "test_name = 'g_race' AND user_id = ?", userID); n != 1 {
				t.Errorf("rows after concurrent double taps = %d, want 1", n)
			}
		})
	}
}

// Rate limit: 60 calls a minute per user, then 429. Another user is not
// affected.
func TestABEvent_RateLimited(t *testing.T) {
	server := newTestServer(t)
	mux := hyg17Mux(server)
	hyg17CreateTest(t, server, "g_rate")
	cookie, _ := loginUser(t, server, "5550417030")

	for i := 1; i <= abEventMax; i++ {
		if code := hyg17Post(mux, cookie, map[string]interface{}{"test": "g_rate", "event": hyg17Metric}); code != http.StatusOK {
			t.Fatalf("call %d: got %d, want 200", i, code)
		}
	}
	if code := hyg17Post(mux, cookie, map[string]interface{}{"test": "g_rate", "event": hyg17Metric}); code != http.StatusTooManyRequests {
		t.Errorf("call %d: got %d, want 429", abEventMax+1, code)
	}
	other, _ := loginUser(t, server, "5550417031")
	if code := hyg17Post(mux, other, map[string]interface{}{"test": "g_rate", "event": hyg17Metric}); code != http.StatusOK {
		t.Errorf("another user's first call: got %d, want 200", code)
	}
}

// Auth: no session answers 401 and writes nothing.
func TestABEvent_RequiresSession(t *testing.T) {
	server := newTestServer(t)
	mux := hyg17Mux(server)
	hyg17CreateTest(t, server, "g_auth")

	if code := hyg17Post(mux, nil, map[string]interface{}{"test": "g_auth", "event": hyg17Metric}); code != http.StatusUnauthorized {
		t.Errorf("no session: got %d, want 401", code)
	}
	if n := hyg17Count(t, server, "test_name = 'g_auth'"); n != 0 {
		t.Errorf("rows without a session = %d, want 0", n)
	}
}

// Cross-user: a row is always the caller's, whatever the body says, and one
// user's row does not stop another user's.
func TestABEvent_CrossUser(t *testing.T) {
	server := newTestServer(t)
	mux := hyg17Mux(server)
	hyg17CreateTest(t, server, "g_cross")
	cookieA, userA := loginUser(t, server, "5550417040")
	cookieB, userB := loginUser(t, server, "5550417041")

	// A names B in the body: the row is still A's, and B has none.
	if code := hyg17Post(mux, cookieA, map[string]interface{}{"test": "g_cross", "event": hyg17Metric, "user_id": userB}); code != http.StatusOK {
		t.Fatalf("A's POST: got %d, want 200", code)
	}
	if n := hyg17Count(t, server, "test_name = 'g_cross' AND user_id = ?", userB); n != 0 {
		t.Fatalf("rows for B after A's call = %d, want 0", n)
	}
	if n := hyg17Count(t, server, "test_name = 'g_cross' AND user_id = ?", userA); n != 1 {
		t.Fatalf("rows for A = %d, want 1", n)
	}

	// B's own event is stored: A's row does not block it.
	if code := hyg17Post(mux, cookieB, map[string]interface{}{"test": "g_cross", "event": hyg17Metric}); code != http.StatusOK {
		t.Fatalf("B's POST: got %d, want 200", code)
	}
	if n := hyg17Count(t, server, "test_name = 'g_cross' AND user_id = ?", userB); n != 1 {
		t.Errorf("rows for B after B's call = %d, want 1", n)
	}
	if n := hyg17Count(t, server, "test_name = 'g_cross'"); n != 2 {
		t.Errorf("rows in all = %d, want 2", n)
	}
}

// Migration: production ab_events already holds duplicates. Boot must not fail
// on them: the later copies are renamed out of the key (no row is deleted), the
// unique index is created, and rerunning is harmless.
func TestABEvent_MigrationNeutralisesExistingDuplicates(t *testing.T) {
	server := newTestServer(t)
	if _, err := server.db.DB.Exec("DROP INDEX IF EXISTS idx_ab_events_one_per_user"); err != nil {
		t.Fatalf("drop index: %v", err)
	}

	seed := func(test, user, event string, value float64) int64 {
		var id int64
		if err := server.db.QueryRow(`INSERT INTO ab_events (test_name, user_id, variant, event, value) VALUES (?, ?, 'control', ?, ?) RETURNING id`,
			test, user, event, value).Scan(&id); err != nil {
			t.Fatalf("seed: %v", err)
		}
		return id
	}
	first := seed("m", "u1", hyg17Metric, 1)
	dup1 := seed("m", "u1", hyg17Metric, 1e9)
	dup2 := seed("m", "u1", hyg17Metric, 5)
	otherEvent := seed("m", "u1", "items_added_day1", 1)
	otherUser := seed("m", "u2", hyg17Metric, 1)
	otherTest := seed("m2", "u1", hyg17Metric, 1)

	if err := initDB(server.db.DB); err != nil {
		t.Fatalf("initDB rerun: %v", err)
	}
	if err := initDB(server.db.DB); err != nil {
		t.Fatalf("initDB second rerun: %v", err)
	}

	if n := hyg17Count(t, server, "TRUE"); n != 6 {
		t.Errorf("rows after the migration = %d, want all 6 kept", n)
	}
	eventOf := func(id int64) string {
		var ev string
		if err := server.db.QueryRow("SELECT event FROM ab_events WHERE id = ?", id).Scan(&ev); err != nil {
			t.Fatalf("reading row %d: %v", id, err)
		}
		return ev
	}
	for _, id := range []int64{first, otherEvent, otherUser, otherTest} {
		if ev := eventOf(id); strings.Contains(ev, ":dup:") {
			t.Errorf("row %d renamed to %q; only later duplicates should be", id, ev)
		}
	}
	for _, id := range []int64{dup1, dup2} {
		if ev, want := eventOf(id), fmt.Sprintf("%s:dup:%d", hyg17Metric, id); ev != want {
			t.Errorf("duplicate row %d event = %q, want %q", id, ev, want)
		}
	}

	var idx int
	server.db.QueryRow(`SELECT COUNT(*) FROM pg_indexes WHERE indexname = 'idx_ab_events_one_per_user'`).Scan(&idx)
	if idx != 1 {
		t.Fatalf("unique index missing after the migration")
	}
	if _, err := server.db.DB.Exec(`INSERT INTO ab_events (test_name, user_id, variant, event, value) VALUES ('m', 'u1', 'control', $1, 1)`, hyg17Metric); err == nil {
		t.Error("a duplicate insert succeeded; the index is not enforced")
	}

	// The analysis now counts u1 once, with the first value.
	hyg17CreateTest(t, server, "m")
	analysis, err := analyzeABTest(server.db, "m")
	if err != nil {
		t.Fatalf("analyzeABTest: %v", err)
	}
	if got := analysis.Results[0]; got.Count != 2 || got.Sum != 2 {
		t.Errorf("control results = %+v, want count 2 and sum 2", got)
	}
}
