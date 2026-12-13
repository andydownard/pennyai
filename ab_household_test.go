package main

// FIX_LIST row 54. A test assigned each person on their own, so two people on
// one shared list could see two versions of the same feature. A test now
// assigns the household: everyone in it gets one variant, and a person who
// joins another household takes that household's variant. A person with no
// household is their own unit. Each test splits households on its own, so the
// same households are not the treatment group in every test. And an event's
// value is the value sent: 0 is stored as 0 (a missing value still counts as 1).

import (
	"fmt"
	"net/http"
	"testing"
)

// abHouseholdTest inserts an active two-variant test with all traffic in it.
func abHouseholdTest(t *testing.T, server *Server, name string) {
	t.Helper()
	if _, err := server.db.Exec(`INSERT INTO ab_tests (name, description, variants, key_metric, min_sample_per_variant, measurement_days, traffic_pct, status)
		VALUES (?, 'desc', '["control","b"]', 'swap_accepted', 100, 7, 100, 'active')`, name); err != nil {
		t.Fatalf("creating test %q: %v", name, err)
	}
}

func abVariantOf(t *testing.T, server *Server, test, userID string) string {
	t.Helper()
	v, err := getVariant(server.db, test, userID)
	if err != nil || v == "" {
		t.Fatalf("getVariant(%s, %s) = %q, %v; want a variant", test, userID, v, err)
	}
	return v
}

// Two people on one list see the same variant, and the split still uses
// every variant across households.
func TestABVariant_OneVariantPerHousehold(t *testing.T) {
	server := newTestServer(t)
	abHouseholdTest(t, server, "hh_split")

	seen := map[string]bool{}
	for i := 0; i < 12; i++ {
		_, owner := loginPhonelessUser(t, server, fmt.Sprintf("Owner %d", i))
		_, partner := loginPhonelessUser(t, server, fmt.Sprintf("Partner %d", i))
		moveToHousehold(t, server, partner, userHouseholdID(t, server, owner))

		vo := abVariantOf(t, server, "hh_split", owner)
		if vp := abVariantOf(t, server, "hh_split", partner); vp != vo {
			t.Errorf("household %d: owner sees %q, partner sees %q; want one variant per household", i, vo, vp)
		}
		seen[vo] = true
	}
	if len(seen) < 2 {
		t.Errorf("every household got %v: the test does not split households", seen)
	}
}

