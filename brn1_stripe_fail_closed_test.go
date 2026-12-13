package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// BRN-1: the Stripe webhook and /brand/deposit fail closed when the Stripe
// secrets are unset. Only TEST_MODE (refused on Railway) keeps the unsigned
// webhook and the free deposit credit.

// postSignedStripeWebhook delivers payload to handleStripeWebhook signed with
// secret, the way Stripe does.
func postSignedStripeWebhook(server *Server, secret, payload string) *httptest.ResponseRecorder {
	now := time.Now().Unix()
	req := httptest.NewRequest("POST", "/brand/stripe-webhook", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Stripe-Signature", fmt.Sprintf("t=%d,v1=%s", now, stripeSig(secret, now, payload)))
	rr := httptest.NewRecorder()
	server.handleStripeWebhook(rr, req)
	return rr
}

// stripeWebhookPayloadWithMetadata builds a payment_intent.succeeded event
// whose metadata object is given verbatim.
func stripeWebhookPayloadWithMetadata(piID string, amountCents int, metadata string) string {
	return fmt.Sprintf(`{"type":"payment_intent.succeeded","data":{"object":{"id":%q,"amount":%d,"metadata":%s}}}`,
		piID, amountCents, metadata)
}

func TestStripeWebhook_NoSecret_Rejects(t *testing.T) {
	server := newTestServer(t) // TestMode false, no webhook secret
	_, brandUserID := brandRegister(t, server, "nosecret@brand.com", "password1234", "NoSecretCo")

	req := httptest.NewRequest("POST", "/brand/stripe-webhook",
		strings.NewReader(stripeWebhookPayload("pi_nosecret_1", 25000, brandUserID)))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	server.handleStripeWebhook(rr, req)

	if rr.Code != http.StatusServiceUnavailable {
		t.Errorf("unsigned webhook with no secret: got %d, want 503", rr.Code)
	}
	if b := brandBalance(t, server, brandUserID); b != 0 {
		t.Errorf("balance credited by an unsigned webhook: %d", b)
	}
	if n := brandTxnCount(t, server, brandUserID); n != 0 {
		t.Errorf("ledger rows written by an unsigned webhook: %d", n)
	}
}

func TestStripeWebhook_SignedButWrongSource_NoCredit(t *testing.T) {
	server := newTestServer(t)
	server.config.StripeWebhookSecret = "whsec_test"
	_, brandUserID := brandRegister(t, server, "wrongsrc@brand.com", "password1234", "WrongSrcCo")

	cases := map[string]string{
		"other source":   fmt.Sprintf(`{"brand_user_id":"%d","source":"other"}`, brandUserID),
		"missing source": fmt.Sprintf(`{"brand_user_id":"%d"}`, brandUserID),
	}
	i := 0
	for name, md := range cases {
		i++
		payload := stripeWebhookPayloadWithMetadata(fmt.Sprintf("pi_wrongsrc_%d", i), 25000, md)
		rr := postSignedStripeWebhook(server, "whsec_test", payload)
		if rr.Code != http.StatusOK {
			t.Errorf("%s: got %d, want 200 (acknowledge, do not retry)", name, rr.Code)
		}
	}
	if b := brandBalance(t, server, brandUserID); b != 0 {
		t.Errorf("balance credited from a non-pennyai payment: %d", b)
	}
	if n := brandTxnCount(t, server, brandUserID); n != 0 {
		t.Errorf("ledger rows from a non-pennyai payment: %d", n)
	}
}

func TestStripeWebhook_SignedPennyaiSource_CreditsOnce(t *testing.T) {
	server := newTestServer(t)
	server.config.StripeWebhookSecret = "whsec_test"
	_, brandUserID := brandRegister(t, server, "pennyaisrc@brand.com", "password1234", "PennyaiSrcCo")
	_, otherID := brandRegister(t, server, "other@brand.com", "password1234", "OtherCo")

	payload := stripeWebhookPayload("pi_pennyai_1", 25000, brandUserID)
	for i := 0; i < 2; i++ {
		rr := postSignedStripeWebhook(server, "whsec_test", payload)
		if rr.Code != http.StatusOK {
			t.Fatalf("delivery %d: got %d, want 200: %s", i, rr.Code, rr.Body.String())
		}
	}
	if b := brandBalance(t, server, brandUserID); b != 25000 {
		t.Errorf("balance = %d, want 25000 (credited exactly once)", b)
	}
	if n := brandTxnCount(t, server, brandUserID); n != 1 {
		t.Errorf("ledger rows = %d, want 1", n)
	}
	if b := brandBalance(t, server, otherID); b != 0 {
		t.Errorf("another brand was credited: %d", b)
	}
}

func TestStripeWebhook_SecretSet_UnsignedRejected(t *testing.T) {
	server := newTestServer(t)
	server.config.StripeWebhookSecret = "whsec_test"
	_, brandUserID := brandRegister(t, server, "unsigned@brand.com", "password1234", "UnsignedCo")

	req := httptest.NewRequest("POST", "/brand/stripe-webhook",
		strings.NewReader(stripeWebhookPayload("pi_unsigned_1", 25000, brandUserID)))
	rr := httptest.NewRecorder()
	server.handleStripeWebhook(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("unsigned webhook with secret set: got %d, want 400", rr.Code)
	}
	if b := brandBalance(t, server, brandUserID); b != 0 {
		t.Errorf("balance credited: %d", b)
	}
}

func TestBrandDeposit_NoStripeKey_NotTestMode_Refused(t *testing.T) {
	server := newTestServer(t) // TestMode false, no StripeSecretKey
	cookie, id := brandRegister(t, server, "nokey@brand.com", "password1234", "NoKeyCo")

	for i := 0; i < 2; i++ {
		rr := doRequest(server.handleBrandDeposit, "POST", "/brand/deposit", map[string]int{"amount_cents": 10000}, []*http.Cookie{cookie})
		if rr.Code != http.StatusServiceUnavailable {
			t.Errorf("attempt %d: got %d, want 503", i, rr.Code)
		}
		if msg, _ := parseJSON(rr)["error"].(string); msg == "" {
			t.Errorf("attempt %d: want a JSON error, got %s", i, rr.Body.String())
		}
	}
	if b := brandBalance(t, server, id); b != 0 {
		t.Errorf("balance credited without payment: %d", b)
	}
	if n := brandTxnCount(t, server, id); n != 0 {
		t.Errorf("ledger rows written without payment: %d", n)
	}
}

func TestBrandDeposit_TestModeFallback_Atomic(t *testing.T) {
	server := newTestServer(t)
	server.config.TestMode = true
	cookie, id := brandRegister(t, server, "fallback@brand.com", "password1234", "FallbackCo")
	_, otherID := brandRegister(t, server, "fallback-other@brand.com", "password1234", "FallbackOtherCo")

	for i := 0; i < 2; i++ {
		rr := doRequest(server.handleBrandDeposit, "POST", "/brand/deposit", map[string]int{"amount_cents": 6000}, []*http.Cookie{cookie})
		if rr.Code != http.StatusOK {
			t.Fatalf("deposit %d: got %d: %s", i, rr.Code, rr.Body.String())
		}
	}
	// The fallback is a test-only credit: each call is a new deposit.
	if b := brandBalance(t, server, id); b != 12000 {
		t.Errorf("balance = %d, want 12000", b)
	}
	if n := brandTxnCount(t, server, id); n != 2 {
		t.Errorf("ledger rows = %d, want 2", n)
	}
	if b := brandBalance(t, server, otherID); b != 0 {
		t.Errorf("another brand was credited: %d", b)
	}

	rr := doRequest(server.handleBrandDeposit, "POST", "/brand/deposit", map[string]int{"amount_cents": 6000}, nil)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("no session: got %d, want 401", rr.Code)
	}
}

