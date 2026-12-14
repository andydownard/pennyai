package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Y14 (PANEL-C, owner decisions 7, 8 and 9 of 2026-12-05).
//
// A0: a receipt scan that writes a verified claim for a fully_free swap runs
// the fully_free verification for that shopper's pending rebate in the same
// job. A: a late receipt refused for lack of budget marks the rebate 'ended'.
// B: no budget below spent + reserved, on the brand and admin deal PUTs.
// C: the fully_free accept tells the shopper about the 24-hour window.

const (
	y14Caption    = "This swap ended before your receipt came in, so there's no rebate this time. Next time, snap your receipt within 24 hours of accepting the swap."
	y14AcceptLine = "Nice swap! Snap your receipt within 24 hours to get your rebate."
)

// y14Receipt stores a scanned receipt owned by userID whose one confident line
// names product at priceCents, with no swap claim yet: what the enhanced
// receipt pass leaves before verifySwapPurchases runs.
func y14Receipt(t *testing.T, server *Server, userID, product string, priceCents int) int {
	t.Helper()
	var receiptID int
	if err := server.db.QueryRow(
		// Dated today with a total: a receipt proves a swap only when its
		// purchase date is inside the deal window and it names its purchase
		// (PR 160). Brand and product are printed.
		"INSERT INTO receipts (user_id, image_hash, transaction_date, total_cents) VALUES (?, ?, ?, ?) RETURNING id",
		userID, fmt.Sprintf("y14-%s-%d-%d", userID, priceCents, time.Now().UnixNano()), time.Now().UTC().Format("2006-01-02"),
		1000+atomic.AddInt64(&fixtureReceiptTotal, 1),
	).Scan(&receiptID); err != nil {
		t.Fatalf("insert receipt: %v", err)
	}
	if _, err := server.db.Exec(
		`INSERT INTO receipt_line_items (receipt_id, raw_text, price_cents, matched_name, confidence)
		 VALUES (?, ?, ?, ?, 'high')`, receiptID, product, priceCents, product,
	); err != nil {
		t.Fatalf("insert line: %v", err)
	}
	return receiptID
}

type y14Rebate struct {
	status             string
	amount, verified   int
	reserved           int
	reservedUntilLater bool
}

func y14LoadRebate(t *testing.T, server *Server, id int) y14Rebate {
	t.Helper()
	var r y14Rebate
	if err := server.db.QueryRow(
		`SELECT status, amount_cents, verified_amount_cents, reserved_cents,
		        COALESCE(reserved_until > NOW(), false)
		 FROM swap_rebates WHERE id = ?`, id,
	).Scan(&r.status, &r.amount, &r.verified, &r.reserved, &r.reservedUntilLater); err != nil {
		t.Fatalf("load rebate %d: %v", id, err)
	}
	return r
}

// y14AcceptedRebate accepts a fully_free deal for one new shopper and returns
// the shopper and the rebate id.
func y14AcceptedRebate(t *testing.T, server *Server, dealID int) (reb10Shopper, int) {
	t.Helper()
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, body := reb10Accept(server, dealID, s); code != http.StatusCreated {
		t.Fatalf("accept: %d %v", code, body)
	}
	return s, reb10RebateID(t, server, dealID, s.id)
}

func y14AssertInvariant(t *testing.T, server *Server, dealID int) {
	t.Helper()
	if held, m := reb10HeldSum(t, server, dealID), reb10Deal(t, server, dealID); held != m.reserved {
		t.Errorf("rebate rows hold %d, deal says %d reserved", held, m.reserved)
	}
}

// sendGridCounter points SendGrid at a local stub and counts what reaches it.
func y14SendGridCounter(t *testing.T, server *Server) func() int {
	t.Helper()
	server.config.SendGridAPIKey = "SG.test-key"
	calls, mu := sendGridStub(t, http.StatusAccepted, 0)
	return func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(*calls)
	}
}

// ---------------------------------------------------------------------------
// A0: the scan job verifies the shopper's fully_free rebate
// ---------------------------------------------------------------------------

func TestY14_A0_ScanVerifiesFullyFreeRebate(t *testing.T) {
	server := newTestServer(t)
	sent := y14SendGridCounter(t, server)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 1300)
	s, rebateID := y14AcceptedRebate(t, server, dealID)
	receiptID := y14Receipt(t, server, s.id, "Acme Organic Milk", 450)

	if n := server.verifySwapPurchases(s.id, receiptID); n != 1 {
		t.Fatalf("verifySwapPurchases wrote %d claims, want 1", n)
	}
	r := y14LoadRebate(t, server, rebateID)
	if r.status != "verified" || r.amount != 450 || r.verified != 450 || r.reserved != 0 {
		t.Fatalf("rebate after scan: %+v, want verified 450 with no hold", r)
	}
	if m := reb10Deal(t, server, dealID); m.spent != 600 || m.reserved != 0 {
		t.Errorf("deal money: spent %d reserved %d, want 600 (450 + 150 fee) and 0", m.spent, m.reserved)
	}
	y14AssertInvariant(t, server, dealID)

	// Verifying never sends money: the rebate is payable only through the
	// admin payout rules, after the 30-day hold. Nothing is issued, nothing
	// is listed as payable yet, and no message goes out.
	var payable, issued int
	server.db.QueryRow("SELECT COUNT(*) FROM swap_rebates sr WHERE sr.id = ? AND "+payableRebateSQL, rebateID, rebateHoldCutoff()).Scan(&payable)
	server.db.QueryRow("SELECT COUNT(*) FROM swap_rebates WHERE status IN ('issued','paid')").Scan(&issued)
	if payable != 0 || issued != 0 {
		t.Errorf("after verification: %d payable now, %d issued; want 0 and 0 (REB-9 hold)", payable, issued)
	}
	if n := sent(); n != 0 {
		t.Errorf("verification sent %d emails, want 0", n)
	}
	// After the hold it is payable through the admin rules.
	server.db.Exec("UPDATE swap_rebates SET verified_at = ? WHERE id = ?",
		time.Now().UTC().Add(-31*24*time.Hour).Format("2006-01-02 15:04:05"), rebateID)
	server.db.QueryRow("SELECT COUNT(*) FROM swap_rebates sr WHERE sr.id = ? AND "+payableRebateSQL, rebateID, rebateHoldCutoff()).Scan(&payable)
	if payable != 1 {
		t.Errorf("after the hold: payable %d, want 1", payable)
	}
}

