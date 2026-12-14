package main

import (
	"fmt"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
)

// One ledger for brand money (FIX_LIST row 1, build requirement 2): a swap
// accept charges the $1.50 fee and holds the rebate cap from the brand's funds
// in the accept transaction; proof and expiry compete for the same open hold;
// only the proven amount is paid and the rest is released once; every total
// and the per-deal statement come from brand_transactions.

// mlFundedBrand registers a brand and deposits cents into its funds.
func mlFundedBrand(t *testing.T, server *Server, email string, cents int) (*http.Cookie, int) {
	t.Helper()
	cookie, brandID := brandRegister(t, server, email, "password123", "Acme")
	if cents > 0 {
		if err := server.creditTestDeposit(fmt.Sprint(brandID), cents); err != nil {
			t.Fatalf("fund brand %d: %v", brandID, err)
		}
	}
	return cookie, brandID
}

// mlSkuDeal inserts an active sku_swap deal owned by brandID.
func mlSkuDeal(t *testing.T, server *Server, brandID, discountCents, budgetCents int) int {
	t.Helper()
	var id int
	if err := server.db.QueryRow(`
		INSERT INTO brand_deals (competitor_product, offer_brand, offer_product, discount_cents,
			total_budget_cents, status, deal_type, brand_user_id, review_status)
		VALUES ('milk', 'Acme', 'Acme Organic Milk', ?, ?, 'active', 'sku_swap', ?, 'approved') RETURNING id`,
		discountCents, budgetCents, brandID).Scan(&id); err != nil {
		t.Fatalf("insert sku deal: %v", err)
	}
	return id
}

func mlBalance(t *testing.T, server *Server, brandID int) int {
	t.Helper()
	var n int
	if err := server.db.QueryRow("SELECT balance_cents FROM brand_balance WHERE brand_user_id = ?", brandID).Scan(&n); err != nil {
		t.Fatalf("balance for brand %d: %v", brandID, err)
	}
	return n
}

func mlCount(t *testing.T, server *Server, q string, args ...interface{}) int {
	t.Helper()
	var n int
	if err := server.db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

// mlAssertBalanced checks the stored balance equals what the entries derive.
func mlAssertBalanced(t *testing.T, server *Server, brandID int) brandFunding {
	t.Helper()
	f, err := server.brandFundingTotals(brandID, 0)
	if err != nil {
		t.Fatalf("funding totals: %v", err)
	}
	if bal := mlBalance(t, server, brandID); bal != f.ledgerAvailable || bal != f.AvailableCents {
		t.Errorf("stored balance %d, entries derive %d (%+v)", bal, f.ledgerAvailable, f)
	}
	if server.config.BrandFundsRequired && f.AvailableCents < 0 {
		t.Errorf("available went negative with the funds gate on: %+v", f)
	}
	return f
}

func mlEventID(t *testing.T, server *Server, dealID int, userID string) int {
	t.Helper()
	return mlCount(t, server, "SELECT id FROM swap_events WHERE deal_id = ? AND user_id = ? AND action = 'accepted'", dealID, userID)
}

var mlDepositSeq int64

// depositBody is a deposit request with a fresh idempotency key, which the
// server requires.
func depositBody(amountCents int) map[string]interface{} {
	return map[string]interface{}{"amount_cents": amountCents, "idempotency_key": fmt.Sprintf("test-%d", atomic.AddInt64(&mlDepositSeq, 1))}
}

// mlLine adds a receipt line at priceCents and returns its id.
func mlLine(t *testing.T, server *Server, receiptID, priceCents int) int {
	t.Helper()
	var id int
	if err := server.db.QueryRow(`INSERT INTO receipt_line_items (receipt_id, raw_text, price_cents, matched_name, confidence)
		VALUES (?, 'Acme Organic Milk', ?, 'Acme Organic Milk', 'high') RETURNING id`, receiptID, priceCents).Scan(&id); err != nil {
		t.Fatalf("insert line: %v", err)
	}
	return id
}

// mlProve records the verified claim the receipt pipeline writes for ev.
func mlProve(t *testing.T, server *Server, userID string, dealID, ev int) {
	t.Helper()
	var receiptID int
	if err := server.db.QueryRow("INSERT INTO receipts (user_id, image_hash) VALUES (?, ?) RETURNING id", userID, fmt.Sprintf("ml-%d", ev)).Scan(&receiptID); err != nil {
		t.Fatalf("insert receipt: %v", err)
	}
	// The pipeline's claim names its priced line and is a line proof (PR 160);
	// only such claims are settled or retried.
	if _, err := server.db.Exec(`INSERT INTO swap_claims (receipt_id, swap_event_id, deal_id, user_id, status, verified_at, line_item_id, line_proof)
		VALUES (?, ?, ?, ?, 'verified', CURRENT_TIMESTAMP, ?, 1)`, receiptID, ev, dealID, userID, mlLine(t, server, receiptID, 399)); err != nil {
		t.Fatalf("insert claim: %v", err)
	}
}

func TestLedger_AcceptChargesFeeAndHoldsCap(t *testing.T) {
	server := newTestServer(t)
	cookie, brandID := mlFundedBrand(t, server, "fee@ml.com", 5000)
	dealID := mlSkuDeal(t, server, brandID, 200, 10000)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, body := reb10Accept(server, dealID, s); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	ev := mlEventID(t, server, dealID, s.id)
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE swap_event_id = ? AND type = 'swap_fee' AND amount_cents = 150 AND deal_id = ?", ev, dealID); n != 1 {
		t.Errorf("fee rows %d, want 1", n)
	}
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE swap_event_id = ? AND type = 'rebate_hold' AND amount_cents = 200 AND hold_expires_at > NOW()", ev); n != 1 {
		t.Errorf("hold rows %d, want 1", n)
	}
	f := mlAssertBalanced(t, server, brandID)
	if f.DepositedCents != 5000 || f.SpentCents != 150 || f.HeldCents != 200 || f.AvailableCents != 4650 {
		t.Errorf("funding %+v, want 5000/150/200/4650", f)
	}

	// The four numbers over GET, scoped to the signed-in brand.
	rr := doRequest(server.handleBrandFunding, "GET", "/brand/funding", nil, []*http.Cookie{cookie})
	if rr.Code != 200 {
		t.Fatalf("GET /brand/funding: %d %s", rr.Code, rr.Body.String())
	}
	body := parseJSON(rr)
	for k, want := range map[string]float64{"deposited_cents": 5000, "spent_cents": 150, "held_cents": 200, "available_cents": 4650} {
		if body[k] != want {
			t.Errorf("%s = %v, want %v", k, body[k], want)
		}
	}
}