// A brand with no balance row yet still gets its test credit: the ledger row
// never lands without the matching balance credit.
func TestBrandDeposit_TestModeFallback_NoBalanceRowStillCredits(t *testing.T) {
	server := newTestServer(t)
	server.config.TestMode = true
	cookie, id := brandRegister(t, server, "fallback-nobal@brand.com", "password1234", "NoBalFallbackCo")
	if _, err := server.db.Exec("DELETE FROM brand_balance WHERE brand_user_id = ?", id); err != nil {
		t.Fatalf("removing balance row: %v", err)
	}

	rr := doRequest(server.handleBrandDeposit, "POST", "/brand/deposit", map[string]int{"amount_cents": 6000}, []*http.Cookie{cookie})
	if rr.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", rr.Code, rr.Body.String())
	}
	if b := brandBalance(t, server, id); b != 6000 {
		t.Errorf("balance = %d, want 6000", b)
	}
	if n := brandTxnCount(t, server, id); n != 1 {
		t.Errorf("ledger rows = %d, want 1", n)
	}
}

// Deposit attempts are rate limited per brand on the server; a blocked
// attempt credits nothing and another brand keeps its own allowance.
func TestBrandDeposit_RateLimitedPerBrand(t *testing.T) {
	server := newTestServer(t)
	server.config.TestMode = true
	cookieA, idA := brandRegister(t, server, "rl-a@brand.com", "password1234", "RateA Co")
	cookieB, idB := brandRegister(t, server, "rl-b@brand.com", "password1234", "RateB Co")

	for i := 0; i < brandDepositMax; i++ {
		rr := doRequest(server.handleBrandDeposit, "POST", "/brand/deposit", map[string]int{"amount_cents": 5000}, []*http.Cookie{cookieA})
		if rr.Code != http.StatusOK {
			t.Fatalf("attempt %d: got %d, want 200", i, rr.Code)
		}
	}
	rr := doRequest(server.handleBrandDeposit, "POST", "/brand/deposit", map[string]int{"amount_cents": 5000}, []*http.Cookie{cookieA})
	if rr.Code != http.StatusTooManyRequests {
		t.Errorf("attempt over the limit: got %d, want 429", rr.Code)
	}
	if b := brandBalance(t, server, idA); b != 5000*brandDepositMax {
		t.Errorf("A balance = %d, want %d", b, 5000*brandDepositMax)
	}
	if n := brandTxnCount(t, server, idA); n != brandDepositMax {
		t.Errorf("A ledger rows = %d, want %d", n, brandDepositMax)
	}

	rr = doRequest(server.handleBrandDeposit, "POST", "/brand/deposit", map[string]int{"amount_cents": 5000}, []*http.Cookie{cookieB})
	if rr.Code != http.StatusOK {
		t.Errorf("B shares A's limit: got %d, want 200", rr.Code)
	}
	if b := brandBalance(t, server, idB); b != 5000 {
		t.Errorf("B balance = %d, want 5000", b)
	}
}
