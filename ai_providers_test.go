package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
)

// =============================================================================
// convertToGeminiParts
// =============================================================================

func TestConvertToGeminiParts_StringContent(t *testing.T) {
	parts := convertToGeminiParts("hello world")
	if len(parts) != 1 {
		t.Fatalf("expected 1 part, got %d", len(parts))
	}
	if parts[0]["text"] != "hello world" {
		t.Errorf("expected text 'hello world', got %v", parts[0]["text"])
	}
}

func TestConvertToGeminiParts_TextBlocks(t *testing.T) {
	content := []interface{}{
		map[string]interface{}{"type": "text", "text": "first"},
		map[string]interface{}{"type": "text", "text": "second"},
	}
	parts := convertToGeminiParts(content)
	if len(parts) != 2 {
		t.Fatalf("expected 2 parts, got %d", len(parts))
	}
	if parts[0]["text"] != "first" {
		t.Errorf("expected 'first', got %v", parts[0]["text"])
	}
	if parts[1]["text"] != "second" {
		t.Errorf("expected 'second', got %v", parts[1]["text"])
	}
}

func TestConvertToGeminiParts_ImageBlocks(t *testing.T) {
	content := []interface{}{
		map[string]interface{}{
			"type": "image",
			"source": map[string]interface{}{
				"type":       "base64",
				"media_type": "image/png",
				"data":       "iVBORw0KGgo=",
			},
		},
	}
	parts := convertToGeminiParts(content)
	if len(parts) != 1 {
		t.Fatalf("expected 1 part, got %d", len(parts))
	}
	inlineData, ok := parts[0]["inline_data"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected inline_data map, got %T", parts[0]["inline_data"])
	}
	if inlineData["mime_type"] != "image/png" {
		t.Errorf("expected mime_type 'image/png', got %v", inlineData["mime_type"])
	}
	if inlineData["data"] != "iVBORw0KGgo=" {
		t.Errorf("expected data 'iVBORw0KGgo=', got %v", inlineData["data"])
	}
}

func TestConvertToGeminiParts_MixedContent(t *testing.T) {
	content := []interface{}{
		map[string]interface{}{
			"type": "image",
			"source": map[string]interface{}{
				"type":       "base64",
				"media_type": "image/jpeg",
				"data":       "abc123",
			},
		},
		map[string]interface{}{"type": "text", "text": "describe this image"},
	}
	parts := convertToGeminiParts(content)
	if len(parts) != 2 {
		t.Fatalf("expected 2 parts, got %d", len(parts))
	}
	// First part should be inline_data
	if _, ok := parts[0]["inline_data"]; !ok {
		t.Error("expected first part to have inline_data")
	}
	// Second part should be text
	if parts[1]["text"] != "describe this image" {
		t.Errorf("expected text part, got %v", parts[1])
	}
}

func TestConvertToGeminiParts_UnknownContentType(t *testing.T) {
	// Content that is neither a string nor a block list has nothing to send;
	// it is never dumped as text (HYG-12).
	if parts := convertToGeminiParts(42); len(parts) != 0 {
		t.Fatalf("expected no parts, got %v", parts)
	}
}

func TestConvertToGeminiParts_EmptySliceFallback(t *testing.T) {
	// A slice with no recognized blocks yields no parts, never a text dump.
	content := []interface{}{
		map[string]interface{}{"type": "unknown", "data": "foo"},
	}
	if parts := convertToGeminiParts(content); len(parts) != 0 {
		t.Fatalf("expected no parts, got %v", parts)
	}
}

// =============================================================================
// convertToOpenAIContent
// =============================================================================

func TestConvertToOpenAIContent_StringPassthrough(t *testing.T) {
	result := convertToOpenAIContent("just a string")
	s, ok := result.(string)
	if !ok {
		t.Fatalf("expected string, got %T", result)
	}
	if s != "just a string" {
		t.Errorf("expected 'just a string', got %q", s)
	}
}

func TestConvertToOpenAIContent_TextBlocks(t *testing.T) {
	content := []interface{}{
		map[string]interface{}{"type": "text", "text": "hello"},
		map[string]interface{}{"type": "text", "text": "world"},
	}
	result := convertToOpenAIContent(content)
	parts, ok := result.([]map[string]interface{})
	if !ok {
		t.Fatalf("expected []map[string]interface{}, got %T", result)
	}
	if len(parts) != 2 {
		t.Fatalf("expected 2 parts, got %d", len(parts))
	}
	if parts[0]["type"] != "text" || parts[0]["text"] != "hello" {
		t.Errorf("unexpected first part: %v", parts[0])
	}
	if parts[1]["type"] != "text" || parts[1]["text"] != "world" {
		t.Errorf("unexpected second part: %v", parts[1])
	}
}

