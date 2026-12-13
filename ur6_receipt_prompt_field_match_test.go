package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// Ultrareview 6: the receipt prompt lists each item as promptField(name, 100)
// (angle brackets blanked, cut to 100 runes) and the model answers with those
// names, so matching must compare against the same form, not the raw name.
func TestReceipt_MatchesSanitizedPromptNames(t *testing.T) {
	server := newTestServer(t)
	userID := uniqueReceiptTestUser()
	server.db.Exec("INSERT INTO users (id, phone) VALUES (?, '5551234567')", userID)
	token, _ := server.sessions.CreateSession(userID, "5551234567", "phone")
	cookies := []*http.Cookie{{Name: "session", Value: token}}

	bracketed := "Ice cream <Half Baked>"
	long := strings.Repeat("Organic oat milk ", 8) // 136 runes
	server.db.Exec("INSERT INTO list_items (user_id, name, department) VALUES (?, ?, 'Frozen')", userID, bracketed)
	server.db.Exec("INSERT INTO list_items (user_id, name, department) VALUES (?, ?, 'Dairy & Eggs')", userID, long)

	server.parseReceipt = func(apiKey string, images []string, currentItems []ListItem) ([]string, error) {
		// What the model sees, and so echoes back.
		return []string{promptField(bracketed, 100), promptField(long, 100)}, nil
	}

	rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse",
		map[string]interface{}{"text": "", "is_receipt": true, "images": []string{"ur6receiptimage"}}, cookies)
	if rr.Code != http.StatusCreated {
		t.Fatalf("receipt: %d %s", rr.Code, rr.Body.String())
	}
	var resp ParseResponse
	json.NewDecoder(rr.Body).Decode(&resp)
	if len(resp.Checked) != 2 {
		t.Fatalf("checked %d items, want 2 (both sanitized names match)", len(resp.Checked))
	}
	var n int
	server.db.QueryRow("SELECT COUNT(*) FROM list_items WHERE user_id = ? AND checked = 1", userID).Scan(&n)
	if n != 2 {
		t.Errorf("checked rows = %d, want 2", n)
	}
}
