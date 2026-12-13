package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// No test may reach a real AI provider. Point every provider at a closed
// local port before any test runs; a test that wants a provider swaps in its
// own httptest server.
func init() {
	anthropicBaseURL = "http://127.0.0.1:1"
	geminiBaseURL = "http://127.0.0.1:1"
	openaiBaseURL = "http://127.0.0.1:1"
}

// HYG-13: fall back to another provider only when the failure is the
// provider's (transport error, 408, 429, 5xx, 529) or, by owner decision 5
// (2026-12-05), its account's (billing, a revoked or invalid key, a retired or
// unknown model: 401, 402, 403, 404, or a 400 the provider types as one of
// those). A refusal or a 4xx caused by the request ends the chain: a user must
// not be able to push a request onto a weaker model by writing content the
// primary model rejects.

type chainRecorder struct{ calls []string }

func (r *chainRecorder) provider(name, result string, err error) aiProvider {
	return aiProvider{name: name, call: func() (string, error) {
		r.calls = append(r.calls, name)
		return result, err
	}}
}

func TestProviderChain_RefusalDoesNotFallBack(t *testing.T) {
	rec := &chainRecorder{}
	_, err := runProviderChain([]aiProvider{
		rec.provider("first", "", &providerError{Refusal: true, Err: errors.New("declined")}),
		rec.provider("second", "should not run", nil),
	})
	if err == nil {
		t.Fatal("expected an error")
	}
	if len(rec.calls) != 1 {
		t.Errorf("providers called = %v, want only first", rec.calls)
	}
}

func TestProviderChain_RequestErrorsDoNotFallBack(t *testing.T) {
	for _, status := range []int{400, 413, 422} {
		rec := &chainRecorder{}
		_, err := runProviderChain([]aiProvider{
			rec.provider("first", "", &providerError{Status: status, Err: fmt.Errorf("status %d", status)}),
			rec.provider("second", "should not run", nil),
		})
		if err == nil {
			t.Errorf("%d: expected an error", status)
		}
		if len(rec.calls) != 1 {
			t.Errorf("%d: providers called = %v, want only first", status, rec.calls)
		}
	}
}

func TestProviderChain_TransientErrorsFallBack(t *testing.T) {
	cases := map[string]error{
		"408":       &providerError{Status: 408, Err: errors.New("timeout")},
		"429":       &providerError{Status: 429, Err: errors.New("rate")},
		"500":       &providerError{Status: 500, Err: errors.New("boom")},
		"503":       &providerError{Status: 503, Err: errors.New("down")},
		"529":       &providerError{Status: 529, Err: errors.New("overloaded")},
		"transport": errors.New("dial tcp: connection refused"),
		// Owner decision 5: billing, key and model failures fall back.
		"401":         &providerError{Status: 401, Err: errors.New("key")},
		"402":         &providerError{Status: 402, Err: errors.New("billing")},
		"403":         &providerError{Status: 403, Err: errors.New("permission")},
		"404":         &providerError{Status: 404, Err: errors.New("model")},
		"400 billing": &providerError{Status: 400, Class: aiClassBilling, Err: errors.New("credit")},
		"400 model":   &providerError{Status: 400, Class: aiClassModel, Err: errors.New("model")},
	}
	for name, first := range cases {
		rec := &chainRecorder{}
		got, err := runProviderChain([]aiProvider{
			rec.provider("first", "", first),
			rec.provider("second", "second ok", nil),
		})
		if err != nil || got != "second ok" {
			t.Errorf("%s: got %q, %v; want the second provider's result", name, got, err)
		}
		if len(rec.calls) != 2 {
			t.Errorf("%s: providers called = %v", name, rec.calls)
		}
	}
}

func TestProviderChain_AllTransientFailuresReported(t *testing.T) {
	rec := &chainRecorder{}
	_, err := runProviderChain([]aiProvider{
		rec.provider("a", "", &providerError{Status: 503, Err: errors.New("down")}),
		rec.provider("b", "", errors.New("refused")),
	})
	if err == nil || !strings.Contains(err.Error(), "all AI providers failed") {
		t.Fatalf("err = %v", err)
	}
	if len(rec.calls) != 2 {
		t.Errorf("calls = %v", rec.calls)
	}
}

