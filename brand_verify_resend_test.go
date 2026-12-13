package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// PR 158 review follow-ups: an unverified brand can ask for the verify email
// again (authenticated, rate-limited, deduplicated), the public signed
// unsubscribe is rate-limited before any lookup, every X-Forwarded-For field
// is read, and deal prices are validated on the server.

// verifyEmails counts SendGrid requests that carry a verify link.
func verifyEmails(t *testing.T, calls *[]sendGridCall) int {
	t.Helper()
	n := 0
	for _, c := range *calls {
		if strings.Contains(string(c.body), "/brand/verify?token=") {
			n++
		}
	}
	return n
}

func resend(server *Server, cookie *http.Cookie) *httptest.ResponseRecorder {
	var cookies []*http.Cookie
	if cookie != nil {
		cookies = []*http.Cookie{cookie}
	}
	return doRequest(server.handleBrandVerifyResend, "POST", "/brand/verify/resend", nil, cookies)
}

// backdateVerifySent moves the last verify email past the dedup window.
func backdateVerifySent(t *testing.T, server *Server, id int) {
	t.Helper()
	if _, err := server.db.Exec("UPDATE brand_users SET verify_sent_at = NOW() - INTERVAL '11 minutes' WHERE id = ?", id); err != nil {
		t.Fatalf("backdate verify_sent_at: %v", err)
	}
}

func TestBrandVerifyResend_RequiresSession(t *testing.T) {
	server := newTestServer(t)
	if rr := resend(server, nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("no session: got %d, want 401", rr.Code)
	}
	if rr := resend(server, &http.Cookie{Name: "brand_session", Value: "not-a-session"}); rr.Code != http.StatusUnauthorized {
		t.Fatalf("bad session: got %d, want 401", rr.Code)
	}
}

func TestBrandVerifyResend_RejectsGet(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := brandRegister(t, server, "get@brand.com", "password1234", "Get Co")
	rr := doRequest(server.handleBrandVerifyResend, "GET", "/brand/verify/resend", nil, []*http.Cookie{cookie})
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: got %d, want 405", rr.Code)
	}
}

// Registration counts as the first send, so an immediate resend is refused;
// once the window passes, one more email goes out with the same token.
func TestBrandVerifyResend_DedupedThenSendsOnce(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "SG.test-key"
	calls, mu := sendGridStub(t, http.StatusAccepted, 0)
	cookie, id := brandRegister(t, server, "resend@brand.com", "password1234", "Resend Co")

	if rr := resend(server, cookie); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("resend right after sign-up: got %d, want 429: %s", rr.Code, rr.Body.String())
	}
	backdateVerifySent(t, server, id)
	rr := resend(server, cookie)
	if rr.Code != http.StatusOK {
		t.Fatalf("resend after the window: got %d, want 200: %s", rr.Code, rr.Body.String())
	}
	if body := parseJSON(rr); body["sent"] != true {
		t.Fatalf("resend body = %v, want sent: true", body)
	}
	if rr := resend(server, cookie); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("second resend at once: got %d, want 429", rr.Code)
	}

	mu.Lock()
	defer mu.Unlock()
	if n := verifyEmails(t, calls); n != 2 {
		t.Fatalf("verify emails = %d (sign-up + one resend), want 2", n)
	}
	last := decodeSendGrid(t, (*calls)[len(*calls)-1].body)
	if !strings.Contains(last.html(), "/brand/verify?token="+brandVerifyToken(t, server, id)) {
		t.Fatal("resent email does not carry the account's verify link")
	}
}

func TestBrandVerifyResend_ConcurrentClicksSendOnce(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "SG.test-key"
	calls, mu := sendGridStub(t, http.StatusAccepted, 0)
	cookie, id := brandRegister(t, server, "race@brand.com", "password1234", "Race Co")
	backdateVerifySent(t, server, id)

	hammer(t, 5, func(int) { resend(server, cookie) })

	mu.Lock()
	defer mu.Unlock()
	if n := verifyEmails(t, calls); n != 2 {
		t.Fatalf("verify emails after 5 parallel resends = %d, want 2 (sign-up + one)", n)
	}
}

