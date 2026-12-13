package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// =============================================================================
// MULTI-PROVIDER AI WITH MODEL TIERING AND FALLBACK
//
// Three providers: Anthropic (Claude), Google (Gemini), OpenAI (GPT)
// Three complexity tiers: simple, medium, hard
// Fallback chain: primary provider fails → try next → try last
// =============================================================================

// Complexity determines which model tier to use per provider.
type Complexity int

const (
	// Simple: text parsing, single items, greetings. Cheapest/fastest models.
	Simple Complexity = iota
	// Medium: multi-item commands, list operations, brand disambiguation.
	Medium
	// Hard: image parsing, receipt reading, complex multi-step reasoning.
	Hard
)

// Model mapping per provider and complexity tier.
var anthropicModels = map[Complexity]string{
	Simple: "claude-haiku-4-5",
	Medium: "claude-sonnet-5-5",
	Hard:   "claude-opus-5-5",
}

var geminiModels = map[Complexity]string{
	Simple: "gemini-2.0-flash-lite",
	Medium: "gemini-2.0-flash",
	Hard:   "gemini-2.5-pro",
}

var openaiModels = map[Complexity]string{
	Simple: "gpt-4o-mini",
	Medium: "gpt-4o",
	Hard:   "o3",
}

// aiHTTPClient is shared across all AI provider calls.
// 90s stays under Cloudflare's 100s proxy limit in front of the app.
var aiHTTPClient = &http.Client{Timeout: 90 * time.Second}

// providerError is a failure reported by an AI provider: an HTTP status other
// than 200, or a refusal to answer. Errors of any other type (transport
// failures, undecodable bodies, empty answers) are not providerErrors.
type providerError struct {
	Status  int    // HTTP status, 0 when the provider answered 200
	Refusal bool   // the model declined the request
	Class   string // aiClassBilling, aiClassAuth, aiClassModel, or "" (see classify*Error)
	Err     error
}

// Failure classes of the provider's account rather than the request (owner
// decision 5, 2026-12-05). Each falls back to the next provider.
const (
	aiClassBilling = "billing" // out of credit, billing disabled or not active
	aiClassAuth    = "auth"    // revoked, invalid or unpermitted key
	aiClassModel   = "model"   // unknown or retired model
)

func (e *providerError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	if e.Refusal {
		return "provider declined the request"
	}
	return fmt.Sprintf("provider returned %d", e.Status)
}

func (e *providerError) Unwrap() error { return e.Err }

// statusClass is the class a status implies when the body names none:
// 401 and 403 are the key, 402 is billing, 404 is the model.
func statusClass(status int) string {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return aiClassAuth
	case http.StatusPaymentRequired:
		return aiClassBilling
	case http.StatusNotFound:
		return aiClassModel
	}
	return ""
}

// classifyAnthropicError reads the error type field of an Anthropic error
// body. Anthropic sends a too-low credit balance as a 400 invalid_request_error,
// the one billing failure without a type of its own, so only that case reads
// the message, and only its fixed opening words.
func classifyAnthropicError(status int, body []byte) string {
	var e struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil {
		switch e.Error.Type {
		case "billing_error":
			return aiClassBilling
		case "authentication_error", "permission_error":
			return aiClassAuth
		case "not_found_error":
			return aiClassModel
		case "invalid_request_error":
			if status == http.StatusBadRequest && strings.HasPrefix(e.Error.Message, "Your credit balance is too low") {
				return aiClassBilling
			}
		}
	}
	return statusClass(status)
}

