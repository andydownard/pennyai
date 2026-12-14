package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// Owner decision (Andy, 2026-12-14): a card refund (charge.refunded) or a
// chargeback (charge.dispute.created) on a brand's Stripe deposit takes that
// money back out of the brand's ledger once, in one transaction, and pauses
// the brand's active deals. The balance may go negative, but never silently:
// the part it could not cover is recorded as a shortfall. Card deposits still
// count as funding the moment they arrive (no hold).

const secRevSecret = "whsec_test"

// secRevServer is a test server that takes signed Stripe events.
func secRevServer(t *testing.T) *Server {
	t.Helper()
	server := newTestServer(t)
	server.config.StripeWebhookSecret = secRevSecret
	return server
}

// secRevDeposit credits a Stripe deposit through the webhook, as Stripe does.
func secRevDeposit(t *testing.T, server *Server, brandID int, pi string, cents int) {
	t.Helper()
	if rr := postSignedStripeWebhook(server, secRevSecret, stripeWebhookPayload(pi, cents, brandID)); rr.Code != http.StatusOK {
		t.Fatalf("deposit %s: %d %s", pi, rr.Code, rr.Body.String())
	}
}

// secRevRefundEvent is a charge.refunded event: amount_refunded is the
// charge's total refunded so far, as Stripe sends it.
func secRevRefundEvent(pi string, amount, refunded int) string {
	return fmt.Sprintf(`{"type":"charge.refunded","data":{"object":{"id":"ch_%s","object":"charge","payment_intent":%q,"amount":%d,"amount_refunded":%d,"refunded":%t}}}`,
		pi, pi, amount, refunded, refunded >= amount)
}

// secRevDisputeEvent is a charge.dispute.created event.
func secRevDisputeEvent(disputeID, pi string, amount int) string {
	return fmt.Sprintf(`{"type":"charge.dispute.created","data":{"object":{"id":%q,"object":"dispute","charge":"ch_%s","payment_intent":%q,"amount":%d,"status":"needs_response"}}}`,
		disputeID, pi, pi, amount)
}

func secRevPost(t *testing.T, server *Server, payload string) {
	t.Helper()
	if rr := postSignedStripeWebhook(server, secRevSecret, payload); rr.Code != http.StatusOK {
		t.Fatalf("event %.60s: %d %s", payload, rr.Code, rr.Body.String())
	}
}

// secRevReversed is the total taken back from brandID's deposits.
func secRevReversed(t *testing.T, server *Server, brandID int) int {
	return mlCount(t, server, "SELECT COALESCE(SUM(amount_cents), 0) FROM brand_transactions WHERE brand_user_id = ? AND type = 'deposit_reversed'", brandID)
}

func secRevDealStatus(t *testing.T, server *Server, dealID int) string {
	t.Helper()
	var status string
	if err := server.db.QueryRow("SELECT status FROM brand_deals WHERE id = ?", dealID).Scan(&status); err != nil {
		t.Fatalf("deal %d status: %v", dealID, err)
	}
	return status
}