// BRAND_FUNDS_REQUIRED off (the rollout default): the accept goes through,
// the fee and hold are still written, and the brand owes the shortfall.
func TestLedger_FundsGateOffChargesAndShowsOwed(t *testing.T) {
	server := newTestServer(t)
	cookie, brandID := mlFundedBrand(t, server, "owed@ml.com", 0)
	dealID := mlSkuDeal(t, server, brandID, 200, 10000)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, body := reb10Accept(server, dealID, s); code != 201 {
		t.Fatalf("accept with the gate off: %d %v", code, body)
	}
	if bal := mlBalance(t, server, brandID); bal != -350 {
		t.Errorf("balance %d, want -350", bal)
	}
	mlAssertBalanced(t, server, brandID)
	body := parseJSON(doRequest(server.handleBrandFunding, "GET", "/brand/funding", nil, []*http.Cookie{cookie}))
	if body["available_cents"] != float64(-350) || body["owed_cents"] != float64(150) || body["held_cents"] != float64(200) {
		t.Errorf("funding %v, want available -350, owed 150 (the fee), held 200", body)
	}
	server.db.Exec("INSERT INTO users (id, penny_slider) VALUES ('ml-off-offer', 0)")
	server.db.Exec("UPDATE users SET penny_deals = 1") // Show sponsored deals on (raw test insert skips new-user init)
	reb10ItemSeq++
	server.db.Exec("INSERT INTO list_items (id, user_id, name, department, checked) VALUES (?, 'ml-off-offer', 'Milk', 'Dairy', 0)", reb10ItemSeq)
	if swap := server.checkDealsForItems("ml-off-offer", []ListItem{{ID: reb10ItemSeq, Name: "Milk", Department: "Dairy"}}); swap == nil || swap.DealID != dealID {
		t.Error("gate off: unfunded deal hidden")
	}
}

func TestLedger_AcceptRefusedWithoutFundsAndDealNotOffered(t *testing.T) {
	server := newTestServer(t)
	server.config.BrandFundsRequired = true
	_, brandID := mlFundedBrand(t, server, "poor@ml.com", 0)
	server.creditTestDeposit(fmt.Sprint(brandID), 300) // fee 150 + cap 200 = 350
	dealID := mlSkuDeal(t, server, brandID, 200, 10000)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, _ := reb10Accept(server, dealID, s); code != 400 {
		t.Fatalf("accept without funds: %d, want 400", code)
	}
	if n := mlCount(t, server, "SELECT COUNT(*) FROM swap_events WHERE deal_id = ? AND action = 'accepted'", dealID); n != 0 {
		t.Errorf("accepted events %d, want 0", n)
	}
	if n := mlCount(t, server, "SELECT COUNT(*) FROM swap_rebates WHERE deal_id = ?", dealID); n != 0 {
		t.Errorf("rebates %d, want 0", n)
	}
	if m := reb10Deal(t, server, dealID); m.spent != 0 {
		t.Errorf("deal budget spent %d, want 0", m.spent)
	}
	if bal := mlBalance(t, server, brandID); bal != 300 {
		t.Errorf("balance %d, want 300", bal)
	}
	mlAssertBalanced(t, server, brandID)

	// New swaps pause while funds cannot cover fee + cap, and resume on deposit.
	offered := func(id string) bool {
		server.db.Exec("INSERT INTO users (id, penny_slider) VALUES (?, 0)", id)
		server.db.Exec("UPDATE users SET penny_deals = 1") // Show sponsored deals on (raw test insert skips new-user init)
		reb10ItemSeq++
		server.db.Exec("INSERT INTO list_items (id, user_id, name, department, checked) VALUES (?, ?, 'Milk', 'Dairy', 0)", reb10ItemSeq, id)
		swap := server.checkDealsForItems(id, []ListItem{{ID: reb10ItemSeq, Name: "Milk", Department: "Dairy"}})
		return swap != nil && swap.DealID == dealID
	}
	if offered("ml-offer-1") {
		t.Error("deal offered although funds cannot cover fee + cap")
	}
	server.creditTestDeposit(fmt.Sprint(brandID), 50)
	if !offered("ml-offer-2") {
		t.Error("deal not offered once funds cover fee + cap")
	}
}

func TestLedger_ConcurrentAcceptsNeverOverdraw(t *testing.T) {
	server := newTestServer(t)
	server.config.BrandFundsRequired = true
	_, brandID := mlFundedBrand(t, server, "race@ml.com", 0)
	server.creditTestDeposit(fmt.Sprint(brandID), 700) // exactly two accepts
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	shoppers := reb10Shoppers(t, server, dealID, 6)
	var ok int64
	hammer(t, 6, func(i int) {
		if code, _ := reb10Accept(server, dealID, shoppers[i]); code == 201 {
			atomic.AddInt64(&ok, 1)
		}
	})
	if ok != 2 {
		t.Errorf("%d accepts won, want 2", ok)
	}
	if bal := mlBalance(t, server, brandID); bal != 0 {
		t.Errorf("balance %d, want 0", bal)
	}
	mlAssertBalanced(t, server, brandID)
}

