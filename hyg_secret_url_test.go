package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// HYG-3: provider API keys must not reach logs or returned errors through the
// request URL. Gemini takes its key in the x-goog-api-key header; BlueCart only
// accepts a query parameter, so its transport errors are stripped of the URL.

const secretKey = "SECRETKEY123"

// closedServerURL returns the URL of a server that is no longer listening, so
// any request to it fails with a transport error (*url.Error).
func closedServerURL(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	u := srv.URL
	srv.Close()
	return u
}

func TestCallGemini_KeyInHeaderNotURL(t *testing.T) {
	var rawQuery, header, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawQuery = r.URL.RawQuery
		header = r.Header.Get("x-goog-api-key")
		path = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"hello"}]}}]}`))
	}))
	defer srv.Close()
	old := geminiBaseURL
	geminiBaseURL = srv.URL
	defer func() { geminiBaseURL = old }()

	got, err := callGemini(secretKey, "gemini-test", "sys", "hi", 10)
	if err != nil {
		t.Fatalf("callGemini: %v", err)
	}
	if got != "hello" {
		t.Errorf("text = %q, want hello", got)
	}
	if strings.Contains(rawQuery, "key=") || strings.Contains(rawQuery, secretKey) {
		t.Errorf("API key in query string: %q", rawQuery)
	}
	if header != secretKey {
		t.Errorf("x-goog-api-key = %q, want the key", header)
	}
	if !strings.HasSuffix(path, "/models/gemini-test:generateContent") {
		t.Errorf("path = %q, want .../models/gemini-test:generateContent", path)
	}
}

func TestCallGemini_TransportErrorOmitsKey(t *testing.T) {
	old := geminiBaseURL
	geminiBaseURL = closedServerURL(t)
	defer func() { geminiBaseURL = old }()

	_, err := callGemini(secretKey, "gemini-test", "sys", "hi", 10)
	if err == nil {
		t.Fatal("want a transport error")
	}
	if strings.Contains(err.Error(), secretKey) {
		t.Errorf("error leaks the key: %v", err)
	}
}

func TestCallGemini_FallbackLogOmitsKey(t *testing.T) {
	old := geminiBaseURL
	geminiBaseURL = closedServerURL(t)
	defer func() { geminiBaseURL = old }()
	t.Setenv("GEMINI_API_KEY", secretKey)
	t.Setenv("OPENAI_API_KEY", "")

	var err error
	logged := captureLog(func() {
		_, err = callWithFallback(Simple, "", "sys", "hi", 10)
	})
	if err == nil {
		t.Fatal("want an error from the only provider")
	}
	if strings.Contains(logged, secretKey) || strings.Contains(err.Error(), secretKey) {
		t.Errorf("key leaked: log=%q err=%v", logged, err)
	}
}

func TestBlueCart_TransportErrorOmitsKey(t *testing.T) {
	server := newTestServer(t)
	old := bluecartBaseURL
	bluecartBaseURL = closedServerURL(t)
	defer func() { bluecartBaseURL = old }()

	var err error
	logged := captureLog(func() {
		_, err = server.fetchBrandPrice(secretKey, "Jif", "Peanut Butter", "60601")
		price := &BlueCartPrice{}
		server.enrichWithProductDetail(secretKey, "item-1", "60601", price)
	})
	if err == nil {
		t.Fatal("want a transport error")
	}
	if strings.Contains(err.Error(), secretKey) {
		t.Errorf("returned error leaks the key: %v", err)
	}
	if strings.Contains(logged, secretKey) {
		t.Errorf("log leaks the key: %q", logged)
	}
	if !strings.Contains(logged, "product detail error") {
		t.Errorf("product detail failure not logged: %q", logged)
	}
}

func TestStripURLFromError_PassesThroughOtherErrors(t *testing.T) {
	plain := errors.New("plain failure")
	if got := stripURLFromError(plain); got != plain {
		t.Errorf("plain error changed: %v", got)
	}
	if got := stripURLFromError(nil); got != nil {
		t.Errorf("nil became %v", got)
	}
}

func TestStripURLFromError_DropsURL(t *testing.T) {
	inner := errors.New("connection refused")
	ue := &url.Error{Op: "Get", URL: "https://api.example.com/request?api_key=" + secretKey, Err: inner}
	got := stripURLFromError(ue)
	if got != inner {
		t.Errorf("got %v, want the inner error", got)
	}
	wrapped := stripURLFromError(errors.Join(errors.New("ctx"), ue))
	if strings.Contains(wrapped.Error(), secretKey) {
		t.Errorf("wrapped url.Error still leaks: %v", wrapped)
	}
}