func TestStripeReversal_FullRefundDebitsOncePausesDeals(t *testing.T) {
	server := secRevServer(t)
	cookie, brandID := mlFundedBrand(t, server, "refund@secrev.com", 0)
	_, otherID := mlFundedBrand(t, server, "other@secrev.com", 0)
	secRevDeposit(t, server, brandID, "pi_secrev_full", 5000)
	secRevDeposit(t, server, otherID, "pi_secrev_other", 5000)
	live1 := mlSkuDeal(t, server, brandID, 200, 10000)
	live2 := mlSkuDeal(t, server, brandID, 200, 10000)
	pending := mlSkuDeal(t, server, brandID, 200, 10000)
	server.db.Exec("UPDATE brand_deals SET status = 'pending_review', review_status = 'pending' WHERE id = ?", pending)
	otherDeal := mlSkuDeal(t, server, otherID, 200, 10000)

	secRevPost(t, server, secRevRefundEvent("pi_secrev_full", 5000, 5000))

	if n := mlCount(t, server, `SELECT COUNT(*) FROM brand_transactions WHERE brand_user_id = ? AND type = 'deposit_reversed'
		AND amount_cents = 5000 AND deal_id IS NULL AND stripe_id = 'pi_secrev_full:refund:5000'`, brandID); n != 1 {
		t.Errorf("reversal rows %d, want 1 of 5000 on no deal", n)
	}
	if bal := mlBalance(t, server, brandID); bal != 0 {
		t.Errorf("balance %d, want 0", bal)
	}
	f := mlAssertBalanced(t, server, brandID)
	if f.DepositedCents != 0 || f.CollectedCents != 0 || f.AvailableCents != 0 {
		t.Errorf("funding %+v, want deposits net of the refund: 0", f)
	}
	body := parseJSON(doRequest(server.handleBrandFunding, "GET", "/brand/funding", nil, []*http.Cookie{cookie}))
	if body["deposited_cents"] != float64(0) || body["available_cents"] != float64(0) {
		t.Errorf("GET /brand/funding %v, want deposited 0 and available 0", body)
	}
	for _, id := range []int{live1, live2} {
		if st := secRevDealStatus(t, server, id); st != "paused" {
			t.Errorf("deal %d status %q after the refund, want paused", id, st)
		}
	}
	if st := secRevDealStatus(t, server, pending); st != "pending_review" {
		t.Errorf("pending deal status %q, want pending_review (only active deals pause)", st)
	}
	if st := secRevDealStatus(t, server, otherDeal); st != "active" {
		t.Errorf("another brand's deal status %q, want active", st)
	}
	if bal := mlBalance(t, server, otherID); bal != 5000 {
		t.Errorf("another brand's balance %d, want 5000", bal)
	}

	// The brand resumes a deal; a redelivery of the same event writes
	// nothing and pauses nothing.
	server.db.Exec("UPDATE brand_deals SET status = 'active' WHERE id = ?", live1)
	secRevPost(t, server, secRevRefundEvent("pi_secrev_full", 5000, 5000))
	if got := secRevReversed(t, server, brandID); got != 5000 {
		t.Errorf("reversed %d after a replay, want 5000", got)
	}
	if bal := mlBalance(t, server, brandID); bal != 0 {
		t.Errorf("balance %d after a replay, want 0", bal)
	}
	if st := secRevDealStatus(t, server, live1); st != "active" {
		t.Errorf("replay paused a resumed deal (status %q)", st)
	}
	mlAssertBalanced(t, server, brandID)
}

func TestStripeReversal_PartialRefundsAddUpOutOfOrderIsNoop(t *testing.T) {
	server := secRevServer(t)
	_, brandID := mlFundedBrand(t, server, "partial@secrev.com", 0)
	secRevDeposit(t, server, brandID, "pi_secrev_part", 5000)
	secRevDeposit(t, server, brandID, "pi_secrev_ooo", 5000)

	// In order: 2000, then the cumulative 5000 takes the other 3000.
	secRevPost(t, server, secRevRefundEvent("pi_secrev_part", 5000, 2000))
	if bal := mlBalance(t, server, brandID); bal != 8000 {
		t.Errorf("balance %d after a 2000 refund, want 8000", bal)
	}
	secRevPost(t, server, secRevRefundEvent("pi_secrev_part", 5000, 5000))
	// A late copy of the older event takes nothing more.
	secRevPost(t, server, secRevRefundEvent("pi_secrev_part", 5000, 2000))
	// Out of order: the cumulative 5000 first, then the older 2000.
	secRevPost(t, server, secRevRefundEvent("pi_secrev_ooo", 5000, 5000))
	secRevPost(t, server, secRevRefundEvent("pi_secrev_ooo", 5000, 2000))

	for _, pi := range []string{"pi_secrev_part", "pi_secrev_ooo"} {
		if got := mlCount(t, server, "SELECT COALESCE(SUM(amount_cents), 0) FROM brand_transactions WHERE type = 'deposit_reversed' AND stripe_id LIKE ?", pi+":%"); got != 5000 {
			t.Errorf("%s reversed %d, want 5000", pi, got)
		}
	}
	if bal := mlBalance(t, server, brandID); bal != 0 {
		t.Errorf("balance %d, want 0", bal)
	}
	mlAssertBalanced(t, server, brandID)
}