// A receipt whose purchase date could not be read proves nothing, and no
// line goes to the shopper's review: no yes could prove it (ChatGPT re-check
// item 2). The shopper sends a clearer photo.
func TestY14_A0_DatelessReceiptProvesNothing(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 1200)
	s, rebateID := y14AcceptedRebate(t, server, dealID)
	receiptID := y14Receipt(t, server, s.id, "Acme Organic Milk", 450)
	server.db.Exec("UPDATE receipts SET transaction_date = '' WHERE id = ?", receiptID)
	server.db.Exec("UPDATE receipt_line_items SET matched_name = '', confidence = 'low' WHERE receipt_id = ?", receiptID)
	before := reb10Deal(t, server, dealID) // the accept fee is already charged (PR 161)

	if n := server.verifySwapPurchases(s.id, receiptID); n != 0 {
		t.Fatalf("a dateless receipt wrote %d claims, want 0", n)
	}
	var flagged int
	server.db.QueryRow("SELECT COUNT(*) FROM receipt_line_items WHERE receipt_id = ? AND review_swap_event_id IS NOT NULL", receiptID).Scan(&flagged)
	if flagged != 0 {
		t.Fatalf("lines flagged for review: %d, want 0", flagged)
	}
	if r := y14LoadRebate(t, server, rebateID); r.status != "pending_purchase" {
		t.Fatalf("rebate %+v, want pending_purchase", r)
	}
	if m := reb10Deal(t, server, dealID); m.spent != before.spent {
		t.Errorf("spent %d -> %d, want no rebate debited", before.spent, m.spent)
	}
}

// The amount is the server's receipt line price, capped at max_rebate_cents.
func TestY14_A0_AmountCappedAtMaxRebate(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 1300)
	s, rebateID := y14AcceptedRebate(t, server, dealID)
	server.verifySwapPurchases(s.id, y14Receipt(t, server, s.id, "Acme Organic Milk", 899))
	if r := y14LoadRebate(t, server, rebateID); r.status != "verified" || r.amount != 500 {
		t.Fatalf("rebate: %+v, want verified 500 (capped)", r)
	}
	if m := reb10Deal(t, server, dealID); m.spent != 650 {
		t.Errorf("spent %d, want 650", m.spent)
	}
}

// Running the job again, or on a second receipt, debits nothing more; a later
// POST /api/receipt/verify is a 409.
func TestY14_A0_Idempotent(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 5000)
	s, rebateID := y14AcceptedRebate(t, server, dealID)
	receiptID := y14Receipt(t, server, s.id, "Acme Organic Milk", 450)
	server.verifySwapPurchases(s.id, receiptID)
	before := reb10Deal(t, server, dealID)
	if before.spent != 600 {
		t.Fatalf("first run: spent %d, want 600", before.spent)
	}
	for i := 0; i < 3; i++ {
		server.verifySwapPurchases(s.id, receiptID)
	}
	server.verifySwapPurchases(s.id, y14Receipt(t, server, s.id, "Acme Organic Milk", 300))
	if code, body := reb10Verify(server, rebateID, s); code != http.StatusConflict {
		t.Errorf("POST verify after the job: %d %v, want 409", code, body)
	}
	if m := reb10Deal(t, server, dealID); m != before {
		t.Errorf("deal money moved on replay: %+v -> %+v", before, m)
	}
	if r := y14LoadRebate(t, server, rebateID); r.status != "verified" || r.amount != 450 {
		t.Errorf("rebate after replays: %+v", r)
	}
}

// The job and POST /api/receipt/verify racing on one rebate debit once.
func TestY14_A0_ConcurrentWithPostVerify(t *testing.T) {
	for round := 0; round < 4; round++ {
		server := newTestServer(t)
		dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 5000)
		s, rebateID := y14AcceptedRebate(t, server, dealID)
		receiptID := y14Receipt(t, server, s.id, "Acme Organic Milk", 450)
		// One proof already exists, so the POSTs can win too.
		seedVerifiedReceiptClaim(t, server, s.id, rebateID, 450)

		codes := make([]int, 4)
		hammer(t, 4, func(i int) {
			if i == 0 {
				server.verifySwapPurchases(s.id, receiptID)
				return
			}
			codes[i], _ = reb10Verify(server, rebateID, s)
		})
		ok := 0
		for _, c := range codes[1:] {
			switch c {
			case http.StatusOK:
				ok++
			case http.StatusConflict:
			default:
				t.Errorf("round %d: POST verify %d, want 200 or 409", round, c)
			}
		}
		if ok > 1 {
			t.Errorf("round %d: %d POSTs verified", round, ok)
		}
		if r := y14LoadRebate(t, server, rebateID); r.status != "verified" || r.amount != 450 {
			t.Errorf("round %d: rebate %+v, want verified 450", round, r)
		}
		if m := reb10Deal(t, server, dealID); m.spent != 600 || m.reserved != 0 {
			t.Errorf("round %d: spent %d reserved %d, want 600 and 0 (debited once)", round, m.spent, m.reserved)
		}
		y14AssertInvariant(t, server, dealID)
	}
}

// The job verifies only the receipt owner's own rebates: another shopper's
// receipt naming the same product, or a receipt passed with the wrong owner,
// leaves the rebate alone.
func TestY14_A0_CrossUser(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 5000)
	shoppers := reb10Shoppers(t, server, dealID, 2)
	a, b := shoppers[0], shoppers[1]
	if code, body := reb10Accept(server, dealID, a); code != http.StatusCreated {
		t.Fatalf("accept: %d %v", code, body)
	}
	rebateA := reb10RebateID(t, server, dealID, a.id)

	// B's own receipt: B has no accepted swap, so nothing happens for A.
	server.verifySwapPurchases(b.id, y14Receipt(t, server, b.id, "Acme Organic Milk", 450))
	// A's receipt run as B: B does not own it.
	server.verifySwapPurchases(b.id, y14Receipt(t, server, a.id, "Acme Organic Milk", 450))

	if r := y14LoadRebate(t, server, rebateA); r.status != "pending_purchase" || r.reserved != 500 {
		t.Fatalf("A's rebate after B's scans: %+v, want pending_purchase holding 500", r)
	}
	if m := reb10Deal(t, server, dealID); m.spent != 150 || m.reserved != 500 {
		t.Errorf("deal money: spent %d reserved %d, want 150 and 500", m.spent, m.reserved)
	}
	var claims int
	server.db.QueryRow("SELECT COUNT(*) FROM swap_claims").Scan(&claims)
	if claims != 0 {
		t.Errorf("claims written: %d, want 0", claims)
	}
}

