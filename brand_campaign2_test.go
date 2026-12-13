package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// PR 171 review round (ChatGPT and Gemini, coordinator decisions A to G).

// Every brand API reply names the brand whose session made it, so the portal
// can drop data that belongs to another signed-in brand (one browser, two
// tabs, a different account). (A)
func TestCampaign_RepliesNameTheBrand(t *testing.T) {
	server := newTestServer(t)
	cookieA, brandA := mlFundedBrand(t, server, "name-a@camp.com", 0)
	cookieB, brandB := mlFundedBrand(t, server, "name-b@camp.com", 0)
	for _, c := range []struct {
		cookie *http.Cookie
		want   int
	}{{cookieA, brandA}, {cookieB, brandB}} {
		for _, h := range []http.HandlerFunc{server.handleBrandFunding, server.handleBrandDeals, server.handleBrandMe} {
			rr := doRequest(h, "GET", "/brand/x", nil, []*http.Cookie{c.cookie})
			if got := rr.Header().Get("X-Groflo-Brand"); got != fmt.Sprint(c.want) {
				t.Errorf("reply names brand %q, want %d", got, c.want)
			}
		}
	}
	if rr := doRequest(server.handleBrandFunding, "GET", "/brand/funding", nil, nil); rr.Header().Get("X-Groflo-Brand") != "" {
		t.Error("a signed-out reply names a brand")
	}
}

// campaignStripe stubs Stripe Checkout and counts the sessions made.
func campaignStripe(t *testing.T, server *Server) *int {
	t.Helper()
	server.config.StripeSecretKey = "sk_test_stub"
	n := new(int)
	stubDefaultClient(t, func(r *http.Request) (*http.Response, error) {
		*n++
		return stubResponse(200, fmt.Sprintf(`{"id":"cs_test_%d","url":"https://checkout.stripe.com/c/pay/cs_test_%d"}`, *n, *n)), nil
	})
	return n
}

func campaignDeposit(server *Server, cookie *http.Cookie, cents, dealID int, key string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/brand/deposit", strings.NewReader(fmt.Sprintf(`{"amount_cents":%d,"deal_id":%d}`, cents, dealID)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	req.AddCookie(cookie)
	rr := httptest.NewRecorder()
	server.handleBrandDeposit(rr, req)
	return rr
}

// One deposit attempt is one key: a replay for the same amount and deal gets
// the same Checkout session; the same key for another deal is refused. (E)
func TestCampaign_DepositReplayMustMatchItsDeal(t *testing.T) {
	server := newTestServer(t)
	sessions := campaignStripe(t, server)
	cookie, brandID := mlFundedBrand(t, server, "replay@camp.com", 0)
	dealA := mlSkuDeal(t, server, brandID, 200, 0)
	dealB := mlSkuDeal(t, server, brandID, 200, 0)
	first := campaignDeposit(server, cookie, 10000, dealA, "attempt-1")
	if first.Code != http.StatusOK {
		t.Fatalf("deposit: %d %s", first.Code, first.Body.String())
	}
	if rr := campaignDeposit(server, cookie, 10000, dealA, "attempt-1"); rr.Code != http.StatusOK || parseJSON(rr)["checkout_url"] != parseJSON(first)["checkout_url"] {
		t.Errorf("replay: %d %s, want the same session", rr.Code, rr.Body.String())
	}
	if rr := campaignDeposit(server, cookie, 10000, dealB, "attempt-1"); rr.Code != http.StatusConflict {
		t.Errorf("same key, other deal: %d, want 409", rr.Code)
	}
	if *sessions != 1 {
		t.Errorf("Checkout sessions made %d, want 1", *sessions)
	}
}

