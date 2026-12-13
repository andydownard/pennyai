package main

// Review probe for PR 164 (scratch copy only, never committed).

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

type probeVariant struct {
	name      string
	usersLock string // lockHouseholdUsers mode
	acceptOf  string // accept item select: "<mode> OF li, me FOR SHARE OF owner"
	checkItem string // check-off item lock
}

var probeVariants = []probeVariant{
	{"pre-PR164 (FOR UPDATE)", "FOR UPDATE", "FOR UPDATE", "FOR UPDATE"},
	{"branch 1234a81", "FOR NO KEY UPDATE", "FOR UPDATE", "FOR NO KEY UPDATE"},
	{"proposed fix", "FOR NO KEY UPDATE", "FOR NO KEY UPDATE", "FOR NO KEY UPDATE"},
}

func probeSetup(t *testing.T, server *Server, n int) (a, b string, deal, item int) {
	t.Helper()
	hh := 7700 + n*10
	a, b = fmt.Sprintf("pr-a%d", n), fmt.Sprintf("pr-b%d", n)
	mustExec := func(q string, args ...interface{}) {
		if _, err := server.db.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	mustExec("INSERT INTO households (id) VALUES (?)", hh)
	ptUser(t, server, a, 1, 1)
	ptUser(t, server, b, 1, 1)
	mustExec("UPDATE users SET household_id = ? WHERE id IN (?, ?)", hh, a, b)
	mustExec("INSERT INTO household_members (household_id, user_id, role) VALUES (?, ?, 'owner'), (?, ?, 'member')", hh, a, hh, b)
	deal, item = hh+1, hh+2
	mustExec(`INSERT INTO brand_deals (id, competitor_product, offer_brand, offer_product, discount_cents, total_budget_cents, status, allergen_notes)
		VALUES (?, 'jif', 'Acme', 'Acme Sunflower Butter', 150, 100000, 'active', 'none')`, deal)
	mustExec("INSERT INTO list_items (id, user_id, name, brand, department) VALUES (?, ?, 'Peanut Butter', 'Jif', 'Pantry')", item, a)
	return
}

func isDeadlock(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "40P01") || strings.Contains(err.Error(), "deadlock"))
}