// A sku_swap claim written by the job touches no rebate and no budget.
func TestY14_A0_NonFullyFreeClaimUntouched(t *testing.T) {
	f := reb1Setup(t)
	seedSwapOffer(t, f.server, "user-1", f.dealID, 1)
	if code, body := reb1Accept(f.server, f.dealID, 1, f.cookies); code != http.StatusCreated {
		t.Fatalf("accept: %d %s", code, body)
	}
	// The printed line names brand, product and pack size (PR 160).
	var brand, product, size string
	f.server.db.QueryRow("SELECT offer_brand, offer_product, offer_size FROM brand_deals WHERE id = ?", f.dealID).Scan(&brand, &product, &size)
	spent := reb1BudgetSpent(t, f.server, f.dealID)
	if n := f.server.verifySwapPurchases("user-1", y14Receipt(t, f.server, "user-1", brand+" "+product+" "+size, 400)); n != 1 {
		t.Fatalf("claims: %d, want 1", n)
	}
	var status string
	f.server.db.QueryRow("SELECT status FROM swap_rebates WHERE user_id = 'user-1'").Scan(&status)
	if status != "pending" {
		t.Errorf("sku rebate status %q, want pending", status)
	}
	if got := reb1BudgetSpent(t, f.server, f.dealID); got != spent {
		t.Errorf("spent %d -> %d", spent, got)
	}
}

// ---------------------------------------------------------------------------
// A: 'ended'
// ---------------------------------------------------------------------------

// y14LateRefused sets up a rebate whose hold expired (not yet swept) on a deal
// whose free budget others have spent, so its late verification is refused.
func y14LateRefused(t *testing.T, server *Server) (int, reb10Shopper, int) {
	t.Helper()
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 1300)
	s, rebateID := y14AcceptedRebate(t, server, dealID)
	reb10Expire(t, server, rebateID)
	// Others' paid swaps: 900 of the 1300 is spent: 400 free, short of the 500 rebate.
	server.db.Exec("UPDATE brand_deals SET budget_spent_cents = 900 WHERE id = ?", dealID)
	return dealID, s, rebateID
}

// A1 (HTTP): ended, no hold, spent unchanged, reserved down by exactly the
// stale hold, invariant kept.
func TestY14_A1_LateRefusalEndsRebate(t *testing.T) {
	server := newTestServer(t)
	dealID, s, rebateID := y14LateRefused(t, server)
	seedVerifiedReceiptClaim(t, server, s.id, rebateID, 500)
	before := reb10Deal(t, server, dealID)
	if before.reserved != 500 {
		t.Fatalf("stale hold not counted: %+v", before)
	}
	code, body := reb10Verify(server, rebateID, s)
	if code != http.StatusBadRequest || body["error"] != "Deal budget exhausted — rebate cannot be verified" {
		t.Fatalf("late verify: %d %v, want 400 with the existing error", code, body)
	}
	r := y14LoadRebate(t, server, rebateID)
	if r.status != "ended" || r.reserved != 0 {
		t.Fatalf("rebate: %+v, want ended with no hold", r)
	}
	m := reb10Deal(t, server, dealID)
	if m.spent != 900 || m.reserved != 0 {
		t.Errorf("deal money: spent %d reserved %d, want 900 (unchanged) and 0 (stale 500 released)", m.spent, m.reserved)
	}
	y14AssertInvariant(t, server, dealID)
	var released *string
	server.db.QueryRow("SELECT reservation_released_at::text FROM swap_rebates WHERE id = ?", rebateID).Scan(&released)
	if released == nil {
		t.Error("released stale hold has no reservation_released_at")
	}
}

// A1 (job): the scan's own verification ends the rebate the same way, and
// money another shopper holds is untouched.
func TestY14_A1_JobEndsRebateHeldByAnother(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 800)
	shoppers := reb10Shoppers(t, server, dealID, 2)
	if code, body := reb10Accept(server, dealID, shoppers[0]); code != 201 {
		t.Fatalf("accept 1: %d %v", code, body)
	}
	late := reb10RebateID(t, server, dealID, shoppers[0].id)
	reb10Expire(t, server, late)
	if code, body := reb10Accept(server, dealID, shoppers[1]); code != 201 {
		t.Fatalf("accept 2: %d %v", code, body)
	}
	server.verifySwapPurchases(shoppers[0].id, y14Receipt(t, server, shoppers[0].id, "Acme Organic Milk", 500))
	if r := y14LoadRebate(t, server, late); r.status != "ended" || r.reserved != 0 {
		t.Fatalf("late rebate: %+v, want ended", r)
	}
	if m := reb10Deal(t, server, dealID); m.spent != 300 || m.reserved != 500 {
		t.Errorf("deal money: spent %d reserved %d, want 300 and 500 (the other hold)", m.spent, m.reserved)
	}
	var other int
	server.db.QueryRow("SELECT reserved_cents FROM swap_rebates WHERE user_id = ?", shoppers[1].id).Scan(&other)
	if other != 500 {
		t.Errorf("other shopper's hold %d, want 500", other)
	}
	y14AssertInvariant(t, server, dealID)
}

// A2: a late receipt with free budget is paid (decision 7), through the job.
func TestY14_A2_LateWithFreeBudgetPaidByJob(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 650)
	s, rebateID := y14AcceptedRebate(t, server, dealID)
	reb10Expire(t, server, rebateID)
	server.verifySwapPurchases(s.id, y14Receipt(t, server, s.id, "Acme Organic Milk", 450))
	if r := y14LoadRebate(t, server, rebateID); r.status != "verified" || r.amount != 450 {
		t.Fatalf("late rebate: %+v, want verified 450", r)
	}
	if m := reb10Deal(t, server, dealID); m.spent != 600 || m.reserved != 0 {
		t.Errorf("deal money: spent %d reserved %d, want 600 and 0", m.spent, m.reserved)
	}
}

