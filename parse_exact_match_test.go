package main

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

// LST-16: Penny's update_preference and delete_saved_list commands match exact
// names only. "I prefer Horizon milk" must not brand Oat Milk or Milk Chocolate,
// and "delete my weekly list" must not delete whichever list has "weekly" in its name.

const (
	l28NotFoundPrefix = "I couldn't find a saved list called"
	l28DeletedPrefix  = "Deleted your"
)

// l28Command makes the command parser answer every request with cmd.
func l28Command(server *Server, cmd ParsedCommand) {
	server.parseCommand = func(apiKey, text string, items []ListItem, name, learningContext string) (*ParsedCommand, error) {
		c := cmd
		return &c, nil
	}
}

// l28Say posts text to POST /api/list/parse as cookie's user and returns the
// decoded reply. It insists on 201: every reply in this file is a command result.
func l28Say(t *testing.T, server *Server, cookie *http.Cookie, text string) ParseResponse {
	t.Helper()
	var cookies []*http.Cookie
	if cookie != nil {
		cookies = []*http.Cookie{cookie}
	}
	rr := doRequest(server.handleList, "POST", "/api/list/parse", map[string]string{"text": text}, cookies)
	if rr.Code != http.StatusCreated {
		t.Fatalf("POST /api/list/parse %q: status %d, want 201 (body %s)", text, rr.Code, rr.Body.String())
	}
	var resp ParseResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decoding reply %s: %v", rr.Body.String(), err)
	}
	return resp
}

// l28JoinHousehold moves memberID into ownerID's household.
func l28JoinHousehold(t *testing.T, server *Server, ownerID, memberID string) {
	t.Helper()
	var hID int
	if err := server.db.QueryRow("SELECT household_id FROM users WHERE id = ?", ownerID).Scan(&hID); err != nil {
		t.Fatalf("owner household: %v", err)
	}
	if _, err := server.db.Exec("DELETE FROM household_members WHERE user_id = ?", memberID); err != nil {
		t.Fatalf("leave household: %v", err)
	}
	if _, err := server.db.Exec("UPDATE users SET household_id = ? WHERE id = ?", hID, memberID); err != nil {
		t.Fatalf("set household: %v", err)
	}
	if _, err := server.db.Exec("INSERT INTO household_members (household_id, user_id, role) VALUES (?, ?, 'member')", hID, memberID); err != nil {
		t.Fatalf("join household: %v", err)
	}
}

func l28ItemBrand(t *testing.T, server *Server, itemID int64) string {
	t.Helper()
	var brand string
	if err := server.db.QueryRow("SELECT COALESCE(brand,'') FROM list_items WHERE id = ?", itemID).Scan(&brand); err != nil {
		t.Fatalf("read brand of item %d: %v", itemID, err)
	}
	return brand
}

func l28SetBrand(t *testing.T, server *Server, itemID int64, brand string) {
	t.Helper()
	if _, err := server.db.Exec("UPDATE list_items SET brand = ? WHERE id = ?", brand, itemID); err != nil {
		t.Fatalf("set brand of item %d: %v", itemID, err)
	}
}

// l28SavedList inserts a saved list with one item and returns its id.
func l28SavedList(t *testing.T, server *Server, userID, name string) int64 {
	t.Helper()
	res, err := server.db.Exec("INSERT INTO saved_lists (user_id, name) VALUES (?, ?)", userID, name)
	if err != nil {
		t.Fatalf("insert saved list %q: %v", name, err)
	}
	id, _ := res.LastInsertId()
	if _, err := server.db.Exec("INSERT INTO saved_list_items (saved_list_id, name, department, quantity) VALUES (?, 'Eggs', 'Dairy & Eggs', 1)", id); err != nil {
		t.Fatalf("insert saved list item: %v", err)
	}
	return id
}

func l28SavedListExists(t *testing.T, server *Server, id int64) bool {
	t.Helper()
	var n int
	if err := server.db.QueryRow("SELECT COUNT(*) FROM saved_lists WHERE id = ?", id).Scan(&n); err != nil {
		t.Fatalf("count saved list %d: %v", id, err)
	}
	return n == 1
}

