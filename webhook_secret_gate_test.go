package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// postInboundEmailQuery posts a urlencoded SendGrid-style form to /api/email
// with the given raw query string ("" for none).
func postInboundEmailQuery(t *testing.T, server *Server, rawQuery string, fields map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{}
	for k, v := range fields {
		form.Set(k, v)
	}
	target := "/api/email"
	if rawQuery != "" {
		target += "?" + rawQuery
	}
	req := httptest.NewRequest("POST", target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr := httptest.NewRecorder()
	server.handleEmailWebhook(rr, req)
	return rr
}

// gateUser makes a user whose email is bob@example.com and returns its id.
func gateUser(t *testing.T, server *Server) string {
	t.Helper()
	_, userID := loginUser(t, server, "5550007001")
	if _, err := server.db.Exec("UPDATE users SET email = ? WHERE id = ?", "bob@example.com", userID); err != nil {
		t.Fatalf("set email: %v", err)
	}
	return userID
}

// bobAuthedFields is a well-formed, authenticated email from bob@example.com.
func bobAuthedFields(text string) map[string]string {
	return map[string]string{
		"from":     "Bob <bob@example.com>",
		"text":     text,
		"SPF":      "pass",
		"dkim":     "{@example.com : pass}",
		"envelope": `{"to":["penny@groflo.rallytasks.com"],"from":"bob@example.com"}`,
	}
}

func countItems(t *testing.T, server *Server) int {
	t.Helper()
	var n int
	if err := server.db.QueryRow("SELECT COUNT(*) FROM list_items").Scan(&n); err != nil {
		t.Fatalf("count list_items: %v", err)
	}
	return n
}

func parserMustNotRun(t *testing.T) func(string, string, []string) ([]ParsedItem, error) {
	return func(apiKey, text string, images []string) ([]ParsedItem, error) {
		t.Error("parseItems must not run for a rejected request")
		return nil, nil
	}
}

func parserReturnsMilk(apiKey, text string, images []string) ([]ParsedItem, error) {
	return []ParsedItem{{Name: "Milk", Department: "Dairy & Eggs", Quantity: 1}}, nil
}

func TestEmailWebhookGate_NoBaseURL_NoSecretConfigured_Rejects(t *testing.T) {
	server := newTestServer(t)
	server.config.WebhookBaseURL = ""
	server.config.EmailWebhookSecret = ""
	gateUser(t, server)
	server.parseItems = parserMustNotRun(t)

	rr := postInboundEmailQuery(t, server, "", bobAuthedFields("milk"))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status: got %d want 403", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "Forbidden") {
		t.Errorf("body: got %q want the Forbidden error", rr.Body.String())
	}
	if n := countItems(t, server); n != 0 {
		t.Errorf("list_items: got %d want 0", n)
	}
}

func TestEmailWebhookGate_NoBaseURL_WrongSecret_Rejects(t *testing.T) {
	server := newTestServer(t)
	server.config.WebhookBaseURL = ""
	server.config.EmailWebhookSecret = "s3cret"
	gateUser(t, server)
	server.parseItems = parserMustNotRun(t)

	rr := postInboundEmailQuery(t, server, "secret=wrong", bobAuthedFields("milk"))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status: got %d want 403", rr.Code)
	}
	if n := countItems(t, server); n != 0 {
		t.Errorf("list_items: got %d want 0", n)
	}
}

func TestEmailWebhookGate_NoBaseURL_MissingSecret_Rejects(t *testing.T) {
	server := newTestServer(t)
	server.config.WebhookBaseURL = ""
	server.config.EmailWebhookSecret = "s3cret"
	gateUser(t, server)
	server.parseItems = parserMustNotRun(t)

	rr := postInboundEmailQuery(t, server, "", bobAuthedFields("milk"))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status: got %d want 403", rr.Code)
	}
	if n := countItems(t, server); n != 0 {
		t.Errorf("list_items: got %d want 0", n)
	}
}

func TestEmailWebhookGate_RightSecret_Accepts(t *testing.T) {
	server := newTestServer(t)
	server.config.WebhookBaseURL = ""
	server.config.EmailWebhookSecret = "s3cret"
	userID := gateUser(t, server)
	server.parseItems = parserReturnsMilk

	rr := postInboundEmailQuery(t, server, "secret=s3cret", bobAuthedFields("milk"))
	if rr.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200", rr.Code)
	}
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM list_items WHERE user_id = ?", userID).Scan(&n)
	if n != 1 {
		t.Errorf("list_items for sender: got %d want 1", n)
	}
}

func TestEmailWebhookGate_TestModeWithoutSecret_Accepts(t *testing.T) {
	server := newTestServer(t)
	server.config.WebhookBaseURL = ""
	server.config.EmailWebhookSecret = ""
	server.config.TestMode = true
	userID := gateUser(t, server)
	server.parseItems = parserReturnsMilk

	rr := postInboundEmailQuery(t, server, "", bobAuthedFields("milk"))
	if rr.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200", rr.Code)
	}
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM list_items WHERE user_id = ?", userID).Scan(&n)
	if n != 1 {
		t.Errorf("list_items for sender: got %d want 1", n)
	}
}

// gateClerkEnv is a valid Clerk configuration so the only warnings left are
// the ones under test.
func gateClerkEnv() func(string) string {
	return envMap(map[string]string{
		"CLERK_ENABLED":            "1",
		"CLERK_JWT_ISSUER":         "https://clerk.example.com",
		"CLERK_AUTHORIZED_PARTIES": "https://app.example.com",
	})
}

func containsSub(list []string, sub string) bool {
	for _, s := range list {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func TestBootProblems_WarnsOnEmptyEmailSecretWithoutBaseURL(t *testing.T) {
	fatal, warnings := bootProblems(Config{}, gateClerkEnv())
	if len(fatal) != 0 {
		t.Errorf("fatal: got %v want none", fatal)
	}
	if !containsSub(warnings, "EMAIL_WEBHOOK_SECRET") {
		t.Errorf("warnings: got %v, want one naming EMAIL_WEBHOOK_SECRET", warnings)
	}
}

func TestBootProblems_TestModeEmptyEmailSecretIsQuiet(t *testing.T) {
	_, warnings := bootProblems(Config{TestMode: true}, gateClerkEnv())
	if containsSub(warnings, "EMAIL_WEBHOOK_SECRET") {
		t.Errorf("warnings: got %v, want no EMAIL_WEBHOOK_SECRET warning in test mode", warnings)
	}
}

func TestBootProblems_WarnsStripeKeyWithoutWebhookSecret(t *testing.T) {
	cfg := Config{EmailWebhookSecret: "s", StripeSecretKey: "sk_test_x"}
	fatal, warnings := bootProblems(cfg, gateClerkEnv())
	if len(fatal) != 0 {
		t.Errorf("fatal: got %v want none", fatal)
	}
	if !containsSub(warnings, "STRIPE_WEBHOOK_SECRET") {
		t.Errorf("warnings: got %v, want one naming STRIPE_WEBHOOK_SECRET", warnings)
	}
}

func TestBootProblems_StripeKeyWithWebhookSecretIsQuiet(t *testing.T) {
	cfg := Config{EmailWebhookSecret: "s", StripeSecretKey: "sk_test_x", StripeWebhookSecret: "whsec_x"}
	fatal, warnings := bootProblems(cfg, gateClerkEnv())
	if len(fatal) != 0 || len(warnings) != 0 {
		t.Errorf("fatal=%v warnings=%v, want none", fatal, warnings)
	}
}