func TestBrandVerifyResend_HourlyCapPerAccount(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "SG.test-key"
	calls, mu := sendGridStub(t, http.StatusAccepted, 0)
	cookie, id := brandRegister(t, server, "cap@brand.com", "password1234", "Cap Co")

	for i := 0; i < brandVerifyResendMax; i++ {
		backdateVerifySent(t, server, id)
		if rr := resend(server, cookie); rr.Code != http.StatusOK {
			t.Fatalf("resend %d: got %d, want 200: %s", i+1, rr.Code, rr.Body.String())
		}
	}
	backdateVerifySent(t, server, id)
	if rr := resend(server, cookie); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("resend over the hourly cap: got %d, want 429", rr.Code)
	}
	mu.Lock()
	defer mu.Unlock()
	if n := verifyEmails(t, calls); n != 1+brandVerifyResendMax {
		t.Fatalf("verify emails = %d, want %d", n, 1+brandVerifyResendMax)
	}
}

func TestBrandVerifyResend_AlreadyVerifiedSendsNothing(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "SG.test-key"
	calls, mu := sendGridStub(t, http.StatusAccepted, 0)
	cookie, id := brandRegister(t, server, "done@brand.com", "password1234", "Done Co")
	markBrandVerified(t, server, id)
	backdateVerifySent(t, server, id)

	rr := resend(server, cookie)
	if rr.Code != http.StatusOK {
		t.Fatalf("verified account: got %d, want 200", rr.Code)
	}
	if body := parseJSON(rr); body["already_verified"] != true || body["sent"] == true {
		t.Fatalf("verified account body = %v, want already_verified and not sent", body)
	}
	mu.Lock()
	defer mu.Unlock()
	if n := verifyEmails(t, calls); n != 1 {
		t.Fatalf("verify emails = %d, want only the sign-up one", n)
	}
}

// Without SendGrid nothing is sent and the window is not used up, so the
// brand can try again once email works.
func TestBrandVerifyResend_NoSendGridKeyKeepsWindow(t *testing.T) {
	server := newTestServer(t)
	cookie, id := brandRegister(t, server, "nokey@brand.com", "password1234", "NoKey Co")
	backdateVerifySent(t, server, id)
	if rr := resend(server, cookie); rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("no key: got %d, want 503", rr.Code)
	}
	var recent int
	server.db.QueryRow("SELECT COUNT(*) FROM brand_users WHERE id = ? AND verify_sent_at > NOW() - INTERVAL '10 minutes'", id).Scan(&recent)
	if recent != 0 {
		t.Fatal("a refused resend used up the dedup window")
	}
}

// One brand's resend never mails another brand.
func TestBrandVerifyResend_MailsOnlyTheSignedInBrand(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "SG.test-key"
	calls, mu := sendGridStub(t, http.StatusAccepted, 0)
	cookie, id := brandRegister(t, server, "mine@brand.com", "password1234", "Mine Co")
	brandRegister(t, server, "theirs@brand.com", "password1234", "Theirs Co")
	backdateVerifySent(t, server, id)
	resend(server, cookie)

	mu.Lock()
	defer mu.Unlock()
	last := decodeSendGrid(t, (*calls)[len(*calls)-1].body)
	if got := last.Personalizations[0].To[0].Email; got != "mine@brand.com" {
		t.Fatalf("resend went to %q, want mine@brand.com", got)
	}
}

func TestBrandRegister_RecordsVerifySentAt(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "SG.test-key"
	sendGridStub(t, http.StatusAccepted, 0)
	_, id := brandRegister(t, server, "stamp@brand.com", "password1234", "Stamp Co")
	var recent int
	server.db.QueryRow("SELECT COUNT(*) FROM brand_users WHERE id = ? AND verify_sent_at > NOW() - INTERVAL '1 minute'", id).Scan(&recent)
	if recent != 1 {
		t.Fatal("registration did not record when the verify email was sent")
	}
}

// The public signed unsubscribe is throttled per IP before any signature
// lookup, so it cannot be used to probe ids or load the database.
func TestBrandUnsubscribe_SignedRequestsRateLimitedPerIP(t *testing.T) {
	server := newTestServer(t)
	var last int
	for i := 0; i < brandUnsubscribeMax+1; i++ {
		last = getPath(server.handleBrandUnsubscribe, "POST", fmt.Sprintf("/brand/unsubscribe?b=%d&s=%s", 100000+i, strings.Repeat("0", 64))).Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("signed unsubscribe %d from one IP: got %d, want 429", brandUnsubscribeMax+1, last)
	}

	// A valid link from the same IP is refused too while the limit holds, and
	// changes nothing.
	_, id := brandRegister(t, server, "limited@brand.com", "password1234", "Limited Co")
	rr := getPath(server.handleBrandUnsubscribe, "POST", signedUnsubscribeTarget(t, server, id))
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("valid link over the limit: got %d, want 429", rr.Code)
	}
	if v := brandOptOut(t, server, id); v != 0 {
		t.Fatal("a throttled request opted the brand out")
	}
}