// A3: an ended rebate cannot be verified again (409, nothing changes), and
// concurrent refusals flip the row and release the hold once.
func TestY14_A3_EndedIsTerminalAndFlipsOnce(t *testing.T) {
	for round := 0; round < 4; round++ {
		server := newTestServer(t)
		dealID, s, rebateID := y14LateRefused(t, server)
		seedVerifiedReceiptClaim(t, server, s.id, rebateID, 500)

		codes := make([]int, 5)
		hammer(t, 5, func(i int) { codes[i], _ = reb10Verify(server, rebateID, s) })
		refused := 0
		for _, c := range codes {
			switch c {
			case http.StatusBadRequest:
				refused++
			case http.StatusConflict:
			default:
				t.Errorf("round %d: concurrent verify %d, want 400 or 409", round, c)
			}
		}
		if refused != 1 {
			t.Errorf("round %d: %d refusals ended the rebate, want exactly 1 (codes %v)", round, refused, codes)
		}
		m := reb10Deal(t, server, dealID)
		if m.spent != 900 || m.reserved != 0 {
			t.Errorf("round %d: spent %d reserved %d, want 900 and 0", round, m.spent, m.reserved)
		}
		y14AssertInvariant(t, server, dealID)
	}

	server := newTestServer(t)
	dealID, s, rebateID := y14LateRefused(t, server)
	seedVerifiedReceiptClaim(t, server, s.id, rebateID, 500)
	reb10Verify(server, rebateID, s)
	before := reb10Deal(t, server, dealID)
	// Budget topped up: still terminal.
	server.db.Exec("UPDATE brand_deals SET total_budget_cents = 100000 WHERE id = ?", dealID)
	if code, body := reb10Verify(server, rebateID, s); code != http.StatusConflict {
		t.Errorf("verify an ended rebate: %d %v, want 409", code, body)
	}
	server.verifySwapPurchases(s.id, y14Receipt(t, server, s.id, "Acme Organic Milk", 500))
	if r := y14LoadRebate(t, server, rebateID); r.status != "ended" {
		t.Errorf("ended rebate became %q", r.status)
	}
	if m := reb10Deal(t, server, dealID); m.spent != before.spent || m.reserved != before.reserved {
		t.Errorf("money moved after ended: %+v -> %+v", before, m)
	}
}

// A4: while the rebate's own hold is live it is never ended. An admin raising
// the rebate after the accept no longer makes the cost exceed the hold: the
// accepted cap (500) is paid from the live hold, with no free budget needed.
func TestY14_A4_NeverEndedWhileHoldLive(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 650)
	s, rebateID := y14AcceptedRebate(t, server, dealID)
	server.db.Exec("UPDATE brand_deals SET max_rebate_cents = 800 WHERE id = ?", dealID)
	server.verifySwapPurchases(s.id, y14Receipt(t, server, s.id, "Acme Organic Milk", 800))
	r := y14LoadRebate(t, server, rebateID)
	if r.status != "verified" || r.verified != 500 || r.reserved != 0 {
		t.Errorf("rebate: %+v, want verified at the accepted 500 from its hold", r)
	}
	var endedLive int
	server.db.QueryRow("SELECT COUNT(*) FROM swap_rebates WHERE status = 'ended' AND reserved_until > NOW()").Scan(&endedLive)
	if endedLive != 0 {
		t.Errorf("%d ended rebates with a live hold", endedLive)
	}
	y14AssertInvariant(t, server, dealID)
}

// A5: 'ended' counts in neither total_cents nor pending_cents (the home
// receipt nudge reads pending_cents), but the row is listed as 'ended'.
func TestY14_A5_EndedLeftOutOfEarnings(t *testing.T) {
	server := newTestServer(t)
	dealID, s, rebateID := y14LateRefused(t, server)
	seedVerifiedReceiptClaim(t, server, s.id, rebateID, 500)

	earnings := func() map[string]interface{} {
		rr := doRequest(server.handleEarnings, "GET", "/api/earnings", nil, s.cookies)
		if rr.Code != http.StatusOK {
			t.Fatalf("earnings: %d %s", rr.Code, rr.Body.String())
		}
		return parseJSON(rr)
	}
	pre := earnings()
	if pre["pending_cents"] != float64(500) || pre["total_cents"] != float64(500) {
		t.Fatalf("before: total %v pending %v, want 500 and 500", pre["total_cents"], pre["pending_cents"])
	}
	reb10Verify(server, rebateID, s)
	if r := y14LoadRebate(t, server, rebateID); r.status != "ended" {
		t.Fatalf("rebate %q, want ended", r.status)
	}
	got := earnings()
	if got["total_cents"] != float64(0) || got["pending_cents"] != float64(0) || got["display_amount"] != "$0.00" {
		t.Errorf("after: total %v pending %v display %v, want 0, 0, $0.00", got["total_cents"], got["pending_cents"], got["display_amount"])
	}
	txs, _ := got["transactions"].([]interface{})
	if len(txs) != 1 || txs[0].(map[string]interface{})["status"] != "ended" {
		t.Errorf("transactions: %v, want the one row with status ended", txs)
	}
	_ = dealID

	// Lifetime savings (milestones) leave it out too.
	var total int
	server.db.QueryRow(`SELECT COALESCE(SUM(amount_cents), 0) FROM swap_rebates WHERE user_id = ? AND `+rebateCountsTowardSavingsSQL, s.id).Scan(&total)
	if total != 0 {
		t.Errorf("savings sum %d, want 0", total)
	}
}

// A7: the flip sends nothing: no email, no push, no Penny line. The caption
// lives only in EarningsScreen.tsx.
func TestY14_A7_EndedSendsNothing(t *testing.T) {
	server := newTestServer(t)
	sent := y14SendGridCounter(t, server)
	_, s, rebateID := y14LateRefused(t, server)
	server.verifySwapPurchases(s.id, y14Receipt(t, server, s.id, "Acme Organic Milk", 500))
	if r := y14LoadRebate(t, server, rebateID); r.status != "ended" {
		t.Fatalf("rebate %q, want ended", r.status)
	}
	if n := sent(); n != 0 {
		t.Errorf("ended flip sent %d emails, want 0", n)
	}
	// The server keeps no Penny or push outbox: the row's status is the only
	// trace, and the reply to the scan was sent before this job ran.
}

