package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

// FIX_LIST row 19: brand emails were never verified, so anyone could sign a
// stranger's address up for the weekly recap, and the recap's unsubscribe
// link needed a login. Now registration mails the verify link, the recap
// goes only to verified addresses, and the recap carries a signed one-click
// unsubscribe link that works without a login.

// sendGridMessage is one decoded SendGrid request from sendGridStub.
type sendGridMessage struct {
	Personalizations []struct {
		To      []struct{ Email string } `json:"to"`
		Subject string                   `json:"subject"`
		Headers map[string]string        `json:"headers"`
	} `json:"personalizations"`
	Content []struct{ Type, Value string } `json:"content"`
}

func decodeSendGrid(t *testing.T, body []byte) sendGridMessage {
	t.Helper()
	var m sendGridMessage
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("decode SendGrid body: %v", err)
	}
	if len(m.Personalizations) != 1 {
		t.Fatalf("personalizations = %d, want 1", len(m.Personalizations))
	}
	return m
}

func (m sendGridMessage) html() string {
	for _, c := range m.Content {
		if c.Type == "text/html" {
			return c.Value
		}
	}
	return ""
}

func brandVerifyToken(t *testing.T, server *Server, id int) string {
	t.Helper()
	var tok string
	if err := server.db.QueryRow("SELECT COALESCE(verify_token,'') FROM brand_users WHERE id = ?", id).Scan(&tok); err != nil {
		t.Fatalf("read verify_token: %v", err)
	}
	return tok
}

func brandVerified(t *testing.T, server *Server, id int) int {
	t.Helper()
	var v int
	if err := server.db.QueryRow("SELECT verified FROM brand_users WHERE id = ?", id).Scan(&v); err != nil {
		t.Fatalf("read verified: %v", err)
	}
	return v
}

func brandOptOut(t *testing.T, server *Server, id int) int {
	t.Helper()
	var v int
	if err := server.db.QueryRow("SELECT digest_opt_out FROM brand_users WHERE id = ?", id).Scan(&v); err != nil {
		t.Fatalf("read digest_opt_out: %v", err)
	}
	return v
}

func getPath(handler http.HandlerFunc, method, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	req.RemoteAddr = "203.0.113.9:1234"
	rr := httptest.NewRecorder()
	handler(rr, req)
	return rr
}

func TestBrandRegister_StartsUnverifiedAndMailsVerifyLinkOnce(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "SG.test-key"
	calls, mu := sendGridStub(t, http.StatusAccepted, 0)

	_, id := brandRegister(t, server, "owner@brand.com", "password1234", "Owner Co")

	if v := brandVerified(t, server, id); v != 0 {
		t.Fatalf("new brand account verified = %d, want 0", v)
	}
	tok := brandVerifyToken(t, server, id)
	if len(tok) != 32 {
		t.Fatalf("verify_token = %q, want 32 hex characters", tok)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*calls) != 1 {
		t.Fatalf("SendGrid requests = %d, want exactly 1 verify email", len(*calls))
	}
	m := decodeSendGrid(t, (*calls)[0].body)
	if got := m.Personalizations[0].To[0].Email; got != "owner@brand.com" {
		t.Fatalf("verify email sent to %q", got)
	}
	want := "https://groflo.rallytasks.com/brand/verify?token=" + tok
	if !strings.Contains(m.html(), want) {
		t.Fatalf("verify email does not carry %q:\n%s", want, m.html())
	}
	if strings.Contains(m.html(), "—") || strings.Contains(m.Personalizations[0].Subject, "—") {
		t.Fatal("verify email copy has an em dash")
	}
}

func TestBrandRegister_DuplicateEmailSendsNoSecondVerifyEmail(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "SG.test-key"
	calls, mu := sendGridStub(t, http.StatusAccepted, 0)

	brandRegister(t, server, "twice@brand.com", "password1234", "Twice Co")
	rr := doRequest(server.handleBrandRegister, "POST", "/brand/register", map[string]string{
		"email": "twice@brand.com", "password": "password1234", "company_name": "Twice Co",
	}, nil)
	if rr.Code != http.StatusConflict {
		t.Fatalf("second registration: got %d, want 409", rr.Code)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*calls) != 1 {
		t.Fatalf("SendGrid requests = %d, want 1", len(*calls))
	}
}

func TestBrandRegister_WithoutSendGridStillRegistersUnverified(t *testing.T) {
	server := newTestServer(t)
	calls, mu := sendGridStub(t, http.StatusAccepted, 0)
	_, id := brandRegister(t, server, "nokey@brand.com", "password1234", "NoKey Co")
	if v := brandVerified(t, server, id); v != 0 {
		t.Fatalf("verified = %d, want 0", v)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*calls) != 0 {
		t.Fatalf("SendGrid requests = %d without a key, want 0", len(*calls))
	}
}

