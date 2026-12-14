package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// Ultrareview 6: the receipt prompt lists each item by a label built from
// promptField(name, 100) (angle brackets blanked, cut to 100 runes), and the
// model answers with those labels. Matching uses the same labels, only for
// entries actually sent, and two items whose labels would collide are told
// apart by item id, so one answer can never check off the wrong item.

func ur6Receipt(t *testing.T, server *Server, cookie *http.Cookie, image string) ParseResponse {
	t.Helper()
	rr := doRequest(server.handleParseAndAdd, "POST", "/api/list/parse",
		map[string]interface{}{"text": "", "is_receipt": true, "images": []string{testReceiptImage(image)}}, []*http.Cookie{cookie})
	if rr.Code != http.StatusCreated {
		t.Fatalf("receipt: %d %s", rr.Code, rr.Body.String())
	}
	var resp ParseResponse
	json.NewDecoder(rr.Body).Decode(&resp)
	return resp
}

func ur6CheckedNames(t *testing.T, server *Server, userID string) []string {
	t.Helper()
	rows, err := server.db.Query("SELECT name FROM list_items WHERE user_id = ? AND checked = 1 ORDER BY name", userID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		rows.Scan(&n)
		out = append(out, n)
	}
	return out
}

// ur6Label is the label the prompt sent for the item named name.
func ur6Label(t *testing.T, items []ListItem, name string) string {
	t.Helper()
	for _, e := range receiptPromptEntries(items) {
		if e.Item.Name == name {
			return e.Label
		}
	}
	t.Fatalf("no prompt entry for %q", name)
	return ""
}

func TestReceipt_MatchesSanitizedPromptNames(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginPhonelessUser(t, server, "Receipt One")

	bracketed := "Ice cream <Half Baked>"
	long := strings.Repeat("Organic oat milk ", 8) // 136 runes
	createListItem(t, server.db, userID, bracketed, "Frozen")
	createListItem(t, server.db, userID, long, "Dairy & Eggs")

	server.parseReceipt = func(apiKey string, images []string, currentItems []ListItem) ([]string, error) {
		// What the model sees, and so echoes back.
		return []string{ur6Label(t, currentItems, bracketed), ur6Label(t, currentItems, long)}, nil
	}

	if resp := ur6Receipt(t, server, cookie, "ur6receiptimage"); len(resp.Checked) != 2 {
		t.Fatalf("checked %d items, want 2 (both sanitized names match)", len(resp.Checked))
	}
	if got := ur6CheckedNames(t, server, userID); len(got) != 2 {
		t.Errorf("checked rows = %v, want 2", got)
	}
}

func TestReceipt_CollidingSanitizedNamesMatchByID(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginPhonelessUser(t, server, "Receipt Two")

	prefix := strings.Repeat("Sparkling water lime ", 5) // 105 runes: both cut to the same 100
	first, second := prefix+"Lemon", prefix+"Grapefruit"
	createListItem(t, server.db, userID, first, "Beverages")
	createListItem(t, server.db, userID, second, "Beverages")

	var sent []string
	server.parseReceipt = func(apiKey string, images []string, currentItems []ListItem) ([]string, error) {
		a, b := ur6Label(t, currentItems, first), ur6Label(t, currentItems, second)
		if strings.EqualFold(a, b) {
			t.Errorf("colliding items share the prompt label %q", a)
		}
		sent = []string{a, b}
		// The bare 100-rune cut is ambiguous and must match nothing; the
		// id-tagged label for the second item checks off only that one.
		return []string{promptField(first, receiptPromptNameMax), b}, nil
	}

	ur6Receipt(t, server, cookie, "ur6collideimage")
	if got := ur6CheckedNames(t, server, userID); len(got) != 1 || got[0] != second {
		t.Fatalf("checked %v, want only %q (labels sent: %q)", got, second, sent)
	}
}