func TestY14_A7_CaptionOnlyInEarningsScreen(t *testing.T) {
	var hits []string
	for _, root := range []string{".", "frontend/src"} {
		filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return nil
			}
			if info.IsDir() {
				if path != root && (strings.HasPrefix(info.Name(), ".") || info.Name() == "node_modules" || (root == "." && path != ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			name := info.Name()
			if strings.HasSuffix(name, "_test.go") || strings.Contains(name, ".test.") || strings.HasSuffix(name, ".md") {
				return nil
			}
			if !(strings.HasSuffix(name, ".go") || strings.HasSuffix(name, ".ts") || strings.HasSuffix(name, ".tsx")) {
				return nil
			}
			b, err := os.ReadFile(path)
			if err == nil && strings.Contains(string(b), "This swap ended before your receipt came in") {
				hits = append(hits, path)
			}
			return nil
		})
	}
	if len(hits) != 1 || filepath.ToSlash(hits[0]) != "frontend/src/components/EarningsScreen.tsx" {
		t.Errorf("caption found in %v, want only frontend/src/components/EarningsScreen.tsx", hits)
	}
	b, _ := os.ReadFile("frontend/src/components/EarningsScreen.tsx")
	if !strings.Contains(string(b), y14Caption) {
		t.Error("EarningsScreen.tsx does not carry the exact caption")
	}
}

// ---------------------------------------------------------------------------
// B: budget floor
// ---------------------------------------------------------------------------

func TestY14_B_MessageHelper(t *testing.T) {
	for _, tc := range []struct {
		spent, reserved int
		want            string
	}{
		{3400, 600, "Budget must be at least $40.00: $34.00 already spent plus $6.00 held for swaps awaiting a receipt."},
		{1250, 0, "Budget must be at least $12.50: $12.50 already spent plus $0.00 held for swaps awaiting a receipt."},
		{0, 600, "Budget must be at least $6.00: $0.00 already spent plus $6.00 held for swaps awaiting a receipt."},
	} {
		if got := msgBudgetBelowCommitted(tc.spent, tc.reserved); got != tc.want {
			t.Errorf("msgBudgetBelowCommitted(%d, %d) = %q, want %q", tc.spent, tc.reserved, got, tc.want)
		}
	}
}

// y14BrandFullyFree creates a brand's fully_free deal (rebate 500, fee 100),
// approves it and sets spent and reserved directly.
func y14BrandFullyFree(t *testing.T, server *Server, cookie *http.Cookie, budget, spent, reserved int) int {
	t.Helper()
	dealID := w5CreateFullyFree(t, server, cookie, 500, budget)
	server.db.Exec("UPDATE brand_deals SET status = 'active', review_status = 'approved', budget_spent_cents = ?, budget_reserved_cents = ? WHERE id = ?",
		spent, reserved, dealID)
	return dealID
}

func TestY14_B_BrandPutRefusedBelowCommitted(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "FloorCo")
	dealID := y14BrandFullyFree(t, server, cookie, 10000, 3400, 600)
	want := "Budget must be at least $40.00: $34.00 already spent plus $6.00 held for swaps awaiting a receipt."

	rr := doRequest(server.handleBrandDeals, "PUT", fmt.Sprintf("/brand/deals/%d", dealID),
		map[string]interface{}{"daily_budget_cents": 3999}, []*http.Cookie{cookie})
	if got := strings.TrimSpace(rr.Body.String()); rr.Code != http.StatusBadRequest || got != `{"error":"`+want+`"}` {
		t.Fatalf("PUT 3999: %d %s, want 400 %q", rr.Code, got, want)
	}
	if r := brn9Load(t, server, dealID); r.budget != 10000 {
		t.Fatalf("budget after refusal: %d", r.budget)
	}
	// B4: the committed floor ($40) is above W5's ($6): this string, not W5's.
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 599}); code != 400 || body["error"] != want {
		t.Errorf("PUT 599 (both floors fail): %d %v, want %q", code, body, want)
	}
	// B6: exactly spent + reserved is accepted.
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 4000}); code != 200 {
		t.Fatalf("PUT 4000: %d %v, want 200", code, body)
	}
	if r := brn9Load(t, server, dealID); r.budget != 4000 {
		t.Errorf("budget %d, want 4000", r.budget)
	}
}

// B4, the other ordering: W5's floor above the committed one names W5.
func TestY14_B_BrandPutHighestFloorNamed(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "OrderCo")
	dealID := y14BrandFullyFree(t, server, cookie, 10000, 200, 100)
	if code, body := brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 250}); code != 400 ||
		body["error"] != "Budget must be at least $6.50: one $5.00 rebate plus the $1.50 platform fee." {
		t.Errorf("PUT 250 (W5 $6 > committed $3): %d %v", code, body)
	}

	// sku_swap: discount floor vs committed floor, both orderings (B3).
	sku := createTestDeal(t, server, cookie) // discount 150
	server.db.Exec("UPDATE brand_deals SET budget_spent_cents = 100 WHERE id = ?", sku)
	if code, body := brn9Put(server, cookie, sku, map[string]interface{}{"daily_budget_cents": 120}); code != 400 ||
		body["error"] != "Budget must be at least the discount plus the $1.50 fee." {
		t.Errorf("sku PUT 120 (discount $1.50 > committed $1.00): %d %v", code, body)
	}
	server.db.Exec("UPDATE brand_deals SET budget_spent_cents = 900 WHERE id = ?", sku)
	if code, body := brn9Put(server, cookie, sku, map[string]interface{}{"daily_budget_cents": 120}); code != 400 ||
		body["error"] != "Budget must be at least $9.00: $9.00 already spent plus $0.00 held for swaps awaiting a receipt." {
		t.Errorf("sku PUT 120 (committed $9 > discount): %d %v", code, body)
	}
	if code, body := brn9Put(server, cookie, sku, map[string]interface{}{"daily_budget_cents": 900}); code != 200 {
		t.Errorf("sku PUT 900 = spent: %d %v, want 200", code, body)
	}
}

// B6: another brand cannot lower the deal.
func TestY14_B_BrandPutCrossBrand(t *testing.T) {
	server := newTestServer(t)
	owner := brn9Brand(t, server, "OwnCo")
	other := brn9Brand(t, server, "ThemCo")
	dealID := y14BrandFullyFree(t, server, owner, 10000, 3400, 600)
	if code, _ := brn9Put(server, other, dealID, map[string]interface{}{"daily_budget_cents": 5000}); code != http.StatusNotFound {
		t.Errorf("other brand PUT: %d, want 404", code)
	}
	if r := brn9Load(t, server, dealID); r.budget != 10000 {
		t.Errorf("budget %d, want 10000", r.budget)
	}
}