func TestBrandRegister_SendGridFailureDoesNotFailRegistration(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "SG.test-key"
	sendGridStub(t, http.StatusInternalServerError, 0)
	_, id := brandRegister(t, server, "sgdown@brand.com", "password1234", "SGDown Co")
	if id == 0 {
		t.Fatal("registration returned no id")
	}
}

// A mail scanner opening the link (GET) must not confirm the address; the
// GET page only shows a button that POSTs back to the same link.
func TestBrandVerify_GetOnlyShowsConfirmButton(t *testing.T) {
	server := newTestServer(t)
	_, id := brandRegister(t, server, "scan@brand.com", "password1234", "Scan Co")
	tok := brandVerifyToken(t, server, id)

	for i := 0; i < 3; i++ {
		rr := getPath(server.handleBrandVerify, "GET", "/brand/verify?token="+tok)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %d: got %d, want 200: %s", i+1, rr.Code, rr.Body.String())
		}
		body := rr.Body.String()
		if !strings.Contains(body, `method="POST"`) || !strings.Contains(body, "Confirm my email") {
			t.Fatalf("GET page has no Confirm my email POST button: %s", body)
		}
	}
	if v := brandVerified(t, server, id); v != 0 {
		t.Fatalf("GET verified the account (verified = %d), want 0", v)
	}
}

func TestBrandVerify_PostVerifiesAndIsIdempotent(t *testing.T) {
	server := newTestServer(t)
	_, id := brandRegister(t, server, "click@brand.com", "password1234", "Click Co")
	tok := brandVerifyToken(t, server, id)

	for i := 0; i < 2; i++ {
		rr := getPath(server.handleBrandVerify, "POST", "/brand/verify?token="+tok)
		if rr.Code != http.StatusOK {
			t.Fatalf("POST %d: got %d, want 200: %s", i+1, rr.Code, rr.Body.String())
		}
		if !strings.Contains(rr.Body.String(), "confirmed") {
			t.Fatalf("POST %d: page does not say confirmed: %s", i+1, rr.Body.String())
		}
	}
	if v := brandVerified(t, server, id); v != 1 {
		t.Fatalf("verified = %d after the button, want 1", v)
	}
}

func TestBrandVerify_BadTokenVerifiesNobody(t *testing.T) {
	server := newTestServer(t)
	_, id := brandRegister(t, server, "bad@brand.com", "password1234", "Bad Co")
	for _, method := range []string{"GET", "POST"} {
		for _, target := range []string{
			"/brand/verify",
			"/brand/verify?token=",
			"/brand/verify?token=" + strings.Repeat("0", 32),
			"/brand/verify?token=%25",
		} {
			rr := getPath(server.handleBrandVerify, method, target)
			if rr.Code != http.StatusBadRequest {
				t.Errorf("%s %s: got %d, want 400", method, target, rr.Code)
			}
			if strings.Contains(rr.Body.String(), "Confirm my email") {
				t.Errorf("%s %s: a bad token still offers the confirm button", method, target)
			}
		}
	}
	if v := brandVerified(t, server, id); v != 0 {
		t.Fatalf("verified = %d after bad tokens, want 0", v)
	}
}

// One brand's token never confirms another brand.
func TestBrandVerify_TokenConfirmsOnlyItsOwnAccount(t *testing.T) {
	server := newTestServer(t)
	_, a := brandRegister(t, server, "a@brand.com", "password1234", "A Co")
	_, b := brandRegister(t, server, "b@brand.com", "password1234", "B Co")
	getPath(server.handleBrandVerify, "POST", "/brand/verify?token="+brandVerifyToken(t, server, a))
	if brandVerified(t, server, a) != 1 || brandVerified(t, server, b) != 0 {
		t.Fatalf("after A's link: A=%d B=%d, want 1 and 0", brandVerified(t, server, a), brandVerified(t, server, b))
	}
}

func TestBrandVerify_RejectsOtherMethods(t *testing.T) {
	server := newTestServer(t)
	rr := getPath(server.handleBrandVerify, "DELETE", "/brand/verify?token=x")
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE: got %d, want 405", rr.Code)
	}
}

func TestBrandVerify_RateLimitedPerIP(t *testing.T) {
	server := newTestServer(t)
	var last int
	for i := 0; i < brandVerifyMax+1; i++ {
		last = getPath(server.handleBrandVerify, "GET", "/brand/verify?token="+strings.Repeat("a", 32)).Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("attempt %d: got %d, want 429", brandVerifyMax+1, last)
	}
}

func TestBrandDigest_UnverifiedBrandGetsNoEmail(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "test-key"
	sent := countSendGrid(t)
	id := dueDigestBrand(t, server, "unverified@brand.com")
	server.db.Exec("UPDATE brand_users SET verified = 0 WHERE id = ?", id)

	server.sendPendingBrandDigests()
	if err := server.sendBrandDigest(fmt.Sprint(id), "unverified@brand.com", "Unverified Co"); err != nil {
		t.Fatalf("sendBrandDigest: %v", err)
	}
	if got := atomic.LoadInt32(sent); got != 0 {
		t.Fatalf("unverified brand got %d recap emails, want 0", got)
	}
}

