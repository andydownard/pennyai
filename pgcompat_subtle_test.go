package main

import (
	"strings"
	"testing"
)

// G24: the subtle cases of the SQLite-to-PostgreSQL converter that the broader
// tests in pgcompat_test.go do not pin. Each table is {name, input, want}.

type compatCase struct {
	name  string
	input string
	want  string
}

func runCompatCases(t *testing.T, cases []compatCase) {
	t.Helper()
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if got := convertSQL(tt.input); got != tt.want {
				t.Errorf("convertSQL(%q)\n  got:  %q\n  want: %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestPgcompatSubtle_PlaceholderCounting(t *testing.T) {
	runCompatCases(t, []compatCase{
		{"question marks in two literals, placeholders around them",
			"SELECT 1 WHERE a = ? AND b = 'x?y' AND c = ? AND d = '?' AND e = ?",
			"SELECT 1 WHERE a = $1 AND b = 'x?y' AND c = $2 AND d = '?' AND e = $3"},
		{"literal that is only an escaped quote",
			"SELECT 1 WHERE a = '''' AND b = ?",
			"SELECT 1 WHERE a = '''' AND b = $1"},
		{"escaped quote then question mark inside the literal",
			"SELECT 1 WHERE a = 'it''s ?' AND b = ?",
			"SELECT 1 WHERE a = 'it''s ?' AND b = $1"},
		{"empty literal does not flip string state",
			"SELECT 1 WHERE a = '' AND b = ? AND c = ''",
			"SELECT 1 WHERE a = '' AND b = $1 AND c = ''"},
		{"placeholders count across lines and tabs",
			"INSERT INTO t (a, b)\n\tVALUES (?,\n\t\t?)",
			"INSERT INTO t (a, b)\n\tVALUES ($1,\n\t\t$2)"},
		{"placeholder inside a function inside a literal-bearing expression",
			"SELECT COALESCE(NULLIF(name, ?), 'n/a?') FROM t WHERE id = ?",
			"SELECT COALESCE(NULLIF(name, $1), 'n/a?') FROM t WHERE id = $2"},
		{"datetime modifier placeholder takes its own number",
			"SELECT 1 WHERE a = ? AND created_at > datetime('now', ?) AND b = ?",
			"SELECT 1 WHERE a = $1 AND created_at > NOW() + CAST($2 AS INTERVAL) AND b = $3"},
		{"already numbered placeholders are left alone",
			"SELECT 1 WHERE a = $1 AND b = $2",
			"SELECT 1 WHERE a = $1 AND b = $2"},
	})
}

func TestPgcompatSubtle_NegativeDatetimeOffsets(t *testing.T) {
	runCompatCases(t, []compatCase{
		{"negative days",
			"SELECT 1 WHERE created_at > datetime('now', '-30 days')",
			"SELECT 1 WHERE created_at > NOW() - INTERVAL '30 days'"},
		{"negative hours, no space after comma",
			"SELECT 1 WHERE created_at > datetime('now','-24 hours')",
			"SELECT 1 WHERE created_at > NOW() - INTERVAL '24 hours'"},
		{"negative minutes",
			"SELECT 1 WHERE created_at > datetime('now', '-90 minutes')",
			"SELECT 1 WHERE created_at > NOW() - INTERVAL '90 minutes'"},
		{"positive offset keeps plus",
			"UPDATE t SET expires_at = datetime('now', '+7 days')",
			"UPDATE t SET expires_at = NOW() + INTERVAL '7 days'"},
		{"offset without sign is positive",
			"UPDATE t SET expires_at = datetime('now', '7 days')",
			"UPDATE t SET expires_at = NOW() + INTERVAL '7 days'"},
		{"two offsets of opposite sign in one query",
			"SELECT 1 WHERE a > datetime('now', '-7 days') AND a < datetime('now', '+1 hours')",
			"SELECT 1 WHERE a > NOW() - INTERVAL '7 days' AND a < NOW() + INTERVAL '1 hours'"},
		{"placeholder before and after a negative offset keeps numbering",
			"SELECT 1 WHERE a = ? AND b > datetime('now', '-1 days') AND c = ?",
			"SELECT 1 WHERE a = $1 AND b > NOW() - INTERVAL '1 days' AND c = $2"},
		{"bare datetime('now') beside a negative offset",
			"UPDATE t SET seen = datetime('now') WHERE seen < datetime('now', '-2 days')",
			"UPDATE t SET seen = NOW() WHERE seen < NOW() - INTERVAL '2 days'"},
	})
}

func TestPgcompatSubtle_DateFuncNegativeOffsets(t *testing.T) {
	runCompatCases(t, []compatCase{
		{"date('now', '-7 days') is a UTC calendar-date string",
			"SELECT 1 WHERE d >= date('now', '-7 days')",
			"SELECT 1 WHERE d >= TO_CHAR((NOW() AT TIME ZONE 'UTC') + INTERVAL '-7 days', 'YYYY-MM-DD')"},
		{"date(?, '-6 days') stays a timestamp bound",
			"SELECT 1 WHERE created_at >= date(?, '-6 days')",
			"SELECT 1 WHERE created_at >= (CAST($1 AS DATE) + INTERVAL '-6 days')"},
	})
}

func TestPgcompatSubtle_MultiColumnOnConflict(t *testing.T) {
	runCompatCases(t, []compatCase{
		{"two-column conflict target with updated placeholders",
			"INSERT INTO t (a, b, c) VALUES (?, ?, ?) ON CONFLICT(a, b) DO UPDATE SET c = ?, seen = datetime('now')",
			"INSERT INTO t (a, b, c) VALUES ($1, $2, $3) ON CONFLICT(a, b) DO UPDATE SET c = $4, seen = NOW()"},
		{"three-column conflict target spread over lines",
			"INSERT INTO t (a, b, c, d)\n VALUES (?, ?, ?, ?)\n ON CONFLICT (a,\n b,\n c) DO UPDATE SET d = excluded.d",
			"INSERT INTO t (a, b, c, d)\n VALUES ($1, $2, $3, $4)\n ON CONFLICT (a,\n b,\n c) DO UPDATE SET d = excluded.d"},
		{"INSERT OR IGNORE with its own multi-column ON CONFLICT is not given a second one",
			"INSERT OR IGNORE INTO t (a, b) VALUES (?, ?) ON CONFLICT(a, b) DO NOTHING",
			"INSERT INTO t (a, b) VALUES ($1, $2) ON CONFLICT(a, b) DO NOTHING"},
		{"INSERT OR IGNORE gets ON CONFLICT DO NOTHING before RETURNING",
			"INSERT OR IGNORE INTO t (a, b) VALUES (?, ?) RETURNING id",
			"INSERT INTO t (a, b) VALUES ($1, $2) ON CONFLICT DO NOTHING RETURNING id"},
		{"INSERT OR IGNORE with a trailing semicolon",
			"INSERT OR IGNORE INTO t (a, b) VALUES (?, ?);",
			"INSERT INTO t (a, b) VALUES ($1, $2) ON CONFLICT DO NOTHING ;"},
		{"INSERT OR IGNORE ... SELECT",
			"INSERT OR IGNORE INTO t (a, b) SELECT a, ? FROM u WHERE x = ?",
			"INSERT INTO t (a, b) SELECT a, $1 FROM u WHERE x = $2 ON CONFLICT DO NOTHING"},
	})
}

func TestPgcompatSubtle_CoalesceCasting(t *testing.T) {
	runCompatCases(t, []compatCase{
		{"empty-string fallback casts the first argument",
			"SELECT COALESCE(created_at, '') FROM t",
			"SELECT COALESCE((created_at)::TEXT, '') FROM t"},
		{"IFNULL becomes COALESCE and is then cast",
			"SELECT IFNULL(created_at, '') FROM t",
			"SELECT COALESCE((created_at)::TEXT, '') FROM t"},
		{"lower-case coalesce is cast",
			"SELECT coalesce(created_at, '') FROM t",
			"SELECT coalesce((created_at)::TEXT, '') FROM t"},
		{"a non-empty fallback is left alone",
			"SELECT COALESCE(name, 'n/a'), COALESCE(n, 0) FROM t",
			"SELECT COALESCE(name, 'n/a'), COALESCE(n, 0) FROM t"},
		{"three arguments are left alone",
			"SELECT COALESCE(a, b, '') FROM t",
			"SELECT COALESCE(a, b, '') FROM t"},
		{"a whitespace-only fallback is left alone",
			"SELECT COALESCE(a, ' ') FROM t",
			"SELECT COALESCE(a, ' ') FROM t"},
		{"an aggregate with a comma-bearing call inside is cast whole",
			"SELECT COALESCE(MAX(NULLIF(a, b)), '') FROM t",
			"SELECT COALESCE((MAX(NULLIF(a, b)))::TEXT, '') FROM t"},
		{"nested: inner empty-string coalesce is cast too",
			"SELECT COALESCE(COALESCE(a, ''), 'x') FROM t",
			"SELECT COALESCE(COALESCE((a)::TEXT, ''), 'x') FROM t"},
		{"a COALESCE( inside a string literal is not rewritten",
			"SELECT 'COALESCE(a, '''')' FROM t WHERE b = ?",
			"SELECT 'COALESCE(a, '''')' FROM t WHERE b = $1"},
		{"a longer identifier ending in COALESCE( is not rewritten",
			"SELECT MYCOALESCE(a, '') FROM t",
			"SELECT MYCOALESCE(a, '') FROM t"},
		{"an argument that already ends in ::TEXT is not cast twice",
			"SELECT COALESCE(a::TEXT, '') FROM t",
			"SELECT COALESCE(a::TEXT, '') FROM t"},
		{"cast keeps leading whitespace of the first argument",
			"SELECT COALESCE(\n  a,\n  '') FROM t",
			"SELECT COALESCE(\n  (a)::TEXT,\n  '') FROM t"},
		{"a parenthesis inside a literal argument does not end the call early",
			"SELECT COALESCE(name || ')', '') FROM t",
			"SELECT COALESCE((name || ')')::TEXT, '') FROM t"},
	})
}

// Idempotence of the whole pipeline on the subtle shapes: the test driver and
// PGDB both convert, so a statement is converted twice on the way to the server.
func TestPgcompatSubtle_ConvertTwiceIsStable(t *testing.T) {
	for _, q := range []string{
		"INSERT INTO t (a, b, c) VALUES (?, ?, ?) ON CONFLICT(a, b) DO UPDATE SET c = ?, seen = datetime('now')",
		"SELECT COALESCE(created_at, ''), 'x?' FROM t WHERE c > datetime('now', '-30 days') AND d = ?",
		"INSERT OR IGNORE INTO t (a, b) VALUES (?, ?) RETURNING id",
	} {
		once := convertSQL(q)
		if twice := convertSQL(once); twice != once {
			t.Errorf("not stable\n  once:  %q\n  twice: %q", once, twice)
		}
	}
}

// RETURNING id is appended only for tables with an integer id, runs the
// statement exactly once, and reports a swallowed conflict as zero rows.
func TestPgcompatSubtle_ReturningIDOnlyForIntegerIDTables(t *testing.T) {
	_, db := openTestDB(t)

	if !db.hasSerialID("households") {
		t.Fatal("households has an integer id; hasSerialID should say so")
	}
	if db.hasSerialID("users") {
		t.Fatal("users has a TEXT id; hasSerialID must say no")
	}
	if db.hasSerialID("no_such_table") {
		t.Fatal("unknown table must not claim a serial id")
	}
	if !db.hasSerialID("HOUSEHOLDS") {
		t.Error("table lookup should be case-insensitive")
	}

	// Integer-id table: LastInsertId works and ids advance.
	r1, err := db.Exec("INSERT INTO households DEFAULT VALUES")
	if err != nil {
		t.Fatal(err)
	}
	r2, err := db.Exec("INSERT INTO households DEFAULT VALUES")
	if err != nil {
		t.Fatal(err)
	}
	id1, _ := r1.LastInsertId()
	id2, _ := r2.LastInsertId()
	if id1 == 0 || id2 <= id1 {
		t.Errorf("LastInsertId = %d then %d, want increasing non-zero ids", id1, id2)
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM households").Scan(&n); err != nil || n != 2 {
		t.Errorf("households rows = %d (err %v), want 2: statement must run exactly once", n, err)
	}

	// TEXT-id table: no RETURNING id is appended, the insert runs once.
	res, err := db.Exec("INSERT INTO users (id, email) VALUES (?, ?)", "u-subtle", "subtle@example.com")
	if err != nil {
		t.Fatalf("insert into TEXT-id table: %v", err)
	}
	if aff, _ := res.RowsAffected(); aff != 1 {
		t.Errorf("RowsAffected = %d, want 1", aff)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM users WHERE id = ?", "u-subtle").Scan(&n); err != nil || n != 1 {
		t.Errorf("users rows = %d (err %v), want 1", n, err)
	}

	// A statement that already has RETURNING is passed through untouched.
	var got int64
	if err := db.QueryRow("INSERT INTO households DEFAULT VALUES RETURNING id").Scan(&got); err != nil || got == 0 {
		t.Errorf("explicit RETURNING id = %d (err %v)", got, err)
	}
}

func TestPgcompatSubtle_InsertTableRegexpPicksTheTarget(t *testing.T) {
	for in, want := range map[string]string{
		"INSERT INTO households DEFAULT VALUES":              "households",
		"  insert into Households (a) VALUES ($1)":           "Households",
		`INSERT INTO "households" (a) VALUES ($1)`:           "households",
		"INSERT INTO t (a) SELECT a FROM households":         "t",
		"UPDATE households SET a = $1":                       "",
		"SELECT 1 -- INSERT INTO households":                 "",
		"WITH x AS (SELECT 1) INSERT INTO households SELECT": "",
	} {
		m := insertTableRe.FindStringSubmatch(in)
		got := ""
		if m != nil {
			got = m[1]
		}
		if !strings.EqualFold(got, want) {
			t.Errorf("insertTableRe(%q) = %q, want %q", in, got, want)
		}
	}
}

// pgcompat defects found while writing G24, fixed in Y9: each test states the
// correct behaviour.

func TestPgcompatKnownBug_QuestionMarkInDoubleQuotedIdentifier(t *testing.T) {
	got := convertPlaceholders(`SELECT "a?b" FROM t WHERE x = ?`)
	if want := `SELECT "a?b" FROM t WHERE x = $1`; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestPgcompatKnownBug_QuestionMarkInLineComment(t *testing.T) {
	got := convertPlaceholders("SELECT 1 WHERE a = ? -- why?\n AND b = ?")
	if want := "SELECT 1 WHERE a = $1 -- why?\n AND b = $2"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestPgcompatKnownBug_InsertOrIgnoreWithReturningInsideLiteral(t *testing.T) {
	got := convertSQL(`INSERT OR IGNORE INTO t (a) VALUES ('RETURNING')`)
	if want := `INSERT INTO t (a) VALUES ('RETURNING') ON CONFLICT DO NOTHING`; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// The fixes above must not change how ? is treated outside identifiers and
// comments, nor how a real RETURNING clause is placed.
func TestPgcompat_PlaceholderScannerBoundaries(t *testing.T) {
	for in, want := range map[string]string{
		// -- inside a string literal is not a comment.
		`SELECT '--x' WHERE a = ?`: `SELECT '--x' WHERE a = $1`,
		// " inside a string literal does not open an identifier.
		`SELECT 'say "hi?' WHERE a = ? AND b = ?`: `SELECT 'say "hi?' WHERE a = $1 AND b = $2`,
		// ' inside an identifier does not open a string.
		`SELECT "it's" FROM t WHERE a = ?`: `SELECT "it's" FROM t WHERE a = $1`,
		// A doubled "" inside an identifier stays inside it.
		`SELECT "a""?b" FROM t WHERE a = ?`: `SELECT "a""?b" FROM t WHERE a = $1`,
		// A comment ends at the newline; a comment on the last line has no newline.
		"SELECT ? -- c?\n, ? -- d?": "SELECT $1 -- c?\n, $2 -- d?",
		// A single minus is arithmetic, not a comment.
		`SELECT a - ? FROM t WHERE b = -?`: `SELECT a - $1 FROM t WHERE b = -$2`,
	} {
		if got := convertPlaceholders(in); got != want {
			t.Errorf("convertPlaceholders(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPgcompat_InsertOrIgnoreRealReturningStillPlaced(t *testing.T) {
	got := convertSQL(`INSERT OR IGNORE INTO t (a) VALUES ('RETURNING') RETURNING id`)
	if want := `INSERT INTO t (a) VALUES ('RETURNING') ON CONFLICT DO NOTHING RETURNING id`; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	// ON CONFLICT inside a literal does not suppress the clause.
	got = convertSQL(`INSERT OR IGNORE INTO t (a) VALUES ('on conflict')`)
	if want := `INSERT INTO t (a) VALUES ('on conflict') ON CONFLICT DO NOTHING`; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