func l28SavedListItemCount(t *testing.T, server *Server, id int64) int {
	t.Helper()
	var n int
	if err := server.db.QueryRow("SELECT COUNT(*) FROM saved_list_items WHERE saved_list_id = ?", id).Scan(&n); err != nil {
		t.Fatalf("count items of saved list %d: %v", id, err)
	}
	return n
}

func l28PreferenceBrand(t *testing.T, server *Server, userID, category string) (string, bool) {
	t.Helper()
	var brand string
	err := server.db.QueryRow("SELECT brand FROM brand_preferences WHERE user_id = ? AND product_category = ?", userID, category).Scan(&brand)
	return brand, err == nil
}

// =============================================================================
// update_preference
// =============================================================================

// Negative: "Horizon" for milk brands the item named Milk and nothing else.
// Fails on the base: Oat Milk (Oatly) and Milk Chocolate are rebranded too.
func TestUpdatePreference_LeavesOtherItemsAlone(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800001")
	milkID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	oatID := createListItem(t, server.db, userID, "Oat Milk", "Dairy & Eggs")
	chocID := createListItem(t, server.db, userID, "Milk Chocolate", "Snacks & Candy")
	l28SetBrand(t, server, oatID, "Oatly")
	l28Command(server, ParsedCommand{
		Action:  "update_preference",
		Items:   []ParsedItem{{Name: "milk", Brand: "Horizon"}},
		Message: "Got it! I'll remember Horizon for milk.",
	})

	l28Say(t, server, cookie, "I prefer Horizon milk")

	if got := l28ItemBrand(t, server, milkID); got != "Horizon" {
		t.Errorf("Milk brand = %q, want Horizon", got)
	}
	if got := l28ItemBrand(t, server, oatID); got != "Oatly" {
		t.Errorf("Oat Milk brand = %q, want Oatly (untouched)", got)
	}
	if got := l28ItemBrand(t, server, chocID); got != "" {
		t.Errorf("Milk Chocolate brand = %q, want empty (untouched)", got)
	}
}

// Positive: the exact item is branded, in any letter case, and the preference is stored.
func TestUpdatePreference_SetsExactItem(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800002")
	milkID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	l28Command(server, ParsedCommand{
		Action:  "update_preference",
		Items:   []ParsedItem{{Name: "  MILK ", Brand: "Horizon"}},
		Message: "Got it!",
	})

	resp := l28Say(t, server, cookie, "I prefer Horizon milk")

	if got := l28ItemBrand(t, server, milkID); got != "Horizon" {
		t.Errorf("Milk brand = %q, want Horizon", got)
	}
	if brand, ok := l28PreferenceBrand(t, server, userID, "milk"); !ok || brand != "Horizon" {
		t.Errorf("brand_preferences milk = %q (found %v), want Horizon", brand, ok)
	}
	if resp.Message != "Got it!" {
		t.Errorf("message = %q, want Penny's own message", resp.Message)
	}
}

// Idempotency: the same preference said twice leaves the same list and one
// preference row. (The other items stay untouched on the second pass too; on the
// base both passes rebrand them.)
func TestUpdatePreference_Twice_SameResult(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800014")
	milkID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	oatID := createListItem(t, server.db, userID, "Oat Milk", "Dairy & Eggs")
	l28SetBrand(t, server, oatID, "Oatly")
	l28Command(server, ParsedCommand{
		Action:  "update_preference",
		Items:   []ParsedItem{{Name: "milk", Brand: "Horizon"}},
		Message: "Got it! I'll remember Horizon for milk.",
	})

	first := l28Say(t, server, cookie, "I prefer Horizon milk")
	afterFirst := l28ListState(t, server)
	second := l28Say(t, server, cookie, "I prefer Horizon milk")

	if afterSecond := l28ListState(t, server); !reflect.DeepEqual(afterFirst, afterSecond) {
		t.Errorf("the second identical command changed the list:\nafter first  %q\nafter second %q", afterFirst, afterSecond)
	}
	if first.Message != second.Message {
		t.Errorf("replies differ: %q then %q", first.Message, second.Message)
	}
	if got := l28ItemBrand(t, server, milkID); got != "Horizon" {
		t.Errorf("Milk brand = %q, want Horizon", got)
	}
	if got := l28ItemBrand(t, server, oatID); got != "Oatly" {
		t.Errorf("Oat Milk brand = %q, want Oatly (untouched)", got)
	}
	var prefs int
	server.db.QueryRow("SELECT COUNT(*) FROM brand_preferences WHERE user_id = ? AND product_category = 'milk'", userID).Scan(&prefs)
	if prefs != 1 {
		t.Errorf("brand_preferences rows for milk = %d, want 1", prefs)
	}
}

