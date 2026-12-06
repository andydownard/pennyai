package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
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
	// Non-string, non-slice type should fallback to fmt.Sprintf
	content := 42
	parts := convertToGeminiParts(content)
	if len(parts) != 1 {
		t.Fatalf("expected 1 part, got %d", len(parts))
	}
	if parts[0]["text"] != "42" {
		t.Errorf("expected '42', got %v", parts[0]["text"])
	}
}

func TestConvertToGeminiParts_EmptySliceFallback(t *testing.T) {
	// A slice with no recognized blocks should fallback to string representation
	content := []interface{}{
		map[string]interface{}{"type": "unknown", "data": "foo"},
	}
	parts := convertToGeminiParts(content)
	if len(parts) != 1 {
		t.Fatalf("expected 1 fallback part, got %d", len(parts))
	}
	// Should be a stringified version of the content
	if _, ok := parts[0]["text"]; !ok {
		t.Error("expected text key in fallback part")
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
	// Non-string, non-slice falls back to fmt.Sprintf
	result := convertToOpenAIContent(12345)
	s, ok := result.(string)
	if !ok {
		t.Fatalf("expected string fallback, got %T", result)
	}
	if s != "12345" {
		t.Errorf("expected '12345', got %q", s)
	}
}

func TestConvertToOpenAIContent_EmptySliceFallback(t *testing.T) {
	content := []interface{}{
		map[string]interface{}{"type": "weird"},
	}
	result := convertToOpenAIContent(content)
	s, ok := result.(string)
	if !ok {
		t.Fatalf("expected string fallback for unrecognized blocks, got %T", result)
	}
	if s == "" {
		t.Error("expected non-empty fallback string")
	}
}

// =============================================================================
// callWithFallback (from penny.go) — integration test with httptest
// =============================================================================

func TestCallWithFallback_AnthropicFailsGeminiSucceeds(t *testing.T) {
	// No request leaves the machine: the default transport is stubbed, so
	// Anthropic answers 500 and Gemini answers a valid result.
	t.Setenv("GEMINI_API_KEY", "gemini-test-key")
	t.Setenv("OPENAI_API_KEY", "")
	var mu sync.Mutex
	var hosts []string
	stubDefaultTransport(t, func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		hosts = append(hosts, aiProviderOf(r))
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, ":generateContent") {
			b, _ := json.Marshal(map[string]interface{}{
				"candidates": []map[string]interface{}{
					{"content": map[string]interface{}{
						"parts": []map[string]interface{}{{"text": "fallback gemini result"}},
					}},
				},
			})
			return stubResponse(200, string(b)), nil
		}
		return stubResponse(500, `{"error":"overloaded"}`), nil
	})

	got, err := callWithFallback(Simple, "fake-key", "system", "hello", 100)
	if err != nil {
		t.Fatalf("callWithFallback: %v", err)
	}
	if got != "fallback gemini result" {
		t.Fatalf("result = %q, want the Gemini fallback", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(hosts) == 0 || hosts[0] != "anthropic" || hosts[len(hosts)-1] != "gemini" {
		t.Fatalf("providers called %v, want Anthropic first and Gemini last", hosts)
	}
}

// aiProviderOf names the provider a request is for, from its path (the base
// URLs point at local servers in tests).
func aiProviderOf(r *http.Request) string {
	switch {
	case strings.HasSuffix(r.URL.Path, "/v1/messages"):
		return "anthropic"
	case strings.HasSuffix(r.URL.Path, ":generateContent"):
		return "gemini"
	case strings.HasSuffix(r.URL.Path, "/v1/chat/completions"):
		return "openai"
	}
	return r.URL.Host + r.URL.Path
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
	// callWithFallback tries Anthropic, then Gemini, then OpenAI. Every
	// provider answers 500 from a stubbed transport (no real request), and
	// the order of the requests is checked.
	t.Setenv("GEMINI_API_KEY", "gemini-test-key")
	t.Setenv("OPENAI_API_KEY", "openai-test-key")
	var mu sync.Mutex
	var hosts []string
	stubDefaultTransport(t, func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		if p := aiProviderOf(r); len(hosts) == 0 || hosts[len(hosts)-1] != p {
			hosts = append(hosts, p)
		}
		mu.Unlock()
		return stubResponse(500, `{"error":"down"}`), nil
	})

	_, err := callWithFallback(Simple, "anthropic-test-key", "system", "test", 100)
	if err == nil {
		t.Fatal("expected error when every provider fails")
	}
	if !contains(err.Error(), "all AI providers failed") {
		t.Errorf("expected 'all AI providers failed' in error, got: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"anthropic", "gemini", "openai"}
	if fmt.Sprint(hosts) != fmt.Sprint(want) {
		t.Fatalf("providers called in order %v, want %v", hosts, want)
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
