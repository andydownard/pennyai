package main

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// Owner decision 5 (2026-12-05): an Anthropic billing failure, a revoked or
// invalid key, and a retired or unknown model fall back to Gemini, then
// OpenAI. Refusals and request-content 4xx still stop the chain. The receipt
// verdict and the structured receipt extraction stay Anthropic-only.

const (
	anthropicCreditBody   = `{"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API. Please go to Plans & Billing to upgrade or purchase credits."}}`
	anthropicBillingBody  = `{"type":"error","error":{"type":"billing_error","message":"billing problem"}}`
	anthropicAuthBody     = `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`
	anthropicPermBody     = `{"type":"error","error":{"type":"permission_error","message":"Your API key does not have permission to use the specified resource."}}`
	anthropicNotFoundBody = `{"type":"error","error":{"type":"not_found_error","message":"model: claude-retired-1"}}`
	anthropicContentBody  = `{"type":"error","error":{"type":"invalid_request_error","message":"messages.0.content.0.image.source.base64: invalid base64 data"}}`
	anthropicTooLargeBody = `{"type":"error","error":{"type":"request_too_large","message":"Request exceeds the maximum allowed number of bytes."}}`
)

func TestPostAnthropic_ErrorTypeClassification(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		class     string
		retryable bool
	}{
		{"credit balance too low", 400, anthropicCreditBody, aiClassBilling, true},
		{"billing_error 402", 402, anthropicBillingBody, aiClassBilling, true},
		{"402 without a body", 402, ``, aiClassBilling, true},
		{"authentication_error", 401, anthropicAuthBody, aiClassAuth, true},
		{"401 without a body", 401, `not json`, aiClassAuth, true},
		{"permission_error", 403, anthropicPermBody, aiClassAuth, true},
		{"unknown model 404", 404, anthropicNotFoundBody, aiClassModel, true},
		{"unknown model 400", 400, anthropicNotFoundBody, aiClassModel, true},
		{"bad content 400", 400, anthropicContentBody, "", false},
		{"content that quotes the credit text", 400, `{"type":"error","error":{"type":"invalid_request_error","message":"messages.0: Your credit balance is too low"}}`, "", false},
		{"400 without a type", 400, `{"error":"stub"}`, "", false},
		{"too large 413", 413, anthropicTooLargeBody, "", false},
		{"422", 422, `{"type":"error","error":{"type":"invalid_request_error","message":"unprocessable"}}`, "", false},
		{"overloaded 529", 529, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`, "", true},
	}
	for _, c := range cases {
		srv, _ := statusServer(t, c.status, c.body)
		useAnthropic(t, srv.URL)
		_, err := callAnthropic("k", "claude-haiku-4-5", "", "hi", 10)
		var pe *providerError
		if !errors.As(err, &pe) || pe.Status != c.status {
			t.Errorf("%s: err = %v, want providerError %d", c.name, err, c.status)
			continue
		}
		if pe.Class != c.class {
			t.Errorf("%s: class = %q, want %q", c.name, pe.Class, c.class)
		}
		if retryable(err) != c.retryable {
			t.Errorf("%s: retryable = %v, want %v", c.name, !c.retryable, c.retryable)
		}
	}
}

func TestCallGemini_KeyAndModelErrorsAreClassified(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		class     string
		retryable bool
	}{
		{"invalid key", 400, `{"error":{"code":400,"message":"API key not valid. Please pass a valid API key.","status":"INVALID_ARGUMENT","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"API_KEY_INVALID"}]}}`, aiClassAuth, true},
		{"billing disabled", 403, `{"error":{"code":403,"message":"billing","status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"BILLING_DISABLED"}]}}`, aiClassBilling, true},
		{"permission denied", 403, `{"error":{"code":403,"message":"denied","status":"PERMISSION_DENIED"}}`, aiClassAuth, true},
		{"unauthenticated", 401, `{"error":{"code":401,"message":"no","status":"UNAUTHENTICATED"}}`, aiClassAuth, true},
		{"unknown model", 404, `{"error":{"code":404,"message":"models/gemini-x is not found","status":"NOT_FOUND"}}`, aiClassModel, true},
		{"bad content", 400, `{"error":{"code":400,"message":"Request contains an invalid argument.","status":"INVALID_ARGUMENT"}}`, "", false},
	}
	for _, c := range cases {
		srv, _ := statusServer(t, c.status, c.body)
		useGemini(t, srv.URL)
		_, err := callGemini("k", "gemini-test", "", "hi", 10)
		var pe *providerError
		if !errors.As(err, &pe) {
			t.Errorf("%s: err = %v, want providerError", c.name, err)
			continue
		}
		if pe.Class != c.class {
			t.Errorf("%s: class = %q, want %q", c.name, pe.Class, c.class)
		}
		if retryable(err) != c.retryable {
			t.Errorf("%s: retryable = %v, want %v", c.name, !c.retryable, c.retryable)
		}
	}
}

func TestCallOpenAI_KeyBillingAndModelErrorsAreClassified(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		class     string
		retryable bool
	}{
		{"invalid key", 401, `{"error":{"message":"Incorrect API key provided.","type":"invalid_request_error","code":"invalid_api_key"}}`, aiClassAuth, true},
		{"quota", 429, `{"error":{"message":"You exceeded your current quota.","type":"insufficient_quota","code":"insufficient_quota"}}`, aiClassBilling, true},
		{"billing not active", 400, `{"error":{"message":"Your account is not active.","type":"invalid_request_error","code":"billing_not_active"}}`, aiClassBilling, true},
		{"unknown model", 404, `{"error":{"message":"The model does not exist","type":"invalid_request_error","code":"model_not_found"}}`, aiClassModel, true},
		{"bad content", 400, `{"error":{"message":"Invalid image.","type":"invalid_request_error","code":"invalid_image"}}`, "", false},
	}
	for _, c := range cases {
		srv, _ := statusServer(t, c.status, c.body)
		useOpenAI(t, srv.URL)
		_, err := callOpenAI("k", "gpt-test", "", "hi", 10)
		var pe *providerError
		if !errors.As(err, &pe) {
			t.Errorf("%s: err = %v, want providerError", c.name, err)
			continue
		}
		if pe.Class != c.class {
			t.Errorf("%s: class = %q, want %q", c.name, pe.Class, c.class)
		}
		if retryable(err) != c.retryable {
			t.Errorf("%s: retryable = %v, want %v", c.name, !c.retryable, c.retryable)
		}
	}
}

// End to end: each Anthropic billing, key or model failure reaches Gemini.
func TestCallWithFallback_AnthropicBillingKeyModelFallBackToGemini(t *testing.T) {
	cases := map[string]struct {
		status int
		body   string
	}{
		"credit": {400, anthropicCreditBody},
		"402":    {402, anthropicBillingBody},
		"401":    {401, anthropicAuthBody},
		"403":    {403, anthropicPermBody},
		"404":    {404, anthropicNotFoundBody},
	}
	for name, c := range cases {
		a, aCalls := statusServer(t, c.status, c.body)
		g, gCalls := statusServer(t, 200, geminiOKReply)
		useAnthropic(t, a.URL)
		useGemini(t, g.URL)
		t.Setenv("GEMINI_API_KEY", "g")
		t.Setenv("OPENAI_API_KEY", "")

		got, err := callWithFallback(Simple, "k", "sys", "hi", 10)
		if err != nil || got != "gemini ok" {
			t.Errorf("%s: got %q, %v; want the Gemini answer", name, got, err)
		}
		if *aCalls != 1 || *gCalls != 1 {
			t.Errorf("%s: calls anthropic %d, gemini %d", name, *aCalls, *gCalls)
		}
	}
}

// Request-content errors still stop at Anthropic.
func TestCallWithFallback_ContentErrorsStillStop(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
	}{{400, anthropicContentBody}, {413, anthropicTooLargeBody}, {422, `{"type":"error","error":{"type":"invalid_request_error","message":"x"}}`}} {
		a, _ := statusServer(t, c.status, c.body)
		g, gCalls := statusServer(t, 200, geminiOKReply)
		o, oCalls := statusServer(t, 200, openaiOKReply)
		useAnthropic(t, a.URL)
		useGemini(t, g.URL)
		useOpenAI(t, o.URL)
		t.Setenv("GEMINI_API_KEY", "g")
		t.Setenv("OPENAI_API_KEY", "o")

		if _, err := callWithFallback(Simple, "k", "sys", "hi", 10); err == nil {
			t.Errorf("%d: expected the error to be returned", c.status)
		}
		if *gCalls != 0 || *oCalls != 0 {
			t.Errorf("%d: fallbacks called: gemini %d, openai %d", c.status, *gCalls, *oCalls)
		}
	}
}

