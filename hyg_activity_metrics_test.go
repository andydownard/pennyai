package main

import (
	"testing"
	"time"
)

// HYG-16: DAU, WAU and MAU count the days a user was actually active
// (user_activity_days), not the lifetime of a 30-day session.

func activityDay(daysAgo int) string {
	return time.Now().UTC().AddDate(0, 0, -daysAgo).Format("2006-01-02")
}

func insertActivityDay(t *testing.T, server *Server, userID, day string) {
	t.Helper()
	if _, err := server.db.Exec("INSERT INTO user_activity_days (user_id, day) VALUES (?, CAST(? AS DATE)) ON CONFLICT DO NOTHING", userID, day); err != nil {
		t.Fatalf("insert activity day: %v", err)
	}
}

func insertOldSession(t *testing.T, server *Server, token, userID string, createdDaysAgo int) {
	t.Helper()
	created := time.Now().UTC().AddDate(0, 0, -createdDaysAgo)
	if _, err := server.db.Exec(
		"INSERT INTO sessions (token, phone, user_id, role, created_at, last_used, expires_at) VALUES (?, '', ?, 'user', ?, ?, ?)",
		token, userID, created, created, created.Add(sessionDuration),
	); err != nil {
		t.Fatalf("insert session: %v", err)
	}
}

func readActivityMetrics(t *testing.T, server *Server, day string) (dau, wau, mau int) {
	t.Helper()
	if err := server.db.QueryRow("SELECT dau, wau, mau FROM business_metrics_daily WHERE date = ?", day).Scan(&dau, &wau, &mau); err != nil {
		t.Fatalf("read business_metrics_daily: %v", err)
	}
	return
}

func TestDailyMetrics_DAUCountsOnlyUsersActiveThatDay(t *testing.T) {
	server := newTestServer(t)
	u1, _ := upsertUser(server.db, "5551110001")
	u2, _ := upsertUser(server.db, "5551110002")
	u3, _ := upsertUser(server.db, "5551110003")
	// Three live 30-day sessions, all created ten days ago.
	insertOldSession(t, server, "hyg16-dau-1", u1.ID, 10)
	insertOldSession(t, server, "hyg16-dau-2", u2.ID, 10)
	insertOldSession(t, server, "hyg16-dau-3", u3.ID, 10)

	d := activityDay(3)
	insertActivityDay(t, server, u1.ID, d)
	insertActivityDay(t, server, u2.ID, activityDay(4)) // active the day before only

	server.processDailyMetrics(d)

	dau, _, _ := readActivityMetrics(t, server, d)
	if dau != 1 {
		t.Errorf("dau = %d, want 1 (only one user was active on %s)", dau, d)
	}
}

func TestDailyMetrics_WAUAndMAUUseActivity(t *testing.T) {
	server := newTestServer(t)
	returning, _ := upsertUser(server.db, "5551120001")
	lapsed, _ := upsertUser(server.db, "5551120002")
	stranger, _ := upsertUser(server.db, "5551120003")

	d := activityDay(1)
	// Returning user signed in 20 days before D and came back 2 days before D.
	insertOldSession(t, server, "hyg16-wau-1", returning.ID, 21)
	insertActivityDay(t, server, returning.ID, activityDay(21))
	insertActivityDay(t, server, returning.ID, activityDay(3))
	// Lapsed user was last active 20 days before D.
	insertOldSession(t, server, "hyg16-wau-2", lapsed.ID, 21)
	insertActivityDay(t, server, lapsed.ID, activityDay(21))
	// Stranger was active 40 days before D: outside every window.
	insertActivityDay(t, server, stranger.ID, activityDay(41))
	// Activity after D never counts toward D.
	insertActivityDay(t, server, stranger.ID, activityDay(0))

	server.processDailyMetrics(d)

	dau, wau, mau := readActivityMetrics(t, server, d)
	if dau != 0 {
		t.Errorf("dau = %d, want 0", dau)
	}
	if wau != 1 {
		t.Errorf("wau = %d, want 1 (only the returning user was active in the 7 days ending %s)", wau, d)
	}
	if mau != 2 {
		t.Errorf("mau = %d, want 2 (returning and lapsed users)", mau)
	}
}

func countActivityRows(t *testing.T, server *Server, userID, day string) int {
	t.Helper()
	var n int
	if err := server.db.QueryRow("SELECT COUNT(*) FROM user_activity_days WHERE user_id = ? AND day = CAST(? AS DATE)", userID, day).Scan(&n); err != nil {
		t.Fatalf("count activity rows: %v", err)
	}
	return n
}

func TestCreateSession_RecordsActivityDay(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "5551130001")
	if n := countActivityRows(t, server, userID, activityDay(0)); n != 1 {
		t.Fatalf("activity rows after sign-in = %d, want 1", n)
	}
	// A second sign-in the same day adds nothing.
	if _, err := server.sessions.CreateSession(userID, "", "test"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if n := countActivityRows(t, server, userID, activityDay(0)); n != 1 {
		t.Errorf("activity rows after second sign-in = %d, want 1", n)
	}
}