// A sku swap proven by a receipt pays its rebate from the hold, once.
func TestLedger_ProofSettlesSkuHoldOnce(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "sku@ml.com", 5000)
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, body := reb10Accept(server, dealID, s); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	ev := mlEventID(t, server, dealID, s.id)
	server.onSwapPurchaseProven(s.id, ev) // no proof yet: nothing moves
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE swap_event_id = ? AND type IN ('rebate_paid', 'hold_release')", ev); n != 0 {
		t.Errorf("settled without a verified claim: %d rows", n)
	}
	mlProve(t, server, s.id, dealID, ev)
	hammer(t, 4, func(int) { server.onSwapPurchaseProven(s.id, ev) })
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE swap_event_id = ? AND type = 'rebate_paid' AND amount_cents = 200", ev); n != 1 {
		t.Errorf("rebate_paid rows %d, want 1", n)
	}
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE swap_event_id = ? AND type = 'hold_release'", ev); n != 1 {
		t.Errorf("release rows %d, want 1", n)
	}
	f := mlAssertBalanced(t, server, brandID)
	if f.SpentCents != 350 || f.HeldCents != 0 || f.AvailableCents != 4650 {
		t.Errorf("funding %+v, want spent 350 held 0 available 4650", f)
	}
}

// A fully_free swap uses the same hold path: the hold is the max rebate, the
// proven receipt price is paid, and the rest is released.
func TestLedger_FullyFreePaysProvenAmountReleasesRest(t *testing.T) {
	server := newTestServer(t)
	cookie, brandID := mlFundedBrand(t, server, "ff@ml.com", 5000)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 6000)
	server.db.Exec("UPDATE brand_deals SET brand_user_id = ? WHERE id = ?", brandID, dealID)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, body := reb10Accept(server, dealID, s); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	if f := mlAssertBalanced(t, server, brandID); f.HeldCents != 500 || f.SpentCents != 150 {
		t.Errorf("after accept %+v, want held 500 spent 150", f)
	}
	rebateID := reb10RebateID(t, server, dealID, s.id)
	seedVerifiedReceiptClaim(t, server, s.id, rebateID, 300)
	if code, body := reb10Verify(server, rebateID, s); code != 200 {
		t.Fatalf("verify: %d %v", code, body)
	}
	f := mlAssertBalanced(t, server, brandID)
	if f.SpentCents != 450 || f.HeldCents != 0 || f.AvailableCents != 4550 {
		t.Errorf("after verify %+v, want spent 450 held 0 available 4550", f)
	}

	// Per-deal statement: the deal's entries and totals, this brand only.
	rr := doRequest(server.handleBrandStatement, "GET", fmt.Sprintf("/brand/statement?deal_id=%d", dealID), nil, []*http.Cookie{cookie})
	if rr.Code != 200 {
		t.Fatalf("statement: %d %s", rr.Code, rr.Body.String())
	}
	body := parseJSON(rr)
	if body["fees_cents"] != float64(150) || body["rebates_paid_cents"] != float64(300) || body["held_cents"] != float64(0) || body["released_cents"] != float64(200) {
		t.Errorf("statement totals %v", body)
	}
	if entries, _ := body["entries"].([]interface{}); len(entries) != 4 {
		t.Errorf("statement entries %d, want 4 (fee, hold, rebate, release)", len(entries))
	}
	other, _ := mlFundedBrand(t, server, "other@ml.com", 0)
	if rr := doRequest(server.handleBrandStatement, "GET", fmt.Sprintf("/brand/statement?deal_id=%d", dealID), nil, []*http.Cookie{other}); rr.Code != 404 {
		t.Errorf("another brand's statement: %d, want 404", rr.Code)
	}
	if rr := doRequest(server.handleBrandStatement, "GET", fmt.Sprintf("/brand/statement?deal_id=%d", dealID), nil, nil); rr.Code != 401 {
		t.Errorf("signed-out statement: %d, want 401", rr.Code)
	}
}

// Expiry and proof compete for the same open hold: whichever lands first
// closes it, and the hold is released exactly once.
func TestLedger_ExpiryAndProofCompeteForOneHold(t *testing.T) {
	for round := 0; round < 4; round++ {
		server := newTestServer(t)
		_, brandID := mlFundedBrand(t, server, fmt.Sprintf("compete%d@ml.com", round), 5000)
		dealID := mlSkuDeal(t, server, brandID, 200, 0)
		s := reb10Shoppers(t, server, dealID, 1)[0]
		if code, body := reb10Accept(server, dealID, s); code != 201 {
			t.Fatalf("accept: %d %v", code, body)
		}
		ev := mlEventID(t, server, dealID, s.id)
		mlProve(t, server, s.id, dealID, ev)
		server.db.Exec("UPDATE brand_transactions SET hold_expires_at = NOW() - INTERVAL '1 minute' WHERE swap_event_id = ? AND type = 'rebate_hold'", ev)
		hammer(t, 6, func(i int) {
			if i%2 == 0 {
				server.releaseExpiredLedgerHolds(0)
			} else {
				server.onSwapPurchaseProven(s.id, ev)
			}
		})
		if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE swap_event_id = ? AND type = 'hold_release'", ev); n != 1 {
			t.Errorf("round %d: release rows %d, want 1", round, n)
		}
		if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE swap_event_id = ? AND type = 'rebate_paid'", ev); n != 1 {
			t.Errorf("round %d: rebate rows %d, want 1 (late proof pays from available)", round, n)
		}
		f := mlAssertBalanced(t, server, brandID)
		if f.SpentCents != 350 || f.HeldCents != 0 {
			t.Errorf("round %d: funding %+v", round, f)
		}
	}
}