func TestBrandDigest_VerifiedBrandGetsSignedUnsubscribe(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "SG.test-key"
	calls, mu := sendGridStub(t, http.StatusAccepted, 0)
	id := dueDigestBrand(t, server, "verified@brand.com")

	server.sendPendingBrandDigests()
	server.sendPendingBrandDigests()

	mu.Lock()
	defer mu.Unlock()
	var recaps []sendGridMessage
	for _, c := range *calls {
		m := decodeSendGrid(t, c.body)
		if strings.Contains(m.Personalizations[0].Subject, "Weekly Recap") {
			recaps = append(recaps, m)
		}
	}
	if len(recaps) != 1 {
		t.Fatalf("recap emails = %d over two runs, want 1", len(recaps))
	}
	link := brandUnsubscribeURL(server.config.AppBaseURL, fmt.Sprint(id), brandVerifyToken(t, server, id))
	if !strings.HasPrefix(link, "https://groflo.rallytasks.com/brand/unsubscribe?") {
		t.Fatalf("unsubscribe link %q is not on the app host", link)
	}
	if !strings.Contains(recaps[0].html(), escapeHTML(link)) {
		t.Fatalf("recap does not carry the signed link %q", link)
	}
	h := recaps[0].Personalizations[0].Headers
	if h["List-Unsubscribe"] != "<"+link+">" {
		t.Fatalf("List-Unsubscribe = %q, want <%s>", h["List-Unsubscribe"], link)
	}
	if h["List-Unsubscribe-Post"] != "List-Unsubscribe=One-Click" {
		t.Fatalf("List-Unsubscribe-Post = %q", h["List-Unsubscribe-Post"])
	}
}

func signedUnsubscribeTarget(t *testing.T, server *Server, id int) string {
	t.Helper()
	link := brandUnsubscribeURL(server.config.AppBaseURL, fmt.Sprint(id), brandVerifyToken(t, server, id))
	u, err := url.Parse(link)
	if err != nil {
		t.Fatalf("parse %q: %v", link, err)
	}
	return u.RequestURI()
}

func TestBrandUnsubscribe_SignedLinkWorksWithoutLogin(t *testing.T) {
	server := newTestServer(t)
	_, id := brandRegister(t, server, "oneclick@brand.com", "password1234", "OneClick Co")
	target := signedUnsubscribeTarget(t, server, id)

	// GET (a mail scanner or the person opening the link) only shows the
	// button; it changes nothing.
	rr := getPath(server.handleBrandUnsubscribe, "GET", target)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `method="POST"`) {
		t.Fatalf("GET: got %d, want 200 with a POST button: %s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "sign in") {
		t.Fatal("signed link still asks for a sign-in")
	}
	if v := brandOptOut(t, server, id); v != 0 {
		t.Fatalf("GET opted the brand out (digest_opt_out = %d)", v)
	}

	// POST (the button, or a mail client's one-click) opts out, twice safely.
	for i := 0; i < 2; i++ {
		rr = getPath(server.handleBrandUnsubscribe, "POST", target)
		if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Unsubscribed") {
			t.Fatalf("POST %d: got %d: %s", i+1, rr.Code, rr.Body.String())
		}
	}
	if v := brandOptOut(t, server, id); v != 1 {
		t.Fatalf("digest_opt_out = %d after POST, want 1", v)
	}
}

func TestBrandUnsubscribe_ForgedSignatureChangesNothing(t *testing.T) {
	server := newTestServer(t)
	_, victim := brandRegister(t, server, "victim@brand.com", "password1234", "Victim Co")
	_, other := brandRegister(t, server, "other@brand.com", "password1234", "Other Co")

	// The other brand's valid signature, pointed at the victim's id.
	otherLink := brandUnsubscribeURL(server.config.AppBaseURL, fmt.Sprint(other), brandVerifyToken(t, server, other))
	u, _ := url.Parse(otherLink)
	q := u.Query()
	q.Set("b", fmt.Sprint(victim))
	for _, target := range []string{
		"/brand/unsubscribe?" + q.Encode(),
		fmt.Sprintf("/brand/unsubscribe?b=%d&s=%s", victim, strings.Repeat("0", 64)),
		fmt.Sprintf("/brand/unsubscribe?b=%d", victim),
		"/brand/unsubscribe?b=999999&s=" + strings.Repeat("0", 64),
	} {
		rr := getPath(server.handleBrandUnsubscribe, "POST", target)
		if rr.Code != http.StatusBadRequest {
			t.Errorf("POST %s: got %d, want 400", target, rr.Code)
		}
	}
	if v := brandOptOut(t, server, victim); v != 0 {
		t.Fatalf("forged link opted the victim out")
	}
}