func TestConvertToOpenAIContent_ImageBlocks(t *testing.T) {
	content := []interface{}{
		map[string]interface{}{
			"type": "image",
			"source": map[string]interface{}{
				"type":       "base64",
				"media_type": "image/png",
				"data":       "iVBORw0KGgo=",
			},
		},
	}
	result := convertToOpenAIContent(content)
	parts, ok := result.([]map[string]interface{})
	if !ok {
		t.Fatalf("expected []map[string]interface{}, got %T", result)
	}
	if len(parts) != 1 {
		t.Fatalf("expected 1 part, got %d", len(parts))
	}
	if parts[0]["type"] != "image_url" {
		t.Errorf("expected type 'image_url', got %v", parts[0]["type"])
	}
	imgURL, ok := parts[0]["image_url"].(map[string]string)
	if !ok {
		t.Fatalf("expected image_url map[string]string, got %T", parts[0]["image_url"])
	}
	expected := "data:image/png;base64,iVBORw0KGgo="
	if imgURL["url"] != expected {
		t.Errorf("expected url %q, got %q", expected, imgURL["url"])
	}
}

func TestConvertToOpenAIContent_MixedContent(t *testing.T) {
	content := []interface{}{
		map[string]interface{}{"type": "text", "text": "look at this"},
		map[string]interface{}{
			"type": "image",
			"source": map[string]interface{}{
				"type":       "base64",
				"media_type": "image/jpeg",
				"data":       "abc123",
			},
		},
	}
	result := convertToOpenAIContent(content)
	parts, ok := result.([]map[string]interface{})
	if !ok {
		t.Fatalf("expected []map[string]interface{}, got %T", result)
	}
	if len(parts) != 2 {
		t.Fatalf("expected 2 parts, got %d", len(parts))
	}
	if parts[0]["type"] != "text" {
		t.Error("expected first part to be text type")
	}
	if parts[1]["type"] != "image_url" {
		t.Error("expected second part to be image_url type")
	}
}

func TestConvertToOpenAIContent_UnknownType(t *testing.T) {
	// Non-string, non-slice content has nothing to send (HYG-12).
	if result := convertToOpenAIContent(12345); result != nil {
		t.Fatalf("expected nil, got %#v", result)
	}
}

func TestConvertToOpenAIContent_EmptySliceFallback(t *testing.T) {
	content := []interface{}{
		map[string]interface{}{"type": "weird"},
	}
	if result := convertToOpenAIContent(content); result != nil {
		t.Fatalf("expected nil for unrecognized blocks, got %#v", result)
	}
}

// =============================================================================
// callWithFallback (from penny.go) — integration test with httptest
// =============================================================================

func TestCallWithFallback_AnthropicFailsGeminiSucceeds(t *testing.T) {
	// Anthropic answers 500, a transient failure, so Gemini is tried and its
	// answer returned. Both are local servers; nothing leaves the machine.
	order := &providerOrder{}
	useAnthropic(t, order.server(t, "anthropic", http.StatusInternalServerError, `{"error":"overloaded"}`).URL)
	useGemini(t, order.server(t, "gemini", http.StatusOK, `{"candidates":[{"content":{"parts":[{"text":"fallback gemini result"}]}}]}`).URL)
	useOpenAI(t, order.server(t, "openai", http.StatusOK, `{"choices":[{"message":{"content":"openai must not run"}}]}`).URL)
	t.Setenv("GEMINI_API_KEY", "gemini-test-key")
	t.Setenv("OPENAI_API_KEY", "openai-test-key")

	got, err := callWithFallback(Simple, "fake-key", "system", "hello", 100)
	if err != nil || got != "fallback gemini result" {
		t.Fatalf("got %q, %v; want the Gemini result", got, err)
	}
	if want := []string{"anthropic", "gemini"}; fmt.Sprint(order.get()) != fmt.Sprint(want) {
		t.Fatalf("providers called %v, want %v", order.get(), want)
	}
}

// providerOrder records, in order, which local provider server each request
// reached.
type providerOrder struct {
	mu    sync.Mutex
	calls []string
}

func (o *providerOrder) server(t *testing.T, name string, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		o.mu.Lock()
		o.calls = append(o.calls, name)
		o.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (o *providerOrder) get() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.calls...)
}