func TestRetryable_Table(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{errors.New("plain transport error"), true},
		{&providerError{Status: 429}, true},
		{&providerError{Status: 502}, true},
		{&providerError{Status: 529}, true},
		{&providerError{Status: 400}, false},
		{&providerError{Status: 413}, false},
		{&providerError{Status: 422}, false},
		{&providerError{Status: 401}, true},
		{&providerError{Status: 402}, true},
		{&providerError{Status: 403}, true},
		{&providerError{Status: 404}, true},
		{&providerError{Status: 400, Class: aiClassBilling}, true},
		{&providerError{Status: 400, Class: aiClassAuth}, true},
		{&providerError{Status: 400, Class: aiClassModel}, true},
		{&providerError{Refusal: true}, false},
		{fmt.Errorf("wrapped: %w", &providerError{Refusal: true}), false},
		{nil, false},
	}
	for _, c := range cases {
		if got := retryable(c.err); got != c.want {
			t.Errorf("retryable(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}

// statusServer answers every request with status and body.
func statusServer(t *testing.T, status int, body string) (*httptest.Server, *int) {
	t.Helper()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func useAnthropic(t *testing.T, url string) {
	t.Helper()
	old := anthropicBaseURL
	anthropicBaseURL = url
	t.Cleanup(func() { anthropicBaseURL = old })
}

func useGemini(t *testing.T, url string) {
	t.Helper()
	old := geminiBaseURL
	geminiBaseURL = url
	t.Cleanup(func() { geminiBaseURL = old })
}

func useOpenAI(t *testing.T, url string) {
	t.Helper()
	old := openaiBaseURL
	openaiBaseURL = url
	t.Cleanup(func() { openaiBaseURL = old })
}

func TestPostAnthropic_RefusalIsTypedNonRetryable(t *testing.T) {
	srv, _ := statusServer(t, 200, `{"stop_reason":"refusal","content":[]}`)
	useAnthropic(t, srv.URL)
	_, err := callAnthropic("k", "claude-opus-5-5", "", "hi", 10)
	var pe *providerError
	if !errors.As(err, &pe) || !pe.Refusal {
		t.Fatalf("err = %v, want a refusal providerError", err)
	}
	if retryable(err) {
		t.Error("a refusal must not be retryable")
	}
}

func TestPostAnthropic_StatusClassification(t *testing.T) {
	for status, want := range map[int]bool{400: false, 401: true, 402: true, 403: true, 404: true, 413: false, 422: false, 429: true, 503: true, 529: true} {
		srv, _ := statusServer(t, status, `{"error":"stub"}`)
		useAnthropic(t, srv.URL)
		_, err := callAnthropic("k", "claude-haiku-4-5", "", "hi", 10)
		if err == nil {
			t.Fatalf("%d: expected an error", status)
		}
		var pe *providerError
		if !errors.As(err, &pe) || pe.Status != status {
			t.Errorf("%d: err = %v, want providerError with the status", status, err)
		}
		if retryable(err) != want {
			t.Errorf("%d: retryable = %v, want %v", status, !want, want)
		}
	}
}

func TestCallGemini_SafetyBlockIsRefusal(t *testing.T) {
	srv, _ := statusServer(t, 200, `{"promptFeedback":{"blockReason":"SAFETY"},"candidates":[]}`)
	useGemini(t, srv.URL)
	_, err := callGemini("k", "m", "", "hi", 10)
	if err == nil || retryable(err) {
		t.Fatalf("err = %v, want a non-retryable refusal", err)
	}
}

func TestCallOpenAI_ContentFilterIsRefusal(t *testing.T) {
	srv, _ := statusServer(t, 200, `{"choices":[{"finish_reason":"content_filter","message":{"content":""}}]}`)
	useOpenAI(t, srv.URL)
	_, err := callOpenAI("k", "m", "", "hi", 10)
	if err == nil || retryable(err) {
		t.Fatalf("err = %v, want a non-retryable refusal", err)
	}
	srv2, _ := statusServer(t, 200, `{"choices":[{"finish_reason":"stop","message":{"content":null,"refusal":"I can't help with that."}}]}`)
	useOpenAI(t, srv2.URL)
	_, err = callOpenAI("k", "m", "", "hi", 10)
	if err == nil || retryable(err) {
		t.Fatalf("refusal field: err = %v, want a non-retryable refusal", err)
	}
}

// End to end through callWithFallback, all on local stubs.
func TestCallWithFallback_RefusalStopsAtAnthropic(t *testing.T) {
	a, _ := statusServer(t, 200, `{"stop_reason":"refusal","content":[]}`)
	g, gCalls := statusServer(t, 200, geminiOKReply)
	o, oCalls := statusServer(t, 200, openaiOKReply)
	useAnthropic(t, a.URL)
	useGemini(t, g.URL)
	useOpenAI(t, o.URL)
	t.Setenv("GEMINI_API_KEY", "g")
	t.Setenv("OPENAI_API_KEY", "o")

	if _, err := callWithFallback(Medium, "k", "sys", "hi", 10); err == nil {
		t.Fatal("expected the refusal to be returned")
	}
	if *gCalls != 0 || *oCalls != 0 {
		t.Errorf("fallbacks called after a refusal: gemini %d, openai %d", *gCalls, *oCalls)
	}
}

func TestCallWithFallback_BadRequestStopsAtAnthropic(t *testing.T) {
	a, _ := statusServer(t, 400, `{"error":"bad"}`)
	g, gCalls := statusServer(t, 200, geminiOKReply)
	useAnthropic(t, a.URL)
	useGemini(t, g.URL)
	t.Setenv("GEMINI_API_KEY", "g")
	t.Setenv("OPENAI_API_KEY", "")

	if _, err := callWithFallback(Simple, "k", "sys", "hi", 10); err == nil {
		t.Fatal("expected the 400 to be returned")
	}
	if *gCalls != 0 {
		t.Errorf("gemini called %d times after a 400", *gCalls)
	}
}

func TestCallWithFallback_OverloadFallsBackToGemini(t *testing.T) {
	a, aCalls := statusServer(t, 529, `{"error":"overloaded"}`)
	g, gCalls := statusServer(t, 200, geminiOKReply)
	useAnthropic(t, a.URL)
	useGemini(t, g.URL)
	t.Setenv("GEMINI_API_KEY", "g")
	t.Setenv("OPENAI_API_KEY", "")

	got, err := callWithFallback(Simple, "k", "sys", "hi", 10)
	if err != nil || got != "gemini ok" {
		t.Fatalf("got %q, %v", got, err)
	}
	if *aCalls != 1 || *gCalls != 1 {
		t.Errorf("calls: anthropic %d, gemini %d", *aCalls, *gCalls)
	}
}

// The web-search path falls back only on a transient failure too.
func TestCallClaudeWithSearch_RefusalDoesNotFallBack(t *testing.T) {
	a, aCalls := statusServer(t, 200, `{"stop_reason":"refusal","content":[]}`)
	g, gCalls := statusServer(t, 200, geminiOKReply)
	useAnthropic(t, a.URL)
	useGemini(t, g.URL)
	t.Setenv("GEMINI_API_KEY", "g")
	t.Setenv("OPENAI_API_KEY", "")

	if _, err := callClaudeWithSearch("k", "sys", "recipe for x", 10); err == nil {
		t.Fatal("expected the refusal to be returned")
	}
	if *aCalls != 1 {
		t.Errorf("anthropic called %d times, want 1 (no retry without search after a refusal)", *aCalls)
	}
	if *gCalls != 0 {
		t.Errorf("gemini called %d times after a refusal", *gCalls)
	}
}
