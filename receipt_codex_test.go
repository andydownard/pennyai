package main

// PR 160 ChatGPT re-check (findings 1 to 7), each reproduced against the real
// handlers and jobs first. Each test asserts the safe behaviour.

import (
	"database/sql"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"
)

// cxEarnings is the shopper's GET /api/earnings.
func cxEarnings(t *testing.T, server *Server, cookies []*http.Cookie) map[string]interface{} {
	t.Helper()
	rr := doRequest(server.handleEarnings, "GET", "/api/earnings", nil, cookies)
	if rr.Code != http.StatusOK {
		t.Fatalf("earnings: %d %s", rr.Code, rr.Body.String())
	}
	return parseJSON(rr)
}

// cxRerunDeployMigrations runs the deploy's one-time claim migration again,
// as a first boot of this PR would.
func cxRerunDeployMigrations(t *testing.T, server *Server) {
	t.Helper()
	server.db.Exec("DELETE FROM data_migrations WHERE name LIKE 'pr160_%'")
	if err := initReceiptTripSchema(server.db); err != nil {
		t.Fatal(err)
	}
}

// cxLegacyClaim writes a claim the matcher before this PR wrote: verified,
// no line proof, its payout hold already over.
func cxLegacyClaim(t *testing.T, server *Server, receiptID, ev, dealID int, userID string, lineID int) {
	t.Helper()
	if _, err := server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at, payout_held_until, line_item_id)
		VALUES (?, ?, ?, ?, 'verified', NOW() - INTERVAL '40 days', NOW() - INTERVAL '10 days', NULLIF(?, 0))`,
		receiptID, ev, dealID, userID, lineID); err != nil {
		t.Fatalf("legacy claim: %v", err)
	}
}

// cxLegacyReceipt stores a receipt saved before trips (no trip, no
// household) with one paper receipt's lines; returns it and the milk line.
func cxLegacyReceipt(t *testing.T, server *Server, userID, hash string) (int, int) {
	t.Helper()
	var receiptID int
	if err := server.db.QueryRow("INSERT INTO receipts (user_id, image_hash) VALUES (?, ?) RETURNING id", userID, hash).Scan(&receiptID); err != nil {
		t.Fatalf("legacy receipt: %v", err)
	}
	return receiptID, fbPaperReceipt(t, server, receiptID)
}

// =============================================================================
// 1. A claim written before the verified-line matcher never pays a shopper,
// even when the brand already paid or the fully_free rebate was verified:
// the brand's payment stays, the shopper's waits for a proving line.
// =============================================================================

func TestCodex_LegacyClaimTheBrandPaidWaitsForALineProof(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "legacypaid@cx.com", 50000)
	dealID := mlSkuDeal(t, server, brandID, 200, 100000)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, body := reb10Accept(server, dealID, s); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	ev := mlEventID(t, server, dealID, s.id)
	receiptID, line := cxLegacyReceipt(t, server, s.id, "legacy-paid")
	cxLegacyClaim(t, server, receiptID, ev, dealID, s.id, line)
	// Before the deploy the brand paid from its hold on the old proof.
	tx, err := server.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if out, _, err := ledgerSettle(tx, ev, -1, false); err != nil || out != ledgerPaid {
		t.Fatalf("legacy settle = %v, %v", out, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	cxRerunDeployMigrations(t, server)
	if got := cxEarnings(t, server, s.cookies)["available_cents"]; got != float64(0) {
		t.Fatalf("a rebate with no proving line is available to cash out: %v cents", got)
	}
	if paid := fbRebatesPaid(t, server, dealID); paid != 1 {
		t.Fatalf("the brand's payment was undone: %d rebate_paid rows", paid)
	}

	// The stored receipt is read again: its line proves the purchase, the
	// brand is not charged again, and the payout hold the old proof served
	// is kept.
	server.reproveSupersededClaims()
	if got := cxEarnings(t, server, s.cookies)["available_cents"]; got != float64(200) {
		t.Fatalf("after the line proof the rebate is not available: %v", got)
	}
	if paid := fbRebatesPaid(t, server, dealID); paid != 1 {
		t.Fatalf("the brand was charged twice: %d rebate_paid rows", paid)
	}
}

func TestCodex_LegacyVerifiedFullyFreeWaitsForALineProof(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "fully_free", 1000)
	ev := f.accept(t, f.userID, dealID)
	if _, err := f.server.db.Exec(`INSERT INTO swap_rebates (user_id, swap_event_id, deal_id, amount_cents, status, verified_at)
		VALUES (?, ?, ?, 400, 'verified', NOW() - INTERVAL '31 days')`, f.userID, ev, dealID); err != nil {
		t.Fatal(err)
	}
	receiptID := f.receipt(t, "", todayUTC())
	cxLegacyClaim(t, f.server, receiptID, ev, dealID, f.userID, f.line(t, receiptID, "OATLY OAT MILK", 400))

	cxRerunDeployMigrations(t, f.server)
	if got := cxEarnings(t, f.server, f.cookies)["available_cents"]; got != float64(0) {
		t.Fatalf("a verified fully_free rebate with no proving line is available: %v cents", got)
	}
	f.server.reproveSupersededClaims()
	if got := cxEarnings(t, f.server, f.cookies)["available_cents"]; got != float64(400) {
		t.Fatalf("after the line proof the rebate is not available: %v", got)
	}
}

// =============================================================================
// 2. One purchase pays once per household: a housemate who leaves and claims
// first does not open it to the household again, and a purchase whose date,
// total or household cannot be told is withheld.
// =============================================================================

func TestCodex_DepartedHousemateClaimingFirstStillPaysOnce(t *testing.T) {
	server := newTestServer(t)
	enhanced := fbStubScan(server)
	dealID, sh := fbTwoShoppers(t, server, "leftfirst@cx.com")
	fbHousehold(t, server, sh[0].id, sh[1].id)
	fbAcceptAll(t, server, dealID, sh)
	// The household shopped and cleared the list: one trip holds both.
	if rr := doRequest(server.handleListClear, "POST", "/api/list/clear?all=true", nil, sh[0].cookies); rr.Code != 200 {
		t.Fatalf("clear: %d %s", rr.Code, rr.Body.String())
	}
	if rr := doRequest(server.handleLeaveHousehold, "POST", "/api/settings/leave-household", nil, sh[1].cookies); rr.Code != 200 {
		t.Fatalf("leave: %d %s", rr.Code, rr.Body.String())
	}
	if out := fbScan(server, sh[1].cookies, "left-first-photo", 0); out["_code"] != float64(201) {
		t.Fatalf("scan after leaving = %v", out)
	}
	r1 := <-enhanced
	fbPaperReceipt(t, server, r1)
	if n := server.verifySwapPurchases(sh[1].id, r1); n != 1 {
		t.Fatalf("the housemate's own acceptance verified %d, want 1", n)
	}
	if out := fbScan(server, sh[0].cookies, "household-photo", 0); out["_code"] != float64(201) {
		t.Fatalf("household scan = %v", out)
	}
	r2 := <-enhanced
	fbPaperReceipt(t, server, r2)
	if n := server.verifySwapPurchases(sh[0].id, r2); n != 0 {
		t.Fatalf("the household claimed its purchase again after the leaver claimed it (%d)", n)
	}
	if paid := fbRebatesPaid(t, server, dealID); paid != 1 {
		t.Fatalf("one purchase paid %d rebates", paid)
	}
}

func TestCodex_ReceiptWithoutATotalIsWithheld(t *testing.T) {
	server := newTestServer(t)
	enhanced := fbStubScan(server)
	dealID, sh := fbTwoShoppers(t, server, "nototal@cx.com")
	fbHousehold(t, server, sh[0].id, sh[1].id)
	fbAcceptAll(t, server, dealID, sh)
	if out := fbScan(server, sh[0].cookies, "with-total", 0); out["_code"] != float64(201) {
		t.Fatalf("scan 1 = %v", out)
	}
	r1 := <-enhanced
	fbPaperReceipt(t, server, r1)
	if n := server.verifySwapPurchases(sh[0].id, r1); n != 1 {
		t.Fatalf("first photo verified %d, want 1", n)
	}
	if out := fbScan(server, sh[1].cookies, "total-unread", 0); out["_code"] != float64(201) {
		t.Fatalf("scan 2 = %v", out)
	}
	r2 := <-enhanced
	fbPaperReceipt(t, server, r2)
	server.db.Exec("UPDATE receipts SET total_cents = 0 WHERE id = ?", r2) // the total was not read
	if n := server.verifySwapPurchases(sh[1].id, r2); n != 0 {
		t.Fatalf("a receipt whose total was not read verified %d", n)
	}
	if paid := fbRebatesPaid(t, server, dealID); paid != 1 {
		t.Fatalf("one purchase paid %d rebates", paid)
	}
}

func TestCodex_PurchaseOnAReceiptWithNoHouseholdIsNotClaimedAgain(t *testing.T) {
	server := newTestServer(t)
	enhanced := fbStubScan(server)
	dealID, sh := fbTwoShoppers(t, server, "nullhh@cx.com")
	fbHousehold(t, server, sh[0].id, sh[1].id)
	fbAcceptAll(t, server, dealID, sh)
	// Before the deploy a housemate's receipt (saved with no household)
	// proved and paid this purchase.
	r1, line := cxLegacyReceipt(t, server, sh[0].id, "legacy-null-household")
	cxLegacyClaim(t, server, r1, mlEventID(t, server, dealID, sh[0].id), dealID, sh[0].id, line)
	server.db.Exec("UPDATE swap_rebates SET status = 'paid' WHERE swap_event_id = ?", mlEventID(t, server, dealID, sh[0].id))
	if out := fbScan(server, sh[1].cookies, "rephoto-of-legacy", 0); out["_code"] != float64(201) {
		t.Fatalf("scan = %v", out)
	}
	r2 := <-enhanced
	fbPaperReceipt(t, server, r2)
	if n := server.verifySwapPurchases(sh[1].id, r2); n != 0 {
		t.Fatalf("a purchase already claimed on a receipt with no household verified %d more", n)
	}
}

// =============================================================================
// 3. A receipt proves only acceptances of the household it was sent in.
// =============================================================================

func TestCodex_OldReceiptConfirmedAfterJoiningProvesNoNewHousemate(t *testing.T) {
	server := newTestServer(t)
	enhanced := fbStubScan(server)
	dealID, sh := fbTwoShoppers(t, server, "joinlater@cx.com")
	scanner, mate := sh[0], sh[1]
	fbHousehold(t, server, scanner.id)
	newHH := fbHousehold(t, server, mate.id)
	if code, body := reb10Accept(server, dealID, mate); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	ev := mlEventID(t, server, dealID, mate.id)
	// The scanner sends a receipt of their own household's shopping.
	if out := fbScan(server, scanner.cookies, "old-household-receipt", 0); out["_code"] != float64(201) {
		t.Fatalf("scan = %v", out)
	}
	r := <-enhanced
	fbPaperReceipt(t, server, r)
	server.verifySwapPurchases(scanner.id, r)
	// Later they join the mate's household, whose list was cleared.
	server.db.Exec("DELETE FROM household_members WHERE user_id = ?", scanner.id)
	server.db.Exec("UPDATE users SET household_id = ? WHERE id = ?", newHH, scanner.id)
	server.db.Exec("INSERT INTO household_members (household_id, user_id) VALUES (?, ?)", newHH, scanner.id)
	if rr := doRequest(server.handleListClear, "POST", "/api/list/clear?all=true", nil, mate.cookies); rr.Code != 200 {
		t.Fatalf("clear: %d %s", rr.Code, rr.Body.String())
	}
	// Confirming on the old receipt reads it again.
	rr := doRequest(server.handleReceiptRouting, "POST", fmt.Sprintf("/api/receipts/%d/confirm", r),
		map[string]interface{}{"confirmations": []map[string]interface{}{}}, scanner.cookies)
	if rr.Code != 200 {
		t.Fatalf("confirm: %d %s", rr.Code, rr.Body.String())
	}
	if n := mlCount(t, server, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND status = 'verified'", ev); n != 0 {
		t.Fatal("another household's receipt proved the new housemate's acceptance")
	}
	if paid := fbRebatesPaid(t, server, dealID); paid != 0 {
		t.Fatalf("%d rebates paid from another household's receipt", paid)
	}
}

// =============================================================================
// 4. The competitor named on the deal is honored at any length, and a product
// is matched whole, never inside another word.
// =============================================================================

func TestCodex_ShortCompetitorNameNeverPays(t *testing.T) {
	f := newReceiptFixture(t)
	dealID := f.deal(t, "Skippy", "Peanut Butter", "", "sku_swap", 0)
	f.server.db.Exec("UPDATE brand_deals SET competitor_product = 'Jif' WHERE id = ?", dealID)
	ev := f.accept(t, f.userID, dealID)
	tripID, _ := currentTripFor(f.server.db, f.userID)
	receiptID := f.tripReceipt(t, tripID, "", todayUTC())
	lineID := f.line(t, receiptID, "JIF PEANUT BUTTER 16OZ", 349)
	f.server.verifySwapPurchases(f.userID, receiptID)
	if n := f.count(t, "SELECT COUNT(*) FROM receipt_line_items WHERE id = ? AND review_swap_event_id IS NOT NULL", lineID); n != 0 {
		t.Fatal("the competitor's line was offered for review")
	}
	f.confirm(t, receiptID, lineID, true)
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND status = 'verified'", ev); n != 0 {
		t.Fatal("the three-letter competitor paid the swap")
	}
}

func TestCodex_ProductInsideAnotherWordIsNotProof(t *testing.T) {
	f := newReceiptFixture(t)
	ev := f.accept(t, f.userID, f.deal(t, "Acme", "Oat Milk", "", "sku_swap", 0))
	tripID, _ := currentTripFor(f.server.db, f.userID)
	receiptID := f.tripReceipt(t, tripID, "", todayUTC())
	f.line(t, receiptID, "ACME GOAT MILK", 399)
	if n := f.server.verifySwapPurchases(f.userID, receiptID); n != 0 {
		t.Fatalf("goat milk proved oat milk (%d)", n)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND status = 'verified'", ev); n != 0 {
		t.Fatal("goat milk proved oat milk")
	}
}

func TestCodex_WholeProductMatches(t *testing.T) {
	cases := []struct {
		raw, brand, product string
		want                int
	}{
		{"ACME GOAT MILK", "Acme", "Oat Milk", productAbsent},
		{"ACMEGOATMILK", "Acme", "Oat Milk", productAbsent},
		{"ACME OAT MILK", "Acme", "Oat Milk", productPrinted},
		{"ACME OATMILK 64OZ", "Acme", "Oat Milk", productPrinted},
		{"ACMEOATMILK", "Acme", "Oat Milk", productPrinted},
		{"HELLMANN'S LIGHT MAYO", "Hellmanns", "Light Mayo", productPrinted},
	}
	for _, c := range cases {
		if got := productEvidence(c.raw, c.brand, c.product); got != c.want {
			t.Errorf("productEvidence(%q, %q, %q) = %d, want %d", c.raw, c.brand, c.product, got, c.want)
		}
	}
	if confirmedNameNames("Acme Goat Milk", "Acme", "Oat Milk") {
		t.Error("a confirmed Acme Goat Milk names Acme Oat Milk")
	}
	if !confirmedNameNames("Acme Oat Milk", "Acme", "Oat Milk") {
		t.Error("a confirmed Acme Oat Milk does not name itself")
	}
}

// =============================================================================
// 5. A trial is proven by its trial product, and a BOGO by its quantity.
// =============================================================================

func TestCodex_TrialIsProvenByTheTrialProduct(t *testing.T) {
	for _, c := range []struct {
		line string
		want int
	}{
		{"COUNTER CULTURE COLD BREW 32OZ", 0}, // the regular product
		{"COUNTER CULTURE COLD BREW TRIAL 8OZ", 1},
	} {
		t.Run(c.line, func(t *testing.T) {
			f := newReceiptFixture(t)
			dealID := f.deal(t, "Counter Culture", "Cold Brew", "32 oz", "trial", 0)
			f.server.db.Exec("UPDATE brand_deals SET trial_product_name = 'Cold Brew Trial', trial_size = '8 oz' WHERE id = ?", dealID)
			f.accept(t, f.userID, dealID)
			tripID, _ := currentTripFor(f.server.db, f.userID)
			receiptID := f.tripReceipt(t, tripID, "", todayUTC())
			f.line(t, receiptID, c.line, 299)
			if n := f.server.verifySwapPurchases(f.userID, receiptID); n != c.want {
				t.Fatalf("%q verified %d, want %d", c.line, n, c.want)
			}
		})
	}
}

func TestCodex_BOGONeedsItsQuantity(t *testing.T) {
	for _, c := range []struct {
		name  string
		lines []string // raw text, one line each; "2x " prefix sets quantity 2
		want  int
	}{
		{"one unit", []string{"MAGIC SPOON CEREAL 7OZ"}, 0},
		{"two units on one line", []string{"2x MAGIC SPOON CEREAL 7OZ"}, 1},
		{"two units on two lines", []string{"MAGIC SPOON CEREAL 7OZ", "MAGIC SPOON CEREAL 7OZ"}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newReceiptFixture(t)
			dealID := f.deal(t, "Magic Spoon", "Cereal", "7 oz", "bogo", 0)
			f.server.db.Exec("UPDATE brand_deals SET quantity_offered = 2 WHERE id = ?", dealID)
			f.accept(t, f.userID, dealID)
			tripID, _ := currentTripFor(f.server.db, f.userID)
			receiptID := f.tripReceipt(t, tripID, "", todayUTC())
			for _, raw := range c.lines {
				qty := 1
				if strings.HasPrefix(raw, "2x ") {
					raw, qty = strings.TrimPrefix(raw, "2x "), 2
				}
				f.server.db.Exec("UPDATE receipt_line_items SET quantity = ? WHERE id = ?", qty, f.line(t, receiptID, raw, 449))
			}
			if n := f.server.verifySwapPurchases(f.userID, receiptID); n != c.want {
				t.Fatalf("verified %d, want %d", n, c.want)
			}
		})
	}
}

// The second unit a BOGO counted is spent with it: a later read of the
// receipt never proves another acceptance with it.
func TestCodex_BOGOUnitsAreSpentForLaterReads(t *testing.T) {
	f := newReceiptFixture(t)
	bogo := f.deal(t, "Magic Spoon", "Cereal", "7 oz", "bogo", 0)
	f.server.db.Exec("UPDATE brand_deals SET quantity_offered = 2 WHERE id = ?", bogo)
	f.accept(t, f.userID, bogo)
	tripID, _ := currentTripFor(f.server.db, f.userID)
	receiptID := f.tripReceipt(t, tripID, "", todayUTC())
	f.line(t, receiptID, "MAGIC SPOON CEREAL 7OZ", 449)
	f.line(t, receiptID, "MAGIC SPOON CEREAL 7OZ", 449)
	if n := f.server.verifySwapPurchases(f.userID, receiptID); n != 1 {
		t.Fatalf("the BOGO verified %d, want 1", n)
	}
	// Another acceptance of the same product, open when the receipt is read
	// again (a confirm does that).
	other := f.acceptOn(t, f.userID, f.deal(t, "Magic Spoon", "Cereal", "7 oz", "sku_swap", 0), f.item(t, f.userID, "Cereal", true))
	f.server.db.Exec("UPDATE swap_events SET created_at = NOW() - INTERVAL '1 hour' WHERE id = ?", other)
	if _, err := f.server.db.Exec(`INSERT INTO trip_swaps (trip_id, swap_event_id, deal_id, rebate_user_id, offer_brand, offer_product, offer_size, accepted_at, deadline)
		SELECT ?, se.id, se.deal_id, se.user_id, 'Magic Spoon', 'Cereal', '7 oz', se.created_at, NOW() + INTERVAL '7 days' FROM swap_events se WHERE se.id = ?`,
		tripID, other); err != nil {
		t.Fatal(err)
	}
	if n := f.server.verifySwapPurchases(f.userID, receiptID); n != 0 {
		t.Fatalf("the BOGO's second unit proved another acceptance (%d)", n)
	}
}

// =============================================================================
// 6. The deploy's recheck runs once under a lock, is done only when every
// receipt was read, and the holds it may prove stay until then.
// =============================================================================

// cxSupersededLegacyClaim gives the fixture user an acceptance proven before
// the deploy (a legacy claim on a receipt with the product's line) and runs
// the deploy migration, which sets the claim aside. Returns the event.
func cxSupersededLegacyClaim(t *testing.T, f receiptFixture) int {
	t.Helper()
	dealID := f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0)
	ev := f.accept(t, f.userID, dealID)
	f.server.db.Exec(`INSERT INTO swap_rebates (user_id, swap_event_id, deal_id, amount_cents, status) VALUES (?, ?, ?, 100, 'pending')`, f.userID, ev, dealID)
	receiptID := f.receipt(t, "", todayUTC())
	cxLegacyClaim(t, f.server, receiptID, ev, dealID, f.userID, f.line(t, receiptID, "OATLY OAT MILK", 400))
	cxRerunDeployMigrations(t, f.server)
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND status = 'superseded'", ev); n != 1 {
		t.Fatal("the legacy claim was not set aside")
	}
	return ev
}

func TestCodex_RecheckRunsOnceUnderALock(t *testing.T) {
	f := newReceiptFixture(t)
	ev := cxSupersededLegacyClaim(t, f)
	// Another instance is running the recheck.
	tx, err := f.server.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", "pr160_reprove_superseded_claims"); err != nil {
		t.Fatal(err)
	}
	f.server.reproveSupersededClaims()
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND status = 'verified'", ev); n != 0 {
		t.Fatal("a second instance read the receipts again while the first held the lock")
	}
	tx.Rollback()
	f.server.reproveSupersededClaims()
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND status = 'verified' AND line_proof = 1", ev); n != 1 {
		t.Fatalf("the recheck did not prove the acceptance (%d)", n)
	}
}

func TestCodex_FailedRecheckIsNotMarkedDone(t *testing.T) {
	f := newReceiptFixture(t)
	ev := cxSupersededLegacyClaim(t, f)
	f.server.moneyIndexesMissing = []string{"idx_swap_claims_one_verified"} // claims cannot be written
	f.server.reproveSupersededClaims()
	if n := f.count(t, "SELECT COUNT(*) FROM data_migrations WHERE name = 'pr160_reprove_superseded_claims'"); n != 0 {
		t.Fatal("a recheck that wrote no claim was marked done")
	}
	f.server.moneyIndexesMissing = nil
	f.server.reproveSupersededClaims()
	if n := f.count(t, "SELECT COUNT(*) FROM swap_claims WHERE swap_event_id = ? AND status = 'verified' AND line_proof = 1", ev); n != 1 {
		t.Fatalf("the retried recheck did not prove the acceptance (%d)", n)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM data_migrations WHERE name = 'pr160_reprove_superseded_claims'"); n != 1 {
		t.Fatal("the recheck that succeeded was not marked done")
	}
}

// A boot whose set-aside failed leaves the recheck to a later boot: it is not
// marked done before the claims it would read again were set aside.
func TestCodex_RecheckWaitsForTheSetAside(t *testing.T) {
	f := newReceiptFixture(t)
	cxSupersededLegacyClaim(t, f)
	f.server.db.Exec("DELETE FROM data_migrations WHERE name = 'pr160_supersede_unsettled_legacy_claims'")
	f.server.reproveSupersededClaims()
	if n := f.count(t, "SELECT COUNT(*) FROM data_migrations WHERE name = 'pr160_reprove_superseded_claims'"); n != 0 {
		t.Fatal("the recheck was marked done before the set-aside ran")
	}
}

func TestCodex_OnTimeLegacyReceiptKeepsTheHoldUntilTheRecheck(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "recheckhold@cx.com", 50000)
	dealID := mlSkuDeal(t, server, brandID, 200, 100000)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, body := reb10Accept(server, dealID, s); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	ev := mlEventID(t, server, dealID, s.id)
	// Proven before the deploy by a receipt that arrived on time, which the
	// brand was never charged for; the hold has since lapsed.
	server.db.Exec("UPDATE swap_events SET created_at = NOW() - INTERVAL '3 hours' WHERE id = ?", ev)
	receiptID, line := cxLegacyReceipt(t, server, s.id, "on-time-legacy")
	server.db.Exec("UPDATE receipts SET arrived_at = NOW() - INTERVAL '2 hours' WHERE id = ?", receiptID)
	cxLegacyClaim(t, server, receiptID, ev, dealID, s.id, line)
	server.db.Exec("UPDATE brand_transactions SET hold_expires_at = NOW() - INTERVAL '1 hour' WHERE swap_event_id = ? AND type = 'rebate_hold'", ev)
	cxRerunDeployMigrations(t, server)

	if n := server.releaseExpiredLedgerHolds(0); n != 0 {
		t.Fatalf("expiry released %d holds an on-time receipt waits to prove", n)
	}
	server.config.BrandFundsRequired = true
	server.db.Exec("UPDATE brand_balance SET balance_cents = 0 WHERE brand_user_id = ?", brandID)
	server.reproveSupersededClaims()
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE swap_event_id = ? AND type = 'rebate_paid'", ev); n != 1 {
		t.Fatal("the recheck's proof was not paid from the hold")
	}
	if status := mlCount(t, server, "SELECT COUNT(*) FROM swap_rebates WHERE swap_event_id = ? AND status = 'ended'", ev); status != 0 {
		t.Fatal("the rebate ended because expiry took its hold first")
	}
}

// =============================================================================
// 7. Locks are taken household users first, then list items, images in
// sorted order; a receipt that cannot be stored checks nothing off.
// =============================================================================

// cxItemLockedBeforeUsers starts run while blocker holds userID's users row
// and reports whether run locked itemID while waiting for that row: the
// order that deadlocks against a clear.
func cxItemLockedBeforeUsers(t *testing.T, server *Server, userID string, itemID int, run func()) bool {
	t.Helper()
	blocker, err := server.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := blocker.Exec("SELECT id FROM users WHERE id = ? FOR UPDATE", userID); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); run() }()
	time.Sleep(400 * time.Millisecond)
	probe, err := server.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	_, lockErr := probe.Exec("SELECT id FROM list_items WHERE id = ? FOR UPDATE NOWAIT", itemID)
	probe.Rollback()
	blocker.Rollback()
	<-done
	return lockErr != nil
}

func TestCodex_SwipeDeleteLocksUsersBeforeTheItem(t *testing.T) {
	f := newReceiptFixture(t)
	itemID := f.item(t, f.userID, "Oat Milk", false)
	f.acceptOn(t, f.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0), itemID)
	var code int
	if cxItemLockedBeforeUsers(t, f.server, f.userID, itemID, func() {
		code = doRequest(f.server.handleList, "DELETE", fmt.Sprintf("/api/list/%d", itemID), nil, f.cookies).Code
	}) {
		t.Fatal("swipe delete held the item while it waited for the users row")
	}
	if code != 200 {
		t.Fatalf("swipe delete = %d", code)
	}
}

func TestCodex_ClearLocksHousemateBeforeTheItems(t *testing.T) {
	f := newReceiptFixture(t)
	mate := f.withUser(t)
	f.household(t, f.userID, mate.userID)
	itemID := f.item(t, mate.userID, "Oat Milk", true)
	f.acceptOn(t, mate.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0), itemID)
	var code int
	// The housemate's own clear holds their row.
	if cxItemLockedBeforeUsers(t, f.server, mate.userID, itemID, func() {
		code = doRequest(f.server.handleListClear, "POST", "/api/list/clear", nil, f.cookies).Code
	}) {
		t.Fatal("clear held the items while it waited for a housemate's row")
	}
	if code != 200 {
		t.Fatalf("clear = %d", code)
	}
}

// cxExecRecorder records the arguments of every Exec it passes on.
type cxExecRecorder struct {
	dbExecer
	execs [][]interface{}
}

func (r *cxExecRecorder) Exec(q string, args ...interface{}) (sql.Result, error) {
	r.execs = append(r.execs, args)
	return r.dbExecer.Exec(q, args...)
}

func TestCodex_ReceiptImagesAreClaimedInSortedOrder(t *testing.T) {
	f := newReceiptFixture(t)
	tx, err := f.server.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	rec := &cxExecRecorder{dbExecer: tx}
	if ok, err := claimReceiptImages(rec, 1, []string{"u:" + f.userID, "h:7"}, []string{"ffff", "aaaa", "cccc"}); err != nil || !ok {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	var got []string
	for _, a := range rec.execs {
		got = append(got, fmt.Sprint(a[0], "/", a[1]))
	}
	if !sort.StringsAreSorted(got) {
		t.Fatalf("images claimed in the order %v: two uploads sharing images can deadlock", got)
	}
}

func TestCodex_ReceiptStorageFailureChecksNothingOff(t *testing.T) {
	f := newReceiptFixture(t)
	stubReceiptScan(f)
	itemID := f.item(t, f.userID, "Bananas", false)
	f.server.parseReceipt = func(string, []string, []ListItem) ([]string, error) { return []string{"Bananas"}, nil }
	for _, q := range []string{
		`CREATE FUNCTION cx_refuse_receipt() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'storage down'; END $$ LANGUAGE plpgsql`,
		`CREATE TRIGGER cx_refuse_receipt BEFORE INSERT ON receipts FOR EACH ROW EXECUTE FUNCTION cx_refuse_receipt()`,
	} {
		if _, err := f.server.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	out := scanTripReceipt(f, "storage-fails", 0)
	if out["_code"] == float64(201) || out["_code"] == float64(200) {
		t.Fatalf("a receipt that was not stored answered %v", out)
	}
	if n := f.count(t, "SELECT checked FROM list_items WHERE id = ?", itemID); n != 0 {
		t.Fatal("a receipt that was not stored checked items off")
	}
}

// The account purge keeps a claimed receipt but empties its total; the
// purchase it proved still pays no housemate again (matched on its date).
func TestCodex_ClaimedReceiptWithoutItsTotalStillBlocksTheSamePurchase(t *testing.T) {
	server := newTestServer(t)
	enhanced := fbStubScan(server)
	dealID, sh := fbTwoShoppers(t, server, "purgedtotal@cx.com")
	fbHousehold(t, server, sh[0].id, sh[1].id)
	fbAcceptAll(t, server, dealID, sh)
	if out := fbScan(server, sh[0].cookies, "kept-receipt", 0); out["_code"] != float64(201) {
		t.Fatalf("scan 1 = %v", out)
	}
	r1 := <-enhanced
	fbPaperReceipt(t, server, r1)
	if n := server.verifySwapPurchases(sh[0].id, r1); n != 1 {
		t.Fatalf("first photo verified %d, want 1", n)
	}
	server.db.Exec("UPDATE receipts SET total_cents = 0 WHERE id = ?", r1) // what the account purge leaves
	if out := fbScan(server, sh[1].cookies, "rephoto-after-purge", 0); out["_code"] != float64(201) {
		t.Fatalf("scan 2 = %v", out)
	}
	r2 := <-enhanced
	fbPaperReceipt(t, server, r2)
	if n := server.verifySwapPurchases(sh[1].id, r2); n != 0 {
		t.Fatalf("a purchase on a receipt whose total is gone verified %d more", n)
	}
}

// The account purge clears what this PR stores about the account (trip
// snapshots of its swaps, the trips it saved, list-photo captures, the
// fingerprints of receipts that go) and keeps a trip a housemate's swap
// rests on.
func TestCodex_AccountPurgeClearsTripsAndCaptures(t *testing.T) {
	f := newReceiptFixture(t)
	mate := f.withUser(t)
	f.household(t, f.userID, mate.userID)
	mine := f.acceptOn(t, f.userID, f.deal(t, "Oatly", "Oat Milk", "", "sku_swap", 0), f.item(t, f.userID, "Oat Milk", true))
	theirs := f.acceptOn(t, mate.userID, f.deal(t, "Hellmanns", "Light Mayo", "", "sku_swap", 0), f.item(t, mate.userID, "Mayo", true))
	clear := func() {
		if rr := doRequest(f.server.handleListClear, "POST", "/api/list/clear", nil, f.cookies); rr.Code != 200 {
			t.Fatalf("clear: %d %s", rr.Code, rr.Body.String())
		}
	}
	clear() // one trip holds both swaps
	shared := f.count(t, "SELECT trip_id FROM trip_swaps WHERE swap_event_id = ?", theirs)
	solo := f.acceptOn(t, f.userID, f.deal(t, "Siete", "Chips", "", "sku_swap", 0), f.item(t, f.userID, "Chips", true))
	clear() // a trip of only their own swap
	soloTrip := f.count(t, "SELECT trip_id FROM trip_swaps WHERE swap_event_id = ?", solo)
	if ok, err := claimPhotoCapture(f.server.db, f.userID, "a-list-photo"); err != nil || !ok {
		t.Fatalf("capture = %v, %v", ok, err)
	}
	receiptID := f.tripReceipt(t, soloTrip, "", todayUTC())
	if _, err := claimReceiptImages(f.server.db, receiptID, receiptImageOwnerKeys(f.userID, 0), []string{"a-photo"}); err != nil {
		t.Fatal(err)
	}

	adDeleteNow(t, f.server, f.userID)
	f.server.db.Exec("UPDATE account_deletions SET purge_after = NOW() WHERE user_id = ?", f.userID)
	if n := f.server.purgeDueAccounts(); n != 1 {
		t.Fatalf("purged %d accounts, want 1", n)
	}
	for _, c := range []struct {
		what  string
		query string
		arg   interface{}
		want  int
	}{
		{"their swaps' trip snapshots", "SELECT COUNT(*) FROM trip_swaps WHERE swap_event_id IN (?, " + fmt.Sprint(solo) + ")", mine, 0},
		{"the housemate's trip snapshot", "SELECT COUNT(*) FROM trip_swaps WHERE swap_event_id = ?", theirs, 1},
		{"the trip the housemate's swap rests on", "SELECT COUNT(*) FROM trips WHERE id = ?", shared, 1},
		{"the trip of only their swap", "SELECT COUNT(*) FROM trips WHERE id = ?", soloTrip, 0},
		{"their list-photo captures", "SELECT COUNT(*) FROM photo_captures WHERE user_id = ?", f.userID, 0},
		{"the photo fingerprints of their deleted receipt", "SELECT COUNT(*) FROM receipt_images WHERE receipt_id = ?", receiptID, 0},
	} {
		if n := f.count(t, c.query, c.arg); n != c.want {
			t.Errorf("%s: %d rows, want %d", c.what, n, c.want)
		}
	}
}

// =============================================================================
// 8. The shopper who sent a receipt answers its questions: Home counts every
// line waiting on their OK, a housemate's swap included, and says while a
// receipt they sent is still being read.
// =============================================================================

func TestCodex_EarningsCountsReviewsForTheReceiptOwner(t *testing.T) {
	server := newTestServer(t)
	enhanced := fbStubScan(server)
	dealID, sh := fbTwoShoppers(t, server, "receiptowner@cx.com")
	scanner, owner := sh[0], sh[1]
	fbHousehold(t, server, scanner.id, owner.id)
	fbAcceptAll(t, server, dealID, sh[1:])
	if out := fbScan(server, scanner.cookies, "housemate-swap-review", 0); out["_code"] != float64(201) {
		t.Fatalf("scan = %v", out)
	}
	r := <-enhanced
	fbLine(t, server, r, "ACME ORG MLK", 399) // abbreviated: review, for the housemate's swap
	server.verifySwapPurchases(scanner.id, r)
	ev := mlEventID(t, server, dealID, owner.id)
	if n := mlCount(t, server, "SELECT COUNT(*) FROM receipt_line_items WHERE receipt_id = ? AND review_swap_event_id = ?", r, ev); n != 1 {
		t.Fatal("the line was not flagged for the housemate's swap")
	}
	out := cxEarnings(t, server, scanner.cookies)
	if out["needs_ok_count"] != float64(1) || out["needs_ok_receipt_id"] != float64(r) {
		t.Fatalf("the shopper who sent the receipt: needs_ok_count %v receipt %v, want 1 and %d", out["needs_ok_count"], out["needs_ok_receipt_id"], r)
	}
	// Once the swap is proven another way, nothing waits on that line.
	if _, err := server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at, line_proof)
		VALUES (?, ?, ?, ?, 'verified', NOW(), 1)`, r, ev, dealID, owner.id); err != nil {
		t.Fatal(err)
	}
	if out := cxEarnings(t, server, scanner.cookies); out["needs_ok_count"] != float64(0) || out["needs_ok_receipt_id"] != nil {
		t.Fatalf("a proven swap still waits for an OK: count %v receipt %v", out["needs_ok_count"], out["needs_ok_receipt_id"])
	}
}

func TestCodex_EarningsSaysWhileAReceiptIsBeingRead(t *testing.T) {
	f := newReceiptFixture(t)
	if out := cxEarnings(t, f.server, f.cookies); out["receipts_reading"] != false {
		t.Fatalf("receipts_reading = %v before any receipt, want false", out["receipts_reading"])
	}
	upload := f.server.beginReceiptUpload(f.userID)
	if out := cxEarnings(t, f.server, f.cookies); out["receipts_reading"] != true {
		t.Fatalf("receipts_reading = %v while a receipt is read, want true", out["receipts_reading"])
	}
	f.server.endReceiptUpload(upload)
	if out := cxEarnings(t, f.server, f.cookies); out["receipts_reading"] != false {
		t.Fatalf("receipts_reading = %v after the read, want false", out["receipts_reading"])
	}
}
