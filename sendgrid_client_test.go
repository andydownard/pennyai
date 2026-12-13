package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Regression: PR 167 review (2026-12-13). The Playwright server runs with TEST_MODE and reads a
// developer's .env, so an e2e that registers a brand (which mails a verify link) could send real
// email. TEST_MODE never sends email: it drops the SendGrid key, even one from .env.
func TestLoadConfig_TestModeDropsSendGridKey(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("SENDGRID_API_KEY", "")
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("SENDGRID_API_KEY=SG.from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_MODE", "true")
	if got := loadConfig().SendGridAPIKey; got != "" {
		t.Errorf("TEST_MODE: SendGridAPIKey = %q, want empty so nothing is sent", got)
	}
	t.Setenv("TEST_MODE", "")
	if got := loadConfig().SendGridAPIKey; got != "SG.from-file" {
		t.Errorf("without TEST_MODE: SendGridAPIKey = %q, want the configured key", got)
	}
}

type sendGridCall struct {
	method string
	auth   string
	body   []byte
}

// sendGridStub points sendGridURL at a local server answering status and
// records every request it receives.
func sendGridStub(t *testing.T, status int, delay time.Duration) (*[]sendGridCall, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var calls []sendGridCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, sendGridCall{method: r.Method, auth: r.Header.Get("Authorization"), body: b})
		mu.Unlock()
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
			}
		}
		w.WriteHeader(status)
		if status >= 300 {
			w.Write([]byte(`{"errors":[{"message":"upstream failure"}]}`))
		}
	}))
	t.Cleanup(srv.Close)
	old := sendGridURL
	sendGridURL = srv.URL + "/v3/mail/send"
	t.Cleanup(func() { sendGridURL = old })
	return &calls, &mu
}

func TestSendTransactionalEmail_TimesOut(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "SG.test-key"
	sendGridStub(t, http.StatusAccepted, 2*time.Second)
	oldTimeout := sendGridHTTPClient.Timeout
	sendGridHTTPClient.Timeout = 100 * time.Millisecond
	t.Cleanup(func() { sendGridHTTPClient.Timeout = oldTimeout })

	start := time.Now()
	err := server.sendTransactionalEmail("brand@example.com", "Weekly digest", "<p>hi</p>")
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected a timeout error")
	}
	if elapsed >= time.Second {
		t.Errorf("call took %v, want under 1s", elapsed)
	}
}

func TestSendTransactionalEmail_PostsOnceWithBearer(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "SG.test-key"
	calls, mu := sendGridStub(t, http.StatusAccepted, 0)

	if err := server.sendTransactionalEmail("brand@example.com", "Weekly digest", "<p>hi</p>"); err != nil {
		t.Fatalf("send: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*calls) != 1 {
		t.Fatalf("requests = %d, want exactly 1", len(*calls))
	}
	c := (*calls)[0]
	if c.method != http.MethodPost {
		t.Errorf("method = %s, want POST", c.method)
	}
	if c.auth != "Bearer SG.test-key" {
		t.Errorf("Authorization = %q", c.auth)
	}
	var payload struct {
		Personalizations []struct {
			To      []struct{ Email string } `json:"to"`
			Subject string                   `json:"subject"`
		} `json:"personalizations"`
	}
	if err := json.Unmarshal(c.body, &payload); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if len(payload.Personalizations) != 1 || len(payload.Personalizations[0].To) != 1 ||
		payload.Personalizations[0].To[0].Email != "brand@example.com" ||
		payload.Personalizations[0].Subject != "Weekly digest" {
		t.Errorf("payload = %s", c.body)
	}
}

func TestSendTransactionalEmail_Non2xxIsError(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "SG.secret-never-logged"
	calls, mu := sendGridStub(t, http.StatusInternalServerError, 0)

	err := server.sendTransactionalEmail("brand@example.com", "Weekly digest", "<p>hi</p>")
	if err == nil {
		t.Fatal("expected an error on 500")
	}
	if !strings.Contains(err.Error(), "500") {
		t.Errorf("error %q does not mention the status", err)
	}
	if strings.Contains(err.Error(), "SG.secret-never-logged") {
		t.Errorf("error leaks the API key: %q", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*calls) != 1 {
		t.Errorf("requests = %d, want 1 (no retry)", len(*calls))
	}
}

// sendTransactionalEmail itself has no key check; its only caller, the brand
// digest, returns before any send when SENDGRID_API_KEY is unset. Pin that no
// request reaches SendGrid on that path.
func TestSendTransactionalEmail_NoKey_NoRequest(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = ""
	calls, mu := sendGridStub(t, http.StatusAccepted, 0)
	brandRegister(t, server, "nokey-digest@example.com", "password123!", "NoKey Co")

	server.sendPendingBrandDigests()
	server.sendPendingBrandDigests()

	mu.Lock()
	defer mu.Unlock()
	if len(*calls) != 0 {
		t.Errorf("requests = %d, want 0 without an API key", len(*calls))
	}
}

// Regression (L24 x L11 merge): the timeout client must still send through
// http.DefaultClient's transport, or test helpers that observe sends there
// (countSendGrid in the brand digest tests) silently count zero and the
// negative digest tests pass vacuously. Also proves the real SendGrid host is
// never dialled while that transport is stubbed.
func TestSendTransactionalEmail_UsesDefaultClientTransport(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "test-key"
	var seen []string
	stubDefaultClient(t, func(r *http.Request) (*http.Response, error) {
		seen = append(seen, r.URL.Host)
		return stubResponse(202, ""), nil
	})
	if err := server.sendTransactionalEmail("a@example.com", "Hi", "<p>x</p>"); err != nil {
		t.Fatalf("send: %v", err)
	}
	if len(seen) != 1 || seen[0] != "api.sendgrid.com" {
		t.Fatalf("DefaultClient transport saw %v, want exactly [api.sendgrid.com]", seen)
	}
	if sendGridHTTPClient.Timeout != 15*time.Second {
		t.Fatalf("timeout = %v, want 15s", sendGridHTTPClient.Timeout)
	}
}

// With no DefaultClient transport set, the client falls back to
// http.DefaultTransport, as http.DefaultClient does.
func TestSendTransactionalEmail_FallsBackToDefaultTransport(t *testing.T) {
	server := newTestServer(t)
	server.config.SendGridAPIKey = "test-key"
	oldClientT := http.DefaultClient.Transport
	http.DefaultClient.Transport = nil
	t.Cleanup(func() { http.DefaultClient.Transport = oldClientT })
	n := 0
	oldT := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		n++
		return stubResponse(202, ""), nil
	})
	t.Cleanup(func() { http.DefaultTransport = oldT })
	if err := server.sendTransactionalEmail("a@example.com", "Hi", "<p>x</p>"); err != nil {
		t.Fatalf("send: %v", err)
	}
	if n != 1 {
		t.Fatalf("DefaultTransport saw %d requests, want 1", n)
	}
}
