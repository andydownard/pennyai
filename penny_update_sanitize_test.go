package main

import (
	"net/http"
	"strings"
	"testing"
)

// LST-3: a natural-language "update" must not fill defaults. An omitted
// department stays empty and an omitted quantity stays 0, so the update
// branch in handlers_parse_commands.go leaves those columns alone.

func TestSanitizeCommandItems_UpdateLeavesUnsetFieldsUnset(t *testing.T) {
	got := sanitizeCommandItems("update", []ParsedItem{
		{Name: "Eggs", Quantity: 12},
		{Name: "Milk", Brand: "Horizon"},
	})
	if len(got) != 2 {
		t.Fatalf("got %d items, want 2", len(got))
	}
	if got[0].Department != "" {
		t.Errorf("Eggs department = %q, want empty (unset)", got[0].Department)
	}
	if got[0].Quantity != 12 {
		t.Errorf("Eggs quantity = %d, want 12", got[0].Quantity)
	}
	if got[1].Quantity != 0 {
		t.Errorf("Milk quantity = %d, want 0 (unset)", got[1].Quantity)
	}
	if got[1].Brand != "Horizon" {
		t.Errorf("Milk brand = %q, want Horizon", got[1].Brand)
	}
}

func TestSanitizeCommandItems_UpdateInvalidDepartmentBecomesUnset(t *testing.T) {
	got := sanitizeCommandItems("update", []ParsedItem{
		{Name: "Eggs", Department: "Weird Aisle"},
		{Name: "Bread", Department: "Bakery & Deli"},
	})
	if got[0].Department != "" {
		t.Errorf("invalid department = %q, want empty, not Other", got[0].Department)
	}
	if got[1].Department != "Bakery & Deli" {
		t.Errorf("valid department = %q, want Bakery & Deli", got[1].Department)
	}
}

func TestSanitizeCommandItems_AddStillDefaults(t *testing.T) {
	for _, action := range []string{"add", "search", ""} {
		got := sanitizeCommandItems(action, []ParsedItem{{Name: "Eggs"}})
		if len(got) != 1 {
			t.Fatalf("%q: got %d items, want 1", action, len(got))
		}
		if got[0].Department != "Other" {
			t.Errorf("%q: department = %q, want Other", action, got[0].Department)
		}
		if got[0].Quantity != 1 {
			t.Errorf("%q: quantity = %d, want 1", action, got[0].Quantity)
		}
	}
	// The plain wrapper keeps its old behaviour for every other caller.
	got := sanitizeParsedItems([]ParsedItem{{Name: "Eggs", Quantity: -3}})
	if got[0].Department != "Other" || got[0].Quantity != 1 {
		t.Errorf("sanitizeParsedItems = %+v, want Other and 1", got[0])
	}
}

func TestSanitizeCommandItems_UpdateStillStripsHTMLAndCaps(t *testing.T) {
	got := sanitizeCommandItems("update", []ParsedItem{
		{Name: "<b>Eggs</b>", Quantity: 5000},
		{Name: "<i></i>"},
		{Name: "Milk", Quantity: -4},
	})
	if len(got) != 2 {
		t.Fatalf("got %d items, want 2 (empty name dropped)", len(got))
	}
	if got[0].Name != "Eggs" {
		t.Errorf("name = %q, want Eggs", got[0].Name)
	}
	if got[0].Quantity != 999 {
		t.Errorf("quantity = %d, want capped 999", got[0].Quantity)
	}
	if got[1].Quantity != 0 {
		t.Errorf("negative quantity = %d, want 0 (unset)", got[1].Quantity)
	}
}