// A person who joins another household takes that household's variant, and
// so does GET /api/ab/variant for their session.
func TestABVariant_JoiningAnotherHouseholdTakesItsVariant(t *testing.T) {
	server := newTestServer(t)
	abHouseholdTest(t, server, "hh_move")

	// Two households that the test puts in different variants.
	_, first := loginPhonelessUser(t, server, "First owner")
	firstVariant := abVariantOf(t, server, "hh_move", first)
	var other, otherVariant string
	for i := 0; i < 40 && otherVariant == ""; i++ {
		_, id := loginPhonelessUser(t, server, fmt.Sprintf("Other owner %d", i))
		if v := abVariantOf(t, server, "hh_move", id); v != firstVariant {
			other, otherVariant = id, v
		}
	}
	if otherVariant == "" {
		t.Fatal("fixture: no household landed in the other variant")
	}

	cookie, mover := loginPhonelessUser(t, server, "Mover")
	moveToHousehold(t, server, mover, userHouseholdID(t, server, first))
	if got := abVariantOf(t, server, "hh_move", mover); got != firstVariant {
		t.Errorf("in the first household: %q, want its variant %q", got, firstVariant)
	}

	moveToHousehold(t, server, mover, userHouseholdID(t, server, other))
	if got := abVariantOf(t, server, "hh_move", mover); got != otherVariant {
		t.Errorf("after joining the other household: %q, want its variant %q", got, otherVariant)
	}
	rr := doRequest(handleGetVariant(server), "GET", "/api/ab/variant?test=hh_move", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK || parseJSON(rr)["variant"] != otherVariant {
		t.Errorf("GET /api/ab/variant: %d %s, want 200 with %q", rr.Code, rr.Body.String(), otherVariant)
	}
}

// The event a person records is filed under their household's variant.
func TestABEvent_RecordedUnderTheHouseholdVariant(t *testing.T) {
	server := newTestServer(t)
	abHouseholdTest(t, server, "hh_event")
	_, owner := loginPhonelessUser(t, server, "Owner")
	cookie, partner := loginPhonelessUser(t, server, "Partner")
	moveToHousehold(t, server, partner, userHouseholdID(t, server, owner))

	mux := hyg17Mux(server)
	if code := hyg17Post(mux, cookie, map[string]interface{}{"test": "hh_event", "event": hyg17Metric, "value": 1}); code != http.StatusOK {
		t.Fatalf("POST event: got %d, want 200", code)
	}
	var stored string
	if err := server.db.QueryRow(`SELECT variant FROM ab_events WHERE test_name = 'hh_event' AND user_id = ?`, partner).Scan(&stored); err != nil {
		t.Fatalf("reading the event: %v", err)
	}
	if want := abVariantOf(t, server, "hh_event", owner); stored != want {
		t.Errorf("event filed under %q, want the household's variant %q", stored, want)
	}
}

// Each test splits households on its own: two tests with the same variants do
// not put every household in the same arm.
func TestABVariant_EachTestSplitsOnItsOwn(t *testing.T) {
	server := newTestServer(t)
	abHouseholdTest(t, server, "split_one")
	abHouseholdTest(t, server, "split_two")

	differ := 0
	for i := 0; i < 16; i++ {
		_, id := loginPhonelessUser(t, server, fmt.Sprintf("Shopper %d", i))
		if abVariantOf(t, server, "split_one", id) != abVariantOf(t, server, "split_two", id) {
			differ++
		}
	}
	if differ == 0 {
		t.Error("both tests put every household in the same arm: the split is not salted by test")
	}
}

// Traffic share: a unit whose bucket is at or past traffic_pct gets the first
// variant (control); one inside it is assigned within the test.
func TestABVariant_TrafficShareByHouseholdBucket(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginPhonelessUser(t, server, "Bucketed")
	hid := userHouseholdID(t, server, userID)
	bucket := int(abHash("traffic_share", abUnit(userID, int64(hid))) % 100)

	// traffic_pct = bucket: the household is just outside the traffic share.
	if _, err := server.db.Exec(`INSERT INTO ab_tests (name, description, variants, key_metric, min_sample_per_variant, measurement_days, traffic_pct, status)
		VALUES ('traffic_share', 'desc', '["control","b"]', 'm', 100, 7, ?, 'active')`, bucket); err != nil {
		t.Fatalf("creating test: %v", err)
	}
	if got := abVariantOf(t, server, "traffic_share", userID); got != "control" {
		t.Errorf("outside the traffic share: %q, want control", got)
	}

	// One more percent takes it in; it then gets the in-test assignment.
	if _, err := server.db.Exec(`UPDATE ab_tests SET traffic_pct = ? WHERE name = 'traffic_share'`, bucket+1); err != nil {
		t.Fatalf("raising traffic: %v", err)
	}
	want := []string{"control", "b"}[abHash("traffic_share", abUnit(userID, int64(hid)))/100%2]
	if got := abVariantOf(t, server, "traffic_share", userID); got != want {
		t.Errorf("inside the traffic share: %q, want %q", got, want)
	}
}

// A person with no household is their own unit, and the answer never changes.
func TestABUnit_NoHouseholdIsThePerson(t *testing.T) {
	if abUnit("user-1", 0) == abUnit("user-2", 0) {
		t.Error("two people with no household share a unit")
	}
	if abUnit("user-1", 7) != abUnit("user-2", 7) {
		t.Error("two people in household 7 are different units")
	}
	if abHash("t", abUnit("user-1", 0)) != abHash("t", abUnit("user-1", 0)) {
		t.Error("the same unit hashed twice gives two answers")
	}
}

// Real values: 0 is stored as 0, not turned into 1. A missing value still
// counts as 1 (TestABEvent_ValueIsClamped).
func TestABEvent_ZeroValueIsStoredAsZero(t *testing.T) {
	server := newTestServer(t)
	mux := hyg17Mux(server)
	hyg17CreateTest(t, server, "g_zero")
	cookie, userID := loginPhonelessUser(t, server, "Zero")

	if code := hyg17Post(mux, cookie, map[string]interface{}{"test": "g_zero", "event": hyg17Metric, "value": 0}); code != http.StatusOK {
		t.Fatalf("POST value 0: got %d, want 200", code)
	}
	var got float64
	if err := server.db.QueryRow(`SELECT value FROM ab_events WHERE test_name = 'g_zero' AND user_id = ?`, userID).Scan(&got); err != nil {
		t.Fatalf("reading the value: %v", err)
	}
	if got != 0 {
		t.Errorf("value 0 stored as %v, want 0", got)
	}
}

// Decided for Andy (2026-12-13): when assignment moved to households,
// onboarding_v2 restarts once at the deploy (its old events are kept but
// renamed, so they no longer count, and its measurement window starts again),
// and swap_cta_copy is paused, since the swap card shows everyone the same
// words since PR 159. A finished test is left alone, and a later boot changes
// nothing.
func TestABHouseholdSplit_RestartsOnboardingPausesCTACopyOnce(t *testing.T) {
	rawDB, pgdb := openTestDB(t)
	mustExec := func(q string, args ...interface{}) {
		t.Helper()
		if _, err := pgdb.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	mustExec(`UPDATE ab_tests SET status = 'active', created_at = NOW() - INTERVAL '30 days' WHERE name IN ('onboarding_v2', 'swap_cta_copy')`)
	mustExec(`INSERT INTO ab_events (test_name, user_id, variant, event, value) VALUES
		('onboarding_v2', 'old-1', 'control', 'items_added_day1', 3),
		('swap_cta_copy', 'old-1', 'try_it', 'swap_accepted', 1)`)
	mustExec(`INSERT INTO ab_tests (name, variants, key_metric, status, winner, created_at)
		VALUES ('finished', '["a","b"]', 'm', 'resolved', 'a', NOW() - INTERVAL '30 days')`)
	mustExec(`INSERT INTO ab_events (test_name, user_id, variant, event, value) VALUES ('finished', 'old-1', 'a', 'm', 1)`)
	mustExec("DELETE FROM data_migrations WHERE name = ?", abHouseholdSplit)

	if err := startABHouseholdSplit(rawDB); err != nil {
		t.Fatalf("migration: %v", err)
	}

	// onboarding_v2: old events no longer count, and its window starts now.
	var renamed, fresh int
	pgdb.QueryRow(`SELECT COUNT(*) FROM ab_events WHERE test_name = 'onboarding_v2' AND event = 'items_added_day1:old_split'`).Scan(&renamed)
	pgdb.QueryRow(`SELECT COUNT(*) FROM ab_tests WHERE name = 'onboarding_v2' AND status = 'active' AND created_at > NOW() - INTERVAL '1 hour'`).Scan(&fresh)
	if renamed != 1 || fresh != 1 {
		t.Errorf("onboarding_v2: renamed events %d (want 1), active with a new window %d (want 1)", renamed, fresh)
	}
	analysis, err := analyzeABTest(pgdb, "onboarding_v2")
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	for _, r := range analysis.Results {
		if r.Count != 0 {
			t.Errorf("variant %s still counts %d events from the old split", r.Variant, r.Count)
		}
	}

	// swap_cta_copy: paused, its record as it was; it serves no variant and records nothing.
	var paused, kept int
	pgdb.QueryRow(`SELECT COUNT(*) FROM ab_tests WHERE name = 'swap_cta_copy' AND status = 'paused' AND created_at < NOW() - INTERVAL '29 days'`).Scan(&paused)
	pgdb.QueryRow(`SELECT COUNT(*) FROM ab_events WHERE test_name = 'swap_cta_copy' AND event = 'swap_accepted'`).Scan(&kept)
	if paused != 1 || kept != 1 {
		t.Errorf("swap_cta_copy: paused with its old window %d (want 1), old event kept %d (want 1)", paused, kept)
	}
	if v, err := getVariant(pgdb, "swap_cta_copy", "new-1"); err != nil || v != "" {
		t.Errorf("paused swap_cta_copy serves %q, %v; want no variant", v, err)
	}
	if err := trackABEvent(pgdb, "swap_cta_copy", "new-1", "swap_accepted", 1); err != nil {
		t.Fatalf("track: %v", err)
	}
	pgdb.QueryRow(`SELECT COUNT(*) FROM ab_events WHERE test_name = 'swap_cta_copy'`).Scan(&kept)
	if kept != 1 {
		t.Errorf("paused swap_cta_copy recorded a new event: %d rows, want 1", kept)
	}

	// A finished test is left alone.
	var untouched int
	pgdb.QueryRow(`SELECT COUNT(*) FROM ab_tests t JOIN ab_events e ON e.test_name = t.name
		WHERE t.name = 'finished' AND t.status = 'resolved' AND t.created_at < NOW() - INTERVAL '29 days' AND e.event = 'm'`).Scan(&untouched)
	if untouched != 1 {
		t.Errorf("finished test changed")
	}

	// Once only: later boots leave new events alone and do not pause a test an admin turned back on.
	mustExec(`INSERT INTO ab_events (test_name, user_id, variant, event, value) VALUES ('onboarding_v2', 'new-1', 'control', 'items_added_day1', 2)`)
	mustExec(`UPDATE ab_tests SET status = 'active' WHERE name = 'swap_cta_copy'`)
	for i := 0; i < 2; i++ {
		if err := startABHouseholdSplit(rawDB); err != nil {
			t.Fatalf("re-run %d: %v", i, err)
		}
	}
	var newKept, active int
	pgdb.QueryRow(`SELECT COUNT(*) FROM ab_events WHERE test_name = 'onboarding_v2' AND user_id = 'new-1' AND event = 'items_added_day1'`).Scan(&newKept)
	pgdb.QueryRow(`SELECT COUNT(*) FROM ab_tests WHERE name = 'swap_cta_copy' AND status = 'active'`).Scan(&active)
	if newKept != 1 || active != 1 {
		t.Errorf("a later boot changed things again: new event kept %d (want 1), swap_cta_copy active %d (want 1)", newKept, active)
	}
}