// B2/B6: accepts racing a budget cut never leave spent + reserved above the
// budget: the floor is in the UPDATE's WHERE.
func TestY14_B_BrandPutRacingAccepts(t *testing.T) {
	for round := 0; round < 4; round++ {
		server := newTestServer(t)
		cookie, brandID := brandRegister(t, server, fmt.Sprintf("race%d@brand.com", round), "password123", "RaceCo")
		dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 6000)
		server.db.Exec("UPDATE brand_deals SET brand_user_id = ? WHERE id = ?", brandID, dealID)
		server.creditTestDeposit(fmt.Sprint(brandID), 100000)
		shoppers := reb10Shoppers(t, server, dealID, 6)
		var putCode int
		hammer(t, 7, func(i int) {
			if i == 6 {
				putCode, _ = brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 1200})
				return
			}
			reb10Accept(server, dealID, shoppers[i])
		})
		m := reb10Deal(t, server, dealID)
		if m.total != 0 && m.spent+m.reserved > m.total {
			t.Errorf("round %d: spent %d + reserved %d above budget %d (PUT %d)", round, m.spent, m.reserved, m.total, putCode)
		}
		y14AssertInvariant(t, server, dealID)
	}
}

// y14PutAcrossAccept runs put while another transaction holds the deal row
// with a reservation that is not yet committed: put reads the old amounts,
// passes any read-then-check, and its UPDATE waits on the row. The
// reservation then commits, and the UPDATE's own WHERE must refuse the cut.
func y14PutAcrossAccept(t *testing.T, server *Server, dealID int, put func() (int, map[string]interface{})) (int, map[string]interface{}) {
	t.Helper()
	tx, err := server.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := tx.Exec("UPDATE brand_deals SET budget_reserved_cents = budget_reserved_cents + 600 WHERE id = ?", dealID); err != nil {
		t.Fatalf("hold the row: %v", err)
	}
	var code int
	var body map[string]interface{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		code, body = put()
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting int
		server.db.QueryRow("SELECT COUNT(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'").Scan(&waiting)
		if waiting > 0 {
			break
		}
		select {
		case <-done:
			tx.Rollback()
			t.Fatalf("PUT finished without waiting on the row: %d %v", code, body)
		default:
		}
		if time.Now().After(deadline) {
			tx.Rollback()
			t.Fatal("PUT never reached the UPDATE")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit reservation: %v", err)
	}
	<-done
	return code, body
}

// B2/B6, deterministic: a reservation committed between the PUT's read and
// its write is counted.
func TestY14_B_BrandPutWhereSeesConcurrentReserve(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "WhereCo")
	// 600 held when the PUT reads; a second 600 commits before it writes.
	dealID := y14BrandFullyFree(t, server, cookie, 10000, 0, 600)
	code, body := y14PutAcrossAccept(t, server, dealID, func() (int, map[string]interface{}) {
		return brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 1000})
	})
	want := "Budget must be at least $12.00: $0.00 already spent plus $12.00 held for swaps awaiting a receipt."
	if code != http.StatusBadRequest || body["error"] != want {
		t.Fatalf("PUT 1000 while a second 600 commits: %d %v, want 400 %q", code, body, want)
	}
	if r := brn9Load(t, server, dealID); r.budget != 10000 {
		t.Errorf("budget %d, want 10000 (refused cut wrote nothing)", r.budget)
	}
}

func TestY14_B_AdminPutWhereSeesConcurrentReserve(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 10000)
	server.db.Exec("UPDATE brand_deals SET budget_reserved_cents = 600 WHERE id = ?", dealID)
	code, body := y14PutAcrossAccept(t, server, dealID, func() (int, map[string]interface{}) {
		return y14AdminPut(server, admin, dealID, 1000)
	})
	want := "Budget must be at least $12.00: $0.00 already spent plus $12.00 held for swaps awaiting a receipt."
	if code != http.StatusBadRequest || body["error"] != want {
		t.Fatalf("admin PUT 1000 while a second 600 commits: %d %v, want 400 %q", code, body, want)
	}
	if m := reb10Deal(t, server, dealID); m.total != 10000 {
		t.Errorf("budget %d, want 10000", m.total)
	}
}

func y14AdminPut(server *Server, admin *http.Cookie, dealID, budget int) (int, map[string]interface{}) {
	rr := doRequest(server.handleAdminDeals, "PUT", "/api/admin/deals", map[string]interface{}{
		"id": dealID, "competitor_product": "milk", "offer_brand": "Acme", "offer_product": "Acme Organic Milk",
		"discount_cents": 500, "daily_budget_cents": budget, "status": "active", "deal_type": "fully_free",
	}, []*http.Cookie{admin})
	return rr.Code, parseJSON(rr)
}

func TestY14_B_AdminPutFloor(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 10000)
	server.db.Exec("UPDATE brand_deals SET budget_spent_cents = 3400, budget_reserved_cents = 600 WHERE id = ?", dealID)
	want := "Budget must be at least $40.00: $34.00 already spent plus $6.00 held for swaps awaiting a receipt."

	if code, body := y14AdminPut(server, admin, dealID, 3999); code != http.StatusBadRequest || body["error"] != want {
		t.Fatalf("admin PUT 3999: %d %v, want 400 %q", code, body, want)
	}
	if m := reb10Deal(t, server, dealID); m.total != 10000 {
		t.Fatalf("budget after refusal: %d", m.total)
	}
	if code, body := y14AdminPut(server, admin, dealID, 4000); code != http.StatusOK {
		t.Fatalf("admin PUT 4000: %d %v", code, body)
	}
	// B5: 0 means unlimited and stays allowed.
	if code, body := y14AdminPut(server, admin, dealID, 0); code != http.StatusOK {
		t.Fatalf("admin PUT 0: %d %v", code, body)
	}
	if m := reb10Deal(t, server, dealID); m.total != 0 {
		t.Errorf("budget %d, want 0", m.total)
	}
	// Non-admin cannot.
	s := reb10Shoppers(t, server, dealID, 1)[0]
	rr := doRequest(server.handleAdminDeals, "PUT", "/api/admin/deals", map[string]interface{}{"id": dealID, "daily_budget_cents": 1}, s.cookies)
	if rr.Code != http.StatusForbidden && rr.Code != http.StatusUnauthorized {
		t.Errorf("non-admin PUT: %d", rr.Code)
	}
}