// An expired hold with no proof is released once and the cap returns to the
// brand; the fee stays spent.
func TestLedger_ExpiredHoldReleasedOnce(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "exp@ml.com", 5000)
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	reb10Accept(server, dealID, s)
	server.db.Exec("UPDATE brand_transactions SET hold_expires_at = NOW() - INTERVAL '1 minute' WHERE type = 'rebate_hold'")
	if n := server.releaseExpiredLedgerHolds(0); n != 1 {
		t.Errorf("first sweep released %d, want 1", n)
	}
	if n := server.releaseExpiredLedgerHolds(0); n != 0 {
		t.Errorf("second sweep released %d, want 0", n)
	}
	f := mlAssertBalanced(t, server, brandID)
	if f.AvailableCents != 4850 || f.SpentCents != 150 || f.HeldCents != 0 {
		t.Errorf("funding %+v, want available 4850 spent 150 held 0", f)
	}
}

// Late proof after the hold was released and the money spent elsewhere pays
// nothing and leaves the books balanced.
func TestLedger_LateProofWithoutFundsPaysNothing(t *testing.T) {
	server := newTestServer(t)
	server.config.BrandFundsRequired = true
	_, brandID := mlFundedBrand(t, server, "late@ml.com", 0)
	server.creditTestDeposit(fmt.Sprint(brandID), 350)
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	reb10Accept(server, dealID, s)
	ev := mlEventID(t, server, dealID, s.id)
	server.db.Exec("UPDATE brand_transactions SET hold_expires_at = NOW() - INTERVAL '1 minute' WHERE type = 'rebate_hold'")
	server.releaseExpiredLedgerHolds(0)
	server.db.Exec("UPDATE brand_balance SET balance_cents = 0 WHERE brand_user_id = ?", brandID)
	server.db.Exec("INSERT INTO brand_transactions (brand_user_id, type, amount_cents, description) VALUES (?, 'swap_fee', 200, 'test spend')", brandID)
	mlProve(t, server, s.id, dealID, ev)
	server.onSwapPurchaseProven(s.id, ev)
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE swap_event_id = ? AND type = 'rebate_paid'", ev); n != 0 {
		t.Errorf("rebate rows %d, want 0", n)
	}
	// The shopper side: the rebate the brand did not pay is ended, never payable.
	var status, reason string
	server.db.QueryRow("SELECT status, ended_reason FROM swap_rebates WHERE swap_event_id = ?", ev).Scan(&status, &reason)
	if status != "ended" || reason != "brand_unpaid" {
		t.Errorf("rebate %q/%q, want ended/brand_unpaid", status, reason)
	}
	server.db.Exec("UPDATE swap_claims SET payout_held_until = NOW() - INTERVAL '1 day' WHERE swap_event_id = ?", ev)
	if n := mlCount(t, server, "SELECT COUNT(*) FROM swap_rebates sr WHERE sr.swap_event_id = ? AND "+payableRebateSQL, ev, rebateHoldCutoff()); n != 0 {
		t.Errorf("unpaid rebate payable: %d", n)
	}
	mlAssertBalanced(t, server, brandID)
}

// Review: a verified claim never makes a rebate payable before the brand paid
// it; the retry sweep settles a claim a failure left unsettled.
func TestLedger_PayableOnlyAfterBrandPaidAndRetrySettles(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "retry@ml.com", 5000)
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	reb10Accept(server, dealID, s)
	ev := mlEventID(t, server, dealID, s.id)
	mlProve(t, server, s.id, dealID, ev) // a claim written, settlement lost
	server.db.Exec("UPDATE swap_claims SET payout_held_until = NOW() - INTERVAL '1 day' WHERE swap_event_id = ?", ev)
	payable := func() int {
		return mlCount(t, server, "SELECT COUNT(*) FROM swap_rebates sr WHERE sr.swap_event_id = ? AND "+payableRebateSQL, ev, rebateHoldCutoff())
	}
	if n := payable(); n != 0 {
		t.Errorf("payable before the brand paid: %d", n)
	}
	if n := server.retryProvenSettlements(); n != 1 {
		t.Errorf("retry tried %d, want 1", n)
	}
	if n := payable(); n != 1 {
		t.Errorf("payable after settlement: %d, want 1", n)
	}
	if n := server.retryProvenSettlements(); n != 0 {
		t.Errorf("second retry tried %d, want 0", n)
	}
	mlAssertBalanced(t, server, brandID)
}

// Review: the claim and the settlement are one transaction, and a receipt
// that arrived before the acceptance cannot prove it.
func TestLedger_ClaimSettlesAtomicallyAndNeedsLaterReceipt(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "claim@ml.com", 5000)
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	reb10Accept(server, dealID, s)
	ev := mlEventID(t, server, dealID, s.id)
	var oldReceipt, newReceipt int
	server.db.QueryRow("INSERT INTO receipts (user_id, image_hash, arrived_at, transaction_date, total_cents) VALUES (?, 'old', NOW() - INTERVAL '1 hour', ?, 2001) RETURNING id", s.id, todayUTC()).Scan(&oldReceipt)
	if n, err := server.recordVerifiedClaim(oldReceipt, ev, dealID, s.id, "2099-01-01 00:00:00", mlLine(t, server, oldReceipt, 399), nil); err != nil || n != 0 {
		t.Errorf("old receipt claim: n=%d err=%v, want 0", n, err)
	}
	server.db.QueryRow("INSERT INTO receipts (user_id, image_hash, transaction_date, total_cents) VALUES (?, 'new', ?, 2002) RETURNING id", s.id, todayUTC()).Scan(&newReceipt)
	// An unpriced line does not consume the swap's one claim.
	if n, err := server.recordVerifiedClaim(newReceipt, ev, dealID, s.id, "2099-01-01 00:00:00", mlLine(t, server, newReceipt, 0), nil); err != nil || n != 0 {
		t.Errorf("unpriced line claim: n=%d err=%v, want 0", n, err)
	}
	if n, err := server.recordVerifiedClaim(newReceipt, ev, dealID, s.id, "2099-01-01 00:00:00", mlLine(t, server, newReceipt, 399), nil); err != nil || n != 1 {
		t.Fatalf("new receipt claim: n=%d err=%v, want 1", n, err)
	}
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE swap_event_id = ? AND type = 'rebate_paid' AND amount_cents = 200", ev); n != 1 {
		t.Errorf("rebate_paid rows %d, want 1 (same transaction as the claim)", n)
	}
	mlAssertBalanced(t, server, brandID)
}