// Negative: a blank category names nothing. On the base the pattern becomes %%,
// which matches every unchecked item, so one blank name brands the whole list.
func TestUpdatePreference_BlankNameChangesNothing(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800003")
	milkID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	breadID := createListItem(t, server.db, userID, "Bread", "Bakery & Deli")
	l28Command(server, ParsedCommand{
		Action:  "update_preference",
		Items:   []ParsedItem{{Name: "   ", Brand: "Horizon"}},
		Message: "Got it!",
	})

	l28Say(t, server, cookie, "I prefer Horizon")

	for name, id := range map[string]int64{"Milk": milkID, "Bread": breadID} {
		if got := l28ItemBrand(t, server, id); got != "" {
			t.Errorf("%s brand = %q, want empty: a blank category must change nothing", name, got)
		}
	}
	var prefs int
	server.db.QueryRow("SELECT COUNT(*) FROM brand_preferences WHERE user_id = ?", userID).Scan(&prefs)
	if prefs != 0 {
		t.Errorf("brand_preferences rows = %d, want 0", prefs)
	}
}

// Negative: LIKE wildcards in a category are plain characters, not patterns.
func TestUpdatePreference_WildcardNameMatchesNothing(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800004")
	milkID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	breadID := createListItem(t, server.db, userID, "Bread", "Bakery & Deli")

	for _, wild := range []string{"%", "_ilk", "m%"} {
		l28Command(server, ParsedCommand{
			Action:  "update_preference",
			Items:   []ParsedItem{{Name: wild, Brand: "Horizon"}},
			Message: "Got it!",
		})
		l28Say(t, server, cookie, "I prefer Horizon")
	}

	for name, id := range map[string]int64{"Milk": milkID, "Bread": breadID} {
		if got := l28ItemBrand(t, server, id); got != "" {
			t.Errorf("%s brand = %q, want empty: wildcards must not match", name, got)
		}
	}
}

// Cross-user: the preference reaches the caller's household only.
func TestUpdatePreference_OtherHouseholdItemUntouched(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800005")
	_, memberID := loginUser(t, server, "5552800006")
	_, strangerID := loginUser(t, server, "5552800007")
	l28JoinHousehold(t, server, userID, memberID)
	mineID := createListItem(t, server.db, userID, "Milk", "Dairy & Eggs")
	housemateID := createListItem(t, server.db, memberID, "Milk", "Dairy & Eggs")
	strangerItemID := createListItem(t, server.db, strangerID, "Milk", "Dairy & Eggs")
	l28Command(server, ParsedCommand{
		Action:  "update_preference",
		Items:   []ParsedItem{{Name: "milk", Brand: "Horizon"}},
		Message: "Got it!",
	})

	l28Say(t, server, cookie, "I prefer Horizon milk")

	if got := l28ItemBrand(t, server, mineID); got != "Horizon" {
		t.Errorf("own Milk brand = %q, want Horizon", got)
	}
	if got := l28ItemBrand(t, server, housemateID); got != "Horizon" {
		t.Errorf("housemate's Milk brand = %q, want Horizon (the household shares one list)", got)
	}
	if got := l28ItemBrand(t, server, strangerItemID); got != "" {
		t.Errorf("another household's Milk brand = %q, want empty", got)
	}
	if _, ok := l28PreferenceBrand(t, server, strangerID, "milk"); ok {
		t.Error("another user's brand_preferences gained a row")
	}
}

// =============================================================================
// delete_saved_list
// =============================================================================