func TestY14_B_AdminPutRacingAccepts(t *testing.T) {
	for round := 0; round < 4; round++ {
		server := newTestServer(t)
		admin := loginAdmin(t, server)
		dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 6000)
		shoppers := reb10Shoppers(t, server, dealID, 6)
		hammer(t, 7, func(i int) {
			if i == 6 {
				y14AdminPut(server, admin, dealID, 1200)
				return
			}
			reb10Accept(server, dealID, shoppers[i])
		})
		m := reb10Deal(t, server, dealID)
		if m.total != 0 && m.spent+m.reserved > m.total {
			t.Errorf("round %d: spent %d + reserved %d above budget %d", round, m.spent, m.reserved, m.total)
		}
	}
}

// ---------------------------------------------------------------------------
// C: the accept line
// ---------------------------------------------------------------------------

func TestY14_C_AcceptLineFromTTL(t *testing.T) {
	if got := fullyFreeAcceptMessage(fullyFreeReservationTTL); got != y14AcceptLine {
		t.Errorf("line for the TTL: %q, want %q", got, y14AcceptLine)
	}
	for ttl, want := range map[time.Duration]string{
		48 * time.Hour: "Nice swap! Snap your receipt within 48 hours to get your rebate.",
		time.Hour:      "Nice swap! Snap your receipt within 1 hour to get your rebate.",
	} {
		if got := fullyFreeAcceptMessage(ttl); got != want {
			t.Errorf("fullyFreeAcceptMessage(%v) = %q, want %q", ttl, got, want)
		}
	}

	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 1200)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	code, body := reb10Accept(server, dealID, s)
	if code != http.StatusCreated {
		t.Fatalf("accept: %d %v", code, body)
	}
	if body["message"] != y14AcceptLine || body["penny_line"] != y14AcceptLine {
		t.Errorf("fully_free accept: message %v, penny_line %v, want both %q", body["message"], body["penny_line"], y14AcceptLine)
	}
}

// C3: other deal types keep their message and gain no penny_line, so the
// client still types "Nice swap!".
func TestY14_C_OtherDealTypesUnchanged(t *testing.T) {
	for _, dealType := range []string{"sku_swap", "bogo", "trial"} {
		t.Run(dealType, func(t *testing.T) {
			f := reb1Setup(t)
			f.server.db.Exec("UPDATE brand_deals SET deal_type = ?, quantity_offered = 2, trial_product_name = 'Skippy Mini', trial_size = '2 oz' WHERE id = ?", dealType, f.dealID)
			seedSwapOffer(t, f.server, "user-1", f.dealID, 1)
			var discount int
			f.server.db.QueryRow("SELECT discount_cents FROM brand_deals WHERE id = ?", f.dealID).Scan(&discount)
			rr := doRequest(f.server.handleParseAndAdd, "POST", "/api/list/parse",
				map[string]interface{}{"text": "accept_swap", "swap_deal_id": f.dealID, "swap_item_id": 1}, f.cookies)
			if rr.Code != http.StatusCreated {
				t.Fatalf("accept: %d %s", rr.Code, rr.Body.String())
			}
			body := parseJSON(rr)
			if _, ok := body["penny_line"]; ok {
				t.Errorf("%s accept has penny_line %v", dealType, body["penny_line"])
			}
			d := float64(discount) / 100
			want := map[string]string{
				"sku_swap": fmt.Sprintf("Swapped! You save $%.2f. ($%.2f total saved!)", d, d),
				"bogo":     fmt.Sprintf("BOGO! Get 2 for the price of 1. You save $%.2f. ($%.2f total saved!)", d, d),
				"trial":    fmt.Sprintf("Free trial added! Skippy Mini (2 oz). You save $%.2f. ($%.2f total saved!)", d, d),
			}[dealType]
			if body["message"] != want {
				t.Errorf("message %v, want %q", body["message"], want)
			}
			keys := []string{}
			for k := range body {
				keys = append(keys, k)
			}
			for _, k := range keys {
				switch k {
				// receipt_by is additive (lane swap-ux, review #1): every accept carries its deadline.
				case "items", "skipped", "added", "action", "message", "swap_credits_cents", "updated", "receipt_by":
				default:
					t.Errorf("unexpected key %q in %s accept response", k, dealType)
				}
			}
		})
	}
}

var _ = sync.Mutex{}

// ---------------------------------------------------------------------------
// Review round
// ---------------------------------------------------------------------------

// GET /api/rebates leaves 'ended' out of total_cents (it still lists the row).
func TestY14_RebatesHistoryLeavesEndedOutOfTotal(t *testing.T) {
	server := newTestServer(t)
	_, s, rebateID := y14LateRefused(t, server)
	seedVerifiedReceiptClaim(t, server, s.id, rebateID, 500)
	reb10Verify(server, rebateID, s)
	if r := y14LoadRebate(t, server, rebateID); r.status != "ended" {
		t.Fatalf("rebate %q, want ended", r.status)
	}
	rr := doRequest(server.handleRebates, "GET", "/api/rebates", nil, s.cookies)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/rebates: %d %s", rr.Code, rr.Body.String())
	}
	body := parseJSON(rr)
	if body["total_cents"] != float64(0) || body["pending_cents"] != float64(0) || body["paid_cents"] != float64(0) {
		t.Errorf("totals %v/%v/%v, want 0/0/0", body["total_cents"], body["pending_cents"], body["paid_cents"])
	}
	if list, _ := body["rebates"].([]interface{}); len(list) != 1 {
		t.Errorf("rebates listed: %v, want the ended row", body["rebates"])
	}
}