func TestCallWithFallback_NoProviders(t *testing.T) {
	origGemini := os.Getenv("GEMINI_API_KEY")
	origOpenAI := os.Getenv("OPENAI_API_KEY")
	os.Setenv("GEMINI_API_KEY", "")
	os.Setenv("OPENAI_API_KEY", "")
	defer func() {
		os.Setenv("GEMINI_API_KEY", origGemini)
		os.Setenv("OPENAI_API_KEY", origOpenAI)
	}()

	_, err := callWithFallback(Simple, "", "system", "hello", 100)
	if err == nil {
		t.Fatal("expected error with no providers")
	}
	if err.Error() != "no AI providers configured" {
		t.Errorf("unexpected error message: %v", err)
	}
}

func TestCallWithFallback_ProviderChainOrder(t *testing.T) {
	// All three providers fail with a transient 503 on local servers, so each
	// is tried once, in the order Anthropic, Gemini, OpenAI, and the error
	// reports that all failed.
	order := &providerOrder{}
	useAnthropic(t, order.server(t, "anthropic", http.StatusServiceUnavailable, `{"error":"down"}`).URL)
	useGemini(t, order.server(t, "gemini", http.StatusServiceUnavailable, `{"error":"down"}`).URL)
	useOpenAI(t, order.server(t, "openai", http.StatusServiceUnavailable, `{"error":"down"}`).URL)
	t.Setenv("GEMINI_API_KEY", "gemini-test-key")
	t.Setenv("OPENAI_API_KEY", "openai-test-key")

	_, err := callWithFallback(Simple, "anthropic-test-key", "system", "test", 100)
	if err == nil {
		t.Fatal("expected error when every provider fails")
	}
	if !contains(err.Error(), "all AI providers failed") {
		t.Errorf("expected 'all AI providers failed' in error, got: %v", err)
	}
	if want := []string{"anthropic", "gemini", "openai"}; fmt.Sprint(order.get()) != fmt.Sprint(want) {
		t.Fatalf("providers called in order %v, want %v", order.get(), want)
	}
}

func TestCallWithFallback_ClientErrorStopsChain(t *testing.T) {
	// A 400 is the request's fault, not the provider's: the chain stops at
	// Anthropic and the weaker providers are never asked.
	order := &providerOrder{}
	useAnthropic(t, order.server(t, "anthropic", http.StatusBadRequest, `{"error":"bad request"}`).URL)
	useGemini(t, order.server(t, "gemini", http.StatusOK, `{"candidates":[{"content":{"parts":[{"text":"gemini must not run"}]}}]}`).URL)
	useOpenAI(t, order.server(t, "openai", http.StatusOK, `{"choices":[{"message":{"content":"openai must not run"}}]}`).URL)
	t.Setenv("GEMINI_API_KEY", "gemini-test-key")
	t.Setenv("OPENAI_API_KEY", "openai-test-key")

	if _, err := callWithFallback(Simple, "anthropic-test-key", "system", "test", 100); err == nil {
		t.Fatal("expected the 400 to be returned as an error")
	}
	if want := []string{"anthropic"}; fmt.Sprint(order.get()) != fmt.Sprint(want) {
		t.Fatalf("providers called %v, want %v", order.get(), want)
	}
}

// =============================================================================
// Complexity constants
// =============================================================================

func TestComplexityConstants(t *testing.T) {
	// Verify the iota values are as expected
	if Simple != 0 {
		t.Errorf("Simple should be 0, got %d", Simple)
	}
	if Medium != 1 {
		t.Errorf("Medium should be 1, got %d", Medium)
	}
	if Hard != 2 {
		t.Errorf("Hard should be 2, got %d", Hard)
	}
}

// =============================================================================
// Model maps
// =============================================================================

func TestModelMapsComplete(t *testing.T) {
	// Ensure all complexity tiers have entries in each provider's model map
	tiers := []Complexity{Simple, Medium, Hard}
	for _, tier := range tiers {
		if _, ok := anthropicModels[tier]; !ok {
			t.Errorf("anthropicModels missing tier %d", tier)
		}
		if _, ok := geminiModels[tier]; !ok {
			t.Errorf("geminiModels missing tier %d", tier)
		}
		if _, ok := openaiModels[tier]; !ok {
			t.Errorf("openaiModels missing tier %d", tier)
		}
	}
}

// contains checks if substr is in s. Helper to avoid importing strings in test.
func contains(s, substr string) bool {
	return len(s) >= len(substr) && searchStr(s, substr)
}

func searchStr(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