// Gemini's own key failure, when it is not the last provider, moves on to
// OpenAI.
func TestCallWithFallback_GeminiKeyFailureFallsBackToOpenAI(t *testing.T) {
	a, _ := statusServer(t, 402, anthropicBillingBody)
	g, gCalls := statusServer(t, 400, `{"error":{"code":400,"message":"API key not valid.","status":"INVALID_ARGUMENT","details":[{"reason":"API_KEY_INVALID"}]}}`)
	o, oCalls := statusServer(t, 200, openaiOKReply)
	useAnthropic(t, a.URL)
	useGemini(t, g.URL)
	useOpenAI(t, o.URL)
	t.Setenv("GEMINI_API_KEY", "g")
	t.Setenv("OPENAI_API_KEY", "o")

	got, err := callWithFallback(Medium, "k", "sys", "hi", 10)
	if err != nil || got != "openai ok" {
		t.Fatalf("got %q, %v; want the OpenAI answer", got, err)
	}
	if *gCalls != 1 || *oCalls != 1 {
		t.Errorf("calls gemini %d, openai %d", *gCalls, *oCalls)
	}
}

// The log names the failure class and never carries a key, even when a
// provider echoes it back in the error body.
func TestCallWithFallback_LogsClassNeverKey(t *testing.T) {
	const anthropicKey = "sk-ant-api03-SECRETANTHROPICKEYVALUE"
	const openaiKey = "sk-proj-SECRETOPENAIKEYVALUE"
	a, _ := statusServer(t, 401, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key `+anthropicKey+`"}}`)
	o, _ := statusServer(t, 401, `{"error":{"message":"Incorrect API key provided: `+openaiKey+`.","type":"invalid_request_error","code":"invalid_api_key"}}`)
	useAnthropic(t, a.URL)
	useOpenAI(t, o.URL)
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", openaiKey)

	var err error
	logged := captureLog(func() {
		_, err = callWithFallback(Simple, anthropicKey, "sys", "hi", 10)
	})
	if err == nil {
		t.Fatal("want an error when every provider fails")
	}
	for _, key := range []string{anthropicKey, openaiKey, "SECRET"} {
		if strings.Contains(logged, key) || strings.Contains(err.Error(), key) {
			t.Errorf("key text %q leaked: log=%q err=%v", key, logged, err)
		}
	}
	if !strings.Contains(logged, "class=auth") {
		t.Errorf("log does not name the class: %q", logged)
	}
}

// LST-13 stays: a billing, key or model failure on the verdict is
// receipt_unverified and never reaches another provider.
func TestParseReceipt_BillingKeyModelFailuresStayUnverified(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
	}{{400, anthropicCreditBody}, {402, anthropicBillingBody}, {401, anthropicAuthBody}, {403, anthropicPermBody}, {404, anthropicNotFoundBody}} {
		a, _ := statusServer(t, c.status, c.body)
		g, gCalls := statusServer(t, 200, `{"candidates":[{"content":{"parts":[{"text":`+jsonString(authenticReceiptReply)+`}]}}]}`)
		o, oCalls := statusServer(t, 200, `{"choices":[{"message":{"content":`+jsonString(authenticReceiptReply)+`}}]}`)
		useAnthropic(t, a.URL)
		useGemini(t, g.URL)
		useOpenAI(t, o.URL)
		t.Setenv("GEMINI_API_KEY", "g")
		t.Setenv("OPENAI_API_KEY", "o")

		got, err := parseReceiptWithClaude("k", []string{"QUJD"}, []ListItem{{ID: 1, Name: "Milk"}})
		if !errors.Is(err, errReceiptUnverified) || got != nil {
			t.Errorf("%d: got %v, %v; want receipt_unverified", c.status, got, err)
		}
		if *gCalls != 0 || *oCalls != 0 {
			t.Errorf("%d: verdict asked of a fallback: gemini %d, openai %d", c.status, *gCalls, *oCalls)
		}
	}
}

