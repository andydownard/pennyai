package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// HYG-12: penny.go builds image content as []map[string]interface{} whose
// "source" is a map[string]string. The Gemini and OpenAI converters must read
// that shape, and must never send the content (base64 included) as text.

// productionImageContent is built exactly as parseItemsWithClaude and
// parseReceiptWithClaude build it.
func productionImageContent() []map[string]interface{} {
	return []map[string]interface{}{
		{
			"type": "image",
			"source": map[string]string{
				"type":       "base64",
				"media_type": "image/png",
				"data":       "QUJD",
			},
		},
		{"type": "text", "text": "what is in this photo"},
	}
}

func TestConvertToGeminiParts_ProductionImageShape(t *testing.T) {
	parts := convertToGeminiParts(productionImageContent())
	if len(parts) != 2 {
		t.Fatalf("got %d parts, want 2 (image + text): %v", len(parts), parts)
	}
	inline, ok := parts[0]["inline_data"].(map[string]interface{})
	if !ok {
		t.Fatalf("first part is not inline_data: %v", parts[0])
	}
	if inline["mime_type"] != "image/png" || inline["data"] != "QUJD" {
		t.Errorf("inline_data = %v, want image/png QUJD", inline)
	}
	if parts[1]["text"] != "what is in this photo" {
		t.Errorf("text part = %v", parts[1])
	}
}

func TestConvertToOpenAIContent_ProductionImageShape(t *testing.T) {
	out := convertToOpenAIContent(productionImageContent())
	parts, ok := out.([]map[string]interface{})
	if !ok {
		t.Fatalf("got %T, want a part list", out)
	}
	if len(parts) != 2 {
		t.Fatalf("got %d parts, want 2: %v", len(parts), parts)
	}
	if parts[0]["type"] != "image_url" {
		t.Fatalf("first part = %v, want image_url", parts[0])
	}
	iu, _ := parts[0]["image_url"].(map[string]string)
	if iu["url"] != "data:image/png;base64,QUJD" {
		t.Errorf("image url = %v", parts[0]["image_url"])
	}
	if parts[1]["type"] != "text" || parts[1]["text"] != "what is in this photo" {
		t.Errorf("text part = %v", parts[1])
	}
}

// No text part, in either converter, may carry the image data or a Go dump of
// the content.
func TestConverters_NeverSendBase64AsText(t *testing.T) {
	inputs := map[string]interface{}{
		"production shape": productionImageContent(),
		"image without source": []map[string]interface{}{
			{"type": "image", "data": "QUJD"},
			{"type": "text", "text": "hi"},
		},
		"image only, bad source": []map[string]interface{}{
			{"type": "image", "source": "QUJD"},
		},
		"unknown block": []map[string]interface{}{
			{"type": "audio", "data": "QUJD"},
		},
		"not a block list": 42,
	}
	for name, in := range inputs {
		for _, p := range convertToGeminiParts(in) {
			if s, ok := p["text"].(string); ok && (strings.Contains(s, "QUJD") || strings.Contains(s, "map[") || s == "42") {
				t.Errorf("%s: gemini text part carries content dump: %q", name, s)
			}
		}
		switch o := convertToOpenAIContent(in).(type) {
		case string:
			if strings.Contains(o, "QUJD") || strings.Contains(o, "map[") || o == "42" {
				t.Errorf("%s: openai string content carries content dump: %q", name, o)
			}
		case []map[string]interface{}:
			for _, p := range o {
				if s, ok := p["text"].(string); ok && (strings.Contains(s, "QUJD") || strings.Contains(s, "map[")) {
					t.Errorf("%s: openai text part carries content dump: %q", name, s)
				}
			}
		}
	}
}

// An image that cannot be converted is dropped; the text beside it is kept.
func TestConverters_DropBadImageKeepText(t *testing.T) {
	in := []map[string]interface{}{
		{"type": "image", "source": "nope"},
		{"type": "text", "text": "keep me"},
	}
	g := convertToGeminiParts(in)
	if len(g) != 1 || g[0]["text"] != "keep me" {
		t.Errorf("gemini parts = %v, want only the text", g)
	}
	o, ok := convertToOpenAIContent(in).([]map[string]interface{})
	if !ok || len(o) != 1 || o[0]["text"] != "keep me" {
		t.Errorf("openai parts = %v, want only the text", o)
	}
}

func TestConverters_StringContentUnchanged(t *testing.T) {
	g := convertToGeminiParts("milk and eggs")
	if len(g) != 1 || g[0]["text"] != "milk and eggs" {
		t.Errorf("gemini = %v", g)
	}
	if o := convertToOpenAIContent("milk and eggs"); o != "milk and eggs" {
		t.Errorf("openai = %v", o)
	}
}

// captureServer records the last request body and answers with reply.
func captureServer(t *testing.T, reply string) (*httptest.Server, *string, *int) {
	t.Helper()
	body := ""
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return srv, &body, &calls
}

const geminiOKReply = `{"candidates":[{"content":{"parts":[{"text":"gemini ok"}]}}]}`
const openaiOKReply = `{"choices":[{"message":{"content":"openai ok"}}]}`

func TestCallGemini_SendsInlineData(t *testing.T) {
	srv, body, _ := captureServer(t, geminiOKReply)
	old := geminiBaseURL
	geminiBaseURL = srv.URL
	t.Cleanup(func() { geminiBaseURL = old })

	got, err := callGemini("k", "gemini-2.5-pro", "sys", productionImageContent(), 100)
	if err != nil || got != "gemini ok" {
		t.Fatalf("got %q, %v", got, err)
	}
	var req struct {
		Contents []struct {
			Parts []map[string]interface{} `json:"parts"`
		} `json:"contents"`
	}
	if err := json.Unmarshal([]byte(*body), &req); err != nil {
		t.Fatalf("body not JSON: %v", err)
	}
	found := false
	for _, p := range req.Contents[0].Parts {
		if inline, ok := p["inline_data"].(map[string]interface{}); ok && inline["data"] == "QUJD" {
			found = true
		}
		if s, ok := p["text"].(string); ok && strings.Contains(s, "QUJD") {
			t.Errorf("image data sent as text: %q", s)
		}
	}
	if !found {
		t.Errorf("no inline_data part in request: %s", *body)
	}
}

func TestCallOpenAI_SendsImageURL(t *testing.T) {
	srv, body, _ := captureServer(t, openaiOKReply)
	old := openaiBaseURL
	openaiBaseURL = srv.URL
	t.Cleanup(func() { openaiBaseURL = old })

	got, err := callOpenAI("k", "o3", "sys", productionImageContent(), 100)
	if err != nil || got != "openai ok" {
		t.Fatalf("got %q, %v", got, err)
	}
	if !strings.Contains(*body, `"url":"data:image/png;base64,QUJD"`) {
		t.Errorf("no image_url part in request: %s", *body)
	}
	if strings.Contains(*body, "map[") {
		t.Errorf("request carries a Go dump of the content: %s", *body)
	}
}

// Content with nothing a provider can read is an error, not a text dump.
func TestCallGemini_UnsupportedContentIsAnError(t *testing.T) {
	srv, _, calls := captureServer(t, geminiOKReply)
	old := geminiBaseURL
	geminiBaseURL = srv.URL
	t.Cleanup(func() { geminiBaseURL = old })

	if _, err := callGemini("k", "m", "", []map[string]interface{}{{"type": "image", "source": "x"}}, 10); err == nil {
		t.Error("expected an error for content with no usable block")
	}
	if *calls != 0 {
		t.Errorf("provider called %d times for unusable content", *calls)
	}
}