// Review: the terms accepted are the terms settled; a later discount edit
// does not change what the brand pays for an earlier acceptance.
func TestLedger_SettlesAcceptedTerms(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "terms@ml.com", 5000)
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	reb10Accept(server, dealID, s)
	ev := mlEventID(t, server, dealID, s.id)
	server.db.Exec("UPDATE brand_deals SET discount_cents = 50 WHERE id = ?", dealID)
	mlProve(t, server, s.id, dealID, ev)
	server.onSwapPurchaseProven(s.id, ev)
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE swap_event_id = ? AND type = 'rebate_paid' AND amount_cents = 200", ev); n != 1 {
		t.Errorf("rebate_paid at the accepted 200: %d rows", n)
	}
}

// Review: negative money is refused on admin edit and at the ledger.
func TestLedger_NegativeCapRefused(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 6000)
	admin := loginAdmin(t, server)
	rr := doRequest(server.handleAdminDeals, "PUT", "/api/admin/deals", map[string]interface{}{
		"id": dealID, "competitor_product": "milk", "offer_brand": "Acme", "offer_product": "Acme Organic Milk",
		"discount_cents": -300, "daily_budget_cents": 6000, "status": "active", "deal_type": "fully_free", "quantity_offered": 1,
	}, []*http.Cookie{admin})
	if rr.Code != 400 {
		t.Errorf("negative discount PUT: %d, want 400", rr.Code)
	}
	tx, _ := server.db.Begin()
	defer tx.Rollback()
	if err := ledgerHoldAtAccept(tx, 1, dealID, 1, -300, 0, false); err == nil {
		t.Error("ledger accepted a negative cap")
	}
}

// Review: missing money-critical indexes refuse money moves with 503.
func TestLedger_MissingMoneyIndexesFailClosed(t *testing.T) {
	server := newTestServer(t)
	if m := missingMoneyIndexes(server.db); len(m) != 0 {
		t.Fatalf("fresh schema reports missing indexes %v", m)
	}
	server.moneyIndexesMissing = []string{"idx_brand_transactions_event_type"}
	_, brandID := mlFundedBrand(t, server, "idx@ml.com", 5000)
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, _ := reb10Accept(server, dealID, s); code != 503 {
		t.Errorf("accept with a missing index: %d, want 503", code)
	}
	server.config.TestMode = true
	cookie, _ := mlFundedBrand(t, server, "idx2@ml.com", 0)
	if rr := doRequest(server.handleBrandDeposit, "POST", "/brand/deposit", map[string]interface{}{"amount_cents": 6000}, []*http.Cookie{cookie}); rr.Code != 503 {
		t.Errorf("deposit with a missing index: %d, want 503", rr.Code)
	}
	server.db.Exec("DROP INDEX idx_brand_transactions_event_type")
	if m := missingMoneyIndexes(server.db); len(m) != 1 || m[0] != "idx_brand_transactions_event_type" {
		t.Errorf("missing after drop: %v", m)
	}
}

// Re-review (1): Groflo never fronts brand money. With the gate off, a brand
// with no deposits gets swaps and settles proofs, but the shopper's rebate is
// not payable until a deposit covers the fees (collected first) and then the
// rebate; it becomes payable on that deposit with nothing else to do.
func TestLedger_RebateNotPayableUntilBrandFundsIt(t *testing.T) {
	server := newTestServer(t)
	cookie, brandID := mlFundedBrand(t, server, "front@ml.com", 0)
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, body := reb10Accept(server, dealID, s); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	ev := mlEventID(t, server, dealID, s.id)
	mlProve(t, server, s.id, dealID, ev)
	server.onSwapPurchaseProven(s.id, ev)
	server.db.Exec("UPDATE swap_claims SET payout_held_until = NOW() - INTERVAL '1 day' WHERE swap_event_id = ?", ev)
	payable := func() int {
		return mlCount(t, server, "SELECT COUNT(*) FROM swap_rebates sr WHERE sr.swap_event_id = ? AND "+payableRebateSQL, ev, rebateHoldCutoff())
	}
	if n := payable(); n != 0 {
		t.Fatalf("payable while the brand owes: %d", n)
	}
	body := parseJSON(doRequest(server.handleBrandFunding, "GET", "/brand/funding", nil, []*http.Cookie{cookie}))
	if body["owed_cents"] != float64(350) || body["unfunded_rebates_cents"] != float64(200) || body["collected_cents"] != float64(0) {
		t.Errorf("funding %v, want owed 350, unfunded 200, collected 0", body)
	}
	// 300 covers the 150 fee first, not the 200 rebate.
	server.creditBrandDeposit(fmt.Sprint(brandID), "pi_front_1", 300, 0)
	if n := payable(); n != 0 {
		t.Errorf("payable after a deposit that covers only the fee: %d", n)
	}
	server.creditBrandDeposit(fmt.Sprint(brandID), "pi_front_2", 50, 0)
	if n := payable(); n != 1 {
		t.Errorf("not payable after deposits cover fee and rebate: %d", n)
	}
	mlAssertBalanced(t, server, brandID)
}

// Re-review (2): a fully_free accept spends the $1.50 fee and reserves only
// the rebate; expiry gives back only the rebate.
func TestLedger_FullyFreeFeeSpentAtAccept(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 1300)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, body := reb10Accept(server, dealID, s); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	if m := reb10Deal(t, server, dealID); m.spent != 150 || m.reserved != 500 {
		t.Errorf("after accept: spent %d reserved %d, want 150 and 500", m.spent, m.reserved)
	}
	reb10Expire(t, server, reb10RebateID(t, server, dealID, s.id))
	server.releaseExpiredFullyFreeReservations(dealID)
	if m := reb10Deal(t, server, dealID); m.spent != 150 || m.reserved != 0 {
		t.Errorf("after expiry: spent %d reserved %d, want 150 and 0", m.spent, m.reserved)
	}
}