// =============================================================================
// Structured receipt extraction: Anthropic only, log free of receipt text
// =============================================================================

func TestExtractReceiptStructure_NoFallbackOnOutage(t *testing.T) {
	server := newTestServer(t)
	for _, c := range []struct {
		status int
		body   string
	}{{529, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`}, {402, anthropicBillingBody}, {401, anthropicAuthBody}} {
		a, aCalls := statusServer(t, c.status, c.body)
		g, gCalls := statusServer(t, 200, `{"candidates":[{"content":{"parts":[{"text":"{\"store_name\":\"Fake\",\"total_cents\":999999}"}]}}]}`)
		o, oCalls := statusServer(t, 200, `{"choices":[{"message":{"content":"{\"store_name\":\"Fake\",\"total_cents\":999999}"}}]}`)
		useAnthropic(t, a.URL)
		useGemini(t, g.URL)
		useOpenAI(t, o.URL)
		t.Setenv("GEMINI_API_KEY", "g")
		t.Setenv("OPENAI_API_KEY", "o")

		if got := server.extractReceiptStructure([]string{"QUJD"}); got != nil {
			t.Errorf("%d: got %+v, want nil", c.status, got)
		}
		if *aCalls != 1 {
			t.Errorf("%d: anthropic calls = %d, want 1", c.status, *aCalls)
		}
		if *gCalls != 0 || *oCalls != 0 {
			t.Errorf("%d: extraction asked of a fallback: gemini %d, openai %d", c.status, *gCalls, *oCalls)
		}
	}
}

func TestExtractReceiptStructure_AnthropicAnswerIsUsed(t *testing.T) {
	server := newTestServer(t)
	reply := `{"store_name":"Corner Market","total_cents":599,"line_items":[{"raw_text":"ORG WHOLE MLK","price_cents":599,"quantity":1}]}`
	a, _ := statusServer(t, 200, `{"stop_reason":"end_turn","content":[{"type":"text","text":`+jsonString(reply)+`}]}`)
	useAnthropic(t, a.URL)

	got := server.extractReceiptStructure([]string{"QUJD"})
	if got == nil || got.StoreName != "Corner Market" || len(got.LineItems) != 1 || got.LineItems[0].RawText != "ORG WHOLE MLK" {
		t.Fatalf("got %+v", got)
	}
}

func TestExtractReceiptStructure_LogOmitsReceiptText(t *testing.T) {
	server := newTestServer(t)
	const secretLine = "PRIVATE PHARMACY LINE 4471"
	a, _ := statusServer(t, 200, `{"stop_reason":"end_turn","content":[{"type":"text","text":`+jsonString("not json: "+secretLine)+`}]}`)
	useAnthropic(t, a.URL)

	var got *receiptStructure
	logged := captureLog(func() { got = server.extractReceiptStructure([]string{"QUJD"}) })
	if got != nil {
		t.Errorf("got %+v, want nil", got)
	}
	if strings.Contains(logged, secretLine) || strings.Contains(logged, "PHARMACY") {
		t.Errorf("log carries receipt text: %q", logged)
	}
}

// =============================================================================
// Receipt slots: receipt_unverified does not use a daily slot
// =============================================================================

func scanReceipt(t *testing.T, server *Server, cookies []*http.Cookie, image string) int {
	t.Helper()
	rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse",
		map[string]interface{}{"text": "", "is_receipt": true, "images": []string{testReceiptImage(image)}}, cookies)
	return rr.Code
}

func receiptUser(t *testing.T, server *Server, userID string) []*http.Cookie {
	t.Helper()
	server.db.Exec("INSERT INTO users (id) VALUES (?)", userID)
	token, _ := server.sessions.CreateSession(userID, "", "clerk")
	return []*http.Cookie{{Name: "session", Value: token}}
}

func TestReceiptScan_UnverifiedDoesNotUseDailySlot(t *testing.T) {
	server := newTestServer(t)
	cookies := receiptUser(t, server, "user-y4-unverified")
	server.receiptEnhancer = func(string, int, []string, []string) {}

	// A provider-side failure, as parseReceiptWithClaude wraps it.
	var verdictErr error = fmt.Errorf("%w: %w", errReceiptUnverified, &providerError{Status: 529, Err: errors.New("overloaded")})
	server.parseReceipt = func(string, []string, []ListItem) ([]string, error) {
		if verdictErr != nil {
			return nil, verdictErr
		}
		return []string{}, nil
	}
	for i := 0; i < 4; i++ {
		if code := scanReceipt(t, server, cookies, fmt.Sprintf("QUJDunverified%d", i)); code != http.StatusInternalServerError {
			t.Fatalf("unverified scan %d: status %d, want 500", i, code)
		}
	}
	// Three real scans still fit in the day.
	verdictErr = nil
	for i := 0; i < 3; i++ {
		if code := scanReceipt(t, server, cookies, fmt.Sprintf("QUJDok%d", i)); code != http.StatusCreated {
			t.Fatalf("scan %d after unverified ones: status %d, want 201", i, code)
		}
	}
	if code := scanReceipt(t, server, cookies, "QUJDok-fourth"); code != http.StatusTooManyRequests {
		t.Errorf("fourth successful scan: status %d, want 429", code)
	}
}

func TestReceiptScan_ForgeryStillUsesSlot(t *testing.T) {
	server := newTestServer(t)
	cookies := receiptUser(t, server, "user-y4-forgery")
	server.parseReceipt = func(string, []string, []ListItem) ([]string, error) {
		return nil, fmt.Errorf("receipt_forgery_detected")
	}
	for i := 0; i < 3; i++ {
		if code := scanReceipt(t, server, cookies, fmt.Sprintf("QUJDforged%d", i)); code != http.StatusOK {
			t.Fatalf("forged scan %d: status %d, want 200 receipt_rejected", i, code)
		}
	}
	if code := scanReceipt(t, server, cookies, "QUJDforged-fourth"); code != http.StatusTooManyRequests {
		t.Errorf("fourth scan after three forgeries: status %d, want 429", code)
	}
}

// A burst of scans that each fail verification is still bounded: the
// attempts limiter stops it at receiptAttemptsPerDay AI calls.
func TestReceiptScan_UnverifiedBurstIsBounded(t *testing.T) {
	server := newTestServer(t)
	cookies := receiptUser(t, server, "user-y4-burst")
	calls := 0
	server.parseReceipt = func(string, []string, []ListItem) ([]string, error) {
		calls++
		return nil, fmt.Errorf("%w: %w", errReceiptUnverified, &providerError{Status: 503, Err: errors.New("down")})
	}
	limited := 0
	for i := 0; i < receiptAttemptsPerDay+5; i++ {
		if code := scanReceipt(t, server, cookies, fmt.Sprintf("QUJDburst%d", i)); code == http.StatusTooManyRequests {
			limited++
		}
	}
	if calls != receiptAttemptsPerDay {
		t.Errorf("verdict calls = %d, want %d", calls, receiptAttemptsPerDay)
	}
	if limited != 5 {
		t.Errorf("limited = %d, want 5", limited)
	}
}

// Reservation and release are atomic: concurrent scans never hold more than
// the daily slots, and a release frees exactly one.
func TestReceiptSlot_ConcurrentReserveAndRelease(t *testing.T) {
	user := "user-y4-concurrent"
	var mu sync.Mutex
	var won []*receiptSlot
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if slot, blocked := reserveReceiptSlot(user); !blocked {
				mu.Lock()
				won = append(won, slot)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(won) != receiptSlotsPerDay {
		t.Fatalf("reserved %d slots, want %d", len(won), receiptSlotsPerDay)
	}
	releaseReceiptSlot(user, won[0])
	releaseReceiptSlot(user, won[0]) // a second release of the same slot frees nothing more
	if _, blocked := reserveReceiptSlot(user); blocked {
		t.Fatal("a released slot was not freed")
	}
	if _, blocked := reserveReceiptSlot(user); !blocked {
		t.Fatal("a double release freed two slots")
	}
}

// Only a provider-side or account-side failure gives the slot back. The
// uploaded image can cause a refusal, a content 400 or an unusable reply, so
// each of those still uses a slot. These run through the real verdict call.
func TestReceiptScan_ImageCausedUnverifiedStillUsesSlot(t *testing.T) {
	cases := map[string]struct {
		status int
		body   string
	}{
		"refusal":     {200, `{"stop_reason":"refusal","content":[]}`},
		"content 400": {400, anthropicContentBody},
		"unparseable": {200, `{"stop_reason":"end_turn","content":[{"type":"text","text":"Looks real to me."}]}`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			server := newTestServer(t)
			cookies := receiptUser(t, server, "user-y4-img-"+strings.ReplaceAll(name, " ", "-"))
			a, aCalls := statusServer(t, c.status, c.body)
			useAnthropic(t, a.URL)
			for i := 0; i < 3; i++ {
				if code := scanReceipt(t, server, cookies, fmt.Sprintf("QUJDimg%d", i)); code != http.StatusInternalServerError {
					t.Fatalf("scan %d: status %d, want 500", i, code)
				}
			}
			if code := scanReceipt(t, server, cookies, "QUJDimg-fourth"); code != http.StatusTooManyRequests {
				t.Errorf("fourth scan: status %d, want 429 (slots used)", code)
			}
			if *aCalls != 3 {
				t.Errorf("verdict calls = %d, want 3", *aCalls)
			}
		})
	}
}

// Provider-side failures through the real verdict call do give the slot back:
// a transport error, an overload, and a billing failure.
func TestReceiptScan_ProviderSideUnverifiedReleasesSlot(t *testing.T) {
	cases := map[string]string{
		"transport": "",
		"529":       "529",
		"billing":   "402",
	}
	for name, kind := range cases {
		t.Run(name, func(t *testing.T) {
			server := newTestServer(t)
			cookies := receiptUser(t, server, "user-y4-prov-"+name)
			switch kind {
			case "":
				useAnthropic(t, closedServerURL(t))
			case "529":
				a, _ := statusServer(t, 529, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)
				useAnthropic(t, a.URL)
			case "402":
				a, _ := statusServer(t, 402, anthropicBillingBody)
				useAnthropic(t, a.URL)
			}
			for i := 0; i < 4; i++ {
				if code := scanReceipt(t, server, cookies, fmt.Sprintf("QUJDprov%d", i)); code != http.StatusInternalServerError {
					t.Fatalf("scan %d: status %d, want 500 (slot given back)", i, code)
				}
			}
		})
	}
}

// Verdict calls are capped at receiptAttemptsPerWeek a week as well as
// receiptAttemptsPerDay a day.
func TestReceiptSlot_WeeklyAttemptCap(t *testing.T) {
	if receiptAttemptsPerWeek != 20 {
		t.Fatalf("receiptAttemptsPerWeek = %d, want 20", receiptAttemptsPerWeek)
	}
	user := "user-y4-weekly-attempts"
	key := "receipt_" + user
	old := time.Now().Add(-48 * time.Hour)
	times := make([]time.Time, 0, receiptAttemptsPerWeek)
	for i := 0; i < receiptAttemptsPerWeek-1; i++ {
		times = append(times, old.Add(time.Duration(i)*time.Second))
	}
	t.Cleanup(func() {
		receiptAttemptLimiter.Delete(key)
		receiptSlotLimiter.Delete(key)
	})
	b := lockedBucket(&receiptAttemptLimiter, key)
	b.times = times
	b.mu.Unlock()

	slot, blocked := reserveReceiptSlot(user)
	if blocked {
		t.Fatal("the 20th attempt of the week was blocked")
	}
	releaseReceiptSlot(user, slot) // the attempt stays counted
	if _, blocked := reserveReceiptSlot(user); !blocked {
		t.Fatal("the 21st attempt of the week was allowed")
	}
}

// checkReceiptRateLimit takes a receipt slot for userID and reports whether
// the scan is blocked. Tests only; the handler uses reserveReceiptSlot.
func checkReceiptRateLimit(userID string) bool {
	_, blocked := reserveReceiptSlot(userID)
	return blocked
}
