package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"
)

// LST-13 steps 2 and 4: the receipt authenticity verdict comes only from the
// Anthropic model that saw the photo. A reply that is not a usable verdict is
// receipt_unverified (distinct from receipt_forgery_detected), and the scan
// handler gives it the existing generic failure reply.

const authenticReceiptReply = `{"authentic":true,"confidence":0.95,"flags":[],"matched_items":["Milk"]}`

func TestParseReceipt_AnthropicOutageDoesNotFallBack(t *testing.T) {
	a, aCalls := statusServer(t, 529, `{"error":"overloaded"}`)
	g, gCalls := statusServer(t, 200, `{"candidates":[{"content":{"parts":[{"text":`+jsonString(authenticReceiptReply)+`}]}}]}`)
	o, oCalls := statusServer(t, 200, `{"choices":[{"message":{"content":`+jsonString(authenticReceiptReply)+`}}]}`)
	useAnthropic(t, a.URL)
	useGemini(t, g.URL)
	useOpenAI(t, o.URL)
	t.Setenv("GEMINI_API_KEY", "g")
	t.Setenv("OPENAI_API_KEY", "o")

	got, err := parseReceiptWithClaude("k", []string{"QUJD"}, []ListItem{{ID: 1, Name: "Milk"}})
	if !errors.Is(err, errReceiptUnverified) {
		t.Fatalf("err = %v, want receipt_unverified", err)
	}
	if got != nil {
		t.Errorf("items = %v with the error", got)
	}
	if *aCalls != 1 {
		t.Errorf("anthropic calls = %d, want 1", *aCalls)
	}
	if *gCalls != 0 || *oCalls != 0 {
		t.Errorf("verdict asked of a fallback provider: gemini %d, openai %d", *gCalls, *oCalls)
	}
}

func TestParseReceipt_RefusalIsUnverified(t *testing.T) {
	a, _ := statusServer(t, 200, `{"stop_reason":"refusal","content":[]}`)
	g, gCalls := statusServer(t, 200, `{"candidates":[{"content":{"parts":[{"text":`+jsonString(authenticReceiptReply)+`}]}}]}`)
	useAnthropic(t, a.URL)
	useGemini(t, g.URL)
	t.Setenv("GEMINI_API_KEY", "g")
	t.Setenv("OPENAI_API_KEY", "")

	_, err := parseReceiptWithClaude("k", []string{"QUJD"}, []ListItem{{ID: 1, Name: "Milk"}})
	if !errors.Is(err, errReceiptUnverified) {
		t.Fatalf("err = %v, want receipt_unverified", err)
	}
	if *gCalls != 0 {
		t.Errorf("gemini called %d times", *gCalls)
	}
}

func TestParseReceipt_NoAnthropicKeyIsUnverified(t *testing.T) {
	g, gCalls := statusServer(t, 200, `{"candidates":[{"content":{"parts":[{"text":`+jsonString(authenticReceiptReply)+`}]}}]}`)
	useGemini(t, g.URL)
	t.Setenv("GEMINI_API_KEY", "g")
	t.Setenv("OPENAI_API_KEY", "")

	_, err := parseReceiptWithClaude("", []string{"QUJD"}, []ListItem{{ID: 1, Name: "Milk"}})
	if !errors.Is(err, errReceiptUnverified) {
		t.Fatalf("err = %v, want receipt_unverified", err)
	}
	if *gCalls != 0 {
		t.Errorf("gemini called %d times", *gCalls)
	}
}