// Checkout carries the attempt: Stripe returns to the deal with it, and the
// payment names it so the webhook can confirm that deposit. (D)
func TestCampaign_CheckoutCarriesTheAttempt(t *testing.T) {
	form := buildDepositCheckoutForm("7", 5000, "https://x.test/brand/", 42, "attempt-9")
	if got := form.Get("success_url"); got != "https://x.test/brand/?deposit=success&deal_id=42&attempt=attempt-9" {
		t.Errorf("success_url %q", got)
	}
	if got := form.Get("payment_intent_data[metadata][deposit_key]"); got != "attempt-9" {
		t.Errorf("deposit_key metadata %q", got)
	}
	if got := buildDepositCheckoutForm("7", 5000, "https://x.test/brand/", 0, "").Get("success_url"); got != "https://x.test/brand/?deposit=success" {
		t.Errorf("success_url without a deal or attempt %q", got)
	}
}

// "Payment received" only once the server has that deposit: the status is
// pending after Checkout and credited once Stripe's webhook lands; another
// brand's attempt is not found. (D)
func TestCampaign_DepositStatusConfirmsThatDeposit(t *testing.T) {
	server := newTestServer(t)
	campaignStripe(t, server)
	server.config.StripeWebhookSecret = "whsec_test"
	cookie, brandID := mlFundedBrand(t, server, "status@camp.com", 0)
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	if rr := campaignDeposit(server, cookie, 10000, dealID, "attempt-s"); rr.Code != http.StatusOK {
		t.Fatalf("deposit: %d %s", rr.Code, rr.Body.String())
	}
	status := func(c *http.Cookie, key string) (int, map[string]interface{}) {
		rr := doRequest(server.handleBrandDepositStatus, "GET", "/brand/deposit-status?key="+key, nil, []*http.Cookie{c})
		return rr.Code, parseJSON(rr)
	}
	if code, body := status(cookie, "attempt-s"); code != 200 || body["status"] != "pending" {
		t.Errorf("before the webhook: %d %v, want pending", code, body)
	}
	payload := stripeWebhookPayloadWithMetadata("pi_status_1", 10000,
		fmt.Sprintf(`{"brand_user_id":"%d","source":"pennyai","deal_id":"%d","deposit_key":"attempt-s"}`, brandID, dealID))
	if rr := postSignedStripeWebhook(server, "whsec_test", payload); rr.Code != 200 {
		t.Fatalf("webhook: %d %s", rr.Code, rr.Body.String())
	}
	if code, body := status(cookie, "attempt-s"); code != 200 || body["status"] != "credited" || body["amount_cents"] != 10000.0 {
		t.Errorf("after the webhook: %d %v, want credited 10000", code, body)
	}
	other, _ := mlFundedBrand(t, server, "status-2@camp.com", 0)
	if code, _ := status(other, "attempt-s"); code != http.StatusNotFound {
		t.Errorf("another brand's attempt: %d, want 404", code)
	}
	if rr := doRequest(server.handleBrandDepositStatus, "GET", "/brand/deposit-status?key=attempt-s", nil, nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("signed out: %d, want 401", rr.Code)
	}
}

// If the Checkout URL cannot be stored, the attempt is released and the
// brand gets an error to retry, never a session the server cannot replay. (E)
func TestCampaign_CheckoutURLStoreFailureReleasesTheAttempt(t *testing.T) {
	server := newTestServer(t)
	campaignStripe(t, server)
	cookie, brandID := mlFundedBrand(t, server, "store-fail@camp.com", 0)
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	server.db.Exec(`CREATE FUNCTION campaign_fail_update() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'store failed'; END $$ LANGUAGE plpgsql`)
	server.db.Exec(`CREATE TRIGGER campaign_fail BEFORE UPDATE ON brand_deposit_requests FOR EACH ROW EXECUTE FUNCTION campaign_fail_update()`)
	if rr := campaignDeposit(server, cookie, 10000, dealID, "attempt-f"); rr.Code != http.StatusInternalServerError {
		t.Errorf("store failure: %d %s, want 500", rr.Code, rr.Body.String())
	}
	if n := mlCount(t, server, "SELECT COUNT(*) FROM brand_deposit_requests WHERE idem_key = 'attempt-f'"); n != 0 {
		t.Errorf("attempt rows %d after a failed store, want 0", n)
	}
	server.db.Exec("DROP TRIGGER campaign_fail ON brand_deposit_requests")
	if rr := campaignDeposit(server, cookie, 10000, dealID, "attempt-f"); rr.Code != http.StatusOK {
		t.Errorf("retry: %d %s, want 200", rr.Code, rr.Body.String())
	}
}