// Decision 9 is about cutting a budget: a PUT that leaves the budget as it is
// works on a legacy row already below spent + reserved (admin Pause, other
// field edits), on both PUTs. A real cut is still refused.
func TestY14_B_UnchangedBudgetSkipsFloor(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 1000)
	server.db.Exec("UPDATE brand_deals SET budget_spent_cents = 3400, budget_reserved_cents = 600 WHERE id = ?", dealID)

	rr := doRequest(server.handleAdminDeals, "PUT", "/api/admin/deals", map[string]interface{}{
		"id": dealID, "competitor_product": "milk", "offer_brand": "Acme", "offer_product": "Acme Organic Milk",
		"discount_cents": 500, "daily_budget_cents": 1000, "status": "paused", "deal_type": "fully_free",
	}, []*http.Cookie{admin})
	if rr.Code != http.StatusOK {
		t.Fatalf("admin Pause with the budget unchanged: %d %s, want 200", rr.Code, rr.Body.String())
	}
	var status string
	server.db.QueryRow("SELECT status FROM brand_deals WHERE id = ?", dealID).Scan(&status)
	if status != "paused" {
		t.Errorf("status %q, want paused", status)
	}
	if code, body := y14AdminPut(server, admin, dealID, 900); code != http.StatusBadRequest ||
		body["error"] != "Budget must be at least $40.00: $34.00 already spent plus $6.00 held for swaps awaiting a receipt." {
		t.Errorf("admin cut to 900: %d %v, want 400", code, body)
	}

	cookie := brn9Brand(t, server, "LegacyFloorCo")
	brandDeal := y14BrandFullyFree(t, server, cookie, 10000, 0, 0)
	server.db.Exec("UPDATE brand_deals SET total_budget_cents = 1000, budget_spent_cents = 3400, budget_reserved_cents = 600 WHERE id = ?", brandDeal)
	if code, body := brn9Put(server, cookie, brandDeal, map[string]interface{}{"daily_budget_cents": 1000}); code != http.StatusOK {
		t.Errorf("brand PUT unchanged budget on a legacy row: %d %v, want 200", code, body)
	}
	if code, body := brn9Put(server, cookie, brandDeal, map[string]interface{}{"allergen_notes": "Contains milk"}); code != http.StatusOK {
		t.Errorf("brand PUT allergen notes on a legacy row: %d %v, want 200", code, body)
	}
	if code, body := brn9Put(server, cookie, brandDeal, map[string]interface{}{"daily_budget_cents": 999}); code != http.StatusBadRequest {
		t.Errorf("brand cut to 999: %d %v, want 400", code, body)
	}
}

// When the UPDATE's WHERE refuses but the re-read shows every floor met (the
// held money was released in between), the brand PUT tries again instead of
// naming a floor that is not failing.
func TestY14_B_BrandPutRetriesWhenFloorsPassOnReread(t *testing.T) {
	server := newTestServer(t)
	cookie := brn9Brand(t, server, "RetryCo")
	// 600 held when the PUT reads, so 1000 passes the read-then-check. A
	// second 600 commits while the UPDATE waits, so its WHERE refuses. Then,
	// before the re-read, that second hold is released: every floor passes.
	dealID := y14BrandFullyFree(t, server, cookie, 10000, 0, 600)
	rereads := 0
	brandBudgetRereadHook = func() {
		rereads++
		if rereads == 1 {
			server.db.Exec("UPDATE brand_deals SET budget_reserved_cents = budget_reserved_cents - 600 WHERE id = ?", dealID)
		}
	}
	t.Cleanup(func() { brandBudgetRereadHook = nil })
	code, body := y14PutAcrossAccept(t, server, dealID, func() (int, map[string]interface{}) {
		return brn9Put(server, cookie, dealID, map[string]interface{}{"daily_budget_cents": 1000})
	})
	if code != http.StatusOK {
		t.Fatalf("PUT 1000 once the extra hold is gone: %d %v, want 200 (retried)", code, body)
	}
	if rereads != 1 {
		t.Errorf("re-reads %d, want 1", rereads)
	}
	if r := brn9Load(t, server, dealID); r.budget != 1000 {
		t.Errorf("budget %d, want 1000", r.budget)
	}
}

// A raise cuts nothing: raising a legacy budget that is below spent + reserved
// is accepted on both PUTs even while it stays under the floor. A cut is
// still refused, and so is going from unlimited (0) to a budget under it.
func TestY14_B_RaiseBelowFloorAccepted(t *testing.T) {
	server := newTestServer(t)
	admin := loginAdmin(t, server)
	floor := "Budget must be at least $40.00: $34.00 already spent plus $6.00 held for swaps awaiting a receipt."
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 1000)
	server.db.Exec("UPDATE brand_deals SET budget_spent_cents = 3400, budget_reserved_cents = 600 WHERE id = ?", dealID)
	if code, body := y14AdminPut(server, admin, dealID, 2000); code != http.StatusOK {
		t.Fatalf("admin raise 1000 -> 2000 (floor 4000): %d %v, want 200", code, body)
	}
	if m := reb10Deal(t, server, dealID); m.total != 2000 {
		t.Errorf("admin budget %d, want 2000", m.total)
	}
	if code, body := y14AdminPut(server, admin, dealID, 1500); code != http.StatusBadRequest || body["error"] != floor {
		t.Errorf("admin cut 2000 -> 1500: %d %v, want 400", code, body)
	}
	// Unlimited to a finite budget under the floor is a cut.
	server.db.Exec("UPDATE brand_deals SET total_budget_cents = 0 WHERE id = ?", dealID)
	if code, body := y14AdminPut(server, admin, dealID, 3000); code != http.StatusBadRequest || body["error"] != floor {
		t.Errorf("admin 0 -> 3000: %d %v, want 400", code, body)
	}

	cookie := brn9Brand(t, server, "RaiseCo")
	brandDeal := y14BrandFullyFree(t, server, cookie, 10000, 0, 0)
	server.db.Exec("UPDATE brand_deals SET total_budget_cents = 1000, budget_spent_cents = 3400, budget_reserved_cents = 600 WHERE id = ?", brandDeal)
	if code, body := brn9Put(server, cookie, brandDeal, map[string]interface{}{"daily_budget_cents": 2000}); code != http.StatusOK {
		t.Fatalf("brand raise 1000 -> 2000 (floor 4000): %d %v, want 200", code, body)
	}
	if r := brn9Load(t, server, brandDeal); r.budget != 2000 {
		t.Errorf("brand budget %d, want 2000", r.budget)
	}
	if code, body := brn9Put(server, cookie, brandDeal, map[string]interface{}{"daily_budget_cents": 1500}); code != http.StatusBadRequest || body["error"] != floor {
		t.Errorf("brand cut 2000 -> 1500: %d %v, want 400", code, body)
	}
}