// acceptLike runs the accept's lock sequence: household users, the deal row,
// the item select. hook runs between the deal lock and the item select.
func acceptLike(server *Server, v probeVariant, userID string, deal, item int) error {
	tx, err := server.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id FROM users
		WHERE id = ? OR (household_id IS NOT NULL AND household_id = (SELECT household_id FROM users WHERE id = ?))
		ORDER BY id `+v.usersLock, userID, userID)
	if err != nil {
		return fmt.Errorf("users lock: %w", err)
	}
	for rows.Next() {
	}
	rows.Close()
	if _, err := tx.Exec("SELECT 1 FROM brand_deals WHERE id = ? FOR UPDATE", deal); err != nil {
		return fmt.Errorf("deal lock: %w", err)
	}
	var name, brand string
	if err := tx.QueryRow(`SELECT li.name, COALESCE(li.brand, '')
			FROM list_items li
			JOIN users owner ON owner.id = li.user_id
			JOIN users me ON me.id = ?
			WHERE li.id = ? AND li.checked = 0
			  AND (li.user_id = me.id OR (me.household_id IS NOT NULL AND owner.household_id = me.household_id))
			`+v.acceptOf+` OF li, me FOR SHARE OF owner`, userID, item).Scan(&name, &brand); err != nil {
		return fmt.Errorf("item select: %w", err)
	}
	if _, err := tx.Exec("UPDATE list_items SET name = 'Acme Sunflower Butter', brand = 'Acme' WHERE id = ?", item); err != nil {
		return fmt.Errorf("item update: %w", err)
	}
	if _, err := tx.Exec("UPDATE users SET deal_accept_count = deal_accept_count + 1 WHERE id = ?", userID); err != nil {
		return fmt.Errorf("users update: %w", err)
	}
	return tx.Commit()
}

func waitAll(t *testing.T, wg *sync.WaitGroup) {
	t.Helper()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("hung")
	}
}

// S1: an accept waits on a busy deal row; meanwhile the same shopper's decline
// (handlers_parse.go:468, the same INSERT) runs.
func TestAcceptLockOrder_S1_DeclineWhileAcceptWaitsOnDeal(t *testing.T) {
	for vi, v := range probeVariants {
		server := newTestServer(t)
		a, _, deal, item := probeSetup(t, server, vi)
		holder, err := server.db.Begin() // another household's accept holding the deal row
		if err != nil {
			t.Fatal(err)
		}
		if _, err := holder.Exec("SELECT 1 FROM brand_deals WHERE id = ? FOR UPDATE", deal); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var acceptErr, declineErr error
		wg.Add(2)
		go func() { defer wg.Done(); acceptErr = acceptLike(server, v, a, deal, item) }()
		time.Sleep(250 * time.Millisecond)
		go func() {
			defer wg.Done()
			_, declineErr = server.db.Exec("INSERT INTO swap_events (user_id, deal_id, item_id, action, decline_reason, time_to_action_ms, why_tapped) VALUES (?, ?, ?, 'declined', ?, ?, ?)",
				a, deal, item, "", 0, 0)
		}()
		time.Sleep(250 * time.Millisecond)
		holder.Commit()
		waitAll(t, &wg)
		t.Logf("S1 %-24s accept err=%v | decline err=%v | deadlock=%v", v.name, acceptErr, declineErr, isDeadlock(acceptErr) || isDeadlock(declineErr))
	}
}

// S2: the original bug: a check-off holds the household users rows and then
// locks the item while a change-history insert (recordModification) for the
// same item and user runs.
func TestAcceptLockOrder_S2_ChangeHistoryVsCheckOff(t *testing.T) {
	for vi, v := range probeVariants {
		server := newTestServer(t)
		a, b, _, item := probeSetup(t, server, vi)
		tx, err := server.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		rows, err := tx.Query(`SELECT id FROM users WHERE id = ? OR (household_id IS NOT NULL AND household_id = (SELECT household_id FROM users WHERE id = ?)) ORDER BY id `+v.usersLock, b, b)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
		}
		rows.Close()
		var wg sync.WaitGroup
		var insErr, checkErr error
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, insErr = server.db.Exec("INSERT INTO item_modifications (item_id, user_id, action, detail, source) VALUES (?, ?, 'checked', '', 'app')", item, a)
		}()
		time.Sleep(250 * time.Millisecond)
		var checked int
		checkErr = tx.QueryRow("SELECT checked FROM list_items WHERE id = ? "+v.checkItem, item).Scan(&checked)
		if checkErr == nil {
			_, checkErr = tx.Exec("UPDATE list_items SET checked = 1, version = version + 1 WHERE id = ?", item)
		}
		if checkErr == nil {
			checkErr = tx.Commit()
		} else {
			tx.Rollback()
		}
		waitAll(t, &wg)
		t.Logf("S2 %-24s check-off err=%v | history insert err=%v | deadlock=%v", v.name, checkErr, insErr, isDeadlock(checkErr) || isDeadlock(insErr))
	}
}

// S3: a transaction that inserts a row referencing the shopper (FK KEY SHARE
// on users) and then writes the item an accept is taking.
func TestAcceptLockOrder_S3_KeyShareThenItemVsAccept(t *testing.T) {
	for vi, v := range probeVariants {
		server := newTestServer(t)
		a, _, deal, item := probeSetup(t, server, vi)
		t2, err := server.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := t2.Exec("INSERT INTO list_items (user_id, name, department) VALUES (?, 'Milk', 'Dairy & Eggs')", a); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var acceptErr, t2Err error
		wg.Add(1)
		go func() { defer wg.Done(); acceptErr = acceptLike(server, v, a, deal, item) }()
		time.Sleep(250 * time.Millisecond)
		_, t2Err = t2.Exec("UPDATE list_items SET quantity = quantity + 1 WHERE id = ?", item)
		if t2Err == nil {
			t2Err = t2.Commit()
		} else {
			t2.Rollback()
		}
		waitAll(t, &wg)
		t.Logf("S3 %-24s accept err=%v | other tx err=%v | deadlock=%v", v.name, acceptErr, t2Err, isDeadlock(acceptErr) || isDeadlock(t2Err))
	}
}

// Real handler: the branch's accept (handleParseAndAdd accept_swap) while the
// deal row is busy and the same shopper's decline INSERT runs.
func TestAcceptLockOrder_S1_RealAcceptHandler(t *testing.T) {
	for round := 0; round < 3; round++ {
		server := newTestServer(t)
		a, _, deal, item := probeSetup(t, server, round)
		var cookies []*http.Cookie
		token, err := server.sessions.CreateSession(a, "", "test")
		if err != nil {
			t.Fatal(err)
		}
		cookies = []*http.Cookie{{Name: "session", Value: token}}
		seedSwapOffer(t, server, a, deal, item)
		holder, err := server.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := holder.Exec("SELECT 1 FROM brand_deals WHERE id = ? FOR UPDATE", deal); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var code int
		var declineErr error
		var took time.Duration
		wg.Add(2)
		go func() {
			defer wg.Done()
			start := time.Now()
			rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse",
				map[string]interface{}{"text": "accept_swap", "swap_deal_id": deal, "swap_item_id": item}, cookies)
			code, took = rr.Code, time.Since(start)
		}()
		time.Sleep(300 * time.Millisecond)
		go func() {
			defer wg.Done()
			_, declineErr = server.db.Exec("INSERT INTO swap_events (user_id, deal_id, item_id, action, decline_reason, time_to_action_ms, why_tapped) VALUES (?, ?, ?, 'declined', ?, ?, ?)",
				a, deal, item, "", 0, 0)
		}()
		time.Sleep(300 * time.Millisecond)
		holder.Commit()
		waitAll(t, &wg)
		t.Logf("real accept round %d: status=%d took=%v | decline err=%v | deadlock=%v", round, code, took.Round(time.Millisecond), declineErr, isDeadlock(declineErr))
	}
}

// Real handlers on both sides: the accept and the decline_swap request, while
// another household's accept holds the deal row. The decline handler drops
// its INSERT error, so a lost decline shows as a missing 'declined' row.
func TestAcceptLockOrder_S1_RealAcceptAndDeclineHandlers(t *testing.T) {
	for round := 0; round < 3; round++ {
		server := newTestServer(t)
		a, _, deal, item := probeSetup(t, server, round)
		token, err := server.sessions.CreateSession(a, "", "test")
		if err != nil {
			t.Fatal(err)
		}
		cookies := []*http.Cookie{{Name: "session", Value: token}}
		seedSwapOffer(t, server, a, deal, item)
		holder, err := server.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := holder.Exec("SELECT 1 FROM brand_deals WHERE id = ? FOR UPDATE", deal); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var acceptCode, declineCode int
		var acceptTook time.Duration
		wg.Add(2)
		go func() {
			defer wg.Done()
			start := time.Now()
			rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse",
				map[string]interface{}{"text": "accept_swap", "swap_deal_id": deal, "swap_item_id": item}, cookies)
			acceptCode, acceptTook = rr.Code, time.Since(start)
		}()
		time.Sleep(300 * time.Millisecond)
		go func() {
			defer wg.Done()
			rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse",
				map[string]interface{}{"text": "decline_swap", "swap_deal_id": deal, "swap_item_id": item, "decline_reason": "not_interested"}, cookies)
			declineCode = rr.Code
		}()
		time.Sleep(300 * time.Millisecond)
		holder.Commit()
		waitAll(t, &wg)
		var declined, suppressed int
		server.db.QueryRow("SELECT COUNT(*) FROM swap_events WHERE user_id = ? AND deal_id = ? AND action = 'declined'", a, deal).Scan(&declined)
		server.db.QueryRow("SELECT COUNT(*) FROM swap_suppressions WHERE user_id = ? AND deal_id = ?", a, deal).Scan(&suppressed)
		t.Logf("real handlers round %d: accept=%d took=%v | decline=%d declined rows=%d suppression rows=%d",
			round, acceptCode, acceptTook.Round(time.Millisecond), declineCode, declined, suppressed)
	}
}

// Which row does "FOR UPDATE OF li, me FOR SHARE OF owner" lock first, and in
// which order do the FK check triggers fire?
func TestAcceptLockOrder_LockAndTriggerOrder(t *testing.T) {
	server := newTestServer(t)
	a, _, _, item := probeSetup(t, server, 9)
	rows, err := server.db.Query(`SELECT c.relname, t.tgname, pg_get_constraintdef(t.tgconstraint)
		FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid
		WHERE c.relname IN ('item_modifications', 'swap_events', 'swap_suppressions', 'list_items', 'household_members')
		  AND t.tgname LIKE 'RI_ConstraintTrigger_c_%' AND (t.tgtype & 4) <> 0
		ORDER BY c.relname, t.tgname`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var rel, tg, def string
		rows.Scan(&rel, &tg, &def)
		t.Logf("insert FK check order: %-18s %s %s", rel, tg, def)
	}
	rows.Close()

	ks, err := server.db.Begin() // a FK check's KEY SHARE on the shopper's users row
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ks.Exec("SELECT 1 FROM users WHERE id = ? FOR KEY SHARE", a); err != nil {
		t.Fatal(err)
	}
	t1, err := server.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	r, err := t1.Query(`SELECT id FROM users WHERE id = ? OR (household_id IS NOT NULL AND household_id = (SELECT household_id FROM users WHERE id = ?)) ORDER BY id FOR NO KEY UPDATE`, a, a)
	if err != nil {
		t.Fatal(err)
	}
	for r.Next() {
	}
	r.Close()
	done := make(chan error, 1)
	go func() {
		var n string
		done <- t1.QueryRow(`SELECT li.name FROM list_items li JOIN users owner ON owner.id = li.user_id JOIN users me ON me.id = ?
			WHERE li.id = ? FOR UPDATE OF li, me FOR SHARE OF owner`, a, item).Scan(&n)
	}()
	time.Sleep(300 * time.Millisecond)
	select {
	case err := <-done:
		t.Logf("item select did not wait (err=%v): no upgrade wait", err)
	default:
		t.Logf("item select is waiting while another tx holds KEY SHARE on users(%s): the upgrade of me waits", a)
	}
	_, nowaitErr := server.db.Exec("SELECT 1 FROM list_items WHERE id = ? FOR KEY SHARE NOWAIT", item)
	t.Logf("list item locked by the waiting item select already? KEY SHARE NOWAIT err=%v", nowaitErr)
	ks.Commit()
	t.Logf("item select after KEY SHARE released: err=%v", <-done)
	t1.Rollback()
}
