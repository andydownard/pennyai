package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"
)

// Brand campaign page (lane brand-campaign-page): GET /brand/statement?deal_id=N
// carries what the portal's deal page shows. The swap fee and the rebate cap
// one swap holds now (billing line, shopper preview). One line per money event,
// with what it did to the brand's funds (statement). Results whose counts
// under five shoppers are withheld. Whether new swaps are paused for funds.

type campaignLine struct {
	Kind          string `json:"kind"`
	AcceptanceID  int    `json:"acceptance_id"`
	CreatedAt     string `json:"created_at"`
	FeeCents      int    `json:"fee_cents"`
	HeldCents     int    `json:"held_cents"`
	PaidCents     int    `json:"paid_cents"`
	ReleasedCents int    `json:"released_cents"`
	Late          bool   `json:"late"`
	Owed          bool   `json:"owed"`
	ChangeCents   int    `json:"change_cents"`
}

type campaignStatement struct {
	DealID             int            `json:"deal_id"`
	DepositedCents     int            `json:"deposited_cents"`
	SpentCents         int            `json:"spent_cents"`
	HeldCents          int            `json:"held_cents"`
	SwapFeeCents       int            `json:"swap_fee_cents"`
	HoldCapCents       int            `json:"hold_cap_cents"`
	Funded             bool           `json:"funded"`
	PausedForFunds     bool           `json:"paused_for_funds"`
	OutOfBudget        bool           `json:"out_of_budget"`
	ReceiptBy          string         `json:"receipt_by"`
	Accepted           *int           `json:"accepted"`
	Proven             *int           `json:"proven"`
	CostPerProvenCents *int           `json:"cost_per_proven_cents"`
	Lines              []campaignLine `json:"lines"`
}

// campaignGet reads the deal's statement as the signed-in brand; raw keeps the
// JSON as sent, so a withheld count can be told apart from a missing one.
func campaignGet(t *testing.T, server *Server, cookie *http.Cookie, dealID int) (st campaignStatement, raw map[string]interface{}) {
	t.Helper()
	rr := doRequest(server.handleBrandStatement, "GET", fmt.Sprintf("/brand/statement?deal_id=%d", dealID), nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("statement for deal %d: %d %s", dealID, rr.Code, rr.Body.String())
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode statement: %v", err)
	}
	return st, parseJSON(rr)
}

// campaignAccept accepts each shopper's swap and returns their acceptance ids.
func campaignAccept(t *testing.T, server *Server, dealID int, shoppers []reb10Shopper) []int {
	t.Helper()
	ids := make([]int, len(shoppers))
	for i, s := range shoppers {
		if code, body := reb10Accept(server, dealID, s); code != http.StatusCreated {
			t.Fatalf("accept %d: %d %v", i, code, body)
		}
		ids[i] = mlEventID(t, server, dealID, s.id)
	}
	return ids
}

// campaignSettle proves shopper s's purchase and settles it from the hold.
func campaignSettle(t *testing.T, server *Server, dealID int, s reb10Shopper, ev int) {
	t.Helper()
	mlProve(t, server, s.id, dealID, ev)
	server.onSwapPurchaseProven(s.id, ev)
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_transactions WHERE swap_event_id = ? AND type = 'rebate_paid'", ev); n != 1 {
		t.Fatalf("acceptance %d not settled", ev)
	}
}

// campaignExpire lets acceptance ev's hold lapse with no receipt.
func campaignExpire(t *testing.T, server *Server, ev int) {
	t.Helper()
	server.db.Exec("UPDATE brand_transactions SET hold_expires_at = NOW() - INTERVAL '1 minute' WHERE swap_event_id = ? AND type = 'rebate_hold'", ev)
	if n := server.releaseExpiredLedgerHolds(0); n != 1 {
		t.Fatalf("expiry released %d holds, want 1", n)
	}
}