// Negative: half a name deletes nothing when it fits two lists, and nothing
// when it fits one. Fails on the base: the first list whose name contains it goes.
func TestDeleteSavedList_PartialNameDeletesNothing(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800011")
	costcoID := l28SavedList(t, server, userID, "Weekly Costco")
	joesID := l28SavedList(t, server, userID, "Weekly Trader Joes")
	l28Command(server, ParsedCommand{Action: "delete_saved_list", SavedListName: "weekly"})

	resp := l28Say(t, server, cookie, "delete my weekly list")

	if !l28SavedListExists(t, server, costcoID) || !l28SavedListExists(t, server, joesID) {
		t.Errorf("a saved list was deleted by the partial name 'weekly': costco present=%v, joes present=%v",
			l28SavedListExists(t, server, costcoID), l28SavedListExists(t, server, joesID))
	}
	if !strings.HasPrefix(resp.Message, l28NotFoundPrefix) {
		t.Errorf("message = %q, want the not-found reply", resp.Message)
	}

	// One partial match is no match either.
	l28Command(server, ParsedCommand{Action: "delete_saved_list", SavedListName: "costco"})
	l28Say(t, server, cookie, "delete my costco list")
	if !l28SavedListExists(t, server, costcoID) {
		t.Error("'costco' deleted 'Weekly Costco': only the full name may")
	}
}

// Positive: the full name deletes that list, in any letter case; the other stays.
func TestDeleteSavedList_ExactNameDeletes(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800012")
	costcoID := l28SavedList(t, server, userID, "Weekly Costco")
	joesID := l28SavedList(t, server, userID, "Weekly Trader Joes")
	l28Command(server, ParsedCommand{Action: "delete_saved_list", SavedListName: "weekly costco"})

	resp := l28Say(t, server, cookie, "delete my weekly costco list")

	if l28SavedListExists(t, server, costcoID) {
		t.Error("'Weekly Costco' still exists after its exact name was given")
	}
	if !l28SavedListExists(t, server, joesID) {
		t.Error("'Weekly Trader Joes' was deleted too")
	}
	if n := l28SavedListItemCount(t, server, costcoID); n != 0 {
		t.Errorf("deleted list still has %d items", n)
	}
	if n := l28SavedListItemCount(t, server, joesID); n != 1 {
		t.Errorf("the other list has %d items, want 1", n)
	}
	if !strings.HasPrefix(resp.Message, l28DeletedPrefix) || !strings.Contains(resp.Message, "Weekly Costco") {
		t.Errorf("message = %q, want it to say Weekly Costco was deleted", resp.Message)
	}
}

// Cross-user: another household's list is invisible to the command.
func TestDeleteSavedList_OtherHouseholdListSafe(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5552800013")
	_, strangerID := loginUser(t, server, "5552800014")
	partyID := l28SavedList(t, server, strangerID, "Party")
	l28Command(server, ParsedCommand{Action: "delete_saved_list", SavedListName: "Party"})

	resp := l28Say(t, server, cookie, "delete my party list")

	if !l28SavedListExists(t, server, partyID) {
		t.Fatal("another household's saved list was deleted")
	}
	if !strings.HasPrefix(resp.Message, l28NotFoundPrefix) {
		t.Errorf("message = %q, want the not-found reply", resp.Message)
	}
}

// Positive: the household shares its saved lists, so a housemate's list can be deleted by name.
func TestDeleteSavedList_HouseholdMemberListDeletes(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800015")
	_, memberID := loginUser(t, server, "5552800016")
	l28JoinHousehold(t, server, userID, memberID)
	brunchID := l28SavedList(t, server, memberID, "Brunch")
	l28Command(server, ParsedCommand{Action: "delete_saved_list", SavedListName: "brunch"})

	resp := l28Say(t, server, cookie, "delete my brunch list")

	if l28SavedListExists(t, server, brunchID) {
		t.Error("the housemate's 'Brunch' list was not deleted")
	}
	if !strings.HasPrefix(resp.Message, l28DeletedPrefix) {
		t.Errorf("message = %q, want the deleted reply", resp.Message)
	}
}