// A proxy may keep several X-Forwarded-For fields; the rightmost hop of the
// last field is the one Railway wrote.
func TestGetClientIP_ReadsRepeatedXFFHeaders(t *testing.T) {
	t.Setenv("RAILWAY_ENVIRONMENT_NAME", "production")
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "10.0.0.9:5555"
	req.Header.Add("X-Forwarded-For", "1.1.1.1, 2.2.2.2")
	req.Header.Add("X-Forwarded-For", "203.0.113.5")
	if got := getClientIP(req); got != "203.0.113.5" {
		t.Fatalf("repeated XFF fields: got %q, want the last hop 203.0.113.5", got)
	}

	req2 := httptest.NewRequest("GET", "/", nil)
	req2.RemoteAddr = "10.0.0.9:5555"
	req2.Header.Add("X-Forwarded-For", "203.0.113.5")
	req2.Header.Add("X-Forwarded-For", " ")
	if got := getClientIP(req2); got != "203.0.113.5" {
		t.Fatalf("blank trailing XFF field: got %q, want 203.0.113.5", got)
	}
}

func TestBrandDealCreate_RejectsBadPrices(t *testing.T) {
	server := newTestServer(t)
	cookie, brandID := brandRegister(t, server, "price@brand.com", "password1234", "Price Co")
	base := func() map[string]interface{} {
		return map[string]interface{}{
			"competitor_product": "Competitor Cola 12pk",
			"offer_brand":        "TestBrand",
			"offer_product":      "TestBrand Cola 12pk",
			"discount_cents":     150,
			"daily_budget_cents": 10000,
		}
	}
	for _, c := range []struct {
		field string
		cents int
	}{
		{"offer_price_cents", -1},
		{"competitor_price_cents", -500},
		{"offer_price_cents", maxDealPriceCents + 1},
		{"competitor_price_cents", maxDealPriceCents + 1},
	} {
		body := base()
		body[c.field] = c.cents
		rr := doRequest(server.handleBrandDeals, "POST", "/brand/deals", body, []*http.Cookie{cookie})
		if rr.Code != http.StatusBadRequest {
			t.Errorf("%s = %d: got %d, want 400: %s", c.field, c.cents, rr.Code, rr.Body.String())
		}
	}
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM brand_deals WHERE brand_user_id = ?", brandID).Scan(&n)
	if n != 0 {
		t.Fatalf("refused prices created %d deals", n)
	}

	body := base()
	body["offer_price_cents"] = maxDealPriceCents
	body["competitor_price_cents"] = 0
	if rr := doRequest(server.handleBrandDeals, "POST", "/brand/deals", body, []*http.Cookie{cookie}); rr.Code != http.StatusCreated {
		t.Fatalf("prices at the bounds: got %d: %s", rr.Code, rr.Body.String())
	}
}

// Verified accounts with no verify_token get a random one at boot, so their
// recap's unsubscribe link can be signed. Unverified accounts and existing
// tokens are untouched, and a second boot changes nothing.
func TestInitDB_BackfillsVerifyTokenForVerifiedBrands(t *testing.T) {
	raw, _ := openTestDB(t)
	seed := func(email string, verified int, token interface{}) {
		if _, err := raw.Exec("INSERT INTO brand_users (email, password_hash, company_name, verified, verify_token) VALUES (?, 'x', 'Co', ?, ?)", email, verified, token); err != nil {
			t.Fatalf("seed %s: %v", email, err)
		}
	}
	seed("null@brand.com", 1, nil)
	seed("empty@brand.com", 1, "")
	seed("kept@brand.com", 1, "keepkeepkeepkeepkeepkeepkeepkeep")
	seed("unverified@brand.com", 0, nil)

	tokens := func() map[string]string {
		rows, err := raw.Query("SELECT email, COALESCE(verify_token, '') FROM brand_users")
		if err != nil {
			t.Fatalf("read tokens: %v", err)
		}
		defer rows.Close()
		m := map[string]string{}
		for rows.Next() {
			var e, tok string
			rows.Scan(&e, &tok)
			m[e] = tok
		}
		return m
	}
	if err := initDB(raw); err != nil {
		t.Fatalf("initDB: %v", err)
	}
	first := tokens()
	for _, e := range []string{"null@brand.com", "empty@brand.com"} {
		if len(first[e]) != 32 {
			t.Errorf("%s token = %q, want 32 characters", e, first[e])
		}
	}
	if first["null@brand.com"] == first["empty@brand.com"] {
		t.Error("backfilled tokens are not unique")
	}
	if first["kept@brand.com"] != "keepkeepkeepkeepkeepkeepkeepkeep" {
		t.Errorf("existing token changed to %q", first["kept@brand.com"])
	}
	if first["unverified@brand.com"] != "" {
		t.Errorf("unverified account got a token %q", first["unverified@brand.com"])
	}
	if err := initDB(raw); err != nil {
		t.Fatalf("second initDB: %v", err)
	}
	if second := tokens(); second["null@brand.com"] != first["null@brand.com"] || second["empty@brand.com"] != first["empty@brand.com"] {
		t.Error("a second boot changed backfilled tokens")
	}
}