// Re-review (4): a reservation made before this change keeps its accepted
// fee: it is not charged the new $1.50 retroactively.
func TestLedger_LegacyReservationKeepsItsFee(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 600)
	server.db.Exec("UPDATE brand_deals SET platform_fee_cents = 100 WHERE id = ?", dealID)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	var ev int
	server.db.QueryRow("INSERT INTO swap_events (user_id, deal_id, item_id, action) VALUES (?, ?, ?, 'accepted') RETURNING id", s.id, dealID, s.itemID).Scan(&ev)
	var rebateID int
	server.db.QueryRow(`INSERT INTO swap_rebates (user_id, swap_event_id, deal_id, amount_cents, status, reserved_cents, reserved_until)
		VALUES (?, ?, ?, 500, 'pending_purchase', 600, NOW() + INTERVAL '1 day') RETURNING id`, s.id, ev, dealID).Scan(&rebateID)
	server.db.Exec("UPDATE brand_deals SET budget_reserved_cents = 600 WHERE id = ?", dealID)
	seedVerifiedReceiptClaim(t, server, s.id, rebateID, 500)
	if code, body := reb10Verify(server, rebateID, s); code != 200 {
		t.Fatalf("legacy verify: %d %v, want 200", code, body)
	}
	if m := reb10Deal(t, server, dealID); m.spent != 600 || m.reserved != 0 {
		t.Errorf("legacy: spent %d reserved %d, want 600 (500 + its 100 fee) and 0", m.spent, m.reserved)
	}
}

// Re-review (3): an ended rebate never charges the brand, even if money
// arrives later and the proof is retried.
func TestLedger_EndedRebateNeverCharges(t *testing.T) {
	server := newTestServer(t)
	server.config.BrandFundsRequired = true
	_, brandID := mlFundedBrand(t, server, "ended@ml.com", 0)
	server.creditTestDeposit(fmt.Sprint(brandID), 350)
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	reb10Accept(server, dealID, s)
	ev := mlEventID(t, server, dealID, s.id)
	server.db.Exec("UPDATE brand_transactions SET hold_expires_at = NOW() - INTERVAL '1 minute' WHERE type = 'rebate_hold'")
	server.releaseExpiredLedgerHolds(0)
	server.db.Exec("UPDATE brand_balance SET balance_cents = 0 WHERE brand_user_id = ?", brandID)
	server.db.Exec("INSERT INTO brand_transactions (brand_user_id, type, amount_cents, description) VALUES (?, 'swap_fee', 200, 'test spend')", brandID)
	mlProve(t, server, s.id, dealID, ev)
	server.onSwapPurchaseProven(s.id, ev) // refused: ended
	server.creditTestDeposit(fmt.Sprint(brandID), 5000)
	server.onSwapPurchaseProven(s.id, ev)
	server.retryProvenSettlements()
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE swap_event_id = ? AND type = 'rebate_paid'", ev); n != 0 {
		t.Errorf("ended rebate charged the brand: %d rows", n)
	}
	mlAssertBalanced(t, server, brandID)
}

// Re-review (5): with a money index missing, background releases, retries and
// admin payouts move nothing.
func TestLedger_GuardCoversBackgroundAndPayouts(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "guard@ml.com", 5000)
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	reb10Accept(server, dealID, s)
	server.db.Exec("UPDATE brand_transactions SET hold_expires_at = NOW() - INTERVAL '1 minute' WHERE type = 'rebate_hold'")
	server.moneyIndexesMissing = []string{"idx_brand_transactions_event_type"}
	if n := server.releaseExpiredLedgerHolds(0); n != 0 {
		t.Errorf("released %d holds with a missing index", n)
	}
	if n := server.releaseExpiredFullyFreeReservations(0); n != 0 {
		t.Errorf("released %d reservations with a missing index", n)
	}
	if n := server.retryProvenSettlements(); n != 0 {
		t.Errorf("retried %d with a missing index", n)
	}
	admin := loginAdmin(t, server)
	if rr := doRequest(server.handleAdminPayouts, "POST", "/api/admin/payouts", map[string]interface{}{"user_id": s.id}, []*http.Cookie{admin}); rr.Code != 503 {
		t.Errorf("admin payout with a missing index: %d, want 503", rr.Code)
	}
}

// Re-review (6): a deposit needs an idempotency key.
func TestLedger_DepositRequiresKey(t *testing.T) {
	server := newTestServer(t)
	server.config.TestMode = true
	cookie, brandID := mlFundedBrand(t, server, "nokey@ml.com", 0)
	if rr := doRequest(server.handleBrandDeposit, "POST", "/brand/deposit", map[string]interface{}{"amount_cents": 6000}, []*http.Cookie{cookie}); rr.Code != 400 {
		t.Errorf("deposit without a key: %d, want 400", rr.Code)
	}
	if bal := mlBalance(t, server, brandID); bal != 0 {
		t.Errorf("credited %d without a key", bal)
	}
}

// Review: a replayed deposit with the same key credits once.
func TestLedger_DepositIdempotencyKey(t *testing.T) {
	server := newTestServer(t)
	server.config.TestMode = true
	cookie, brandID := mlFundedBrand(t, server, "idem@ml.com", 0)
	hammer(t, 4, func(int) {
		doRequest(server.handleBrandDeposit, "POST", "/brand/deposit", map[string]interface{}{"amount_cents": 6000, "idempotency_key": "k1"}, []*http.Cookie{cookie})
	})
	if bal := mlBalance(t, server, brandID); bal != 6000 {
		t.Errorf("balance %d after replays, want 6000", bal)
	}
	doRequest(server.handleBrandDeposit, "POST", "/brand/deposit", map[string]interface{}{"amount_cents": 6000, "idempotency_key": "k2"}, []*http.Cookie{cookie})
	if bal := mlBalance(t, server, brandID); bal != 12000 {
		t.Errorf("balance %d after a new key, want 12000", bal)
	}
	mlAssertBalanced(t, server, brandID)
	if n := server.logLedgerGaps(); n != 0 {
		t.Errorf("ledger gaps %d, want 0", n)
	}
}