func TestGetSession_RecordsActivityDayOnce(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5551140001")
	today := activityDay(0)
	// Forget the sign-in row so only GetSession can write one.
	if _, err := server.db.Exec("DELETE FROM user_activity_days WHERE user_id = ?", userID); err != nil {
		t.Fatalf("clear activity: %v", err)
	}

	waitForRows := func(want int) int {
		deadline := time.Now().Add(2 * time.Second)
		for {
			n := countActivityRows(t, server, userID, today)
			if n >= want || time.Now().After(deadline) {
				return n
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	// Cold cache: a fresh store over the same database.
	store := NewSessionStore(server.db)
	if _, ok := store.GetSession(cookie.Value); !ok {
		t.Fatal("GetSession failed")
	}
	if n := waitForRows(1); n != 1 {
		t.Fatalf("activity rows after first GetSession = %d, want 1", n)
	}
	// A second cold read the same day must not add a row.
	store2 := NewSessionStore(server.db)
	if _, ok := store2.GetSession(cookie.Value); !ok {
		t.Fatal("second GetSession failed")
	}
	time.Sleep(200 * time.Millisecond)
	if n := countActivityRows(t, server, userID, today); n != 1 {
		t.Errorf("activity rows after second GetSession = %d, want 1", n)
	}
}

func TestGetSession_InvalidTokenRecordsNothing(t *testing.T) {
	server := newTestServer(t)
	if _, ok := server.sessions.GetSession("no-such-token"); ok {
		t.Fatal("unknown token authenticated")
	}
	time.Sleep(100 * time.Millisecond)
	var n int
	if err := server.db.QueryRow("SELECT COUNT(*) FROM user_activity_days").Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Errorf("activity rows = %d, want 0", n)
	}
}

func TestInitDB_ActivityBackfillIsIdempotent(t *testing.T) {
	rawDB, pgdb := openTestDB(t)
	server := &Server{db: pgdb, sessions: NewSessionStore(pgdb)}
	u1, _ := upsertUser(pgdb, "5551150001")
	u2, _ := upsertUser(pgdb, "5551150002")
	insertOldSession(t, server, "hyg16-bf-1", u1.ID, 5)
	insertOldSession(t, server, "hyg16-bf-2", u2.ID, 9)
	insertOldSession(t, server, "hyg16-bf-3", u2.ID, 9) // same day twice
	if _, err := rawDB.Exec("INSERT INTO sessions (token, user_id, created_at, expires_at) VALUES ('hyg16-bf-null', NULL, NOW(), NOW() + INTERVAL '1 day')"); err != nil {
		t.Fatalf("insert null-user session: %v", err)
	}

	count := func() int {
		var n int
		if err := rawDB.QueryRow("SELECT COUNT(*) FROM user_activity_days").Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}
	before := count()
	if err := initDB(rawDB); err != nil {
		t.Fatalf("initDB: %v", err)
	}
	after := count()
	if after-before != 2 {
		t.Fatalf("backfill added %d rows, want 2 (one per user sign-in day)", after-before)
	}
	if countActivityRows(t, server, u2.ID, activityDay(9)) != 1 {
		t.Error("u2 sign-in day not backfilled")
	}
	if err := initDB(rawDB); err != nil {
		t.Fatalf("second initDB: %v", err)
	}
	if again := count(); again != after {
		t.Errorf("second backfill changed row count %d -> %d", after, again)
	}
}

// Once user_activity_days holds any row, boot no longer re-scans sessions:
// the backfill is a one-time job for the table's first deploy.
func TestInitDB_ActivityBackfillSkippedWhenTableHasRows(t *testing.T) {
	rawDB, pgdb := openTestDB(t)
	server := &Server{db: pgdb, sessions: NewSessionStore(pgdb)}
	u1, _ := upsertUser(pgdb, "5551150011")
	u2, _ := upsertUser(pgdb, "5551150012")
	if _, err := rawDB.Exec("DELETE FROM user_activity_days"); err != nil {
		t.Fatalf("clear: %v", err)
	}
	// One live activity row already exists.
	if _, err := rawDB.Exec("INSERT INTO user_activity_days (user_id, day) VALUES ($1, CURRENT_DATE)", u1.ID); err != nil {
		t.Fatalf("seed activity row: %v", err)
	}
	insertOldSession(t, server, "y7-bf-skip-1", u1.ID, 4)
	insertOldSession(t, server, "y7-bf-skip-2", u2.ID, 6)

	if err := initDB(rawDB); err != nil {
		t.Fatalf("initDB: %v", err)
	}
	var n int
	if err := rawDB.QueryRow("SELECT COUNT(*) FROM user_activity_days").Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 {
		t.Errorf("activity rows after boot = %d, want 1 (backfill must skip a non-empty table)", n)
	}
}