// The verdict call goes to the Hard Anthropic model with the image attached.
func TestParseReceipt_AsksTheHardAnthropicModelWithTheImage(t *testing.T) {
	_, body := stubAnthropic(t, 200, authenticReceiptReply)
	if _, err := parseReceiptWithClaude("k", []string{"data:image/png;base64,QUJD"}, []ListItem{{ID: 1, Name: "Milk"}}); err != nil {
		t.Fatalf("err = %v", err)
	}
	var req struct {
		Model    string `json:"model"`
		Messages []struct {
			Content []map[string]interface{} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(*body), &req); err != nil {
		t.Fatalf("body: %v", err)
	}
	if req.Model != anthropicModels[Hard] {
		t.Errorf("model = %q, want %q", req.Model, anthropicModels[Hard])
	}
	src, _ := req.Messages[0].Content[0]["source"].(map[string]interface{})
	if req.Messages[0].Content[0]["type"] != "image" || src["data"] != "QUJD" || src["media_type"] != "image/png" {
		t.Errorf("first block is not the image: %v", req.Messages[0].Content[0])
	}
}

func TestReceiptVerdict_UnverifiedVsForgery(t *testing.T) {
	unverified := []string{
		``,
		`not json`,
		`I cannot assess this image`,
		`["Milk"]`,
		`{"matched_items":["Milk"]}`,
		`{"authentic":true,"matched_items":["Milk"]}`,
		`{"confidence":0.9,"matched_items":["Milk"]}`,
		`{"authentic":null,"confidence":0.9}`,
		`{"authentic":"true","confidence":0.9}`,
		`{"authentic":true,"confidence":0.9,"matched_`,
	}
	for _, in := range unverified {
		got, err := receiptVerdict(in)
		if !errors.Is(err, errReceiptUnverified) || got != nil {
			t.Errorf("%q: got %v, %v; want nil, receipt_unverified", in, got, err)
		}
		if err != nil && err.Error() == "receipt_forgery_detected" {
			t.Errorf("%q: unverified reply reported as forgery", in)
		}
	}
	forged := []string{
		`{"authentic":false,"confidence":0.1}`,
		`{"authentic":false,"confidence":0.9,"matched_items":["Milk"]}`,
		`{"authentic":true,"confidence":0.4,"matched_items":["Milk"]}`,
		`{"authentic":false,"confidence":0.2,"flags":["appears as an AI-generated image"],"matched_items":[]}`,
	}
	for _, in := range forged {
		got, err := receiptVerdict(in)
		if err == nil || err.Error() != "receipt_forgery_detected" || got != nil {
			t.Errorf("%q: got %v, %v; want nil, receipt_forgery_detected", in, got, err)
		}
	}
}

// Handler: receipt_unverified gets the existing generic failure reply, checks
// nothing off and records no receipt.
func TestReceiptScan_UnverifiedTakesGenericFailure(t *testing.T) {
	server := newTestServer(t)
	server.db.Exec("INSERT INTO users (id) VALUES ('user-u')")
	token, _ := server.sessions.CreateSession("user-u", "", "clerk")
	cookies := []*http.Cookie{{Name: "session", Value: token}}
	server.db.Exec("INSERT INTO list_items (id, user_id, name, department) VALUES (901, 'user-u', 'Milk', 'Dairy & Eggs')")

	server.parseReceipt = func(apiKey string, images []string, currentItems []ListItem) ([]string, error) {
		return nil, errReceiptUnverified
	}
	rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse",
		map[string]interface{}{"text": "", "is_receipt": true, "images": []string{testReceiptImage("QUJDdata")}}, cookies)

	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500: %s", rr.Code, rr.Body.String())
	}
	var body map[string]interface{}
	json.Unmarshal(rr.Body.Bytes(), &body)
	if body["error"] != "Couldn't read the receipt. Try again?" {
		t.Errorf("body = %v, want the existing generic failure reply", body)
	}
	var checked, receipts int
	server.db.QueryRow("SELECT COUNT(*) FROM list_items WHERE user_id = 'user-u' AND checked = 1").Scan(&checked)
	server.db.QueryRow("SELECT COUNT(*) FROM receipts WHERE user_id = 'user-u'").Scan(&receipts)
	if checked != 0 || receipts != 0 {
		t.Errorf("checked = %d, receipts = %d; want 0, 0", checked, receipts)
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