// A proof after the hold lapsed pays from the brand's funds and takes the
// deal budget again (expiry gave it back), pausing the deal when that leaves
// no room for one more swap. (F)
func TestCampaign_LateProofSpendsTheDealBudgetAgain(t *testing.T) {
	server := newTestServer(t)
	cookie, brandID := mlFundedBrand(t, server, "late-budget@camp.com", 5000)
	dealID := mlSkuDeal(t, server, brandID, 200, 550) // one swap is 350
	s := reb10Shoppers(t, server, dealID, 1)[0]
	ev := campaignAccept(t, server, dealID, []reb10Shopper{s})[0]
	campaignExpire(t, server, ev)
	if m := reb10Deal(t, server, dealID); m.spent != 150 {
		t.Fatalf("after expiry the deal spent %d, want 150 (the fee)", m.spent)
	}
	if rr := doRequest(server.handleBrandDeals, "PUT", fmt.Sprintf("/brand/deals/%d", dealID), map[string]string{"status": "active"}, []*http.Cookie{cookie}); rr.Code != http.StatusOK {
		t.Fatalf("resume: %d %s", rr.Code, rr.Body.String())
	}
	campaignSettle(t, server, dealID, s, ev)
	if m := reb10Deal(t, server, dealID); m.spent != 350 {
		t.Errorf("after the late proof the deal spent %d, want 350", m.spent)
	}
	var status string
	server.db.QueryRow("SELECT status FROM brand_deals WHERE id = ?", dealID).Scan(&status)
	if status != "paused" {
		t.Errorf("status %q, want paused: 200 left is under one swap", status)
	}
	mlAssertBalanced(t, server, brandID)
}

// Results count purchases a receipt proved apart from rebates paid, and each
// paid line says whether the brand's funds cover it yet. (F)
func TestCampaign_ProofsApartFromPaymentsAndFundingStatus(t *testing.T) {
	server := newTestServer(t)
	cookie, brandID := mlFundedBrand(t, server, "proven@camp.com", 100000)
	dealID := mlSkuDeal(t, server, brandID, 200, 0)
	sh := reb10Shoppers(t, server, dealID, 6)
	ev := campaignAccept(t, server, dealID, sh)
	for i := 0; i < 5; i++ {
		campaignSettle(t, server, dealID, sh[i], ev[i])
	}
	mlProve(t, server, sh[5].id, dealID, ev[5]) // proven, not settled yet
	_, raw := campaignGet(t, server, cookie, dealID)
	// Spent: six $1.50 fees and five $2.00 rebates, over six proven purchases.
	for k, v := range map[string]interface{}{"accepted": 6.0, "proven": 6.0, "paid": 5.0, "cost_per_proven_cents": 317.0} {
		if raw[k] != v {
			t.Errorf("%s = %v, want %v", k, raw[k], v)
		}
	}

	// A brand with no deposits owes the rebate it paid from its hold.
	owing, owingID := mlFundedBrand(t, server, "owing@camp.com", 0)
	owingDeal := mlSkuDeal(t, server, owingID, 200, 0)
	o := reb10Shoppers(t, server, owingDeal, 1)[0]
	oev := campaignAccept(t, server, owingDeal, []reb10Shopper{o})[0]
	campaignSettle(t, server, owingDeal, o, oev)
	st, _ := campaignGet(t, server, owing, owingDeal)
	if len(st.Lines) == 0 || st.Lines[0].Kind != "paid" || !st.Lines[0].Owed {
		t.Errorf("unfunded payment line %+v, want owed", st.Lines)
	}
	server.creditTestDeposit(fmt.Sprint(owingID), 5000)
	if st, _ = campaignGet(t, server, owing, owingDeal); len(st.Lines) == 0 || st.Lines[0].Owed {
		t.Errorf("payment line still owed after a deposit covers it: %+v", st.Lines)
	}
}
