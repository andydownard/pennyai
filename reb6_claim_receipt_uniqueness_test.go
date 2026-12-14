package main

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// REB-6: storage-level uniqueness for the receipt and swap-proof pipeline.
//   - one verified swap_claims row per swap event (idx_swap_claims_one_verified)
//   - one verified claim per receipt line (idx_swap_claims_one_per_line)
//   - one receipt per user and image (idx_receipts_user_hash_uniq)
//   - one live rebate per swap event (idx_swap_rebates_one_per_event)
// verifySwapPurchases inserts with ON CONFLICT DO NOTHING and counts only rows
// it wrote; an empty offer_brand or offer_product no longer matches every line;
// a receipt only proves its owner's swaps.

// reb6Deal inserts an active regular deal and returns its id.
func reb6Deal(t *testing.T, server *Server, brand, product string) int64 {
	t.Helper()
	res, err := server.db.Exec(`INSERT INTO brand_deals (competitor_product, offer_brand, offer_product, discount_cents, daily_budget_cents, status)
		VALUES ('Store Brand', ?, ?, 150, 10000, 'active')`, brand, product)
	if err != nil {
		t.Fatalf("insert deal: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

// reb6Accepted inserts an accepted swap event for userID on dealID.
func reb6Accepted(t *testing.T, server *Server, userID string, dealID int64) int64 {
	t.Helper()
	res, err := server.db.Exec(`INSERT INTO swap_events (user_id, deal_id, item_id, action) VALUES (?, ?, 1, 'accepted')`, userID, dealID)
	if err != nil {
		t.Fatalf("insert accepted swap: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

// reb6Receipt inserts a receipt for userID with one high-confidence line per
// matched name and returns the receipt id.
func reb6Receipt(t *testing.T, server *Server, userID, hash string, matchedNames ...string) int64 {
	t.Helper()
	// Dated today with a total: since PR 160 a receipt proves a swap only
	// inside the deal window and when it names its purchase.
	res, err := server.db.Exec(`INSERT INTO receipts (user_id, image_hash, status, transaction_date, total_cents) VALUES (?, ?, 'processed', ?, ?)`,
		userID, hash, time.Now().UTC().Format("2006-01-02"), 1000+atomic.AddInt64(&fixtureReceiptTotal, 1))
	if err != nil {
		t.Fatalf("insert receipt: %v", err)
	}
	id, _ := res.LastInsertId()
	for _, n := range matchedNames {
		if _, err := server.db.Exec(`INSERT INTO receipt_line_items (receipt_id, raw_text, price_cents, quantity, matched_name, confidence)
			VALUES (?, ?, 499, 1, ?, 'high')`, id, n, n); err != nil {
			t.Fatalf("insert line: %v", err)
		}
	}
	return id
}

func reb6VerifiedClaims(t *testing.T, server *Server, where string, args ...interface{}) int {
	t.Helper()
	var n int
	if err := server.db.QueryRow("SELECT COUNT(*) FROM swap_claims WHERE status = 'verified' AND "+where, args...).Scan(&n); err != nil {
		t.Fatalf("count claims: %v", err)
	}
	return n
}

func TestREB6_OneVerifiedClaimPerSwapEventIndex(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "+15550600001")
	dealID := reb6Deal(t, server, "Sir Kensingtons", "Organic Ketchup")
	eventID := reb6Accepted(t, server, userID, dealID)
	receiptID := reb6Receipt(t, server, userID, "reb6-idx-1")

	ins := func(status string) error {
		_, err := server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status) VALUES (?, ?, ?, ?, ?)`,
			receiptID, eventID, dealID, userID, status)
		return err
	}
	if err := ins("verified"); err != nil {
		t.Fatalf("first verified claim: %v", err)
	}
	if err := ins("verified"); err == nil {
		t.Error("second verified claim for one swap event was stored: unique index missing")
	}
	// Non-verified rows stay unconstrained.
	if err := ins("pending"); err != nil {
		t.Errorf("pending claim beside a verified one: %v", err)
	}
	if err := ins("duplicate"); err != nil {
		t.Errorf("duplicate-marked claim: %v", err)
	}
}

func TestREB6_VerifyTwiceCreatesOneClaim(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "+15550600002")
	dealID := reb6Deal(t, server, "Sir Kensingtons", "Organic Ketchup")
	eventID := reb6Accepted(t, server, userID, dealID)
	r1 := reb6Receipt(t, server, userID, "reb6-twice-1", "Sir Kensingtons Organic Ketchup")
	r2 := reb6Receipt(t, server, userID, "reb6-twice-2", "Sir Kensingtons Organic Ketchup")

	if got := server.verifySwapPurchases(userID, int(r1)); got != 1 {
		t.Fatalf("first verify: got %d, want 1", got)
	}
	if got := server.verifySwapPurchases(userID, int(r1)); got != 0 {
		t.Errorf("replay on the same receipt: got %d, want 0", got)
	}
	if got := server.verifySwapPurchases(userID, int(r2)); got != 0 {
		t.Errorf("second receipt for a verified swap: got %d, want 0", got)
	}
	if n := reb6VerifiedClaims(t, server, "swap_event_id = ?", eventID); n != 1 {
		t.Errorf("verified claims for the swap: got %d, want 1", n)
	}

	// Concurrent: auto-verify and manual confirms racing on a fresh swap, with
	// a different receipt each. Several rounds, because one round can miss the
	// window between the read and the insert.
	const n = 8
	for round := 0; round < 5; round++ {
		deal := reb6Deal(t, server, "Siete", fmt.Sprintf("Grain Free Tortilla Chips %d", round))
		event := reb6Accepted(t, server, userID, deal)
		receipts := make([]int64, n)
		for i := range receipts {
			receipts[i] = reb6Receipt(t, server, userID, fmt.Sprintf("reb6-hammer-%d-%d", round, i),
				fmt.Sprintf("Siete Grain Free Tortilla Chips %d", round))
		}
		var total int64
		hammer(t, n, func(i int) {
			atomic.AddInt64(&total, int64(server.verifySwapPurchases(userID, int(receipts[i]))))
		})
		if got := reb6VerifiedClaims(t, server, "swap_event_id = ?", event); got != 1 {
			t.Errorf("round %d: verified claims after %d concurrent verifies: got %d, want 1", round, n, got)
		}
		if total != 1 {
			t.Errorf("round %d: verifies that reported a new claim: got %d, want 1", round, total)
		}
	}
}

func TestREB6_ConcurrentVerifySameReceiptOneClaim(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "+15550600003")
	for round := 0; round < 5; round++ {
		product := fmt.Sprintf("Organic Ketchup %d", round)
		dealID := reb6Deal(t, server, "Sir Kensingtons", product)
		eventID := reb6Accepted(t, server, userID, dealID)
		receiptID := reb6Receipt(t, server, userID, fmt.Sprintf("reb6-same-%d", round), "Sir Kensingtons "+product)

		var total int64
		hammer(t, 8, func(int) {
			atomic.AddInt64(&total, int64(server.verifySwapPurchases(userID, int(receiptID))))
		})
		if n := reb6VerifiedClaims(t, server, "swap_event_id = ?", eventID); n != 1 {
			t.Errorf("round %d: verified claims: got %d, want 1", round, n)
		}
		if total != 1 {
			t.Errorf("round %d: reported verifications: got %d, want 1", round, total)
		}
		var sv int
		server.db.QueryRow("SELECT swaps_verified FROM receipts WHERE id = ?", receiptID).Scan(&sv)
		if sv != 1 {
			t.Errorf("round %d: receipts.swaps_verified: got %d, want 1", round, sv)
		}
	}
}

func TestREB6_SwapsVerifiedNotOverwritten(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "+15550600004")
	dealA := reb6Deal(t, server, "Sir Kensingtons", "Organic Ketchup")
	reb6Accepted(t, server, userID, dealA)
	receiptID := reb6Receipt(t, server, userID, "reb6-sv", "Sir Kensingtons Organic Ketchup", "Siete Grain Free Tortilla Chips")

	if got := server.verifySwapPurchases(userID, int(receiptID)); got != 1 {
		t.Fatalf("verify A: got %d, want 1", got)
	}
	dealB := reb6Deal(t, server, "Siete", "Grain Free Tortilla Chips")
	evB := reb6Accepted(t, server, userID, dealB)
	// A receipt proves only swaps accepted before it arrived.
	server.db.Exec("UPDATE swap_events SET created_at = NOW() - INTERVAL '1 hour' WHERE id = ?", evB)
	if got := server.verifySwapPurchases(userID, int(receiptID)); got != 1 {
		t.Fatalf("verify B: got %d, want 1", got)
	}
	var sv int
	server.db.QueryRow("SELECT swaps_verified FROM receipts WHERE id = ?", receiptID).Scan(&sv)
	if sv != 2 {
		t.Errorf("receipts.swaps_verified: got %d, want 2 (every verified claim on the receipt)", sv)
	}
}

func TestREB6_EmptyOfferFieldDoesNotMatchEveryLine(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "+15550600005")
	// No brand on the deal: strings.Contains(x, "") is true for every line.
	dealID := reb6Deal(t, server, "", "Organic Ketchup")
	eventID := reb6Accepted(t, server, userID, dealID)
	receiptID := reb6Receipt(t, server, userID, "reb6-empty", "Whole Milk")

	if got := server.verifySwapPurchases(userID, int(receiptID)); got != 0 {
		t.Errorf("verify with an unrelated line: got %d, want 0", got)
	}
	if n := reb6VerifiedClaims(t, server, "swap_event_id = ?", eventID); n != 0 {
		t.Errorf("verified claims: got %d, want 0", n)
	}

	// Empty product, real brand: a brand-only line goes to the shopper's
	// review and is not verified on its own (PR 160, owner decision 2026-12-13).
	deal2 := reb6Deal(t, server, "Siete", "")
	reb6Accepted(t, server, userID, deal2)
	r2 := reb6Receipt(t, server, userID, "reb6-empty-2", "Siete Tortilla Chips")
	if got := server.verifySwapPurchases(userID, int(r2)); got != 0 {
		t.Errorf("brand match with empty product verified on its own: got %d, want 0", got)
	}
	var flagged int
	server.db.QueryRow("SELECT COUNT(*) FROM receipt_line_items WHERE receipt_id = ? AND review_swap_event_id IS NOT NULL", r2).Scan(&flagged)
	if flagged != 1 {
		t.Errorf("brand-only line flagged for review: got %d, want 1", flagged)
	}
}

func TestREB6_OneLineProvesOneSwap(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "+15550600006")
	// Two deals of one brand: the brand name matches both on a single line.
	d1 := reb6Deal(t, server, "Acme", "Acme Castile Soap")
	d2 := reb6Deal(t, server, "Acme", "Acme Shampoo")
	reb6Accepted(t, server, userID, d1)
	reb6Accepted(t, server, userID, d2)
	receiptID := reb6Receipt(t, server, userID, "reb6-line", "Acme Castile Soap")

	if got := server.verifySwapPurchases(userID, int(receiptID)); got != 1 {
		t.Errorf("one line, two swaps: got %d verified, want 1", got)
	}
	if n := reb6VerifiedClaims(t, server, "receipt_id = ?", receiptID); n != 1 {
		t.Errorf("verified claims on the receipt: got %d, want 1", n)
	}

	// A second line proves the second swap.
	if _, err := server.db.Exec(`INSERT INTO receipt_line_items (receipt_id, raw_text, price_cents, quantity, matched_name, confidence)
		VALUES (?, 'ACME SHAMPOO', 599, 1, 'Acme Shampoo', 'high')`, receiptID); err != nil {
		t.Fatal(err)
	}
	if got := server.verifySwapPurchases(userID, int(receiptID)); got != 1 {
		t.Errorf("second line: got %d verified, want 1", got)
	}
	if n := reb6VerifiedClaims(t, server, "receipt_id = ?", receiptID); n != 2 {
		t.Errorf("verified claims on the receipt: got %d, want 2", n)
	}
}

func TestREB6_ConcurrentOneLineTwoSwaps(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "+15550600007")
	d1 := reb6Deal(t, server, "Acme", "Acme Castile Soap")
	d2 := reb6Deal(t, server, "Acme", "Acme Shampoo")
	reb6Accepted(t, server, userID, d1)
	reb6Accepted(t, server, userID, d2)
	receiptID := reb6Receipt(t, server, userID, "reb6-line-race", "Acme Castile Soap")

	hammer(t, 6, func(int) { server.verifySwapPurchases(userID, int(receiptID)) })
	if n := reb6VerifiedClaims(t, server, "receipt_id = ?", receiptID); n != 1 {
		t.Errorf("verified claims from one line under concurrency: got %d, want 1", n)
	}
}

func TestREB6_VerifyIgnoresAnotherUsersReceipt(t *testing.T) {
	server := newTestServer(t)
	_, userA := loginUser(t, server, "+15550600008")
	_, userB := loginUser(t, server, "+15550600009")
	dealID := reb6Deal(t, server, "Sir Kensingtons", "Organic Ketchup")
	eventB := reb6Accepted(t, server, userB, dealID)
	receiptA := reb6Receipt(t, server, userA, "reb6-cross", "Sir Kensingtons Organic Ketchup")

	if got := server.verifySwapPurchases(userB, int(receiptA)); got != 0 {
		t.Errorf("user B verified with user A's receipt: got %d, want 0", got)
	}
	if n := reb6VerifiedClaims(t, server, "swap_event_id = ?", eventB); n != 0 {
		t.Errorf("claims for user B's swap: got %d, want 0", n)
	}
}

func TestREB6_ReceiptsUniquePerUserAndHash(t *testing.T) {
	server := newTestServer(t)
	_, userA := loginUser(t, server, "+15550600010")
	_, userB := loginUser(t, server, "+15550600011")

	ins := func(user, hash string) error {
		_, err := server.db.Exec("INSERT INTO receipts (user_id, image_hash) VALUES (?, ?)", user, hash)
		return err
	}
	if err := ins(userA, "same-image"); err != nil {
		t.Fatalf("first receipt: %v", err)
	}
	if err := ins(userA, "same-image"); err == nil {
		t.Error("second receipt with the same user and image was stored: unique index missing")
	}
	// Another user's receipt never blocks this one.
	if err := ins(userB, "same-image"); err != nil {
		t.Errorf("same image for another user: %v", err)
	}
}

func TestREB6_RebateOnePerSwapEventIndex(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "+15550600012")
	dealID := reb6Deal(t, server, "Sir Kensingtons", "Organic Ketchup")
	eventID := reb6Accepted(t, server, userID, dealID)

	ins := func(status string) error {
		_, err := server.db.Exec("INSERT INTO swap_rebates (user_id, swap_event_id, deal_id, amount_cents, status) VALUES (?, ?, ?, 150, ?)",
			userID, eventID, dealID, status)
		return err
	}
	if err := ins("pending"); err != nil {
		t.Fatalf("first rebate: %v", err)
	}
	if err := ins("pending"); err == nil {
		t.Error("second rebate on one swap event was stored: one verified claim would pay both")
	}
	if err := ins("duplicate"); err != nil {
		t.Errorf("duplicate-marked rebate: %v", err)
	}
}

// reb6Enhancer counts enhancement runs instead of calling the model.
func reb6Enhancer(server *Server) *int64 {
	var n int64
	server.receiptEnhancer = func(userID string, receiptID int, matchedNames []string, images []string) {
		atomic.AddInt64(&n, 1)
	}
	return &n
}

func TestREB6_ConcurrentReceiptScanStoresOne(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "+15550600013")
	server.db.Exec("INSERT INTO list_items (user_id, name, department) VALUES (?, 'Milk', 'Dairy & Eggs')", userID)
	server.parseReceipt = func(apiKey string, images []string, currentItems []ListItem) ([]string, error) {
		time.Sleep(50 * time.Millisecond)
		return []string{}, nil
	}
	runs := reb6Enhancer(server)

	body := map[string]interface{}{"text": "", "is_receipt": true, "images": []string{testReceiptImage("reb6-same-receipt-image")}}
	const n = 3 // the daily receipt limit
	codes := make([]int, n)
	actions := make([]string, n)
	hammer(t, n, func(i int) {
		rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse", body, []*http.Cookie{cookie})
		codes[i] = rr.Code
		if m := parseJSON(rr); m != nil {
			actions[i], _ = m["action"].(string)
		}
	})

	var count int
	server.db.QueryRow("SELECT COUNT(*) FROM receipts WHERE user_id = ?", userID).Scan(&count)
	if count != 1 {
		t.Errorf("receipts stored for one image: got %d, want 1", count)
	}
	processed := 0
	for i := range codes {
		switch {
		case codes[i] == http.StatusCreated && actions[i] == "receipt_processed":
			processed++
		case codes[i] == http.StatusOK && actions[i] == "receipt_duplicate":
		default:
			t.Errorf("scan %d: got %d %q, want 201 receipt_processed or 200 receipt_duplicate", i, codes[i], actions[i])
		}
	}
	if processed != 1 {
		t.Errorf("scans processed: got %d, want 1", processed)
	}
	if got := atomic.LoadInt64(runs); got != 1 {
		t.Errorf("enhancement runs: got %d, want 1", got)
	}
}

// TestREB6_MigrationDedupesExistingRows proves boot survives rows that already
// violate the new indexes: it neutralises them without deleting any, then
// creates every index.
func TestREB6_MigrationDedupesExistingRows(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "+15550600014")
	_, otherID := loginUser(t, server, "+15550600015")
	dealID := reb6Deal(t, server, "Sir Kensingtons", "Organic Ketchup")
	eventID := reb6Accepted(t, server, userID, dealID)
	deal2 := reb6Deal(t, server, "Siete", "Tortilla Chips")
	event2 := reb6Accepted(t, server, userID, deal2)
	deal3 := reb6Deal(t, server, "Acme", "Acme Soap")
	event3 := reb6Accepted(t, server, userID, deal3)

	for _, idx := range []string{"idx_swap_claims_one_verified", "idx_swap_claims_one_per_line",
		"idx_receipts_user_hash_uniq", "idx_swap_rebates_one_per_event"} {
		if _, err := server.db.DB.Exec("DROP INDEX IF EXISTS " + idx); err != nil {
			t.Fatalf("drop %s: %v", idx, err)
		}
	}

	// Duplicate receipts: same user and image three times; another user's copy.
	var rIDs []int64
	for i := 0; i < 3; i++ {
		var id int64
		if err := server.db.QueryRow("INSERT INTO receipts (user_id, image_hash) VALUES (?, 'dup-hash') RETURNING id", userID).Scan(&id); err != nil {
			t.Fatalf("seed receipt: %v", err)
		}
		rIDs = append(rIDs, id)
	}
	server.db.Exec("INSERT INTO receipts (user_id, image_hash) VALUES (?, 'dup-hash')", otherID)

	// Duplicate verified claims on one swap event.
	var cIDs []int64
	for i := 0; i < 3; i++ {
		var id int64
		if err := server.db.QueryRow(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status)
			VALUES (?, ?, ?, ?, 'verified') RETURNING id`, rIDs[0], eventID, dealID, userID).Scan(&id); err != nil {
			t.Fatalf("seed claim: %v", err)
		}
		cIDs = append(cIDs, id)
	}

	// Rebates: event 1 has two pending (keep the first); event 2 has a pending
	// row before an issued one (the issued row is kept, never touched); event 3
	// has a verified fully_free row and a later pending one.
	rebate := func(event, deal int64, status string) int64 {
		var id int64
		if err := server.db.QueryRow(`INSERT INTO swap_rebates (user_id, swap_event_id, deal_id, amount_cents, status)
			VALUES (?, ?, ?, 150, ?) RETURNING id`, userID, event, deal, status).Scan(&id); err != nil {
			t.Fatalf("seed rebate: %v", err)
		}
		return id
	}
	e1a, e1b := rebate(eventID, dealID, "pending"), rebate(eventID, dealID, "pending")
	e2pending, e2issued := rebate(event2, deal2, "pending"), rebate(event2, deal2, "issued")
	e3verified, e3pending := rebate(event3, deal3, "verified"), rebate(event3, deal3, "pending")

	if err := initDB(server.db.DB); err != nil {
		t.Fatalf("initDB rerun: %v", err)
	}
	if err := initDB(server.db.DB); err != nil { // idempotent
		t.Fatalf("initDB second rerun: %v", err)
	}

	// Receipts: first keeps its hash; the rest are suffixed, none deleted.
	var count int
	server.db.QueryRow("SELECT COUNT(*) FROM receipts WHERE user_id = ?", userID).Scan(&count)
	if count != 3 {
		t.Errorf("receipts kept: got %d, want 3 (none deleted)", count)
	}
	for i, id := range rIDs {
		var hash string
		server.db.QueryRow("SELECT image_hash FROM receipts WHERE id = ?", id).Scan(&hash)
		want := "dup-hash"
		if i > 0 {
			want = fmt.Sprintf("dup-hash:dup:%d", id)
		}
		if hash != want {
			t.Errorf("receipt %d hash: got %q, want %q", id, hash, want)
		}
	}
	var otherHash string
	server.db.QueryRow("SELECT image_hash FROM receipts WHERE user_id = ?", otherID).Scan(&otherHash)
	if otherHash != "dup-hash" {
		t.Errorf("other user's receipt hash changed: %q", otherHash)
	}

	// Claims: the earliest stays verified, the rest are 'duplicate'.
	for i, id := range cIDs {
		var status string
		server.db.QueryRow("SELECT status FROM swap_claims WHERE id = ?", id).Scan(&status)
		want := "duplicate"
		if i == 0 {
			want = "verified"
		}
		if status != want {
			t.Errorf("claim %d status: got %q, want %q", id, status, want)
		}
	}

	// Rebates.
	for id, want := range map[int64]string{
		e1a: "pending", e1b: "duplicate",
		e2pending: "duplicate", e2issued: "issued",
		e3verified: "verified", e3pending: "duplicate",
	} {
		var status string
		server.db.QueryRow("SELECT status FROM swap_rebates WHERE id = ?", id).Scan(&status)
		if status != want {
			t.Errorf("rebate %d status: got %q, want %q", id, status, want)
		}
	}

	// Every index exists and holds.
	for _, idx := range []string{"idx_swap_claims_one_verified", "idx_swap_claims_one_per_line",
		"idx_receipts_user_hash_uniq", "idx_swap_rebates_one_per_event"} {
		var n int
		server.db.QueryRow("SELECT COUNT(*) FROM pg_indexes WHERE indexname = ?", idx).Scan(&n)
		if n != 1 {
			t.Errorf("index %s missing after boot", idx)
		}
	}
	if _, err := server.db.Exec("INSERT INTO receipts (user_id, image_hash) VALUES (?, 'dup-hash')", userID); err == nil {
		t.Error("receipt index not enforced after dedupe")
	}
}

// G32 / REB-10 (owner decision 2026-12-05): a fully_free accept reserves the
// rebate plus the platform fee for 24 hours. With budget for one rebate, two
// concurrent accepts from two users leave exactly one accepted and the other
// refused; the winner's verification consumes the reservation, so the budget
// is spent once and never past its total.
func TestG32_FullyFreeConcurrentAcceptsReserveBudgetAndVerifyPays(t *testing.T) {
	server := newTestServer(t)
	users := []string{"user-1", "user-2"}
	var cookies [][]*http.Cookie
	for i, u := range users {
		server.db.Exec(fmt.Sprintf("INSERT INTO users (id, phone, clerk_user_id, created_at, penny_deals) VALUES ('%s', '555000000%d', 'clerk-%s', datetime('now', '-4 days'), 1)", u, i, u))
		tok, _ := server.sessions.CreateSession(u, fmt.Sprintf("555000000%d", i), "phone")
		cookies = append(cookies, []*http.Cookie{{Name: "session", Value: tok}})
	}
	// Budget covers exactly one rebate: 500 rebate + 100 fee.
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 650)
	for i, u := range users {
		server.db.Exec("INSERT INTO list_items (id, user_id, name, department) VALUES (?, ?, 'Milk', 'Dairy')", i+1, u)
		seedSwapOffer(t, server, u, dealID, i+1)
	}

	acceptCodes := make([]int, len(users))
	hammer(t, len(users), func(i int) {
		rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse",
			map[string]interface{}{"text": "accept_swap", "swap_deal_id": dealID, "swap_item_id": i + 1}, cookies[i])
		acceptCodes[i] = rr.Code
	})
	winner := -1
	for i, c := range acceptCodes {
		switch c {
		case http.StatusCreated:
			if winner >= 0 {
				t.Fatalf("two accepts reserved a budget for one: %v", acceptCodes)
			}
			winner = i
		case http.StatusBadRequest:
		default:
			t.Fatalf("accept %d: got %d, want 201 or 400", i, c)
		}
	}
	if winner < 0 {
		t.Fatalf("no accept succeeded: %v", acceptCodes)
	}
	var spent, reserved, rebates int
	server.db.QueryRow("SELECT budget_spent_cents, budget_reserved_cents FROM brand_deals WHERE id = ?", dealID).Scan(&spent, &reserved)
	server.db.QueryRow("SELECT COUNT(*) FROM swap_rebates WHERE deal_id = ?", dealID).Scan(&rebates)
	if spent != 150 || reserved != 500 || rebates != 1 {
		t.Fatalf("after accepts: spent %d reserved %d rebates %d, want 150, 500, 1", spent, reserved, rebates)
	}

	var rebateID int
	server.db.QueryRow("SELECT id FROM swap_rebates WHERE deal_id = ? AND user_id = ?", dealID, users[winner]).Scan(&rebateID)
	seedVerifiedReceiptClaim(t, server, users[winner], rebateID, 500)
	rr := doRequest(server.handleFullyFreeReceiptVerify, "POST", "/api/receipt/verify",
		map[string]interface{}{"rebate_id": rebateID}, cookies[winner])
	if rr.Code != http.StatusOK {
		t.Fatalf("winner's verify: got %d %s, want 200", rr.Code, rr.Body.String())
	}
	server.db.QueryRow("SELECT budget_spent_cents, budget_reserved_cents FROM brand_deals WHERE id = ?", dealID).Scan(&spent, &reserved)
	if spent != 650 || reserved != 0 {
		t.Errorf("after verify: spent %d reserved %d, want 650 and 0 (never past the budget)", spent, reserved)
	}
}