// classifyGeminiError reads a Google API error's ErrorInfo reason and status.
func classifyGeminiError(status int, body []byte) string {
	var e struct {
		Error struct {
			Status  string `json:"status"`
			Details []struct {
				Reason string `json:"reason"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil {
		for _, d := range e.Error.Details {
			switch d.Reason {
			case "API_KEY_INVALID", "API_KEY_EXPIRED", "API_KEY_SERVICE_BLOCKED":
				return aiClassAuth
			case "BILLING_DISABLED":
				return aiClassBilling
			}
		}
		switch e.Error.Status {
		case "UNAUTHENTICATED", "PERMISSION_DENIED":
			return aiClassAuth
		case "NOT_FOUND":
			return aiClassModel
		}
	}
	return statusClass(status)
}

// classifyOpenAIError reads an OpenAI error's code and type.
func classifyOpenAIError(status int, body []byte) string {
	var e struct {
		Error struct {
			Type string `json:"type"`
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil {
		switch e.Error.Code {
		case "invalid_api_key", "invalid_organization":
			return aiClassAuth
		case "insufficient_quota", "billing_not_active", "billing_hard_limit_reached":
			return aiClassBilling
		case "model_not_found":
			return aiClassModel
		}
		if e.Error.Type == "insufficient_quota" {
			return aiClassBilling
		}
	}
	return statusClass(status)
}

// newStatusError builds the providerError for a non-200 answer. A classified
// failure keeps only provider, model, status and class: key errors can echo
// the key back in the body, and that text must not reach a log.
func newStatusError(provider, model string, status int, body []byte, class string) *providerError {
	if class != "" {
		return &providerError{Status: status, Class: class, Err: fmt.Errorf("%s %s returned %d (class=%s)", provider, model, status, class)}
	}
	return &providerError{Status: status, Err: fmt.Errorf("%s %s returned %d: %s", provider, model, status, string(body))}
}

// aiFailureClass names err's class for a log line: a provider class, or
// "refusal", "transient" or "request".
func aiFailureClass(err error) string {
	var pe *providerError
	switch {
	case err == nil:
		return ""
	case !errors.As(err, &pe):
		return "transient"
	case pe.Refusal:
		return "refusal"
	case pe.Class != "":
		return pe.Class
	case retryable(err):
		return "transient"
	}
	return "request"
}

// retryable reports whether another provider may be tried after err. A
// failure of the provider itself qualifies: a transport error, or status 408,
// 429, 5xx or 529. So does a failure of the account (owner decision 5): a
// billing, key or model class, or a bare 401, 402, 403 or 404. A refusal, or
// a 4xx caused by the request (400, 413, 422), is not: another model would
// only be asked the same thing, and a user must not be able to push a request
// onto a weaker model by writing content the first one rejects.
func retryable(err error) bool {
	if err == nil {
		return false
	}
	var pe *providerError
	if !errors.As(err, &pe) {
		return true
	}
	if pe.Refusal {
		return false
	}
	if pe.Class != "" || statusClass(pe.Status) != "" {
		return true
	}
	switch {
	case pe.Status == http.StatusRequestTimeout, pe.Status == http.StatusTooManyRequests:
		return true
	case pe.Status >= 500 && pe.Status <= 599:
		return true
	}
	return false
}

// =============================================================================
// ANTHROPIC (Claude)
// =============================================================================

// anthropicThinks reports whether a model thinks by default. Thinking tokens
// count against max_tokens, so these models need room beyond the answer.
func anthropicThinks(model string) bool {
	return !strings.HasPrefix(model, "claude-haiku")
}

// anthropicMinTokensThinking keeps a thinking model from spending the whole
// max_tokens on reasoning and returning no answer.
const anthropicMinTokensThinking = 16000

// anthropicRequestBody builds a Messages API request. Current Opus and Sonnet
// models always think; effort "low" keeps extraction fast and cheap, and
// fallbacks "default" re-serves a safety-classifier refusal on another model.
func anthropicRequestBody(model, system string, content interface{}, maxTokens int, tools []map[string]interface{}) map[string]interface{} {
	body := map[string]interface{}{
		"model":      model,
		"max_tokens": maxTokens,
		"messages": []map[string]interface{}{
			{"role": "user", "content": content},
		},
	}
	if system != "" {
		body["system"] = system
	}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	if anthropicThinks(model) {
		if maxTokens < anthropicMinTokensThinking {
			body["max_tokens"] = anthropicMinTokensThinking
		}
		body["output_config"] = map[string]interface{}{"effort": "low"}
		body["fallbacks"] = "default"
	}
	return body
}

// anthropicResponse is the subset of a Messages API response we read.
type anthropicResponse struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	StopReason string `json:"stop_reason"`
}

// anthropicText joins the text blocks of a response. Thinking blocks come
// first on current models, so the first block is not the answer.
func anthropicText(model string, r anthropicResponse) (string, error) {
	if r.StopReason == "refusal" {
		return "", &providerError{Refusal: true, Err: fmt.Errorf("claude %s declined the request", model)}
	}
	var texts []string
	for _, block := range r.Content {
		if block.Type == "text" && block.Text != "" {
			texts = append(texts, block.Text)
		}
	}
	if len(texts) == 0 {
		return "", fmt.Errorf("empty response from Claude %s (stop_reason %s)", model, r.StopReason)
	}
	return strings.TrimSpace(strings.Join(texts, "\n")), nil
}

// anthropicBaseURL is a variable so tests can point it at a local server.
var anthropicBaseURL = "https://api.anthropic.com"

func postAnthropic(apiKey, model string, body map[string]interface{}) (string, error) {
	bodyBytes, err := json.Marshal(body)
	if err != nil {
		return "", fmt.Errorf("marshaling request: %w", err)
	}
	req, err := http.NewRequest("POST", anthropicBaseURL+"/v1/messages", strings.NewReader(string(bodyBytes)))
	if err != nil {
		return "", fmt.Errorf("creating request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", apiKey)
	req.Header.Set("anthropic-version", "2023-06-01")
	if _, ok := body["fallbacks"]; ok {
		req.Header.Set("anthropic-beta", "server-side-fallback-2026-07-01")
	}

	resp, err := aiHTTPClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("calling Anthropic: %w", stripURLFromError(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", newStatusError("anthropic", model, resp.StatusCode, b, classifyAnthropicError(resp.StatusCode, b))
	}
	var apiResp anthropicResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return "", fmt.Errorf("decoding response: %w", err)
	}
	return anthropicText(model, apiResp)
}

func callAnthropic(apiKey, model, system string, content interface{}, maxTokens int) (string, error) {
	return postAnthropic(apiKey, model, anthropicRequestBody(model, system, content, maxTokens, nil))
}

func callAnthropicWithSearch(apiKey, model, system string, content interface{}, maxTokens int) (string, error) {
	tools := []map[string]interface{}{
		{"type": "web_search_20260209", "name": "web_search", "max_uses": 3},
	}
	return postAnthropic(apiKey, model, anthropicRequestBody(model, system, content, maxTokens, tools))
}

// =============================================================================
// GOOGLE GEMINI
// =============================================================================

// geminiBaseURL is a variable so tests can point it at a local server.
var geminiBaseURL = "https://generativelanguage.googleapis.com"

func callGemini(apiKey, model, system string, content interface{}, maxTokens int) (string, error) {
	// Convert content to Gemini format
	parts := convertToGeminiParts(content)
	if len(parts) == 0 {
		return "", fmt.Errorf("gemini %s: no supported content blocks", model)
	}

	reqBody := map[string]interface{}{
		"contents": []map[string]interface{}{
			{"role": "user", "parts": parts},
		},
		"generationConfig": map[string]interface{}{
			"maxOutputTokens": maxTokens,
		},
	}
	if system != "" {
		reqBody["systemInstruction"] = map[string]interface{}{
			"parts": []map[string]string{{"text": system}},
		}
	}

	bodyBytes, err := json.Marshal(reqBody)
	if err != nil {
		return "", fmt.Errorf("marshaling Gemini request: %w", err)
	}

	// The key goes in the x-goog-api-key header, never the URL: a transport
	// error prints the URL, and that text reaches logs.
	endpoint := fmt.Sprintf("%s/v1beta/models/%s:generateContent", geminiBaseURL, model)
	req, err := http.NewRequest("POST", endpoint, strings.NewReader(string(bodyBytes)))
	if err != nil {
		return "", fmt.Errorf("creating Gemini request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", apiKey)

	resp, err := aiHTTPClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("calling Gemini: %w", stripURLFromError(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", newStatusError("gemini", model, resp.StatusCode, body, classifyGeminiError(resp.StatusCode, body))
	}

	var apiResp struct {
		PromptFeedback struct {
			BlockReason string `json:"blockReason"`
		} `json:"promptFeedback"`
		Candidates []struct {
			FinishReason string `json:"finishReason"`
			Content      struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return "", fmt.Errorf("decoding Gemini response: %w", err)
	}
	if apiResp.PromptFeedback.BlockReason != "" {
		return "", &providerError{Refusal: true, Err: fmt.Errorf("gemini %s blocked the request (%s)", model, apiResp.PromptFeedback.BlockReason)}
	}
	if len(apiResp.Candidates) > 0 && geminiRefusalReasons[apiResp.Candidates[0].FinishReason] {
		return "", &providerError{Refusal: true, Err: fmt.Errorf("gemini %s declined the request (%s)", model, apiResp.Candidates[0].FinishReason)}
	}
	if len(apiResp.Candidates) == 0 || len(apiResp.Candidates[0].Content.Parts) == 0 {
		return "", fmt.Errorf("empty response from Gemini %s", model)
	}
	return strings.TrimSpace(apiResp.Candidates[0].Content.Parts[0].Text), nil
}

// geminiRefusalReasons are finish reasons that mean the model declined.
var geminiRefusalReasons = map[string]bool{
	"SAFETY": true, "RECITATION": true, "BLOCKLIST": true,
	"PROHIBITED_CONTENT": true, "SPII": true, "IMAGE_SAFETY": true,
}

// normalizeContentBlocks turns Anthropic-style content into the generic shape
// the converters read: a string stays a string; anything else is JSON
// round-tripped, so []map[string]interface{} with a map[string]string source
// (how penny.go builds image content) becomes []interface{} of
// map[string]interface{}. Content that does not survive the round trip is nil.
func normalizeContentBlocks(content interface{}) interface{} {
	if s, ok := content.(string); ok {
		return s
	}
	b, err := json.Marshal(content)
	if err != nil {
		return nil
	}
	var out interface{}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil
	}
	return out
}

// imageSource returns the media type and base64 data of an image block, or
// ok false when the block has no usable source.
func imageSource(block map[string]interface{}) (mediaType, data string, ok bool) {
	src, isMap := block["source"].(map[string]interface{})
	if !isMap {
		return "", "", false
	}
	mediaType, _ = src["media_type"].(string)
	data, _ = src["data"].(string)
	if mediaType == "" || data == "" {
		return "", "", false
	}
	return mediaType, data, true
}

// convertToGeminiParts converts Anthropic-style content to Gemini parts.
// Text and image blocks are kept; an image without a usable source and any
// other block are dropped. Content is never sent as a text dump: if nothing
// is usable the result is empty and callGemini returns an error.
func convertToGeminiParts(content interface{}) []map[string]interface{} {
	switch c := normalizeContentBlocks(content).(type) {
	case string:
		return []map[string]interface{}{{"text": c}}
	case []interface{}:
		var parts []map[string]interface{}
		for _, block := range c {
			m, ok := block.(map[string]interface{})
			if !ok {
				continue
			}
			switch m["type"] {
			case "text":
				if text, ok := m["text"].(string); ok {
					parts = append(parts, map[string]interface{}{"text": text})
				}
			case "image":
				if mediaType, data, ok := imageSource(m); ok {
					parts = append(parts, map[string]interface{}{
						"inline_data": map[string]interface{}{
							"mime_type": mediaType,
							"data":      data,
						},
					})
				}
			}
		}
		return parts
	default:
		return nil
	}
}

// =============================================================================
// OPENAI (GPT)
// =============================================================================

// openaiBaseURL is a variable so tests can point it at a local server.
var openaiBaseURL = "https://api.openai.com"

func callOpenAI(apiKey, model, system string, content interface{}, maxTokens int) (string, error) {
	messages := []map[string]interface{}{}
	if system != "" {
		messages = append(messages, map[string]interface{}{"role": "system", "content": system})
	}

	// Convert content to OpenAI format
	openaiContent := convertToOpenAIContent(content)
	if openaiContent == nil {
		return "", fmt.Errorf("openai %s: no supported content blocks", model)
	}
	messages = append(messages, map[string]interface{}{"role": "user", "content": openaiContent})

	reqBody := map[string]interface{}{
		"model":    model,
		"messages": messages,
		// o-series models reject max_tokens; max_completion_tokens works for all.
		"max_completion_tokens": maxTokens,
	}

	bodyBytes, err := json.Marshal(reqBody)
	if err != nil {
		return "", fmt.Errorf("marshaling OpenAI request: %w", err)
	}

	req, err := http.NewRequest("POST", openaiBaseURL+"/v1/chat/completions", strings.NewReader(string(bodyBytes)))
	if err != nil {
		return "", fmt.Errorf("creating OpenAI request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := aiHTTPClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("calling OpenAI: %w", stripURLFromError(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", newStatusError("openai", model, resp.StatusCode, body, classifyOpenAIError(resp.StatusCode, body))
	}

	var apiResp struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
				Refusal string `json:"refusal"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return "", fmt.Errorf("decoding OpenAI response: %w", err)
	}
	if len(apiResp.Choices) > 0 && (apiResp.Choices[0].Message.Refusal != "" || apiResp.Choices[0].FinishReason == "content_filter") {
		return "", &providerError{Refusal: true, Err: fmt.Errorf("openai %s declined the request", model)}
	}
	if len(apiResp.Choices) == 0 {
		return "", fmt.Errorf("empty response from OpenAI %s", model)
	}
	return strings.TrimSpace(apiResp.Choices[0].Message.Content), nil
}

// convertToOpenAIContent converts Anthropic-style content to OpenAI format: a
// string stays a string, blocks become a part list. Text and image blocks are
// kept; an image without a usable source and any other block are dropped.
// Content is never sent as a text dump: if nothing is usable the result is nil
// and callOpenAI returns an error.
func convertToOpenAIContent(content interface{}) interface{} {
	switch c := normalizeContentBlocks(content).(type) {
	case string:
		return c
	case []interface{}:
		var parts []map[string]interface{}
		for _, block := range c {
			m, ok := block.(map[string]interface{})
			if !ok {
				continue
			}
			switch m["type"] {
			case "text":
				if text, ok := m["text"].(string); ok {
					parts = append(parts, map[string]interface{}{
						"type": "text",
						"text": text,
					})
				}
			case "image":
				if mediaType, data, ok := imageSource(m); ok {
					parts = append(parts, map[string]interface{}{
						"type": "image_url",
						"image_url": map[string]string{
							"url": fmt.Sprintf("data:%s;base64,%s", mediaType, data),
						},
					})
				}
			}
		}
		if len(parts) == 0 {
			return nil
		}
		return parts
	default:
		return nil
	}
}