// /brand/me says whether the verify email actually went out, so the portal
// only tells a brand to open an email that was sent.
func TestBrandMe_ReportsVerifyEmailSent(t *testing.T) {
	server := newTestServer(t)
	cookie, id := brandRegister(t, server, "nokeyme@brand.com", "password1234", "NoKeyMe Co")
	me := func() map[string]interface{} {
		return parseJSON(doRequest(server.handleBrandMe, "GET", "/brand/me", nil, []*http.Cookie{cookie}))
	}
	if got := me()["verify_email_sent"]; got != false {
		t.Fatalf("no SendGrid key: verify_email_sent = %v, want false", got)
	}
	server.db.Exec("UPDATE brand_users SET verify_sent_at = NOW() WHERE id = ?", id)
	if got := me()["verify_email_sent"]; got != true {
		t.Fatalf("after a send: verify_email_sent = %v, want true", got)
	}
}

func TestBrandRegister_ReportsVerifyEmailSent(t *testing.T) {
	server := newTestServer(t)
	rr := doRequest(server.handleBrandRegister, "POST", "/brand/register", map[string]string{
		"email": "regnokey@brand.com", "password": "password1234", "company_name": "RegNoKey Co",
	}, nil)
	if body := parseJSON(rr); body["verify_email_sent"] != false {
		t.Fatalf("no key: verify_email_sent = %v, want false", body["verify_email_sent"])
	}

	server.config.SendGridAPIKey = "SG.test-key"
	sendGridStub(t, http.StatusInternalServerError, 0)
	rr = doRequest(server.handleBrandRegister, "POST", "/brand/register", map[string]string{
		"email": "regfail@brand.com", "password": "password1234", "company_name": "RegFail Co",
	}, nil)
	if body := parseJSON(rr); body["verify_email_sent"] != false {
		t.Fatalf("SendGrid failure: verify_email_sent = %v, want false", body["verify_email_sent"])
	}
}

func TestBrandRegister_ReportsVerifyEmailSentOnSuccess(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "SG.test-key"
	sendGridStub(t, http.StatusAccepted, 0)
	rr := doRequest(server.handleBrandRegister, "POST", "/brand/register", map[string]string{
		"email": "regok@brand.com", "password": "password1234", "company_name": "RegOk Co",
	}, nil)
	if body := parseJSON(rr); body["verify_email_sent"] != true {
		t.Fatalf("sent: verify_email_sent = %v, want true", body["verify_email_sent"])
	}
}

// A resend that SendGrid refuses is reported as failed and does not leave
// the account looking as if an email went out.
func TestBrandVerifyResend_FailedSendIsNotReportedAsSent(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := brandRegister(t, server, "sgfail@brand.com", "password1234", "SGFail Co")
	server.config.SendGridAPIKey = "SG.test-key"
	sendGridStub(t, http.StatusInternalServerError, 0)

	if rr := resend(server, cookie); rr.Code != http.StatusBadGateway {
		t.Fatalf("SendGrid failure: got %d, want 502", rr.Code)
	}
	me := parseJSON(doRequest(server.handleBrandMe, "GET", "/brand/me", nil, []*http.Cookie{cookie}))
	if me["verify_email_sent"] != false {
		t.Fatalf("after a failed resend verify_email_sent = %v, want false", me["verify_email_sent"])
	}
}