// Negative: two lists answer to one name (a housemate's 'party' and my 'Party'):
// Penny cannot tell which was meant, so neither is deleted.
func TestDeleteSavedList_SeveralExactMatchesDeleteNothing(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800017")
	_, memberID := loginUser(t, server, "5552800018")
	l28JoinHousehold(t, server, userID, memberID)
	mineID := l28SavedList(t, server, userID, "Party")
	theirsID := l28SavedList(t, server, memberID, "party")
	l28Command(server, ParsedCommand{Action: "delete_saved_list", SavedListName: "party"})

	resp := l28Say(t, server, cookie, "delete my party list")

	if !l28SavedListExists(t, server, mineID) || !l28SavedListExists(t, server, theirsID) {
		t.Errorf("a list was deleted although two share the name: mine present=%v, housemate's present=%v",
			l28SavedListExists(t, server, mineID), l28SavedListExists(t, server, theirsID))
	}
	if !strings.HasPrefix(resp.Message, l28NotFoundPrefix) {
		t.Errorf("message = %q, want the not-found reply", resp.Message)
	}
}

// Idempotency: the same command twice deletes the list once; the repeat is a
// plain not-found reply, not an error, and touches nothing else.
func TestDeleteSavedList_Twice(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800019")
	partyID := l28SavedList(t, server, userID, "Party")
	keepID := l28SavedList(t, server, userID, "Party Snacks")
	l28Command(server, ParsedCommand{Action: "delete_saved_list", SavedListName: "Party"})

	first := l28Say(t, server, cookie, "delete my party list")
	second := l28Say(t, server, cookie, "delete my party list")

	if !strings.HasPrefix(first.Message, l28DeletedPrefix) {
		t.Errorf("first message = %q, want the deleted reply", first.Message)
	}
	if !strings.HasPrefix(second.Message, l28NotFoundPrefix) {
		t.Errorf("second message = %q, want the not-found reply", second.Message)
	}
	if l28SavedListExists(t, server, partyID) {
		t.Error("'Party' still exists")
	}
	if !l28SavedListExists(t, server, keepID) {
		t.Error("'Party Snacks' was deleted by the repeat")
	}
}

// The delete does not hold its lookup cursor open: with a pool of one connection
// the command still finishes. (Before, the open cursor left the DELETE waiting for
// a second connection that never came.)
func TestDeleteSavedList_NeedsOnlyOneConnection(t *testing.T) {
	server := newTestServer(t)
	cookie, userID := loginUser(t, server, "5552800021")
	partyID := l28SavedList(t, server, userID, "Party")
	l28Command(server, ParsedCommand{Action: "delete_saved_list", SavedListName: "party"})
	server.db.DB.SetMaxOpenConns(1)

	done := make(chan ParseResponse, 1)
	go func() {
		rr := doRequest(server.handleList, "POST", "/api/list/parse", map[string]string{"text": "delete my party list"}, []*http.Cookie{cookie})
		var resp ParseResponse
		json.Unmarshal(rr.Body.Bytes(), &resp)
		done <- resp
	}()
	select {
	case resp := <-done:
		if !strings.HasPrefix(resp.Message, l28DeletedPrefix) {
			t.Errorf("message = %q, want the deleted reply", resp.Message)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the delete is still waiting for a second connection after 5 seconds")
	}
	server.db.DB.SetMaxOpenConns(0)
	if l28SavedListExists(t, server, partyID) {
		t.Error("'Party' still exists")
	}
}

// Auth: without a session nothing is read, parsed or deleted.
func TestDeleteSavedList_NoSession401(t *testing.T) {
	server := newTestServer(t)
	_, userID := loginUser(t, server, "5552800020")
	partyID := l28SavedList(t, server, userID, "Party")
	called := 0
	server.parseCommand = func(apiKey, text string, items []ListItem, name, learningContext string) (*ParsedCommand, error) {
		called++
		return &ParsedCommand{Action: "delete_saved_list", SavedListName: "Party"}, nil
	}

	rr := doRequest(server.handleList, "POST", "/api/list/parse", map[string]string{"text": "delete my party list"}, nil)

	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rr.Code)
	}
	if called != 0 {
		t.Errorf("parseCommand ran %d times for a request with no session", called)
	}
	if !l28SavedListExists(t, server, partyID) {
		t.Error("the saved list was deleted by a request with no session")
	}
}