// A house deal (no brand owner) moves no brand money.
func TestLedger_HouseDealWritesNoEntries(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 6000)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, body := reb10Accept(server, dealID, s); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions"); n != 0 {
		t.Errorf("brand_transactions %d, want 0", n)
	}
}

// Deposits can name a deal; the statement shows it, and another brand's deal
// cannot be named.
func TestLedger_DepositAttributedToDeal(t *testing.T) {
	server := newTestServer(t)
	server.config.TestMode = true
	cookie, brandID := mlFundedBrand(t, server, "dep@ml.com", 0)
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	rr := doRequest(server.handleBrandDeposit, "POST", "/brand/deposit", map[string]interface{}{"amount_cents": 6000, "deal_id": dealID, "idempotency_key": "dep-deal"}, []*http.Cookie{cookie})
	if rr.Code != 200 {
		t.Fatalf("deposit: %d %s", rr.Code, rr.Body.String())
	}
	if err := server.creditBrandDeposit(fmt.Sprint(brandID), "pi_ml_1", 7000, dealID); err != nil {
		t.Fatalf("stripe credit: %v", err)
	}
	rr = doRequest(server.handleBrandStatement, "GET", fmt.Sprintf("/brand/statement?deal_id=%d", dealID), nil, []*http.Cookie{cookie})
	if body := parseJSON(rr); body["deposited_cents"] != float64(13000) {
		t.Errorf("deal deposits %v, want 13000", body["deposited_cents"])
	}
	other, otherID := mlFundedBrand(t, server, "dep2@ml.com", 0)
	rr = doRequest(server.handleBrandDeposit, "POST", "/brand/deposit", map[string]interface{}{"amount_cents": 6000, "deal_id": dealID, "idempotency_key": "dep-deal"}, []*http.Cookie{other})
	if rr.Code != 404 {
		t.Errorf("deposit to another brand's deal: %d, want 404", rr.Code)
	}
	if bal := mlBalance(t, server, otherID); bal != 0 {
		t.Errorf("other brand credited %d", bal)
	}
	mlAssertBalanced(t, server, brandID)
}

// The Stripe deal id comes back in payment_intent metadata and is credited to
// that deal only when the deal is the brand's.
func TestLedger_StripeDepositCarriesDeal(t *testing.T) {
	form := buildDepositCheckoutForm("7", 5000, "https://groflo.rallytasks.com", 42, "")
	if form.Get("payment_intent_data[metadata][deal_id]") != "42" {
		t.Errorf("deal_id metadata %q", form.Get("payment_intent_data[metadata][deal_id]"))
	}
	if form.Get("payment_intent_data[metadata][source]") != "pennyai" {
		t.Error("source metadata missing")
	}
	if f := buildDepositCheckoutForm("7", 5000, "https://x.test", 0, ""); f.Get("payment_intent_data[metadata][deal_id]") != "" {
		t.Error("deal_id set without a deal")
	}
}

// FIX_LIST 42: Checkout returns to the live app base URL, never the dead host.
func TestLedger_CheckoutReturnsToLiveHost(t *testing.T) {
	server := newTestServer(t)
	server.config.AppBaseURL = "https://live.example.test"
	u := server.brandPortalURL()
	if u != "https://live.example.test/brand/" {
		t.Errorf("return URL %q", u)
	}
	form := buildDepositCheckoutForm("7", 5000, u, 0, "")
	for _, k := range []string{"success_url", "cancel_url"} {
		got, err := url.Parse(form.Get(k))
		if err != nil || got.Host != "live.example.test" {
			t.Errorf("%s = %q", k, form.Get(k))
		}
	}
}

// FIX_LIST 26: concurrent sign-ups never hand out more than ten founding badges.
func TestLedger_FoundingBadgeRace(t *testing.T) {
	server := newTestServer(t)
	for i := 0; i < 8; i++ {
		server.db.Exec("INSERT INTO brand_users (email, password_hash, badge) VALUES (?, 'x', 'founding')", fmt.Sprintf("pre%d@ml.com", i))
	}
	hammer(t, 6, func(i int) {
		doRequestFromIP(server.handleBrandRegister, "/brand/register", map[string]string{
			"email": fmt.Sprintf("badge%d@ml.com", i), "password": "password123", "company_name": "Co",
		}, fmt.Sprintf("10.9.0.%d:1", i+1))
	})
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_users WHERE badge = 'founding'"); n != 10 {
		t.Errorf("founding badges %d, want 10", n)
	}
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_users"); n != 14 {
		t.Errorf("brand users %d, want 14", n)
	}
}

// Release review #2: an admin cannot change a deal's type while it holds
// money for swaps awaiting a receipt.
func TestLedger_AdminTypeChangeRefusedWhileHoldsOpen(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 6000)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, body := reb10Accept(server, dealID, s); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	admin := loginAdmin(t, server)
	put := func(dealType string) int {
		rr := doRequest(server.handleAdminDeals, "PUT", "/api/admin/deals", map[string]interface{}{
			"id": dealID, "competitor_product": "milk", "offer_brand": "Acme", "offer_product": "Acme Organic Milk",
			"discount_cents": 500, "daily_budget_cents": 6000, "status": "active", "deal_type": dealType, "quantity_offered": 1,
		}, []*http.Cookie{admin})
		return rr.Code
	}
	if code := put("sku_swap"); code != 409 {
		t.Errorf("type change with a live hold: %d, want 409", code)
	}
	var dealType string
	server.db.QueryRow("SELECT deal_type FROM brand_deals WHERE id = ?", dealID).Scan(&dealType)
	if dealType != "fully_free" {
		t.Errorf("deal_type %q, want fully_free", dealType)
	}
	if code := put("fully_free"); code != 200 {
		t.Errorf("edit keeping the type: %d, want 200", code)
	}
	reb10Expire(t, server, reb10RebateID(t, server, dealID, s.id))
	server.releaseExpiredFullyFreeReservations(dealID)
	if code := put("sku_swap"); code != 200 {
		t.Errorf("type change with no hold: %d, want 200", code)
	}
}