func TestParseUpdate_KeepsDepartmentAndQuantity(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552230101")

	if _, err := server.db.Exec("INSERT INTO list_items (user_id, name, department, quantity) VALUES (?, ?, ?, ?)",
		userID, "Eggs", "Dairy & Eggs", 1); err != nil {
		t.Fatalf("seed eggs: %v", err)
	}
	if _, err := server.db.Exec("INSERT INTO list_items (user_id, name, department, quantity) VALUES (?, ?, ?, ?)",
		userID, "Milk", "Dairy & Eggs", 3); err != nil {
		t.Fatalf("seed milk: %v", err)
	}

	server.parseCommand = func(apiKey, text string, items []ListItem, name, learningContext string) (*ParsedCommand, error) {
		var raw []ParsedItem
		if strings.Contains(text, "eggs") {
			raw = []ParsedItem{{Name: "Eggs", Quantity: 12}}
		} else {
			raw = []ParsedItem{{Name: "Milk", Brand: "Horizon"}}
		}
		return &ParsedCommand{Action: "update", Items: sanitizeCommandItems("update", raw), Message: "Updated!"}, nil
	}

	for _, text := range []string{"change eggs to a dozen", "make the milk Horizon"} {
		rr := doRequest(server.handleList, "POST", "/api/list/parse",
			map[string]string{"text": text}, []*http.Cookie{cookie})
		if rr.Code != http.StatusCreated {
			t.Fatalf("%q: status %d, want 201: %s", text, rr.Code, rr.Body.String())
		}
	}

	var dept, brand string
	var qty int
	if err := server.db.QueryRow("SELECT department, quantity FROM list_items WHERE user_id = ? AND name = 'Eggs'", userID).Scan(&dept, &qty); err != nil {
		t.Fatalf("read eggs: %v", err)
	}
	if dept != "Dairy & Eggs" {
		t.Errorf("Eggs department = %q, want Dairy & Eggs", dept)
	}
	if qty != 12 {
		t.Errorf("Eggs quantity = %d, want 12", qty)
	}
	if err := server.db.QueryRow("SELECT department, quantity, COALESCE(brand,'') FROM list_items WHERE user_id = ? AND name = 'Milk'", userID).Scan(&dept, &qty, &brand); err != nil {
		t.Fatalf("read milk: %v", err)
	}
	if qty != 3 {
		t.Errorf("Milk quantity = %d, want 3", qty)
	}
	if brand != "Horizon" {
		t.Errorf("Milk brand = %q, want Horizon", brand)
	}
	if dept != "Dairy & Eggs" {
		t.Errorf("Milk department = %q, want Dairy & Eggs", dept)
	}
}

// The real parse path: parseCommandWithClaude must sanitize an "update"
// reply without filling defaults, and an "add" reply with them.
func TestParseCommandWithClaude_UpdateKeepsUnsetFieldsUnset(t *testing.T) {
	stubAnthropic(t, 200, `{"action":"update","items":[{"name":"Eggs","quantity":12},{"name":"Milk","brand":"Horizon"}],"message":"Updated!"}`)
	cmd, err := parseCommandWithClaude("test-key", "change eggs to a dozen and make the milk Horizon", nil, "", "")
	if err != nil {
		t.Fatalf("parseCommandWithClaude: %v", err)
	}
	if cmd.Action != "update" || len(cmd.Items) != 2 {
		t.Fatalf("got %+v, want update with 2 items", cmd)
	}
	if cmd.Items[0].Department != "" {
		t.Errorf("Eggs department = %q, want empty (unset)", cmd.Items[0].Department)
	}
	if cmd.Items[0].Quantity != 12 {
		t.Errorf("Eggs quantity = %d, want 12", cmd.Items[0].Quantity)
	}
	if cmd.Items[1].Quantity != 0 {
		t.Errorf("Milk quantity = %d, want 0 (unset)", cmd.Items[1].Quantity)
	}
	if cmd.Items[1].Brand != "Horizon" {
		t.Errorf("Milk brand = %q, want Horizon", cmd.Items[1].Brand)
	}
}

func TestParseCommandWithClaude_AddStillFillsDefaults(t *testing.T) {
	stubAnthropic(t, 200, `{"action":"add","items":[{"name":"Eggs","quantity":12},{"name":"Milk","brand":"Horizon"}],"message":"Added!"}`)
	cmd, err := parseCommandWithClaude("test-key", "add eggs and milk", nil, "", "")
	if err != nil {
		t.Fatalf("parseCommandWithClaude: %v", err)
	}
	if len(cmd.Items) != 2 {
		t.Fatalf("got %d items, want 2", len(cmd.Items))
	}
	if cmd.Items[0].Department != "Other" {
		t.Errorf("Eggs department = %q, want Other", cmd.Items[0].Department)
	}
	if cmd.Items[1].Quantity != 1 {
		t.Errorf("Milk quantity = %d, want 1", cmd.Items[1].Quantity)
	}
}