// campaignCheckLines compares the lines (dates aside) and checks each date is
// RFC 3339, which every browser parses.
func campaignCheckLines(t *testing.T, got, want []campaignLine) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("lines %d, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if _, err := time.Parse(time.RFC3339, got[i].CreatedAt); err != nil {
			t.Errorf("line %d date %q is not RFC 3339", i, got[i].CreatedAt)
		}
		got[i].CreatedAt = ""
		if got[i] != want[i] {
			t.Errorf("line %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func campaignSum(lines []campaignLine) int {
	sum := 0
	for _, l := range lines {
		sum += l.ChangeCents
	}
	return sum
}

// Each money event is one line, newest first: a deposit, an acceptance (fee
// plus hold), a proof paid from its hold, and a hold released with no receipt.
// The changes add up to what the deal's entries derive.
func TestCampaign_StatementOneLinePerMoneyEvent(t *testing.T) {
	server := newTestServer(t)
	cookie, brandID := mlFundedBrand(t, server, "lines@camp.com", 0)
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	if err := server.creditTestDepositToDeal(fmt.Sprint(brandID), 5000, dealID); err != nil {
		t.Fatalf("deposit: %v", err)
	}
	sh := reb10Shoppers(t, server, dealID, 3)
	ev := campaignAccept(t, server, dealID, sh)
	campaignSettle(t, server, dealID, sh[0], ev[0])
	campaignExpire(t, server, ev[1])

	st, _ := campaignGet(t, server, cookie, dealID)
	campaignCheckLines(t, st.Lines, []campaignLine{
		{Kind: "released", AcceptanceID: ev[1], HeldCents: 200, ReleasedCents: 200, ChangeCents: 200},
		{Kind: "paid", AcceptanceID: ev[0], HeldCents: 200, PaidCents: 200, ChangeCents: 0},
		{Kind: "accepted", AcceptanceID: ev[2], FeeCents: 150, HeldCents: 200, ChangeCents: -350},
		{Kind: "accepted", AcceptanceID: ev[1], FeeCents: 150, HeldCents: 200, ChangeCents: -350},
		{Kind: "accepted", AcceptanceID: ev[0], FeeCents: 150, HeldCents: 200, ChangeCents: -350},
		{Kind: "deposit", ChangeCents: 5000},
	})
	if sum := campaignSum(st.Lines); sum != 4150 || sum != st.DepositedCents-st.SpentCents-st.HeldCents {
		t.Errorf("lines add up to %d; entries derive %d - %d - %d, want 4150", sum, st.DepositedCents, st.SpentCents, st.HeldCents)
	}
	if st.SwapFeeCents != 150 || st.HoldCapCents != 200 {
		t.Errorf("swap fee %d, hold cap %d; want 150 and the discount 200", st.SwapFeeCents, st.HoldCapCents)
	}
	// The entries stay in the reply for callers that read them: the deposit,
	// a fee and a hold per acceptance, the proof's payment and release, and
	// the expiry's release.
	if rr := doRequest(server.handleBrandStatement, "GET", fmt.Sprintf("/brand/statement?deal_id=%d", dealID), nil, []*http.Cookie{cookie}); len(parseJSON(rr)["entries"].([]interface{})) != 10 {
		t.Errorf("entries changed: %s", rr.Body.String())
	}
}

// A partial rebate (fully_free, the receipt price under the cap) pays what was
// proven and returns the rest: one line, the rest as a credit.
func TestCampaign_PartialRebateReleasesTheRest(t *testing.T) {
	server := newTestServer(t)
	cookie, brandID := mlFundedBrand(t, server, "partial@camp.com", 5000)
	dealID := createFullyFreeDeal(t, server, "Acme", "Acme Organic Milk", "milk", 500, 6000)
	server.db.Exec("UPDATE brand_deals SET brand_user_id = ? WHERE id = ?", brandID, dealID)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	ev := campaignAccept(t, server, dealID, []reb10Shopper{s})[0]
	if st, _ := campaignGet(t, server, cookie, dealID); st.HoldCapCents != 500 || st.SwapFeeCents != 150 {
		t.Errorf("hold cap %d, fee %d; want the max rebate 500 and 150", st.HoldCapCents, st.SwapFeeCents)
	}
	rebateID := reb10RebateID(t, server, dealID, s.id)
	seedVerifiedReceiptClaim(t, server, s.id, rebateID, 300)
	if code, body := reb10Verify(server, rebateID, s); code != http.StatusOK {
		t.Fatalf("verify: %d %v", code, body)
	}
	st, _ := campaignGet(t, server, cookie, dealID)
	campaignCheckLines(t, st.Lines, []campaignLine{
		{Kind: "paid", AcceptanceID: ev, HeldCents: 500, PaidCents: 300, ReleasedCents: 200, ChangeCents: 200},
		{Kind: "accepted", AcceptanceID: ev, FeeCents: 150, HeldCents: 500, ChangeCents: -650},
	})
	if sum := campaignSum(st.Lines); sum != -450 || sum != st.DepositedCents-st.SpentCents-st.HeldCents {
		t.Errorf("lines add up to %d, want -450 (fee 150 + rebate 300)", sum)
	}
}

// A proof after the hold lapsed is paid from the brand's funds: the release
// keeps its own line and the payment is a late debit.
func TestCampaign_LateProofPaidFromFunds(t *testing.T) {
	server := newTestServer(t)
	cookie, brandID := mlFundedBrand(t, server, "late@camp.com", 5000)
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	s := reb10Shoppers(t, server, dealID, 1)[0]
	ev := campaignAccept(t, server, dealID, []reb10Shopper{s})[0]
	campaignExpire(t, server, ev)
	campaignSettle(t, server, dealID, s, ev)

	st, _ := campaignGet(t, server, cookie, dealID)
	campaignCheckLines(t, st.Lines, []campaignLine{
		{Kind: "paid", AcceptanceID: ev, HeldCents: 200, PaidCents: 200, Late: true, ChangeCents: -200},
		{Kind: "released", AcceptanceID: ev, HeldCents: 200, ReleasedCents: 200, ChangeCents: 200},
		{Kind: "accepted", AcceptanceID: ev, FeeCents: 150, HeldCents: 200, ChangeCents: -350},
	})
	if sum := campaignSum(st.Lines); sum != -350 || sum != st.DepositedCents-st.SpentCents-st.HeldCents {
		t.Errorf("lines add up to %d, want -350 (fee 150 + rebate 200)", sum)
	}
	mlAssertBalanced(t, server, brandID)
}

// Results come from the ledger: acceptances (one fee each), purchases a
// receipt proved (one payment each), and cost per proven purchase. A count
// under five shoppers is withheld as null, and so is what derives from it.
func TestCampaign_ResultsWithholdCountsUnderFiveShoppers(t *testing.T) {
	server := newTestServer(t)
	cookie, brandID := mlFundedBrand(t, server, "floor@camp.com", 100000)
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	check := func(step string, accepted, proven, cost interface{}) {
		t.Helper()
		_, raw := campaignGet(t, server, cookie, dealID)
		for k, want := range map[string]interface{}{"accepted": accepted, "proven": proven, "cost_per_proven_cents": cost} {
			got, ok := raw[k]
			if !ok {
				t.Errorf("%s: %s missing from the reply", step, k)
			} else if got != want {
				t.Errorf("%s: %s = %v, want %v", step, k, got, want)
			}
		}
	}
	// Nothing to hide before anyone swaps.
	check("no acceptances", 0.0, 0.0, nil)

	sh := reb10Shoppers(t, server, dealID, 5)
	ev := campaignAccept(t, server, dealID, sh[:4])
	check("four acceptances", nil, nil, nil)

	ev = append(ev, campaignAccept(t, server, dealID, sh[4:])...)
	check("five acceptances", 5.0, 0.0, nil)

	for i := 0; i < 4; i++ {
		campaignSettle(t, server, dealID, sh[i], ev[i])
	}
	check("four proven", 5.0, nil, nil)

	campaignSettle(t, server, dealID, sh[4], ev[4])
	// Spent: five $1.50 fees and five $2.00 rebates, over five purchases.
	check("five proven", 5.0, 5.0, 350.0)
}

// New swaps pause for funds only with BRAND_FUNDS_REQUIRED on. Off, an
// unfunded deal keeps running and the brand owes.
func TestCampaign_PausedForFundsOnlyWithTheGate(t *testing.T) {
	server := newTestServer(t)
	server.config.BrandFundsRequired = true
	cookie, brandID := mlFundedBrand(t, server, "gate@camp.com", 300) // fee 150 + cap 200 = 350
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	if st, _ := campaignGet(t, server, cookie, dealID); st.Funded || !st.PausedForFunds {
		t.Errorf("funds 300 under one swap 350: funded %v, paused %v; want false, true", st.Funded, st.PausedForFunds)
	}
	server.creditTestDeposit(fmt.Sprint(brandID), 50)
	if st, _ := campaignGet(t, server, cookie, dealID); !st.Funded || st.PausedForFunds {
		t.Errorf("funds cover one swap: funded %v, paused %v; want true, false", st.Funded, st.PausedForFunds)
	}

	server.config.BrandFundsRequired = false
	other, otherID := mlFundedBrand(t, server, "nogate@camp.com", 0)
	otherDeal := mlSkuDeal(t, server, otherID, 200, 0)
	if st, _ := campaignGet(t, server, other, otherDeal); st.Funded || st.PausedForFunds {
		t.Errorf("gate off: funded %v, paused %v; want false, false", st.Funded, st.PausedForFunds)
	}
}

// A deal whose budget has no room for one more swap says so, whatever its
// status: the accept that used it up pauses it, and Resume alone (allowed)
// would not restart it. Raising the budget does.
func TestCampaign_OutOfBudgetUntilTheBudgetIsRaised(t *testing.T) {
	server := newTestServer(t)
	cookie, brandID := mlFundedBrand(t, server, "budget@camp.com", 5000)
	dealID := mlSkuDeal(t, server, brandID, 200, 350) // room for one swap: fee 150 + hold 200
	if st, _ := campaignGet(t, server, cookie, dealID); st.OutOfBudget {
		t.Error("out of budget before any swap")
	}
	campaignAccept(t, server, dealID, reb10Shoppers(t, server, dealID, 1))
	if st, _ := campaignGet(t, server, cookie, dealID); !st.OutOfBudget {
		t.Error("budget used up, but not out of budget")
	}
	if rr := doRequest(server.handleBrandDeals, "PUT", fmt.Sprintf("/brand/deals/%d", dealID), map[string]string{"status": "active"}, []*http.Cookie{cookie}); rr.Code != http.StatusOK {
		t.Fatalf("resume: %d %s", rr.Code, rr.Body.String())
	}
	if st, _ := campaignGet(t, server, cookie, dealID); !st.OutOfBudget {
		t.Error("resumed with no budget left, but not out of budget")
	}
	server.db.Exec("UPDATE brand_deals SET total_budget_cents = 1000 WHERE id = ?", dealID)
	if st, _ := campaignGet(t, server, cookie, dealID); st.OutOfBudget {
		t.Error("budget raised, still out of budget")
	}
}

// The shopper preview's "Add it by" is the deadline a shopper who swaps now
// would see (swapReceiptBy, the rule the shopper's card uses): the deal's
// receipt window, never after the deal ends.
func TestCampaign_PreviewReceiptDeadline(t *testing.T) {
	server := newTestServer(t)
	cookie, brandID := mlFundedBrand(t, server, "deadline@camp.com", 0)
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	near := func(got string, want time.Time) {
		t.Helper()
		at, err := time.Parse(time.RFC3339, got)
		if err != nil || at.Sub(want) > time.Minute || want.Sub(at) > time.Minute {
			t.Errorf("receipt_by %q (%v), want about %s", got, err, want.Format(time.RFC3339))
		}
	}
	st, _ := campaignGet(t, server, cookie, dealID)
	near(st.ReceiptBy, time.Now().Add(7*24*time.Hour)) // the default 7-day window

	ends := time.Now().UTC().Add(2 * 24 * time.Hour).Truncate(time.Second)
	server.db.Exec("UPDATE brand_deals SET ends_at = ? WHERE id = ?", ends.Format(time.RFC3339), dealID)
	st, _ = campaignGet(t, server, cookie, dealID)
	near(st.ReceiptBy, ends)
}

// A statement shows one deal of one brand: another deal's money stays off it,
// and another brand, a signed-out caller and a bad id get nothing.
func TestCampaign_StatementIsOneDealOfOneBrand(t *testing.T) {
	server := newTestServer(t)
	cookie, brandID := mlFundedBrand(t, server, "scope@camp.com", 5000)
	dealA := mlSkuDeal(t, server, brandID, 200, 0)
	dealB := mlSkuDeal(t, server, brandID, 300, 0)
	evA := campaignAccept(t, server, dealA, reb10Shoppers(t, server, dealA, 1))[0]
	campaignAccept(t, server, dealB, reb10Shoppers(t, server, dealB, 1))
	if err := server.creditTestDepositToDeal(fmt.Sprint(brandID), 6000, dealB); err != nil {
		t.Fatalf("deposit: %v", err)
	}
	st, _ := campaignGet(t, server, cookie, dealA)
	campaignCheckLines(t, st.Lines, []campaignLine{
		{Kind: "accepted", AcceptanceID: evA, FeeCents: 150, HeldCents: 200, ChangeCents: -350},
	})

	other, _ := mlFundedBrand(t, server, "scope2@camp.com", 0)
	if rr := doRequest(server.handleBrandStatement, "GET", fmt.Sprintf("/brand/statement?deal_id=%d", dealA), nil, []*http.Cookie{other}); rr.Code != http.StatusNotFound {
		t.Errorf("another brand's statement: %d, want 404", rr.Code)
	}
	if rr := doRequest(server.handleBrandStatement, "GET", fmt.Sprintf("/brand/statement?deal_id=%d", dealA), nil, nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("signed out: %d, want 401", rr.Code)
	}
	if rr := doRequest(server.handleBrandStatement, "GET", "/brand/statement?deal_id=x", nil, []*http.Cookie{cookie}); rr.Code != http.StatusBadRequest {
		t.Errorf("bad deal id: %d, want 400", rr.Code)
	}
}

// Add funds on a deal's page returns from Stripe Checkout to that deal.
func TestCampaign_CheckoutReturnsToTheDeal(t *testing.T) {
	form := buildDepositCheckoutForm("7", 5000, "https://x.test/brand/", 42, "")
	if got := form.Get("success_url"); got != "https://x.test/brand/?deposit=success&deal_id=42" {
		t.Errorf("success_url %q", got)
	}
	if got := form.Get("cancel_url"); got != "https://x.test/brand/?deposit=cancel&deal_id=42" {
		t.Errorf("cancel_url %q", got)
	}
	plain := buildDepositCheckoutForm("7", 5000, "https://x.test/brand/", 0, "")
	if got := plain.Get("success_url"); got != "https://x.test/brand/?deposit=success" {
		t.Errorf("success_url without a deal %q", got)
	}
	if got := plain.Get("cancel_url"); got != "https://x.test/brand/?deposit=cancel" {
		t.Errorf("cancel_url without a deal %q", got)
	}
}

// The boot gap check counts a hold once whether a proof paid from it, expiry
// released it, or a proof was paid late; a real gap is still found.
func TestLedger_GapCheckCountsEachHoldOnce(t *testing.T) {
	server := newTestServer(t)
	_, brandID := mlFundedBrand(t, server, "gaps@camp.com", 5000)
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	sh := reb10Shoppers(t, server, dealID, 3)
	ev := campaignAccept(t, server, dealID, sh)
	campaignSettle(t, server, dealID, sh[0], ev[0])
	campaignExpire(t, server, ev[1])
	campaignExpire(t, server, ev[2])
	campaignSettle(t, server, dealID, sh[2], ev[2])
	mlAssertBalanced(t, server, brandID)
	if n := server.logLedgerGaps(); n != 0 {
		t.Errorf("gaps %d on balanced books, want 0", n)
	}
	server.db.Exec("UPDATE brand_balance SET balance_cents = balance_cents + 1 WHERE brand_user_id = ?", brandID)
	if n := server.logLedgerGaps(); n != 1 {
		t.Errorf("gaps %d after a 1 cent drift, want 1", n)
	}
}