func TestStripeReversal_DisputeOnceAndNeverMoreThanTheDeposit(t *testing.T) {
	server := secRevServer(t)
	_, brandID := mlFundedBrand(t, server, "dispute@secrev.com", 0)
	dealID := mlSkuDeal(t, server, brandID, 200, 10000)
	secRevDeposit(t, server, brandID, "pi_secrev_disp", 5000)

	secRevPost(t, server, secRevRefundEvent("pi_secrev_disp", 5000, 1000))
	secRevPost(t, server, secRevDisputeEvent("dp_secrev_1", "pi_secrev_disp", 5000))
	secRevPost(t, server, secRevDisputeEvent("dp_secrev_1", "pi_secrev_disp", 5000)) // redelivery
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE stripe_id = 'pi_secrev_disp:dispute:dp_secrev_1' AND amount_cents = 4000"); n != 1 {
		t.Errorf("dispute rows %d, want 1 capped at the 4000 not yet refunded", n)
	}
	// A later refund event cannot take back money the dispute already took.
	secRevPost(t, server, secRevRefundEvent("pi_secrev_disp", 5000, 3000))
	if got := secRevReversed(t, server, brandID); got != 5000 {
		t.Errorf("reversed %d, want the 5000 deposit and no more", got)
	}
	if bal := mlBalance(t, server, brandID); bal != 0 {
		t.Errorf("balance %d, want 0", bal)
	}
	if st := secRevDealStatus(t, server, dealID); st != "paused" {
		t.Errorf("deal status %q after a dispute, want paused", st)
	}
	mlAssertBalanced(t, server, brandID)
}

// Funds already spent: the reversal still debits in full, the balance goes
// negative, and the part it could not cover is recorded and logged.
func TestStripeReversal_ShortfallRecorded(t *testing.T) {
	server := secRevServer(t)
	cookie, brandID := mlFundedBrand(t, server, "short@secrev.com", 0)
	dealID := mlSkuDeal(t, server, brandID, 200, 10000)
	secRevDeposit(t, server, brandID, "pi_secrev_short", 5000)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, body := reb10Accept(server, dealID, s); code != http.StatusCreated {
		t.Fatalf("accept: %d %v", code, body)
	}
	if bal := mlBalance(t, server, brandID); bal != 4650 {
		t.Fatalf("balance %d after the fee and hold, want 4650", bal)
	}

	logs := captureLog(func() {
		secRevPost(t, server, secRevRefundEvent("pi_secrev_short", 5000, 5000))
	})
	if bal := mlBalance(t, server, brandID); bal != -350 {
		t.Errorf("balance %d, want -350", bal)
	}
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE brand_user_id = ? AND type = 'deposit_reversed' AND amount_cents = 5000 AND shortfall_cents = 350", brandID); n != 1 {
		t.Errorf("reversal rows with a 350 shortfall: %d, want 1", n)
	}
	if !strings.Contains(logs, fmt.Sprintf("[ledger] SHORTFALL brand %d", brandID)) {
		t.Errorf("no shortfall log line in:\n%s", logs)
	}
	if strings.Contains(logs, "@secrev.com") {
		t.Errorf("the log names the brand's email:\n%s", logs)
	}
	f := mlAssertBalanced(t, server, brandID)
	if f.DepositedCents != 0 || f.HeldCents != 200 || f.AvailableCents != -350 || f.OwedCents != 150 {
		t.Errorf("funding %+v, want deposited 0, held 200, available -350, owed 150", f)
	}
	body := parseJSON(doRequest(server.handleBrandFunding, "GET", "/brand/funding", nil, []*http.Cookie{cookie}))
	if body["owed_cents"] != float64(150) || body["available_cents"] != float64(-350) {
		t.Errorf("GET /brand/funding %v, want owed 150 and available -350", body)
	}

	// A covered reversal records no shortfall.
	_, richID := mlFundedBrand(t, server, "rich@secrev.com", 0)
	secRevDeposit(t, server, richID, "pi_secrev_rich_1", 5000)
	secRevDeposit(t, server, richID, "pi_secrev_rich_2", 5000)
	secRevPost(t, server, secRevRefundEvent("pi_secrev_rich_1", 5000, 5000))
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE brand_user_id = ? AND shortfall_cents <> 0", richID); n != 0 {
		t.Errorf("covered reversal recorded a shortfall (%d rows)", n)
	}
}