// Release review #2: an ordinary accept never spends budget another accept
// holds.
func TestLedger_SkuDebitCountsReservations(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "resv@ml.com", 5000)
	dealID := mlSkuDeal(t, server, brandID, 200, 1000)
	server.db.Exec("UPDATE brand_deals SET budget_reserved_cents = 900 WHERE id = ?", dealID)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, _ := reb10Accept(server, dealID, s); code != 400 {
		t.Errorf("accept into reserved budget: %d, want 400", code)
	}
	if m := reb10Deal(t, server, dealID); m.spent != 0 {
		t.Errorf("spent %d, want 0", m.spent)
	}
}

// Release review #4: a receipt that arrived before the hold expired keeps the
// hold (deal budget and brand funds) while it is processed; another shopper
// cannot take it, and the on-time rebate is paid from it.
func TestLedger_OnTimeReceiptProtectsHold(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "ontime@ml.com", 5000)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 650) // one reservation (500 + $1.50)
	server.db.Exec("UPDATE brand_deals SET brand_user_id = ? WHERE id = ?", brandID, dealID)
	shoppers := reb10Shoppers(t, server, dealID, 2)
	a, b := shoppers[0], shoppers[1]
	if code, body := reb10Accept(server, dealID, a); code != 201 {
		t.Fatalf("accept: %d %v", code, body)
	}
	rebateID := reb10RebateID(t, server, dealID, a.id)
	// The upload arrives on time and is still being parsed (no receipts row yet).
	ev := mlEventID(t, server, dealID, a.id)
	server.db.Exec("UPDATE swap_events SET created_at = NOW() - INTERVAL '10 minutes' WHERE id = ?", ev)
	uploadID := server.beginReceiptUpload(a.id)
	server.db.Exec("UPDATE receipt_uploads SET arrived_at = NOW() - INTERVAL '2 minutes' WHERE id = ?", uploadID)
	// Then the hold's time runs out before parsing finishes.
	server.db.Exec("UPDATE swap_rebates SET reserved_until = NOW() - INTERVAL '1 minute' WHERE id = ?", rebateID)
	server.db.Exec("UPDATE brand_transactions SET hold_expires_at = NOW() - INTERVAL '1 minute' WHERE type = 'rebate_hold'")

	server.releaseExpiredFullyFreeReservations(0)
	server.releaseExpiredLedgerHolds(0)
	if code, _ := reb10Accept(server, dealID, b); code == 201 {
		t.Error("another shopper took the hold of an on-time receipt")
	}
	// Parsing finishes: the receipt row carries the upload's arrival and its
	// claim proves the purchase; the upload's protection then ends.
	var receiptID int
	server.db.QueryRow(`INSERT INTO receipts (user_id, image_hash, arrived_at, transaction_date, total_cents)
		VALUES (?, 'ontime', (SELECT arrived_at FROM receipt_uploads WHERE id = ?), ?, 2003) RETURNING id`, a.id, uploadID, todayUTC()).Scan(&receiptID)
	if n, err := server.recordVerifiedClaim(receiptID, ev, dealID, a.id, "2099-01-01 00:00:00", mlLine(t, server, receiptID, 400), nil); err != nil || n != 1 {
		t.Fatalf("claim: n=%d err=%v", n, err)
	}
	server.endReceiptUpload(uploadID)
	// The verified on-time claim keeps protecting the holds after the upload ends.
	server.releaseExpiredFullyFreeReservations(0)
	server.releaseExpiredLedgerHolds(0)
	server.onSwapPurchaseProven(a.id, ev)

	var status string
	server.db.QueryRow("SELECT status FROM swap_rebates WHERE id = ?", rebateID).Scan(&status)
	if status != "verified" {
		t.Errorf("on-time rebate status %q, want verified", status)
	}
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE swap_event_id = ? AND type = 'rebate_paid' AND amount_cents = 400", ev); n != 1 {
		t.Errorf("rebate_paid rows %d, want 1", n)
	}
	mlAssertBalanced(t, server, brandID)
	y14AssertInvariant(t, server, dealID)
}

// Release review #5: another shopper's expired, unswept hold does not end an
// affordable late rebate.
func TestLedger_ExpiredHoldsReconciledBeforeEnding(t *testing.T) {
	server := newTestServer(t)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 1300)
	shoppers := reb10Shoppers(t, server, dealID, 2)
	a, b := shoppers[0], shoppers[1]
	for _, s := range shoppers {
		if code, body := reb10Accept(server, dealID, s); code != 201 {
			t.Fatalf("accept: %d %v", code, body)
		}
	}
	ra, rb := reb10RebateID(t, server, dealID, a.id), reb10RebateID(t, server, dealID, b.id)
	reb10Expire(t, server, ra)
	reb10Expire(t, server, rb)
	if ok, err := server.releaseFullyFreeReservation(ra, "id = id"); err != nil || !ok {
		t.Fatalf("release a: %v %v", ok, err)
	}
	// 1300 budget: 650 spent elsewhere, b's 650 expired but unswept.
	server.db.Exec("UPDATE brand_deals SET budget_spent_cents = 650 WHERE id = ?", dealID)
	seedVerifiedReceiptClaim(t, server, a.id, ra, 400)
	if code, body := reb10Verify(server, ra, a); code != 200 {
		t.Errorf("late verify: %d %v, want 200", code, body)
	}
	y14AssertInvariant(t, server, dealID)
}