// Money a card refund took back never funds a rebate paid afterwards: the
// shopper's rebate stays unpayable until the brand's deposits cover it.
func TestStripeReversal_RefundedMoneyNeverFundsALaterRebate(t *testing.T) {
	server := secRevServer(t)
	_, brandID := mlFundedBrand(t, server, "fund@secrev.com", 0)
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	secRevDeposit(t, server, brandID, "pi_secrev_fund", 5000)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	if code, body := reb10Accept(server, dealID, s); code != http.StatusCreated {
		t.Fatalf("accept: %d %v", code, body)
	}
	ev := mlEventID(t, server, dealID, s.id)
	secRevPost(t, server, secRevRefundEvent("pi_secrev_fund", 5000, 5000))

	mlProve(t, server, s.id, dealID, ev)
	server.onSwapPurchaseProven(s.id, ev)
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE swap_event_id = ? AND type = 'rebate_paid'", ev); n != 1 {
		t.Fatalf("rebate_paid rows %d, want 1", n)
	}
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE swap_event_id = ? AND type = 'rebate_paid' AND funded_at IS NOT NULL", ev); n != 0 {
		t.Errorf("a refunded deposit funded the rebate paid after the refund")
	}
	// A new deposit that covers the fee and the rebate funds it.
	secRevDeposit(t, server, brandID, "pi_secrev_fund_2", 350)
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE swap_event_id = ? AND type = 'rebate_paid' AND funded_at IS NOT NULL", ev); n != 1 {
		t.Errorf("rebate not funded once new deposits cover the fee and the rebate")
	}
	mlAssertBalanced(t, server, brandID)
}

func TestStripeReversal_UnknownPaymentIgnored(t *testing.T) {
	server := secRevServer(t)
	_, brandID := mlFundedBrand(t, server, "unknown@secrev.com", 0)
	secRevDeposit(t, server, brandID, "pi_secrev_known", 5000)
	before := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions")

	secRevPost(t, server, secRevRefundEvent("pi_secrev_not_ours", 5000, 5000))
	secRevPost(t, server, secRevDisputeEvent("dp_secrev_not_ours", "pi_secrev_not_ours", 5000))
	secRevPost(t, server, `{"type":"charge.dispute.created","data":{"object":{"id":"dp_secrev_null","object":"dispute","payment_intent":null,"amount":5000}}}`)
	secRevPost(t, server, `{"type":"charge.refunded","data":{"object":{"id":"ch_secrev_nopi","object":"charge","amount":5000,"amount_refunded":5000}}}`)

	if after := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions"); after != before {
		t.Errorf("ledger rows %d -> %d for payments that are not Groflo deposits", before, after)
	}
	if bal := mlBalance(t, server, brandID); bal != 5000 {
		t.Errorf("balance %d, want 5000", bal)
	}
}

// Stripe delivers events more than once and at the same time: concurrent
// copies of one refund, and refund events racing out of order, take the
// money back once.
func TestStripeReversal_ConcurrentDeliveriesReverseOnce(t *testing.T) {
	server := secRevServer(t)
	_, brandID := mlFundedBrand(t, server, "race@secrev.com", 0)
	mlSkuDeal(t, server, brandID, 200, 10000)
	secRevDeposit(t, server, brandID, "pi_secrev_race", 5000)
	secRevDeposit(t, server, brandID, "pi_secrev_race_2", 5000)

	events := []string{
		secRevRefundEvent("pi_secrev_race", 5000, 5000),
		secRevRefundEvent("pi_secrev_race", 5000, 5000),
		secRevRefundEvent("pi_secrev_race", 5000, 5000),
		secRevRefundEvent("pi_secrev_race", 5000, 5000),
		secRevRefundEvent("pi_secrev_race_2", 5000, 2000),
		secRevRefundEvent("pi_secrev_race_2", 5000, 5000),
		secRevRefundEvent("pi_secrev_race_2", 5000, 2000),
		secRevDisputeEvent("dp_secrev_race", "pi_secrev_race_2", 5000),
	}
	codes := make([]int, len(events))
	hammer(t, len(events), func(i int) {
		codes[i] = postSignedStripeWebhook(server, secRevSecret, events[i]).Code
	})
	for i, c := range codes {
		if c != http.StatusOK {
			t.Errorf("delivery %d: %d, want 200", i, c)
		}
	}
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE stripe_id = 'pi_secrev_race:refund:5000'"); n != 1 {
		t.Errorf("reversal rows for one refund event %d, want 1", n)
	}
	if got := secRevReversed(t, server, brandID); got != 10000 {
		t.Errorf("reversed %d, want exactly the two 5000 deposits", got)
	}
	if bal := mlBalance(t, server, brandID); bal != 0 {
		t.Errorf("balance %d, want 0", bal)
	}
	mlAssertBalanced(t, server, brandID)
}
